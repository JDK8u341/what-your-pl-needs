# Challenge #30: RFC 8439 ChaCha20-Poly1305 AEAD & Authenticated Binary Box (`aead-box`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#30` / `aead-box` |
| **Stage** | Stage 3 — Binary Codecs, Checksums, Crypto, Compression, PNG, BigInt & AEAD (`#21–#30`, Stage 3 Capstone → **`Progress = 30`**) |
| **Host Primitive Tier** | **`L2`** (OS CSPRNG for default `box-seal` salt & 96-bit nonce; deterministic `--nonce-hex`/`--salt-hex` for RFC/Wycheproof vectors) + `L1` file/argv/stdio |
| **Harness Mode** | `cli-stdio` + `fs-sandbox` |
| **Primary Breakthrough** | Clean-room RFC 8439 ChaCha20 ARX quarter-round stream cipher, Poly1305 $2^{130}-5$ prime-field one-time MAC, AEAD_CHACHA20_POLY1305 with AAD, strict Fail-Closed constant-time authentication (zero unauthenticated plaintext released on tamper!), and HKDF-derived authenticated binary box format |
| **Design Pressures** | `DP-05` (32-bit little-endian word packing, 32-bit block counter increment, Poly1305 `r` key clamping), `DP-14` (Exact 130-bit prime-field modular arithmetic $2^{130}-5$), `DP-06` (Multi-MB AEAD seal/open throughput & bounded memory) |
| **Contributes Stdlib** | `aeadx` — RFC 8439 `ChaCha20Block`, `ChaCha20XOR`, `Poly1305MAC`, `Seal`, `Open`, and `BoxSeal`/`BoxOpen` (reused by `#46 tarbackup` & `#58 Noise_XX`!) |
| **Reuses Stdlib** | `#12` (`clispec`), `#20` (`logx` L2 entropy), `#21` (`binx`), `#23` (`cryptox` HKDF-SHA256 & constant-time equal), `#29` (`bigintx` $2^{130}-5$ arithmetic) |

---

## 1. Objective & Real-World Utility

