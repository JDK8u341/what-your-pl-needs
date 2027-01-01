# Challenge #10: TAP v14 Test Protocol Parser, Aggregator & Assertion Base (`tap-check`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#10` / `tap-check` |
| **Stage** | Stage 1 — Bootstrap, UTF-8 Text & Core CLI Foundations (`#01–#10`) |
| **Host Primitive Tier** | `L1` (`argv`, regular file I/O — NO subprocess spawning yet!) |
| **Harness Mode** | `cli-stdio` + `fs-sandbox` |
| **Primary Breakthrough** | First multi-module package architecture (≥3 internal modules), indentation-driven hierarchical streaming parser (nested subtests + YAML diagnostic blocks), and self-hosted TAP v14 assertion emitter library |
| **Design Pressures** | `DP-04` (Protocol error recovery & structured verdict reporting), `DP-15` (First multi-module package organization) |
| **Contributes Stdlib** | `tapx` — TAP v14 parser/aggregator AND reusable in-language assertion emitter (`Plan`, `Ok`, `NotOk`, `Skip`, `Todo`, `Subtest`) for self-testing `#11–#100` |
| **Reuses Stdlib** | `#01` (`coreio`), `#02` (`utf8x`), `#05` (`mapx`) |

---

## 1. Objective & Real-World Utility

Build `tap-check`, the Stage 1 capstone (`Progress = 10`) that gives the language its own native testing protocol foundation:
1. A reusable stdlib package `tapx` containing BOTH a **TAP Version 14 emitter** (for writing clean internal unit tests for `#11–#100`) AND a **TAP v14 parser/aggregator** (later reused by `#48 bench-tap` for multi-process CI test orchestration!).
2. A black-box CLI `tap-check` that parses one or more TAP v14 streams (including recursive 4-space indented subtests, 2-space indented YAML diagnostics, `# SKIP`/`# TODO` directives, and `Bail out!`), validates plan counts and sequence integrity, and emits a deterministic verdict report.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L1`)**: `argv`, `stdin`/`stdout`/`stderr`, regular file read, `exit`. (No subprocess spawning — subprocess execution unlocks in Stage 5 `#43`/`#48`.)
- **Honor-System Guideline**: Implement the TAP v14 lexer, hierarchical subtest parser, and JSON/summary serializer yourself without external TAP/YAML/JSON libraries.

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
tap-check [--format summary|json] [FILE...]
```
- `--format`: `summary` (default) or `json`. Unknown format or unknown flag → exit `2`.
- `FILE...`: Zero files (or `-`) reads `stdin`; multiple files are parsed independently (each file has its own independent plan/numbering state) and aggregated into one combined verdict. Missing/unreadable file → print diagnostic to `stderr`, exit `1`.

### Exact TAP Version 14 Grammar & Counting Rules
Each input stream (lines stripped of `\r\n` or `\n`) is parsed at nesting depth `d >= 0` (indentation prefix = `4 * d` ASCII spaces):

1. **Version header** (optional, valid only as first non-empty line at depth `0`):
   - `TAP version 14` or `TAP version 13` accepted.
   - Any other `TAP version <X>` → protocol error (`plan_ok = false`).
2. **Plan line**: `1..N` (optionally followed by `# SKIP [reason]` when `N == 0`, e.g., `1..0 # SKIP disabled`).
   - Valid either BEFORE all test points OR AFTER all test points at that depth `d`.
   - Duplicate plan at the same depth, negative `N`, or plan appearing in the middle of test points → `plan_ok = false`.
   - Missing plan at end of a stream/subtest (unless `bailed_out`) → `plan_ok = false`.
   - Count mismatch (`planned_N != actual_points_at_depth_d`) → `plan_ok = false`.
