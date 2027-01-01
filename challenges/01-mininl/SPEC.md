# Challenge #01: Minimal Streaming Line Numberer (`mininl`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#01` / `mininl` |
| **Stage** | Stage 1 — Bootstrap, UTF-8 Text & Core CLI Foundations (`#01–#10`) |
| **Host Primitive Tier** | `L0` (Minimal Compute & Standard Byte Streams ONLY) |
| **Harness Mode** | `cli-stdio` |
| **Primary Breakthrough** | Minimal runtime bootstrap, loop/tail-recursive control flow, integer-to-decimal formatting, and $O(1)$-memory chunked `stdin → stdout` streaming |
| **Design Pressures** | `DP-01` (Hidden $O(n^2)$ string concat), `DP-03` (Stack overflow without TCO), `DP-06` (Constant-memory streaming ceiling) |
| **Contributes Stdlib** | `coreio` — Buffered chunked byte reader/writer & line scanner |
| **Reuses Stdlib** | None (Bootstrap origin; also serves as `wypn.toml` baseline `M_base`/`T_boot` calibration binary via empty stdin `< /dev/null`) |

---

## 1. Objective & Real-World Utility

Build `mininl`, a POSIX `nl`-style streaming line-numbering filter that reads arbitrary bytes from `stdin` and writes numbered lines to `stdout` in bounded $O(1)$ memory (aside from a single active line buffer).

This challenge establishes the language's foundational buffered I/O module (`coreio`), which every subsequent challenge (`#02–#100`) reuses. Because `#01` runs with zero arguments and empty `stdin` for `wypn` baseline calibration (`M_base`, `T_boot`), it must stay strictly `L0`.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L0` only)**: Read raw bytes from `stdin`, write raw bytes to `stdout`/`stderr`, process exit code, heap memory allocation, basic integer arithmetic.
- **Not required / do not depend on**: `argv`, `env`, filesystem, clocks, or external libraries.
- **Honor-System Guideline**: Implement buffered chunked reading/writing and integer formatting in your language (or minimal `L0` runtime) rather than shelling out to `/usr/bin/nl` or `cat -n`.

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
mininl
```
Takes **zero CLI arguments** (pure `L0`).

### Exact Byte-Level Semantics
1. **Empty input (`0` bytes)**: Emit `0` bytes to `stdout`, `0` bytes to `stderr`, exit `0`. (Used directly by `wypn` to calibrate `M_base` and `T_boot`.)
2. **Line splitting**: A line consists of all bytes up to and including the next `0x0A` (`\n`), OR all remaining bytes before EOF if the input does not end with `\n`.
3. **Numbering**: Every line (including empty lines `\n`) is numbered sequentially starting at `1`.
4. **Line prefix format**: Right-aligned ASCII decimal integer in a **minimum field width of 6 spaces**, immediately followed by a single ASCII horizontal tab (`0x09`, `\t`), immediately followed by the exact original line bytes:
   - Line 1 `"hello\n"` → `"     1\thello\n"` (5 spaces + `'1'` + `'\t'` + `"hello\n"`)
   - Line 10 `"x\n"` → `"    10\tx\n"` (4 spaces + `"10"` + `'\t'` + `"x\n"`)
   - Line 1000000 `"z\n"` → `"1000000\tz\n"` (no truncation when digits exceed width 6)
5. **Line-ending & binary transparency**:
   - Preserve `\r\n` (`0x0D 0x0A`) and `\n` (`0x0A`) verbatim.
   - If the final line has NO trailing `\n`, do **not** append one.
   - Preserve arbitrary non-UTF-8 bytes and embedded NUL (`0x00`) bytes inside lines verbatim.
6. **Arbitrarily long lines**: A single line may exceed the read chunk size (e.g., 2 MB without `\n`); it must stream out verbatim without truncating or corrupting the line counter.
7. **Exit codes**:
   - `0`: Success.
   - `1`: Unrecoverable `stdin`/`stdout` I/O error (emit non-empty message to `stderr`).

### Concrete Input/Output Examples
| `stdin` (escaped) | `stdout` (escaped) | Exit |
| :--- | :--- | :-: |
| `""` | `""` | `0` |
| `"hello"` | `"     1\thello"` | `0` |
| `"a\nb\n"` | `"     1\ta\n     2\tb\n"` | `0` |
| `"\n\n"` | `"     1\t\n     2\t\n"` | `0` |
| `"win\r\nunix\nlast"` | `"     1\twin\r\n     2\tunix\n     3\tlast"` | `0` |

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

The key insight for true $O(1)$ memory — **even on a 100 MB single line with no `\n`!** — is to track a single boolean `at_line_start` while scanning fixed-size byte chunks, emitting the prefix the moment the first byte of a line is seen and forwarding slices directly to the buffered writer:

```text
CONST CHUNK_SIZE = 32768

