# Challenge #29: Multi-Limb Arbitrary-Precision BigInt & Modular Arithmetic (`bigint-mod`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#29` / `bigint-mod` |
| **Stage** | Stage 3 — Binary Codecs, Checksums, Crypto, Compression, PNG, BigInt & AEAD (`#21–#30`) |
| **Host Primitive Tier** | `L1` (`argv`, regular file I/O) |
| **Harness Mode** | `cli-stdio` |
| **Primary Breakthrough** | Clean-room multi-limb arbitrary-precision signed integers (`BigInt`: base-$2^{32}$ limb add/sub, Karatsuba multiplication, Knuth Algorithm D long division/modulo), Euclidean vs truncated `divmod`, extended GCD / modular inverse, binary square-and-multiply `pow_mod` up to 4096-bit, and exact reduced rationals (`Rat`) |
| **Design Pressures** | `DP-05` (Limb carry/borrow propagation, `-0` normalization, explicit Euclidean vs truncated signed division semantics), `DP-14` (Karatsuba sub-quadratic multiplication & Knuth Algorithm D vs naive repeated subtraction) |
| **Contributes Stdlib** | `bigintx` — `BigInt` (`Add`, `Sub`, `Mul`, `DivMod`, `GCD`, `ExtGCD`, `ModInv`, `PowMod`, `FromBytesBE/LE`, `ToBytesBE/LE`) & `Rat` (reused by `#30` Poly1305 $2^{130}-5$, `#58` X25519 $2^{255}-19$, `#98` Ed25519!) |
| **Reuses Stdlib** | `#09` (`numx`), `#12` (`clispec`), `#21` (`binx`) |

---

## 1. Objective & Real-World Utility

Build `bigint-mod`, an overflow-immune arbitrary-precision integer (`BigInt`) and exact rational (`Rat`) engine (`bigintx`). Multi-limb arithmetic is the mathematical bedrock of modern public-key cryptography and prime-field MACs — `#30` Poly1305 ($2^{130}-5$), `#58` X25519 ($2^{255}-19$), `#98` Ed25519, and RSA/Miller-Rabin — as well as exact financial/symbolic calculators. Placing it at `#29` lets fixed-width systems languages build a clean, reusable multi-limb library right before `#30` without creating an artificial Stage 1 barrier.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L1`)**: `argv`, `stdin`/`stdout`/`stderr`, regular file read, `exit`.
- **Honor-System Guideline**:
  - Languages with fixed-width native integers (Go, Rust, Zig, C, Hare, etc.) implement full base-$2^{32}$ (or base-$2^{30}$) multi-limb arithmetic, Karatsuba multiplication, and Knuth Algorithm D long division from scratch in `bigintx` — do not call `math/big`, GMP, `libtommath`, or OpenSSL BN.
  - Languages whose built-in integer type is natively arbitrary-precision (Python `int`, Haskell `Integer`, Erlang, JS `BigInt`, Soli) may use their native integer arithmetic for `+ - * /`, while still implementing Euclidean `gcd`, `egcd`, `modinv`, binary `pow_mod`, and exact reduced `Rat` yourself — do not delegate to host stdlib shortcuts like `math.gcd`, `fractions.Fraction`, 3-arg built-in `pow(a, e, m)`, `:crypto.mod_pow`, or `BigInteger.modPow`.

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
bigint-mod eval [--hex] [FILE]
```
- Reads commands line-by-line from `FILE` (or `stdin` if omitted or `-`), ignoring blank lines and `# ...` comment lines.
- Evaluates each command in order and prints one canonical result line (`\n`) per command to `stdout`.
- **Integer Input Syntax**: Optional leading `-` followed by either decimal digits `[0-9]+` or hexadecimal `0x[0-9a-fA-F]+` / `0X[0-9a-fA-F]+`. Invalid syntax → diagnostic to `stderr`, exit `1`.
- **Integer Output Format**:
  - Default: canonical base-10 (no leading `+`, no leading zeros except `"0"`, never `"-0"`).
  - With `--hex`: canonical lowercase `0x...` (`0x0` for zero, `-0x...` for negative, no leading zeros after `0x`).

### Exact Supported Commands
1. **`add A B`** → `A + B`
2. **`sub A B`** → `A - B`
3. **`mul A B`** → `A * B`
4. **`divmod A B`** → `<q> <r>` using **Euclidean division** (`A = q*B + r` with **`0 <= r < |B|`**):
   - Examples: `divmod -7 3` → `-3 2`; `divmod -7 -3` → `3 2`; `divmod 7 -3` → `-2 1`.
   - `B == 0` → diagnostic to `stderr`, exit `1`.