3. **Test point** at depth `d`:
   - Starts with `ok` or `not ok` (followed by end-of-line or space).
   - Optional test number `NUM` (positive integer immediately after `ok`/`not ok`): if present, MUST equal `expected_num` (`last_num + 1`, starting at `1`); out-of-sequence `NUM` sets `plan_ok = false`. If omitted, auto-assigns `expected_num`.
   - Optional description (`- ...` or text) and optional **directive** after an unescaped `#` (case-insensitive):
     - `# SKIP` (or `# skip ...`): test point counted as **`skipped`** (does NOT fail suite, whether `ok` or `not ok`).
     - `# TODO` (or `# todo ...`):
       - `not ok ... # TODO`: counted as **`todo_fail`** (**expected failure — does NOT fail the suite!**).
       - `ok ... # TODO`: counted as **`todo_pass`** (unexpected bonus pass — still PASS!).
     - No directive: `ok` → **`passed`**; `not ok` → **`failed`** (fails suite!).
4. **2-space indented YAML diagnostic block** (at indentation `4*d + 2` spaces):
   - Opens with `<indent>  ---` immediately following a test point, consumes all lines indented by at least `4*d + 2` spaces until closing `<indent>  ...`.
   - Unclosed YAML block (EOF or dedent before `...`) → protocol error (`plan_ok = false`).
5. **4-space indented Nested Subtests** (at indentation `4*(d+1)` spaces):
   - Begins when a line at depth `d` has 4 extra leading spaces (optionally preceded by `# Subtest: <name>` at depth `d` or `d+1`).
   - Parsed recursively as a full TAP child document at depth `d+1` (supporting arbitrary nesting depth, its own `1..M` plan, its own YAML diagnostics, and its own nested subtests!).
   - Each entered subtest block increments **`subtests`** by `1`.
   - **No double-counting rule**: `total`, `passed`, `failed`, `skipped`, `todo_fail`, `todo_pass` aggregate **top-level (depth `0`) test points only** (because in TAP v14 every subtest is summarized by its immediately following parent test point!). However, if ANY nested subtest fails its own plan/sequence/YAML validation, it propagates `plan_ok = false` up to the suite!
6. **Bail out!**: Line starting with `Bail out!` at any depth immediately halts parsing of that file, sets `bailed_out = true`, and causes `status = FAIL` (exit `1`).
7. **Comments & Blank Lines**: Lines starting with `#` (outside YAML blocks) and blank lines are ignored.

### Exact Output Format (`stdout`)
- **`--format summary`** (11 fixed-order `key=value\n` lines):
  ```text
  files=<F>
  total=<T>
  passed=<P>
  failed=<X>
  skipped=<S>
  todo_fail=<TF>
  todo_pass=<TP>
  subtests=<ST>
  plan_ok=<true|false>
  bailed_out=<true|false>
  status=<PASS|FAIL>
  ```
- **`--format json`**: Valid JSON object containing the exact same 11 keys (integers for numeric fields, booleans for `plan_ok`/`bailed_out`, string `"PASS"`/`"FAIL"` for `status`) followed by `\n`.
- **Verdict Rule**:
  `status = PASS` iff `failed == 0 AND plan_ok == true AND bailed_out == false` (and `files >= 1` with no file I/O errors). Otherwise `status = FAIL`.

### Exit Codes
- `0`: `status == PASS`.
- `1`: `status == FAIL` or file open/read error.
- `2`: Invalid CLI flag/format.

