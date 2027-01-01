# Challenge #62: Rate Limiter, Circuit Breaker & Bulkhead Resilience Gateway (`resil-gateway`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#62` / `resil-gateway` |
| **Stage** | Stage 7 — Concurrency, Resilience & Distributed Systems (`#61–#70`) |
| **Host Primitive Tier** | `L2+L4+L5` (monotonic/injectable virtual clock, TCP sockets, concurrent routing & cancellation) |
| **Harness Mode** | `net-protocol` |
| **Primary Breakthrough** | Deterministic **virtual-clock resilience sidecar proxy** combining per-key **Token Bucket + Sliding Window Log** rate limiting, **3-state Circuit Breaker** (`Closed -> Open -> Half-Open` with strict **single-probe** guard preventing thundering-herd recovery), per-route **Bulkhead** concurrency isolation, and deterministic jittered exponential-backoff retries |
| **Design Pressures** | `DP-09` (Concurrency fairness & load shedding: blackholed route must not starve healthy route; 50 concurrent arrivals at `Half-Open` transition must admit **exactly 1** upstream probe), `DP-10` (Zero wall-clock sleep flakiness via `--clock-mode virtual` + `POST /_clock/advance`) |
| **Contributes Stdlib** | `resilx` — Token bucket, sliding window limiter, 3-state single-probe circuit breaker, bulkhead semaphore, and jittered retry middleware |
| **Reuses Stdlib** | `#13` (`tomlx`), `#20` (`logx`), `#56` (`proxyx`) |

---

## 1. Objective & Real-World Utility

Build `resil-gateway`, a production-style HTTP/1.1 resilience reverse proxy (`resilx`) layered over `#56 proxyx`. Real gateways protect upstream services from cascading overload using four orthogonal controls: rate limiting (`429`), circuit breaking (`503` fast-fail + single-probe `Half-Open`), bulkhead concurrency isolation (preventing one slow/blackholed upstream from exhausting global workers), and bounded retries. Supporting `--clock-mode virtual` (`POST /_clock/advance`) makes every time-window transition 100% deterministic under test.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L2+L4+L5`)**: Monotonic clock & injectable virtual clock (`L2`), raw TCP sockets via `#56 proxyx` (`L4`), concurrent request scheduling & timeout cancellation (`L5`).
- **Honor-System Guideline**: Implement the token bucket, sliding window log, 3-state circuit breaker state machine, bulkhead concurrency guard, and deterministic PRNG backoff yourself in `resilx`; do not call external proxy/rate-limiter/circuit-breaker libraries (`sony/gobreaker`, `golang.org/x/time/rate`, `net/http/httputil`).

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
resil-gateway --listen 127.0.0.1:0 --config <CONFIG.toml> [--clock-mode real|virtual]
```
- Unknown flags, missing `--listen` or `--config`, or invalid `--clock-mode` -> diagnostic to `stderr`, exit `2`.
- Invalid TOML or out-of-range policy values -> diagnostic to `stderr`, exit `1`.
- Binds TCP listener and immediately flushes `READY 127.0.0.1:<port>\n` to `stdout`.
- **Graceful Shutdown Contract**: On **`stdin` EOF**, `SIGTERM`, or `SIGINT`, stops accepting new connections, drains in-flight requests cleanly, and exits `0`.

### TOML Policy Configuration (`#13 tomlx`)
```toml
[gateway]
default_timeout_ms = 500
prng_seed = 42

[[routes]]
prefix = "/api/"
upstream = "127.0.0.1:9001"
rate_capacity = 5
rate_refill_per_sec = 2.0
window_ms = 0
window_max = 0
bulkhead_max = 4
cb_failure_threshold = 3
cb_open_timeout_ms = 5000
max_retries = 2
retry_base_ms = 50
retry_max_ms = 500
```
- Route matching uses longest prefix match; unmatched path returns `404 Not Found`.
- Rate limit key: `X-Rate-Key` header if present, otherwise client IP / route prefix.

