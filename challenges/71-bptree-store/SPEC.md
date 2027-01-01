# Challenge #71: Paged On-Disk B+Tree Engine & LRU-K Buffer Pool (`bptree-store`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#71` / `bptree-store` |
| **Stage** | Stage 8 — Storage Engines, Search & Data Systems (`#71–#80`) |
| **Host Primitive Tier** | `L1+L3` (`pread`/`pwrite`/seek/`ftruncate`, `fsync`/`flock`) |
| **Harness Mode** | `fs-sandbox` |
| **Primary Breakthrough** | Fixed **4 KiB Slotted-Page** on-disk B+Tree with variable-length KV entries, full internal/leaf **split, borrow & merge rebalancing**, recycled **freelist pages**, CRC-32 per-page verification, and a strict-budget **LRU-K (`K=2`) Buffer Pool** with `pin`/`unpin` reference-count leak detection |
| **Design Pressures** | `DP-05` (Fixed-endianness 4096-byte binary slotted-page framing & CRC-32 over every page), `DP-07` (16-page = 64 KiB tight buffer pool across 50,000 random ops: a single missed `unpin` on any split/merge/error path immediately exhausts pinned frames!), `DP-11` (`fsync`/`flock` persistence & page CRC verification across close/reopen), `DP-12` (Zero unbounded file bloat after 90% deletions via freelist reuse; low allocation tail latency) |
| **Contributes Stdlib** | `bptreex` — 4 KiB slotted-page manager, LRU-K buffer pool, freelist allocator, and crash-durable B+Tree KV + range-scan engine |
| **Reuses Stdlib** | `#12` (`clispec`), `#22` (`crcx`), `#24` (`cborx`), `#47` (`walx`) |

---

## 1. Objective & Real-World Utility

Build `bptree-store`, an embedded ordered key-value storage engine (`bptreex`) built on fixed 4,096-byte disk pages and an explicit-capacity LRU-K buffer pool. Unlike `#47` (`wal-kv`, in-memory hash index over an append log), `bptree-store` stores ordered keys in balanced disk-resident B+Tree pages so datasets far larger than the 64 KiB buffer pool support $O(\log_B N)$ lookups, ordered range scans (`SCAN [start, end]`), and space reclamation after heavy deletions.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L1+L3`)**: Regular file I/O (`pread`/`pwrite`/seek/`ftruncate`, `L1`), `fsync` & `flock` (`L3`).
- **Honor-System Guideline**: Implement the 4 KiB slotted-page serialization, LRU-K (`K=2`) frame replacement & pin/unpin pool, freelist page allocator, and B+Tree split/borrow/merge algorithms yourself in `bptreex`; do not call SQLite, LMDB, BoltDB, RocksDB, or external B+Tree packages.

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
bptree-store <subcommand> --db <FILE> [--pool-pages 64] [OPTIONS]
```
Unknown subcommand, missing `--db`, or `--pool-pages < 4` -> diagnostic to `stderr`, exit `2`.

### Subcommands
1. `put --db <FILE> [--pool-pages P] --key <K> --val <V>`: Inserts or updates UTF-8/raw key `K` -> value `V`, flushes dirty pages + `fsync`, exits `0`.
2. `get --db <FILE> [--pool-pages P] --key <K>`: Prints `<V>\n` (exit `0`), or exit `1` (`NOT_FOUND` on `stderr`) if missing.
3. `delete --db <FILE> [--pool-pages P] --key <K>`: Removes `K` (rebalancing via borrow/merge and pushing freed pages to freelist), exits `0` (or `1` if missing).
4. `scan --db <FILE> [--pool-pages P] --start <S> --end <E>`: Emits all entries with `S <= key <= E` in ascending lexicographical byte order as `<key>\t<val>\n` (empty `stdout` if none), exit `0`.
5. `batch --db <FILE> [--pool-pages P]`: Reads newline commands from `stdin`:
   - `PUT <key_b64_or_tok> <val_b64_or_tok>` / `PUT_STR <key> <val>` -> `OK\n`
   - `GET <key>` -> `VAL <val>\n` or `MISS\n`
   - `DEL <key>` -> `OK\n` or `MISS\n`
   - `SCAN <start> <end>` -> `COUNT <n>\n` followed by `<n>` lines `<key>\t<val>\n`
   - `SYNC` -> flushes + `fsync`s all dirty pages -> `OK\n`
   (Allows running 50,000 mixed operations inside a single 16-page buffer pool session!)
6. `verify --db <FILE>`: Audits the on-disk file without modifying it:
   - Checks superblock & every allocated page CRC-32 (`#22 crcx`).
   - Verifies all leaves lie at the exact same depth, all keys inside every node & across leaf sibling pointers (`next_leaf` / `prev_leaf`) are strictly sorted, every non-root node satisfies `>= 50%` byte/slot occupancy (or `>= 1` key for tiny edge cases during merge threshold), and freelist has no cycles or overlap with live pages.
   - Outputs `{"ok": true, "height": <int>, "pages": <int>, "free_pages": <int>, "keys": <int>}` (exit `0`), or diagnostics + exit `1` on corruption/invariant failure.
7. `stats --db <FILE>`: Outputs JSON `{"page_count": <int>, "free_pages": <int>, "height": <int>, "key_count": <int>, "file_bytes": <int64>}`.

