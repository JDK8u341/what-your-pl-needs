# Challenge #06: Stable Multi-Key Comparator & Deduplication Sorter (`multisort`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#06` / `multisort` |
| **Stage** | Stage 1 — Bootstrap, UTF-8 Text & Core CLI Foundations (`#01–#10`) |
| **Host Primitive Tier** | `L1` (`argv`, regular file I/O) |
| **Harness Mode** | `cli-stdio` + `fs-sandbox` |
| **Primary Breakthrough** | First-class comparators / parameterized total ordering, worst-case $O(n \log n)$ **stable** sorting (Merge Sort / Timsort), and composite multi-key specs |
| **Design Pressures** | `DP-01` (Adversarial $O(n^2)$ quicksort killers: sorted, reverse-sorted, organ-pipe, all-equal) & strict sort stability preservation |
| **Contributes Stdlib** | `sortx` — Guaranteed stable $O(n \log n)$ Merge Sort with custom comparator |
| **Reuses Stdlib** | `#01` (`coreio`), `#02` (`utf8x`), `#05` (`mapx`) |

---

## 1. Objective & Real-World Utility

Build `multisort`, a POSIX `sort` + `uniq` utility supporting composite multi-column keys (signed integer, IEEE-754 float, case-insensitive, reverse), guaranteed **strict stability**, sorted-order verification (`-c`), and key-based deduplication (`-u`).

This establishes `sortx`, a worst-case $O(n \log n)$ stable sorting module reused by `#08` (`csvkit`), `#09` (`statcalc`), `#11` (`jsoncodec` JCS), `#19` (`errdiag`), `#38` (`depgraph`), `#41` (`fswalk`), and `#48` (`bench-tap`).

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L1`)**: `argv`, `stdin`/`stdout`/`stderr`, regular file read, `exit`.
- **Honor-System Guideline**: Implement your own worst-case $O(n \log n)$ stable Merge Sort (or Timsort) in `sortx` rather than calling host `sort.SliceStable` / `list.sort` / external `/usr/bin/sort`.

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
multisort [-t SEP] [-k SPEC]... [-n] [-g] [-r] [-f] [-u] [-c] [FILE]
```
- `FILE`: Optional single file path (or `-` / omitted for `stdin`). More than one file → exit `2`.
- `-t SEP`: Single-byte field separator (must have byte length `1`; empty or multi-byte → exit `2`).
  - When `-t` is omitted: fields are split by runs of ASCII `' '` (`0x20`) and `'\t'` (`0x09`), ignoring leading and trailing whitespace.
  - When `-t SEP` is given: exact single-byte split (preserving empty fields, e.g., `",b,"` has fields `1=""`, `2="b"`, `3=""`).
- `-k START[,END][MODS]` (repeatable, evaluated in CLI order):
  - `START`: 1-based positive integer field index (`>= 1`).
  - Optional `,END`: 1-based integer with `END >= START`. If omitted, `END = START` (single field!).
  - If `END > START`, the key slice joins fields `START..END` (clamped to available fields; missing fields become `""`) with `SEP` (or single space `' '` when `-t` is omitted).
  - `MODS`: Zero or more characters from `{n, g, r, f}`:
    - `n`: signed 64-bit integer comparison (trim surrounding ASCII spaces/tabs; unparseable/empty parses as `0`).
    - `g`: IEEE-754 `f64` general numeric comparison (`NaN` < `-Inf` < finite numbers < `+Inf`; `-0.0 == +0.0`; unparseable/empty parses as `0.0`).
    - `f`: ASCII case-folding (`'A'..'Z'` → `'a'..'z'`) lexicographic comparison.
    - `r`: reverse ordering for this key.
  - Specifying both `n` and `g` on the same key (or globally) is invalid → exit `2`.
  - **Modifier inheritance rule**: If a `-k` spec has **no** `MODS`, it inherits the global flags (`-n`, `-g`, `-r`, `-f`); if a `-k` spec specifies **any** modifier, **only** its own `MODS` apply to that key.
  - If **no** `-k` flags are given, compare the entire line using the global flags (`-n`, `-g`, `-r`, `-f`).
- **Strict Stability Rule (NO last-resort whole-line tie-break!)**:
  - When two lines compare equal on ALL specified keys, they MUST retain their exact original relative input order!
- `-u` (unique): After sorting, emit only the **first** line of each consecutive equal-key equivalence class (according to the comparator). Because sort is strictly stable, `-u` deterministically preserves the earliest input line for every key!
- `-c` (check): Do not write sorted lines to `stdout`. Verify that every adjacent pair satisfies `cmp(line[i], line[i+1]) <= 0` (or `< 0` when combined with `-u`!).
  - If sorted: emit nothing to `stdout`/`stderr`, exit `0`.
  - If out of order at 1-based line `L`: write diagnostic mentioning `L` to `stderr`, exit `1`.
