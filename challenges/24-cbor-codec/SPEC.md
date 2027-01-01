# Challenge #24: RFC 8949 CBOR Binary Codec & IEEE-754 Float16/32/64 (`cbor-codec`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#24` / `cbor-codec` |
| **Stage** | Stage 3 — Binary Codecs, Checksums, Crypto, Compression & BigInt (`#21–#30`) |
| **Host Primitive Tier** | `L1` (`argv`, regular file I/O, raw binary stdio) |
| **Harness Mode** | `cli-stdio` + `fs-sandbox` |
| **Primary Breakthrough** | Self-describing binary wire framing (8 major types + 1/2/4/8B big-endian heads + indefinite-length streams), manual bit-level IEEE-754 `float16 ↔ float32 ↔ float64` conversion, RFC 8949 §4.2 deterministic encoding, and length-bomb bounds safety |
| **Design Pressures** | `DP-05` (IEEE-754 binary16 subnormals/NaN/Inf/-0.0 bit-reinterpretation + full `u64` / `-2^64` integer range), `DP-08` (Truncated frames & $2^{64}-1$ length-prefix OOM bombs) |
| **Contributes Stdlib** | `cborx` — Full RFC 8949 CBOR binary decoder/encoder & manual IEEE-754 binary16/32/64 bit codec |
| **Reuses Stdlib** | `#09` (`numx`), `#11` (`jsonx`), `#12` (`clispec`), `#21` (`binx`) |

---

## 1. Objective & Real-World Utility

Build `cbor-codec`, a complete **RFC 8949 (CBOR)** self-describing binary serializer/deserializer supporting all 8 major types, definite & indefinite-length streams, manual bit-level IEEE-754 `float16`/`float32`/`float64` conversion, RFC 8949 §4.2 deterministic canonical encoding, and a JSON bridge. `cborx` directly serves binary record framing in `#36` (`chrono-tz`), `#47` (`wal-kv`), `#49` (`cdc-sync`), and network/storage binary protocols in Stages 6–8.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L1`)**: `argv`, raw binary `stdin`/`stdout`/`stderr`, regular file read, `exit`, `L0` bitwise/integer arithmetic and IEEE-754 `f64`/`f32` bit reinterpretation (`Float64bits`/`Float64frombits` or equivalent bit-cast).
- **Honor-System Guideline**: Implement CBOR framing, indefinite-length assembly, manual IEEE-754 `float16` decoding/encoding, and §4.2 deterministic sorting directly in `cborx`; do not call third-party CBOR/MessagePack/Protobuf libraries.

---

## 3. Exact CLI & Wire Contract

### Subcommands
```text
cbor-codec decode    [--hex] [FILE]
cbor-codec encode    [--hex] [--canonical] [FILE]
cbor-codec from-json [--hex] [FILE]
cbor-codec to-json   [--hex] [FILE]
```
- `[FILE]`: optional input file (`-` or omitted reads `stdin`).
- `--hex`: on `decode` and `to-json`, reads ASCII hex-encoded CBOR bytes (ignoring whitespace); on `encode` and `from-json`, emits lowercase hex + `\n` instead of raw binary bytes.
- Unknown subcommand/flags or invalid `--hex` input → exit `2` (or exit `1` for invalid CBOR payload).

### Subcommand 1: `cbor-codec decode [--hex] [FILE]`
Decodes a single RFC 8949 CBOR data item (rejecting trailing unconsumed bytes!) and emits a **lossless tagged-JSON representation** + `\n`:

| CBOR Item | Tagged JSON Output |
| :--- | :--- |
| Major 0 (Unsigned Int $0..2^{64}-1$) | `{"t": "uint", "v": "<base-10 u64 string>"}` |
| Major 1 (Negative Int $-1..-2^{64}$, value $= -1 - n$) | `{"t": "nint", "v": "<exact decimal string, e.g. \"-1\", \"-18446744073709551616\">"}` |
| Major 2 (Byte String; indefinite chunks concatenated) | `{"t": "bytes", "v": "<lowercase hex>"}` |
| Major 3 (UTF-8 Text String; indefinite chunks concatenated & validated via `#02` `utf8x`) | `{"t": "text", "v": "<string>"}` |
| Major 4 (Array; definite or indefinite) | `{"t": "array", "v": [ ... ]}` |
| Major 5 (Map; definite or indefinite; preserves arbitrary non-string keys!) | `{"t": "map", "v": [ [<key>, <val>], ... ]}` |
| Major 6 (Semantic Tag) | `{"t": "tag", "tag": "<u64 string>", "v": <item>}` |
| Major 7 Simple `20` (`false`) / `21` (`true`) | `{"t": "bool", "v": false}` / `{"t": "bool", "v": true}` |
| Major 7 Simple `22` (`null`) / `23` (`undefined`) | `{"t": "null"}` / `{"t": "undefined"}` |
| Major 7 Other Simple (`0..19`, `32..255`) | `{"t": "simple", "v": <int>}` |
| Major 7 Float (`ai=25` f16, `ai=26` f32, `ai=27` f64) | `{"t": "float", "bits": 16\|32\|64, "v": "<decimal or \"NaN\" / \"Infinity\" / \"-Infinity\" / \"-0\">"}` |