Build `aead-box`, the Stage 3 capstone (`Progress = 30`) implementing **RFC 8439 ChaCha20-Poly1305 AEAD** and a real-world authenticated binary encryption envelope (`BOX1`, analogous to the cryptographic core of `age`). ChaCha20-Poly1305 is fast and constant-time in pure software without hardware AES-NI, making it the ideal modern cryptographic workhorse for every general-purpose PL and the exact transport cipher reused by `#46 tarbackup` and `#58 Noise_XX`.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L2` + `L1`)**: `L2` OS CSPRNG raw random bytes (for default `box-seal` salt/nonce via `#20 logx`), `L1` file/argv/stdio/exit.
- **Honor-System Guideline**: Implement ChaCha20, Poly1305 ($2^{130}-5$ via `#29 bigintx` or 5×26-bit limb reduction), AEAD_CHACHA20_POLY1305 framing, and `BOX1` key derivation (via `#23 cryptox` HKDF-SHA256 & constant-time compare) yourself in `aeadx`; do not call OpenSSL, libsodium, `golang.org/x/crypto/chacha20poly1305`, `:crypto`, or WebCrypto.

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
aead-box <subcommand> [FLAGS] [FILE]
```
If `FILE` is omitted or `-`, read raw binary input from `stdin`.

### Subcommands

#### 1. `aead-box chacha20 --key-hex <64hex> --nonce-hex <24hex> [--counter <U32>] [--hex] [FILE]`
- Implements **RFC 8439 §2.3–2.4** ChaCha20 stream cipher (32-byte key, 12-byte nonce, 32-bit initial block counter default `1`; bad hex length or counter `> 2^32-1` → exit `2`).
- XORs input bytes with the ChaCha20 keystream starting at `--counter`, writing raw bytes to `stdout` (or lowercase hex + `\n` with `--hex`).
- **Verified RFC 8439 Vectors**:
  - §2.3.2 (64 zero bytes, key `0001..1f`, nonce `000000090000004a00000000`, `--counter 1`):
    `10f1e7e4d13b5915500fdd1fa32071c4c7d1f4c733c068030422aa9ac3d46c4ed2826446079faa0914c2d705d98b02a2b5129cd1de164eb9cbd083e8a2503c4e`
  - §2.4.2 (114-byte Sunscreen plaintext, key `0001..1f`, nonce `000000000000004a00000000`, `--counter 1`):
    `6e2e359a2568f98041ba0728dd0d6981e97e7aec1d4360c20a27afccfd9fae0bf91b65c5524733ab8f593dabcd62b3571639d624e65152ab8f530c359f0861d807ca0dbf500d6a6156a38e088a22b65e52bc514d16ccf806818ce91ab77937365af90bbf74a35be6b40b8eedf2785e42874d`

#### 2. `aead-box poly1305 --key-hex <64hex> [FILE]`
- Implements **RFC 8439 §2.5** Poly1305 one-time MAC (`r` = clamped `key[0..16]`, `s` = `key[16..32]`, prime $p = 2^{130}-5$).
- Emits 32 lowercase hex chars + `\n` to `stdout`.
- **Verified RFC 8439 §2.5.2 Vector**: key `85d6be7857556d337f4452fe42d506a80103808afb0db2fd4abff6af4149f51b`, input `"Cryptographic Forum Research Group"` → **`a8061dc1305136c6c22b8baf0c0127a9\n`**.

#### 3. `aead-box seal --key-hex <64hex> --nonce-hex <24hex> [--aad <STR> | --aad-hex <HEX>] [--hex] [FILE]`
- Implements **RFC 8439 §2.8** `AEAD_CHACHA20_POLY1305`:
  1. Generate 32-byte Poly1305 one-time key `otk = ChaCha20Block(key, nonce, counter=0)[0..32]`.
  2. Encrypt plaintext with `ChaCha20XOR(key, nonce, counter=1, plaintext)`.
  3. Construct `mac_data = aad || pad16(aad) || ciphertext || pad16(ciphertext) || LE64(len(aad)) || LE64(len(ciphertext))` (where `pad16(x)` appends `(16 - (len(x) % 16)) % 16` zero bytes).
  4. `tag = Poly1305(otk, mac_data)`.
  5. Emit `ciphertext || tag` (raw bytes, or lowercase hex + `\n` with `--hex`).
- Passing both `--aad` and `--aad-hex` → exit `2`.
- **Verified RFC 8439 §2.8.2 Vector**: key `8081..9f`, nonce `070000004041424344454647`, AAD `50515253c0c1c2c3c4c5c6c7`, 114-byte Sunscreen plaintext →
  - Ciphertext (114B): `d31a8d34648e60db7b86afbc53ef7ec2a4aded51296e08fea9e2b5a736ee62d63dbea45e8ca9671282fafb69da92728b1a71de0a9e060b2905d6a5b67ecd3b3692ddbd7f2d778b8c9803aee328091b58fab324e4fad675945585808b4831d7bc3ff4def08e4b7a9de576d26586cec64b6116`
  - Tag (16B): **`1ae10b594f09e26a7e902ecbd0600691`**

#### 4. `aead-box open --key-hex <64hex> --nonce-hex <24hex> [--aad <STR> | --aad-hex <HEX>] [--hex] [FILE]`
- Reads `ciphertext || tag(16B)` (decoded from hex if `--hex` passed; `len < 16` → diagnostic to `stderr`, exit `1`).
- **STRICT FAIL-CLOSED CONTRACT**: Recomputes expected tag and compares against trailing 16-byte tag using **constant-time equality (`#23 cryptox`) BEFORE decrypting or emitting a single byte to `stdout`**.
  - On mismatch: **`stdout` MUST be 0 bytes**, diagnostic written to `stderr`, exit `1`!
  - On match: decrypt ciphertext and write exact plaintext bytes to `stdout`, exit `0`.

