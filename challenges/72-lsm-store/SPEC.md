# Challenge #72: Crash-Safe LSM-Tree KV Engine with Bloom Filters & Compaction (`lsm-store`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#72` / `lsm-store` |
| **Stage** | Stage 8 — Storage Engines, Search & Data Systems (`#71–#80`) |
| **Host Primitive Tier** | `L1+L3` (+ optional `L5`) (`pread`/sequential file I/O/atomic `rename`, `fsync`/`flock`, optional background compaction) |
| **Harness Mode** | `fs-sandbox` |
| **Primary Breakthrough** | Write-optimized **Log-Structured Merge-Tree (LSM-Tree)** for datasets larger than RAM: WAL-backed **MemTable**, immutable prefix-compressed & deflate-compressed **SSTables** with **Bloom Filters** (`0%` false negatives, `< 2%` false positives), atomic **`MANIFEST`/`CURRENT`** pointer switching, and **`MinHeap` k-way Leveled Compaction** with bottommost-only tombstone GC |
| **Design Pressures** | `DP-01` (20,000 missing-key point lookups avoiding `> 90%` SSTable disk reads via Bloom filters; k-way heap merge compaction), `DP-06` (Datasets larger than MemTable budget compacted with bounded RAM), `DP-11` (15 rounds of `SIGKILL` during compaction preserving every `fsync`ed write; tombstone resurrection bug if non-bottom compaction drops tombstones early!), `DP-12` (Space amplification `<= 2.2x` logical data after 10 overwrite passes) |
| **Contributes Stdlib** | `lsmx` — MemTable + WAL, SSTable reader/writer, SHA-256 double-hashing Bloom filter, atomic `MANIFEST`, and leveled compaction engine |
| **Reuses Stdlib** | `#22` (`crcx`), `#23` (`cryptox`), `#26` (`bitpackx`), `#27` (`deflatex`), `#47` (`walx`) |

---

## 1. Objective & Real-World Utility

Build `lsm-store`, an embedded LevelDB/RocksDB-style LSM-Tree KV engine (`lsmx`). Random writes append sequentially to a WAL (`#47 walx`) and an in-memory sorted MemTable; when full, MemTables flush to immutable sorted **SSTables** (with `#27 deflatex` compressed Data Blocks, `#26 bitpackx` prefix-compressed keys, Index Block, and `#23 cryptox` Bloom Filter). Leveled compaction merges overlapping SSTables via a `#26` MinHeap while preserving tombstones until the bottommost level and updating `MANIFEST` atomically.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L1+L3`, optional `L5`)**: Sequential/random regular file I/O & atomic `rename` (`L1`), `fsync` & `flock` (`L3`), optional compaction thread/goroutine (`L5`, synchronous step compaction also valid).
- **Honor-System Guideline**: Implement the MemTable, SSTable binary encoder/decoder, Bloom filter, k-way merge iterator (`#26 bitpackx`), and atomic `MANIFEST` recovery yourself in `lsmx`; do not call RocksDB, LevelDB, Pebble, or Badger.

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
lsm-store <subcommand> --dir <DIR> [--memtable-bytes 65536] [--l0-trigger 4] [--bloom-bits-per-key 10]
```
Invalid flags or missing `--dir` -> `stderr`, exit `2`.

### Subcommands
1. `put --dir <DIR> --key <K> --val <V>`: Appends to WAL (`fsync`), updates MemTable (flushing to L0 SSTable & triggering compaction when thresholds met), exits `0`.
2. `get --dir <DIR> --key <K>`: Searches MemTable -> L0 newest-to-oldest -> L1..Lk (checking Bloom Filter before reading SSTable Index/Data blocks!), prints `<V>\n` (exit `0`) or exits `1` if missing/tombstoned.
3. `delete --dir <DIR> --key <K>`: Writes tombstone marker to WAL + MemTable, exits `0`.
4. `scan --dir <DIR> --start <S> --end <E>`: Executes k-way merge iterator across MemTable + all levels (newest seq wins, tombstones suppress older values) and emits `<key>\t<val>\n` in ascending key order, exit `0`.
5. `compact --dir <DIR>`: Forces full compaction down to the deepest non-empty level, reclaims tombstones & obsolete SSTables, exits `0`.
6. `batch --dir <DIR> [--memtable-bytes ...]`: Reads newline commands (`PUT <k> <v>`, `GET <k>`, `DEL <k>`, `SCAN <lo> <hi>`, `COMPACT`, `STATS`) from `stdin` (ideal for multi-round overwrite & `SIGKILL` stress harnesses).
7. `stats --dir <DIR>`: Emits JSON:
   ```json
   {"levels": {"0": 2, "1": 4}, "total_disk_bytes": 123456, "bloom_checks": 20000, "bloom_false_positives": 140, "sstable_data_reads": 140}
   ```

### SSTable & `MANIFEST` Layout
- **SSTable (`<6-digit-id>.sst`)**:
  - **Data Blocks** (~4 KiB): prefix-compressed sorted entries (`shared_len: uvarint | unshared_len: uvarint | val_len: uvarint | tombstone: u8 | seq: u64_varint | key_suffix | val`), optionally `#27 deflatex` compressed + 4B CRC-32 (`#22 crcx`).
  - **Filter Block**: Bloom filter bitset (`m >= 10 * nkeys` bits, `k = 7` hashes via SHA-256 double-hashing `h_i(k) = (h1 + i * h2) mod m`).
  - **Index Block**: `(last_key, block_off, block_len)` entries + CRC-32.
  - **Footer (48B)**: `filter_off: u64 | filter_len: u64 | index_off: u64 | index_len: u64 | magic: "WYPNLSM1" (8B) | footer_crc32: u32 | pad: u32`.
