# Challenge #66: SWIM-Style Gossip Membership & Epidemic Broadcast Node (`swim-gossip`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#66` / `swim-gossip` |
| **Stage** | Stage 7 — Concurrency, Resilience & Distributed Systems (`#61–#70`) |
| **Host Primitive Tier** | `L2+L5` (`L0` stdio JSON lines + `L2` monotonic clock/PRNG + `L5` async event loop & periodic timers) |
| **Harness Mode** | `multi-node-sim` |
| **Primary Breakthrough** | Decentralized **Epidemic Broadcast** with bounded message complexity (`< 30 msgs/op` across 25 nodes via spanning-tree/fanout + incremental delta anti-entropy) paired with **SWIM Failure Detection** (`ping` / indirect `ping-req` / `alive`-`suspect`-`dead` + `incarnation` self-refutation) |
| **Design Pressures** | `DP-01` (Naive $O(N^2)$ all-to-all flooding exceeds `< 30 msgs/op` budget on 25-node clusters), `DP-09` (Non-blocking periodic gossip & indirect probe timers interleaved with stdio message dispatch), `DP-10` (Network partitions, 100ms latency, message drops/reordering, and false-suspicion `incarnation` refutation) |
| **Contributes Stdlib** | `swimx` — SWIM membership/incarnation state machine, Maelstrom JSON-over-stdio router codec, and bounded-fanout epidemic broadcast engine |
| **Reuses Stdlib** | `#05` (`mapx`), `#11` (`jsonx`), `#20` (`logx`) |

---

## 1. Objective & Real-World Utility

Build `swim-gossip`, a decentralized cluster membership and gossip broadcast node (`swimx`) speaking the **Jepsen Maelstrom JSON-over-stdio protocol**. Each node runs as an isolated OS process reading newline-delimited JSON messages from `stdin` and emitting JSON messages to `stdout` (diagnostic logs to `stderr`). It implements both efficient multi-node epidemic broadcast (surviving partitions and healing with zero lost messages under `< 30 msgs/op`) and SWIM failure detection with `incarnation` refutation.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L0+L2+L5`)**: `stdin`/`stdout` newline JSON framing (`L0`), monotonic clock & seeded/OS random peer sampling (`L2`), concurrent event loop / periodic gossip & probe timers (`L5`).
- **Honor-System Guideline**: Implement the Maelstrom JSON message loop, incremental delta-gossip anti-entropy, and SWIM `alive`/`suspect`/`dead` + `incarnation` state machine yourself in `swimx`; do not call external gossip/clustering frameworks (`memberlist`, `serf`, `maelstrom-go`).

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
swim-gossip [--node-id <ID>] [--gossip-interval-ms 100] [--probe-interval-ms 200] [--suspect-timeout-ms 600]
```
- Reads newline-delimited UTF-8 JSON messages from `stdin`, writes newline-delimited JSON messages to `stdout` (flushed per message).
- Exits `0` cleanly upon **`stdin` EOF** (or `SIGTERM`/`SIGINT`). Invalid CLI flags -> `stderr`, exit `2`.

### Maelstrom JSON-over-Stdio Wire Protocol
Every message has `{"src": "<id>", "dest": "<id>", "body": {"type": "...", ...}}`:

1. **`init`** -> `init_ok`:
   - In: `{"type": "init", "msg_id": 1, "node_id": "n0", "node_ids": ["n0","n1",...]}`
   - Out: `{"type": "init_ok", "in_reply_to": 1}` (initializes membership list with all `node_ids` as `alive`, `incarnation: 0`).
2. **`topology`** -> `topology_ok`:
   - In: `{"type": "topology", "msg_id": 2, "topology": {"n0": ["n1","n2"], ...}}`
   - Out: `{"type": "topology_ok", "in_reply_to": 2}`.
3. **`broadcast`** -> `broadcast_ok`:
   - In: `{"type": "broadcast", "msg_id": 3, "message": <json_value>}`
   - Records `message` locally if unseen, immediately forwards to bounded fanout / topology peers (without flooding all $N$ peers redundantly!), and replies `{"type": "broadcast_ok", "in_reply_to": 3}`.
4. **`read`** -> `read_ok`:
   - In: `{"type": "read", "msg_id": 4}`
   - Out: `{"type": "read_ok", "in_reply_to": 4, "messages": [<sorted/deduped seen messages>]}`.
5. **Epidemic Gossip & Anti-Entropy** (`gossip`, `gossip_ack`, `gossip_digest`, `gossip_pull`):
   - Nodes maintain per-peer knowledge (`ack_set[peer]`) or exchange compact hashes/digests and send **only unacknowledged delta messages** on periodic gossip ticks (`gossip-interval-ms`), plus piggyback compact SWIM membership updates `[node, state, incarnation]`!
   - Under 25 nodes, 100ms latency, and partition healing, all nodes converge to 100% of broadcast messages with **`< 30 msgs/op`** total inter-node messages.
