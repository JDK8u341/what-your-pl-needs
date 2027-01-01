# Challenge #65: Fault-Tolerant Supervision Tree & Mailbox Runner (`supervise-tree`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#65` / `supervise-tree` |
| **Stage** | Stage 7 — Concurrency, Resilience & Distributed Systems (`#61–#70`) |
| **Host Primitive Tier** | `L3+L4+L5` (`SIGTERM`/optional supervised subprocess isolation, local TCP JSON-RPC socket, concurrent mailbox/supervisor runtime) |
| **Harness Mode** | `net-protocol` |
| **Primary Breakthrough** | Paradigm-agnostic **Erlang/OTP-style supervision tree** with bounded backpressure mailboxes (`drop_oldest` / `reject`), failure containment (worker faults never crash the supervisor daemon), deterministic `one_for_one` / `one_for_all` / `rest_for_one` restart ordering, sliding-window `max_restarts` escalation, and reverse-order graceful shutdown |
| **Design Pressures** | `DP-07` (Zero leaked/zombie worker tasks or OS child processes on stop/restart/shutdown), `DP-09` (Bounded mailbox flood backpressure without OOM; fault containment across concurrent workers), `DP-13` (Tree topology traversal & strict reverse-declaration stop / forward-declaration start causal ordering) |
| **Contributes Stdlib** | `supervisex` — Hierarchical supervision tree, bounded mailbox actor/worker runtime, intensity breaker, and causal lifecycle event log |
| **Reuses Stdlib** | `#11` (`jsonx`), `#20` (`logx`), `#38` (`graphx`), `#45` (`procx`), `#50` (`jsonrpcx`) |

---

## 1. Objective & Real-World Utility

Build `supervise-tree`, a fault-tolerant hierarchical supervision daemon (`supervisex`) controlled via `#50 jsonrpcx` JSON-RPC 2.0 over TCP. Users construct multi-level trees of supervisors and named workers with bounded mailboxes (`drop_oldest` or `reject`), inject faults (`CRASH`, `SLOW`, `FLOOD`), observe exact causal lifecycle logs (`stopped`, `started`, `restarted`, `escalated`), and rely on intensity circuit-breaking (`max_restarts` within `window_ms`) and clean reverse-order shutdown.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L3+L4+L5`)**: `SIGTERM`/optional OS subprocess isolation via `#45 procx` (`L3`), local TCP sockets (`L4`), concurrent worker tasks/goroutines/actors + bounded mailboxes + timers (`L5`).
- **Honor-System Guideline**: Implement the supervision tree topology, restart strategies, sliding-window intensity breaker, bounded mailbox policies, and causal event log yourself in `supervisex`; do not embed Erlang/OTP, Akka, or external actor/supervisor frameworks.

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
supervise-tree --listen 127.0.0.1:0
```
- Invalid flags or missing `--listen` -> diagnostic to `stderr`, exit `2`.
- Binds TCP listener and immediately flushes `READY 127.0.0.1:<port>\n` to `stdout`.
- **Graceful Shutdown Contract**: On **`stdin` EOF**, `SIGTERM`, or `SIGINT`, stops accepting new RPCs, shuts down the entire supervision tree in **strict reverse declaration / children-before-parent order** (waiting for all workers / `#45 procx` child processes to exit cleanly with zero orphans), and exits `0`.

### Wire Protocol (`#50 jsonrpcx` `Content-Length` JSON-RPC 2.0 over TCP)
Methods:
1. **`tree.add_supervisor`**:
   - Params: `{"id": "sup_a", "parent": "root", "strategy": "one_for_one"|"one_for_all"|"rest_for_one", "max_restarts": 3, "window_ms": 5000}`
   - Pre-initialized `"root"` supervisor exists with default `one_for_one`, `max_restarts: 5`, `window_ms: 5000` (configurable via `tree.configure_root`).
   - Returns `{"ok": true}` (duplicate ID or unknown parent -> JSON-RPC error `-32602`).
2. **`tree.add_worker`**:
   - Params: `{"id": "w1", "parent": "sup_a", "mailbox_cap": 16, "overflow": "drop_oldest"|"reject", "mode": "inproc"|"subproc"}`
   - Appends child to `parent`'s ordered child list and emits `started` event.
3. **`worker.send`**:
   - Params: `{"id": "w1", "op": "ECHO"|"CRASH"|"SLOW"|"FLOOD", "payload": "...", "delay_ms": 0, "count": 1}`
   - `ECHO`: replies `{"ok": true, "reply": "<payload>"}` after mailbox delivery.
   - `SLOW`: sleeps `delay_ms` inside worker without blocking sibling workers.
   - `FLOOD`: enqueues `count` messages rapidly into worker's bounded mailbox; returns `{"accepted": <int>, "dropped": <int>, "rejected": <int>}`.
   - `CRASH`: triggers deterministic worker crash (in `inproc` via panic/error containment, or in `subproc` via child exit `1`); returns `{"triggered": true}` immediately while supervisor executes restart asynchronously/deterministically.
4. **`tree.events`**:
   - Params: `{"since_seq": 0}` -> returns `{"events": [{"seq": 1, "ts_ms": ..., "node": "w1", "parent": "sup_a", "kind": "started"|"crashed"|"stopped"|"restarted"|"escalated"}]}` strictly ordered by causal `seq`.
