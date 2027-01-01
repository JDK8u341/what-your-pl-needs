# Challenge #68: Deterministic Raft Consensus with Log Compaction & InstallSnapshot (`raft-kv`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#68` / `raft-kv` |
| **Stage** | Stage 7 — Concurrency, Resilience & Distributed Systems (`#61–#70`) |
| **Host Primitive Tier** | `L1+L2+L3+L5` (atomic file `rename`, monotonic clock/randomized timeouts, `fsync` WAL/snapshots, async event loop) |
| **Harness Mode** | `multi-node-sim` (`fs-sandbox`) |
| **Primary Breakthrough** | Full **CP linearizable Raft consensus engine** (Leader Election, `AppendEntries` conflict fast-backup, §5.4.2 current-term commit rule preventing **Figure 8** stale overwrites, **ReadIndex** linearizable reads, persisted `currentTerm`/`votedFor`/`log` before RPC reply, and **§7 Log Compaction + chunked `InstallSnapshot`** bounding disk WAL size) |
| **Design Pressures** | `DP-10` (Partitions, asymmetric connectivity, packet drops/reordering, Figure 8 stale-term majority trap, and linearizability verification of `read`/`write`/`cas`), `DP-11` (`fsync` before voting/replying preventing split-brain double-voting across `SIGKILL` restarts; off-by-one `index - lastIncludedIndex` snapshot truncation & bounded WAL disk usage) |
| **Contributes Stdlib** | `raftx` — Persistent Raft consensus module, WAL + gzip snapshot manager, `InstallSnapshot` chunk streamer, and linearizable `KVStateMachine` |
| **Reuses Stdlib** | `#20` (`logx`), `#22` (`crcx`), `#24` (`cborx`), `#27` (`deflatex`), `#47` (`walx`) |

---

## 1. Objective & Real-World Utility

Build `raft-kv`, a strongly consistent (CP) distributed key-value store (`raftx`) implementing Ongaro & Ousterhout's complete Raft consensus protocol including §7 Log Compaction and `InstallSnapshot` over the Jepsen Maelstrom JSON-over-stdio interface. Every client `read`, `write`, and `cas` (compare-and-swap) operation must remain strictly **linearizable** even through leader crashes (`SIGKILL`), asymmetric partitions, and multi-generation snapshot lag.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L1+L2+L3+L5`)**: Regular file I/O & atomic `rename` (`L1`), monotonic clock & randomized election timers (`L2`), `fsync` on WAL & snapshots (`L3`), event-loop/timer concurrency over Maelstrom stdio (`L5`).
- **Honor-System Guideline**: Implement the Raft state machine, WAL persistence (`#47 walx`), CBOR/gzip snapshot compaction (`#24 cborx`, `#27 deflatex`), chunked `InstallSnapshot`, and ReadIndex linearizability yourself in `raftx`; do not import `etcd/raft`, `hashicorp/raft`, or external consensus libraries.

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
raft-kv [--data-dir <DIR>] [--snapshot-threshold 200] [--snapshot-chunk-bytes 16384] [--election-min-ms 150] [--election-max-ms 300] [--heartbeat-ms 50]
```
- Reads newline-delimited Maelstrom JSON messages from `stdin`, writes newline-delimited JSON to `stdout` (flushed per line), logs diagnostics to `stderr`.
- If `--data-dir` is omitted, defaults to `./raft_<node_id>` (or created on `init` in current sandbox dir).
- On **`stdin` EOF**, `SIGTERM`, or `SIGINT`, flushes/closes WAL cleanly and exits `0`.

### Maelstrom JSON-over-Stdio Wire Protocol
1. **Client Workload (`lin-kv`)**:
   - `init`: `{"type":"init","msg_id":1,"node_id":"n0","node_ids":["n0","n1","n2",...]}` -> `init_ok` (reloads persisted `currentTerm`, `votedFor`, `snapshot`, and `log` from `--data-dir` if restarting!).
   - `read`: `{"type":"read","msg_id":2,"key":<k>}` -> `read_ok` (`{"value": <v>}`) or Maelstrom `error` (`code: 20` key-not-found, `code: 11` temporarily unavailable / not leader). Served linearizably via **ReadIndex** (leader confirms majority via heartbeat round before responding at `commitIndex`).
   - `write`: `{"type":"write","msg_id":3,"key":<k>,"value":<v>}` -> replicates via Raft log, applies once committed, replies `write_ok` (or forwards / returns `error` `11` if not leader).
   - `cas`: `{"type":"cas","msg_id":4,"key":<k>,"from":<old>,"to":<new>,"create_if_not_exists":false}` -> linearizable compare-and-swap (`error` `22` precondition failed if mismatch, `20` if missing, `cas_ok` on success).
2. **Inter-Node Raft RPCs**:
   - `request_vote` (`term`, `candidate_id`, `last_log_index`, `last_log_term`) -> `request_vote_resp` (`term`, `vote_granted`)
   - `append_entries` (`term`, `leader_id`, `prev_log_index`, `prev_log_term`, `entries`, `leader_commit`) -> `append_entries_resp` (`term`, `success`, `conflict_term`, `conflict_index`, `match_index`)
   - `install_snapshot` (`term`, `leader_id`, `last_included_index`, `last_included_term`, `offset`, `data_b64_or_hex`, `done`) -> `install_snapshot_resp` (`term`, `offset`, `done`)
   - Optional deterministic `tick` message (if injected by deterministic simulator, advances timer logic immediately in addition to monotonic timers).
3. **Observable status for the runner**: `{"type":"raft_status","msg_id":m}` → `{"type":"raft_status_ok","in_reply_to":m,"role":"follower"|"candidate"|"leader","term":T,"commit_index":C,"last_applied":A,"last_included_index":S,"wal_bytes":B}`. The integer fields are non-negative and describe actual durable log state; this is a diagnostic RPC, not a requirement to organize storage in any specific file layout.

### Persistence & Log Compaction Invariants
- Persist and `fsync` **`currentTerm`**, **`votedFor`**, and **`log` entries** BEFORE sending any `request_vote_resp` or `append_entries_resp`!
- When `lastApplied - lastIncludedIndex >= snapshot_threshold`:
  - Serialize `(lastIncludedIndex, lastIncludedTerm, kv_map)` via `#24 cborx` + `#27 deflatex` (gzip) + `#22 crcx` checksum, write temp file + `fsync` + atomic `rename` to `snapshot.dat`.
  - Truncate log prefix `<= lastIncludedIndex` and compact WAL so on-disk WAL size stays strictly bounded!

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

