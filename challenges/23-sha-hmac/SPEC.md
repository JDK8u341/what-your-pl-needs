# Challenge #23: FIPS 180-4 SHA-256, RFC 4231 HMAC & RFC 5869 HKDF (`sha-hmac`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#23` / `sha-hmac` |
| **Stage** | Stage 3 — Binary Codecs, Checksums, Crypto, Compression & BigInt (`#21–#30`) |
| **Host Primitive Tier** | `L1` (`argv`, regular file I/O, raw binary stdio) |
| **Harness Mode** | `cli-stdio` + `fs-sandbox` |
| **Primary Breakthrough** | Cryptographic bit-rotation (`ROTR`), 512-bit block padding with 64-bit big-endian bit-length encoding, 64-round 32-bit wrapping state compression, HMAC/HKDF construction, and constant-time MAC verification |
| **Design Pressures** | `DP-05` (32-bit unsigned wrapping addition mod $2^{32}$, big-endian word packing, 55/56/63/64-byte padding spillover boundaries), `DP-06` (Constant-memory streaming over 16 MiB inputs) |
| **Contributes Stdlib** | `cryptox` — Streaming SHA-256, HMAC-SHA256, HKDF-SHA256 (`Extract`/`Expand`/`Derive`) & `ConstantTimeEqual` |
| **Reuses Stdlib** | `#01` (`coreio`), `#12` (`clispec`), `#21` (`binx`) |

---

## 1. Objective & Real-World Utility

Build `sha-hmac`, a clean-room cryptographic integrity, message authentication, and key derivation toolkit + standard library module (`cryptox`) implementing **NIST FIPS 180-4 SHA-256**, **RFC 4231 HMAC-SHA256**, **RFC 5869 HKDF-SHA256**, and constant-time MAC equality comparison. `cryptox` directly powers `#28` (`png-codec`), `#30` (`aead-box`), `#42` (`fs-snap`), `#43` (`minibuild`), `#46` (`tarbackup`), `#49` (`cdc-sync`), `#58` (`Noise_XX`), `#78` (`git`), and `#98` (JWT/Auth).

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L1`)**: `argv`, raw binary `stdin`/`stdout`/`stderr`, regular file read, `exit`, `L0` 32/64-bit integer & bitwise arithmetic.
- **Honor-System Guideline**: Implement the SHA-256 compression function, padding, HMAC, HKDF, and constant-time compare directly in `cryptox`; do not delegate to `crypto/sha256`, `crypto/hmac`, OpenSSL, Python's `hashlib`, or BEAM `:crypto`.

---

## 3. Exact CLI & Wire Contract

### Subcommands
```text
sha-hmac sha256      [FILE...]
sha-hmac check       <MANIFEST_FILE>
sha-hmac hmac        --key-hex <HEX> [FILE]
sha-hmac verify-hmac --key-hex <HEX> --tag-hex <HEX> [FILE]
sha-hmac hkdf        --ikm-hex <HEX> [--salt-hex <HEX>] [--info-hex <HEX>] --len <L>
```
- Unknown subcommand/flags, invalid hex in `--key-hex`/`--tag-hex`/`--ikm-hex`/`--salt-hex`/`--info-hex`, or missing required flags → exit `2` + non-empty `stderr`.

### Subcommand Details
1. **`sha-hmac sha256 [FILE...]`**
   - Zero files (or `-`): streams `stdin`, outputs `<64-lowercase-hex>  -\n`.
   - One or more files: streams each file sequentially (closing each handle immediately!), outputs `<64-lowercase-hex>  <ARG>\n`. Missing file → `stderr`, continues remaining files, exits `1`.
2. **`sha-hmac check <MANIFEST_FILE>`**
   - Reads `<MANIFEST_FILE>` (`-` for `stdin`); ignores blank lines and `#` comments; expects `<64-hex><whitespace><path>`.
   - Prints `<path>: OK\n` / `FAILED\n` / `MISSING\n` per line. Exits `0` iff all entries are `OK` and count $\ge 1$; otherwise `stderr` summary + exit `1`.
3. **`sha-hmac hmac --key-hex <HEX> [FILE]`**
   - Computes **RFC 2104 / RFC 4231 HMAC-SHA256** of raw message bytes from `FILE` (or `-`/omitted `stdin`) using raw key decoded from `--key-hex` (empty `""` is valid 0-byte key; keys `> 64` bytes are hashed first via SHA-256 per RFC 2104 §2!).
   - Prints `<64-lowercase-hex>\n`, exits `0`.