5. **`tdivmod A B`** → `<q> <r>` using **truncated-toward-zero division** (`A = q*B + r`, sign of non-zero `r` matches `A`, `|r| < |B|`):
   - Examples: `tdivmod -7 3` → `-2 -1`; `tdivmod -7 -3` → `2 -1`; `tdivmod 7 -3` → `-2 1`.
   - `B == 0` → diagnostic to `stderr`, exit `1`.
6. **`gcd A B`** → non-negative $\gcd(|A|, |B|)$ (`gcd 0 0` → `0`).
7. **`egcd A B`** → `<g> <x> <y>` where `g = gcd(|A|, |B|) >= 0` and **`A*x + B*y = g`** (standard iterative extended Euclidean algorithm; when `A == 0 && B == 0`, output `0 0 0`).
8. **`modinv A M`** → unique `x ∈ [0, M-1]` satisfying `(A * x) mod M == 1`:
   - `M <= 0` → stderr, exit `1`.
   - `M == 1` → `0`.
   - `gcd(|A|, M) != 1` (no inverse) → stderr, exit `1`.
9. **`powmod A E M`** → unique `r ∈ [0, M-1]` equal to $A^E \bmod M$ (Euclidean non-negative residue even when `A < 0`!):
   - `E < 0` or `M <= 0` → stderr, exit `1`.
   - `M == 1` → `0`.
   - `E == 0 && M > 1` → `1` (including `powmod 0 0 M == 1`).
10. **`rat <add|sub|mul|div> N1/D1 N2/D2`** → exact reduced rational `<num>/<den>` where `den > 0` and `gcd(|num|, den) == 1` (`0` formatted as `0/1`; integer `5` formatted as `5/1`).
    - Input tokens `N/D` (or bare integer `N`, equivalent to `N/1`): zero denominator `D == 0` or `rat div` by `0/1` → stderr, exit `1`.