FUNCTION format_prefix(line_num: u64) -> Bytes:
    digits = uint_to_ascii_decimal(line_num)
    pad = max(0, 6 - len(digits))
    RETURN repeat_byte(' ', pad) + digits + ['\t']

FUNCTION run_mininl(stdin_reader, stdout_writer) -> ExitCode:
    line_num      = 1
    at_line_start = true
    buf           = allocate_bytes(CHUNK_SIZE)

    LOOP:
        n = stdin_reader.read_chunk(buf)
        IF n == 0: BREAK              // EOF

        pos = 0
        WHILE pos < n:
            IF at_line_start:
                stdout_writer.write(format_prefix(line_num))
                line_num      = line_num + 1
                at_line_start = false

            nl_idx = find_byte(buf, pos, n, 0x0A)   // search for '\n'
            IF nl_idx >= 0:
                stdout_writer.write(buf[pos .. nl_idx + 1])
                pos           = nl_idx + 1
                at_line_start = true
            ELSE:
                stdout_writer.write(buf[pos .. n])
                pos = n

    stdout_writer.flush()
    RETURN 0
```

> **Note for Pure FP / Tail-Recursive PLs**: Express the outer `LOOP` and inner `WHILE` as tail-recursive functions passing `(line_num, at_line_start)` explicitly (or as a strict chunked byte-stream fold) so stack depth remains $O(1)$ across millions of lines.

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `empty` | `""` → `""`, exit `0` | `ExactBytes` |
| `smoke` | `basic_lines` | `"alpha\nbeta\ngamma\n"` | `ExactBytes` |
| `conformance` | `no_trailing_nl` | `"single"` and `"first\nsecond"` (no trailing `\n`) | `ExactBytes` |
| `conformance` | `blank_and_crlf` | `"\n\r\n\nfoo\r\nbar"` (blank lines + mixed CRLF/LF preserved) | `ExactBytes` |
| `conformance` | `width_rollover` | 1,000 lines verifying 1→2→3→4-digit right-alignment padding | `ExactBytes` |
| `adversarial` | `binary_and_nul` | Bytes containing `0x00`, `0xFF`, `0xFE`, `\n` preserved verbatim | `ExactBytes` |
| `adversarial` | `long_single_line` | Single 2 MB line with no `\n` (exceeds fixed chunk buffers) | `ExactBytes` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_rss_40mb` | 500,000 lines (~40 MB total) streamed to `stdin`; verify exact line count & sample checksum | `PeakRSS <= M_base + 24 MiB`, timeout `30s` | `DP-06` (kills `read_all()`), `DP-03` (kills non-TCO recursion) |
| `stress_scaling` | $N = 20{,}000$ lines vs $10N = 200{,}000$ lines | `ScalingRatio <= 15.0`, timeout `30s` | `DP-01` (kills $O(n^2)$ string concatenation) |

---

## 6. Stdlib Reuse Contract (`coreio`)

Export from `coreio` for `#02–#100`:
- `BufReader` (chunked `ReadChunk`, `ReadByte`, `ReadLine`, `ReadAllBounded`)
- `BufWriter` (chunked `WriteBytes`, `WriteByte`, `WriteString`, `Flush`)
- `FormatUintDecimal(u64)` (allocation-free or minimal-allocation ASCII decimal formatter)