### Concrete Example
Input:
```tap
TAP version 14
1..3
ok 1 - arithmetic
    # Subtest: parser
    1..2
    ok 1 - lex
    ok 2 - ast
ok 2 - parser
not ok 3 - edge case # TODO fix later
  ---
  severity: low
  ...
```
`--format summary` output (exit `0`):
```text
files=1
total=3
passed=2
failed=0
skipped=0
todo_fail=1
todo_pass=0
subtests=1
plan_ok=true
bailed_out=false
status=PASS
```

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### Indentation-Stack Hierarchical TAP v14 Parser
```text
STRUCT ScopeFrame:
    depth:        int
    planned:      Option<int>
    plan_at_end:  bool
    seen_points:  int
    in_yaml:      bool
    valid:        bool = true

FUNCTION parse_tap_stream(lines, agg) -> StreamResult:
    stack = [ScopeFrame{depth: 0}]

    FOR raw_line IN lines:
        line = strip_crlf(raw_line)
        IF trim_spaces(line) == "": CONTINUE

        // Check Bail out! at any indentation
        IF starts_with(trim_leading_spaces(line), "Bail out!"):
            agg.bailed_out = true
            RETURN

        // Check active YAML diagnostic block on top frame
        top = peek(stack)
        yaml_prefix = repeat(" ", top.depth * 4 + 2)
        IF top.in_yaml:
            IF line == yaml_prefix + "...":
                top.in_yaml = false
                CONTINUE
            IF starts_with(line, yaml_prefix):
                CONTINUE
            ELSE:
                top.valid = false       // dedented before closing '...'!
                top.in_yaml = false
                // fall through to re-process current line

        // Measure 4-space indentation depth
        indent_spaces = count_leading_spaces(line)

        // Check YAML block opener (4*d + 2 spaces + "---")
        IF indent_spaces == top.depth * 4 + 2 AND line[indent_spaces..] == "---":
            IF top.seen_points == 0: top.valid = false
            top.in_yaml = true
            CONTINUE

        // Compute target depth (must be multiple of 4)
        target_depth = indent_spaces / 4

        // Dedent: close & validate finished child subtest scopes
        WHILE top.depth > target_depth:
            finished = pop(stack)
            IF NOT finalize_frame(finished):
                agg.plan_ok = false
            top = peek(stack)

        // Indent: open new child subtest scope
        IF target_depth == top.depth + 1:
            agg.subtests += 1
            push(stack, ScopeFrame{depth: target_depth})
            top = peek(stack)

        content = line[top.depth * 4 ..]
        classify_and_apply(content, top, agg)

    // EOF: unwind all open frames
    WHILE len(stack) > 0:
        f = pop(stack)
        IF f.in_yaml OR NOT finalize_frame(f):
            agg.plan_ok = false

FUNCTION finalize_frame(f: ScopeFrame) -> bool:
    RETURN f.valid AND f.planned.is_some() AND f.planned.unwrap() == f.seen_points
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `basic_pass_and_json` | Simple passing TAP v14 stream in both `--format summary` and `--format json` | `ExactBytes` / `CanonicalJSON` |
| `smoke` | `failure_exit_one` | Stream with `not ok 2` → `failed=1`, `status=FAIL`, exit `1` | `ExactBytes` |
| `conformance` | `skip_todo_directives` | `1..0 # SKIP`, `ok # SKIP`, `not ok # TODO` (PASS), `ok # TODO` (`todo_pass=1`, PASS), trailing plan | `ExactBytes` |
| `conformance` | `nested_subtests_3_levels` | 3-level nested 4-space subtests + 2-space YAML blocks (`---`..`...`) | `ExactBytes` |
| `conformance` | `multi_file_aggregate` | 3 TAP files aggregated (`files=3`), verifying independent per-file numbering & combined totals | `ExactBytes` |
| `adversarial` | `plan_mismatch_and_seq` | Missing plan, `1..5` with 3 points, duplicate plans, out-of-order `ok 5` after `ok 1`, child subtest plan mismatch → `plan_ok=false`, exit `1` | `ExactBytes` |
| `adversarial` | `bailout_and_bad_yaml` | `Bail out! db crashed` (`bailed_out=true`, exit `1`), unclosed YAML `---`, unsupported `TAP version 99` → exit `1`; bad `--format` → exit `2` | `ExactBytes` / `ExitAndNonEmptyStderr` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_100k_points` | 100,000 TAP test points + 2,000 nested subtests (`N=10k` vs `10N=100k`) | Exact summary counts, `PeakRSS <= M_base + 24 MiB`, `ScalingRatio <= 15.0`, timeout `30s` | `DP-04`, `DP-06` (streaming parser, zero DOM bloat) |

---

## 6. Stdlib Reuse Contract (`tapx`)

Export from `tapx` for `#11–#100`:
- `Parser` / `ParseStream` / `Summary` (directly reused by `#48 bench-tap`!)
- `Emitter` (`Version14`, `Plan`, `Ok`, `NotOk`, `Skip`, `Todo`, `DiagYAML`, `Subtest`) — enables clean, zero-dependency self-testing of all stdlib modules in `#11–#100`!
