# Challenge #21: RFC 4648 Base16/32/64 & Canonical Hexdump (`bincodec`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#21` / `bincodec` |
| **Stage** | Stage 3 — Binary Codecs, Checksums, Crypto, Compression & BigInt (`#21–#30`) |
| **Host Primitive Tier** | `L1` (`argv`, regular file I/O, raw binary stdio) |
| **Harness Mode** | `cli-stdio` + `fs-sandbox` |
| **Primary Breakthrough** | Strict raw binary byte buffers (distinct from UTF-8 text), cross-5/6/8-bit bit-shifting & masking, RFC 4648 §3.5 canonical trailing pad-bit validation, and streaming binary-to-text codecs |
| **Design Pressures** | `DP-02` (Raw `0x00..0xFF` binary bytes vs UTF-8 strings & embedded NUL bytes), `DP-05` (Unsigned byte bit-shifting & non-zero trailing pad-bit rejection), `DP-06` (Constant-memory streaming over 16 MiB binary payloads) |
| **Contributes Stdlib** | `binx` — Streaming Base16/Hex, Base32/Base32Hex, Base64/Base64URL & canonical Hexdump |
| **Reuses Stdlib** | `#01` (`coreio`), `#12` (`clispec`) |

---

## 1. Objective & Real-World Utility

