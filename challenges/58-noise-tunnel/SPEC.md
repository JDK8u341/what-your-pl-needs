# Challenge #58: X25519 ECDH & `Noise_XX` Encrypted TCP Tunnel (`noise-tunnel`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#58` / `noise-tunnel` |
| **Stage** | Stage 6 — Networking, Wire Protocols & Secure Channels (`#51–#60`) |
| **Host Primitive Tier** | `L2+L4` (`L2` CSPRNG for ephemeral keys; `L4` TCP sockets) |
| **Harness Mode** | `net-protocol` + `cli-stdio` |
| **Primary Breakthrough** | **RFC 7748 X25519 Elliptic Curve Diffie-Hellman** ($GF(2^{255}-19)$ constant-time 255-step Montgomery ladder + Fermat inversion) integrated into **Noise Protocol Framework Rev 34 (`Noise_XX_25519_ChaChaPoly_SHA256`)** 3-message mutually-authenticated forward-secret handshake (`-> e`, `<- e, ee, s, es`, `-> s, se`), `CipherState`/`SymmetricState` key evolution & `Rekey`, and length-prefixed encrypted TCP tunneling |
| **Design Pressures** | `DP-05` (Exact 255-bit modular arithmetic mod $2^{255}-19$, clamping, constant-time `cswap`, and low-order all-zero point rejection), `DP-08` (2-byte big-endian length-prefixed encrypted Noise transport frames over fragmented TCP), `DP-14` (Tight X25519 scalar-mult & 1 MiB AEAD tunnel loop within `<= 15s` even for interpreted runtimes) |
| **Contributes Stdlib** | `noisex` — RFC 7748 X25519 ECDH, `Noise_XX_25519_ChaChaPoly_SHA256` handshake/transport state machine, and encrypted TCP tunnel (reused by `#98`, `#100`) |
| **Reuses Stdlib** | `#21` (`binx`), `#23` (`cryptox`), `#24` (`cborx`), `#29` (`bigintx`), `#30` (`aeadx`), `#52` (`http1x`) |

---

## 1. Objective & Real-World Utility

