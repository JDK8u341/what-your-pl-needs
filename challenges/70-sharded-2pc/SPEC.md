# Challenge #70: Sharded 2PC Distributed Transaction Engine (`sharded-2pc`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#70` / `sharded-2pc` |
| **Stage** | Stage 7 — Concurrency, Resilience & Distributed Systems (`#61–#70`, Stage 7 Capstone → **`Progress = 70`**) |
| **Host Primitive Tier** | `L3+L4+L5` (`fsync` coordinator decision log & shard WALs, inter-node TCP sockets, concurrent transaction & deadlock-prevention scheduling) |
| **Harness Mode** | `multi-node-sim` (`fs-sandbox`) |
| **Primary Breakthrough** | Cross-shard **Atomic Two-Phase Commit (2PC)** over `#69` consistent-hash shards with persistent coordinator decision WAL (`#47`/`#68`), **Snapshot Isolation**, **Wound-Wait** deterministic distributed deadlock prevention, and **exact `PREPARE_OK` crash-window recovery** of in-doubt shard locks |
| **Design Pressures** | `DP-10` (Exact proxy-intercepted 2PC coordinator `SIGKILL` both **before** and **after** persisting `DECISION=COMMIT` on `PREPARE_OK`, plus cross-shard `T1(A->B)` vs `T2(B->A)` deadlock storm), `DP-11` (Zero torn commits, zero dirty reads, zero lost updates, and 100% invariant balance conservation across `SIGKILL` restarts) |
| **Contributes Stdlib** | `tx2pcx` — 2PC distributed transaction coordinator, Wound-Wait transactional shard lock manager, Snapshot Isolation MVCC store, and in-doubt recovery engine |
| **Reuses Stdlib** | `#11` (`jsonx`), `#24` (`cborx`), `#47` (`walx`), `#54` (`respx`), `#68` (`raftx`), `#69` (`dynamox`) |

---

## 1. Objective & Real-World Utility

Build `sharded-2pc`, the **Stage 7 Capstone (`Progress = 70`)**: a horizontally sharded distributed transactional KV engine (`tx2pcx`) spanning 3+ independent shard processes and a coordinator. Clients execute multi-key cross-shard ACID transactions (`BEGIN`, `GET`, `PUT`, `COMMIT`, `ABORT`) under Snapshot Isolation with Wound-Wait deadlock prevention. When the coordinator crashes inside the classic 2PC `PREPARE_OK` uncertainty window (either before or after durable decision logging), restarting the coordinator cleanly resolves every shard's in-doubt lock with zero torn transactions.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L3+L4+L5`)**: WAL `fsync` (`L3`), raw TCP sockets (`L4`), concurrent client/shard RPC scheduling (`L5`).
- **Honor-System Guideline**: Implement the 2PC coordinator state machine, durable decision WAL, shard `PREPARED`/`IN_DOUBT` lock table, Snapshot Isolation versioning, and Wound-Wait deadlock prevention yourself in `tx2pcx`; do not call external distributed transaction managers or SQL databases.

---

## 3. Exact CLI & Wire Contract

### Invocation
- **Shard Process**:
  ```text
  sharded-2pc --role shard --shard-id <SID> --listen 127.0.0.1:0 --data-dir <DIR>
  ```
- **Coordinator Process**:
  ```text
  sharded-2pc --role coordinator --listen 127.0.0.1:0 --data-dir <DIR> --shards s0=127.0.0.1:p0,s1=127.0.0.1:p1,s2=127.0.0.1:p2 [--fault-point none|pre_commit_log|post_commit_log]
  ```
- Both roles immediately flush `READY 127.0.0.1:<port>\n` to `stdout`, and treat **`stdin` EOF**, `SIGTERM`, or `SIGINT` as graceful shutdown (`fsync` WALs, close sockets, exit `0`). Invalid flags -> `stderr`, exit `2`.

