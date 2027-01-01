# Challenge #64: Partitioned Append-Only Commit-Log Broker: Mini-Kafka (`commit-log`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#64` / `commit-log` |
| **Stage** | Stage 7 — Concurrency, Resilience & Distributed Systems (`#61–#70`) |
| **Host Primitive Tier** | `L1+L3+L4+L5` (random `pread`/seek/truncate, `fsync`, TCP sockets, multi-client long-poll wakeup) |
| **Harness Mode** | `net-protocol` (`fs-sandbox`) |
| **Primary Breakthrough** | Segmented append-only **partitioned commit log** (`.log` + sparse binary `.index` with cross-segment binary search) supporting **decoupled multi-rate consumer groups** (slow replay consumers read directly from disk without blocking producers or fast consumers and within bounded RSS) plus CRC-32 torn-tail recovery |
| **Design Pressures** | `DP-06` (Constant working-memory ceiling `PeakRSS <= M_base + 32 MiB` across 50,000 messages & >=5 segment rolls while slow consumer replays from offset `0`), `DP-09` (Multi-client concurrent produce/long-poll fetch isolation), `DP-11` (Torn-tail corruption + `SIGKILL` recovery via CRC-32 truncation), `DP-12` (Sparse index binary search off-by-one boundaries) |
| **Contributes Stdlib** | `commitlogx` — Segmented append-only log, sparse binary offset index, consumer-group offset store, and long-poll broker |
| **Reuses Stdlib** | `#22` (`crcx`), `#24` (`cborx`), `#41` (`walkx`), `#47` (`walx`), `#54` (`respx`) |

---

## 1. Objective & Real-World Utility

Build `commit-log`, a Mini-Kafka partitioned streaming broker (`commitlogx`). Producers append records to topic partitions split into size-bounded immutable `.log` segments and sparse `.index` files; independent consumer groups commit offsets and replay from any offset (`0`, latest, or arbitrary seek) or block on long-poll fetches waiting for new records, all with strict bounded memory and crash-safe torn-tail recovery.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L1+L3+L4+L5`)**: `pread`/seek/`ftruncate`/regular file I/O (`L1`), `fsync` (`L3`), raw TCP sockets via `#54 respx` (`L4`), concurrent client handling & long-poll condition wakeups (`L5`).
- **Honor-System Guideline**: Implement the segmented `.log` + sparse `.index` binary layout, cross-segment binary search, CRC-32 torn-tail truncation, and decoupled long-poll fanout yourself in `commitlogx`; do not call external Kafka/NATS/SQLite libraries.

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
commit-log --listen 127.0.0.1:0 --data-dir <DIR> [--segment-bytes 262144] [--index-interval-bytes 4096] [--retention-bytes 0]
```
- Invalid flags or missing `--listen` / `--data-dir` -> diagnostic to `stderr`, exit `2`.
- Binds TCP listener and immediately flushes `READY 127.0.0.1:<port>\n` to `stdout`.
- **Graceful Shutdown Contract**: On **`stdin` EOF**, `SIGTERM`, or `SIGINT`, wakes pending long-poll readers cleanly, `fsync`s active segments and offset files, closes all FDs, and exits `0`.

### Wire Protocol (RESP2 Commands via `#54 respx`)
All commands return RESP2 replies (`+OK`, `:<int>`, `$<len>\r\n<bytes>\r\n`, `*<n>`, or `-ERR <msg>`):
1. `CREATE <topic> <partitions>` -> creates `<partitions>` (`>= 1`) directories (`0..P-1`); returns `+OK`.
2. `PRODUCE <topic> <partition> <payload>` -> appends record to active segment (`fsync` on flush/commit), rolls segment when `active_log_bytes >= segment_bytes`, wakes long-poll consumers; returns `:<assigned_offset>` (`0`-based monotonic per partition).
3. `FETCH <topic> <partition> <offset> <max_records> [wait_ms]` ->
   - If `offset < base_offset` -> `-ERR OFFSET_OUT_OF_RANGE`.
   - If `offset < high_watermark`: reads up to `max_records` directly from disk segment(s) starting at `offset` and returns RESP array `*[offset_0, payload_0, offset_1, payload_1, ...]`.
   - If `offset == high_watermark` and `wait_ms > 0`: blocks up to `wait_ms` until new record produced (or timeout -> `*0` empty array).
4. `COMMIT <group> <topic> <partition> <offset>` -> persists consumer group offset (`#47 walx` / atomic file), returns `+OK`.
5. `OFFSET <group> <topic> <partition>` -> returns `:<committed_offset>` (or `:-1` if uncommitted).
6. `INFO <topic> <partition>` -> returns `*[base_offset, high_watermark, segment_count]`.

### On-Disk Segment & Sparse Index Binary Format (`#24 cborx` BE helpers, `#22 crcx`)
Inside `<data-dir>/<topic>/<partition>/`:
- **Log Segment (`<20-digit-base-offset>.log`)**:
  Sequential records: `[offset: u64_be | payload_len: u32_be | crc32: u32_be | payload: payload_len bytes]` (16-byte header, CRC-32 computed over `[offset || payload_len || payload]`).
