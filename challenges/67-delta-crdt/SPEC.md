# Challenge #67: Delta-State CRDT Collaborative Sync Engine (`delta-crdt`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#67` / `delta-crdt` |
| **Stage** | Stage 7 — Concurrency, Resilience & Distributed Systems (`#61–#70`) |
| **Host Primitive Tier** | `L5` (`L0` stdio + `L5` event-driven multi-replica sync) |
| **Harness Mode** | `multi-node-sim` (`cli-stdio`) |
| **Primary Breakthrough** | Composable **Delta-State CRDTs** obeying join-semilattice algebraic laws (**commutativity, associativity, idempotence**) — **PN-Counter**, **OR-Set** (causal Dot Context with Add-Wins), **LWW-Map** (Hybrid Logical Clock), and **RGA Sequence CRDT** (deterministic `(lamport_ts, replica_id)` total-order tie-breaking for collaborative text) |
| **Design Pressures** | `DP-10` (Message duplication 3x, arbitrary reordering, and network partitions across 5 replicas without divergence), `DP-13` (Causal dot tracking & strict antisymmetric RGA total order so concurrent same-offset text edits converge byte-for-byte in any merge order) |
| **Contributes Stdlib** | `crdtx` — PN-Counter, Dot-Context OR-Set, HLC LWW-Map, RGA text CRDT, and delta-state anti-entropy sync node |
| **Reuses Stdlib** | `#05` (`mapx`), `#06` (`sortx`), `#11` (`jsonx`), `#66` (`swimx`) |

---

## 1. Objective & Real-World Utility

Build `delta-crdt`, an offline-first multi-replica collaborative sync engine (`crdtx`). Users can edit shared counters, sets, key-value maps, and collaborative text documents independently across disconnected replicas; upon reconnection, replicas exchange compact **delta states** over `#66 swimx`-style anti-entropy and deterministically converge to the exact same state regardless of packet drops, reordering, or 3x duplication.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L0+L5`)**: `stdin`/`stdout`/`stderr` (`L0`), concurrent/event-driven message loop and periodic sync ticks (`L5`).
- **Honor-System Guideline**: Implement the PN-Counter, causal Dot-Context OR-Set, HLC LWW-Map, RGA sequence tree/list, and delta join-semilattice merge operators yourself in `crdtx`; do not call external CRDT libraries (`automerge`, `yrs`, `yjs`).

---

## 3. Exact CLI & Wire Contract

### Invocation Modes

#### 1. Algebraic Law & Offline Trace Mode (`cli-stdio`)
```text
delta-crdt eval [FILE]
```
- Reads JSON trace/workload from `FILE` or `stdin`:
  - `{"mode": "verify_laws", "seed": 42, "trials": 500}` -> generates/merges 500 random triples `(A, B, C)` across all 4 CRDT types, verifies `join(A, B) == join(B, A)` (commutativity), `join(join(A, B), C) == join(A, join(B, C))` (associativity), and `join(A, A) == A` (idempotence), emitting `{"ok": true, "trials": 500}` to `stdout` (exit `0`, or `1` if violated).
  - `{"mode": "trace", "replicas": [...], "ops": [...]}` -> executes offline replica ops + merge schedule and prints final converged state JSON.

#### 2. Maelstrom Multi-Replica Sync Node (`multi-node-sim`, default or `serve`)
```text
delta-crdt [serve]
```
- Speaks Maelstrom JSON-over-stdio (`#66 swimx` envelope) and exits `0` on `stdin` EOF:
  - `init` -> `init_ok`
  - `crdt_op`:
    - `{"crdt": "pn", "op": "inc"|"dec", "delta": <int>}`
    - `{"crdt": "orset", "op": "add"|"remove", "elem": "<str>"}`
    - `{"crdt": "lwwmap", "op": "put"|"del", "key": "<str>", "val": <json>, "wall_ms": <int64>}`
    - `{"crdt": "rga", "op": "insert"|"delete", "index": <int>, "text": "<str>", "count": <int>}`
    -> mutates local state, records compact delta, replies `crdt_op_ok`.
  - `crdt_read` -> replies `crdt_read_ok` with:
    `{"pn": <int64>, "orset": [<sorted strings>], "lwwmap": {<sorted k: v>}, "rga": "<string>"}`.
  - `crdt_sync` / `crdt_delta` -> anti-entropy delta exchange with peers (idempotent `join(local, delta)`), ensuring 100% convergence even under 3x duplicate delivery and arbitrary reordering.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

