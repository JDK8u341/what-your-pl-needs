# Challenge #63: Persistent Lease-Based Job Queue & Scheduler (`lease-jobq`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#63` / `lease-jobq` |
| **Stage** | Stage 7 — Concurrency, Resilience & Distributed Systems (`#61–#70`) |
| **Host Primitive Tier** | `L2+L3+L4+L5` (monotonic/virtual clock + UUIDv7, WAL `fsync`, TCP/HTTP server, concurrent scheduling) |
| **Harness Mode** | `net-protocol` (`fs-sandbox`) |
| **Primary Breakthrough** | Persistent **at-least-once job broker** driven by dual binary min-heaps (`#26` priority ready heap + timer heap for delayed `run_at` & lease deadlines), unique **`lease_token`** fencing rejecting stale worker `ACK`/`NACK`s, exponential backoff + DLQ, virtual clock stepping, and crash-safe WAL recovery |
| **Design Pressures** | `DP-09` (No 100% CPU busy-polling on delayed/leased timers; multi-worker fair dispatch), `DP-10` (Virtual-clock deterministic lease expiry + stale `ACK` race where Worker-A replies after lease expired and Worker-B took ownership), `DP-11` (`SIGKILL` mid-flight WAL recovery preserving all `acked`, `ready`, `delayed`, `leased`, and `dlq` states) |
| **Contributes Stdlib** | `jobqx` — Dual-heap priority/timer scheduler, `lease_token` ownership state machine, DLQ & idempotent enqueue WAL engine |
| **Reuses Stdlib** | `#11` (`jsonx`), `#20` (`logx`), `#26` (`bitpackx`), `#47` (`walx`), `#52` (`http1x`) |

---

## 1. Objective & Real-World Utility

Build `lease-jobq`, an SQS/Sidekiq-style persistent multi-queue job broker (`jobqx`) over HTTP/1.1 + JSON (`#52 http1x`, `#11 jsonx`). Workers lease jobs with bounded visibility timeouts: if a worker crashes before acknowledging, its lease expires and the job is re-dispatched with a **new `lease_token`** so any delayed `ACK` from the dead/slow worker is strictly rejected (`409`). Supporting `--clock-mode virtual` eliminates sleep flakiness in lease and backoff testing.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L2+L3+L4+L5`)**: Monotonic/virtual clock & UUIDv7 entropy (`L2`), WAL `fsync` (`L3`), raw TCP sockets via `#52 http1x` (`L4`), concurrent dispatch & timer wakeup (`L5`).
- **Honor-System Guideline**: Implement the priority/delay dual-heap scheduler (`#26 bitpackx`), lease ownership state machine, idempotency table, and crash-safe WAL recovery (`#47 walx`) yourself in `jobqx`; do not use SQLite, Redis, or external queue/scheduler libraries.

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
lease-jobq --listen 127.0.0.1:0 --data-dir <DIR> [--clock-mode real|virtual]
```
- Invalid flags or missing `--listen` / `--data-dir` -> diagnostic to `stderr`, exit `2`.
- Binds TCP listener and immediately flushes `READY 127.0.0.1:<port>\n` to `stdout`.
- **Graceful Shutdown Contract**: On **`stdin` EOF**, `SIGTERM`, or `SIGINT`, stops accepting requests, flushes and `fsync`s the WAL, closes FDs, and exits `0`.

### HTTP/1.1 + JSON Wire Endpoints
1. **`POST /jobs`** — Enqueue a job:
   - Request JSON:
     ```json
     {"queue":"default","payload":{"task":"send"},"priority":10,"delay_ms":0,"lease_ms":5000,"max_retries":3,"backoff_base_ms":100,"idempotency_key":"k-1"}
     ```
     Defaults: `queue="default"`, `priority=0` (higher integer = higher priority), `delay_ms=0`, `lease_ms=5000`, `max_retries=3`, `backoff_base_ms=100`, `idempotency_key=""`.
   - If non-empty `idempotency_key` already exists in queue, return `200 OK` with existing `{"job_id": "...", "state": "...", "deduplicated": true}` without creating a duplicate job!
   - Otherwise persist `ENQUEUE` to WAL (`fsync`), place in `ready` heap (`delay_ms == 0`) or `delayed` timer heap (`run_at = now + delay_ms`), return `201 Created`:
     `{"job_id": "<uuidv7>", "state": "ready"|"delayed", "deduplicated": false}`.
2. **`POST /jobs/lease`** — Lease highest-priority ready job:
   - Request JSON: `{"queue": "default", "worker_id": "w1", "lease_ms": 5000}` (`lease_ms` optional override).
   - First sweeps due `delayed`/`leased` timers (`<= clock.Now()`). Pops highest-priority `ready` job (`(priority DESC, seq ASC)`), mints fresh unique `lease_token` (`#20 logx.UUIDv7`), sets `lease_until = now + lease_ms`, persists `LEASE` to WAL (`fsync`), returns `200 OK`:
     `{"job_id": "...", "lease_token": "...", "payload": ..., "attempt": <int>, "lease_until_ms": <int64>}`.
   - If no job ready: returns `204 No Content` (or `200 OK` `{"job": null}` — specify `204 No Content` when empty!).
3. **`POST /jobs/ack`** — Acknowledge completion:
   - Request JSON: `{"job_id": "...", "lease_token": "..."}`.
   - Succeeds (`200 OK {"ok": true}`) **ONLY** if job exists, `state == "leased"`, and `job.lease_token == req.lease_token` (persisting `ACK` to WAL + `fsync`).
   - If job is not `leased` or `lease_token` mismatches -> **`409 Conflict`** `{"error": "stale_lease"}` (MUST NOT modify the active job!).
