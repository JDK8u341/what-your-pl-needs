# Challenge #04: Multi-File Windowing & Ring-Buffer CLI (`headtail`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#04` / `headtail` |
| **Stage** | Stage 1 — Bootstrap, UTF-8 Text & Core CLI Foundations (`#01–#10`) |
| **Host Primitive Tier** | `L1` (Regular file `open`/`read`/`write`/`close`, `argv`) |
| **Harness Mode** | `fs-sandbox` + `cli-stdio` |
| **Primary Breakthrough** | Regular file I/O, OS error propagation across multiple inputs, deterministic FD/handle cleanup, and bounded $O(K)$ Ring Buffer data structure |
| **Design Pressures** | `DP-06` ($O(K)$ memory on 50 MB non-seekable `stdin` pipe), `DP-07` (FD/handle leak exhaustion across 1,200 sequential files) |
| **Contributes Stdlib** | `ringbuf` — Bounded circular queue for bytes and items |
| **Reuses Stdlib** | `#01` (`coreio`), `#02` (`utf8x`) |

---

## 1. Objective & Real-World Utility

Build `headtail`, a unified POSIX `head`/`tail` utility supporting line and byte windows over multiple files and `stdin`, backed by a reusable bounded Ring Buffer (`ringbuf`). It proves the language can manage OS file handles deterministically without relying on lazy GC finalizers and process arbitrarily large non-seekable streams in $O(K)$ RAM.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L1`)**: `argv`, `stdin`/`stdout`/`stderr`, regular file `open`/`read`/`close`, `exit`.
- **Honor-System Guideline**: Implement the bounded ring buffer and line/byte window logic directly in your language; do not invoke system `head`/`tail`.

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
headtail head [-n K | -c K] [FILE...]
headtail tail [-n K | -n +K | -c K] [FILE...]
```
- First positional argument MUST be subcommand `head` or `tail` (missing or unknown subcommand → exit `2`).
- Window flags (mutually exclusive; passing both `-n` and `-c` → exit `2`):
  - Default when neither is specified: `-n 10`.
  - `-n K`: non-negative integer `K` (e.g., `-n 0`, `-n 5`, `-n5` or `-n 5`). Negative values or non-integers → exit `2`.
  - `-n +K` (**`tail` only**): start outputting from 1-based line `K` through EOF (`+0` and `+1` both start from line `1`). Using `+K` with `head` → exit `2`.
  - `-c K`: non-negative integer byte count `K`.
- File arguments:
  - Zero `FILE` arguments → read `stdin`.
  - `-` as a `FILE` argument → read `stdin`.
  - Both relative and OS-native paths must work cleanly on Windows and Unix.