Build `noise-tunnel`, a modern cryptographic transport library (`noisex`) and CLI implementing **RFC 7748 X25519** and **`Noise_XX_25519_ChaChaPoly_SHA256`** (the handshake powering WireGuard, Lightning Network, and libp2p). Reusing `#23` (SHA-256/HKDF), `#29` (multi-limb arithmetic), and `#30` (ChaCha20-Poly1305 AEAD), `noise-tunnel` provides deterministic vector subcommands (`x25519`, `noise-test`) for RFC 7748 & `cacophony`/`snow` conformance testing, plus live `listen` and `dial` encrypted TCP tunnel modes with fail-closed authentication. `noisex` is reused directly by `#98` (`auth-gateway`) and `#100` (`plforge`).

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L2+L4`)**: `argv`, `stdin`/`stdout`/`stderr`, `L2` OS CSPRNG raw entropy (for generating ephemeral/static keys when not supplied), `L4` TCP sockets.
- **Honor-System Guideline**: Implement $GF(2^{255}-19)$ field arithmetic, the X25519 Montgomery ladder, and the Noise `SymmetricState`/`CipherState`/`HandshakeState` (`Noise_XX_25519_ChaChaPoly_SHA256`) yourself in `noisex` atop `#23`/`#29`/`#30`; do not call OpenSSL, libsodium, BoringSSL, `crypto/ecdh`, or `golang.org/x/crypto/curve25519`.

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
noise-tunnel x25519     --scalar <HEX64> --u <HEX64> [--iters <N>]
noise-tunnel noise-test <VECTOR_JSON>
noise-tunnel listen     --listen <HOST:PORT> --static-priv <HEX64> [--echo]
noise-tunnel dial       --server <HOST:PORT> --static-priv <HEX64> [--peer-static <HEX64>]
```
Invalid flags or invalid 64-hex key length → diagnostic to `stderr`, exit `2`.

### Subcommand 1: `noise-tunnel x25519`
- Computes RFC 7748 `X25519(scalar, u)` (applying bit-clamping `k[0] &= 248; k[31] &= 127; k[31] |= 64` and masking bit 255 of `u`: `u[31] &= 127`).
- For `--iters N` (default `1`; RFC 7748 also defines `N = 1000`): loops `k_new = X25519(k, u); u = k; k = k_new`? Exact RFC 7748 §5.2 iterative test: start with `k = u = init`, each step `r = X25519(k, u); u = k; k = r`.
- If the final 32-byte shared secret is all zeros (`0x00 * 32`, low-order point check per RFC 7748 §6.1), emit `{"shared":"00...","all_zero":true}\n` (or in handshake reject immediately!).
- Emits Canonical JSON: `{"shared":"<64-hex>","all_zero":false}\n`, exit `0`.

### Subcommand 2: `noise-tunnel noise-test <VECTOR_JSON>`
- Accepts a JSON vector (compatible with `cacophony`/`snow` format):
  `{"protocol":"Noise_XX_25519_ChaChaPoly_SHA256","init_prologue":"<hex>","init_static":"<hex>","init_ephemeral":"<hex>","resp_static":"<hex>","resp_ephemeral":"<hex>","messages":[{"payload":"<hex>"}, ...]}`.
- Runs both initiator and responder step-by-step (3 handshake messages `-> e`, `<- e, ee, s, es`, `-> s, se`, followed by transport messages and optional `"rekey": true` flags).
- Emits Canonical JSON `{"handshake_hash":"<hex>","ciphertexts":["<hex>", ...],"plaintexts":["<hex>", ...]}` to `stdout`, exit `0` (or exit `1` on AEAD decryption/auth failure).

### Subcommands 3 & 4: `listen` & `dial` (Live Encrypted TCP Tunnel)
- **Wire Framing**: Every Noise handshake AND transport message over TCP is framed with a **2-byte big-endian unsigned length prefix** `[len:u16_be | msg_bytes]` (max Noise message `65535` bytes; plaintext chunk size `<= 65519` bytes).
- **`listen --listen 127.0.0.1:0 --static-priv <HEX64> [--echo]`**:
  - Prints **`READY 127.0.0.1:<port>\n`** (flushed) to `stdout`.
  - Performs `Noise_XX` responder handshake (`<- e`, `-> e, ee, s, es`, `<- s, se`); rejects low-order all-zero DH outputs or failed AEAD tags fail-closed by closing the socket immediately with zero plaintext emitted!
  - In `--echo` mode, decrypts each incoming transport frame and echoes the plaintext back encrypted on the responder->initiator `CipherState` until peer closes or fails auth.
  - On **stdin EOF** OR **`SIGTERM`/`SIGINT`**, closes listener/sessions gracefully and exits **`0`**.
- **`dial --server <HOST:PORT> --static-priv <HEX64> [--peer-static <HEX64>]`**:
  - Connects to `--server`, performs `Noise_XX` initiator handshake; if `--peer-static` is specified, verifies responder's authenticated static public key equals `--peer-static` (mismatch → fail-closed abort, exit `1`!).
  - Streams `stdin` in `<= 16384`-byte encrypted frames (`--echo` round-trip reads echoed frames back to `stdout` when `--echo` is set, or sends until `stdin` EOF and reads until peer EOF!).
  - Any 1-bit ciphertext tamper, replayed/reordered nonce, or premature truncation fails closed with diagnostic to `stderr` and exits **`1`**.

### Exit Codes
- `0`: Success.
- `1`: AEAD tag failure, low-order DH output, peer key mismatch, truncated frame, or socket error.
- `2`: Invalid CLI subcommand or key format.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### Constant-Time X25519 Montgomery Ladder ($GF(2^{255}-19)$) & `Noise_XX`
```text
// Field GF(2^255 - 19): represent element as 16-limb or 5-limb (radix 2^51) or BigInt (#29)
// Using 5 x u64 (radix 2^51) or 10 x i64 (radix 2^25.5) makes DP-14 10x faster than generic BigInt!
FUNCTION x25519(k_bytes: Bytes32, u_bytes: Bytes32) -> Bytes32:
    k = copy(k_bytes)
    k[0] &= 248; k[31] &= 127; k[31] |= 64      // RFC 7748 clamping
    u = copy(u_bytes); u[31] &= 127              // mask unused top bit 255

    x_1 = fe_from_bytes(u)
    x_2 = FE_ONE; z_2 = FE_ZERO
    x_3 = x_1;    z_3 = FE_ONE
    swap: u64 = 0

    FOR t = 254 DOWNTO 0:
        k_t = u64((k[t >> 3] >> (t & 7)) & 1)
        swap ^= k_t
        cswap(&x_2, &x_3, swap)                  // constant-time conditional swap!
        cswap(&z_2, &z_3, swap)
        swap = k_t

        A  = fe_add(x_2, z_2);  AA = fe_sq(A)
        B  = fe_sub(x_2, z_2);  BB = fe_sq(B)
        E  = fe_sub(AA, BB)
        C  = fe_add(x_3, z_3);  D  = fe_sub(x_3, z_3)
        DA = fe_mul(D, A);      CB = fe_mul(C, B)
        x_3 = fe_sq(fe_add(DA, CB))
        z_3 = fe_mul(x_1, fe_sq(fe_sub(DA, CB)))
        x_2 = fe_mul(AA, BB)
        z_2 = fe_mul(E, fe_add(AA, fe_mul_const(E, 121665)))

    cswap(&x_2, &x_3, swap)
    cswap(&z_2, &z_3, swap)
    res = fe_mul(x_2, fe_pow_p_minus_2(z_2))     // Fermat inversion: z_2^(2^255 - 21)
    RETURN fe_to_bytes(res)

