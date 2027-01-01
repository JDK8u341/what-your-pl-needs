# Challenge #56: L7 Reverse Proxy & Adaptive Load Balancer (`l7-proxy`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#56` / `l7-proxy` |
| **Stage** | Stage 6 — Networking, Wire Protocols & Secure Channels (`#51–#60`) |
| **Host Primitive Tier** | `L4+L5` (`L4` TCP server & client sockets; `L5` concurrent/non-blocking I/O, bounded backpressure, and active health-probe timers) |
| **Harness Mode** | `net-protocol` |
| **Primary Breakthrough** | **Bidirectional streaming HTTP/1.1 L7 reverse proxy** with **bounded-buffer backpressure propagation** (slow 100 KB/s downstream client throttles 50 MB/s upstream within `M_base + 24 MiB` RSS), **immediate upstream cancellation on client `RST`**, weighted round-robin & least-connections load balancing, active health probing with automatic ejection/recovery, and RFC 9110 §7.6.1 Hop-by-Hop header stripping |
| **Design Pressures** | `DP-06` (30 MiB slow-consumer OOM bomb throttled to `<= M_base + 24 MiB` RSS!), `DP-07` (100 abrupt mid-stream client `RST` disconnects immediately closing upstream sockets with zero FD leaks!), `DP-09` (Concurrent health probing + least-connections routing without blocking healthy routes) |
| **Contributes Stdlib** | `proxyx` — L7 HTTP reverse proxy, load balancer, active health prober, and backpressure stream splicer (reused by `#62`, `#98`, `#100`) |
| **Reuses Stdlib** | `#12` (`clispec`), `#13` (`tomlx`), `#20` (`logx`), `#52` (`http1x`), `#53` (`httpclientx`) |

---

## 1. Objective & Real-World Utility

Build `l7-proxy`, an Nginx/Envoy-core HTTP/1.1 L7 reverse proxy and reusable load-balancing library (`proxyx`). Configured via TOML (`#13`), `l7-proxy` routes requests by `Host` and longest-matching path prefix across backend pools using `weighted-rr` or `least-conn` balancing, continuously probes upstream `/health` endpoints to eject failed backends and restore recovered ones, strips RFC 9110 Hop-by-Hop headers, injects `X-Forwarded-For` / `Via`, retries idempotent `GET`/`HEAD` requests when a backend refuses connection, and streams multi-megabyte bodies with bounded-buffer backpressure. `proxyx` directly powers `#62` (`resil-gateway`), `#98` (`auth-gateway`), and `#100` (`plforge`).

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L4+L5`)**: `argv`, `stdin`/`stdout`/`stderr`, `L4` TCP sockets, `L5` concurrent I/O multiplexing / tasks / bounded channels and health-check timers.
- **Honor-System Guideline**: Implement routing, weighted/least-connections selection, active health-probe state transitions, Hop-by-Hop stripping, and bounded streaming splice yourself in `proxyx` atop `#52`/`#53`; do not use `net/http/httputil.ReverseProxy` or external proxy packages.

---

## 3. Exact CLI & Wire Contract

### Invocation & Lifecycle
```text
l7-proxy --listen <HOST:PORT> --config <PROXY_TOML>
```
- **Readiness Line**: Prints **`READY 127.0.0.1:<port>\n`** (flushed) to `stdout` after binding `--listen 127.0.0.1:0` and starting background health probes.
- **Graceful Shutdown**: On **stdin EOF** OR **`SIGTERM`/`SIGINT`**, stop health probers, stop accepting new clients, drain active proxies cleanly, close upstream connections, and exit **`0`**.

### TOML Routing Schema (`#13 tomlx`)
```toml
[health]
interval_ms = 100
timeout_ms = 200
fail_threshold = 2
pass_threshold = 1
path = "/health"

[[routes]]
host = ""                      # optional exact host match ("" = any host)
path_prefix = "/api"
strategy = "least-conn"        # "weighted-rr" | "least-conn"
[[routes.backends]]
addr = "127.0.0.1:9001"
weight = 2
```
Invalid TOML, missing routes/backends, or unknown strategy → diagnostic to `stderr`, exit `1` (or `2` for invalid CLI flags).

### Proxy & Load-Balancing Rules
1. **Route Selection**: Match `Host` header (exact, ignoring optional `:port` if configured without port, else fallback to wildcard `host = ""`) + **longest `path_prefix`**. No match → `404 Not Found`.
2. **Backend Selection**:
   - Consider only `healthy` backends in the matched route. If zero backends are healthy → `503 Service Unavailable`.
   - `weighted-rr`: smooth weighted round-robin (or expanded weighted cycle) across healthy backends.
   - `least-conn`: pick healthy backend with minimum active in-flight requests (`active_conns`), breaking ties deterministically by config index/round-robin.
