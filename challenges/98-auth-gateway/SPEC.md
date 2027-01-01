# Challenge #98: Zero-Trust Auth & RBAC/ABAC API Gateway (`auth-gateway`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#98` / `auth-gateway` |
| **Stage** | Stage 10 — Language Engineering, Toolchains & Production Capstone (`#91–#100`) |
| **Host Primitive Tier** | `L2+L4+L5` (OS CSPRNG + clocks + TCP sockets + concurrent proxy server) |
| **Harness Mode** | `net-protocol` |
| **Primary Breakthrough** | Pure-language **[RFC 8032 Ed25519](https://www.rfc-editor.org/rfc/rfc8032.html)** digital signatures ($GF(2^{255}-19)$ Edwards curve arithmetic reusing `#29`/`#58` + RFC 6234 SHA-512), **[RFC 7519 JWT](https://www.rfc-editor.org/rfc/rfc7519.html)** (`EdDSA` + constant-time `HS256` with strict `alg` pinning against `alg: "none"` & `EdDSA→HS256` algorithm confusion), **[RFC 6238 TOTP](https://www.rfc-editor.org/rfc/rfc6238.html)**, **OAuth 2.0 Auth Code + PKCE (`S256`)**, pre-auth `#07 pathurl` path normalization defeating RBAC traversal, multi-`kid` rotation, and tamper-evident hash-chained audit logs |
| **Design Pressures** | `DP-02` (Pre-auth URL percent-decoding & dot-segment normalization defeating `/public/../admin/users` and `%2e%2e/admin/users`), `DP-04` (Sanitized `401`/`403` error responses leaking zero internal keys or stack traces), `DP-05` (64-bit SHA-512 + 256-bit $GF(2^{255}-19)$ modular arithmetic & constant-time HMAC comparison), `DP-09` (Concurrent proxy auth enforcement + `#62` rate limiting + graceful drain on stdin EOF/`SIGTERM`) |
| **Contributes Stdlib** | `authgwx` — Ed25519 signer/verifier, JWT `EdDSA`/`HS256` validator, TOTP/PKCE engine, RBAC/ABAC policy evaluator, and hash-chained audit logger (reused by `#100` PlForge Edge Gateway!) |
| **Reuses Stdlib** | `#07` (`pathurl`), `#11` (`jsonx`), `#13` (`tomlx`), `#20` (`logx`), `#21` (`bincodec`), `#23` (`cryptox`), `#29` (`bigintx`), `#56` (`proxyx`), `#58` (`noisex`), `#62` (`resilx`) |

---

## 1. Objective & Real-World Utility

Build `auth-gateway`, a zero-trust authentication, authorization, and reverse-proxy API gateway (`authgwx`) combining `#56` reverse proxying, `#62` rate limiting, `#29`/`#58` $GF(2^{255}-19)$ finite-field math, and pure-language **Ed25519 (RFC 8032)** asymmetric signatures. Authentication gateways fail catastrophically on subtle protocol flaws: `alg: "none"`, `EdDSA -> HS256` key-confusion attacks, path-traversal RBAC bypasses (`/public/../admin`), PKCE code reuse, and TOTP time-window replay. `#98` defeats all 9 CVE-class exploits cleanly.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L2+L4+L5`)**:
  - `L2`: OS CSPRNG (`crypto/rand` raw entropy bytes), wall/monotonic clocks (`#20 logx`), plus `L1` config file reads.
  - `L4+L5`: Raw TCP sockets (`net` via `#56 proxyx`), concurrent connection handling & graceful shutdown.
- **Honor-System Guideline**: Implement RFC 6234 SHA-512, RFC 8032 Ed25519 keygen/sign/verify (over $GF(2^{255}-19)$ reusing `#29`/`#58`), JWT `EdDSA`/`HS256` parsing & strict validation (`#21`, `#23`), RFC 6238 TOTP, OAuth2 PKCE (`S256`), pre-auth path normalization (`#07`), RBAC/ABAC evaluation (`#13`), and hash-chained audit logging yourself in `authgwx`. Do **not** call `crypto/ed25519`, `crypto/sha512`, `OpenSSL`, `libsodium`, or external JWT/OAuth libraries. Zero anti-cheat policing is performed by `wypn`.

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
auth-gateway serve --listen 127.0.0.1:0 --config <POLICY.toml> [--clock-mode system|virtual]
auth-gateway crypto-vec --mode ed25519-sign|ed25519-verify|totp|jwt-verify [FLAGS]
```
Unknown subcommand or invalid config/flags → diagnostic to `stderr`, exit `2`.

### Server Lifecycle & Graceful Shutdown
- On `serve --listen 127.0.0.1:0`: binds listener, prints `READY 127.0.0.1:<port>\n` (flushed) to `stdout`, logs structured events to `stderr`.
- **Cross-Platform Graceful Shutdown**: Treats **stdin EOF** (in addition to `SIGTERM`/`SIGINT`) as a graceful shutdown trigger: stops accepting new connections, drains in-flight requests, flushes hash-chained audit log, and exits `0`.
- When `--clock-mode virtual` is enabled, exposes `POST /_clock/advance {"ms": <delta>}` (restricted to control endpoint) for deterministic `exp`/`nbf`/TOTP window testing.

### Endpoints & Security Policy Contract
1. **Authentication & Token Endpoints**:
   - `GET /oauth/authorize?client_id=...&redirect_uri=...&code_challenge=...&code_challenge_method=S256&scope=...&user=...` → issues single-use Authorization Code.
   - `POST /oauth/token` (`code`, `code_verifier`, optional `totp_code`) → validates `BASE64URL(SHA256(code_verifier)) == code_challenge`, rejects replayed/used codes, verifies RFC 6238 TOTP (rejecting expired or already-used step codes within window!), issues `EdDSA` (or `HS256`) JWT with `kid`, `iss`, `aud`, `sub`, `roles`, `iat`, `nbf`, `exp`.
   - `POST /_admin/rotate-key` (or config reload) → adds new active `kid` while preserving/revoking previous `kid`s per policy.
   - `GET /audit/log` → returns `{"records":[...],"valid":true|false}` in chronological order. Each record has a zero-based integer `seq`, integer `ts_unix`, string `event`, `subject`, `path`, integer HTTP `status`, and lowercase hex `prev_sha256` and `entry_sha256`. The initial previous hash is 64 ASCII zeroes. Hash the UTF-8 bytes of `prev_sha256|seq|ts_unix|event|subject|path|status` (literal pipes, integers in decimal without padding, no newline) with SHA-256. Each later record carries the preceding entry hash.
2. **Zero-Trust Proxy & 9 CVE Hardening Rules**:
   Before evaluating RBAC/ABAC rules in `<POLICY.toml>` and forwarding to upstream via `#56 proxyx`:
   - **Rule 1 (`alg: "none"`)**: Reject any JWT with `alg == "none"` (`401`).
   - **Rule 2 (`EdDSA -> HS256` Algorithm Confusion)**: Each key `kid` has an explicit pinned algorithm (`"EdDSA"` or `"HS256"`). Verification MUST check `header.alg == key.pinned_alg` BEFORE checking signature; using an Ed25519 public key as an `HS256` HMAC secret MUST return `401`!
   - **Rule 3 (Signature / `kid` Integrity)**: Bit-flipped signature, tampered payload, unknown `kid`, or revoked `kid` → `401`.
   - **Rule 4 (`exp` / `nbf`)**: Reject expired `now >= exp + skew` or future `now + skew < nbf` → `401`.
   - **Rule 5 (`iss` / `aud`)**: Reject missing or mismatched `iss`/`aud` → `401`.
   - **Rule 6 (Path Traversal RBAC Bypass)**: Normalize request path via `#07 pathurl` (decoding `%2e%2e`, resolving `..`, collapsing `//`) **BEFORE** RBAC/ABAC route matching so `/public/../admin/users` and `/%2e%2e/admin/users` resolve to `/admin/users` and are denied (`403`)!
   - **Rule 7 (PKCE Enforcement)**: Wrong `code_verifier` or second use of Authorization Code → `401`/`400`.
   - **Rule 8 (TOTP Anti-Replay)**: Wrong/expired TOTP or same-step replay → `401`.
   - **Rule 9 (Error Hygiene)**: `401`/`403` JSON error responses never contain keys, HMAC secrets, stack traces, or internal upstream addresses.

### Exit Codes
- `0`: Clean shutdown (`serve`) or valid vector (`crypto-vec`).
- `1`: Signature verification failure (`crypto-vec`), startup bind/config error, or fatal I/O error.
- `2`: Invalid CLI flags/arguments.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### RFC 8032 Ed25519 & Pinned-Alg JWT Verification (`authgwx`)
```text
// Ed25519 over twisted Edwards curve -x^2 + y^2 = 1 + d*x^2*y^2 mod p (p = 2^255 - 19):
// Reuse 256-bit mod-p field arithmetic (#29/#58) + pure RFC 6234 SHA-512 (64-bit limbs).
FUNCTION ed25519_sign(sk_seed32: Bytes, msg: Bytes) -> Bytes64:
    h = sha512(sk_seed32)
    a = clamp_scalar(h[0..32]); prefix = h[32..64]
    A_enc = point_encode(scalar_mul_base(a))
    r = sha512_mod_L(prefix || msg)
    R_enc = point_encode(scalar_mul_base(r))
    k = sha512_mod_L(R_enc || A_enc || msg)
    S = (r + k * a) mod L                        // L = 2^252 + 27742317777372353535851937790883648493
    RETURN R_enc || encode_u256_le(S)

FUNCTION ed25519_verify(pk32: Bytes, msg: Bytes, sig64: Bytes) -> bool:
    A = point_decode(pk32); R = point_decode(sig64[0..32]); S = decode_u256_le(sig64[32..64])
    IF NOT valid(A) OR NOT valid(R) OR S >= L: RETURN false
    k = sha512_mod_L(sig64[0..32] || pk32 || msg)
    RETURN point_equal(scalar_mul_base(S), point_add(R, scalar_mul(A, k)))

FUNCTION verify_jwt_strict(token: String, keyring, expected_iss, expected_aud, now) -> Result<Claims, HttpErr>:
    (hdr_b64, pay_b64, sig_b64) = split_3_parts(token)
    hdr = json.parse(b64url_decode(hdr_b64))
    IF hdr.alg == "none" OR hdr.kid == NONE: RETURN Err(401)
    key = keyring.lookup_active(hdr.kid)         // rejects unknown or revoked kid!
    IF key == NONE OR hdr.alg != key.pinned_alg: // DEFEATS EdDSA -> HS256 confusion!
        RETURN Err(401)
    signing_input = hdr_b64 + "." + pay_b64
    sig = b64url_decode(sig_b64)
    IF key.pinned_alg == "HS256":
        IF NOT constant_time_eq(hmac_sha256(key.secret, signing_input), sig): RETURN Err(401)
    ELSE IF key.pinned_alg == "EdDSA":
        IF NOT ed25519_verify(key.pubkey, signing_input, sig): RETURN Err(401)
    // Validate exp, nbf, iss, aud, then normalize URL path BEFORE RBAC/ABAC evaluation!
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `auth_rfc8032_totp_jwt_vectors` | `crypto-vec` passes official **RFC 8032 Ed25519** sign/verify vectors, **RFC 6238 TOTP** SHA-1/SHA-256 vectors, and **RFC 7519 JWT** vectors | `CanonicalJSON` / `ExactBytes` |
| `conformance` | `auth_oauth2_pkce_totp_and_key_rotation` | Full OAuth2 Authorization Code + PKCE `S256` + TOTP → `EdDSA` & `HS256` JWT → authorized upstream access, `kid` rotation, and audit log hash-chain verification (`net-protocol`) | `CustomRun` (`net-protocol`) |
| `adversarial` | `auth_9_cve_penetration_suite` | Launch all **9 CVE attacks** (`alg: "none"`, `EdDSA→HS256` confusion, bit-flip/revoked `kid`, expired `exp`/future `nbf`, `aud`/`iss` mismatch, `/public/../admin/users` & `%2e%2e/admin/users` traversal, wrong/replayed PKCE, replayed TOTP, error secret leakage): assert `401`/`403` on all 9 and **`0` unauthorized hits** on mock upstream! | `CustomRun` (`net-protocol`) |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_ed25519_auth_throughput` | Concurrent clients performing `N=50` vs `10N=500` authenticated `EdDSA` JWT + RBAC requests through gateway + graceful stdin-EOF/SIGTERM shutdown | `0` failed valid requests, clean audit chain, `PeakRSS <= M_base + 48 MiB`, `ScalingRatio <= 25.0`, timeout `45s` | `DP-02`, `DP-05`, `DP-09` |

---

## 6. Stdlib Reuse Contract (`authgwx`)

Export from `authgwx` for `#99–#100`:
- `Ed25519Keypair`, `Ed25519Sign`, `Ed25519Verify`
- `VerifyJWT`, `SignJWT`, `VerifyTOTP`, `VerifyPKCE`
- `AuthMiddleware` / `ServeGateway` (reused directly by `#100 plforgex` Edge Gateway!)