- **Line Endings**: Strip trailing `\r\n` or `\n` when reading records; emit each output record terminated by `\n`. Empty input → `0` bytes output, exit `0`.
- **Exit codes**: `0` success/sorted, `1` not sorted (`-c`) or file I/O error, `2` invalid CLI flag or `-k` spec.

### Concrete Example
Input (`-t , -k 2n -k 1r` — sort by field 2 integer ascending, then field 1 string descending; stable on ties):
```text
b,10,first
a,2,only
b,10,second
c,10,third
```
Output:
```text
a,2,only
c,10,third
b,10,first
b,10,second
```
*(Note: `b,10,first` remains strictly before `b,10,second`!)*

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### Bottom-Up Iterative Stable Merge Sort ($O(n \log n)$ worst-case, $O(1)$ call stack!)
```text
FUNCTION merge_sort_stable<T>(items: Array<T>, cmp: (T, T) -> int) -> Array<T>:
    n = len(items)
    IF n <= 1: RETURN items

    src = copy(items)
    dst = allocate_array(n)

    width = 1
    WHILE width < n:
        left = 0
        WHILE left < n:
            mid   = min(left + width, n)
            right = min(left + 2 * width, n)
            merge_runs(src, dst, left, mid, right, cmp)
            left += 2 * width
        swap(src, dst)
        width *= 2

    RETURN src

FUNCTION merge_runs<T>(src, dst, left, mid, right, cmp):
    i = left
    j = mid
    k = left
    WHILE i < mid AND j < right:
        // CRITICAL: <= (NOT <) preserves strict stability!
        IF cmp(src[i], src[j]) <= 0:
            dst[k] = src[i]; i += 1
        ELSE:
            dst[k] = src[j]; j += 1
        k += 1
    WHILE i < mid:
        dst[k] = src[i]; i += 1; k += 1
    WHILE j < right:
        dst[k] = src[j]; j += 1; k += 1
```

### Key Pre-Extraction (Schwartzian Transform)
To avoid re-splitting fields and re-parsing integers $O(n \log n)$ times during comparisons, pre-extract each line's parsed key tuple once in $O(n)$ before sorting:
```text
FOR line_idx, line IN enumerate(lines):
    keys = extract_keys(line, key_specs, sep)
    records[line_idx] = Record{raw_line: line, keys: keys}
sorted = merge_sort_stable(records, compare_records)
```

> **Note for Pure FP PLs**: Standard top-down or natural bottom-up merge sort over linked lists (`merge_pairs`) is naturally $O(n \log n)$, strictly stable (take left head on `<=`), and requires zero mutation.

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `lex_and_reverse` | Basic lexicographic sort, `-r`, `-f`, and empty input | `ExactBytes` |
| `smoke` | `multi_key_numeric` | `-t , -k 2n -k 1r` with negative ints, multi-digit ints (`2` vs `10`) | `ExactBytes` |
| `conformance` | `float_general` | `-g` with `-1e5`, `-0.0`, `0.0`, `3.14`, `Inf`, `-Inf`, `NaN` | `ExactBytes` |
| `conformance` | `strict_stability_and_uniq` | Equal-key rows with distinct sequence payloads + `-u` keeping first occurrence | `ExactBytes` |
| `conformance` | `check_sorted` | `-c` passing (exit `0`), failing (exit `1`, stderr names line), and `-c -u` rejecting duplicates | `ExitAndNonEmptyStderr` / `ExactBytes` |
| `adversarial` | `empty_fields_and_range` | `-t , -k 2,3` with missing/empty trailing columns and CRLF input | `ExactBytes` |
| `adversarial` | `invalid_specs` | `-k 0`, `-k 3,2`, `-n -g`, `-t ""`, `-t "::"`, `-k 1z` → exit `2` | `ExitAndNonEmptyStderr` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_quicksort_killers` | 150,000 rows: organ-pipe (`1..75000..1`) + 50% equal keys with stability tags | Exact sorted + stability verified, `PeakRSS <= M_base + 64 MiB`, timeout `30s` | `DP-01` (kills naive $O(n^2)$ quicksort & unstable sorts) |
| `stress_scaling` | $N = 15{,}000$ vs $10N = 150{,}000$ multi-key rows | `ScalingRatio <= 25.0`, timeout `30s` | `DP-01` ($O(n \log n)$ verification across GC/L3-cache cliffs; kills $O(n^2)$ ~100×) |

---

## 6. Stdlib Reuse Contract (`sortx`)

Export from `sortx` for `#07–#100`:
- `SortStable<T>(items []T, cmp func(a, b T) int)` (bottom-up $O(n \log n)$ stable merge sort)
- `IsSorted<T>(items []T, cmp func(a, b T) int, strict bool) (ok bool, badIndex int)`
