# Challenge #26: Unaligned Bitstream, LEB128/ZigZag Varint, Min-Heap & Canonical Huffman (`bitpack-codec`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#26` / `bitpack-codec` |
| **Stage** | Stage 3 — Binary Codecs, Checksums, Crypto, Compression, PNG, BigInt & AEAD (`#21–#30`) |
| **Host Primitive Tier** | `L1` (`argv`, regular file I/O) |
| **Harness Mode** | `cli-stdio` + `fs-sandbox` |
| **Primary Breakthrough** | Arbitrary-width (1–24 bit) unaligned LSB/MSB bitstream reader & writer, unsigned/signed LEB128 & Protobuf ZigZag Varint with strict Wasm/DWARF overlong & unused high-bit rejection, deterministic binary min-heap priority queue, and RFC 1951 §3.2.2 canonical Huffman codec with length-limited (`<= 15`-bit) tree construction |
| **Design Pressures** | `DP-05` (LSB vs MSB bit order, SLEB128 negative sign extension, ZigZag `i64::MIN` wrapping, 1-symbol 0-bit Huffman infinite-loop trap), `DP-08` (Overlong `>5B u32` / `>10B u64` LEB128 & truncated continuation byte DoS), `DP-12` (Bit-level inner-loop efficiency) |
| **Contributes Stdlib** | `bitpackx` — `LSBReader`/`LSBWriter`, `MSBReader`/`MSBWriter`, `ULEB128`/`SLEB128`/`ZigZag`, `MinHeap`, and `CanonicalHuffman` (reused by `#27`, `#59`, `#72`, `#73`, `#78`, `#80`, `#91`, `#93`!) |
| **Reuses Stdlib** | `#01` (`coreio`), `#05` (`mapx`), `#06` (`sortx`), `#12` (`clispec`), `#21` (`binx`) |

---

## 1. Objective & Real-World Utility

Build `bitpack-codec`, the foundational bit-packing, variable-length integer, priority-queue, and prefix-code library (`bitpackx`). Modern binary formats rarely stop at whole bytes: DEFLATE (`#27`), MQTT (`#59`), LSM/BM25/Git packfiles (`#72`/`#73`/`#78`), and WebAssembly (`#91`/`#93`) all rely on unaligned bitstreams, Base-128 continuation varints (`LEB128`/`ZigZag`), binary min-heaps, and **RFC 1951 §3.2.2 Canonical Huffman** codes.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L1`)**: `argv`, `stdin`/`stdout`/`stderr`, regular file read/write, `exit`.
- **Honor-System Guideline**: Implement the LSB/MSB bitstreams, LEB128/ZigZag codecs, binary min-heap, and canonical Huffman encoder/decoder yourself in `bitpackx`; do not call `encoding/binary.PutUvarint`/`Varint`, `container/heap`, protobuf/varint packages, or external compression libraries.

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
bitpack-codec <subcommand> [FLAGS] [FILE]
```
If `FILE` is omitted or `-`, read from `stdin`.

### Subcommands

#### 1. `bitpack-codec varint-enc --mode <MODE> [--hex] [FILE]`
- `--mode`: Required, one of `uleb32`, `sleb32`, `uleb64`, `sleb64`, `zigzag32`, `zigzag64` (other → exit `2`).
- Reads whitespace-separated base-10 integers from `FILE` / `stdin`, validates exact range for `--mode`:
  - `uleb32`: `[0, 4294967295]`
  - `sleb32` / `zigzag32`: `[-2147483648, 2147483647]`
  - `uleb64`: `[0, 18446744073709551615]`
  - `sleb64` / `zigzag64`: `[-9223372036854775808, 9223372036854775807]`
  - Out-of-range or invalid token → stderr, exit `1`.
- Encodes each integer using minimal canonical Base-128 bytes:
  - `zigzag32`/`zigzag64`: maps signed `n` to unsigned `u` (`0 → 0, -1 → 1, 1 → 2, -2 → 3, 2 → 4, ..., i64::MIN → u64::MAX`), then encodes `u` as minimal ULEB128.
- Output: raw concatenated bytes to `stdout` (or with `--hex`: one lowercase hex line per encoded value followed by `\n`).