- **Atomic `MANIFEST` Recovery**:
  - `MANIFEST-<gen>` written + `fsync`ed before atomically renaming `CURRENT.tmp` -> `CURRENT` (`fsync` directory/file).
  - On startup, read `CURRENT` -> `MANIFEST-<gen>`, open referenced SSTables, replay active WAL (truncating any torn tail via `#47`/`#22` CRC-32), and delete orphaned unreferenced `.sst` temp files left by crashed compactions!

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

```text
// Bloom Filter (#23 SHA-256 Double Hashing, 0% False Negatives!)
FUNCTION bloom_build(keys, bits_per_key = 10) -> Bitset:
    m = max(64, len(keys) * bits_per_key)
    k = clamp(round(bits_per_key * 0.69), 1, 16)
    bits = zeros(ceil(m / 8))
    FOR key IN keys:
        d = sha256(key)
        h1 = read_le64(d[0..8]); h2 = read_le64(d[8..16]) | 1
        FOR i = 0 TO k - 1:
            pos = (h1 + i * h2) % m
            set_bit(bits, pos)
    RETURN {m, k, bits}

// K-Way Leveled Compaction Merge (#26 MinHeap) & Tombstone Safety!
FUNCTION compact_level(lsm, level_L, inputs_L, inputs_L1):
    is_bottommost = NOT any_level_above_has_files(lsm, level_L + 1)
    heap = MinHeap()                                       // ordered by (key ASC, seq DESC)
    FOR iter IN open_sst_iterators(inputs_L + inputs_L1):
        IF iter.valid(): heap.push(iter.peek(), iter)

    writer = new_sstable_writer(target_size = 256 KiB)
    last_key = NONE
    WHILE NOT heap.empty():
        (entry, iter) = heap.pop()
        advance_and_repush(heap, iter)
        IF last_key != NONE AND entry.key == last_key:
            CONTINUE                                       // discard shadowed older version!
        last_key = entry.key
        IF entry.is_tombstone AND is_bottommost:
            CONTINUE                                       // SAFE to drop ONLY at bottommost level!
        writer.add(entry)                                  // split new SSTable when target_size reached
    new_tables = writer.finish_and_fsync()
    // Atomically write MANIFEST snapshot adding new_tables and removing inputs, fsync, rename CURRENT!
    commit_manifest_atomic(lsm, add = new_tables, remove = inputs_L + inputs_L1)
    unlink_obsolete_files(inputs_L + inputs_L1)
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `memtable_flush_get_scan` | Write 500 keys overflowing `--memtable-bytes 4096` into L0 SSTables; verify `get`, `delete`, and `scan` across MemTable + SSTables | `CustomFunc` |
| `conformance` | `tombstone_no_resurrection` | Insert key `k="v1"` -> compact down to L2; overwrite/delete `k` in L0/L1 -> compact `L0 -> L1` (NOT L2!) -> verify `get k` STILL returns `MISS` (tombstone NOT dropped before bottommost!); then compact to L2 and verify space reclaimed | `CustomFunc` |
| `conformance` | `bloom_filter_20k_missing_keys` | Load 10,000 keys across multi-level SSTables (`--bloom-bits-per-key 10`); query 20,000 absent keys -> verify **0% false negatives** on present keys, **`< 2%` false positive rate** (`sstable_data_reads / bloom_checks < 0.02`), `> 90%` disk read avoidance | `CustomFunc` |
| `conformance` | `sigkill_compaction_15_rounds` | Execute 15 rounds of heavy put/overwrite/delete triggering leveled compaction + random `SIGKILL` + restart + full differential state check against oracle | `CustomFunc` |
| `adversarial` | `corrupt_wal_tail_and_bad_flags` | Corrupt WAL tail bytes + orphan `.sst.tmp` file -> clean recovery of all `fsync`ed keys; missing `--dir` -> exit `2` | `CustomFunc` / `ExitAndNonEmptyStderr` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_overwrite_space_amp_and_bloom` | Write `N = 500` vs `10N = 5,000` keys (`~256 B` values) for **10 full overwrite passes** (`50,000` writes) + `compact` + 20,000 absent-key `GET`s + mid-compaction `SIGKILL` recovery | **Space amplification `total_disk_bytes <= 2.2 * logical_bytes`**, Bloom FP `< 2%`, 0% data loss, `PeakRSS <= M_base + 48 MiB`, `ScalingRatio <= 25.0`, timeout `60s` | `DP-01`, `DP-06`, `DP-11`, `DP-12` |

---

## 6. Stdlib Reuse Contract (`lsmx`)

Export from `lsmx` for `#73–#100`:
- `Engine`, `Options`, `Iterator`, `BloomFilter`, `SSTableWriter`, `SSTableReader`
- Directly available to `#80 pgraphx` or `#100 plforge` for write-heavy persistent KV workloads.