4. **`sha-hmac verify-hmac --key-hex <HEX> --tag-hex <HEX> [FILE]`**
   - Recomputes HMAC-SHA256 and compares against decoded `--tag-hex` using **constant-time byte comparison** (length `!= 32` bytes or any byte mismatch fails).
   - Valid: prints `OK\n`, exits `0`. Invalid: prints `0` bytes to `stdout`, diagnostic to `stderr`, exits `1`.
5. **`sha-hmac hkdf --ikm-hex <HEX> [--salt-hex <HEX>] [--info-hex <HEX>] --len <L>`**
   - Computes **RFC 5869 HKDF-SHA256**:
     - If `--salt-hex` is omitted or `""`, salt defaults to 32 zero bytes (`0x00 * 32`) per RFC 5869 §2.2.
     - `PRK = HMAC-SHA256(salt, ikm)`
     - `--len L`: must satisfy `1 <= L <= 255 * 32` (`8160`); `L == 0` or `L > 8160` → exit `1` + `stderr` (negative/non-integer → exit `2`).
     - `OKM = HKDF-Expand(PRK, info, L)`
   - Emits exact 2 lines to `stdout` (verifying BOTH stages against RFC 5869 Appendix A!):
     ```text
     prk=<64-lowercase-hex>
     okm=<2*L-lowercase-hex>
     ```

### Exit Codes
- `0`: Success / MAC verified / all manifest entries `OK`.
- `1`: Verification mismatch, missing file, malformed manifest, or `hkdf` length out of RFC 5869 range (`0` or `> 8160`).
- `2`: CLI usage or invalid hex syntax error.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### FIPS 180-4 SHA-256 Block Compression & Padding
```text
CONST H0[8] = [
    0x6a09e667, 0xbb67ae85, 0x3c6ef372, 0xa54ff53a,
    0x510e527f, 0x9b05688c, 0x1f83d9ab, 0x5be0cd19
]
// K[0..63]: first 32 bits of fractional parts of cube roots of first 64 primes
// (0x428a2f98, 0x71374491, ..., 0xc67178f2)

FUNCTION rotr32(x: u32, n: int) -> u32:
    RETURN ((x >>> n) | (x << (32 - n))) & 0xFFFFFFFF

FUNCTION sha256_compress(h: u32[8], block: byte[64]) -> u32[8]:
    w = allocate_u32_array(64)
    FOR i FROM 0 TO 15:
        w[i] = (u32(block[4*i]) << 24) | (u32(block[4*i+1]) << 16) | (u32(block[4*i+2]) << 8) | u32(block[4*i+3])
    FOR i FROM 16 TO 63:
        s0 = rotr32(w[i-15], 7) XOR rotr32(w[i-15], 18) XOR (w[i-15] >>> 3)
        s1 = rotr32(w[i-2], 17) XOR rotr32(w[i-2], 19)  XOR (w[i-2] >>> 10)
        w[i] = (w[i-16] + s0 + w[i-7] + s1) & 0xFFFFFFFF

    (a, b, c, d, e, f, g, hh) = (h[0], h[1], h[2], h[3], h[4], h[5], h[6], h[7])
    FOR i FROM 0 TO 63:
        S1   = rotr32(e, 6) XOR rotr32(e, 11) XOR rotr32(e, 25)
        ch   = (e & f) XOR ((NOT e) & g)
        tmp1 = (hh + S1 + ch + K[i] + w[i]) & 0xFFFFFFFF
        S0   = rotr32(a, 2) XOR rotr32(a, 13) XOR rotr32(a, 22)
        maj  = (a & b) XOR (a & c) XOR (b & c)
        tmp2 = (S0 + maj) & 0xFFFFFFFF
        hh = g; g = f; f = e; e = (d + tmp1) & 0xFFFFFFFF
        d = c;  c = b; b = a; a = (tmp1 + tmp2) & 0xFFFFFFFF

    RETURN [(h[0]+a)&M, (h[1]+b)&M, (h[2]+c)&M, (h[3]+d)&M,
            (h[4]+e)&M, (h[5]+f)&M, (h[6]+g)&M, (h[7]+hh)&M]   // M = 0xFFFFFFFF

FUNCTION sha256_finalize(state) -> byte[32]:
    total_bits: u64 = state.total_bytes * 8
    // Append 0x80, then 0x00 bytes until (buf_len == 56) — spills to a 2nd block if buf_len >= 56!
    sha256_update(state, [0x80])
    pad_zeros = (56 - state.buf_len) MOD 64
    IF pad_zeros < 0: pad_zeros += 64
    sha256_update(state, zeros(pad_zeros))
    sha256_update(state, encode_u64_big_endian(total_bits))
    RETURN encode_u32x8_big_endian(state.h)
```