### Client & Coordinator-Shard Wire Protocol (HTTP/1.1 or Length/Line JSON over TCP)
Specify canonical JSON-over-HTTP (or TCP line JSON; HTTP/1.1 JSON on coordinator & shards):
1. **Client -> Coordinator**:
   - `POST /tx/begin` -> `200 OK {"tx_id": <u64>, "read_ts": <u64>}` (strictly increasing `tx_id`)
   - `POST /tx/get` (`{"tx_id": u64, "key": "..."}`) -> `200 OK {"found": bool, "value": <json>}` (reads committed snapshot `<= read_ts` or buffered local write; NEVER reads uncommitted/in-doubt writes!)
   - `POST /tx/put` (`{"tx_id": u64, "key": "...", "value": <json>}`) -> buffers/acquires intent or routes to shard via `#69 dynamox.HashRing`; returns `200 OK` or `409 Conflict` (`{"aborted": true, "reason": "wound"|"write_conflict"}`)
   - `POST /tx/commit` (`{"tx_id": u64}`) -> runs 2PC across touched shards; returns `200 OK {"committed": true, "commit_ts": u64}` or `409 Conflict {"committed": false}`
   - `POST /tx/abort` (`{"tx_id": u64}`) -> sends `ABORT` to touched shards, returns `200 OK {"aborted": true}`
   - `GET /snapshot/all` -> reads consistent committed state across all shards (`{"kv": {...}}`).
2. **Coordinator <-> Shard RPC** (JSON messages easily inspectable by `FaultProxy` `InterceptRule`!):
   - `POST /shard/prepare`: `{"type": "PREPARE", "tx_id": u64, "read_ts": u64, "writes": [{"key": k, "value": v}]}`
     -> Shard checks write-write conflict (`latest_commit_ts > read_ts`) and applies **Wound-Wait** lock acquisition; if valid, persists `PREPARED` + writes to shard WAL (`fsync`) and replies `{"type": "PREPARE_OK", "tx_id": u64, "shard_id": sid}` (else `{"type": "PREPARE_ABORT", "tx_id": u64, "reason": "..."}`).
   - `POST /shard/commit`: `{"type": "DO_COMMIT", "tx_id": u64, "commit_ts": u64}` -> persists `COMMITTED`, installs version at `commit_ts`, releases locks, replies `{"type": "COMMIT_ACK", "tx_id": u64}` (idempotent!).
   - `POST /shard/abort`: `{"type": "DO_ABORT", "tx_id": u64}` -> persists `ABORTED`, discards staged writes, releases locks, replies `{"type": "ABORT_ACK", "tx_id": u64}` (idempotent!).
   - On coordinator startup recovery: reads coordinator WAL, resolves every unresolved `TX_STARTED` without `DECISION=COMMIT` as `ABORT`, and replays `DO_COMMIT` / `DO_ABORT` for any unresolved `DECISION` until all shards confirm `ACK`!
   - **Deterministic Crash Window**: `FaultProxy` intercepts `PREPARE_OK` payloads cleanly, AND coordinator optionally honors `--fault-point pre_commit_log` / `post_commit_log` (terminating immediately before or after `fsync(DECISION=COMMIT)` once all `PREPARE_OK`s arrive).

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