- **Sparse Index (`<20-digit-base-offset>.index`)**:
  Fixed **12-byte** entries written whenever bytes written since last index entry `>= index_interval_bytes` (and always for first record if needed):
  `[rel_offset: u32_be | file_pos: u64_be]` where `rel_offset = record_offset - segment_base_offset`.
- **Crash Recovery**: On startup, discover segments sorted ascending (`#41 walkx`), scan the active (last) segment (and any segment missing a valid tail) record-by-record checking magic/lengths/CRC-32, and `ftruncate` at the first corrupted/incomplete byte offset so `next_offset` seamlessly resumes!
- **Retention**: If `--retention-bytes > 0` and total segment bytes for a partition exceed `retention_bytes`, delete oldest **closed** segments while preserving the active segment.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

```text
// Cross-segment sparse binary lookup + bounded streaming read (never holds all records in RAM!)
FUNCTION locate_record(part: Partition, target_offset: u64) -> (Segment, file_pos: u64):
    // 1. Binary search over sorted closed+active segments by seg.base_offset
    lo = 0; hi = len(part.segments) - 1
    WHILE lo <= hi:
        mid = (lo + hi) / 2
        IF part.segments[mid].base_offset <= target_offset:
            seg_idx = mid; lo = mid + 1
        ELSE:
            hi = mid - 1
    seg = part.segments[seg_idx]

    // 2. Binary search sparse .index file/entries for largest rel <= target - seg.base_offset
    rel_target = target_offset - seg.base_offset
    pos = 0
    IF seg.index_count > 0:
        idx = binary_search_floor_index(seg.index_file, rel_target)
        IF idx >= 0: pos = read_index_entry(seg.index_file, idx).file_pos

    // 3. Linear scan bounded <= index_interval_bytes on disk using pread/seek
    WHILE pos < seg.size:
        hdr = pread(seg.log_fd, pos, 16)
        rec_off = read_be64(hdr[0..8]); plen = read_be32(hdr[8..12])
        IF rec_off == target_offset:
            RETURN (seg, pos)
        pos += 16 + plen
    RETURN NOT_FOUND

FUNCTION recover_tail_segment(seg_path):
    valid_pos = 0; last_offset = seg.base_offset - 1
    WHILE valid_pos + 16 <= file_size(seg_path):
        hdr = pread(fd, valid_pos, 16)
        rec_off = read_be64(hdr[0..8]); plen = read_be32(hdr[8..12]); crc = read_be32(hdr[12..16])
        IF plen > MAX_RECORD_BYTES OR valid_pos + 16 + plen > file_size(seg_path): BREAK
        payload = pread(fd, valid_pos + 16, plen)
        IF crc32(hdr[0..12] || payload) != crc: BREAK
        valid_pos += 16 + plen
        last_offset = rec_off
    ftruncate(fd, valid_pos); fsync(fd)
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `produce_fetch_commit_and_seek` | Create 2-partition topic, produce 20 records, fetch from offset `0` and offset `10`, commit consumer-group offset, restart and read `OFFSET` | `CustomFunc` |
| `conformance` | `multi_segment_sparse_index_boundaries` | With small `--segment-bytes 512 --index-interval-bytes 128`, produce 200 records across 10+ segments; seek and fetch at exact segment boundaries, mid-segment offsets, and last offset | `CustomFunc` |
| `conformance` | `long_poll_and_decoupled_consumers` | Fast consumer + slow throttled consumer + replay-from-0 consumer connected concurrently; long-poll `FETCH ... 2000` wakes immediately upon `PRODUCE` without waiting full 2s | `CustomFunc` |
| `conformance` | `torn_tail_corruption_and_sigkill` | Append incomplete/corrupt bytes to active `.log` tail, `SIGKILL` broker, restart -> verify torn tail truncated, all committed records intact, and next `PRODUCE` gets exact contiguous offset | `CustomFunc` |
| `adversarial` | `invalid_offset_and_retention` | `FETCH` out-of-range offset returns `-ERR`; `--retention-bytes` drops oldest closed segment cleanly; `stdin` EOF exits `0` | `CustomFunc` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_partition_throughput_and_recovery` | 4 partitions, `N = 5,000` vs `10N = 50,000` sequential messages (`--segment-bytes 262144`, `>= 5` rolls/partition) with concurrent fast, slow, and offset-0 replay consumers | 100% ordered delivery (0 loss, 0 dup), **`PeakRSS <= M_base + 32 MiB`**, `ScalingRatio <= 25.0`, timeout `60s` | `DP-06`, `DP-09`, `DP-11`, `DP-12` |

---

## 6. Stdlib Reuse Contract (`commitlogx`)

Export from `commitlogx` for `#65–#100`:
- `Broker`, `TopicLog`, `PartitionLog`, `Record` (`Offset`, `Payload`), `ConsumerGroupStore`
- `Append`, `Fetch`, `CommitOffset`, `GetOffset` — directly reused by `#77 stream-window` and `#100 plforge`.
