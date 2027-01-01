# Challenge #89: Shared-Memory / File-Backed Ring Buffer IPC (`shm-ringbuf`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#89` / `shm-ringbuf` |
| **Stage** | Stage 9 — TUI, Media, Simulation, ISA & Native ABI (`#81–#90`) |
| **Host Primitive Tier** | `L1+L3+L6` (File I/O + `flock`/`LockFileEx` + `mmap`/`CreateFileMapping` shared memory mapping) |
| **Harness Mode** | `ffi-abi-fixture` |
| **Primary Breakthrough** | Cross-process **SPSC binary ring buffer** sharing a fixed **1 MiB** backing file with a canonical **64-byte header** (`WYPNRING`), split wrap-around message framing with CRC-32 (`#22 crcx`) integrity, bounded-memory streaming (`50 MiB` transferred over `1 MiB` ring within `M_base + 16 MiB`), peer-crash detection, and dual-mode (`mmap-atomic` / `file-lock`) binary interoperability with a reference C helper |
| **Design Pressures** | `DP-05` (Fixed little-endian 64-byte header layout, monotonic 64-bit `write_head`/`read_tail` counters, and exact wrap-around index arithmetic where a 1-byte off-by-one corrupts CRC-32), `DP-06` (Streaming `50 MiB` across two processes via a `1 MiB` fixed backing file with zero extra temp files and `PeakRSS <= M_base + 16 MiB`), `DP-08` (Torn-read prevention via payload-before-head ordering and split ring-tail framing), `DP-15` (Cross-language binary IPC interoperability with `ringbuf_c_helper.c`) |
| **Contributes Stdlib** | `shmipcx` — Dual-mode (`mmap-atomic` & `file-lock`) cross-process shared-file SPSC ring buffer |
| **Reuses Stdlib** | `#12` (`clispec`), `#22` (`crcx`), `#24` (`cborx` endian helpers) |

---

## 1. Objective & Real-World Utility

Build `shm-ringbuf`, a cross-process Single-Producer / Single-Consumer (SPSC) binary IPC engine (`shmipcx`). Text pipes and JSON-over-stdio bottleneck high-throughput local IPC; real systems (audio routers, telemetry collectors, database shared buffers) use fixed-size memory-mapped ring buffers. To support both native systems languages and managed/pure-FP runtimes fairly against the same reference C peer (`ringbuf_c_helper.c`), `shmipcx` implements a **canonical 64-byte binary header** and two explicitly selectable synchronization modes (`mmap-atomic` and `file-lock`).

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L1+L3+L6`)**:
  - `L1`: `argv`, regular file open/read/write/truncate/`ReadAt`/`WriteAt`, `exit`.
  - `L3`: Advisory file locking (`syscall.Flock` on POSIX; `kernel32.dll` `LockFileEx`/`UnlockFileEx` on Windows).
  - `L6`: Shared file memory mapping (`syscall.Mmap`/`Munmap` on POSIX; `CreateFileMapping`/`MapViewOfFile`/`UnmapViewOfFile` on Windows) + `sync/atomic` Acquire/Release 64-bit header loads/stores.
- **Honor-System Guideline**: Implement the 64-byte ring header codec, wrap-around frame splitting/reassembly, CRC-32 frame verification (`#22 crcx`), backpressure flow control, and dual-mode (`mmap-atomic` / `file-lock`) ring engine yourself in `shmipcx`. Do **not** bypass the shared ring file with hidden pipes/sockets or call external IPC/ZeroMQ/shared-memory crates. Zero anti-cheat policing is performed by `wypn`.

---

## 3. Exact CLI & Canonical Binary Wire Contract

### Invocation
```text
shm-ringbuf --ring-file <PATH> --mode produce|consume --sync-mode mmap-atomic|file-lock --count <N> --seed <S> [--out-sha <PATH>] [--peer-timeout-ms <MS>]
```
- `--ring-file <PATH>`: Required path to 1 MiB (`1,048,576`-byte) shared backing file.
- `--mode produce|consume`: Producer writes `<N>` deterministic seeded variable-length frames (`17 B – 2048 B` in `shmipcx`; `16 B – 255 B` in `ringbuf_c_helper.c`) and computes cumulative SHA-256 of all payload bytes; Consumer reads `<N>` frames, verifies CRC-32 on each, computes cumulative SHA-256, and writes 64-char lowercase hex digest (`<hex>\n`) to `--out-sha <PATH>` (or `stdout` if omitted).
- `--sync-mode mmap-atomic|file-lock`: Selects synchronization mechanism AND sets/validates header `flags` bit 0 (`0 = mmap-atomic`, `1 = file-lock`).
- `--count <N>`: Integer `>= 0` (invalid → exit `2`).
- `--seed <S>`: Unsigned 64-bit deterministic seed matching `ringbuf_c_helper.c` PRNG (`SplitMix64` / LCG sequence generating frame lengths in `[17, 2048]` for `shmipcx`, `[16, 255]` for `ringbuf_c_helper.c`, and payload bytes).
- `--peer-timeout-ms <MS>`: Timeout in milliseconds (default `5000`) waiting for space (producer) or data (consumer) before declaring peer stalled/dead → diagnostic to `stderr`, exit `1`.