### 4 KiB Slotted-Page & Superblock Binary Layout (`#24 cborx` LE/BE helpers)
- **Page 0 (Superblock, 4096 bytes)**:
  `magic ("WYPNBPT1", 8B) | version (u32) | page_size (u32=4096) | root_page (u32) | freelist_head (u32, 0=none) | page_count (u32) | key_count (u64) | ... | crc32 (u32 at offset 4092)`.
- **Node Pages (`page_id >= 1`, 4096 bytes)**:
  - **Header (32 bytes)**: `page_type (u8: 1=internal, 2=leaf, 3=free) | flags (u8) | num_slots (u16) | free_start (u16) | free_end (u16) | right_child (u32, internal only) | next_leaf (u32) | prev_leaf (u32) | reserved (8B) | page_crc32 (u32 at bytes 28..32 covering bytes 0..28 + 32..4096)`.
  - **Slot Directory**: grows forward from offset `32`: `[off: u16_le | len: u16_le]` (`4B` per slot, sorted by key!).
  - **Record Payloads**: grow backward from offset `4096`:
    - Leaf cell: `[klen: u16_le | vlen: u32_le | key | val]` (overflow supported or bounded `key <= 512B, val <= 1500B` inline).
    - Internal cell: `[left_child: u32_le | klen: u16_le | separator_key]` (with `header.right_child` holding rightmost child).

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

```text
// LRU-K (K=2) Buffer Pool with Strict Pin/Unpin Reference Counting
STRUCT Frame:
    page_id:   u32
    data:      Bytes[4096]
    pin_count: int
    dirty:     bool
    hist:      Ring2<u64>                                  // last K=2 access tick timestamps!

FUNCTION pool_fetch(pool, page_id) -> Frame:
    pool.tick += 1
    IF page_id IN pool.page_to_frame:
        f = pool.frames[pool.page_to_frame[page_id]]
        f.pin_count += 1
        record_access(f.hist, pool.tick)
        RETURN f
    // Evict unpinned frame maximizing backward K-distance:
    //   candidates with len(hist) < K prioritized first (FIFO among them),
    //   else smallest hist[0] (oldest K-th previous access)!
    victim = find_unpinned_lruk_victim(pool)
    IF victim == NONE: ERROR("BUFFER_POOL_EXHAUSTED: all frames pinned")
    IF victim.dirty: flush_frame_with_crc(pool, victim)
    delete(pool.page_to_frame, victim.page_id)
    read_and_verify_crc(pool.fd, page_id, victim.data)
    victim.page_id = page_id; victim.dirty = false; victim.pin_count = 1
    victim.hist = [pool.tick]
    pool.page_to_frame[page_id] = victim.idx
    RETURN victim

// B+Tree Delete with Borrow/Merge & Freelist Recycling:
//   Always unpin child/parent frames on EVERY branch (including NOT_FOUND)!
//   If leaf falls below 50% fill after delete:
//     1. Try borrow 1 entry from left sibling (update parent separator key).
//     2. Else try borrow 1 entry from right sibling (update parent separator key).
//     3. Else merge with left or right sibling, free the emptied page to freelist_head,
//        remove separator from parent, and propagate underflow upward to root!
//     4. If root is internal with 0 keys (1 child), shrink tree height and free old root!
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `basic_crud_and_range_scan` | Insert 50 keys out-of-order, `get`, `scan`, `delete` 10 keys, `verify` passes | `CustomFunc` |
| `conformance` | `multi_level_splits_and_90pct_delete` | Insert 5,000 keys triggering height >= 3 splits; delete 90% (4,500 keys), `verify` confirms `>= 50%` fill factor & leaf links intact; insert 4,000 new keys and verify freelist reuse keeps `page_count` bounded (no unbounded file growth!) | `CustomFunc` |
| `conformance` | `pool_16pages_50k_differential_oracle` | Run `batch` with **`--pool-pages 16`** (64 KiB pool!) executing 10,000 mixed `PUT`/`DEL`/`GET`/`SCAN` ops matched against an in-memory reference `BTreeMap`, closing and reopening every 2,000 ops + `verify` | `CustomFunc` |
| `adversarial` | `corrupt_page_crc_and_bad_flags` | Flip 1 byte in a leaf page on disk -> `get`/`verify` detects CRC-32 mismatch and exits `1`; `--pool-pages 2` -> exit `2` | `ExitAndNonEmptyStderr` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_50k_ops_16page_pool` | **`--pool-pages 16`** executing `N = 5,000` vs `10N = 50,000` seeded random `PUT`/`DELETE`/`GET`/`RANGE_SCAN` operations across `5` reopen checkpoints + final `verify` | **100% differential match** against reference ordered map, `verify` passes (`height >= 3`, all CRCs valid, freelist clean), zero pin leaks, `PeakRSS <= M_base + 32 MiB`, `ScalingRatio <= 25.0`, timeout `60s` | `DP-05`, `DP-07`, `DP-11`, `DP-12` |

---

## 6. Stdlib Reuse Contract (`bptreex`)

Export from `bptreex` for `#72–#100`:
- `DB`, `BufferPool`, `SlottedPage`, `Options`
- `Put`, `Get`, `Delete`, `Scan`, `Verify` — directly reused by `#75 sqlx`, `#76 mvccx`, and `#80 pgraphx`.
