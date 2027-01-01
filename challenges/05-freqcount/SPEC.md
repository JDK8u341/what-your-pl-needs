# Challenge #05: High-Cardinality Hash Frequency Aggregator & Top-K (`freqcount`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#05` / `freqcount` |
| **Stage** | Stage 1 — Bootstrap, UTF-8 Text & Core CLI Foundations (`#01–#10`) |
| **Host Primitive Tier** | `L1` (`argv`, regular file I/O) |
| **Harness Mode** | `cli-stdio` + `fs-sandbox` |
| **Primary Breakthrough** | Associative container (open-addressing hash map or balanced tree map), custom string hashing & equality, dynamic growable arrays, and deterministic ordering over unordered maps |
| **Design Pressures** | `DP-01` ($O(n^2)$ linear-scan maps / weak hash collisions), `DP-12` (High-cardinality 100k-key memory efficiency) |
| **Contributes Stdlib** | `mapx` — Clean-room open-addressing hash map (with resizing & deterministic key iteration) |
| **Reuses Stdlib** | `#01` (`coreio`), `#02` (`utf8x`) |

---

## 1. Objective & Real-World Utility

Build `freqcount`, a fast log and text frequency profiler that replaces slow shell pipelines (`sort | uniq -c | sort -rn | head -n K`). It extracts a configurable field from each input line, aggregates exact frequencies across hundreds of thousands of unique keys, and outputs a strictly deterministic Top-K frequency table.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L1`)**: `argv`, `stdin`/`stdout`/`stderr`, regular file read, `exit`.
- **Honor-System Guideline**: Build a clean-room associative container (`mapx`, e.g., open-addressing hash table with load-factor resizing) if your language is systems/stack-oriented or if you want a portable reusable hash-table benchmark; languages with native map primitives may use them per `ARCHITECTURE.md` §2.3 Rule 10, while implementing the field extraction, hashing/normalization, and deterministic Top-K ordering in clean-room code.

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
freqcount [-d DELIM] [-f FIELD] [-i] [--top K] [--min-count M] [FILE]
```
- `FILE`: Optional single input file path (or `-` / omitted for `stdin`). More than one file argument → exit `2`.
- `-d DELIM`: Exact delimiter string (non-empty) used to split each line into 1-based fields. If `-d` is given without `-f`, defaults to `-f 1`.
- `-f FIELD`: 1-based positive integer field index (`>= 1`).
  - When `-f` is given **without** `-d`: split on runs of ASCII whitespace (`' '` `0x20` and `'\t'` `0x09`), trimming leading/trailing spaces/tabs (same behavior as `awk`).
  - When `-f` is given **with** `-d DELIM`: exact substring split on `DELIM` (preserving empty fields, e.g., `"a,,c"` with `-d ,` has fields `1="a"`, `2=""`, `3="c"`).
  - If a line has **fewer than `FIELD` fields**, silently **skip that line**.
  - When neither `-d` nor `-f` is given: the entire line (minus trailing `\r\n` or `\n`) is the key.
- `-i`: ASCII case-folding (`'A'..'Z'` → `'a'..'z'`) on the extracted key before counting. Non-ASCII UTF-8 bytes are left untouched.
- `--min-count M`: Positive integer (`>= 1`, default `1`). Exclude keys with `count < M`.
- `--top K`: Non-negative integer (`>= 0`). Output at most the first `K` entries after sorting (`--top 0` outputs 0 bytes).
- Unknown flags or invalid numeric arguments (`-f 0`, `--min-count 0`, `--top -1`, `-d ""`) → exit `2` + non-empty `stderr`.

### Exact Output Format (`stdout`)
One line per surviving key, terminated with `\n`:
```text
<count>\t<key>\n
```
**Deterministic Ordering Invariant** (crucial — hash iteration order MUST NEVER leak!):
1. Primary key: `count` **descending** (largest first).
2. Tie-breaker: `key` **ascending** by raw unsigned byte (UTF-8 codepoint) lexicographical order.

Empty input (or all lines skipped / filtered out) → `0` bytes to `stdout`, exit `0`.

### Exit Codes
- `0`: Success.
- `1`: File open/read error.
- `2`: CLI usage error.

