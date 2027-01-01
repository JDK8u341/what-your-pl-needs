# Challenge #08: Streaming RFC 4180 CSV/TSV Codec & Hash Joiner (`csvkit`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#08` / `csvkit` |
| **Stage** | Stage 1 — Bootstrap, UTF-8 Text & Core CLI Foundations (`#01–#10`) |
| **Host Primitive Tier** | `L1` (`argv`, regular file I/O) |
| **Harness Mode** | `cli-stdio` + `fs-sandbox` |
| **Primary Breakthrough** | Multi-line context-sensitive quoted-field streaming state machine (breaking line-by-line splitting!) and streaming relational hash join |
| **Design Pressures** | `DP-01` (Nested-loop $O(n \cdot m)$ join trap), `DP-06` (40 MB streaming `select` in $O(1)$ RAM) |
| **Contributes Stdlib** | `csvx` — Streaming RFC 4180 CSV/TSV reader & writer |
| **Reuses Stdlib** | `#01` (`coreio`), `#02` (`utf8x`), `#05` (`mapx`), `#06` (`sortx`) |

---

## 1. Objective & Real-World Utility

Build `csvkit`, a streaming tabular data processor implementing strict **RFC 4180** CSV parsing/serialization, lossless TSV conversion, column projection, and relational equi-join. It breaks naive `split("\n")` parsers via quoted multi-line fields and exercises `#05` hash maps on realistic tabular joins.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L1`)**: `argv`, `stdin`/`stdout`/`stderr`, regular file read, `exit`.
- **Honor-System Guideline**: Implement the RFC 4180 state machine, writer escaping, and hash join in `csvx`; do not call `encoding/csv` or Python's `csv` module.

---

## 3. Exact CLI & Wire Contract

### Common Parsing Rules (RFC 4180)
- Optional `--delim D`: single ASCII byte delimiter (default `,`, cannot be `"`, `\r`, or `\n`; invalid → exit `2`).
- **UTF-8 BOM**: If the input starts with `0xEF 0xBB 0xBF`, strip it transparently before parsing field 1 of row 1.
- **Line endings**: Accept both `\r\n` and `\n` as record terminators outside quotes; inside quoted fields `"..."`, preserve `\n` and `\r\n` literally!
- **Quoting**:
  - A field starting with `"` is a **quoted field**: `""` inside decodes to a literal `"`; any other character (including delimiter, `\r`, `\n`) is literal until a closing `"` followed immediately by delimiter, `\r\n`, `\n`, or EOF.
  - Stray `"` inside an unquoted field, trailing garbage after a closing `"` (e.g., `"abc"def`), or EOF inside an unclosed quoted field → **syntax error** (diagnostic to `stderr`, exit `1`).
- **Empty input (`0` bytes)**: Valid CSV with `0` rows and `0` cols.
- **Output CSV formatting**: Always emit `\n` record terminators; quote an output field **if and only if** it contains the delimiter, `"`, `\n`, or `\r` (doubling internal `"` to `""`).

### Subcommands
1. **`csvkit validate [--strict-cols] [--delim D] [FILE]`**
   - Streams all records checking RFC 4180 well-formedness.
   - With `--strict-cols`: also fails (exit `1`) if any record has a different column count than record 1.
   - On success: prints `rows=<R> cols=<C>\n` to `stdout` (`cols` is column count of row 1, or `0` if empty), exits `0`.

2. **`csvkit select --cols <SPEC> [--delim D] [--no-header] [FILE]`**
   - `<SPEC>` is a comma-separated non-empty list of target columns.
   - Default (with header): `<SPEC>` names header columns (matched exactly); unknown column name → exit `1`. Emits projected header + all projected rows in streaming $O(1)$ RAM.
   - With `--no-header`: `<SPEC>` contains 1-based positive integers (`1,3,2`); out-of-range index on a row emits `""` (invalid non-positive integer in `<SPEC>` → exit `2`).

3. **`csvkit to-tsv [--delim D] [FILE]` & `csvkit from-tsv [FILE]`**
   - Escaped TSV format (ensures multi-line / tab-containing cells round-trip losslessly):
     - Escape order on write (`to-tsv`): `\` → `\\`, `\t` → `\t` (2 bytes `0x5C 0x74`), `\n` → `\n` (`0x5C 0x6E`), `\r` → `\r` (`0x5C 0x72`). Fields separated by literal `0x09`, records by `0x0A`.
     - Unescape on read (`from-tsv`): decodes `\\`, `\t`, `\n`, `\r` (unknown escape `\x` → exit `1`) and emits minimal-quoted RFC 4180 CSV.

4. **`csvkit join --left <A.csv> --right <B.csv> --on <COL> [--how inner|left] [--delim D]`**
   - Both files MUST have a header row containing `<COL>` (missing file or missing `<COL>` → exit `1`).
   - Builds a `#05` hash multi-map (`key → list of right rows`) from `<B.csv>`, then streams `<A.csv>` probing matches in $O(1)$ average time!
   - `--how inner` (default): emit one row per `(left_row, matching_right_row)` pair.
   - `--how left`: like `inner`, plus if a left row has zero matches in right, emit it padded with `""` for all right non-key columns.
   - Output columns: all left columns in order, followed by all right columns EXCEPT `<COL>` in order (if a non-key right column name collides with a left column name `X`, rename it `right_X`).
   - Deterministic output order: exact `left_row` stream order, and for each left row, exact `right_row` file order!