### Strict RFC 8949 Malformed & Security Rejection Rules (MUST exit `1`!)
1. Truncated header, argument, string/byte payload, or unclosed indefinite container (EOF before `0xFF` break).
2. Reserved additional info `28`, `29`, `30`; or `31` (indefinite) on Major Types `0`, `1`, `6`, or standalone `0xFF` outside an indefinite container.
3. Unassigned simple values `24..31` encoded in 2-byte form (`0xF8 0x00..0x1F` is strictly **ill-formed** per RFC 8949 §3.3!).
4. Indefinite-length byte string (`0x5F`) containing a non-definite-bytes chunk, or indefinite text string (`0x7F`) containing a non-definite-text chunk.
5. Invalid UTF-8 bytes in Major Type 3 text string (validated strictly per RFC 3629 via `#02` `utf8x`!).
6. Odd number of items inside an indefinite map (`0xBF`).
7. **Length-Bomb DoS Safety (`DP-08`)**: NEVER pre-allocate `make([]byte, header_len)` before checking `header_len <= remaining_bytes`! A 10-byte input declaring a `0x5BFFFFFFFFFFFFFFFF` ($2^{64}-1$) byte string or array MUST fail immediately with exit `1` and minimal RAM!
8. Container nesting depth `> 512` → exit `1` + `stderr`.

### Subcommand 2: `cbor-codec encode [--hex] [--canonical] [FILE]`
- Reads the tagged JSON schema above and emits RFC 8949 CBOR bytes (or lowercase hex + `\n` with `--hex`).
- Without `--canonical`: uses shortest integer/length argument encoding (`0..23` inline, `24..255` 1B, etc.) and honors `"bits": 16|32|64` for floats.
- With `--canonical` (**RFC 8949 §4.2 Deterministic Encoding**):
  1. Shortest argument encoding for all integers, lengths, and tags (definite-length containers only).
  2. **Preferred shortest float encoding (§4.2.1)**: encode float as `f16` if exact round-trip preserves the `f64` value and sign of `-0.0` (quiet `NaN` always encodes to 3-byte `0xf97e00`!), else `f32` if exact round-trip preserves value, else `f64`.
  3. **Map key ordering (§4.2.1)**: sort map entries by **unsigned bytewise lexicographic order of each key's deterministic CBOR encoding**! Reject duplicate keys in the same map (exit `1`)!

### Subcommand 3 & 4: `cbor-codec from-json` & `cbor-codec to-json`
- `from-json [--hex] [FILE]`: parses RFC 8259 JSON via `#11` `jsonx` and emits RFC 8949 §4.2 deterministic CBOR (JSON integers in `[-2^64, 2^64-1]` with no `.`/`e` encode as Major 0/1; all other numbers encode as shortest IEEE-754 float).
- `to-json [--hex] [FILE]`: decodes CBOR and converts to RFC 8259 JSON (`uint`/`nint`, finite `float`, `text`, `bool`, `null`, `array`, text-keyed `map`); rejects non-JSON CBOR (`bytes`, `undefined`, non-string map keys, `NaN`/`±Inf`, tags, other simple values) with exit `1` + `stderr`.

### Exit Codes
- `0`: Success.
- `1`: Malformed/truncated CBOR, length bomb, depth limit, invalid UTF-8, duplicate canonical map key, or non-JSON CBOR.
- `2`: CLI usage error.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### Manual Bit-Level IEEE-754 `float16` (Binary16) → `float64` Conversion (`DP-05`)
```text
FUNCTION decode_float16(half: u16) -> f64:
    sign = (half >>> 15) & 1          // 1 bit
    exp  = (half >>> 10) & 0x1F       // 5 bits (bias = 15)
    mant = half & 0x03FF              // 10 bits

    IF exp == 0:
        IF mant == 0:
            // Signed zero (+0.0 or -0.0)
            RETURN f64_from_bits(u64(sign) << 63)
        // Subnormal: (-1)^sign * 2^-14 * (mant / 2^10) = (-1)^sign * mant * 2^-24
        val = f64(mant) * 2^-24       // exact in f64!
        RETURN if sign == 1 then -val else val

    IF exp == 31:
        IF mant == 0:
            // +Inf or -Inf
            RETURN f64_from_bits((u64(sign) << 63) | (0x7FF << 52))
        // Quiet NaN
        RETURN f64_from_bits(0x7FF8000000000000)

    // Normal: re-bias exponent from 15 to 1023, shift 10-bit mantissa into top of 52-bit mantissa
    f64_exp  = u64(exp - 15 + 1023)
    f64_mant = u64(mant) << 42
    RETURN f64_from_bits((u64(sign) << 63) | (f64_exp << 52) | f64_mant)
```

