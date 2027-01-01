# Challenge #76: ACID Transactions: MVCC Snapshot Isolation & ARIES WAL Recovery (`mvcc-aries`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#76` / `mvcc-aries` |
| **Stage** | Stage 8 — Storage Engines, Search & Data Systems (`#71–#80`) |
| **Host Primitive Tier** | `L1+L3+L4+L5` (`pread`/`pwrite`, `fsync`/`flock`, multi-connection TCP server, concurrent transaction scheduling) |
| **Harness Mode** | `net-protocol` (`fs-sandbox`) |
| **Primary Breakthrough** | Multi-connection **MVCC Snapshot Isolation** database server (`mvccx`) layered on `#71`+`#75` with non-blocking consistent snapshot reads, **First-Committer-Wins** write-write conflict abort, nested `SAVEPOINT`/`ROLLBACK TO`, and **ARIES-style LSN Redo/Undo WAL recovery** keeping primary B+Tree tables and secondary indexes 100% consistent across deterministic crash hooks |
| **Design Pressures** | `DP-09` (Long-running snapshot reader `T1` MUST NOT block concurrent writer `T2` from committing — coarse global locks immediately fail!), `DP-11` (Zero dirty reads G1a/G1b/G1c, zero lost updates P4, 15 rounds of concurrent `SIGKILL` transfers conserving total balance, plus deterministic `--fault-point after_table_before_index` crashing between primary table flush and secondary index flush!) |
| **Contributes Stdlib** | `mvccx` — MVCC version chain & snapshot watermark manager, First-Committer-Wins conflict detector, ARIES Redo/Undo WAL recovery, and concurrent SQL TCP server |
| **Reuses Stdlib** | `#22` (`crcx`), `#47` (`walx`), `#54` (`respx`), `#71` (`bptreex`), `#75` (`sqlx`) |

---

## 1. Objective & Real-World Utility

Build `mvcc-aries`, a multi-client ACID transactional SQL server (`mvccx`) upgrading `#75` (`minisql`) with MVCC Snapshot Isolation and ARIES-style crash recovery. Concurrent clients read lock-free snapshots (`BEGIN`) without blocking or being blocked by writers, conflicting concurrent updates abort cleanly via First-Committer-Wins, partial work rolls back to `SAVEPOINT`s, and ARIES Analysis -> Redo -> Undo recovery repairs partial table/index crashes atomically on restart.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L1+L3+L4+L5`)**: Regular file I/O (`L1`), `fsync` & `flock` (`L3`), raw TCP sockets via `#54 respx` (`L4`), concurrent multi-connection transaction scheduling (`L5`).
- **Honor-System Guideline**: Implement the MVCC version chains, snapshot visibility rules, First-Committer-Wins conflict detector, savepoint undo stack, and ARIES Redo/Undo WAL recovery yourself in `mvccx`; do not call SQLite, PostgreSQL, or external transaction engines.

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
mvcc-aries --listen 127.0.0.1:0 --data-dir <DIR> [--fault-point none|after_table_before_index]
```
- Invalid flags or missing `--listen` / `--data-dir` -> `stderr`, exit `2`.
- On startup: runs ARIES recovery (Analysis -> Redo -> Undo) on WAL in `--data-dir`, syncs recovered tables & secondary indexes, binds TCP listener, and immediately flushes `READY 127.0.0.1:<port>\n` to `stdout`.
- **Graceful Shutdown Contract**: On **`stdin` EOF**, `SIGTERM`, or `SIGINT`, finishes/aborts open transactions cleanly, flushes and `fsync`s WAL & B+Tree pages, closes FDs, and exits `0`.
- **Deterministic Fault Hook**: When `--fault-point after_table_before_index` is passed, the next `COMMIT` that updates a primary table with a secondary index flushes the primary table change (and `WRITE` WAL record) and immediately terminates the process (`exit(99)` without clean shutdown!) **before** flushing the secondary index update. Restarting without the fault hook MUST replay Redo/Undo so both primary table and secondary index scans agree 100%!

### Wire Protocol (RESP2 over TCP via `#54 respx`)
Each TCP connection maintains an independent session/transaction context:
- `SQL <statement>`: Executes `#75` SQL DDL/DML/query inside current transaction (or auto-commit if not in `BEGIN`); returns `+OK` / `:<affected>` / RESP array `[columns_json, row_0_json, ...]` / `-ERR <CODE> <msg>`.
- `BEGIN`: Starts MVCC Snapshot Isolation transaction (captures snapshot `(xmin, xmax, active_txs)` at `BEGIN` or first statement); returns `:<tx_id>`.
- `COMMIT`: Validates First-Committer-Wins (no write-set key committed with `commit_ts > tx.snap_xmax` or by any `t` in `tx.active_txs` after `BEGIN`), appends `COMMIT` WAL record + `fsync`, updates secondary indexes, returns `+OK` (or `-ERR SERIALIZATION_FAILURE` and auto-rolls back on conflict!).
- `ROLLBACK`: Undoes transaction's uncommitted writes (in reverse LSN order), appends `ABORT` WAL record, returns `+OK`.
- `SAVEPOINT <name>` / `ROLLBACK TO <name>`: Captures WAL undo watermark / rolls back only writes since `<name>` while keeping earlier transaction writes intact; returns `+OK`.
- `VACUUM`: Reclaims obsolete MVCC versions older than `oldest_active_xmin`; returns `:<reclaimed_count>`.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