#### 5. `aead-box box-seal` & `aead-box box-open` (Authenticated `BOX1` Binary Envelope)
```text
aead-box box-seal --secret <STR> [--salt-hex <32hex>] [--nonce-hex <24hex>] [--aad <STR>] [FILE]
aead-box box-open --secret <STR> [--aad <STR>] [FILE]
```
- **Envelope Wire Layout (`48 + N` bytes)**:
  `magic[4] ("BOX1") || salt[16] || nonce[12] || ciphertext[N] || tag[16]`
- **Key Derivation**: `subkey = HKDF-SHA256(ikm=UTF8(secret), salt=salt[16], info="wypn-aead-box-v1", length=32)` via `#23 cryptox`.
- **Header-Bound AAD**: `effective_aad = magic[4] || salt[16] || nonce[12] || UTF8(user_aad)` (authenticates magic, salt, nonce, and user AAD!).
- When `--salt-hex` or `--nonce-hex` is omitted in `box-seal`, draw fresh random bytes from **L2 OS CSPRNG (`#20 logx`)**!
- `box-open`: validates `len >= 48` and `magic == "BOX1"`, derives `subkey`, verifies tag in constant time BEFORE emitting any plaintext (any tamper in magic, salt, nonce, AAD, ciphertext, or tag → **0 bytes on `stdout`**, diagnostic to `stderr`, exit `1`!).