3. **Hop-by-Hop Header Stripping (RFC 9110 §7.6.1)**:
   - Strip `Connection`, `Keep-Alive`, `Proxy-Authenticate`, `Proxy-Authorization`, `TE`, `Trailer`, `Transfer-Encoding` (re-applied cleanly by framing layer as needed), `Upgrade`, AND any header names listed inside the `Connection` header!
   - Append client IP to `X-Forwarded-For` and add/append `Via: 1.1 wypn-proxy`.
4. **Bounded Backpressure & Abrupt Disconnect Cleanup (`DP-06`, `DP-07`)**:
   - Stream request and response bodies in fixed `32 KiB` chunks (`<= 4` chunks buffered per connection—never buffer full bodies!).
   - When the downstream client stalls or disconnects (`RST` / write error), stop reading from upstream immediately, close/discard the upstream socket (do NOT return a half-drained socket to a pool!), decrement `active_conns`, and release all FDs.
5. **Failover on Connect / Pre-Response Error**: If dialing or sending request head to chosen backend fails for an idempotent method (`GET`/`HEAD`/`OPTIONS`) before any response bytes are written to client, mark backend unhealthy/failed and try next healthy backend once; if none succeed → `502 Bad Gateway`.

### Exit Codes
- `0`: Graceful shutdown via `stdin` EOF or `SIGTERM`/`SIGINT`.
- `1`: Bind error or invalid/unreadable `--config`.
- `2`: Invalid CLI flags.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### Bounded Backpressure Splice & Smooth Weighted / Least-Conn Selection
```text
// Smooth Weighted Round-Robin (Nginx algorithm) over healthy backends:
FUNCTION pick_weighted_rr(backends: Array<Backend>) -> Option<Backend>:
    total_w = 0; best = NONE
    FOR b IN backends:
        IF NOT b.healthy: CONTINUE
        b.current_weight += b.weight
        total_w += b.weight
        IF best == NONE OR b.current_weight > best.current_weight:
            best = b
    IF best != NONE:
        best.current_weight -= total_w
    RETURN best

// Bounded-memory bidirectional HTTP response splice (DP-06 + DP-07):
FUNCTION splice_response_body(up_conn, down_conn, content_len_or_chunked):
    buf = byte_array(32768)    // fixed 32 KiB buffer!
    LOOP:
        n, err = read_body_chunk(up_conn, buf)
        IF n > 0:
            // Blocking/backpressured write to downstream client:
            // slow client (100 KB/s) naturally throttles reads from fast upstream (50 MB/s)!
            werr = write_all_or_chunked(down_conn, buf[0..n])
            IF werr != NONE:
                // Downstream client RST / closed early -> abort upstream IMMEDIATELY!
                close_immediately(up_conn)
                RETURN Err("downstream_aborted")
        IF err == EOF: BREAK
        IF err != NONE:
            close_immediately(up_conn)
            RETURN Err("upstream_read_failed")
    RETURN Ok(())
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `routing_hop_by_hop_and_xff` | Routes requests by `Host` + longest `path_prefix`, verifies `X-Forwarded-For` & `Via` injection and complete stripping of Hop-by-Hop headers (`Connection`, `Keep-Alive`, `TE`, plus custom header named in `Connection: X-Secret-Hop`) | `CustomFunc` |
| `conformance` | `weighted_rr_least_conn_and_health_eject` | Verifies `weighted-rr` distribution (`weight 2` vs `1`), `least-conn` routing around a high-latency backend, active health-probe ejection when backend returns `503`/refuses connections, and automatic restoration when healthy again | `CustomFunc` |
| `adversarial` | `100_mid_stream_client_rst_no_fd_leak` | 100 clients open streaming requests and abruptly `RST` mid-response; verifies proxy immediately closes upstream sockets, returns FDs to baseline, and continues serving healthy requests | `CustomFunc` |
| `adversarial` | `all_backends_down_503_and_config_errors` | All backends unhealthy → `503`; unmatched route → `404`; bad `--config` → exit `1` | `CustomFunc` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_slow_consumer_30mb_backpressure` | Upstream streams `N=3 MB` vs `10N=30 MB` at full speed while downstream reads throttled at ~100–300 KB/s (or chunk-paced) | Exact 30 MB SHA-256 at client, `ScalingRatio <= 25.0`, **`PeakRSS <= M_base + 24 MiB`**, timeout `45s` | `DP-06`, `DP-07`, `DP-09` (kills unbounded response buffering!) |

---

## 6. Stdlib Reuse Contract (`proxyx`)

Export from `proxyx` for `#62–#100`:
- `ProxyServer` (`NewProxy`, `LoadConfig`, `SelectBackend`, `ServeHTTP`, `Start`, `Close`) (`reused by #62, #98, #100`).