### Canonical 64-Byte Ring Header & Frame Format
Total ring file size = **`1,048,576` bytes (`1 MiB`)** = 64-byte header + `1,048,512`-byte circular data region (`capacity = 1048576 - 64`). All multi-byte integers are **Little-Endian**:
```text
Offset  Size  Field        Description
0       8     magic        ASCII "WYPNRING" (0x57,0x59,0x50,0x4E,0x52,0x49,0x4E,0x47)
8       4     version      u32_le = 1
12      4     flags        u32_le (bit 0: 0 = mmap-atomic, 1 = file-lock)
16      8     capacity     u64_le = 1048512 (1048576 - 64)
24      8     write_head   u64_le (monotonically increasing total bytes written)
32      8     read_tail    u64_le (monotonically increasing total bytes consumed)
40      24    reserved     24 zero bytes
```
Each message frame inside the circular data region (`offset = cursor % capacity`, splitting across `capacity -> 0` byte-exact!):
```text
[len: u32_le] [crc32: u32_le (IEEE CRC-32 of payload)] [payload: u8[len]]
```
- **Torn-Read Prevention Invariant**: Producer MUST finish writing the entire frame `[len | crc32 | payload]` (and issue a release/flush barrier or hold the file lock) BEFORE advancing `write_head`. Consumer MUST read `write_head` (acquire/locked) BEFORE reading frame bytes, and advance `read_tail` only AFTER verifying CRC-32!

### Exit Codes
- `0`: Success (`N` frames produced or consumed and verified).
- `1`: Bad ring header magic/version/capacity, CRC-32 mismatch, peer timeout/crash, or I/O error.
- `2`: Invalid CLI flags/arguments.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### Wrap-Around Frame Read/Write & Ordering (`shmipcx`)
```text
CONST HEADER_SIZE = 64
CONST RING_CAP    = 1048576 - 64

FUNCTION ring_write_bytes(ring, head: u64, data: Bytes):
    pos = head % RING_CAP
    first = min(len(data), RING_CAP - pos)
    copy_to_ring(ring, HEADER_SIZE + pos, data[0 .. first])
    IF first < len(data):
        copy_to_ring(ring, HEADER_SIZE, data[first .. len(data)])

FUNCTION ring_read_bytes(ring, tail: u64, n: int) -> Bytes:
    pos = tail % RING_CAP
    first = min(n, RING_CAP - pos)
    out = read_from_ring(ring, HEADER_SIZE + pos, first)
    IF first < n:
        append(out, read_from_ring(ring, HEADER_SIZE, n - first))
    RETURN out

FUNCTION produce_frame(ring, mode, payload: Bytes, deadline):
    frame = encode_u32_le(len(payload)) + encode_u32_le(crc32(payload)) + payload
    need = u64(len(frame))
    LOOP:
        (head, tail) = load_head_tail(ring, mode)        // atomic acquire or flock
        free = RING_CAP - (head - tail)
        IF free >= need:
            ring_write_bytes(ring, head, frame)
            store_write_head(ring, mode, head + need)    // release barrier / unlock after payload!
            RETURN Ok(())
        IF now() >= deadline: RETURN Err("E_PEER_TIMEOUT")
        sleep_backoff_us(50)

FUNCTION consume_frame(ring, mode, deadline) -> Result<Bytes, Error>:
    LOOP:
        (head, tail) = load_head_tail(ring, mode)
        avail = head - tail
        IF avail >= 8:
            hdr = ring_read_bytes(ring, tail, 8)
            msg_len = decode_u32_le(hdr[0..4]); want_crc = decode_u32_le(hdr[4..8])
            IF msg_len == 0 OR u64(8 + msg_len) > RING_CAP: RETURN Err("E_BAD_FRAME_LEN")
            IF avail >= u64(8 + msg_len):
                payload = ring_read_bytes(ring, tail + 8, msg_len)
                IF crc32(payload) != want_crc: RETURN Err("E_CRC_MISMATCH")
                store_read_tail(ring, mode, tail + 8 + u64(msg_len))
                RETURN Ok(payload)
        IF now() >= deadline: RETURN Err("E_PEER_TIMEOUT")
        sleep_backoff_us(50)
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `shm_dual_process_wraparound` | SUT Producer ↔ SUT Consumer over 1 MiB `--ring-file` in both `mmap-atomic` and `file-lock` modes (`count=2000`), verifying identical SHA-256 and exact 1 MiB file size | `CustomRun` (`ffi-abi-fixture`) |
| `conformance` | `shm_c_helper_cross_interop` | Reference C helper (`ringbuf_c_helper`) produces 5,000 variable frames (16 B – 255 B) -> SUT Consumer reads & verifies SHA-256; AND SUT Producer -> C helper Consumer; tested in BOTH `mmap-atomic` and `file-lock` modes | `CustomRun` (`ffi-abi-fixture`) |
| `adversarial` | `shm_peer_kill_timeout_and_crc_corrupt` | (a) Kill Producer mid-stream → Consumer detects stall within `--peer-timeout-ms` and exits `1` cleanly; (b) corrupt 1 byte inside ring payload → Consumer detects CRC-32 mismatch and exits `1`; (c) invalid header magic → exit `1` | `CustomRun` (`ffi-abi-fixture`) |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_50mb_over_1mb_ring` | Dual-process SUT Producer ↔ SUT Consumer transferring `N=5,000` vs `10N=50,000` frames (~`50 MiB` total) over a constant `1 MiB` ring file | Identical SHA-256, ring file remains `1,048,576` bytes, zero temp files, `PeakRSS <= M_base + 16 MiB`, `ScalingRatio <= 25.0`, timeout `60s` | `DP-05`, `DP-06`, `DP-08` |

---

## 6. Stdlib Reuse Contract (`shmipcx`)

Export from `shmipcx` for `#90–#100`:
- `RingBuffer` (`Create`, `Open`, `WriteFrame`, `ReadFrame`, `Close`)
- `SyncMode` (`SyncMmapAtomic`, `SyncFileLock`)