### HMAC-SHA256, HKDF-SHA256 & Constant-Time Equality
```text
FUNCTION hmac_sha256(key: Bytes, msg_reader) -> byte[32]:
    k = if len(key) > 64 then sha256_bytes(key) else key
    k_pad = k + zeros(64 - len(k))
    ipad  = [b XOR 0x36 FOR b IN k_pad]
    opad  = [b XOR 0x5C FOR b IN k_pad]
    inner = sha256_stream(ipad, msg_reader)
    RETURN sha256_bytes(opad + inner)

FUNCTION hkdf_expand(prk: byte[32], info: Bytes, L: int) -> Bytes:
    n = ceil(L / 32)       // 1..255
    t = empty_bytes()
    okm = empty_bytes()
    FOR counter FROM 1 TO n:
        t = hmac_sha256_bytes(prk, t + info + [byte(counter)])
        okm = okm + t
    RETURN okm[0 .. L]

FUNCTION constant_time_equal(a: Bytes, b: Bytes) -> bool:
    IF len(a) != len(b): RETURN false
    diff: byte = 0
    FOR i FROM 0 TO len(a) - 1:
        diff = diff | (a[i] XOR b[i])
    RETURN diff == 0
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `nist_sha256_basic` | `""` (`e3b0c442...`), `"abc"` (`ba7816bf...`), `"abcdbcdecdefdefgefghfghighijhijkijkljklmklmnlmnomnopnopq"` (56 bytes — exact 2-block spillover!) | `ExactBytes` |
| `conformance` | `sha256_block_boundaries` | Exact lengths `55`, `56`, `63`, `64`, `65`, `119`, `120` bytes + 1,000,000 `'a'`s (`cdc76e5c9914fb9281a1c7e284d73e67f1809a48a497200e046d39ccc7112cd0`) | `ExactBytes` |
| `conformance` | `rfc4231_hmac_cases_1_to_7` | ALL 7 official **RFC 4231** HMAC-SHA256 Test Cases (incl. Case 6 & 7 with 131-byte keys `> 64B`!) | `ExactBytes` |
| `conformance` | `rfc5869_hkdf_cases_1_to_3` | ALL 3 official **RFC 5869 Appendix A** HKDF-SHA256 Test Cases (verifying both `prk` and `okm`!) | `ExactBytes` |
| `conformance` | `verify_hmac_and_check` | `verify-hmac` pass (`OK`, exit `0`), 1-bit flipped tag fail (exit `1`), and `check` manifest pass/fail | `ExactBytes` / `ExitAndNonEmptyStderr` |
| `adversarial` | `hkdf_bounds_and_bad_hex` | `hkdf --len 0` and `--len 8161` → exit `1`; invalid hex `--key-hex zz` → exit `2` | `ExitAndNonEmptyStderr` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_stream_16mb` | 16 MiB binary stream through `sha256` | Exact NIST-verified SHA-256, `PeakRSS <= M_base + 24 MiB`, timeout `30s` | `DP-06` (streaming $O(1)$ RAM) |
| `stress_scaling` | $N = 1\text{ MiB}$ vs $10N = 10\text{ MiB}$ binary stream through `sha256` | `ScalingRatio <= 25.0`, timeout `30s` | `DP-05`, `DP-06` |

---

## 6. Stdlib Reuse Contract (`cryptox`)

Export from `cryptox` for `#24–#100`:
- `SHA256` streaming hasher (`Init`, `Update`, `Final`) + `SHA256Sum(bytes)` (reused in `#28`, `#30`, `#42`, `#43`, `#46`, `#49`, `#58`, `#69`, `#78`, `#98`)
- `HMACSHA256(key, msg)`, `HKDFExtract`, `HKDFExpand`, `HKDFDerive` (reused in `#30`, `#46`, `#58`, `#98`)
- `ConstantTimeEqual(a, b)` (reused in `#30`, `#58`, `#98`)