### Exit Codes
- `0`: Success.
- `1`: Tag authentication failure, truncated/malformed ciphertext or `BOX1` header, or file I/O error.
- `2`: Invalid CLI subcommand/flags or bad hex key/nonce/salt length.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### RFC 8439 ChaCha20 Quarter-Round, Block Function & Poly1305 ($2^{130}-5$) (`aeadx`)
```text
FUNCTION quarter_round(s: u32[16], a, b, c, d):
    s[a] = u32(s[a] + s[b]); s[d] = rotl32(s[d] XOR s[a], 16)
    s[c] = u32(s[c] + s[d]); s[b] = rotl32(s[b] XOR s[c], 12)
    s[a] = u32(s[a] + s[b]); s[d] = rotl32(s[d] XOR s[a],  8)
    s[c] = u32(s[c] + s[d]); s[b] = rotl32(s[b] XOR s[c],  7)

FUNCTION chacha20_block(key: Bytes[32], nonce: Bytes[12], counter: u32) -> Bytes[64]:
    init[0..3]  = [0x61707865, 0x3320646e, 0x79622d32, 0x6b206574]   // "expand 32-byte k"
    init[4..11] = le_u32_words(key)
    init[12]    = counter
    init[13..15]= le_u32_words(nonce)
    w = copy(init)
    FOR i = 1 TO 10:                                                 // 20 rounds = 10 double-rounds
        quarter_round(w, 0,4, 8,12); quarter_round(w, 1,5, 9,13)
        quarter_round(w, 2,6,10,14); quarter_round(w, 3,7,11,15)
        quarter_round(w, 0,5,10,15); quarter_round(w, 1,6,11,12)
        quarter_round(w, 2,7, 8,13); quarter_round(w, 3,4, 9,14)
    FOR i = 0 TO 15: w[i] = u32(w[i] + init[i])
    RETURN serialize_le_u32_words(w)

FUNCTION poly1305_mac(key32: Bytes[32], msg: Bytes) -> Bytes[16]:
    r_bytes = copy(key32[0..16])
    r_bytes[3]  &= 15;  r_bytes[7]  &= 15;  r_bytes[11] &= 15;  r_bytes[15] &= 15
    r_bytes[4]  &= 252; r_bytes[8]  &= 252; r_bytes[12] &= 252
    r = bigintx.from_bytes_le(r_bytes)
    s = bigintx.from_bytes_le(key32[16..32])
    p = (1 << 130) - 5                                               // prime 2^130 - 5
    acc = 0
    FOR off = 0 TO len(msg) - 1 STEP 16:
        chunk = msg[off .. min(off + 16, len(msg))]
        n = bigintx.from_bytes_le(chunk || [0x01])                   // append 0x01 high byte!
        acc = ((acc + n) * r) mod p
    acc = acc + s
    RETURN bigintx.to_bytes_le_fixed(acc, 16)                        // low 128 bits mod 2^128
```
*(Note: Languages optimizing for speed may optionally use standard 5×26-bit radix Poly1305 reduction in place of generic `bigintx` mod `p` — both are mathematically identical and 100% clean-room!)*

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `rfc8439_chacha20_vectors` | RFC 8439 §2.3.2 64B block function & §2.4.2 114B Sunscreen encryption exact hex match | `ExactBytes` |
| `conformance` | `rfc8439_poly1305_vector` | RFC 8439 §2.5.2 Poly1305 exact tag `a8061dc1305136c6c22b8baf0c0127a9` + empty message + partial 1..15B blocks | `ExactBytes` |
| `conformance` | `rfc8439_aead_vector_282` | RFC 8439 §2.8.2 full `seal` (exact 114B ciphertext + tag `1ae10b594f09e26a7e902ecbd0600691`) & `open` round-trip | `ExactBytes` |
| `conformance` | `wycheproof_edge_vectors` | Empty plaintext + empty AAD, empty plaintext + non-empty AAD, 16B-aligned AAD & ciphertext (`pad16 == 0`), 15B/17B/63B/64B/65B counter-rollover lengths | `ExactBytes` |
| `conformance` | `box1_hkdf_and_live_l2_csprng` | `box-seal` / `box-open` deterministic (`--salt-hex`/`--nonce-hex`) AND live **L2 CSPRNG** mode (two seals of identical secret+plaintext produce distinct salt/nonce/ciphertexts, both open cleanly!) | `ExactBytes` / `CustomFunc` |
| `adversarial` | `fail_closed_tamper_zero_stdout` | 1-bit flip in ciphertext, 1-bit flip in tag, 1-bit flip in AAD, 1-bit flip in `BOX1` salt/nonce/magic, wrong secret, truncated `<16B`/`<48B` input → **exit `1` AND exact 0 bytes on `stdout`**! | `CustomFunc` |
| `adversarial` | `cli_errors` | Bad hex length for `--key-hex`/`--nonce-hex`/`--salt-hex`, both `--aad` & `--aad-hex`, missing `--nonce-hex` on raw `seal` → exit `2` | `ExitAndNonEmptyStderr` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_aead_2mb_scaling` | AEAD seal/open on N=200 KB vs 10N=2 MB binary payloads | Exact SHA/byte match, `PeakRSS <= M_base + 32 MiB`, `ScalingRatio <= 25.0`, timeout `30s` | `DP-05`, `DP-06`, `DP-14` |
| `stress_box_2mb_scaling` | BOX1 box-seal/box-open on N=200 KB vs 10N=2 MB binary payloads | Exact SHA/byte match, `PeakRSS <= M_base + 32 MiB`, `ScalingRatio <= 25.0`, timeout `30s` | `DP-05`, `DP-06`, `DP-14` |

---

## 6. Stdlib Reuse Contract (`aeadx`)

Export from `aeadx` for `#31–#100`:
- `ChaCha20Block`, `ChaCha20XOR`, `Poly1305MAC`
- `Seal(key, nonce, plaintext, aad)` / `Open(key, nonce, ciphertextAndTag, aad)` — directly reused by `#58` (`Noise_XX` encrypted TCP tunnel)!
- `BoxSeal` / `BoxOpen` — directly reused by `#46` (`tarbackup` encrypted incremental archive)!