```text
// Index translation with snapshot base:
//   lastIncludedIndex = snap.last_index, lastIncludedTerm = snap.last_term
//   physical_idx(log_idx) = log_idx - lastIncludedIndex - 1
//   term_at(idx): if idx == lastIncludedIndex -> lastIncludedTerm; else log[physical_idx(idx)].term

FUNCTION advance_commit_index_leader(s: RaftState):
    // §5.4.2 Figure 8 Safety Rule: ONLY advance commitIndex to N if log[N].term == currentTerm!
    FOR N = last_log_index(s) DOWNTO s.commitIndex + 1:
        IF term_at(s, N) != s.currentTerm: CONTINUE
        replicas = 1 + count(peer : s.matchIndex[peer] >= N)
        IF replicas * 2 > len(s.peers) + 1:
            s.commitIndex = N
            apply_committed_entries(s)
            BREAK

FUNCTION on_append_entries(s, req):
    IF req.term < s.currentTerm: RETURN {term: s.currentTerm, success: false}
    step_down_if_higher_term(s, req.term)
    reset_election_timer(s)

    IF req.prev_log_index < s.lastIncludedIndex:
        // Leader is behind our snapshot; trim overlapping prefix or report lastIncludedIndex+1
        RETURN {term: s.currentTerm, success: false, conflict_index: s.lastIncludedIndex + 1}

    IF req.prev_log_index > last_log_index(s) OR term_at(s, req.prev_log_index) != req.prev_log_term:
        // Fast conflict term backup
        cterm = (req.prev_log_index <= last_log_index(s)) ? term_at(s, req.prev_log_index) : 0
        cidx  = find_first_index_of_term(s, cterm, req.prev_log_index)
        RETURN {term: s.currentTerm, success: false, conflict_term: cterm, conflict_index: cidx}

    // Truncate conflicting suffix only on mismatch, append new entries, fsync WAL BEFORE reply!
    dirty = merge_entries_from(s, req.prev_log_index + 1, req.entries)
    IF dirty: wal_fsync(s)
    IF req.leader_commit > s.commitIndex:
        s.commitIndex = min(req.leader_commit, last_log_index(s))
        apply_committed_entries(s)
    RETURN {term: s.currentTerm, success: true, match_index: last_log_index(s)}

// ReadIndex Linearizable Read:
//   Leader records read_idx = s.commitIndex (provided leader has committed >=1 entry in currentTerm),
//   sends heartbeat round; once majority acknowledges currentTerm, wait until lastApplied >= read_idx,
//   then read from state machine!
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `leader_election_and_kv_ops` | 3-node cluster elects a single leader; sequential `write`, `read`, `cas` operations succeed and survive leader failover | `CustomFunc` |
| `conformance` | `figure8_and_persisted_vote_sigkill` | Deterministic Figure 8 partition schedule (stale-term entry on majority must NOT be directly committed without current-term commit) + `SIGKILL` candidate/voter restart verifying zero split-brain double votes | `CustomFunc` |
| `conformance` | `log_compaction_and_install_snapshot` | Set `--snapshot-threshold 50`; isolate `n4`, execute **600 writes** (creating >3 snapshot generations), verify snapshot index has advanced by at least 200 and leader reports valid `wal_bytes <= 64 KiB`; reconnect `n4`, verify chunked `InstallSnapshot` brings `n4` up to date and `n4` can win subsequent election | `CustomFunc` |
| `adversarial` | `non_leader_stale_term_and_corrupt_tail` | Non-leader rejects/forwards client ops cleanly; stale-term RPCs rejected; torn WAL tail truncated cleanly on restart (when a valid #47 CRC-framed .wal segment is exposed; other persistence layouts retain the crash/rejoin and wire checks, with the conditional torn-tail check explicitly reported as not exercised) | `CustomFunc` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_5node_partition_linearizability` | 5-node cluster (`--snapshot-threshold 100`) under partitions, node `SIGKILL` + restart, and concurrent `read`/`write`/`cas` (`N = 80` vs `10N = 800` ops) | **100% Linearizable** (verified by Wing & Gong / DFS history checker), leader reports valid `wal_bytes <= 128 KiB` (twice the threshold-50 conformance cap), `PeakRSS <= M_base + 48 MiB`/node, `ScalingRatio <= 25.0`, timeout `60s` | `DP-10`, `DP-11` |

---

## 6. Stdlib Reuse Contract (`raftx`)

Export from `raftx` for `#69–#100`:
- `RaftNode`, `Config`, `LogEntry`, `Snapshot`, `StateMachine`
- Replicated durable log / consensus state machine — directly reused by `#70 tx2pcx` for replicated coordinator/shard decision logs.