```text
// 1. MVCC Snapshot Visibility (Non-Blocking Consistent Snapshot Read!)
STRUCT Version:
    created_tx:  u64
    deleted_tx:  u64                                       // 0 = live
    commit_ts:   u64                                       // 0 = uncommitted
    row_data:    Row
    prev:        VersionID

FUNCTION is_visible(v: Version, snap: Snapshot, self_tx: u64) -> bool:
    // Own uncommitted writes visible (unless deleted by self or rolled back via savepoint)
    created_ok = (v.created_tx == self_tx) OR
                 (v.created_tx_committed AND v.created_commit_ts <= snap.read_ts AND v.created_tx NOT IN snap.active)
    IF NOT created_ok: RETURN false
    IF v.deleted_tx == 0: RETURN true
    IF v.deleted_tx == self_tx: RETURN false
    IF v.deleted_tx_committed AND v.deleted_commit_ts <= snap.read_ts AND v.deleted_tx NOT IN snap.active:
        RETURN false
    RETURN true

// 2. ARIES 3-Phase Crash Recovery (Analysis -> Redo -> Undo)
FUNCTION aries_recover(wal, tables, indexes):
    records = scan_crc_valid_wal_records(wal)              // truncate any torn CRC tail!
    // Phase 1: Analysis — identify committed vs active/loser transactions at crash
    committed = Set(); losers = Map<tx_id, last_lsn>()
    FOR rec IN records:
        IF rec.type == COMMIT: committed.add(rec.tx_id); delete(losers, rec.tx_id)
        ELSE IF rec.type IN {BEGIN, WRITE, CLR}: IF rec.tx_id NOT IN committed: losers[rec.tx_id] = rec.lsn
        ELSE IF rec.type IN {ABORT, END}: delete(losers, rec.tx_id)

    // Phase 2: Redo — repeat history forward for ALL logged WRITE/CLR records (idempotent via page_lsn)
    // Ensures committed transactions whose secondary index wasn't flushed yet get both table & index applied!
    FOR rec IN records:
        IF rec.type IN {WRITE, CLR}:
            apply_redo_table_and_indexes(tables, indexes, rec)

    // Phase 3: Undo — walk backwards in reverse LSN order for every loser tx, restoring before_image
    // across BOTH primary table AND secondary indexes, appending CLRs!
    FOR rec IN reverse(records):
        IF rec.tx_id IN losers AND rec.type == WRITE:
            apply_undo_table_and_indexes(tables, indexes, rec)
            append_clr(wal, rec)
    fsync_all(tables, indexes, wal)
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `mvcc_begin_commit_rollback` | Create table + index, `BEGIN`/`INSERT`/`COMMIT`, `BEGIN`/`UPDATE`/`ROLLBACK`, verify committed and rolled-back states | `CustomFunc` |
| `conformance` | `hermitage_anomalies_and_savepoint` | Hermitage suite: zero dirty reads (`G1a`/`G1b`/`G1c`), zero non-repeatable reads, zero Lost Update (`P4` First-Committer-Wins aborts 2nd writer), long snapshot reader `T1` does **not** block concurrent writer `T2` `COMMIT`, and nested `SAVEPOINT`/`ROLLBACK TO` partial rollback | `CustomFunc` |
| `conformance` | `deterministic_after_table_before_index_hook` | Start with `--fault-point after_table_before_index`; execute indexed `INSERT`/`UPDATE` `COMMIT` triggering deterministic mid-flush abort; restart normally -> verify primary table scan AND secondary index lookup return 100% identical consistent rows! | `CustomFunc` |
| `adversarial` | `concurrent_15_sigkill_conservation` | 15 rounds of concurrent cross-account transfers (`total = 10,000`) with mid-transaction `SIGKILL` + restart -> total balance strictly conserved (`10,000`), every `COMMIT +OK` durable, index == table scan | `CustomFunc` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_concurrent_mvcc_transfers_and_recovery` | 12 concurrent clients executing `N = 100` vs `10N = 1,000` atomic balance transfers + continuous non-blocking snapshot readers + `VACUUM` + periodic `SIGKILL` recovery | Exact invariant total balance, 0 dirty/lost updates, 100% index-table consistency, `PeakRSS <= M_base + 64 MiB`, `ScalingRatio <= 25.0`, timeout `60s` | `DP-09`, `DP-11` |

---

## 6. Stdlib Reuse Contract (`mvccx`)

Export from `mvccx` for `#77–#100`:
- `Server`, `TxManager`, `Snapshot`, `ARIESLog`, `Recover`
- Directly reused by `#100 plforge` transactional backend store.
