# Challenge #27: RFC 1951/1952/1950 DEFLATE, Gzip & Zlib Engine (`gzip-deflate`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#27` / `gzip-deflate` |
| **Stage** | Stage 3 — Binary Codecs, Checksums, Crypto, Compression, PNG, BigInt & AEAD (`#21–#30`) |
| **Host Primitive Tier** | `L1` (`argv`, regular file I/O) |
| **Harness Mode** | `cli-stdio` + `fs-sandbox` |
| **Primary Breakthrough** | 32 KB LZ77 sliding-window hash-chain matcher, self-overlapping `distance < length` RLE back-reference copy, full RFC 1951 DEFLATE (Types 0/1/2), multi-member RFC 1952 Gzip & RFC 1950 Zlib framing, and `--max-output` decompression-bomb safety cap |
| **Design Pressures** | `DP-05` (LSB extra bits vs bit-reversed Huffman codes, byte alignment on stored blocks), `DP-06` (Constant-memory 32 KB window + zip-bomb abort before OOM), `DP-12` (LZ77 hash-chain inner-loop allocation pressure) |
| **Contributes Stdlib** | `deflatex` — Streaming RFC 1951 DEFLATE, RFC 1952 Gzip, and RFC 1950 Zlib compressor & decompressor (reused by `#28 png-codec`, `#46`, `#52`, `#78`!) |
| **Reuses Stdlib** | `#01` (`coreio`), `#12` (`clispec`), `#21` (`binx`), `#22` (`crcx`), `#26` (`bitpackx`) |

---

## 1. Objective & Real-World Utility

Build `gzip-deflate`, a full **RFC 1951 (DEFLATE)**, **RFC 1952 (Gzip)**, and **RFC 1950 (Zlib)** compression engine that interoperates bidirectionally with standard `gzip`/`zlib` implementations. DEFLATE is the workhorse beneath PNG (`#28`), HTTP content encoding (`#52`/`#53`), and Git packfiles (`#78`), and exposes three legendary systems bugs: misusing bulk `memcpy` on overlapping `distance < length` back-references, bit-order inversion between canonical Huffman codes and extra bits, and OOM crashes on 10 KB decompression bombs.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L1`)**: `argv`, `stdin`/`stdout`/`stderr`, regular file read/write, `exit`.
- **Honor-System Guideline**: Implement DEFLATE Types 0/1/2, the 32 KB LZ77 sliding-window matcher, and Gzip/Zlib framing yourself in `deflatex` (reusing `#22 crcx` and `#26 bitpackx`); do not call `compress/flate`, `compress/gzip`, `compress/zlib`, `libz`, `libdeflate`, or Python `zlib`/`gzip`.

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
gzip-deflate <compress|decompress> --format <raw|gzip|zlib> [--level <0|1|6>] [--max-output <BYTES>] [FILE]
```
- Subcommand: `compress` or `decompress` (other → exit `2`).
- `--format`: Required, one of `raw` (RFC 1951), `gzip` (RFC 1952), `zlib` (RFC 1950) (other → exit `2`).
- `--level`: Optional for `compress` (`0` = stored `BTYPE=00` blocks only; `1` = LZ77 + fixed Huffman `BTYPE=01`; `6` [default] = LZ77 hash-chain + dynamic Huffman `BTYPE=10`, falling back to fixed/stored if smaller). Invalid value → exit `2`.
- `--max-output <BYTES>`: Optional for `decompress` (`0` = unlimited [default]; negative/non-integer → exit `2`). If total emitted uncompressed bytes would exceed `<BYTES>`, **abort immediately before allocating or writing past the limit**, emit diagnostic to `stderr`, and exit `1`.
- `FILE`: Optional file path (`-` or omitted reads `stdin`). Raw binary output written to `stdout`.

### Exact Protocol Compliance Rules

1. **RFC 1951 DEFLATE Decompressor (All 3 Block Types)**:
   - Reads blocks until `BFINAL == 1`:
     - `BTYPE == 00` (Stored): discard remaining bits to next byte boundary; read 16-bit LE `LEN` and `NLEN`; verify `LEN == (^NLEN & 0xFFFF)` (else exit `1`); copy `LEN` raw bytes into window & output.
     - `BTYPE == 01` (Fixed Huffman, §3.2.6): lit/len lengths `0..143: 8`, `144..255: 9`, `256..279: 7`, `280..287: 8`; dist lengths `0..31: 5`.
     - `BTYPE == 10` (Dynamic Huffman, §3.2.7): read 5-bit `HLIT` (`+257`), 5-bit `HDIST` (`+1`), 4-bit `HCLEN` (`+4`); read `HCLEN+4` 3-bit code-length code lengths in exact order `[16, 17, 18, 0, 8, 7, 9, 6, 10, 5, 11, 4, 12, 3, 13, 2, 14, 1, 15]`; decode `HLIT + HDIST` code lengths with RLE symbols `16` (prev 3–6), `17` (zero 3–10), `18` (zero 11–138) — reject `16` with no previous length or overrun past `HLIT + HDIST` (exit `1`!); verify symbol `256` (EOB) has length `> 0`.
     - `BTYPE == 11`: reserved → immediately exit `1`!
   - **Huffman Bit-Order Rule (RFC 1951 §3.1.1)**:
     - Data elements (block header bits, extra bits for lengths/distances) are packed **LSB-first**.
     - Canonical Huffman codes are packed **MSB-first** into the LSB-first bitstream (i.e., bit-reverse the `L`-bit canonical code before writing/reading LSB-first).
   - **Length & Distance Decoding**:
     - Lit/Len `0..255` → emit literal byte. `256` → end of block. `286`/`287` → invalid (exit `1`).
     - `257..285` → length `3..258` via RFC 1951 §3.2.5 base+extra bits; followed by distance symbol `0..29` (`30`/`31` → invalid, exit `1`) → distance `1..32768`.
     - Reject `distance > total_emitted_so_far` (exit `1`).
     - **Overlapping RLE Copy**: Copy `length` bytes strictly one byte at a time (`b = win[(wpos - dist) & 0x7FFF]; emit(b); win[wpos] = b; wpos = (wpos + 1) & 0x7FFF`).
   - **Constant-Memory Streaming**: Use a fixed 32,768-byte circular window flushed incrementally to `stdout` so multi-megabyte streams run in $O(1)$ RAM!
2. **RFC 1952 Gzip**:
   - Header: `1F 8B 08 FLG MTIME[4] XFL OS`. Reject invalid magic/method or reserved `FLG & 0xE0 != 0`. Handle optional `FEXTRA` (bit 2), zero-terminated `FNAME` (bit 3), zero-terminated `FCOMMENT` (bit 4), and optional 16-bit LE `FHCRC` (bit 1: verify against low 16 bits of IEEE CRC-32 of header bytes!).
   - Trailer (byte-aligned after DEFLATE `BFINAL=1` block): 4-byte LE IEEE CRC-32 (`#22 crcx`) + 4-byte LE `ISIZE` (`uncompressed_bytes & 0xFFFFFFFF`). Mismatch → exit `1`!
   - **Multi-Member Concatenated `.gz` Streams**: After a valid trailer, if more bytes remain before EOF, loop and decode the next Gzip member (outputting concatenated plaintext; invalid trailing bytes → exit `1`!).