- Multi-file headers (when `len(FILE...) >= 2`):
  - Before each **successfully opened** file's output, print:
    ```text
    ==> <ARG> <==\n
    ```
    using the exact `<ARG>` string from `argv` (do NOT rewrite `/` to `\`, and for `-` print `==> standard input <==\n`).
  - Print a single blank line `\n` **between** consecutive successfully printed file sections (NOT before the first section, NOT after the last).
  - If a file cannot be opened (missing/permission denied): print diagnostic containing `<ARG>` to `stderr`, **skip** its header/body, continue processing remaining files, and return exit code `1` at completion.
- **Exact Window Semantics**:
  - `head -n K`: emit the first `K` lines (a line ends at `0x0A` or EOF; `K=0` emits `0` bytes). Preserve exact line bytes (`\r\n`, missing trailing `\n`, `\x00`).
  - `head -c K`: emit the first `K` raw bytes (`K=0` emits `0` bytes).
  - `tail -n K`: emit the last `K` lines using an **$O(K)$ bounded ring buffer** (`K=0` emits `0` bytes; MUST NOT buffer the whole input!).
  - `tail -n +K`: discard the first `max(0, K-1)` lines, then stream all remaining bytes to EOF in $O(1)$ memory.
  - `tail -c K`: emit the last `K` raw bytes using an **$O(K)$ byte ring buffer** (`K=0` emits `0` bytes).
- **Exit codes**: `0` all inputs succeeded, `1` one or more file open/read errors, `2` CLI usage error.

### Concrete Examples
- `headtail tail -n 2` on `"a\nb\nc\nd"` → `"c\nd"` (exact, no invented `\n`).
- `headtail tail -n +3` on `"1\n2\n3\n4\n"` → `"3\n4\n"`.
- `headtail head -n 1 a.txt missing.txt b.txt` →
  - `stdout`: `"==> a.txt <==\n<line1 of a>\n\n==> b.txt <==\n<line1 of b>\n"`
  - `stderr`: mentions `missing.txt`
  - exit code: `1`.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### Bounded Line Ring Buffer (`tail -n K`)
```text
STRUCT RingBuf<T>:
    slots: Array<T> of capacity K
    head:  int = 0       // index of oldest element
    count: int = 0       // number of stored elements (0..K)

FUNCTION push_overwrite(rb: RingBuf<T>, item: T):
    IF rb.cap == 0: RETURN
    IF rb.count < rb.cap:
        idx = (rb.head + rb.count) MOD rb.cap
        rb.slots[idx] = item
        rb.count += 1
    ELSE:
        rb.slots[rb.head] = item           // overwrite oldest slot in O(1)
        rb.head = (rb.head + 1) MOD rb.cap

FUNCTION iter_oldest_to_newest(rb: RingBuf<T>, visit):
    FOR i FROM 0 TO rb.count - 1:
        visit(rb.slots[(rb.head + i) MOD rb.cap])
```

### Bounded Byte Ring Buffer (`tail -c K`)
```text
FUNCTION tail_bytes(reader, writer, K: int):
    IF K == 0:
        drain_stream_discard(reader)
        RETURN
    ring = allocate_bytes(K)
    write_pos = 0
    total_seen = 0
    chunk = allocate_bytes(32768)

    LOOP:
        n = reader.read_chunk(chunk)
        IF n == 0: BREAK
        total_seen += n
        IF n >= K:
            // Last K bytes of this chunk replace entire ring!
            copy(ring[0..K], chunk[n - K .. n])
            write_pos = 0
        ELSE:
            first_part = min(n, K - write_pos)
            copy(ring[write_pos .. write_pos + first_part], chunk[0 .. first_part])
            rem = n - first_part
            IF rem > 0:
                copy(ring[0 .. rem], chunk[first_part .. n])
            write_pos = (write_pos + n) MOD K

    IF total_seen < K:
        writer.write(ring[0 .. total_seen])
    ELSE:
        writer.write(ring[write_pos .. K])
        writer.write(ring[0 .. write_pos])
    writer.flush()
```

### Deterministic FD Cleanup Rule
```text
FOR arg IN files:
    handle = open_file(arg)
    IF handle is Err(e):
        write_stderr("headtail: " + arg + ": " + e + "\n")
        had_error = true
        CONTINUE
    TRY:
        process_window(handle, stdout, mode, K)
    FINALLY:
        close_file(handle)       // MUST close immediately before opening next file!
```

> **Note for Pure FP PLs**: Implement `RingBuf` with an amortized $O(1)$ two-list functional queue `(front, back, count)` dropping the front element when `count == K`, and wrap file handles in bracket/scoped resource management (`withFile`).

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `head_default_and_n` | `head` (default 10), `head -n 3`, `head -n 0` on 20-line input | `ExactBytes` |
| `smoke` | `tail_n_and_plus` | `tail -n 3`, `tail -n +18`, `tail -n 0`, `tail -n +1` | `ExactBytes` |
| `conformance` | `byte_mode_binary` | `head -c 13` and `tail -c 17` on binary file with `0x00`, `0xFF`, `\r\n` | `ExactBytes` |
| `conformance` | `multi_file_headers` | 3 files (`a.txt`, `b.txt`, `-`) verifying exact `==> <arg> <==` & separator `\n` | `ExactBytes` |
| `adversarial` | `missing_middle_file` | `a.txt nonexistent.txt b.txt` → prints `a.txt` & `b.txt`, stderr names missing, exit `1` | `ExactBytes` + `ExitAndNonEmptyStderr` |
| `adversarial` | `empty_and_short` | Empty file & 2-line file with `-n 50` and `-n +99` | `ExactBytes` |
| `adversarial` | `bad_cli_flags` | Unknown subcommand, `-n -1`, `-n 5 -c 5`, `head -n +2` → exit `2` | `ExitAndNonEmptyStderr` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_tail_pipe_50mb_lines` | 50 MB non-seekable stdin (~1,000,000 lines), tail -n 20 | `PeakRSS <= M_base + 24 MiB`, exact output, timeout `30s` | `DP-06` (proves $O(K)$ ring buffer) |
| `stress_tail_pipe_50mb_bytes` | 50 MB non-seekable stdin, tail -c 4096 | `PeakRSS <= M_base + 24 MiB`, exact output, timeout `30s` | `DP-06` (proves $O(K)$ ring buffer) |
| `stress_fd_1200_files` | `head -n 1` over 1,200 sequential files in sandbox dir | Exit `0`, exact 1,200 headers/lines, timeout `30s` | `DP-07` (catches FD leaks & lazy GC finalizers across Windows/Unix) |

---

## 6. Stdlib Reuse Contract (`ringbuf`)

Export from `ringbuf` for `#05–#100`:
- `ByteRing` (fixed-capacity circular byte buffer; directly reused in `#27` LZ77 32 KB sliding window & `#89` IPC ring buffer!)
- `ItemRing<T>` (bounded circular item queue for sliding/windowed streams)