### Concrete Example
Input (`-d , -f 2 -i --top 3`):
```text
1,Error,a
2,warn,b
3,ERROR,c
4,info,d
5,WARN,e
6,debug,f
```
Output:
```text
2	error
2	warn
1	debug
```
*(Notice `"error"` precedes `"warn"` on count 2, and `"debug"` precedes `"info"` on count 1!)*

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### Open-Addressing Hash Table with Linear/Robin-Hood Probing (`mapx`)
```text
CONST INIT_CAP = 16
CONST MAX_LOAD = 0.70

FUNCTION fnv1a_64_mixed(bytes: Bytes) -> u64:
    h = 0xcbf29ce484222325
    FOR b IN bytes:
        h = (h XOR b) * 0x100000001b3   // mod 2^64
    // Final avalanche mix to defeat prefix-similar sequential keys
    h = h XOR (h >> 33)
    h = h * 0xff51afd7ed558ccd          // mod 2^64
    h = h XOR (h >> 33)
    RETURN h

STRUCT Slot:
    occupied: bool
    hash:     u64
    key:      Bytes
    value:    u64

FUNCTION map_increment(m: HashMap, key: Bytes):
    IF (m.len + 1) * 10 > m.cap * 7:
        map_resize(m, m.cap * 2)
    h = fnv1a_64_mixed(key)
    mask = m.cap - 1
    idx = h AND mask
    LOOP:
        slot = m.slots[idx]
        IF NOT slot.occupied:
            m.slots[idx] = Slot{true, h, copy(key), 1}
            m.len += 1
            RETURN
        IF slot.hash == h AND slot.key == key:
            slot.value += 1
            RETURN
        idx = (idx + 1) AND mask
```

### Deterministic Output & Top-K
```text
entries = []
FOR slot IN m.slots:
    IF slot.occupied AND slot.value >= min_count:
        append(entries, (slot.key, slot.value))

// Sort by (count DESC, key_bytes ASC)
sort_entries(entries, cmp = (a, b) =>
    IF a.value != b.value: RETURN b.value - a.value
    RETURN compare_bytes_lex(a.key, b.key)
)

limit = if has_top then min(top_k, len(entries)) else len(entries)
FOR i FROM 0 TO limit - 1:
    writer.write(format_uint(entries[i].value) + "\t" + entries[i].key + "\n")
```

> **Note for Pure FP PLs**: Use a persistent HAMT or balanced BST (`Data.Map` / red-black tree) accumulating counts via strict `foldl'`.

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `basic_lines` | Whole-line frequency count with CRLF/LF normalization | `ExactBytes` |
| `smoke` | `tie_break_order` | 20 keys with identical counts verifying strict ascending byte tie-break | `ExactBytes` |
| `conformance` | `delim_and_field` | `-d , -f 2` including empty fields (`a,,b`) and short lines skipped | `ExactBytes` |
| `conformance` | `whitespace_field` | `-f 2` without `-d` (collapses multiple spaces & tabs, leading whitespace) | `ExactBytes` |
| `conformance` | `case_top_min` | `-i --min-count 2 --top 3` + UTF-8 keys untouched by ASCII folding | `ExactBytes` |
| `adversarial` | `empty_and_zero_top` | Empty input & `--top 0` → `0` bytes, exit `0` | `ExactBytes` |
| `adversarial` | `missing_file_and_cli` | Missing file → exit `1`; `-f 0`, `--min-count 0`, `-d ""` → exit `2` | `ExitAndNonEmptyStderr` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_100k_keys` | 400,000 lines with 100,000 unique keys + 50,000 prefix-similar adversarial keys (`user_000001`..), `--top 50` | Exact Top-50 match, `PeakRSS <= M_base + 64 MiB`, timeout `30s` | `DP-01` & `DP-12` (kills linear-scan maps & poor hash clustering) |
| `stress_scaling` | $N = 10{,}000$ unique keys vs $10N = 100{,}000$ unique keys | `ScalingRatio <= 18.0`, timeout `30s` | `DP-01` (verifies $O(n \log n)$ / $O(n)$ scaling) |

---

## 6. Stdlib Reuse Contract (`mapx`)

Export from `mapx` for `#06–#100`:
- `Map<K, V>` (`Get`, `Put`, `Delete`, `Has`, `Len`, `Entries`) with avalanche-mixed hashing
- `HashBytes64(bytes)` (reusable 64-bit string/byte hash)
