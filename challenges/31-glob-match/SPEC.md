# Challenge #31: Linear-Time Glob & `.gitignore` Matcher (`glob-match`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#31` / `glob-match` |
| **Stage** | Stage 4 — Automata, Parsing, Diff, Time & Graph Engines (`#31–#40`) |
| **Host Primitive Tier** | `L1` (`argv`, regular file I/O, stdio — pure lexical path matching, NEVER touches disk!) |
| **Harness Mode** | `cli-stdio` + `fs-sandbox` |
| **Primary Breakthrough** | Non-backtracking linear-time wildcard matching (`*`, `?`, `[...]`, `**`) and ordered `.gitignore` rule-override/negation precedence with parent-directory pruning |
| **Design Pressures** | `DP-01` (Exponential $O(2^n)$ backtracking killer patterns `*a*a*...*b` and `**/a/**/a/.../b`) |
| **Contributes Stdlib** | `globx` — Linear-time glob matcher & Git `.gitignore` rule engine |
| **Reuses Stdlib** | `#02` (`utf8x`), `#07` (`pathurl`), `#12` (`clispec`) |

---

## 1. Objective & Real-World Utility

Build `glob-match`, a reusable path-matching library (`globx`) and CLI implementing linear-time glob matching (`*`, `?`, `[a-z]`, `[!a-z]`, `\`, `**`) and full **Git `.gitignore`** rule semantics (`#` comments, `!` negation, `/` anchoring, trailing `/` dir-only markers, and parent-ignored non-re-inclusion). `globx` is directly reused by `#41` (`fswalk`), `#43` (`minibuild`), `#44` (`minish`), `#46` (`tarbackup`), and `#48` (`bench-tap`).

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L1`)**: `argv`, `stdin`/`stdout`/`stderr`, regular file read (for `--rules` and candidate path lists), `exit`. Do NOT inspect the OS filesystem to test candidate paths.
- **Honor-System Guideline**: Implement the segment matcher, `**` DP/two-pointer engine, and `.gitignore` rule evaluator directly in `globx` rather than calling host `path.Match`, `filepath.Match`, `fnmatch`, or regex libraries.

---

## 3. Exact CLI & Wire Contract

### Subcommands
```text
glob-match match     --pattern <PAT> [FILE]
glob-match gitignore --rules <RULES_FILE> [FILE]
```
- `[FILE]`: Optional candidate path list file (`-` or omitted reads `stdin`), one POSIX `/` path per line (strip `\r\n`/`\n`; skip empty lines).
- Unknown subcommand/flags, missing required flags, or invalid glob pattern syntax → exit `2` + non-empty `stderr`.

### Subcommand 1: `glob-match match --pattern <PAT> [FILE]`
- **Glob Syntax** (operates on POSIX `/` paths and Unicode scalar values via `#02` `utf8x`):
  - `*`: matches 0 or more non-`/` characters within a single segment.
  - `?`: matches exactly 1 non-`/` Unicode scalar value.
  - `[abc]`, `[a-z]`, `[!a-z]` or `[^a-z]`: character class matching 1 non-`/` Unicode scalar value (`]` immediately after `[` or `[!`/`[^` is literal; `\` inside class escapes the next char; unclosed `[` or reversed range `[z-a]` → invalid pattern, exit `2`).
  - `\c`: escapes the next character literally (`\*`, `\?`, `\[`, `\\`; trailing lone `\` → invalid pattern, exit `2`).
  - `**`: recursive directory wildcard ONLY when it forms a full path segment:
    - `**/foo` matches `foo`, `a/foo`, `a/b/foo` (0+ leading segments).
    - `foo/**` matches `foo/a`, `foo/a/b` (1+ nested entries under `foo`; does NOT match bare `foo`).
    - `a/**/b` matches `a/b`, `a/x/b`, `a/x/y/b` (0+ intermediate segments).
    - Standalone `**` matches every non-empty path.
    - Consecutive `**/**` collapses to `**`.
    - `**` embedded inside a segment (like `a**b`) behaves as single-segment `*` (matches 0+ non-`/` chars).
- **Output (`stdout`, exit `0`)**: Prints each matching candidate path verbatim + `\n` in exact input order.

### Subcommand 2: `glob-match gitignore --rules <RULES_FILE> [FILE]`
- Reads `.gitignore` lines from `<RULES_FILE>` (unreadable file → exit `1`; invalid syntax in a rule → exit `2`).
- Candidate paths from `FILE`/`stdin`: a trailing `/` marks a **directory** (e.g., `build/` is a directory, `build/app.o` is a file inside directory `build/`). Leading `./` on candidate paths is normalized off for matching while preserving the original input string in output!
- **Exact Git `.gitignore` Rule Semantics**:
  1. Blank lines and unescaped `#...` comment lines are ignored (`\#` starts a literal `#` pattern).
  2. Unescaped trailing ASCII spaces (`' '`) are stripped (`\ ` preserves a trailing space).
  3. Leading `!` marks a **negation (re-include)** rule (`\!` starts a literal `!` pattern).
  4. Trailing `/` marks **dir-only** (`dir_only = true`, then strip trailing `/`).
  5. **Anchoring**: If the remaining pattern contains `/` anywhere (leading `/foo` or internal `a/b`), it is **anchored** to the repository root (strip any leading `/`); otherwise (no `/`), it is **unanchored** and matches any single segment at any depth (equivalent to `**/<pat>`).
  6. **Parent-Directory-Ignored Invariant (CRITICAL!)**:
     - For candidate path `a/b/c` (or `a/b/c/`), evaluate every ancestor directory prefix in order: `a/` → `a/b/` → `a/b/c`.
     - If ANY ancestor directory prefix evaluates to `IGNORED` after running all rules, the descendant is **immediately `IGNORED`** regardless of any `!a/b/c` negation rule!
     - Example: `dir/` + `!dir/keep.txt` → `dir/` is `IGNORED`, so `dir/keep.txt` is **`IGNORED`**!
     - Example: `dir/*` + `!dir/keep.txt` → `dir/` is `KEPT`, then `dir/keep.txt` matches `dir/*` then `!dir/keep.txt` → **`KEPT`**!
  7. When evaluating a single path/prefix against the rule list, test all applicable rules in order (skipping `dir_only` rules when testing a non-directory file); the **last matching rule wins** (`negated` → `KEPT`, non-negated → `IGNORED`). Default if no rule matches → `KEPT`.
- **Output (`stdout`, exit `0`)**: One line per non-empty candidate in input order:
  ```text
  <IGNORED|KEPT>\t<original_candidate_path>\n
  ```

### Exit Codes
- `0`: Success.
- `1`: File open/read error.
- `2`: Invalid CLI flags or invalid glob pattern syntax (`[z-a]`, unclosed `[`, trailing `\`).

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### Linear-Time Single-Segment Wildcard Matcher (`DP-01` Anti-Backtracking!)
```text
// Matches compiled segment tokens (Literal(r) | AnyChar | CharClass(set) | Star)
// against Unicode scalar array `seg` in strict O(|pat| * |seg|) worst-case, O(|pat| + |seg|) typical!
FUNCTION match_segment(tokens: List<Token>, seg: List<Rune>) -> bool:
    pi = 0; si = 0
    star_p = -1; star_s = -1

    WHILE si < len(seg):
        IF pi < len(tokens) AND tokens[pi] == Star:
            star_p = pi
            star_s = si
            pi += 1                        // try matching 0 chars first
        ELSE IF pi < len(tokens) AND match_one_rune(tokens[pi], seg[si]):
            pi += 1
            si += 1
        ELSE IF star_p >= 0:
            // Backtrack ONLY to the most recent Star and consume 1 more char!
            // Never revisits earlier Stars -> guaranteed linear/quadratic-bounded, NEVER exponential!
            star_s += 1
            si = star_s
            pi = star_p + 1
        ELSE:
            RETURN false

    WHILE pi < len(tokens) AND tokens[pi] == Star:
        pi += 1
    RETURN pi == len(tokens)
```

### Linear-Time Multi-Segment `**` Matcher (DP Row)
```text
// pat_segs: list of PatSegment (DoubleStar | SingleSeg(tokens))
// path_segs: list of non-empty path segments
FUNCTION match_path_segments(pat_segs, path_segs) -> bool:
    m = len(pat_segs); n = len(path_segs)
    // dp[j] = whether pat_segs[0..i] matches path_segs[0..j]
    dp = array_of_bool(n + 1, false)
    dp[0] = true

    FOR i FROM 0 TO m - 1:
        next = array_of_bool(n + 1, false)
        IF pat_segs[i] is DoubleStar:
            // '**' matches 0 or more segments
            seen_true = false
            FOR j FROM 0 TO n:
                IF dp[j]: seen_true = true
                next[j] = seen_true
        ELSE:
            FOR j FROM 0 TO n - 1:
                IF dp[j] AND match_segment(pat_segs[i].tokens, path_segs[j]):
                    next[j + 1] = true
        dp = next

    RETURN dp[n]
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `basic_wildcards` | `*`, `?` (incl. 4-byte emoji scalar `🚀`), `[a-z]`, `[!0-9]`, `\*`, `**` (`**/a`, `a/**`, `a/**/b`) | `ExactBytes` |
| `conformance` | `gitignore_anchoring_and_dir` | Unanchored `*.log`, anchored `/root.txt`, internal `doc/frotz`, dir-only `build/`, escaped `\#keep`, `\!bang`, trailing `\ ` | `ExactBytes` |
| `conformance` | `gitignore_parent_ignored_rule` | Side-by-side verification of `dir/` + `!dir/keep.txt` (`IGNORED`) vs `dir/*` + `!dir/keep.txt` (`KEPT`) + multi-level override chain | `ExactBytes` |
| `conformance` | `unicode_and_charclasses` | UTF-8 filenames (`中文/测试.go`), literal `]` in `[]a]`, negated `[^a-c]`, escaped `\[` | `ExactBytes` |
| `adversarial` | `bad_patterns_and_cli` | Unclosed `[abc`, reversed `[z-a]`, trailing `\`, missing `--pattern`/`--rules` → exit `2`; missing file → exit `1` | `ExitAndNonEmptyStderr` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_pathological_wildcards` | 10 adversarial multi-`*` (`*a*a*a*a*a*a*a*a*a*a*a*a*b` vs 80 `'a'`s) & multi-`**` (`**/a/**/a/.../b` vs 30 `a/` segments + `c`) | Exact output (`0` matches + 1 control match), `PeakRSS <= M_base + 24 MiB`, timeout `10s` | `DP-01` (kills recursive $O(2^n)$ glob matchers) |
| `stress_scaling_gitignore` | 50 `.gitignore` rules evaluated against $N = 2{,}000$ vs $10N = 20{,}000$ candidate paths | Exact SHA-256 of output, `ScalingRatio <= 25.0`, `PeakRSS <= M_base + 32 MiB`, timeout `30s` | `DP-01` |

---

## 6. Stdlib Reuse Contract (`globx`)

Export from `globx` for `#32–#100`:
- `CompileGlob(pattern) -> Result<Glob, Error>` & `Glob.Match(posixPath) -> bool`
- `CompileGitignore(lines) -> Result<IgnoreSet, Error>` & `IgnoreSet.IsIgnored(posixPath, isDir) -> bool` (reused in `#41 fswalk`, `#43 minibuild`, `#44 minish`, `#46 tarbackup`, `#48 bench-tap`)