6. **SWIM Failure Detection & Refutation**:
   - `swim_ping` (`{"type": "swim_ping", "msg_id": k, "seq": s, "updates": [...]}`) -> `swim_ack`.
   - If direct `swim_ping` to target `T` times out, send `swim_ping_req` (`{"type": "swim_ping_req", "target": T, "seq": s, "updates": [...]}`) to `k` (e.g. `3`) random alive peers; those peers ping `T` and forward `swim_ack` back if `T` responds.
   - If neither direct nor indirect `swim_ack` arrives within probe period, mark `T` as `suspect` at `T.incarnation` and disseminate `suspect(T, T.incarnation)`.
   - After `suspect-timeout-ms` without refutation, mark `T` as `dead` at `T.incarnation`.
   - **Self-Refutation Rule**: Whenever a node receives any update claiming `self` is `suspect` (or `dead`) with `incarnation >= self.incarnation`, `self` immediately sets `self.incarnation = rumor.incarnation + 1`, keeps status `alive`, and disseminates `alive(self, self.incarnation)`!
   - `swim_members` (`{"type": "swim_members", "msg_id": m}`) -> `swim_members_ok` returning `{"members": {"n0": {"state": "alive"|"suspect"|"dead", "incarnation": <int>}, ...}}` (and optional `swim_tick` message for deterministic stepping!).

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

```text
// 1. Bounded-Message Epidemic Broadcast (Delta Push + Digest Anti-Entropy)
FUNCTION on_broadcast(msg):
    IF msg NOT IN seen:
        seen.add(msg)
        FOR peer IN select_eager_peers(topology, fanout = 3):
            IF msg NOT IN peer_acked[peer]:
                queue_delta(peer, msg)

FUNCTION on_gossip_tick():
    // Push unacked deltas to a small subset (e.g., 2 topology neighbors + 1 random peer)
    FOR peer IN pick_gossip_targets(2, 1):
        deltas = unacked_messages_for(peer, limit = 64)
        IF len(deltas) > 0 OR needs_anti_entropy(peer):
            send(peer, {type: "gossip", msgs: deltas, known_count: len(seen), swim: pick_piggyback()})

FUNCTION on_gossip(src, body):
    newly_learned = []
    FOR m IN body.msgs:
        peer_acked[src].add(m)
        IF m NOT IN seen:
            seen.add(m); newly_learned.add(m)
    apply_swim_updates(body.swim)
    // Reply with ack + any messages src might be missing if counts diverge
    send(src, {type: "gossip_ack", acked: body.msgs, missing: compute_missing_if_diverged(src, body)})

// 2. SWIM Incarnation Precedence & Self-Refutation
// Precedence for (state, incarnation) on node X:
//   - If incoming.incarnation > current.incarnation: accept incoming (UNLESS X == self and incoming.state != ALIVE -> refute!)
//   - If incoming.incarnation == current.incarnation:
//       DEAD > SUSPECT > ALIVE (monotonic severity within same incarnation)
FUNCTION apply_swim_update(u):
    IF u.node == self_id:
        IF u.state != ALIVE AND u.incarnation >= self_incarnation:
            self_incarnation = u.incarnation + 1
            broadcast_piggyback(ALIVE, self_id, self_incarnation)
        RETURN
    cur = members[u.node]
    IF u.incarnation > cur.incarnation OR (u.incarnation == cur.incarnation AND severity(u.state) > severity(cur.state)):
        members[u.node] = {state: u.state, incarnation: u.incarnation}
        enqueue_piggyback(u)
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `maelstrom_5node_broadcast` | 5 nodes initialized via Maelstrom `init` + `topology`; 20 `broadcast` ops -> all 5 nodes return exact 20 messages via `read` | `CustomFunc` |
| `conformance` | `partition_heal_anti_entropy` | 7 nodes partitioned `(4 vs 3)` while broadcasts occur on both sides; partition heals -> 100% convergence across all 7 nodes | `CustomFunc` |
| `conformance` | `swim_indirect_probe_and_refutation` | Drop direct `swim_ping` between `n0` and `n2` while `n1` can reach `n2` -> `swim_ping_req` keeps `n2` `alive`; inject false `suspect(n2, inc=0)` -> `n2` self-refutes to `alive(n2, inc=1)` and all reachable nodes converge to `alive` with `inc >= 1`; hard-kill `n3` -> transitions `alive -> suspect -> dead` | `CustomFunc` |
| `adversarial` | `duplicate_gossip_and_eof` | 3x duplicated/reordered `gossip` packets + unknown message types handled gracefully; `stdin` EOF exits `0` cleanly | `CustomFunc` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_25node_partition_and_churn` | 25-node cluster, 100 ms simulated link latency, periodic asymmetric partition Nemesis, `N = 20` vs `10N = 200` `broadcast` operations | **100% delivery** (0 lost messages), **`< 30 msgs/op`** average inter-node message count on the 200-op workload (20-op baseline measures correctness and scaling; fixed heartbeat cost is not amortized at that size), median post-heal convergence `< 600 ms`, `PeakRSS <= M_base + 32 MiB`/node, `ScalingRatio <= 25.0`, timeout `45s` | `DP-01`, `DP-09`, `DP-10` |

---

## 6. Stdlib Reuse Contract (`swimx`)

Export from `swimx` for `#67–#100`:
- `Node`, `SWIMMembership`, `MemberState` (`Alive`, `Suspect`, `Dead`)
- `MaelstromEnvelope` (`ReadMessage`, `WriteMessage`) & delta-gossip anti-entropy scheduler — directly reused by `#67 crdtx` and `#69 dynamox`.