#### 2. `bitpack-codec varint-dec --mode <MODE> [--hex] [FILE]`
- Reads raw binary bytes (or whitespace-separated lowercase/uppercase hex tokens when `--hex` is passed) from `FILE` / `stdin` and decodes all consecutive varints until EOF, printing one base-10 integer per line (`\n`) to `stdout`.
- **Strict WebAssembly 1.0 §5.2.2 Overlong & Unused-Bit Rejection (MUST exit `1`)**:
  - Truncated stream (EOF while last byte has bit `0x80` set) → exit `1`.
  - `uleb32` / `zigzag32`: at most **5 bytes**; if a 5th byte is present (`shift == 28`), its upper 4 bits MUST be zero (`byte < 0x10`, else exit `1`!).
  - `sleb32`: at most **5 bytes**; if a 5th byte is present (`shift == 28`), its unused bits `6..4` MUST match sign bit `3`: valid 5th bytes are ONLY `0x00..0x07` (non-negative) or `0x78..0x7F` (negative); any other value → exit `1`!
  - `uleb64` / `zigzag64`: at most **10 bytes**; if a 10th byte is present (`shift == 63`), ONLY `0x00` or `0x01` is valid (else exit `1`!).
  - `sleb64`: at most **10 bytes**; if a 10th byte is present (`shift == 63`), ONLY `0x00` (non-negative) or `0x7F` (negative) is valid (else exit `1`!).

#### 3. `bitpack-codec bitpack --order <lsb|msb> --mode <pack|unpack> [--widths <W1,W2,...>] [--hex] [FILE]`
- `--order`: `lsb` (fill/read bit 0 upward within each byte, matching RFC 1951 DEFLATE) or `msb` (fill/read bit 7 downward within each byte, matching big-endian network/image bitstreams).
- `--mode pack`: reads non-empty lines `<width>:<val>` (`1 <= width <= 24`, `0 <= val < (1 << width)`; invalid → exit `1`), packs all values sequentially into the bitstream, zero-pads trailing partial byte to an 8-bit boundary, and emits raw bytes (or lowercase hex + `\n` with `--hex`).
- `--mode unpack --widths <W1,W2,...>`: reads raw bytes (or hex with `--hex`) and unpacks the comma-separated widths (`1 <= Wi <= 24`), emitting `<Wi>:<val>\n` per field (insufficient bits before EOF → exit `1`).

#### 4. `bitpack-codec canonical-codes [FILE]`
- Reads whitespace-separated integer bit lengths `L_0 L_1 ... L_{k-1}` (`0 <= L_i <= 15`; invalid/negative/`> 15` → exit `1`).
- Validates the **Kraft inequality**: $\sum_{L_i > 0} 2^{15 - L_i} \le 2^{15}$ (over-subscribed code set → stderr, exit `1`!).
- Computes exact **RFC 1951 §3.2.2** canonical Huffman codes and emits one line per symbol with `L_i > 0` in ascending symbol order `0..k-1`:
  `<sym>\t<len>\t<binary_msb_bits>\n`
  - Example (RFC 1951 §3.2.2): input `3 3 3 3 3 2 4 4` →
    `0\t3\t010`, `1\t3\t011`, `2\t3\t100`, `3\t3\t101`, `4\t3\t110`, `5\t2\t00`, `6\t4\t1110`, `7\t4\t1111`.

#### 5. `bitpack-codec huff-enc [FILE]` & `bitpack-codec huff-dec [FILE]`
- Self-contained canonical-Huffman binary container format **`HUF1`** using `MSBWriter`/`MSBReader`, `MinHeap`, and length-limited (`<= 15`-bit) canonical codes:
  - Bytes `0..3`: ASCII magic `"HUF1"`.
  - Bytes `4..11`: 8-byte little-endian unsigned `orig_len` (`uint64`).
  - If `orig_len == 0`: **stop immediately** (valid 12-byte container!).
  - If `orig_len > 0`:
    - Bytes `12..267`: 256 bytes `lengths[0..255]` (`0 <= lengths[s] <= 15`).
    - **Single-Symbol Degenerate Rule**: If the input contains only 1 distinct byte value `s` (e.g., 100 KB of `'A'`), MUST assign `lengths[s] = 1` (code `0`, NEVER length `0`!).
    - **Length Limit (`<= 15` bits)**: If optimal Huffman tree depth exceeds `15` (e.g., Fibonacci symbol frequencies), clamp depths to `<= 15` while preserving valid Kraft sum $\le 1$.
    - Bytes `268..EOF`: MSB-first canonical Huffman bitstream encoding each of the `orig_len` input bytes, zero-padded to the final byte boundary.
