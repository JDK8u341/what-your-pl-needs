# Challenge #35: Myers $O(ND)$ Diff & Atomic Unified Patch Engine (`myers-diff`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#35` / `myers-diff` |
| **Stage** | Stage 4 — Automata, Parsing, Diff, Time & Graph Engines (`#31–#40`) |
| **Host Primitive Tier** | `L1` (`argv`, regular file I/O + same-dir exclusive temp file & rename for `--in-place`) |
| **Harness Mode** | `fs-sandbox` + `cli-stdio` |
| **Primary Breakthrough** | **Eugene Myers' $O(ND)$ shortest-edit-graph search** with line-hash interning and trace backtracking, standard Unified Diff hunk emission (`\ No newline at end of file`), and strict context-verified atomic Unified Patch application |
| **Design Pressures** | `DP-01` (20,000-line low-edit file kills naive $O(N \cdot M)$ 2D LCS DP!), `DP-04` (Atomic `--in-place` patch rollback leaving target byte-untouched on conflict), `DP-12` (Compact offset-mapped diagonal array $V[-D..+D]$) |
| **Contributes Stdlib** | `diffx` — Line-interned Myers $O(ND)$ diff, Unified Diff formatter & atomic Unified Patch applier |
| **Reuses Stdlib** | `#01` (`coreio`), `#02` (`utf8x`), `#05` (`mapx`), `#12` (`clispec`) |

---

## 1. Objective & Real-World Utility

