# Challenge #22: Streaming IEEE CRC-32, Castagnoli CRC-32C & Adler-32 (`checksum`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#22` / `checksum` |
| **Stage** | Stage 3 — Binary Codecs, Checksums, Crypto, Compression & BigInt (`#21–#30`) |
| **Host Primitive Tier** | `L1` (`argv`, regular file I/O, raw binary stdio) |
| **Harness Mode** | `cli-stdio` + `fs-sandbox` |
| **Primary Breakthrough** | 32-bit unsigned modular arithmetic & logical right-shift semantics, precomputed 256-entry GF(2) lookup tables, and incremental streaming `Init / Update / Final` hashers |
| **Design Pressures** | `DP-05` (32-bit unsigned wraparound & signed `>>` vs logical `>>>` pitfalls), `DP-06` (Constant-memory streaming over 32 MiB binary inputs & chunk-boundary equivalence) |
| **Contributes Stdlib** | `crcx` — Streaming `CRC32` (IEEE), `CRC32C` (Castagnoli) & `Adler32` |
| **Reuses Stdlib** | `#01` (`coreio`), `#12` (`clispec`), `#21` (`binx`) |

---

## 1. Objective & Real-World Utility

Build `checksum`, a streaming file integrity CLI and reusable checksum library (`crcx`) implementing the three core non-cryptographic integrity algorithms of modern systems:
1. **IEEE 802.3 CRC-32** (used by `#27` Gzip & `#28` PNG)
2. **Castagnoli CRC-32C** (used by `#47` Bitcask WAL & modern storage engines)
3. **RFC 1950 Adler-32** (used by `#27` Zlib)

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L1`)**: `argv`, raw binary `stdin`/`stdout`/`stderr`, regular file read, `exit`, `L0` 32-bit bitwise/integer arithmetic.
- **Honor-System Guideline**: Generate the 256-entry CRC lookup tables and implement the streaming `Update` loops directly in `crcx`; do not call host `hash/crc32`, `hash/adler32`, or `zlib.crc32`.

---

## 3. Exact CLI & Wire Contract

### Subcommands
```text
checksum sum   --alg <crc32|crc32c|adler32> [FILE...]
checksum check --alg <crc32|crc32c|adler32> <MANIFEST_FILE>
```
- `--alg` (required): one of `crc32`, `crc32c`, `adler32`. Missing/unknown `--alg` or unknown subcommand/flags → exit `2` + non-empty `stderr`.

### Canonical Algorithm Specifications
| `--alg` | Specification | Parameters | Check (`""`) | Check (`"123456789"`) |
| :--- | :--- | :--- | :---: | :---: |
| `crc32` | IEEE 802.3 / ISO 3309 / RFC 1952 | Reflected poly `0xEDB88320`, init `0xFFFFFFFF`, xorout `0xFFFFFFFF` | `00000000` | **`cbf43926`** |
| `crc32c` | Castagnoli (iSCSI / WAL) | Reflected poly `0x82F63B78`, init `0xFFFFFFFF`, xorout `0xFFFFFFFF` | `00000000` | **`e3069283`** |
| `adler32` | RFC 1950 §8.2 (Zlib) | `MOD = 65521`, init `s1 = 1, s2 = 0`, out `(s2 << 16) \| s1` | `00000001` | **`091e01de`** (`"Wikipedia"` → **`11e60398`**) |

### Subcommand 1: `checksum sum`
- Zero `FILE` args (or `-`): streams `stdin` in chunks and prints:
  ```text
  <8-lowercase-hex>  -\n
  ```
- One or more `FILE` args: streams each file sequentially (closing each handle immediately after EOF!) and prints:
  ```text
  <8-lowercase-hex>  <ARG>\n
  ```
  preserving exact `<ARG>` string (note **two** ASCII spaces between the 8-char hex digest and `<ARG>`).
- If any file cannot be opened: emit diagnostic naming `<ARG>` to `stderr`, continue hashing remaining files, and exit `1`.

### Subcommand 2: `checksum check`
- Reads `<MANIFEST_FILE>` (or `-` for `stdin`). Ignores blank lines and lines starting with `#` (after trimming leading spaces/tabs).
- Each active line MUST have format `<8-hex-digits><whitespace><path>` (accepts uppercase or lowercase hex; trims trailing `\r\n` or `\n`). Malformed line or empty manifest (0 active entries) → diagnostic to `stderr`, exit `1`.
- For each manifest entry in order, opens `<path>`, streams its checksum, and prints to `stdout`:
  - `<path>: OK\n` if computed digest equals expected (case-insensitive),
  - `<path>: FAILED\n` if computed digest differs,
  - `<path>: MISSING\n` if file cannot be opened.