```text
// Wound-Wait Deadlock Prevention on Shard Lock Table:
//   Each transaction has unique monotonic timestamp tx.tx_id (smaller = older!).
FUNCTION acquire_write_lock(shard, key, req_tx_id, read_ts) -> ENUM { OK, WAIT, WOUNDED, CONFLICT }:
    IF shard.latest_commit_ts(key) > read_ts:
        RETURN CONFLICT                                    // First-Committer-Wins SI check!
    holder = shard.locks.get(key)
    IF holder == NONE OR holder == req_tx_id:
        shard.locks[key] = req_tx_id
        RETURN OK
    IF req_tx_id < holder:                                 // Older wounds younger!
        mark_wounded(shard, holder)
        release_holder_locks(shard, holder)
        shard.locks[key] = req_tx_id
        RETURN OK
    ELSE:                                                  // Younger waits on older (never cyclic!)
        RETURN WAIT

// Coordinator 2PC + Crash Recovery
FUNCTION coordinator_commit(coord, tx):
    IF len(tx.touched_shards) == 0: RETURN COMMITTED
    coord_wal_fsync(TX_PREPARING, tx.id, tx.touched_shards)

    // Phase 1: Parallel PREPARE to all touched shards
    ok_all = true
    FOR shard IN tx.touched_shards:
        resp = rpc_prepare(shard, tx.id, tx.read_ts, tx.writes_for[shard])
        IF resp.type != "PREPARE_OK": ok_all = false

    IF NOT ok_all:
        coord_wal_fsync(DECISION_ABORT, tx.id)
        broadcast_idempotent_abort(tx.touched_shards, tx.id)
        RETURN ABORTED

    // --- Fault Window A: pre_commit_log (crash BEFORE writing DECISION_COMMIT) ---
    // On restart: no DECISION_COMMIT in WAL -> coordinator aborts across all shards!
    commit_ts = next_monotonic_ts(coord)
    coord_wal_fsync(DECISION_COMMIT, tx.id, commit_ts, tx.touched_shards)

    // --- Fault Window B: post_commit_log (crash AFTER DECISION_COMMIT, BEFORE DO_COMMIT) ---
    // On restart: DECISION_COMMIT IS in WAL -> coordinator replays DO_COMMIT until all ACK!
    broadcast_idempotent_commit(tx.touched_shards, tx.id, commit_ts)
    coord_wal_fsync(TX_DONE, tx.id)
    RETURN COMMITTED
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `cross_shard_atomic_transfer` | 3 shards, 6 accounts (`balance = 1000` each = `6000`); execute cross-shard transfer (`A -= 200, B += 200`) and verify total balance `6000` | `CustomFunc` |
| `conformance` | `exact_prepare_ok_crash_windows` | Proxy observes `PREPARE_OK`; the documented fault-point causes an observed abnormal coordinator exit: (a) crash coordinator **before** `DECISION=COMMIT` log -> restart resolves in-doubt locks to `ABORT` on all shards; (b) crash coordinator **after** `DECISION=COMMIT` log (before `DO_COMMIT`) -> restart replays `DO_COMMIT` so all shards commit; **0 torn states** in both windows! | `CustomFunc` |
| `conformance` | `wound_wait_cross_shard_deadlock` | Concurrent `T1(shard0:A -> shard1:B)` and `T2(shard1:B -> shard0:A)` deadlocking pair -> Wound-Wait deterministically wounds younger transaction, older commits, zero deadlock/hang | `CustomFunc` |
| `conformance` | `snapshot_isolation_and_no_dirty_reads` | Concurrent reader inspects `/snapshot/all` and `/tx/get` while in-flight/in-doubt transactions run -> zero dirty reads, zero lost updates, invariant total balance preserved | `CustomFunc` |
| `adversarial` | `shard_abort_and_idempotent_replay` | 1 shard rejects `PREPARE` -> coordinator aborts all shards; duplicate `DO_COMMIT`/`DO_ABORT` RPCs remain idempotent; `stdin` EOF exits `0` | `CustomFunc` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_concurrent_transfers_conservation_invariant` | 3 shards, 30 accounts (`total = 30,000`), 20 concurrent clients running `N = 50` vs `10N = 500` cross-shard transfers with concurrent snapshot polling, followed by separate cross-shard deadlock/isolation and both `PRE-COMMIT-LOG` & `POST-COMMIT-LOG` abnormal coordinator exit/restart fixtures (each scaling leg) | 0 permanent hangs, 0 torn commits, 0 dirty reads, **exact `total == 30,000`** on every polled intermediate & final transfer snapshot, `PeakRSS <= M_base + 48 MiB`/node, `ScalingRatio <= 25.0`, timeout `60s` | `DP-10`, `DP-11` |

---

## 6. Stdlib Reuse Contract (`tx2pcx`)

Export from `tx2pcx` for `#71–#100`:
- `Coordinator`, `ShardServer`, `TxState`, `LockManager` (Wound-Wait)
- Distributed atomic commit engine — directly reused by `#100 plforge` cross-service transactional workflows.