Build `myers-diff`, a real `diff -u` and `patch` developer tool + library (`diffx`) computing minimal edit scripts via **Myers' $O(ND)$ algorithm**, formatting standard Unified Diffs, and applying/reversing patches atomically with strict context verification. `diffx` directly powers `#78` (Git object store & diff) and `#94` (CST formatter/linter `--fix`).

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L1`)**: `argv`, `stdin`/`stdout`/`stderr`, regular file read/write/create-exclusive/rename/remove, `exit`.
- **Honor-System Guideline**: Implement line interning, Myers' $O(ND)$ search, unified hunk grouping, and patch application directly in `diffx`; do not shell out to `/usr/bin/diff`, `/usr/bin/patch`, or `git diff`.

---

## 3. Exact CLI & Wire Contract

### Subcommands
```text
myers-diff diff  [-U N] [--label-a <LA>] [--label-b <LB>] <FILE_A> <FILE_B>
myers-diff patch [-R] --patch <PATCH_FILE> [--in-place <TARGET> | <TARGET>]
```
- Unknown subcommand/flags, `-U` outside `[0..100]`, missing required flags, or passing both `--in-place` and positional `<TARGET>` → exit `2` + non-empty `stderr`.

### Subcommand 1: `myers-diff diff`
- Reads raw lines from `<FILE_A>` and `<FILE_B>` (splitting strictly on `\n` `0x0A`, tracking whether the final line had a trailing `\n` — `\r` bytes inside lines are preserved as part of line content!).
- `-U N`: context lines around edits (default `3`, `0 <= N <= 100`).
- **Identical files**: emit `0` bytes to `stdout` and exit **`0`**.
- **Differing files**: emit standard **Unified Diff** to `stdout` and exit **`1`** (standard POSIX `diff` convention: `0` = identical, `1` = differences found, `2` = missing file / I/O / CLI error!).
- **Exact Unified Diff Format**:
  1. File header:
     ```text
     --- <LABEL_A>\n
     +++ <LABEL_B>\n
     ```
     (default `<LABEL_A>` = exact `<FILE_A>` arg, `<LABEL_B>` = exact `<FILE_B>` arg).
  2. **Hunk grouping**: Group edits with up to `N` leading/trailing unchanged context lines; merge any two hunks whose context windows overlap or touch.
  3. **Hunk range header**:
     ```text
     @@ -<old_range> +<new_range> @@\n
     ```
     where `<range>` is `<start>,<count>` when `count != 1`, and `<start>` (omitting `,1`) when `count == 1`. When `count == 0` (pure insertion or deletion from empty side), `<start>` is the 1-based line immediately preceding the insertion/deletion (`0` if at file start, e.g., `@@ -0,0 +1,3 @@`).
  4. **Hunk body lines**: `' '` + line (context), `'-'` + line (deleted), `'+'` + line (added), each followed by `\n`.
  5. **Missing trailing newline**: If a line in the hunk was the final line of its file AND lacked a trailing `\n`, emit `\ No newline at end of file\n` immediately after that line! (Also if two files have identical text except one lacks the final `\n`, they DIFFER and emit a `-`/`+` pair with `\ No newline at end of file\n` on the side lacking `\n`!)

### Subcommand 2: `myers-diff patch`
- Reads target document (`<TARGET>`, `-` for `stdin`, or `--in-place <TARGET>`) and Unified Diff patch from `--patch <PATCH_FILE>` (`-` for `stdin`).
- Empty patch (0 hunks, empty file): outputs target unchanged, exits `0`.
- `-R` (reverse): swaps `-` ↔ `+` lines, swaps old ↔ new hunk ranges, and swaps `\ No newline at end of file` markers before applying!
- **Strict Hunk Verification**:
  - Parse every `@@ -a[,b] +c[,d] @@` hunk (malformed hunk header or line count mismatch against `b`/`d` → exit `1`!).
  - Locate the hunk at its expected old-file position (new-file position under `-R`). When matching the original, unmodified input, use that range directly; only matchers working on an already-edited buffer adjust it by the cumulative line-count change from earlier hunks. In either case, if exact position fails, search deterministically by increasing distance `1, -1, 2, -2, ..., ±50` lines (never overlapping an earlier applied hunk!).
  - ALL context (`' '`) and delete (`'-'`) lines (plus end-of-file no-newline state when matching EOF) MUST match verbatim; if any hunk fails to match → **reject the entire patch** (exit `1` + diagnostic naming failing hunk number to `stderr`).
- **Strict Atomicity (`DP-04`)**:
  - Apply and validate ALL hunks in memory BEFORE touching disk or writing `stdout`.
  - On ANY failure: emit `0` bytes to `stdout`, exit `1`, and in `--in-place` mode leave `<TARGET>` on disk **100% byte-for-byte untouched**!
  - If `--patch` and `--in-place` refer to the same file path, reject cleanly with exit `1` without truncating `<TARGET>`!
  - On success with `--in-place`: write patched bytes to an exclusive temp file in `<TARGET>`'s directory, close it, and rename over `<TARGET>` (emit `0` bytes to `stdout`, exit `0`).

### Exit Codes
- `diff`: `0` = identical, `1` = differences emitted, `2` = CLI or file I/O error.
- `patch`: `0` = patch applied cleanly, `1` = malformed/conflicting patch or file error (atomically rolled back), `2` = CLI usage error.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### Line-Interned Myers $O(ND)$ Shortest Edit Script (`DP-01`, `DP-12`)
```text
// Intern each unique line string -> u32 ID using #05 mapx so line equality is O(1) integer compare!
FUNCTION myers_ses(a: Array<u32>, b: Array<u32>) -> List<EditOp>:
    n = len(a); m = len(b)
    // Trim common prefix & suffix in O(n+m) first (huge real-world speedup!)
    prefix = 0
    WHILE prefix < n AND prefix < m AND a[prefix] == b[prefix]: prefix += 1
    suffix = 0
    WHILE suffix < (n - prefix) AND suffix < (m - prefix) AND a[n - 1 - suffix] == b[m - 1 - suffix]:
        suffix += 1

    A = a[prefix .. n - suffix]; N = len(A)
    B = b[prefix .. m - suffix]; M = len(B)
    max_d = N + M
    IF max_d == 0: RETURN [Equal for all lines]

    // Offset-mapped V array: diagonal k in [-d..+d] stored at index (k + max_d)
    // Only store snapshot slices V[-d..+d] (size 2*d+1) per step d -> O(D^2) memory, tiny for low-edit 20k files!
    v_cur = array_of_int(2 * max_d + 1, 0)
    trace = []    // trace[d] = copy of v_cur[max_d - d .. max_d + d + 1]

    found_d = -1
    FOR d FROM 0 TO max_d:
        // Save slice of length 2*d + 1 for backtracking
        append(trace, copy(v_cur[max_d - d .. max_d + d + 1]))
        FOR k FROM -d TO d STEP 2:
            idx = k + max_d
            // Choose move down (insert from B) vs right (delete from A)
            IF k == -d OR (k != d AND v_cur[idx - 1] < v_cur[idx + 1]):
                x = v_cur[idx + 1]       // down from k+1
            ELSE:
                x = v_cur[idx - 1] + 1   // right from k-1
            y = x - k
            // Follow diagonal snake of matching lines
            WHILE x < N AND y < M AND A[x] == B[y]:
                x += 1; y += 1
            v_cur[idx] = x
            IF x >= N AND y >= M:
                found_d = d; BREAK
        IF found_d >= 0: BREAK

    // Backtrack from (N, M) through trace[found_d .. 1] to reconstruct exact minimal EditOps!
    edits = backtrack_trace(trace, found_d, N, M)
    RETURN wrap_with_prefix_and_suffix(prefix, edits, suffix)
