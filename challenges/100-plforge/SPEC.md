# Challenge #100: Production Multi-Service Capstone — "PlForge" Under Chaos (`plforge`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#100` / `plforge` |
| **Stage** | Stage 10 — Language Engineering, Toolchains & Production Capstone (`#91–#100`, Stage 10 Capstone → **`Progress = 100`**) |
| **Host Primitive Tier** | `L0–L5` (Full integration across stdio, filesystem, clocks/CSPRNG, fsync/signals, TCP/WebSocket, and concurrency) |
| **Harness Mode** | `multi-node-sim` |
| **Primary Breakthrough** | Multi-thousand-line composition of **16+ self-built stdlib packages (`#01–#99`)** running as **4 cooperating network services** (**Edge Auth Gateway**, **2× Core API + CRDT WebSocket + MVCC SQL + BM25 Search**, **2× Async Lease Queue + Wasm 1.0 Plugin Workers**, **Observability Collector**), surviving `SIGKILL` node failover, CVE & infinite-loop Wasm attacks, configurable sustained soak (`--soak-seconds`), and zero-reset graceful drain |
| **Design Pressures** | `DP-07` (Stable bounded FD count across sustained soak & zero orphaned sockets/processes on shutdown), `DP-09` (Concurrent HTTP/WS/worker backpressure + zero-reset in-flight graceful drain on `SIGTERM`/stdin EOF), `DP-11` (Crash-safe MVCC SQL WAL & lease recovery after `SIGKILL` on Core #1 and Worker #1), `DP-12` (Post-warmup soak RSS slope `< 10%` of `M_working` proving zero memory leaks!), `DP-15` (16+ self-built module compilation, namespace hygiene, and cross-service wire contract alignment) |
| **Contributes Stdlib** | `plforgex` — Integrated 4-service PlForge cluster runtime (Edge Gateway, Core Realtime/SQL/Search node, Wasm Worker node, Observability control plane) |
| **Reuses Stdlib** | `#11` (`jsonx`), `#12` (`clispec`), `#20` (`logx`), `#52` (`http1x`), `#53` (`httpclientx`), `#55` (`wsx`), `#56` (`proxyx`), `#58` (`noisex`), `#62` (`resilx`), `#63` (`jobqx`), `#67` (`crdtx`), `#73` (`bm25x`), `#75` (`sqlx`), `#76` (`mvccx`), `#91` (`wasmx`), `#98` (`authgwx`), `#99` (`obsx`) |

---

## 1. Objective & Real-World Utility

Build `plforge`, the **Stage 10 Final Capstone (`Progress = 100`)**. Single-challenge tests cannot expose large-scale ecosystem fractures: circular dependencies across 16+ self-built libraries, slow memory/FD leaks under sustained concurrent traffic, WAL corruption or dropped in-flight requests during `SIGKILL`/`SIGTERM`, or protocol drift between services. `plforge` composes the language's entire `#01–#99` standard library into a real 4-service collaborative workspace & sandboxed `.wasm` automation platform verified across five chaos & soak gates.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L0–L5`)**: Full `L0–L5` host primitives (dynamic port `--listen 127.0.0.1:0`, filesystem/WAL `fsync`, OS CSPRNG/clocks, TCP/UDP sockets, concurrency).
- **Honor-System Guideline**: Every core subsystem (HTTP/1.1, WebSocket, Reverse Proxy, Noise_XX encryption, Rate Limiter/Circuit Breaker, Lease Job Queue, Delta-CRDT, BM25 Full-Text Search, MVCC SQL, Wasm 1.0 VM, Ed25519/JWT/RBAC Gateway, OpenMetrics + W3C Trace Collector) MUST come from the language's own `#01–#99` stdlib modules (`plforgex`). Zero third-party application libraries. Zero anti-cheat policing is performed by `wypn`.

---

## 3. Exact CLI & Multi-Service Wire Contract

### Invocation
Each of the 4 PlForge service roles runs as an independent OS process (plus optional `--soak-seconds <N>` orchestration flags):
```text
plforge gateway  --listen 127.0.0.1:0 --config <GW.toml> --obs <OBS_URL> [--soak-seconds <N>]
plforge core     --listen 127.0.0.1:0 --data-dir <DIR> --node-id <ID> --obs <OBS_URL> [--noise-key <HEX>]
plforge worker   --listen 127.0.0.1:0 --core <CORE_URLS> --data-dir <DIR> --node-id <ID> --obs <OBS_URL>
plforge obs      --listen 127.0.0.1:0 [--clock-mode system|virtual]
```
Every service role:
1. Binds `--listen 127.0.0.1:0`, prints `READY 127.0.0.1:<port>\n` (flushed) to `stdout`, logs structured JSON (`#20 logx`) to `stderr`.
2. Exposes `GET /metrics` (OpenMetrics exposition text) and propagates W3C `traceparent` headers end-to-end (`Gateway → Core → SQL/Queue → Worker`), emitting spans to `--obs`.
3. **Graceful Drain (`stdin` EOF / `SIGTERM` / `SIGINT`)**: Stops accepting new connections, drains all active in-flight HTTP/WS/worker requests to completion (zero connection resets!), flushes WAL checkpoints (`fsync`), and exits `0`.

### Integrated Platform Capabilities (All 4 Services)
1. **Edge Security Gateway (`gateway`, `#56` + `#98` + `#62` + `#58`)**:
   - Issues/verifies `EdDSA` (Ed25519) JWTs, enforces RBAC/ABAC + pre-auth `#07` path normalization, rejects `alg: "none"` & `EdDSA->HS256` confusion (`401`/`403`).
   - Load-balances across Core API instances (`Core #1`, `Core #2`) over `#58 Noise_XX` encrypted channels (or authenticated internal link) with `#62` circuit breaker automatic failover on `Core #1` `SIGKILL`!
2. **Core API & Realtime Service (`core`, `#52` + `#55` + `#67` + `#73` + `#75`/`#76` + `#63`)**:
   - `POST /api/docs` / `GET /api/docs/:id`: stores collaborative documents in ACID MVCC SQL (`#75`/`#76`) and indexes text in `#73 bm25x`.
   - `WS /ws/docs/:id` (`#55 wsx`): multi-client real-time collaborative editing converging deterministically via `#67 crdtx` Delta-CRDT.
   - `GET /api/search?q=...`: queries `#73 bm25x` full-text index.
   - `POST /api/jobs` / `GET /api/jobs/:id`: enqueues `.wasm` plugin jobs into `#63 jobqx` persistent lease queue.
3. **Async Wasm Sandbox Worker (`worker`, `#63` + `#91`)**:
   - Leases jobs via `lease_token`, executes user-supplied `.wasm` plugin inside `#91 wasmx` with strict `--fuel` limit (`100,000` instructions) & linear-memory bounds trapping:
     - Valid `.wasm` plugin result persists cleanly back into Core SQL.
     - Infinite-loop or OOB-memory `.wasm` plugin traps cleanly, marks job `failed` with structured error, and keeps the Worker process healthy for subsequent jobs!
   - If `Worker #1` receives `SIGKILL` mid-lease, `Worker #2` takes over upon lease expiry and completes the job exactly once via `#63` token protection.
4. **Observability Plane (`obs`, `#99`)**:
   - Scrapes `/metrics` across Gateway, Core, and Worker; receives W3C `traceparent` spans and reconstructs complete `Gateway → Core → SQL/Queue → Worker` distributed call trees.

### Exit Codes
- `0`: Clean graceful drain exit.
- `1`: Fatal startup, WAL corruption, or unrecoverable error.
- `2`: Invalid CLI role/flags.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### End-to-End Request Trace, Failover & Graceful Drain (`plforgex`)
```text
// 1. Edge Gateway request flow:
FUNCTION handle_gateway_request(req):
    span = start_or_continue_w3c_trace(req.header("traceparent"))
    IF NOT authgwx.VerifyAndAuthorize(req): RETURN 401_or_403_without_secrets()
    IF NOT resilx.AllowRequest(req.client_ip): RETURN 429
    FOR attempt IN [1, 2]:
        backend = pick_healthy_core_instance()
        resp = forward_over_noise_or_http(backend, req, inject_traceparent(span))
        IF resp.ok:
            emit_span_async(obs_url, span.finish(resp.status))
            RETURN resp
        resilx.MarkBackendFailure(backend)       // trips Core #1 out immediately on SIGKILL!
    RETURN 503

// 2. Worker Sandboxed Wasm Execution:
FUNCTION process_leased_job(job):
    span = continue_trace(job.traceparent)
    res = wasmx.RunModule(job.wasm_bytes, job.input, fuel_limit=100000, max_pages=64)
    IF res.trapped:
        report_job_failed(job.id, job.lease_token, res.trap_reason)   // worker stays alive!
    ELSE:
        persist_result_and_ack(job.id, job.lease_token, res.output)
    emit_span_async(obs_url, span.finish())

// 3. Graceful Drain (on stdin EOF or SIGTERM/SIGINT):
FUNCTION graceful_shutdown(srv):
    srv.stop_accepting_new_conns()
    srv.wait_in_flight_zero(drain_timeout)       // ensures 0 reset in-flight HTTP 200 responses!
    srv.flush_wal_and_metrics()
    exit(0)
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `plforge_e2e_collab_search_wasm` | Boot all 4 services (`gateway`, `core`, `worker`, `obs`): issue `EdDSA` JWT → create doc → 2 WebSocket clients converge via CRDT → BM25 search hits new terms → submit valid `.wasm` job → verify persisted SQL result | `CustomRun` (`multi-node-sim`) |
| `conformance` | `plforge_chaos_sigkill_and_observability` | (a) `SIGKILL` `Core #1` & `Worker #1` under load → Gateway fails over to `Core #2`, `Worker #2` completes re-leased job, SQL WAL intact; (b) verify OpenMetrics `/metrics` on all services and full `Gateway → Core → SQL/Queue → Worker` `traceparent` tree in `obs` | `CustomRun` (`multi-node-sim`) |
| `adversarial` | `plforge_security_and_malicious_wasm` | Send forged/`EdDSA→HS256` JWT & cross-tenant traversal (`401`/`403`), plus infinite-loop & OOB-memory `.wasm` plugins (safely trapped by `#91` fuel/bounds without crashing Worker!) | `CustomRun` (`multi-node-sim`) |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_soak_leak_and_graceful_drain` | Small `5s` vs large `30s` (default) or `60s` with `wypn run --soak-seconds 60` concurrent HTTP/WS/Wasm workload across 4-service cluster, followed by `SIGTERM` / stdin-EOF during active in-flight requests | Every service `PeakRSS <= M_base + 96 MiB`, **post-20%-warmup RSS slope `< 10%` of `M_working`**, stable FD count, **0 connection resets** on in-flight drain, 0 orphan processes, all exit `0`, `ScalingRatio <= 25.0`, timeout `90s` | `DP-07`, `DP-09`, `DP-11`, `DP-12`, `DP-15` |

Measurement: sample each live process after the first 20% of **the same run**. Compare median current RSS and open file descriptors (handles on Windows) in the first and last thirds of those samples. RSS growth must be below 10% of the 96 MiB working-memory budget; allow two transient descriptors/handles, not a rising connection count. This live trend is separate from the existing per-service peak cap. The gateway receives EOF with an accepted request still in flight; its full response and every service exit are checked. Linux procfs and Windows process accounting support the full gate. Other hosts, including macOS, report the live metric as unavailable; they cannot pass this gate without a measurement.

---

## 6. Stdlib Reuse Contract (`plforgex`)

Export from `plforgex` (Terminal Capstone Package):
- `StartGateway`, `StartCore`, `StartWorker`, `StartObs`
- `ClusterConfig` — Certifies full **`Progress = 100`** standard library completeness (`#01–#100`)
