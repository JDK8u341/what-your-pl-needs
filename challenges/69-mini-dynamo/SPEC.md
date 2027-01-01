# Challenge #69: Mini-Dynamo Consistent Hashing & Tunable Quorum KV (`mini-dynamo`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#69` / `mini-dynamo` |
| **Stage** | Stage 7 — Concurrency, Resilience & Distributed Systems (`#61–#70`) |
| **Host Primitive Tier** | `L3+L4+L5` (`fsync` local WAL KV, inter-node TCP sockets, concurrent quorum fanout & anti-entropy timers) |
| **Harness Mode** | `multi-node-sim` (`fs-sandbox`) |
| **Primary Breakthrough** | AP **decentralized Dynamo storage node** combining **SHA-256 Virtual-Node Consistent Hashing** (uniform balance + minimal migration), tunable **`N/R/W` Quorums**, **Vector Clocks with Siblings** conflict preservation (zero silent wall-clock LWW data loss!), **Read Repair**, **Hinted Handoff**, and **Merkle-Tree Anti-Entropy** (`< 5%` sync traffic on sparse divergence) |
| **Design Pressures** | `DP-01` (Hash ring CV `< 15%` & `< 25%` migration on node add; Merkle tree logarithmic diff sync `< 5%` bytes vs naive full-table sync), `DP-10` (3 vs 2 partition concurrent writes under `N=3, W=1, R=1` must return **both** Siblings until causally resolved), `DP-11` (Durable local WAL + Hinted Handoff replay across node downtime), `DP-13` (Vector clock partial order & Merkle tree comparison) |
| **Contributes Stdlib** | `dynamox` — Virtual-node SHA-256 hash ring, vector clock & sibling resolver, sloppy-quorum coordinator, hinted handoff store, and Merkle anti-entropy engine |
| **Reuses Stdlib** | `#23` (`cryptox`), `#42` (`snapx`), `#47` (`walx`), `#66` (`swimx`) |

---

## 1. Objective & Real-World Utility

Build `mini-dynamo`, an AP high-availability distributed key-value store (`dynamox`) inspired by Amazon's Dynamo paper and orthogonal to `#68` (`raft-kv`). Any node can coordinate reads/writes for any key by routing across a virtual-node consistent hash ring with configurable `(N, R, W)` quorums, tracking causal history via Vector Clocks (preserving concurrent **Siblings** rather than silently dropping writes), healing temporary outages with Hinted Handoff & Read Repair, and reconciling divergent replicas efficiently via `#42 snapx`-style Merkle trees.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L3+L4+L5`)**: Local WAL `fsync` via `#47 walx` (`L3`), raw TCP inter-node & client sockets (`L4`), concurrent quorum fanout and background anti-entropy/handoff timers (`L5`).
- **Honor-System Guideline**: Implement the SHA-256 virtual-node ring, vector clocks, sibling conflict resolution, hinted handoff queue, and Merkle-tree key-range anti-entropy yourself in `dynamox`; do not use external Dynamo/Riak/Cassandra or hash-ring libraries.

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
mini-dynamo --listen 127.0.0.1:0 --node-id <ID> --data-dir <DIR> [--vnodes 64] [--n 3] [--r 2] [--w 2] [--peers id=host:port,...]
```
- Invalid flags or missing `--listen` / `--node-id` / `--data-dir` -> diagnostic to `stderr`, exit `2`.
- Binds TCP listener and immediately flushes `READY 127.0.0.1:<port>\n` to `stdout`.
- **Graceful Shutdown Contract**: On **`stdin` EOF**, `SIGTERM`, or `SIGINT`, flushes local WAL and hint queues, closes sockets cleanly, and exits `0`.

### Client & Internal HTTP/1.1 + JSON Endpoints
1. **`GET /kv/<key>[?r=<R>]`**:
   - Routes to preference list of size `N` on the virtual-node ring; fans out local/RPC `internal_get` to healthy preference nodes (or sloppy fallback) until `R` responses arrive (or `503` if `< R` reachable).
   - Computes causal maximal versions via Vector Clocks:
     - If stale replicas were seen among the `R` responses, triggers **Read Repair** pushing the causal winner(s) back to stale replicas.
   - Returns `200 OK` (or `404` if absent):
     `{"key": "<k>", "values": ["v1", ...], "context": {"vc": {"n0": 1, ...}}}` (if concurrent conflict occurred, `values` contains **all** causal Siblings sorted deterministically!).
2. **`PUT /kv/<key>[?w=<W>]`**:
   - Body JSON: `{"value": "<v>", "context": {"vc": {"n0": 1, ...}}}` (`context` optional for fresh key).
   - Coordinator increments `vc[self_id] += 1` over client's `context.vc`.
   - Fans out `internal_put(key, value, new_vc)` to first `N` ring nodes; if any primary target node is unreachable, sends to next healthy node on ring with `hint_for: <target_id>` (**Hinted Handoff**).
   - Returns `200 OK` once `W` acks succeed (`503` if `< W`), returning `{"ok": true, "context": {"vc": ...}}`.
3. **Ring, Membership & Anti-Entropy Endpoints**:
   - `POST /_ring/join` (`{"node_id": "...", "addr": "..."}`) -> adds node's `vnodes` to ring (via `#66 swimx` membership view) and triggers key handoff; returns `{"moved_keys": <int>}`.
   - `GET /_ring/distribution` -> returns `{"counts": {"n0": ..., ...}, "vnodes": <int>}`.
   - `POST /_antientropy/sync` (`{"peer": "<id>"}`) -> runs Merkle-tree root/bucket comparison over shared key ranges (`1024` hash buckets / `#42 snapx` tree) and pulls/pushes ONLY differing buckets; returns `{"buckets_synced": <int>, "keys_repaired": <int>}`.
   - `POST /_handoff/flush` -> triggers immediate replay of stored hints to recovered targets (`{"replayed": <int>}`).
   - `POST /_local/tamper` (`{"key": "<k>", "value": "<v>", "vc": {...}}`) -> writes directly to local node storage only (for isolated replica divergence / Merkle anti-entropy testing).

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

