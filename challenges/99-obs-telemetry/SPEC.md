# Challenge #99: Cloud-Native Observability Collector (`obs-telemetry`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#99` / `obs-telemetry` |
| **Stage** | Stage 10 — Language Engineering, Toolchains & Production Capstone (`#91–#100`) |
| **Host Primitive Tier** | `L1+L2+L3+L4+L5` (Storage + clocks + fsync + HTTP scrape/query server + concurrent timers) |
| **Harness Mode** | `net-protocol` |
| **Primary Breakthrough** | **[OpenMetrics / Prometheus](https://prometheus.io/docs/instrumenting/exposition_formats/)** parser & query engine (**Counter Reset-aware `rate()`** & bucketed `histogram_quantile()`), **high-cardinality series limit** protecting against 50,000-label OOM bombs (`M_base + 48 MiB`), **[W3C Trace Context](https://www.w3.org/TR/trace-context/)** out-of-order distributed span ingestion reconstructing causal DAG trees, orphan spans & exact **critical-path duration**, and deterministic **`--clock-mode virtual`** alert state machine (`Inactive → Pending → Firing → Resolved`) |
| **Design Pressures** | `DP-06` (50,000 unique `user_id` high-cardinality metric bomb must cap series / aggregate into overflow bucket keeping `PeakRSS <= M_base + 48 MiB`), `DP-09` (Concurrent scrape/ingest/query + graceful shutdown), `DP-12` (Compact time-series storage via `#74 colx`), `DP-13` (1,000 completely shuffled W3C `traceparent` spans across 6 services with missing intermediate span), `DP-14` (Counter Reset `rate()` & linear bucket interpolation `histogram_quantile` accuracy `< 1e-4`) |
| **Contributes Stdlib** | `obsx` — OpenMetrics parser, Counter-Reset `rate()` & histogram quantiles, cardinality-bounded TSDB, W3C trace tree & critical-path builder, and virtual-clock alert manager (reused by `#100` PlForge Observability service!) |
| **Reuses Stdlib** | `#09` (`numx`), `#11` (`jsonx`), `#20` (`logx`), `#32` (`regexx`), `#34` (`jpathx`), `#52` (`http1x`), `#53` (`httpclientx`), `#74` (`colx`) |

---

## 1. Objective & Real-World Utility

Build `obs-telemetry`, a unified lightweight observability backend (`obsx`) combining Prometheus-style metrics, Jaeger-style distributed tracing, and Alertmanager rule evaluation. Observability pipelines face three classic failure modes: naive `rate()` reporting negative spikes when a counter resets to `0` on process restart, unbounded label maps crashing with OOM on a high-cardinality `user_id` label explosion, and spans arriving out of order with missing parent nodes breaking trace trees.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L1+L2+L3+L4+L5`)**:
  - `L1+L3`: Optional metric/rule config files & flushed alert/WAL state.
  - `L2`: Injectable wall/monotonic clock (`--clock-mode system|virtual`).
  - `L4+L5`: HTTP server (`#52 http1x`), active scrape client (`#53 httpclientx`), and concurrent ingestion.
- **Honor-System Guideline**: Implement the OpenMetrics line/label parser, Counter-Reset-aware `rate()` and `histogram_quantile(phi)` interpolator, cardinality limiter, W3C `traceparent` parser & causal DAG/critical-path analyzer, and `Inactive → Pending → Firing → Resolved` alert state machine yourself in `obsx` (reusing `#74 colx`, `#52`, `#53`, `#20`). Do **not** embed Prometheus, OpenTelemetry Collector, Jaeger, or external TSDBs. Zero anti-cheat policing is performed by `wypn`.

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
obs-telemetry serve --listen 127.0.0.1:0 [--config <OBS.toml>] [--clock-mode system|virtual] [--max-series <N>] [--webhook <URL>]
```
Default `--max-series 4096`. Unknown flags or `--max-series < 1` → diagnostic to `stderr`, exit `2`.

### Server Lifecycle & Virtual Clock
- Prints `READY 127.0.0.1:<port>\n` (flushed) to `stdout`; logs on `stderr`.
- **Graceful Shutdown**: Treats **stdin EOF** (alongside `SIGTERM`/`SIGINT`) as a graceful shutdown trigger (drains HTTP requests, flushes state, exits `0`).
- **Virtual Clock (`--clock-mode virtual`)**: `POST /_clock/advance {"ms": <delta>}` advances virtual time deterministically and evaluates alert state transitions immediately (returning updated alert statuses).

### HTTP Ingestion & Query API
1. **Metrics (`OpenMetrics / Prometheus` Text Format)**:
   - `POST /api/v1/metrics/ingest` (accepts OpenMetrics text with `# TYPE ... counter|gauge|histogram`, escaped label values `\"`, `\n`, `\\`, timestamps, `+Inf` buckets).
   - `POST /api/v1/scrape` (`{"target": "http://127.0.0.1:<port>/metrics"}`) — scrapes target via `#53 httpclientx`.
   - **Cardinality Guard**: Once distinct series count reaches `--max-series`, new unseen label sets are rejected/counted or folded into a bounded `__cardinality_overflow__` sentinel series (`dropped_series_total` incremented) so memory stays bounded!
   - A successful metrics ingest returns JSON including integer `series_count` (including a separately tracked overflow sentinel, if used) and cumulative `dropped_series_total` so clients can observe the cap.
   - `GET /api/v1/query?expr=<EXPR>`:
     - Supports `rate(metric{label="val"}[window])` (Counter Reset-aware piecewise delta summation divided by `window_sec`) and `histogram_quantile(0.95, rate(metric_bucket[window]))` (linear interpolation within target bucket, accurate to `< 1e-4`).
2. **Distributed Tracing (`W3C Trace Context`)**:
   - `POST /api/v1/traces/ingest`: accepts JSON batch of spans (`trace_id` 32 hex, `span_id` 16 hex, `parent_span_id` optional, `traceparent` `"00-<trace_id>-<span_id>-<flags>"`, `service`, `name`, `start_us`, `end_us`).
   - `GET /api/v1/traces/<trace_id>`: reconstructs causal tree regardless of ingestion order, marks spans whose `parent_span_id` was never received as `orphan: true` (attaching to virtual missing-parent root), and computes exact `critical_path_us` and `critical_path_span_ids`.
3. **Sustained Alerting (`Inactive → Pending → Firing → Resolved`)**:
   - `POST /api/v1/alerts/rules`: registers rule `{"name": "...", "expr": "...", "threshold": 0.8, "op": ">", "for_ms": 5000, "webhook": "..."}`.
   - `GET /api/v1/alerts`: returns current state (`inactive` | `pending` | `firing` | `resolved`) and transition history; dispatches JSON webhook on `Firing` and `Resolved` transitions!

### Exit Codes
- `0`: Clean shutdown.
- `1`: Fatal startup/bind/config error.
- `2`: Invalid CLI flags/arguments.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### Counter-Reset-Aware `rate()` & Causal Trace Critical Path (`obsx`)
```text
FUNCTION rate_counter_reset_aware(samples: Array<(ts_ms: i64, val: f64)>, win_ms: i64) -> f64:
    // Samples sorted ascending by ts_ms within [now - win_ms, now]
    IF len(samples) < 2: RETURN 0.0
    total_inc = 0.0
    FOR i = 1 TO len(samples) - 1:
        prev = samples[i - 1].val; curr = samples[i].val
        IF curr >= prev:
            total_inc += (curr - prev)
        ELSE:
            // Counter Reset detected (e.g. 9500 -> 120 after service restart)!
            total_inc += curr
    dt_sec = f64(samples[last].ts_ms - samples[0].ts_ms) / 1000.0
    RETURN (dt_sec > 0.0) ? (total_inc / dt_sec) : 0.0

// Critical Path & Out-of-Order W3C Trace Tree:
FUNCTION build_trace_tree(spans: Array<Span>) -> TraceView:
    by_id = index_by_span_id(spans)
    roots = []; orphans = []
    FOR s IN spans:
        IF s.parent_span_id == "" OR s.parent_span_id == "0000000000000000":
            push(roots, s)
        ELSE IF by_id.contains(s.parent_span_id):
            add_child(by_id[s.parent_span_id], s)
        ELSE:
            s.orphan = true
            push(orphans, s)
    // Critical path over rooted DAG (or longest non-overlapping active span interval chain):
    // Recursively find child contributing latest finishing active dependency down to root!
```

### Alert State Machine
```text
// Evaluated on every scrape/ingest or POST /_clock/advance:
// - cond_true == false:
//     Inactive -> Inactive; Pending -> Inactive; Firing -> Resolved; Resolved -> Inactive (after notify)
// - cond_true == true:
//     Inactive/Resolved -> Pending (pending_since = now)
//     Pending: IF now - pending_since >= rule.for_ms -> Firing (fire webhook!)
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `obs_openmetrics_rate_reset_and_quantile` | Ingest OpenMetrics corpus with escaped labels, Counter Reset (`9500 -> 120`), and multi-bucket Histogram; verify `rate()` and `histogram_quantile(0.95)` accuracy `< 1e-4` | `CustomRun` (`net-protocol`) |
| `conformance` | `obs_w3c_trace_1000_shuffled_spans` | Ingest 1,000 completely shuffled spans across 6 services (with 1 missing intermediate parent span): verify exact causal tree, `orphan: true` marking, and exact `critical_path_us` | `CustomRun` (`net-protocol`) |
| `conformance` | `obs_virtual_clock_alert_lifecycle` | Use `--clock-mode virtual` + `POST /_clock/advance` to step through `Inactive → Pending → Firing → Resolved` and verify exact webhook payloads | `CustomRun` (`net-protocol`) |
| `adversarial` | `obs_bad_openmetrics_and_cardinality_guard` | Malformed OpenMetrics line / bad `traceparent` returns `400` without crashing server; 50,000 random `user_id` series triggers `--max-series` cap cleanly within `M_base + 48 MiB` RSS | `CustomRun` (`net-protocol`) |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_50k_cardinality_and_1k_spans` | Ingest `N=5,000` vs `10N=50,000` unique `user_id` metric labels + 1,000 out-of-order spans + graceful shutdown | Cardinality cap enforced, exact trace critical path, `PeakRSS <= M_base + 48 MiB`, `ScalingRatio <= 25.0`, timeout `45s` | `DP-06`, `DP-09`, `DP-12`, `DP-13` |

---

## 6. Stdlib Reuse Contract (`obsx`)

Export from `obsx` for `#100`:
- `MetricsStore` (`IngestOpenMetrics`, `QueryRate`, `QueryQuantile`)
- `TraceStore` (`IngestSpans`, `GetTraceTree`)
- `AlertEngine` (`Step`, `Serve` — reused directly by `#100 plforgex`!)
