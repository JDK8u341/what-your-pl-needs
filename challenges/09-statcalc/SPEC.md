# Challenge #09: Numerically Stable Stats & 64-Bit Fixed-Decimal Ledger (`statcalc`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#09` / `statcalc` |
| **Stage** | Stage 1 — Bootstrap, UTF-8 Text & Core CLI Foundations (`#01–#10`) |
| **Host Primitive Tier** | `L1` (`argv`, file I/O + `L0` basic integer/float arithmetic; Newton `sqrt` requires no `libm`) |
| **Harness Mode** | `cli-stdio` + `fs-sandbox` |
| **Primary Breakthrough** | Numerically stable online algorithms (**Welford variance**, **Kahan compensated summation**), IEEE-754 special-value handling, and overflow-safe **exact 64-bit fixed-point decimal arithmetic with banker's rounding (`HALF_EVEN`)** |
| **Design Pressures** | `DP-14` (Catastrophic cancellation on high-offset floats & binary-float penny drift in financial ledgers + signed 64-bit overflow detection) |
| **Contributes Stdlib** | `numx` — Welford online stats, Kahan sum, linear-interpolated quantiles, and exact `Decimal64` with checked overflow & `HALF_EVEN` rounding |
| **Reuses Stdlib** | `#01` (`coreio`), `#06` (`sortx`), `#08` (`csvx`) |

---

## 1. Objective & Real-World Utility

Build `statcalc`, a two-mode numerical utility for engineering telemetry and financial ledgers:
1. **`stats`**: Computes numerically stable online summary statistics and exact quantiles over raw numeric streams or CSV columns, surviving catastrophic cancellation inputs where textbook formulas produce negative or zero variance.
2. **`ledger`**: Computes exact fixed-scale base-10 financial totals and basis-point taxes using checked 64-bit scaled integers and exact `HALF_EVEN` banker's rounding — completely eliminating `0.1 + 0.2 = 0.30000000000000004` bugs and exposing silent integer overflow.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L1`)**: `argv`, `stdin`/`stdout`/`stderr`, regular file read, `exit`, `L0` IEEE-754 `f64` and 64-bit integer arithmetic (`sqrt` can be implemented in 10 lines of Newton-Raphson iteration, keeping zero `L2` `libm` dependency!).
- **Honor-System Guideline**: Implement Kahan summation, Welford's online algorithm, quantile interpolation, and `Decimal64` arithmetic directly in `numx`; do not call third-party decimal or statistics packages.

---

## 3. Exact CLI & Wire Contract

### Subcommand 1: `statcalc stats`
```text
statcalc stats [--csv] [--col NAME|IDX] [--skip-nan] [FILE]
```
- Without `--csv`: reads one number per non-empty line (trimmed of ASCII spaces/tabs/`\r`/`\n`; blank lines ignored).
- With `--csv`: parses input via `#08` `csvx` and extracts column `--col`:
  - `--col` is required when `--csv` is set (missing → exit `2`).
  - Matches header name by exact string; if `--col` does not match any header, fails with exit `1`.
- IEEE-754 special values (case-insensitive `nan`, `inf`, `+inf`, `-inf`, `-0.0`):
  - Without `--skip-nan`: encountering `NaN`, `±Inf`, or an unparseable string → diagnostic to `stderr`, exit `1`.
  - With `--skip-nan`: skips `NaN` values and increments `skipped`; still rejects `±Inf` and unparseable garbage strings with exit `1`.
- Empty valid numeric sequence (`count == 0`) → diagnostic to `stderr`, exit `1`.
- **Exact Formulas**:
  - `sum`: Kahan compensated summation.
  - `mean`: Welford online mean.
  - `variance`: Welford sample variance $M_2 / (n - 1)$ when $n \ge 2$, or `0` when $n = 1$.
  - `stddev`: $\sqrt{\text{variance}}$.
  - `median`, `p95`, `p99`: Sort all finite values via `#06` `sortx` into ascending array $x_0 \le \dots \le x_{n-1}$. For quantile $p \in \{0.50, 0.95, 0.99\}$:
    $$idx = p \cdot (n - 1), \quad lo = \lfloor idx \rfloor, \quad hi = \lceil idx \rceil, \quad q = x_{lo} + (idx - lo) \cdot (x_{hi} - x_{lo})$$
- **Exact `stdout` Format** (11 lines in fixed order; floats formatted with ≥12 significant digits, graded with `NumericTol` `rel_tol=1e-10, abs_tol=1e-12`; normalize `-0.0` to `0` on print):
  ```text
  count=<N>
  skipped=<S>
  sum=<val>
  mean=<val>
  variance=<val>
  stddev=<val>
  min=<val>
  max=<val>
  median=<val>
  p95=<val>
  p99=<val>
  ```

### Subcommand 2: `statcalc ledger`
```text
statcalc ledger --scale S [--csv] [--col NAME|IDX] [--rate-bps BPS] [FILE]
```
- `--scale S`: Required integer `0 <= S <= 6` (out of range or missing → exit `2`).
- `--rate-bps BPS`: Optional integer basis points (`0 <= BPS <= 100000`, where `10000` bps = `100.00%`, e.g., `825` = `8.25%`; default `0`; out of range → exit `2`).
- **Decimal parsing rules**:
  - Format: optional leading `+` or `-`, digits, optional `.` followed by `0..S` fractional digits (e.g., for `--scale 2`: `"12"`, `"12.3"`, `"-0.05"` are valid; `"12.345"`, `"1e2"`, `"."`, `""` are rejected with exit `1`!).
  - Internally scaled to exact signed 64-bit integer: `scaled = integer_part * 10^S + padded_frac_part` (checked for `i64` overflow!).
