# Challenge #32: Linear-Time Thompson NFA / PikeVM Regex Engine (`thompson-re`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#32` / `thompson-re` |
| **Stage** | Stage 4 — Automata, Parsing, Diff, Time & Graph Engines (`#31–#40`) |
| **Host Primitive Tier** | `L1` (`argv`, regular file I/O, stdio) |
| **Harness Mode** | `cli-stdio` + `fs-sandbox` |
| **Primary Breakthrough** | Compiling regular expressions to linear NFA bytecode instructions, generation-stamped $O(m)$ $\epsilon$-closure simulation (**Thompson NFA / PikeVM**), guaranteed $O(m \cdot n)$ ReDoS immunity, and leftmost-first submatch capture tracking |
| **Design Pressures** | `DP-01` (**Russ Cox ReDoS `a?^30 a^30` and `(a+)+b` exponential-backtracking killer**), `DP-03` (Nested regex AST compilation), `DP-13` (Cyclic NFA state graph without mutable pointers) |
| **Contributes Stdlib** | `regexx` — Linear-time Thompson NFA / PikeVM regex compiler, matcher & capture replacer |
| **Reuses Stdlib** | `#01` (`coreio`), `#02` (`utf8x`), `#11` (`jsonx`), `#12` (`clispec`), `#19` (`diagx`) |

---

## 1. Objective & Real-World Utility