### Exit Codes
- `0`: Success.
- `1`: Malformed CSV/TSV, ragged row (`--strict-cols`), missing column, or file I/O error.
- `2`: Invalid CLI subcommand/flags.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### RFC 4180 Character-Level Streaming Record State Machine (`csvx`)
```text
ENUM State { FIELD_START, UNQUOTED, QUOTED, AFTER_QUOTE }

FUNCTION read_next_record(reader, delim: byte) -> Result<Option<Array<String>>, Error>:
    fields = []
    cur    = empty_bytes()
    state  = FIELD_START
    seen_any = false

    LOOP:
        b = reader.read_byte()
        IF b == EOF:
            IF NOT seen_any: RETURN Ok(None)
            IF state == QUOTED: RETURN Err("unclosed quoted field at EOF")
            append(fields, cur)
            RETURN Ok(Some(fields))

        seen_any = true
        MATCH state:
            FIELD_START:
                IF b == '"':
                    state = QUOTED
                ELSE IF b == delim:
                    append(fields, "")
                ELSE IF b == '\r':
                    IF reader.peek_byte() == '\n': reader.read_byte()
                    append(fields, "")
                    RETURN Ok(Some(fields))
                ELSE IF b == '\n':
                    append(fields, "")
                    RETURN Ok(Some(fields))
                ELSE:
                    push_byte(cur, b)
                    state = UNQUOTED

            UNQUOTED:
                IF b == delim:
                    append(fields, cur); cur = empty_bytes(); state = FIELD_START
                ELSE IF b == '\r':
                    IF reader.peek_byte() == '\n': reader.read_byte()
                    append(fields, cur); RETURN Ok(Some(fields))
                ELSE IF b == '\n':
                    append(fields, cur); RETURN Ok(Some(fields))
                ELSE IF b == '"':
                    RETURN Err("bare quote inside unquoted field")
                ELSE:
                    push_byte(cur, b)

            QUOTED:
                IF b == '"':
                    state = AFTER_QUOTE
                ELSE:
                    push_byte(cur, b)    // preserves \r, \n, delim verbatim!

            AFTER_QUOTE:
                IF b == '"':
                    push_byte(cur, '"')  // escaped "" -> literal "
                    state = QUOTED
                ELSE IF b == delim:
                    append(fields, cur); cur = empty_bytes(); state = FIELD_START
                ELSE IF b == '\r':
                    IF reader.peek_byte() == '\n': reader.read_byte()
                    append(fields, cur); RETURN Ok(Some(fields))
                ELSE IF b == '\n':
                    append(fields, cur); RETURN Ok(Some(fields))
                ELSE:
                    RETURN Err("unexpected character after closing quote")
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `validate_and_select` | Standard CSV + `select --cols name,age` + `--no-header --cols 3,1` | `ExactBytes` |
| `conformance` | `rfc4180_multiline_quotes` | Embedded `\n` and `\r\n`, doubled `""`, empty trailing fields `,`, UTF-8 BOM | `ExactBytes` |
| `conformance` | `tsv_lossless_roundtrip` | `csv → to-tsv → from-tsv` with embedded tabs, newlines, backslashes, quotes | `ExactBytes` |
| `conformance` | `hash_join_inner_left` | `join --how inner` & `--how left` with 1-to-many matches, missing keys, and duplicate column rename `right_name` | `ExactBytes` |
| `adversarial` | `malformed_csv_reject` | Unclosed `"abc`, bare `a"b`, trailing `"a"b`, `--strict-cols` ragged row → exit `1` | `ExitAndNonEmptyStderr` |
| `adversarial` | `empty_and_cli_err` | Empty file → `rows=0 cols=0`; invalid `--delim "\""` or unknown subcmd → exit `2` | `ExactBytes` / `ExitAndNonEmptyStderr` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_select_40mb` | 40 MB CSV (~400,000 rows, including multi-line quoted cells) → `select` | `PeakRSS <= M_base + 24 MiB`, exact output hash, timeout `30s` | `DP-06` (constant-memory streaming state machine) |
| `stress_hash_join_40k` | Join two 40,000-row CSVs (`N=4k` vs `10N=40k`) | Exact row count & sample checksum, `ScalingRatio <= 18.0`, timeout `30s` | `DP-01` (kills $O(n \cdot m)$ nested-loop join) |

---

## 6. Stdlib Reuse Contract (`csvx`)

Export from `csvx` for `#09–#100`:
- `Reader` (`NextRecord() -> (fields, eof, err)`) — directly reused in `#09 statcalc` (`--csv`)!
- `Writer` (`WriteRecord(fields)`)