```text
// 1. Virtual-Node Consistent Hash Ring (#23 SHA-256)
FUNCTION build_ring(nodes, vnodes_per_node):
    ring = []
    FOR node IN nodes:
        FOR v = 0 TO vnodes_per_node - 1:
            token = be64(sha256(node.id + "#" + int_to_str(v))[0..8])
            push_back(ring, (token, node.id))
    sort_by_token_asc(ring)

FUNCTION preference_list(ring, key, N) -> Array<NodeID>:
    h = be64(sha256(key)[0..8])
    idx = lower_bound(ring, h) % len(ring)
    result = []
    FOR step = 0 TO len(ring) - 1:
        nid = ring[(idx + step) % len(ring)].node_id
        IF nid NOT IN result:
            push_back(result, nid)
            IF len(result) == N: BREAK
    RETURN result

// 2. Vector Clock Causal Dominance & Sibling Preservation
//    vc_A <= vc_B iff for all k: vc_A[k] <= vc_B[k]
//    vc_A <  vc_B iff vc_A <= vc_B AND exists k: vc_A[k] < vc_B[k]
FUNCTION merge_versions(versions: Array<(Val, VC)>) -> Array<(Val, VC)>:
    // Keep only non-dominated (maximal) versions; identical (Val, VC) deduplicated!
    survivors = []
    FOR (v, vc) IN versions:
        IF any (v2, vc2) IN versions has vc < vc2: CONTINUE
        IF NOT contains(survivors, (v, vc)): push_back(survivors, (v, vc))
    RETURN survivors
//    Merged context VC for subsequent PUT = pointwise_max over all survivors!

// 3. Merkle Anti-Entropy over Partitioned Key Buckets (e.g., B = 256 or 1024 leaves)
//    Each leaf b stores SHA-256 over sorted (key, value, vc) records owned by (range, bucket=b).
//    Exchange root hash -> if equal, 0 keys transferred!
//    If unequal, descend binary Merkle tree (#42 snapx) requesting ONLY mismatched child subtrees
//    until reaching differing leaf buckets; exchange only keys inside those differing leaves!
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `quorum_put_get_5nodes` | 5-node cluster (`N=3, R=2, W=2`) executes 50 `PUT`/`GET` operations with vector clock context advancement | `CustomFunc` |
| `conformance` | `partition_siblings_and_merge` | Partition 5 nodes `(3 vs 2)` under `N=3, W=1, R=1`; write `"left"` on side A and `"right"` on side B to same key; heal partition -> `GET` returns **both Siblings** `["left", "right"]` (zero silent loss!); subsequent `PUT` with returned merged `context` collapses siblings to 1 value | `CustomFunc` |
| `conformance` | `hinted_handoff_and_read_repair` | Stop Node-3, perform `PUT` (`W=2`) -> stored as hint on healthy fallback; restart Node-3 and flush handoff -> Node-3 receives key; isolate-tamper Node-1 stale value, run `GET` (`R=2`) -> Read Repair updates Node-1 | `CustomFunc` |
| `conformance` | `ring_balance_and_scale_out` | 10,000 keys across 5 nodes (`vnodes = 64`): key count **CV `< 15%`**; join 6th node -> migrated keys **`< 25%`** (close to ideal `~1/6`) | `CustomFunc` |
| `adversarial` | `merkle_sparse_3of10k_sync_budget` | Populate 10,000 keys across nodes; tamper exactly **3/10,000** keys on one isolated replica via `/_local/tamper`; trigger Merkle `/_antientropy/sync` through byte-counting `FaultProxy` -> 100% convergence with proxy-measured sync traffic **`< 5%`** of full dataset bytes | `CustomFunc` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_5node_concurrent_quorum_and_handoff` | 5-node cluster via `FaultProxy` loading `N = 1,000` vs `10N = 10,000` keys, running quorum reads/writes, 1-node scale-out, and 3-key Merkle anti-entropy repair | CV `< 15%`, migration `< 25%`, Merkle bytes `< 5%`, `PeakRSS <= M_base + 48 MiB`/node, `ScalingRatio <= 25.0`, timeout `60s` | `DP-01`, `DP-10`, `DP-11`, `DP-13` |

---

## 6. Stdlib Reuse Contract (`dynamox`)

Export from `dynamox` for `#70–#100`:
- `HashRing` (`NewHashRing`, `AddNode`, `PreferenceList`), `VectorClock`, `MerkleBucketTree`
- Directly reused by `#70 tx2pcx` for consistent-hash shard routing.