- **Checked summation**: Sum all entries in signed 64-bit integer space; any overflow past `[INT64_MIN, INT64_MAX]` MUST abort with diagnostic to `stderr` and exit `1` (NEVER wrap silently!).
- **Exact `HALF_EVEN` Banker's Tax Rounding**:
  - Compute `tax = round_half_even(total * BPS / 10000)` using exact integer arithmetic (avoiding `total * BPS` overflow via quotient/remainder split!).
  - Exact tie rule: if `2 * |rem| == 10000`, round toward the **even** quotient (e.g., `0.005` → `0.00`, `0.015` → `0.02`, `-0.015` → `-0.02`).
  - `grand_total = checked_add(total, tax)`.
- **Exact `stdout` Format** (4 lines, formatted with exact `S` decimal places — e.g., `S=2` prints `0.00`, `-12.30`; `S=0` prints no decimal point; graded with **`ExactBytes`**!):
  ```text
  count=<N>
  total=<exact_decimal>
  tax=<exact_decimal>
  grand_total=<exact_decimal>
  ```

### Exit Codes
- `0`: Success.
- `1`: Parse error, empty dataset, `NaN`/`Inf` (unless skipped), signed 64-bit overflow, missing column/file.
- `2`: Invalid CLI subcommand/flags.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### Welford Online Variance + Kahan Compensated Summation
```text
STRUCT OnlineStats:
    n:    u64 = 0
    sum:  f64 = 0.0
    comp: f64 = 0.0    // Kahan compensation term
    mean: f64 = 0.0
    m2:   f64 = 0.0
    minv: f64 = +Inf
    maxv: f64 = -Inf

FUNCTION update_stats(s: OnlineStats, x: f64):
    s.n += 1
    // Kahan compensated sum
    y = x - s.comp
    t = s.sum + y
    s.comp = (t - s.sum) - y
    s.sum = t

    // Welford online mean & M2 (immune to catastrophic cancellation!)
    delta  = x - s.mean
    s.mean = s.mean + delta / f64(s.n)
    delta2 = x - s.mean
    s.m2   = s.m2 + delta * delta2

    IF x < s.minv: s.minv = x
    IF x > s.maxv: s.maxv = x
```

### Overflow-Safe Exact `HALF_EVEN` Basis-Point Tax (Zero Floats!)
```text
FUNCTION mul_div_half_even(total: i64, bps: i64, denom: i64) -> Result<i64, Error>:
    // Split total = q0 * denom + r0 to avoid i64 overflow on total * bps!
    sign = if total < 0 then -1 else 1
    // Handle abs safely via u64 so INT64_MIN works without UB
    abs_t: u64 = abs_to_u64(total)
    ubps:  u64 = u64(bps)
    uden:  u64 = u64(denom)       // 10000

    q0 = abs_t / uden
    r0 = abs_t MOD uden
    // exact value = q0 * ubps + (r0 * ubps) / uden
    prod_r = r0 * ubps            // <= 9999 * 100000 < 10^9 (never overflows u64!)
    q_add  = prod_r / uden
    rem    = prod_r MOD uden

    q_u64 = checked_add_u64(checked_mul_u64(q0, ubps)?, q_add)?
    twice_rem = rem * 2
    IF twice_rem > uden OR (twice_rem == uden AND (q_u64 MOD 2 == 1)):
        q_u64 = checked_add_u64(q_u64, 1)?

    RETURN signed_from_u64(sign, q_u64)   // checks INT64_MIN..INT64_MAX bounds
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `stats_basic` | Simple 10-number series verifying count, sum, mean, variance, stddev, min, max, median, p95, p99 | `NumericTol` (`1e-10`) |
| `smoke` | `ledger_penny_exact` | 1,000 × `0.10` + 1,000 × `0.20` (`--scale 2`) → exact `300.00` (zero float drift!) | `ExactBytes` |
| `conformance` | `welford_cancellation` | 10,000 values `1e9 + {1, 2, 3, 4}` (textbook $\sum x^2 - (\sum x)^2/n$ fails catastrophically; Welford exact `variance = 1.2501250125...`) | `NumericTol` (`1e-10`) |
| `conformance` | `kahan_small_on_large` | `1e16` followed by 100,000 × `1.0` followed by `-1e16` → exact `sum = 100000` | `NumericTol` (`1e-9`) |
| `conformance` | `half_even_ties` | Banker's rounding ties for `--scale 2 --rate-bps 500`: `0.10`→`0.00`, `0.30`→`0.02`, `0.50`→`0.02`, `-0.30`→`-0.02` | `ExactBytes` |
| `conformance` | `csv_column_and_skip_nan` | `stats --csv --col latency --skip-nan` and `ledger --csv --col amount --scale 2` | `NumericTol` / `ExactBytes` |
| `adversarial` | `overflow_and_bad_scale` | `ledger` summing `90000000000000000.00` + `90000000000000000.00` → exit `1` (checked overflow!); `1.234` with `--scale 2` → exit `1`; `--scale 7` → exit `2` | `ExitAndNonEmptyStderr` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_stats_200k` | 200,000 high-offset floats (`N=20k` vs `10N=200k`) | Exact Welford + quantiles, `ScalingRatio <= 18.0`, `PeakRSS <= M_base + 48 MiB`, timeout `30s` | `DP-14` & `DP-01` |

---

## 6. Stdlib Reuse Contract (`numx`)

Export from `numx` for `#10–#100`:
- `OnlineStats` (Welford variance + Kahan sum; directly reused in `#48 bench-tap`!)
- `QuantileSorted(sorted []f64, p f64) f64` (directly reused in `#48 bench-tap`!)
- `Decimal64` (`Parse`, `Format`, `CheckedAdd`, `MulDivHalfEven`)