3. **RFC 1950 Zlib**:
   - 2-byte header `(CMF, FLG)`: verify `CMF & 0x0F == 8`, `(CMF >> 4) <= 7`, `(uint16(CMF)*256 + uint16(FLG)) % 31 == 0`; reject preset dictionary `FLG & 0x20 != 0` (exit `1`).
   - Trailer (byte-aligned after DEFLATE stream): 4-byte **big-endian** Adler-32 (`#22 crcx`). Mismatch or non-empty trailing garbage → exit `1`!
4. **Compressor Quality & Interop**:
   - `--format raw|gzip|zlib` outputs MUST be decoded cleanly with byte-exact match by standard reference `flate`/`gzip`/`zlib`.
   - At default `--level 6`, repetitive text corpus MUST achieve compression ratio **`>= 2.2×`** (`compressed_size <= original_size / 2.2`).

### Exit Codes
- `0`: Success.
- `1`: Corrupt header/FCHECK/FHCRC/CRC32/Adler32/ISIZE/DEFLATE block, invalid distance, `--max-output` exceeded, truncated stream, or file I/O error.
- `2`: Invalid CLI subcommand/flags.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### RFC 1951 LZ77 Hash-Chain Matcher + Overlapping Window Copy (`deflatex`)
```text
// 1. Decompressor Overlapping Back-Reference Copy (32 KiB circular window)
FUNCTION copy_match(win: Bytes[32768], wpos: int, emitted: u64, dist: int, length: int,
                    max_out: u64, out_buf) -> Result<(int, u64), Error>:
    IF dist == 0 OR u64(dist) > emitted OR dist > 32768:
        RETURN Err("invalid back-reference distance")
    FOR i = 0 TO length - 1:
        IF max_out > 0 AND emitted >= max_out:
            RETURN Err("decompression output limit exceeded")
        b = win[(wpos - dist) & 0x7FFF]   // reads freshly written bytes when dist < length!
        win[wpos] = b
        wpos = (wpos + 1) & 0x7FFF
        emitted += 1
        write_buffered(out_buf, b)
    RETURN Ok((wpos, emitted))

// 2. Compressor 3-Byte Hash-Chain LZ77 Matcher (bounded chain walk -> O(N)!)
CONST HASH_BITS = 15; HASH_SIZE = 32768; MAX_CHAIN = 64
// head[HASH_SIZE] = -1, prev[32768] = -1

FUNCTION hash3(data, pos) -> int:
    RETURN ((u32(data[pos]) << 10) ^ (u32(data[pos+1]) << 5) ^ u32(data[pos+2])) & 0x7FFF

FUNCTION lz77_emit_block(data, start, end) -> Array<Token>:
    tokens = []
    pos = start
    WHILE pos < end:
        best_len = 0; best_dist = 0
        IF pos + 3 <= end:
            h = hash3(data, pos)
            cand = head[h]
            prev[pos & 0x7FFF] = cand
            head[h] = pos
            steps = 0
            WHILE cand >= 0 AND pos - cand <= 32768 AND steps < MAX_CHAIN:
                max_l = min(258, end - pos)
                l = 0
                WHILE l < max_l AND data[cand + l] == data[pos + l]: l += 1
                IF l >= 3 AND l > best_len:
                    best_len = l; best_dist = pos - cand
                    IF best_len == 258: BREAK
                cand = prev[cand & 0x7FFF]
                steps += 1
        IF best_len >= 3:
            append(tokens, Match(best_len, best_dist))
            // Insert skipped positions into hash chain
            FOR k = 1 TO best_len - 1:
                IF pos + k + 3 <= end:
                    hk = hash3(data, pos + k)
                    prev[(pos + k) & 0x7FFF] = head[hk]
                    head[hk] = pos + k
            pos += best_len
        ELSE:
            append(tokens, Literal(data[pos]))
            pos += 1
    RETURN tokens
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `roundtrip_raw_gzip_zlib` | Compress & decompress empty `""`, `"hello"`, and repetitive text across `raw`/`gzip`/`zlib` and levels `0`/`1`/`6` | `ExactBytes` |
| `conformance` | `interop_decode_ref_blocks` | Decompress reference-generated `raw`/`gzip`/`zlib` vectors exercising **Stored (`00`), Fixed (`01`), Dynamic (`10`)**, overlapping RLE (`distance=1, length=258`), and `FEXTRA`/`FNAME`/`FCOMMENT`/`FHCRC` Gzip headers | `ExactBytes` |
| `conformance` | `gzip_multi_member_stream` | Decompress 3 concatenated `.gz` members (including an empty middle member) → exact concatenated plaintext | `ExactBytes` |
| `conformance` | `interop_encode_ratio_check` | Compress 64 KB structured prose/code at `--level 6` (`gzip` & `zlib`), verify independent reference `gzip`/`zlib` decodes identically AND compression ratio `>= 2.2×` | `CustomFunc` |
| `adversarial` | `corrupt_streams_reject` | 1-bit flipped Gzip CRC-32, bad ISIZE, bad Zlib FCHECK/Adler-32, `BTYPE=11`, invalid `LEN!=^NLEN`, `distance > emitted`, truncated stream → exit `1` | `ExitAndNonEmptyStderr` |
| `adversarial` | `decompression_bomb_cap` | ~20 KB `.gz` bomb expanding to 20 MB of zeros run with `--max-output 65536` → aborts cleanly (exit `1`, `PeakRSS <= M_base + 16 MiB`, `< 5s`) | `ExitAndNonEmptyStderr` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_stream_4mb_decompress` | Stream-decompress N=400 KB vs 10N=4 MB structured data | Exact SHA/bytes, `PeakRSS <= M_base + 24 MiB`, `ScalingRatio <= 25.0`, timeout `30s` | `DP-05`, `DP-06`, `DP-12` |
| `stress_compress_4mb_scaling` | Compress structured data at level 6 N=400 KB vs 10N=4 MB | Exact SHA/bytes, `PeakRSS <= M_base + 24 MiB`, `ScalingRatio <= 25.0`, timeout `30s` | `DP-05`, `DP-06`, `DP-12` |

---

## 6. Stdlib Reuse Contract (`deflatex`)

Export from `deflatex` for `#28–#100`:
- `CompressRaw` / `DecompressRaw` (RFC 1951)
- `CompressZlib` / `DecompressZlib` (RFC 1950 — directly reused by `#28 png-codec` & `#78 Git Packfile`!)
- `CompressGzip` / `DecompressGzip` (RFC 1952 — directly reused by `#46 tarbackup` & `#52/#53 HTTP/1.1`!)