Build `thompson-re`, a linear-time regular expression engine (`regexx`) based on **Ken Thompson's NFA simulation / Russ Cox's PikeVM** plus a practical `grep` / `match` / `replace` CLI. It guarantees worst-case $O(m \cdot n)$ matching time (immune to ReDoS catastrophic backtracking!) and feeds `#34` (`jsonpath-eval` `match()`/`search()`), `#41` (`fswalk`), and Stages 6–10.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L1`)**: `argv`, `stdin`/`stdout`/`stderr`, regular file read, `exit`.
- **Honor-System Guideline**: Implement the regex parser, NFA/PikeVM compiler, and thread-list simulation directly in `regexx` without calling Go's `regexp`, PCRE2, RE2, Python's `re`, JS `RegExp`, or BEAM `:re`.

---

## 3. Exact CLI & Wire Contract

### Supported Regex Syntax (Unicode-Scalar PikeVM Core)
- **Literals & escapes**: Any non-meta UTF-8 scalar, plus `\.`, `\*`, `\+`, `\?`, `\(`, `\)`, `\[`, `\]`, `\{`, `\}`, `\|`, `\^`, `\$`, `\\`, `\n`, `\r`, `\t`.
- **Wildcard `.`**: Matches any single Unicode scalar EXCEPT `\n` (`0x0A`).
- **Character classes `[...]` and `[^...]`**:
  - Ranges `a-z`, literals, escaped chars, and shorthands (`\d`, `\D`, `\w`, `\W`, `\s`, `\S`) inside brackets.
  - Negated `[^...]` matches any single Unicode scalar NOT in the set.
  - Reversed range `[z-a]` or unclosed `[` → syntax error (exit `2` with `#19` diagnostic).
- **Shorthands**: `\d` (`0-9`), `\D` (`[^0-9]`), `\w` (`A-Za-z0-9_`), `\W`, `\s` (`[ \t\r\n\f\v]`), `\S`.
- **Grouping**: Capturing `(...)` (group `0` = full match, groups `1..K` numbered by opening `(` order) and non-capturing `(?:...)`.
- **Alternation**: `e1|e2` with **leftmost-first** PikeVM semantics (first alternative listed wins if both match at the same start position).
- **Quantifiers**:
  - Greedy: `*`, `+`, `?`, `{m}`, `{m,}`, `{m,n}` (`0 <= m <= n <= 1000`; reject `n < m` or `> 1000` with exit `2`).
  - Lazy (non-greedy): `*?`, `+?`, `??`, `{m,n}?`, `{m,}?`.
- **Anchors**: `^` (offset `0`), `$` (offset `len(input)`).
- **Case-insensitive flag `-i`**: ASCII case folding (`A-Z` ↔ `a-z`) applied to literals and character classes.
- **Invalid pattern diagnostics**: On any syntax error (`[z-a]`, `(*abc)`, `(abc`, `a{5,2}`, trailing `\`), render a **`#19 diagx`** source-span diagnostic to `stderr` pointing to the invalid offset in `--pattern`, emit `0` bytes to `stdout`, and exit **`2`**!

### Subcommands
1. **`thompson-re grep [-i] [-v] [-n] [-c] [-o] --pattern <RE> [FILE...]`**
   - Streams lines from `FILE...` (or `stdin` if none/`-`), stripping `\r\n`/`\n` for matching and printing `\n`.
   - `-v`: invert match (select non-matching lines).
   - `-n`: prefix each output line with `<1-based-line>:`.
   - `-c`: print only the count of matching lines per file (`<count>\n`).
   - `-o`: print each non-overlapping **non-empty** match substring (from `FindAll`) on its own line (so `(a*)*` or `a*` against `"aba"` prints `a\na\n`, matching GNU/ripgrep `-o`). Mutually exclusive with `-v` and `-c` (combining → exit `2`).
   - Multi-file prefix (`len(FILE...) >= 2`): prefix every output line with `<ARG>:` (before `<line>:` if `-n`).
   - Exit codes (POSIX `grep`): **`0`** if $\ge 1$ line matched (for `-c`, `0` if total matched lines $\ge 1$, else `1`), **`1`** if 0 matches or file read error, **`2`** on invalid regex or CLI error.

2. **`thompson-re match --pattern <RE> [-i] [FILE]`**
   - Evaluates `<RE>` on each line of `FILE`/`stdin` and prints a JSON array of per-line match objects + `\n` (exits `0`):
     ```json
     [
       {"matched": true, "start": 4, "end": 11, "groups": ["foo=123", "foo", "123"]},
       {"matched": false}
     ]
     ```
     (`start`/`end` are 0-based UTF-8 **byte** offsets; `groups[0]` is full match, `groups[1..K]` are captured strings or `null` if that group did not participate in the match!)

3. **`thompson-re replace --pattern <RE> --with <TEMPLATE> [-i] [FILE]`**
   - Replaces all non-overlapping matches from `FindAll` on each line using **RE2 / Go `regexp` / Rust `regex` empty-match semantics**:
     - Track `last_non_empty_end = -1`. After finding a non-empty match `[s, e)` (`e > s`), emit it, set `last_non_empty_end = e`, and continue from `pos = e`.
     - If the match at `pos` is empty (`s == e == pos`): if `pos == last_non_empty_end`, skip it (do NOT emit) and advance `pos` by 1 Unicode scalar (or stop if at EOF); otherwise emit the empty match and advance `pos` by 1 Unicode scalar (or stop if at EOF).
     - Concrete examples for `a*` / `(a*)*` with `--with X`: `"aba"` → `"XbX"` (matches `[0,1)` & `[2,3)`); `"bb"` → `"XbXbX"` (empty matches at `0, 1, 2`).
   - In `<TEMPLATE>`: `$$` → literal `$`; `$0`..`$9` and `${N}` expand to capture group `N` (unmatched or out-of-range group expands to `""`).
   - Streams transformed lines to `stdout` (`\n`), exits `0`.

### Exit Codes
- `0`: Success (or `grep` found $\ge 1$ match).
- `1`: `grep` found 0 matches, or file open/read error.
- `2`: Invalid regex syntax (with `#19 diagx` diagnostic on `stderr`) or CLI error.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### PikeVM Bytecode Instructions & Generation-Stamped Simulation (`DP-01`, `DP-13`)
```text
ENUM Inst:
    Char(r: Rune)
    AnyNotNL
    Class(ranges: List<(Rune, Rune)>, negated: bool)
    AnchorStart
    AnchorEnd
    Jmp(pc: int)
    Split(x: int, y: int)     // priority order: x BEFORE y (greedy: body then exit; lazy: exit then body!)
    Save(slot: int)           // slot 2*g = group g start, 2*g+1 = group g end
    Match

// Linear-time PikeVM simulation: at every byte position, at most 1 active thread per instruction PC!
FUNCTION pikevm_find_first(prog: Array<Inst>, text: Bytes, num_slots: int) -> Option<Array<int>>:
    // Prepend implicit unanchored prefix: Split(L_prefix, L_start); L_prefix: AnyChar; Jmp(0); L_start: Save(0)...
    gen_stamp = array_of_int(len(prog), 0)
    cur_gen   = 0
    clist     = []       // active threads: Thread{pc, saved[num_slots]}
    nlist     = []
    best_match: Option<Array<int>> = None

    FUNCTION add_thread(list, pc, saved, pos, gen):
        IF gen_stamp[pc] == gen: RETURN       // CRITICAL: deduplicates PC -> guarantees O(m) threads!
        gen_stamp[pc] = gen
        MATCH prog[pc]:
            Jmp(next):
                add_thread(list, next, saved, pos, gen)
            Split(x, y):
                add_thread(list, x, saved, pos, gen)
                add_thread(list, y, saved, pos, gen)
            Save(slot):
                s2 = copy(saved); s2[slot] = pos
                add_thread(list, pc + 1, s2, pos, gen)
            AnchorStart:
                IF pos == 0: add_thread(list, pc + 1, saved, pos, gen)
            AnchorEnd:
                IF pos == len(text): add_thread(list, pc + 1, saved, pos, gen)
            _:
                append(list, Thread{pc, saved})

    pos = 0
    cur_gen += 1
    add_thread(clist, 0, array_of_int(num_slots, -1), 0, cur_gen)

    LOOP:
        (has_rune, r, width) = decode_utf8_at(text, pos)
        cur_gen += 1
        nlist = []
        FOR th IN clist:
            MATCH prog[th.pc]:
                Match:
                    best_match = Some(th.saved)
                    BREAK                     // leftmost-first: drop lower-priority threads!
                Char(c):
                    IF has_rune AND r == c: add_thread(nlist, th.pc + 1, th.saved, pos + width, cur_gen)
                AnyNotNL:
                    IF has_rune AND r != '\n': add_thread(nlist, th.pc + 1, th.saved, pos + width, cur_gen)
                Class(ranges, neg):
                    IF has_rune AND matches_class(r, ranges, neg):
                        add_thread(nlist, th.pc + 1, th.saved, pos + width, cur_gen)
        IF NOT has_rune OR len(nlist) == 0: BREAK
        clist = nlist
        pos  += width

    RETURN best_match
```

> **Why this kills ReDoS (`a?^30 a^30`)**: Because `gen_stamp[pc] == cur_gen` allows at most ONE thread per NFA instruction at each input position, the loop runs in guaranteed $O(|prog| \cdot |text|)$ time — zero exponential backtracking!

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `grep_flags_suite` | `grep` with `-i`, `-v`, `-n`, `-c`, `-o`, multi-file `<file>:` prefix, exit `0` vs exit `1` on 0 matches | `ExactBytes` |
| `conformance` | `captures_greedy_lazy` | `match` verifying greedy `a+` vs lazy `a+?`, nested capturing/non-capturing `(a(b)?|c)(?:d)`, `{2,4}`, UTF-8 scalar offsets (`"中文123"`) | `CanonicalJSON` |
| `conformance` | `empty_match_no_loop` | `grep -o` & `replace` on `(a*)*` and `a*` against `"aba"` (verifies clean empty-match termination!) | `ExactBytes` |
| `conformance` | `replace_templates` | `replace --pattern "(\w+)=(\d+)" --with "${2}:$1($$)"` including unmatched optional group → `""` | `ExactBytes` |
| `conformance` | `anchors_and_classes` | `^...$`, `\d\D\w\W\s\S`, `[a-z0-9_-]`, `[^0-9]`, `.` excluding `\n` | `CanonicalJSON` |
| `adversarial` | `invalid_regex_diag` | `[z-a]`, `(*abc)`, `(unclosed`, `a{5,2}`, `a{9999}` → exit `2`, `#19` diagnostic span on `stderr`, empty `stdout` | `ExitAndNonEmptyStderr` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_redos_russ_cox` | **Russ Cox ReDoS suite**: `a?`×30 + `a`×30 vs `"a"`×30 (`matched: true`), `(a|aa)+b` vs `"a"`×40 (`matched: false`), `(a+)+b` vs `"a"`×40 (`matched: false`) | Exact JSON result, `PeakRSS <= M_base + 24 MiB`, timeout `5s` | `DP-01` (kills every exponential backtracking engine!) |
| `stress_scaling_grep` | $N = 10{,}000$ vs $10N = 100{,}000$ lines (~8 MiB) through `grep` with `(ERROR|WARN)\s+\[([a-z0-9_]+)\]:\s+(.+)` | Exact output SHA-256, `ScalingRatio <= 25.0`, `PeakRSS <= M_base + 24 MiB`, timeout `30s` | `DP-01`, `DP-06` |

---

## 6. Stdlib Reuse Contract (`regexx`)

Export from `regexx` for `#33–#100`:
- `Compile(pattern, caseInsensitive) -> Result<Regex, SyntaxError>` (with byte span for `#19 diagx`)
- `Regex.Match(bytes) -> bool`, `Regex.FindFirst(bytes) -> Option<Match>`, `Regex.FindAll(bytes)`, `Regex.ReplaceAll(bytes, template)` (directly reused by `#34 jsonpath-eval` `match()`/`search()` & `#41 fswalk`!)