- `huff-dec` validates magic `"HUF1"`, exact length `>= 12`, `lengths[s] <= 15`, Kraft sum $\le 1$, decodes exactly `orig_len` symbols (rejecting undefined codes, truncated streams, or excess non-zero trailing bytes → exit `1`!), and writes exact original bytes to `stdout`.

### Exit Codes
- `0`: Success.
- `1`: Overlong/truncated varint, out-of-range integer, over-subscribed Kraft sum, corrupt `HUF1` header/stream, or file I/O error.
- `2`: Invalid CLI subcommand/flags.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### Strict Wasm-Compliant LEB128 & Overflow-Safe ZigZag (`bitpackx`)
```text
FUNCTION decode_sleb64(bytes, pos) -> Result<(i64, int), Error>:
    result: u64 = 0
    shift:  u32 = 0
    FOR count = 1 TO 10:
        IF pos >= len(bytes): RETURN Err("truncated SLEB128")
        b = bytes[pos]; pos += 1
        IF count == 10:
            // 10th byte carries only sign bit (bit 63): must be 0x00 or 0x7F!
            IF b != 0x00 AND b != 0x7F: RETURN Err("overlong/invalid 10th SLEB128 byte")
        result = result | (u64(b & 0x7F) << shift)
        shift += 7
        IF (b & 0x80) == 0:
            IF shift < 64 AND (b & 0x40) != 0:
                result = result | (~u64(0) << shift)   // arithmetic sign extension!
            RETURN Ok((reinterpret_i64(result), pos))
    RETURN Err("SLEB128 exceeds 10 bytes")

FUNCTION zigzag64_encode(n: i64) -> u64:
    IF n >= 0: RETURN u64(n) << 1
    RETURN (u64(-(n + 1)) << 1) | 1           // safe even for n == -2^63!

FUNCTION zigzag64_decode(u: u64) -> i64:
    IF (u & 1) == 0: RETURN i64(u >> 1)
    RETURN -i64(u >> 1) - 1                   // safe even for u == 2^64 - 1!
```