```text
// 1. PN-Counter: P[r] = max(A.P[r], B.P[r]), N[r] = max(A.N[r], B.N[r]); value = sum(P) - sum(N)
//    Note: max() per replica guarantees 5x duplicate delivery never over-counts!

// 2. OR-Set (Observed-Remove with Causal Dot Context):
//    State = { entries: Set<(elem, replica, counter)>, ctx: Map<replica, max_counter> }
//    add(e): dot = (self, ctx[self] + 1); ctx[self] += 1; entries.add((e, dot))
//    remove(e): remove all (e, d) currently in entries (ctx retains d!)
//    join(A, B):
//      kept = { (e, d) IN A.entries : (e, d) IN B.entries OR NOT B.ctx.contains(d) }
//           U { (e, d) IN B.entries : (e, d) IN A.entries OR NOT A.ctx.contains(d) }
//      ctx  = pointwise_max(A.ctx, B.ctx)
//    Concurrent add(x) on R1 + remove(x) on R2: R2's ctx does NOT contain R1's new dot -> Add-Wins!

// 3. LWW-Map with HLC (physical_ms, logical, replica_id):
//    Total order: compare(h1, h2) lexicographically on (physical_ms, logical, replica_id).
//    Each key stores (value_or_tombstone, hlc); join picks entry with larger HLC.

// 4. RGA (Replicated Growable Array) for Collaborative Text:
//    Each character node has unique ID = (lamport_ts: u64, replica_id: string),
//    origin_left: NodeID (HEAD if inserted at index 0), char: Rune, deleted: bool.
//    Total order on sibling nodes sharing the SAME origin_left:
//      higher lamport_ts comes FIRST; ties broken by higher replica_id (UTF-8 lexicographical)!
//    Because every node's insertion position depends ONLY on origin_left + immutable ID order
//    (and deletions only set tombstone `deleted = true`), join(A, B) is strictly commutative,
//    associative, and idempotent regardless of merge order!
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `algebraic_laws_500_trials` | `delta-crdt eval` verifies commutativity, associativity, and idempotence over 500 random pairs/triples for PN-Counter, OR-Set, LWW-Map, and RGA | `CanonicalJSON` |
| `conformance` | `orset_add_wins_and_pn_dup` | Concurrent `add("x")` + `remove("x")` across partitioned replicas converges to `["x"]` (Add-Wins); 5x duplicated PN-Counter delta converges to exact sum | `CustomFunc` |
| `conformance` | `rga_concurrent_same_offset_edits` | Two offline replicas both insert multi-char UTF-8 strings at index `0` and index `3` + overlapping deletes; merged in opposite orders `(A+B)` vs `(B+A)` -> byte-identical final string | `CustomFunc` |
| `adversarial` | `empty_ops_and_bad_args` | Delete out-of-bounds in RGA handled safely without panic; invalid JSON / flags -> exit `1` or `2` | `ExitAndNonEmptyStderr` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_5node_chaos_delta_convergence` | 5-node Maelstrom cluster under partitions, message reordering, and **3x duplicate delivery**, executing `N = 200` vs `10N = 2,000` mixed PN/OR-Set/LWW-Map/RGA edits | 100% identical converged state & byte-identical RGA text across all 5 replicas, `PeakRSS <= M_base + 32 MiB`/node, `ScalingRatio <= 25.0`, timeout `45s` | `DP-10`, `DP-13` |

---

## 6. Stdlib Reuse Contract (`crdtx`)

Export from `crdtx` for `#68–#100`:
- `PNCounter`, `ORSet`, `LWWMap`, `RGAText`, `HLC`
- `DeltaMergeable` state abstractions — directly reused by `#100 plforge` multi-region collaborative metadata store.