### Exit Codes
- `0`: All commands evaluated cleanly.
- `1`: Parse error, unknown command, divide-by-zero, negative exponent, non-positive modulus, missing modular inverse, or file I/O error.
- `2`: Invalid CLI subcommand/flags.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### Base-$2^{32}$ Karatsuba Multiplication, Knuth Algorithm D Division, Binary `pow_mod` & `egcd` (`bigintx`)
```text
// Representation: BigInt = { neg: bool, limbs: Array<u32> } (little-endian base 2^32,
// invariant: no trailing 0 limbs; zero has limbs=[] and neg=false).

// 1. Karatsuba Multiplication (falls back to schoolbook below threshold K=32 limbs)
FUNCTION mul_abs(a: Limbs, b: Limbs) -> Limbs:
    IF len(a) == 0 OR len(b) == 0: RETURN []
    IF min(len(a), len(b)) < 32: RETURN schoolbook_mul(a, b)
    m = max(len(a), len(b)) / 2
    (a0, a1) = split_at(a, m)     // a = a0 + a1 * B^m
    (b0, b1) = split_at(b, m)     // b = b0 + b1 * B^m
    z0 = mul_abs(a0, b0)
    z2 = mul_abs(a1, b1)
    z1 = sub_abs(sub_abs(mul_abs(add_abs(a0, a1), add_abs(b0, b1)), z2), z0)
    RETURN add_abs(add_abs(z0, shift_limbs(z1, m)), shift_limbs(z2, 2*m))

// 2. Knuth TAOCP Vol. 2 §4.3.1 Algorithm D (Unsigned Multi-Limb Division u / v)
FUNCTION divmod_abs(u: Limbs, v: Limbs) -> (q: Limbs, r: Limbs):
    IF cmp_abs(u, v) < 0: RETURN ([], u)
    IF len(v) == 1: RETURN divmod_single_limb(u, v[0])
    n = len(v); m = len(u) - n
    // D1: Normalize so MSB of vn[n-1] >= 2^31
    shift = leading_zeros_u32(v[n - 1])
    vn = shl_bits(v, shift)
    un = shl_bits(u, shift); pad_to_len(un, m + n + 1)
    q = zeros(m + 1)
    // D2..D7: Estimate each quotient limb qhat using top 2 limbs of un / top limb of vn
    FOR j = m DOWNTO 0:
        num = (u64(un[j+n]) << 32) | u64(un[j+n-1])
        qhat = num / u64(vn[n-1]); rhat = num % u64(vn[n-1])
        WHILE qhat >= (1 << 32) OR qhat * u64(vn[n-2]) > ((rhat << 32) | u64(un[j+n-2])):
            qhat -= 1; rhat += u64(vn[n-1])
            IF rhat >= (1 << 32): BREAK
        borrow = mul_sub_in_place(un[j..j+n+1], vn, u32(qhat))
        IF borrow != 0:
            qhat -= 1
            add_back_in_place(un[j..j+n+1], vn)
        q[j] = u32(qhat)
    RETURN (trim(q), shr_bits(trim(un[0..n]), shift))

// 3. Binary Square-and-Multiply Modular Exponentiation
FUNCTION pow_mod(base: BigInt, exp: BigInt, mod: BigInt) -> BigInt:
    IF mod == 1: RETURN 0
    result = 1
    b = euclid_mod(base, mod)
    FOR bit_idx = 0 TO bit_length(exp) - 1:
        IF get_bit(exp, bit_idx) == 1:
            result = euclid_mod(mul(result, b), mod)
        b = euclid_mod(mul(b, b), mod)
    RETURN result

// 4. Iterative Extended Euclidean Algorithm
FUNCTION egcd(a: BigInt, b: BigInt) -> (g, x, y):
    old_r = abs(a); r = abs(b)
    old_s = 1;      s = 0
    old_t = 0;      t = 1
    WHILE r != 0:
        (q, rem) = divmod_abs(old_r, r)
        (old_r, r) = (r, rem)
        (old_s, s) = (s, sub(old_s, mul(q, s)))
        (old_t, t) = (t, sub(old_t, mul(q, t)))
    IF a < 0: old_s = neg(old_s)
    IF b < 0: old_t = neg(old_t)
    RETURN (old_r, old_s, old_t)
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `basic_ops_and_hex` | `add`/`sub`/`mul`/`divmod`/`tdivmod`/`gcd`/`powmod`/`rat` on small, negative, and `0x` hex inputs + `--hex` output | `ExactBytes` |
| `conformance` | `limb_boundaries_and_signed_div` | `0`, `±1`, `2^32±1`, `2^63±1`, `2^64±1`, `2^130-5` (Poly1305 prime), `2^255-19` (Curve25519 prime), Euclidean vs truncated negative `divmod` (`-7/3`, `-7/-3`, `7/-3`), `-0` normalization | `ExactBytes` |
| `conformance` | `crypto_scale_4096bit` | 2048-bit & 4096-bit `mul`, Knuth `divmod` (exercising D3/D6 `qhat` add-back edge cases!), `powmod`, `egcd` (verifying `g == gcd(A,B)` & `A*x + B*y == g`), and `modinv` against prime `2^255-19` | `ExactBytes` / `CustomFunc` |
| `conformance` | `exact_rationals` | `rat add/sub/mul/div` with negative denominators, cancellation of huge common factors, zero result `0/1` | `ExactBytes` |
| `adversarial` | `math_errors_and_cli` | `divmod 1 0`, `tdivmod 1 0`, `powmod 2 -1 5`, `powmod 2 3 0`, `modinv 6 9` (not coprime), `rat div 1/2 0/3`, invalid hex `0xGG` → exit `1`; unknown subcmd → exit `2` | `ExitAndNonEmptyStderr` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_5000_digit_karatsuba_knuth` | Multiply & `divmod` pairs of 5,000-digit integers + two 2048-bit `powmod` ops (kills repeated-subtraction division & confirms Karatsuba/Knuth D speed) | Exact output, `PeakRSS <= M_base + 32 MiB`, timeout `15s` | `DP-05`, `DP-14` |
| `stress_batch_scaling` | Batch of `N=50` vs `10N=500` 512-bit `mul`+`divmod`+`powmod` commands | Exact output, `PeakRSS <= M_base + 32 MiB`, `ScalingRatio <= 25.0`, timeout `30s` | `DP-14` |

---

## 6. Stdlib Reuse Contract (`bigintx`)

Export from `bigintx` for `#30–#100`:
- `BigInt` (`Parse`, `String`, `FromBytesBE`/`LE`, `ToBytesBE`/`LE`, `Add`, `Sub`, `Mul`, `DivMod`, `GCD`, `ExtGCD`, `ModInv`, `PowMod`) — directly reused by `#30` (`aead-box` Poly1305 $2^{130}-5$), `#58` (X25519 $2^{255}-19$), and `#98` (Ed25519)!
- `Rat` (`NewRat`, `Add`, `Sub`, `Mul`, `Div`)