- Exits `0` iff EVERY entry is `OK`; otherwise emits non-empty failure summary to `stderr` and exits `1`.

### Exit Codes
- `0`: All checksums computed / all manifest entries `OK`.
- `1`: Checksum mismatch, missing file, or malformed manifest.
- `2`: CLI usage error.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### Reflected CRC-32 / CRC-32C 256-Entry Table Construction & Streaming Update
```text
FUNCTION make_crc32_table(reflected_poly: u32) -> Array<u32>[256]:
    table = allocate_u32_array(256)
    FOR i FROM 0 TO 255:
        c: u32 = u32(i)
        FOR bit FROM 0 TO 7:
            IF (c & 1) != 0:
                c = (c >>> 1) XOR reflected_poly   // MUST be unsigned logical right shift!
            ELSE:
                c = c >>> 1
        table[i] = c & 0xFFFFFFFF
    RETURN table

FUNCTION crc32_update(state: u32, table: Array<u32>[256], chunk: Bytes) -> u32:
    // Initial state = 0xFFFFFFFF; finalize returns (state XOR 0xFFFFFFFF) & 0xFFFFFFFF
    c = state
    FOR b IN chunk:
        idx = (c XOR u32(b)) & 0xFF
        c = (c >>> 8) XOR table[idx]
    RETURN c & 0xFFFFFFFF
```

### RFC 1950 Adler-32 with Deferred Modulo Optimization
```text
CONST ADLER_MOD = 65521
CONST NMAX      = 5552   // max bytes before s2 can overflow u32 (largest n s.t. 255*n*(n+1)/2 + (n+1)*(65520) <= 2^32-1)

FUNCTION adler32_update(s1: u32, s2: u32, chunk: Bytes) -> (u32, u32):
    pos = 0
    WHILE pos < len(chunk):
        end = min(len(chunk), pos + NMAX)
        WHILE pos < end:
            s1 = s1 + u32(chunk[pos])
            s2 = s2 + s1
            pos += 1
        s1 = s1 MOD ADLER_MOD
        s2 = s2 MOD ADLER_MOD
    RETURN (s1, s2)
// Final 32-bit value = ((s2 & 0xFFFF) << 16) | (s1 & 0xFFFF)
```

> **Note for Dynamic / `f64`-Numeric PLs**: Mask all 32-bit intermediates with `& 0xFFFFFFFF` and use unsigned logical shift (`>>>`) so bit 31 never sign-extends into negative values!

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `canonical_check_values` | `""` and `"123456789"` across all 3 algs (`cbf43926`, `e3069283`, `091e01de`) + `"Wikipedia"` (`11e60398`) | `ExactBytes` |
| `conformance` | `all_bytes_and_nmax` | Full `0x00..0xFF` bytes + 20,000-byte binary blob crossing `NMAX=5552` Adler-32 modulo boundary (verified against Go reference) | `ExactBytes` |
| `conformance` | `multi_file_and_manifest` | `sum` over 3 files + `check` passing manifest (uppercase & lowercase hex, `#` comments) | `ExactBytes` |
| `adversarial` | `corrupt_missing_bad_manifest` | `check` with 1-bit flipped file (`FAILED`), missing file (`MISSING`), malformed manifest line → exit `1`; bad `--alg` → exit `2` | `ExactBytes` + `ExitAndNonEmptyStderr` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_stream_32mb_crc32` | 32 MiB binary stream through crc32 | Exact 32-bit checksum match, `PeakRSS <= M_base + 24 MiB`, timeout `30s` | `DP-06` (streaming $O(1)$ RAM) |
| `stress_stream_32mb_adler32` | 32 MiB binary stream through adler32 | Exact 32-bit checksum match, `PeakRSS <= M_base + 24 MiB`, timeout `30s` | `DP-06` (streaming $O(1)$ RAM) |
| `stress_scaling_crc32c` | N=2 MiB vs 10N=20 MiB binary stream through crc32c | `ScalingRatio <= 25.0`, timeout `30s` | `DP-05`, `DP-06` (verifies table-driven throughput & linear scaling) |

---

## 6. Stdlib Reuse Contract (`crcx`)

Export from `crcx` for `#23–#100`:
- `CRC32` (IEEE) & `CRC32C` (Castagnoli) streaming `Hasher` (`Init`, `Update`, `Final`) + one-shot helpers (reused in `#27 gzip-deflate`, `#28 png-codec`, `#47 wal-kv`)
- `Adler32` streaming `Hasher` (`Init`, `Update`, `Final`) (reused in `#27 gzip-deflate` Zlib)