5. **`tree.status`**:
   - Returns `{"nodes": {"w1": {"kind": "worker", "state": "running"|"stopped"|"failed", "restarts": <int>, "mailbox_len": <int>}, ...}}`.

### Restart & Escalation Semantics
- **`one_for_one`**: stop/clean up only crashed child `C`, then start `C`.
- **`one_for_all`**: stop all running children `[C_n .. C_1]` in **reverse declaration order**, then start `[C_1 .. C_n]` in **forward declaration order**.
- **`rest_for_one`**: for crashed child `C_i` in `[C_1 .. C_n]`, stop `[C_n .. C_i]` in **reverse declaration order**, then start `[C_i .. C_n]` in **forward declaration order**.
- **Intensity Breaker**: record restart timestamp for each child restart triggered in `sup`. Prune timestamps older than `now - window_ms`. If `len(restarts) > max_restarts`, `sup` stops all its children in reverse order, emits `escalated` event for `sup`, and triggers `sup`'s failure on `sup.parent`! (If `root` exceeds intensity, `root` stops its subtree safely and records `escalated` without crashing the daemon.)

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

```text
// Fault-Contained Supervision Tree State Machine
FUNCTION handle_child_crash(sup: Supervisor, child_idx: int, now_ms: i64):
    child = sup.children[child_idx]
    emit_event(child.id, sup.id, "crashed")

    // Check sliding window intensity BEFORE restarting
    prune_older_than(sup.restart_times, now_ms - sup.window_ms)
    push_back(sup.restart_times, now_ms)
    IF len(sup.restart_times) > sup.max_restarts:
        stop_children_reverse(sup, len(sup.children) - 1, 0)
        emit_event(sup.id, sup.parent_id, "escalated")
        IF sup.parent != NONE:
            handle_child_crash(sup.parent, index_of(sup.parent, sup), now_ms)
        RETURN

    // Determine restart slice [start_i .. len(children)-1]
    MATCH sup.strategy:
        ONE_FOR_ONE:
            stop_node(child)
            start_node(child, is_restart = true)
        ONE_FOR_ALL:
            stop_children_reverse(sup, len(sup.children) - 1, 0)
            start_children_forward(sup, 0, len(sup.children) - 1)
        REST_FOR_ONE:
            stop_children_reverse(sup, len(sup.children) - 1, child_idx)
            start_children_forward(sup, child_idx, len(sup.children) - 1)

FUNCTION stop_node(node):
    IF node.is_supervisor:
        stop_children_reverse(node, len(node.children) - 1, 0)
    ELSE:
        signal_and_wait_worker_exit(node)                  // zero orphan tasks or child PIDs!
    node.state = STOPPED
    emit_event(node.id, node.parent_id, "stopped")
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `one_for_one_and_echo` | Build 2-level tree, `ECHO` on sibling workers, `CRASH` `w1` -> `w1` restarts while `w2` stays untouched (`restarts == 0`) | `CustomFunc` |
| `conformance` | `one_for_all_and_rest_for_one_ordering` | 4 ordered workers `[w1, w2, w3, w4]`; under `rest_for_one`, crashing `w2` emits `stopped` in order `w4, w3, w2` and `started`/`restarted` in order `w2, w3, w4` (`w1` untouched!); under `one_for_all`, all 4 stop reverse then start forward | `CustomFunc` |
| `conformance` | `intensity_escalation_and_subproc_isolation` | 3-level tree (`root -> mid -> leaf`) with `mid.max_restarts = 2`: crash `leaf` 3 times -> `mid` emits `escalated` and `root` restarts `mid`+subtree; `subproc` worker crash contained with zero leaked child PIDs | `CustomFunc` |
| `conformance` | `bounded_mailbox_backpressure` | Worker slowed with `SLOW`, `FLOOD` 500 messages against `mailbox_cap = 8` in both `drop_oldest` and `reject` modes -> zero OOM, exact `accepted + dropped + rejected == 500` | `CustomFunc` |
| `adversarial` | `bad_rpc_and_reverse_eof_shutdown` | Duplicate node ID / unknown parent returns JSON-RPC error without panic; closing `stdin` stops entire 3-level tree in reverse order and exits `0` | `CustomFunc` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_high_frequency_crash_storms` | 3-level tree of 25 workers (`inproc` + `subproc`), `N = 200` vs `10N = 2,000` mixed `ECHO`/`FLOOD`/`CRASH` RPCs across `one_for_one` & `rest_for_one` | Zero daemon crashes, zero zombie/orphan processes, `PeakRSS <= M_base + 48 MiB`, `ScalingRatio <= 25.0`, timeout `45s` | `DP-07`, `DP-09`, `DP-13` |

---

## 6. Stdlib Reuse Contract (`supervisex`)

Export from `supervisex` for `#66–#100`:
- `SupervisorTree`, `SupervisorSpec`, `WorkerSpec`, `Strategy` (`OneForOne`, `OneForAll`, `RestForOne`)
- `LifecycleEvent`, `BoundedMailbox` — directly reused by `#100 plforge` service supervisor.