// Noise_XX_25519_ChaChaPoly_SHA256 Handshake:
//   Initialize SymmetricState with protocol_name = "Noise_XX_25519_ChaChaPoly_SHA256" (32B <= 32B -> h = pad32(name), ck = h)
//   MixHash(prologue)
//   Msg 1 (I -> R): e (MixHash(e.pub)), EncryptAndHash(payload1)
//   Msg 2 (R -> I): e (MixHash(e.pub)), ee (MixKey(DH(re, ie))), s (EncryptAndHash(rs.pub)), es (MixKey(DH(rs, ie))), EncryptAndHash(payload2)
//   Msg 3 (I -> R): s (EncryptAndHash(is.pub)), se (MixKey(DH(is, re))), EncryptAndHash(payload3)
//   (c_send, c_recv) = Split() via HKDF-SHA256(ck, "")
//   Reject ANY DH returning 32 zero bytes!
//   Every transport frame increments 64-bit nonce (n=0,1,...) in little-endian at bytes [4..12] of 12-byte ChaChaPoly nonce (#30).
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `rfc7748_x25519_official_vectors` | Tests RFC 7748 §5.2 test vectors (Alice/Bob scalar mult, 1-step & 1,000-step iterative vectors) and low-order all-zero point detection | `CanonicalJSON` |
| `conformance` | `noise_xx_cacophony_snow_vectors` | Executes full `Noise_XX_25519_ChaChaPoly_SHA256` JSON vector including prologue, 3-step handshake, transport messages, and `Rekey`, verifying byte-exact `handshake_hash` and ciphertexts | `CanonicalJSON` |
| `conformance` | `live_encrypted_echo_tunnel` | Spawns `listen --echo` (`READY 127.0.0.1:<port>`) and connects independent reference `Noise_XX` peer (and `dial`), echoing 128 KB stream with `--peer-static` verification | `CustomFunc` |
| `adversarial` | `one_bit_tamper_replay_and_wrong_key` | Proxy between peer and `listen` flips 1 bit in handshake Msg 2, 1 bit in transport ciphertext, replays an earlier frame (wrong nonce!), and tests `--peer-static` mismatch → all fail closed with exit `1` and zero plaintext output | `CustomFunc` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_x25519_1000_iters_and_1mb_tunnel` | (a) RFC 7748 `x25519 --iters 1000` (2,000 scalar mults) + (b) `N=100 KB` vs `10N=1 MB` live encrypted TCP tunnel echo | Exact RFC 7748 1000-iter digest & 1 MB SHA-256 round-trip, `ScalingRatio <= 25.0`, `PeakRSS <= M_base + 32 MiB`, timeout `15s` | `DP-05`, `DP-08`, `DP-14` |

---

## 6. Stdlib Reuse Contract (`noisex`)

Export from `noisex` for `#59–#100`:
- `X25519(scalar, u [32]byte) ([32]byte, error)` & `GenerateKeypair() ([32]byte, [32]byte, error)`.
- `HandshakeState` (`NewNoiseXX`, `WriteMessage`, `ReadMessage`) & `CipherState` (`Encrypt`, `Decrypt`, `Rekey`) (`reused by #98, #100`).