4. **`POST /jobs/nack`** — Explicit failure / retry:
   - Request JSON: `{"job_id": "...", "lease_token": "...", "error": "..."}`.
   - Same `lease_token` check (`409` if stale). Increments `attempts`; if `attempts >= max_retries`, moves job to `dlq`; else sets `run_at = now + backoff_base_ms * 2^(attempts-1)` in `delayed` heap. Persists `NACK`/`DLQ` (`fsync`), returns `200 OK {"state": "delayed"|"dlq", "attempts": <int>}`.
5. **`GET /jobs/<job_id>`** & **`GET /queues/<queue>/stats`** & **`GET /queues/<queue>/dlq`**:
   - Stats JSON: `{"queue": "...", "ready": <int>, "delayed": <int>, "leased": <int>, "acked": <int>, "dlq": <int>}`.
   - DLQ JSON: `{"jobs": [{"job_id": "...", "payload": ..., "attempts": <int>, "last_error": "..."}]}`.
6. **`POST /_clock/advance`** (when `--clock-mode virtual`):
   - Request JSON: `{"ms": <non-negative int64>}` -> advances virtual clock by `ms`, processes all expired leases and due delayed jobs (`fsync`ing transitions to WAL), returns `200 OK {"now_ms": <int64>, "expired": <int>, "promoted": <int>}`.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

```text
// Dual Binary Min-Heaps (#26 bitpackx) + Fencing lease_token + WAL (#47 walx)
// ReadyHeap ordered by: (-priority, seq)
// TimerHeap ordered by: (deadline_ms, seq, job_id, gen_token)

FUNCTION sweep_timers(state, now_ms):
    WHILE NOT timer_heap.empty() AND timer_heap.peek().deadline_ms <= now_ms:
        ev = timer_heap.pop()
        job = state.jobs[ev.job_id]
        // Lazy invalidation: ignore stale timer entries from previous attempts!
        IF ev.gen_token != job.timer_gen: CONTINUE

        IF job.state == DELAYED:
            job.state = READY
            ready_heap.push((-job.priority, job.seq, job.id))
            wal_append(WAL_PROMOTE, job.id)
        ELSE IF job.state == LEASED:
            // Lease expired! Invalidate old lease_token by clearing or rotating
            job.attempts += 1
            job.lease_token = ""
            IF job.attempts >= job.max_retries:
                job.state = DLQ
                wal_append(WAL_DLQ, job.id, job.attempts)
            ELSE:
                job.state = READY
                ready_heap.push((-job.priority, job.seq, job.id))
                wal_append(WAL_EXPIRE_REQUEUE, job.id, job.attempts)
    wal_fsync_if_dirty()

FUNCTION handle_ack(state, job_id, token) -> HTTPResult:
    sweep_timers(state, clock.now_ms())
    job = state.jobs.get(job_id)
    IF job == NONE OR job.state != LEASED OR job.lease_token != token:
        RETURN 409, {"error": "stale_lease"}
    job.state = ACKED
    job.lease_token = ""
    job.timer_gen += 1
    wal_append_fsync(WAL_ACK, job_id, token)
    RETURN 200, {"ok": true}

// Crash Recovery on Startup:
// Replay WAL records sequentially (truncating any partial/CRC-invalid tail):
// Rebuild state.jobs, idempotency_map, ready_heap, and timer_heap deterministically!
// Any job still in LEASED state with lease_until <= now (or re-anchored to recovery now)
// remains fenced by its persisted lease_token with zero duplicate active leases.
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `priority_delay_and_ack` | Enqueue mixed priorities (`1, 10, 5`) + delayed job (`delay_ms: 1000`); verify priority order (`10, 5, 1`), `204` before delay, advance virtual clock `1000 ms`, lease and `ACK` | `CustomFunc` |
| `conformance` | `stale_lease_token_fencing` | Worker-A leases job (`token_1`); advance clock past `lease_ms`; Worker-B leases re-queued job (`token_2`); Worker-A sends delayed `ACK` with `token_1` -> **`409` rejected**, job stays leased to Worker-B and completes on Worker-B `ACK(token_2)` | `CustomFunc` |
| `conformance` | `poison_pill_backoff_dlq_and_idempotency` | Poison job with `max_retries = 3` fails via `NACK`/expiry across virtual-clock backoff steps -> lands in `/dlq` after exact 3 attempts; duplicate `idempotency_key` returns `deduplicated: true` | `CustomFunc` |
| `conformance` | `sigkill_broker_crash_recovery` | Enqueue mixed ready, delayed, leased, acked, and DLQ jobs; `SIGKILL` broker mid-run; restart broker on same `--data-dir`; verify **0 lost acked/ready/dlq jobs** and **0 duplicate active leases** | `CustomFunc` |
| `adversarial` | `invalid_flags_and_unknown_ack` | Missing `--data-dir` -> exit `2`; unknown `job_id` `ACK` -> `409`; negative `POST /_clock/advance` -> `400`; `stdin` EOF exits `0` | `ExitAndNonEmptyStderr` / `CustomFunc` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_priority_lease_and_recovery` | `N = 100` vs `10N = 1,000` mixed priority/delayed/idempotent jobs across 4 concurrent workers + poison-pill DLQ + mid-flight `SIGKILL` + restart | 100% acked/DLQ completeness, 0 duplicate leases, `PeakRSS <= M_base + 48 MiB`, `ScalingRatio <= 25.0`, timeout `45s` | `DP-09`, `DP-10`, `DP-11` |

---

## 6. Stdlib Reuse Contract (`jobqx`)

Export from `jobqx` for `#64–#100`:
- `Broker`, `Job`, `Lease`, `QueueStats`
- `Scheduler` (dual-heap priority + timer engine) — directly reused by `#100 plforge` background job pipeline.