### Safe Big-Endian CBOR Head & Length-Bomb Guard
```text
FUNCTION read_head(cur: Cursor) -> Result<(major: u8, ai: u8, arg: u64), Error>:
    IF cur.remaining() < 1: RETURN Err("unexpected EOF")
    ib    = cur.read_byte()
    major = ib >>> 5
    ai    = ib & 0x1F
    IF ai <= 23: RETURN Ok((major, ai, u64(ai)))
    IF ai == 24: RETURN Ok((major, ai, cur.read_be_u8()?))
    IF ai == 25: RETURN Ok((major, ai, cur.read_be_u16()?))
    IF ai == 26: RETURN Ok((major, ai, cur.read_be_u32()?))
    IF ai == 27: RETURN Ok((major, ai, cur.read_be_u64()?))
    IF ai == 31: RETURN Ok((major, ai, 0))          // indefinite marker (caller validates major!)
    RETURN Err("reserved additional info 28..30")

// Before reading Major 2/3 byte/text string of length `arg`:
IF arg > u64(cur.remaining()):
    RETURN Err("CBOR length exceeds remaining input bytes")  // kills 2^64-1 OOM bomb immediately!
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `rfc8949_app_a_ints_strings` | RFC 8949 Appendix A vectors: `0`, `23`, `24`, `1000000`, `18446744073709551615` (`0x1bffffffffffffffff`), `-1`, `-1000`, `-18446744073709551616` (`0x3bffffffffffffffff`), `""`, `"IETF"`, `h'01020304'` | `CanonicalJSON` |
| `conformance` | `rfc8949_float16_32_64` | Official RFC 8949 Appendix A float16/32/64 vectors: `0.0` (`f90000`), `-0.0` (`f98000`), `1.5` (`f93e00`), `65504.0` (`f97bff`), smallest f16 subnormal `5.960464477539063e-8` (`f90001`), `f16 -4.0`, `Infinity` (`f97c00`), `-Infinity` (`f9fc00`), `NaN` (`f97e00`), `f32 100000.0`, `f64 1.1` | `CustomFunc` (numeric/float-bit check) |
| `conformance` | `indefinite_tags_maps` | Indefinite bytes (`5f42010243030405ff`), indefinite UTF-8 text (`7f657374726561646d696e67ff`), nested indefinite array/map, semantic tag `c11a514b67b0` (epoch tag 1), non-string map keys `{1: 2, 3: 4}` | `CanonicalJSON` |
| `conformance` | `canonical_sec42_and_json` | `--canonical` shortest float (`f64 1.5` → `f93e00`, `NaN` → `f97e00`) + RFC 8949 §4.2.1 bytewise map-key sorting (`10`, `100`, `-1`, `"z"`, `"aa"`, `[100]`, `[-1]`, `false`) + `from-json` ↔ `to-json` round-trip | `ExactBytes` / `CanonicalJSON` |
| `adversarial` | `malformed_and_length_bombs` | `0x5BFFFFFFFFFFFFFFFF` ($2^{64}-1$ bytes), `0x9BFFFFFFFFFFFFFFFF` array, `0xF818` invalid 2B simple, `0x1C` reserved ai, `0xFF` bare break, invalid UTF-8 in Major 3, trailing extra byte, odd indefinite map, duplicate canonical map key → ALL exit `1` | `ExitAndNonEmptyStderr` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_dos_depth_1000` | 10 length-bomb / depth-1000 adversarial CBOR payloads | All cleanly exit `1`, `PeakRSS <= M_base + 24 MiB`, timeout `10s` | `DP-08` (no OOM allocation before bounds check) |
| `stress_scaling_20k` | Canonical encode N=2,000 vs 10N=20,000 mixed maps | `ScalingRatio <= 25.0`, `PeakRSS <= M_base + 64 MiB`, timeout `30s` | `DP-05`, `DP-08` |
| `stress_scaling_20k_decode` | Decode N=2,000 vs 10N=20,000 canonical mixed maps | `ScalingRatio <= 25.0`, `PeakRSS <= M_base + 64 MiB`, timeout `30s` | `DP-05`, `DP-08` |

---

## 6. Stdlib Reuse Contract (`cborx`)

Export from `cborx` for `#25–#100`:
- `Value`, `Decode(bytes)`, `Encode(v)`, `EncodeCanonical(v)` (reused in `#47 wal-kv`, `#49 cdc-sync`)
- `DecodeFloat16(u16) -> f64`, `EncodeFloat16(f64) -> (u16, exact bool)`
- Big-endian binary reader/writer helpers (`ReadBE16/32/64`, `WriteBE16/32/64`; reused in `#36 chrono-tz`, `#47 wal-kv`)