Build `bincodec`, a streaming **RFC 4648** binary-to-text encoder/decoder (`hex`, `hex-lower`, `base32`, `base32hex`, `base64`, `base64url`, padded and `--no-pad`) plus a canonical `hexdump` inspector. It establishes `binx`, the foundational binary encoding and byte-slice utility reused across `#22–#100` (checksums, SHA-256/HMAC, CBOR, Tar, WebSocket, Noise, Git, ELF/Wasm).

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L1`)**: `argv`, raw binary `stdin`/`stdout`/`stderr`, regular file read, `exit`, `L0` bitwise/integer arithmetic.
- **Honor-System Guideline**: Implement the RFC 4648 bit-packing alphabets, trailing pad-bit validator, and hexdump formatter directly in `binx` rather than calling host `encoding/hex`, `encoding/base32`, `encoding/base64`, Python's `base64`, or external `xxd`/`base64` binaries.

---

## 3. Exact CLI & Wire Contract

### Subcommands
```text
bincodec encode  --alg <ALG> [--no-pad] [FILE]
bincodec decode  --alg <ALG> [--no-pad] [--ignore-ws] [FILE]
bincodec hexdump [--width W] [FILE]
```
- `<ALG>` (required for `encode`/`decode`): one of `hex`, `hex-lower`, `base32`, `base32hex`, `base64`, `base64url`.
- `[FILE]`: optional single file path (`-` or omitted reads raw binary `stdin`).
- Unknown subcommand/flags, missing `--alg`, invalid `--alg`, or `--width` outside `[1..64]` → exit `2` + non-empty `stderr`.

### Subcommand 1: `bincodec encode`
- Alphabets (exact **RFC 4648**):
  - `hex`: `0123456789ABCDEF` (uppercase RFC 4648 §8).
  - `hex-lower`: `0123456789abcdef` (lowercase).
  - `base32`: `ABCDEFGHIJKLMNOPQRSTUVWXYZ234567` (RFC 4648 §6, 5-bit groups, padded with `=` to multiple of 8 chars unless `--no-pad`).
  - `base32hex`: `0123456789ABCDEFGHIJKLMNOPQRSTUV` (RFC 4648 §7, padded with `=` unless `--no-pad`).
  - `base64`: `ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/` (RFC 4648 §4, 6-bit groups, padded with `=` to multiple of 4 chars unless `--no-pad`).
  - `base64url`: `ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_` (RFC 4648 §5, padded with `=` unless `--no-pad`).
- `--no-pad`: omits trailing `=` padding for Base32/Base32Hex/Base64/Base64URL (accepted as a no-op for `hex`/`hex-lower`).
- **Exact Output (`stdout`)**: Raw encoded ASCII bytes with **NO line wrapping and NO trailing newline** (empty input `""` → `""`, `"f"` → `"Zg=="`, `"foobar"` → `"Zm9vYmFy"`).

### Subcommand 2: `bincodec decode`
- Streams encoded input and emits exact raw binary bytes to `stdout`.
- `--ignore-ws`: ignores ASCII whitespace (`0x20`, `0x09`, `0x0A`, `0x0D`) anywhere in input. Without `--ignore-ws`, any whitespace byte is rejected as an invalid character (exit `1`)!
- `hex` / `hex-lower`: accepts BOTH uppercase and lowercase hex digits (`0-9A-Fa-f`). Odd digit count or non-hex byte → exit `1` + `stderr`.
- **Padding Rules (Base32 / Base32Hex / Base64 / Base64URL)**:
  - Without `--no-pad` (strict padded mode):
    - Base64/Base64URL length (after optional `--ignore-ws`) MUST be a multiple of 4; `=` may ONLY appear in the final 1–2 positions of the final 4-char quantum (never mid-stream; 3 pads `X===` or 4 pads `====` are INVALID → exit `1`!).
    - Base32/Base32Hex length MUST be a multiple of 8; valid padding counts at the end of the final 8-char quantum are ONLY `0, 1, 3, 4, 6` (`=` counts `2, 5, 7, 8` are INVALID → exit `1`!).
  - With `--no-pad`:
    - Any `=` character is rejected (exit `1`).
    - Base64/Base64URL final length mod 4 MUST be in `{0, 2, 3}` (mod 4 == `1` → exit `1`).
    - Base32/Base32Hex final length mod 8 MUST be in `{0, 2, 4, 5, 7}` (mod 8 in `{1, 3, 6}` → exit `1`).
- **Strict Canonical Trailing Pad-Bit Check (RFC 4648 §3.5 — `DP-05`)**:
  All unused low-order bits in the final symbol before padding/EOF **MUST BE ZERO**; any non-zero trailing pad bit MUST fail with exit `1` + non-empty `stderr`:
  - **Base64 / Base64URL**:
    - 2-char tail (`12 bits → 1 byte + 4 pad bits`): `(v1 & 0x0F) == 0` (e.g., `"Zg=="` valid `'f'`, `"Zh=="` MUST REJECT!).
    - 3-char tail (`18 bits → 2 bytes + 2 pad bits`): `(v2 & 0x03) == 0` (e.g., `"Zm8="` valid `"fo"`, `"Zm9="` MUST REJECT!).
  - **Base32 / Base32Hex**:
    - 2-char tail (`10 bits → 1 byte + 2 pad bits`): `(v1 & 0x03) == 0`.
    - 4-char tail (`20 bits → 2 bytes + 4 pad bits`): `(v3 & 0x0F) == 0`.
    - 5-char tail (`25 bits → 3 bytes + 1 pad bit`): `(v4 & 0x01) == 0`.
    - 7-char tail (`35 bits → 4 bytes + 3 pad bits`): `(v6 & 0x07) == 0`.
- Base32/Base32Hex decoding is **case-sensitive** per RFC 4648 (uppercase only; lowercase `'a'` → exit `1`!).

### Subcommand 3: `bincodec hexdump [--width W] [FILE]`
- `--width W`: bytes per line (`1 <= W <= 64`, default `16`).
- Empty input (`0` bytes) → `0` bytes output, exit `0`.
- For each chunk of `1..W` bytes starting at byte offset `off`:
  - 8-digit lowercase hex offset (`%08x`), followed by `"  "` (2 spaces).
  - Exactly `W` 2-character slots separated by single `' '` (total width `3*W - 1` chars): slot `i < len` is lowercase `"%02x"`, slot `i >= len` is `"  "`.
  - Followed by `"  |"`, then `len` ASCII characters (each byte `0x20 <= b <= 0x7E` as-is, every other byte as `'.'`), then `"|\n"`.
- Concrete example (`W=8`, input `"Hi\x00\xff!"`):
  ```text
  00000000  48 69 00 ff 21           |Hi..!|
  ```

### Exit Codes
- `0`: Success.
- `1`: Invalid alphabet char, bad length/padding, non-zero trailing pad bits, or file I/O error.
- `2`: CLI usage error.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### Streaming Base64 Decoder with Canonical Pad-Bit Verification
```text
FUNCTION decode_base64_stream(reader, writer, table[256], no_pad: bool, ignore_ws: bool) -> Result<Unit, Error>:
    q = [0, 0, 0, 0]   // 4-char quantum buffer
    qlen = 0
    seen_pad = false

    LOOP:
        b = reader.read_byte()
        IF b == EOF: BREAK
        IF ignore_ws AND (b == ' ' OR b == '\t' OR b == '\n' OR b == '\r'):
            CONTINUE

        IF b == '=':
            IF no_pad: RETURN Err("unexpected padding in --no-pad mode")
            seen_pad = true
            q[qlen] = '='; qlen += 1
        ELSE:
            IF seen_pad: RETURN Err("data byte after '=' padding")
            v = table[b]
            IF v < 0: RETURN Err("invalid base64 character")
            q[qlen] = v; qlen += 1

        IF qlen == 4:
            emit_b64_quantum(q, writer)?
            qlen = 0

    IF qlen == 0:
        writer.flush(); RETURN Ok()
    IF NOT no_pad:
        RETURN Err("padded base64 input length not multiple of 4")
    IF qlen == 1:
        RETURN Err("invalid unpadded base64 tail length 1")

    // Unpadded tail (qlen == 2 or 3) with strict RFC 4648 §3.5 zero pad-bit check:
    IF qlen == 2:
        IF (q[1] & 0x0F) != 0: RETURN Err("non-zero canonical pad bits")
        writer.write_byte((q[0] << 2) | (q[1] >> 4))
    ELSE:   // qlen == 3
        IF (q[2] & 0x03) != 0: RETURN Err("non-zero canonical pad bits")
        writer.write_byte((q[0] << 2) | (q[1] >> 4))
        writer.write_byte(((q[1] & 0x0F) << 4) | (q[2] >> 2))
    writer.flush(); RETURN Ok()
