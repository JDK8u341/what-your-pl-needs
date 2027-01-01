# Challenge #48: Subprocess Test & Statistical Benchmark Runner (`bench-tap`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#48` / `bench-tap` |
| **Stage** | Stage 5 — OS Automation, Processes, WAL & Local IPC (`#41–#50`) |
| **Host Primitive Tier** | `L2+L3` (`L2` monotonic clock; `L3` sandboxed temp dirs, subprocess orchestration via `#45 procx`) |
| **Harness Mode** | `fs-sandbox` + `cli-stdio` |
| **Primary Breakthrough** | End-to-end **TAP v14 + JUnit XML test runner** isolating mixed passing, skipped, failing, crashing, and infinite-looping subprocesses in per-test temp sandboxes, paired with a **robust statistical benchmark engine** (warmup + monotonic sampling, `#09` Welford variance, linear-interpolated median/p95/p99, Tukey IQR outlier filtering, and baseline regression detection) |
| **Design Pressures** | `DP-07` (Isolating crashing/timeout/spammy test subprocesses without hanging or corrupting JUnit XML), `DP-14` (Exact quantile linear interpolation, IQR outlier filtering, and Welford stddev matching reference to `1e-6`), `DP-15` (Integrating 11 prior stdlib modules) |
| **Contributes Stdlib** | `benchx` — Test suite orchestrator, JUnit XML reporter, and statistical benchmark analyzer |
| **Reuses Stdlib** | `#06` (`sortx`), `#09` (`numx`), `#10` (`tapx`), `#11` (`jsonx`), `#12` (`clispec`), `#13` (`tomlx`), `#17` (`xmlx`), `#20` (`logx`), `#31` (`globx`), `#41` (`walkx`), `#45` (`procx`) |

---

## 1. Objective & Real-World Utility

Build `bench-tap`, a real CI test runner and statistical micro-benchmark CLI + library (`benchx`). In `test` mode, it discovers test cases (via TOML manifest or glob), executes each test in an isolated temporary directory via `#45 procx` with a strict timeout, parses TAP v14 output (`#10 tapx`) or plain exit status, and emits aggregated TAP v14, valid XML-escaped JUnit XML (`#17 xmlx`), and Canonical JSON summaries. In `bench` mode, it runs warmup + measured iterations (or accepts `--samples-json` for deterministic math verification) and computes Welford mean/stddev (`#09`), median/p95/p99, Tukey IQR outlier counts, and regression checks against a `--baseline <JSON>`.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L2+L3`)**: `argv`, `stdin`/`stdout`/`stderr`, temp dir creation/cleanup (`L1`), `L2` monotonic clock, `L3` subprocess execution via `procx`.
- **Honor-System Guideline**: Implement suite discovery, TAP/exit-code classification, JUnit XML generation (`#17`), Welford/quantile/IQR math (`#09`), and regression comparison yourself in `benchx`; do not call `pytest`, `go test`, `cargo test`, or `hyperfine`.

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
bench-tap test  --suite <SUITE_TOML> [--timeout-ms <T>] [--junit <XML_PATH>] [--tap-out <TAP_PATH>] [--json]
bench-tap bench [--warmup <W>] [--iters <N>] [--samples-json <FILE>] [--baseline <BASE_JSON>] [--fail-on-regression <PCT>] [-- -- <CMD...>]
```
Unknown subcommand, missing required flags, or invalid numeric bounds (`--warmup < 0`, `--iters <= 0`, `--fail-on-regression < 0`) → diagnostic to `stderr`, exit `2`.

### `test` Mode Contract
- `<SUITE_TOML>` (`#13 tomlx`):
  ```toml
  timeout_ms = 2000
  [[tests]]
  name = "t_tap_pass"
  cmd = ["helper_bin", "tap-ok"]
  mode = "tap"          # "tap" (default auto-detect if starts with "TAP version 14") or "exit"
  ```
- Each test runs in a fresh isolated subdirectory inside a temporary run directory via `#45 procx` with `--timeout-ms`.
- **Status Classification**:
  - `"timeout"`: `procx` terminated via `timeout_term` or `timeout_kill`.
  - `"crashed"`: non-zero exit with TAP parse failure or process crash/signal, or `exit_code > 128` (when not timeout).
  - `"skipped"`: TAP plan/test points all marked `# SKIP` (or 0..0 plan).
  - `"passed"`: `exit_code == 0` AND (if TAP mode, `#10 tapx` reports zero failed assertions and plan matched).
  - `"failed"`: otherwise (non-zero exit or TAP `not ok` without `TODO`/`SKIP`).
- **Outputs**:
  - JUnit XML (`--junit <PATH>`, or `stdout` if `--junit -`): valid XML 1.0 (`#17 xmlx`) with `<testsuite name="..." tests="..." failures="..." errors="..." skipped="...">` and `<testcase name="..." time="...">` containing `<failure>`, `<error>`, or `<skipped/>` with properly escaped `&lt;`, `&gt;`, `&amp;`, `&quot;` (`stdout`/`stderr` captured cleanly even if containing `<>&"` or control bytes!).
  - Canonical JSON (`--json` or default `stdout` summary):
    `{"total":N,"passed":P,"failed":F,"skipped":S,"timeout":T,"crashed":C,"cases":[{"name":"...","status":"passed|failed|skipped|timeout|crashed","exit_code":0,"duration_ms":...}]}`
  - Exits **`0`** iff `failed == 0 && timeout == 0 && crashed == 0`, else **`1`**.