### Control-Plane Endpoints
- **`POST /_clock/advance`** (enabled when `--clock-mode virtual`):
  - Request JSON: `{"ms": <non-negative int64>}` (`ms < 0` or invalid JSON -> `400`).
  - Advances the gateway's virtual monotonic clock by `ms` milliseconds atomically and wakes any pending virtual-clock retry timers whose deadline `<= now`.
  - Response `200 OK`: `{"now_ms": <int64>}`.
- **`GET /_resil/status`**:
  - Response `200 OK` JSON listing each route's `prefix`, `cb_state` (`"closed"|"open"|"half_open"`), `consecutive_failures`, `probe_in_flight`, and `bulkhead_active`.

### Request Execution Pipeline & HTTP Status Semantics
1. **Rate Limiter** (Token Bucket + optional Sliding Window Log):
   - Token bucket refills continuously based on `clock.Now() - last_refill`: `tokens = min(capacity, tokens + elapsed_sec * refill_per_sec)`.
   - If `tokens < 1.0` (or sliding window count `>= window_max`): immediately return `429 Too Many Requests` with `Retry-After` header (0 upstream calls).
2. **Circuit Breaker**:
   - `Closed`: allow request; 5xx or upstream connect/timeout error increments `consecutive_failures` (2xx/3xx/4xx resets to `0`). When `consecutive_failures >= cb_failure_threshold`, transition to `Open` with `opened_at = clock.Now()`.
   - `Open`: if `clock.Now() - opened_at < cb_open_timeout_ms`, immediately return `503 Service Unavailable` (`X-Circuit-State: open`, 0 upstream calls!). Otherwise transition to `Half-Open` and attempt to claim the **single probe slot**.
   - `Half-Open`: if `probe_in_flight == true`, immediately reject with `503 Service Unavailable` (`X-Circuit-State: half_open`, 0 upstream calls!). Only **one** request sets `probe_in_flight = true` and reaches upstream:
     - Probe succeeds (2xx/3xx/4xx) -> `Closed` (`consecutive_failures = 0, probe_in_flight = false`).
     - Probe fails (5xx/transport/timeout) -> `Open` (`opened_at = clock.Now(), probe_in_flight = false`).
3. **Bulkhead**:
   - If `active[route] >= bulkhead_max`, immediately reject with `503 Service Unavailable` (`X-Bulkhead-Rejected: true`). Each route's bulkhead is strictly independent!
4. **Retries**:
   - On upstream 5xx/connect error for idempotent methods (`GET`, `HEAD`, `PUT`, `DELETE`), retry up to `max_retries` times using deterministic SplitMix64 jittered exponential backoff `min(retry_max_ms, retry_base_ms * 2^attempt) * (0.5 + 0.5 * rand01)`, stopping immediately if the circuit breaker opens.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