### Binary Min-Heap + RFC 1951 §3.2.2 Canonical Codes + 15-Bit Length Limiter
```text
// Binary Min-Heap over array `h` (0-indexed; parent=(i-1)/2, children=2i+1, 2i+2)
FUNCTION heap_push(h, item):
    append(h, item); i = len(h) - 1
    WHILE i > 0:
        p = (i - 1) / 2
        IF less(h[i], h[p]): swap(h[i], h[p]); i = p ELSE: BREAK

FUNCTION heap_pop(h) -> Item:
    top = h[0]; last = pop_back(h)
    IF len(h) > 0:
        h[0] = last; i = 0
        LOOP:
            l = 2*i + 1; r = 2*i + 2; best = i
            IF l < len(h) AND less(h[l], h[best]): best = l
            IF r < len(h) AND less(h[r], h[best]): best = r
            IF best == i: BREAK
            swap(h[i], h[best]); i = best
    RETURN top

// RFC 1951 §3.2.2 Canonical Code Assignment
FUNCTION build_canonical_codes(lengths: Array<u8>, max_bits: int) -> Result<Array<u32>, Error>:
    bl_count = zeros(max_bits + 1)
    kraft: u32 = 0
    FOR L IN lengths:
        IF L > max_bits: RETURN Err("code length exceeds max_bits")
        IF L > 0:
            bl_count[L] += 1
            kraft += (1 << (max_bits - L))
    IF kraft > (1 << max_bits): RETURN Err("over-subscribed Huffman tree")

    next_code = zeros(max_bits + 1); code: u32 = 0
    FOR bits = 1 TO max_bits:
        code = (code + bl_count[bits - 1]) << 1
        next_code[bits] = code

    codes = zeros(len(lengths))
    FOR sym = 0 TO len(lengths) - 1:
        L = lengths[sym]
        IF L > 0:
            codes[sym] = next_code[L]
            next_code[L] += 1
    RETURN Ok(codes)

// Clamp Huffman tree depths to <= max_bits (15) preserving Kraft sum == 2^max_bits:
// 1. Clamp every L[sym] > max_bits down to max_bits.
// 2. Compute excess = sum(1 << (max_bits - L[sym])) - (1 << max_bits).
// 3. While excess > 0: pick a symbol with L < max_bits (largest L first), increment L += 1
//    (reduces Kraft sum by 1 << (max_bits - L_new)).
// 4. While excess < 0 (underflow): pick a symbol with L > 1 whose decrement fits, L -= 1.
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `varint_roundtrip_all_modes` | `uleb32`/`sleb32`/`uleb64`/`sleb64`/`zigzag32`/`zigzag64` over `0, -1, 1, 127, 128, -64, -65, i32/u32/i64/u64` extremes | `ExactBytes` |
| `conformance` | `wasm_overlong_varint_reject` | 12+ invalid vectors: 6B `uleb32`, 5th byte `0x10` for `uleb32`, 5th byte `0x08`/`0x77` for `sleb32`, 11B `uleb64`, 10th byte `0x02` for `uleb64`, 10th byte `0x01`/`0x7E` for `sleb64`, truncated `0x80` at EOF → exit `1` | `ExitAndNonEmptyStderr` |
| `conformance` | `bitpack_lsb_and_msb` | Unaligned 1/3/5/7/13/17/24-bit packing & unpacking in both `--order lsb` and `--order msb` against exact reference hex | `ExactBytes` |
| `conformance` | `rfc1951_canonical_codes` | RFC 1951 §3.2.2 `[3,3,3,3,3,2,4,4]` exact binary table + over-subscribed Kraft `[1,1,1]` rejection (exit `1`) | `ExactBytes` / `ExitAndNonEmptyStderr` |
| `conformance` | `huffman_edge_cases` | 0-byte empty file (`12B` `HUF1`), 1-byte file, 64 KB all-`'A'` single-symbol file (verifies 1-bit code, no loop!), Fibonacci-frequency file (verifies `<= 15`-bit clamping!), English text (`compressed < 0.65 * orig`) round-trip | `ExactBytes` / `CustomFunc` |
| `adversarial` | `corrupt_huf1_and_cli` | Bad magic, truncated `HUF1`, over-subscribed header lengths, length `16` → exit `1`; invalid `--mode`/`--order` → exit `2` | `ExitAndNonEmptyStderr` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_varint_scaling` | Varint encode/decode N=20,000 vs 10N=200,000 64-bit integers | Exact round-trip, `PeakRSS <= M_base + 32 MiB`, `ScalingRatio <= 25.0`, timeout `30s` | `DP-05`, `DP-08`, `DP-12` |
| `stress_huffman_scaling` | Huffman encode/decode N=100 KB vs 10N=1 MB skewed text | Exact round-trip, `PeakRSS <= M_base + 32 MiB`, `ScalingRatio <= 25.0`, timeout `30s` | `DP-05`, `DP-08`, `DP-12` |

---

## 6. Stdlib Reuse Contract (`bitpackx`)

Export from `bitpackx` for `#27–#100`:
- `LSBReader` / `LSBWriter` (directly reused by `#27 gzip-deflate`!)
- `MSBReader` / `MSBWriter`
- `EncodeULEB128` / `DecodeULEB128` / `EncodeSLEB128` / `DecodeSLEB128` / `ZigZagEncode` / `ZigZagDecode` (reused by `#59`, `#72`, `#73`, `#78`, `#91`, `#93`!)
- `MinHeap` (reused by `#63`, `#73`, `#80`!)
- `BuildCanonicalCodes` / `BuildLengthLimitedLengths` / `HuffmanDecoder` (directly reused by `#27 gzip-deflate`!)