### `bench` Mode Contract
- Either executes `--warmup W` + `--iters N` runs of `<CMD...>` measuring monotonic nanoseconds (`us` float64) OR reads `{"samples_us": [ ... ]}` from `--samples-json <FILE>` (deterministic verification bypassing wall-clock jitter!).
- **Statistical Formulas (Exact Reference)**:
  - Sort `samples` ascending (`n = len(samples)` via `#06 sortx`).
  - **Linear-interpolated quantile `Q(p)`** for `p in [0, 1]`:
    `idx = p * (n - 1)`, `lo = floor(idx)`, `hi = ceil(idx)`, `frac = idx - lo`, `Q(p) = samples[lo] * (1 - frac) + samples[hi] * frac` (NIST / NumPy `linear` R-7 quantile!).
  - `median = Q(0.50)`, `q1 = Q(0.25)`, `q3 = Q(0.75)`, `iqr = q3 - q1`, `p95 = Q(0.95)`, `p99 = Q(0.99)`.
  - **Tukey IQR Outlier Filter**: `lower = q1 - 1.5 * iqr`, `upper = q3 + 1.5 * iqr`; `filtered = [x for x in samples if lower <= x <= upper]`.
  - Compute `mean` and sample `stddev` (`ddof = 1`, `0.0` if `len < 2`) via `#09 numx` Welford over `samples` (and `filtered_mean` over `filtered`).
- **Baseline Regression (`--baseline <BASE_JSON> --fail-on-regression <PCT>`)**:
  - `BASE_JSON` has `{"median_us": M0}` (or full bench report).
  - `regression_pct = ((median - M0) / M0) * 100.0`.
  - `regressed = (regression_pct > PCT)`. If `regressed`, emit Canonical JSON with `"regressed": true` and exit **`1`**!
- Canonical JSON output (`stdout`):
  `{"count":N,"filtered_count":K,"outliers":O,"min_us":...,"max_us":...,"mean_us":...,"stddev_us":...,"median_us":...,"p95_us":...,"p99_us":...,"iqr_us":...,"filtered_mean_us":...,"regression_pct":...,"regressed":false}`

### Exit Codes
- `0`: All tests passed/skipped, or benchmark within regression threshold.
- `1`: One or more tests failed/timed out/crashed, benchmark regressed above `--fail-on-regression`, or file/TOML/JSON error.
- `2`: Invalid CLI flags or missing command/samples.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### Sandboxed Test Aggregator & R-7 Quantile + Tukey IQR Statistics
```text
FUNCTION compute_bench_stats(raw_samples: Array<f64>) -> BenchStats:
    n = len(raw_samples)
    sorted = sort_f64_asc(raw_samples)                  // #06 sortx

    FUNCTION quantile(p: f64) -> f64:
        IF n == 1: RETURN sorted[0]
        pos = p * float(n - 1)
        lo = floor_int(pos); hi = ceil_int(pos)
        frac = pos - float(lo)
        RETURN sorted[lo] * (1.0 - frac) + sorted[hi] * frac

    q1 = quantile(0.25); med = quantile(0.50); q3 = quantile(0.75)
    iqr = q3 - q1
    lo_fence = q1 - 1.5 * iqr; hi_fence = q3 + 1.5 * iqr
    filtered = [x FOR x IN sorted IF x >= lo_fence AND x <= hi_fence]

    mean, stddev = welford_mean_and_sample_stddev(raw_samples)   // #09 numx
    f_mean, _    = welford_mean_and_sample_stddev(filtered)
    RETURN BenchStats{
        count: n, filtered_count: len(filtered), outliers: n - len(filtered),
        min: sorted[0], max: sorted[n - 1], mean: mean, stddev: stddev,
        median: med, p95: quantile(0.95), p99: quantile(0.99),
        iqr: iqr, filtered_mean: f_mean
    }
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `mixed_6_case_suite_and_junit_xml` | Suite of 6 helper cases (TAP pass, TAP with `# SKIP`, exit-code fail, crash/non-zero, XML special chars `<>&"` in output, infinite loop timeout) → verifies exact counts, valid escaped JUnit XML, and exit `1` | `AllOf` (`ExitCode(1)` + `CanonicalJSON` + `CustomFunc` XML check) |
| `conformance` | `bench_samples_json_quantiles_and_iqr` | `--samples-json` deterministic array with known Tukey outliers → verifies `mean`, `stddev`, `median`, `p95`, `p99`, `iqr`, `outliers`, `filtered_mean` within `1e-6` | `NumericTol` (`1e-6`) |
| `conformance` | `bench_regression_threshold_fail` | Compares `--samples-json` against `--baseline` with `--fail-on-regression 10.0` (pass at +5%, fail exit `1` at +20%) | `AllOf` (`ExitCode(1)` + `CanonicalJSON`) |
| `conformance` | `bench_live_warmup_and_iters` | Runs real subprocess with `--warmup 2 --iters 5` and verifies target subprocess ran exactly `7` times | `CustomFunc` |
| `adversarial` | `invalid_suite_and_cli_errors` | Missing/invalid TOML suite or malformed `--samples-json` → exit `1`; negative `--iters` / missing `--` command → exit `2` | `ExitAndNonEmptyStderr` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_suite_50_mixed_processes` | `N=5` vs `10N=50` sandboxed subprocess tests (including timeouts & heavy stdout/stderr) | Exact aggregated Canonical JSON & valid JUnit XML, `ScalingRatio <= 25.0`, `PeakRSS <= M_base + 32 MiB`, timeout `45s` | `DP-07`, `DP-15` |

---

## 6. Stdlib Reuse Contract (`benchx`)

Export from `benchx` for `#49–#100`:
- `RunTestSuite(spec SuiteSpec) (SuiteReport, error)` & `FormatJUnitXML(report SuiteReport) []byte`.
- `ComputeStats(samplesUS []float64) BenchStats` & `CompareBaseline(stats BenchStats, baseMedianUS float64, thresholdPct float64) RegressionResult`.