```

> **Why this beats 2D LCS**: On two 20,000-line files with 40 edits ($D \le 80$), `trace` stores only $\sum_{d=0}^{80}(2d+1) \approx 6{,}500$ integers (~50 KB!) instead of a $20{,}000 \times 20{,}000$ table (1.6 GB!).

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `identical_and_basic_diff` | Identical files (`0` bytes, exit `0`) + basic insert/delete/modify unified diff (exit `1`) + `patch` round-trip (exit `0`) | `ExactBytes` |
| `conformance` | `context_merge_and_u0` | Multi-hunk file with `-U 3` merging close edits & keeping distant edits separate, plus `-U 0` zero-context diff + round-trip `patch` | `ExactBytes` |
| `conformance` | `multihunk_input_coordinates` | A leading insertion must not shift a later replacement onto an identical neighboring line | `ExactBytes` |
| `conformance` | `no_trailing_newline` | Missing trailing `\n` on A only, B only, and both (`\ No newline at end of file` exact placement) + forward & `-R` reverse `patch` round-trip | `ExactBytes` |
| `conformance` | `empty_and_offset_patch` | Empty-to-nonempty (`@@ -0,0 +1,3 @@`), nonempty-to-empty (`@@ -1,3 +0,0 @@`), and shifted-offset patch (+5 lines) + `-R` reverse patch | `ExactBytes` |
| `adversarial` | `atomic_conflict_rollback` | 2-hunk patch where hunk 1 matches and hunk 2 conflicts under `--in-place target.txt` → exit `1`, `stdout` empty, `target.txt` byte-for-byte unchanged! | `AllOf` (`ExitAndNonEmptyStderr` + `CustomFunc` file-unchanged) |
| `adversarial` | `malformed_patch_same_file` | Malformed hunk header, line-count mismatch, same-file `--patch f --in-place f` (no truncation!), missing file → exit `1`/`2` | `AllOf` (`ExitAndNonEmptyStderr` + `CustomFunc`) |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_20k_low_edits` | Two 20,000-line files differing by 40 scattered edits → `diff` (verifying minimal edit count $\le 80$ & exact hunk structure), then `patch` == `B` AND `patch -R` == `A` (exact SHA-256!) | Exact SHA-256 round-trip both ways, `PeakRSS <= M_base + 32 MiB`, timeout `15s` | `DP-01`, `DP-12` (kills $O(N \cdot M)$ 2D LCS OOM!) |
| `stress_scaling_diff` | $N = 2{,}000$ vs $10N = 20{,}000$ lines with 20 scattered edits | Exact output SHA-256, `ScalingRatio <= 25.0`, `PeakRSS <= M_base + 32 MiB`, timeout `30s` | `DP-01` |

---

## 6. Stdlib Reuse Contract (`diffx`)

Export from `diffx` for `#36–#100`:
- `DiffLines(a, b) -> List<EditOp>` (line-interned Myers $O(ND)$)
- `FormatUnified(labelA, labelB, a, b, contextN) -> String`
- `ParseUnifiedPatch(bytes) -> Result<Patch, Error>` & `ApplyPatch(target, patch, reverse) -> Result<Bytes, Error>` (reused in `#78 git`, `#94 linter --fix`)