```

### Streaming Base32 5-Byte ↔ 8-Char Bit Packing
```text
// Encode full 5-byte block (b0..b4 as unsigned 0..255) -> 8 5-bit indices:
c0 =  b0 >> 3
c1 = ((b0 & 0x07) << 2) | (b1 >> 6)
c2 =  (b1 >> 1) & 0x1F
c3 = ((b1 & 0x01) << 4) | (b2 >> 4)
c4 = ((b2 & 0x0F) << 1) | (b3 >> 7)
c5 =  (b3 >> 2) & 0x1F
c6 = ((b3 & 0x03) << 3) | (b4 >> 5)
c7 =   b4 & 0x1F
// Partial tails of 1, 2, 3, 4 bytes emit 2, 4, 5, 7 chars (zero-filling low bits) + 6, 4, 3, 1 '=' pads.
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `rfc4648_sec10_all` | All 28 official **RFC 4648 §10** vectors (`""`, `"f"`, `"fo"`, `"foo"`, `"foob"`, `"fooba"`, `"foobar"`) across `hex`, `base32`, `base32hex`, `base64` (both `encode` and `decode`) | `ExactBytes` |
| `conformance` | `base64url_and_nopad` | Binary bytes triggering `+`/`/` vs `-`/`_` in `base64url`, plus `--no-pad` round-trips across mod 3 (`0,1,2`) and mod 5 (`0..4`) lengths | `ExactBytes` |
| `conformance` | `all_256_bytes_roundtrip` | Full `0x00..0xFF` byte sequence (including embedded NULs & invalid UTF-8) round-tripped through all 6 algorithms + `--ignore-ws` with CRLF/spaces | `ExactBytes` |
| `conformance` | `hexdump_formats` | Empty input, `W=16` multi-line with partial tail + `0x00..0xFF`, and custom `--width 8` | `ExactBytes` |
| `adversarial` | `noncanonical_pad_bits` | Rejects Base64 `"Zh=="`, `"Zm9="`, unpadded `"Zh"`, Base32 `"MN======"` (non-zero low bits), mid-stream `"Zg==Zg=="`, odd hex `"abc"`, lowercase base32 `"my======"` → ALL exit `1` | `ExitAndNonEmptyStderr` |
| `adversarial` | `bad_cli_and_missing` | Missing `--alg`, unknown `--alg base58`, `--width 0` → exit `2`; missing file → exit `1` | `ExitAndNonEmptyStderr` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_stream_16mb_encode` | 16 MiB raw binary stream through base64 encode | Exact output hash, `PeakRSS <= M_base + 24 MiB`, timeout `30s` | `DP-02`, `DP-06` (streaming bounded RAM) |
| `stress_stream_16mb_decode` | Base64 stream decoding to 16 MiB raw binary | Exact output hash, `PeakRSS <= M_base + 24 MiB`, timeout `30s` | `DP-02`, `DP-06` (streaming bounded RAM) |
| `stress_scaling_base32` | N=1 MiB vs 10N=10 MiB binary base32 encode | `ScalingRatio <= 25.0`, timeout `30s` | `DP-01`, `DP-05` |
| `stress_scaling_base64_decode` | Decode N=1 MiB vs 10N=10 MiB raw payload from base64 | `ScalingRatio <= 25.0`, timeout `30s` | `DP-01`, `DP-05` |

---

## 6. Stdlib Reuse Contract (`binx`)

Export from `binx` for `#22–#100`:
- `HexEncodeLower`/`HexEncodeUpper`/`HexDecode` (reused in `#22`, `#23`, `#24`, `#26`, `#29`, `#30`, `#58`, `#78`)
- `Base64Encode`/`Base64Decode` (Standard & URL-safe, padded & unpadded; reused in `#55` WebSocket, `#98` JWT)
- `Base32Encode`/`Base32Decode` (Standard & Hex; reused in `#98` TOTP)
- `Hexdump(reader, writer, width)`