```text
// Atomic 3-State Single-Probe Circuit Breaker + Token Bucket (per route)
STRUCT RouteState:
    tokens:               f64
    last_refill_ms:       i64
    window_timestamps:    Deque<i64>
    cb_state:             ENUM { CLOSED, OPEN, HALF_OPEN }
    consecutive_failures: int
    opened_at_ms:         i64
    probe_in_flight:      bool
    bulkhead_active:      int

FUNCTION admit_request(r: RouteState, now_ms: i64) -> ENUM { OK, RATE_429, CB_503, BULKHEAD_503 }:
    // 1. Token bucket + sliding window check (never uses wall clock!)
    elapsed_s = max(0, now_ms - r.last_refill_ms) / 1000.0
    r.tokens = min(r.capacity, r.tokens + elapsed_s * r.refill_per_sec)
    r.last_refill_ms = now_ms
    prune_older_than(r.window_timestamps, now_ms - r.window_ms)
    IF r.tokens < 1.0 OR (r.window_max > 0 AND len(r.window_timestamps) >= r.window_max):
        RETURN RATE_429

    // 2. Circuit breaker admission (strict single probe in HALF_OPEN!)
    is_probe = false
    IF r.cb_state == OPEN:
        IF now_ms - r.opened_at_ms < r.cb_open_timeout_ms:
            RETURN CB_503
        r.cb_state = HALF_OPEN
        r.probe_in_flight = false

    IF r.cb_state == HALF_OPEN:
        IF r.probe_in_flight:
            RETURN CB_503                                  // 49/50 concurrent callers shed here!
        r.probe_in_flight = true
        is_probe = true

    // 3. Per-route bulkhead check
    IF r.bulkhead_active >= r.bulkhead_max:
        IF is_probe: r.probe_in_flight = false
        RETURN BULKHEAD_503

    r.tokens -= 1.0
    IF r.window_max > 0: push_back(r.window_timestamps, now_ms)
    r.bulkhead_active += 1
    RETURN OK(is_probe)

FUNCTION finish_request(r: RouteState, is_probe: bool, success: bool, now_ms: i64):
    r.bulkhead_active -= 1
    IF is_probe:
        r.probe_in_flight = false
        IF success:
            r.cb_state = CLOSED; r.consecutive_failures = 0
        ELSE:
            r.cb_state = OPEN; r.opened_at_ms = now_ms
    ELSE IF r.cb_state == CLOSED:
        IF success: r.consecutive_failures = 0
        ELSE:
            r.consecutive_failures += 1
            IF r.consecutive_failures >= r.cb_failure_threshold:
                r.cb_state = OPEN; r.opened_at_ms = now_ms
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `token_bucket_virtual_clock` | Capacity `5`, refill `2/s`: 7 burst requests -> first 5 return `200`, next 2 return `429`; `POST /_clock/advance {"ms": 1000}` -> next 2 return `200`, 3rd returns `429` | `CustomFunc` |
| `conformance` | `circuit_breaker_half_open_single_probe` | Trigger 3 upstream `503`s -> CB `Open`; send 10 requests -> all `503` with `0` upstream hits; `POST /_clock/advance` past `cb_open_timeout_ms`; unleash **50 concurrent requests** against slow probe -> upstream receives **exactly 1** probe, 49 receive immediate `503`; probe `200` closes CB | `CustomFunc` |
| `conformance` | `bulkhead_isolation_blackhole_route` | Route `/slow/` (`bulkhead_max = 2`) saturated with hanging upstream requests while Route `/fast/` handles 50 concurrent requests with 100% `200 OK` and low latency | `CustomFunc` |
| `conformance` | `jittered_retry_and_eof_shutdown` | Idempotent `GET` retries transient 503 up to `max_retries`, succeeds on 3rd attempt; `POST` non-idempotent does not retry; closing `stdin` exits `0` cleanly | `CustomFunc` |
| `adversarial` | `invalid_config_and_bad_clock_advance` | Bad TOML -> exit `1`; missing flags -> exit `2`; `POST /_clock/advance {"ms": -5}` -> HTTP `400` | `ExitAndNonEmptyStderr` / `CustomFunc` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_concurrent_half_open_and_bulkhead` | `N = 100` vs `10N = 1,000` healthy requests concurrent with 2 vs 20 virtual-clock `Half-Open` 50-way storms, each also checking one admitted/one rate-limited request and a saturated blackholed bulkhead | Zero upstream probe leaks (`probe_count == 1` per cycle), 100% healthy route success, `PeakRSS <= M_base + 48 MiB`, `ScalingRatio <= 25.0`, timeout `30s` | `DP-09`, `DP-10` |

---

## 6. Stdlib Reuse Contract (`resilx`)

Export from `resilx` for `#63–#100`:
- `TokenBucket`, `SlidingWindow`, `CircuitBreaker`, `Bulkhead`, `VirtualClock`
- `PolicyConfig`, `Gateway` — directly reused by `#98 auth-gateway` and `#100 plforge`.
