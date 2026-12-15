# Challenge #40: Aho-Corasick Multi-Pattern Automaton, Radix Trie & Fuzzy Search (`aho-fuzzy`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#40` / `aho-fuzzy` |
| **Stage** | Stage 4 — Automata, Parsing, Diff, Time & Graph Engines (`#31–#40`, Stage 4 Capstone → **`Progress = 40`**) |
| **Host Primitive Tier** | `L1` (`argv`, regular file I/O) |
| **Harness Mode** | `cli-stdio` + `fs-sandbox` |
| **Primary Breakthrough** | Flat arena-indexed **Aho-Corasick multi-pattern automaton** (BFS failure links + compressed dictionary-suffix output links streaming over arbitrary files in single-pass $O(|T| + \text{matches})$ independent of pattern count), path-compressed **Radix Trie (Patricia tree)** with edge splitting for fast UTF-8 prefix queries, and Unicode-scalar length-pruned banded **Optimal String Alignment (OSA / restricted Damerau-Levenshtein)** fuzzy search |
| **Design Pressures** | `DP-01` (2,000 patterns scanned across 2 MB text in a single pass kills $O(P \cdot |T|)$ per-pattern scanning!), `DP-02` (Unicode scalar transpositions & multi-byte UTF-8 fuzzy edit distance vs raw byte Aho-Corasick offsets), `DP-12` (Flat node-pool / compact trie layout keeping 20,000-word Radix Trie + 2,000-pattern AC automaton within `M_base + 48 MiB` RSS!) |
| **Contributes Stdlib** | `triex` — Aho-Corasick multi-pattern streaming scanner, path-compressed Radix Trie & Unicode-scalar OSA fuzzy matcher (reused by `#65` HTTP router, `#73` full-text index, `#75` IDE autocomplete, `#76` log threat scanner!) |
| **Reuses Stdlib** | `#01` (`coreio`), `#02` (`utf8x`), `#05` (`mapx`), `#06` (`sortx`), `#12` (`clispec`) |

---

## 1. Objective & Real-World Utility

Build `aho-fuzzy`, the **Stage 4 Capstone (`Progress = 40`)** combining three essential string-index data structures into one cohesive library (`triex`) and CLI:
1. **Aho-Corasick (`scan`)**: simultaneously matches thousands of overlapping literal patterns in a single linear streaming pass (`fgrep -F -f`, IDS/DLP scanners, compiler keyword lexers).
2. **Compressed Radix Trie (`prefix`)**: path-compressed prefix tree storing tens of thousands of words compactly with fast ordered prefix autocomplete (reused directly for `#65` HTTP URL routing and `#75` IDE symbol completion!).
3. **Unicode Fuzzy Search (`fuzzy`)**: length-pruned banded **Optimal String Alignment (OSA / restricted Damerau-Levenshtein)** edit distance over Unicode scalar values (handling typos and adjacent character transpositions like `"hte"` → `"the"` at distance `1`, including multi-byte UTF-8 words like `"café"`!).

Passing `#40` (`Progress = 40`) certifies that a programming language can build **production-grade algorithmic & compiler-frontend engines** — regular/PEG automata, Myers diff, civil/TZ/Cron time, Wadler-Lindig layout, iterative Tarjan graphs, and compact multi-pattern string indices — entirely from its own growing standard library (`#01–#40`).

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L1`)**: `argv`, `stdin`/`stdout`/`stderr`, regular file read, `exit`.
- **Honor-System Guideline**: Implement the Aho-Corasick trie, BFS failure/dictionary-suffix link builder, compressed Radix Trie with edge splitting, and banded Unicode-scalar OSA Damerau-Levenshtein matcher yourself in `triex`; do not call external regex/Aho-Corasick/fuzzy-search crates or packages.

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
aho-fuzzy <subcommand> [FLAGS] [FILE]
```
Unknown subcommand, missing required flags, or out-of-range numeric flags → diagnostic to `stderr`, exit `2`.

### Subcommands

#### 1. `aho-fuzzy scan --patterns <PAT_FILE> [--count-only] [FILE]`
- `--patterns <PAT_FILE>`: Required path to pattern file (missing/unreadable → exit `1`).
  - Splits lines on `\n` (stripping optional preceding `\r`). A trailing final `\n` at EOF does NOT create an extra empty line; however, ANY blank/0-byte pattern line inside `<PAT_FILE>` MUST be rejected (diagnostic to `stderr`, exit `1`) because empty patterns have undefined infinite matches!
  - Patterns receive 0-based integer `pattern_id = 0, 1, ..., P-1` in file order. Duplicate pattern lines are permitted: both `pattern_id`s are retained and emitted in ascending `pattern_id` order at each match location. An empty 0-byte `<PAT_FILE>` is valid (`P = 0` patterns → `0` matches).
- Target input: reads raw bytes from `[FILE]` (or `stdin` if omitted / `-`) in **streaming chunks via `#01 coreio`** (no requirement to buffer multi-MB streams in RAM!).
- **Default Output (`stdout`, exit `0`)**: Emits EVERY match (including overlapping and suffix-contained matches!) in exact **`(end_offset ASC, start_offset ASC, pattern_id ASC)`** order:
  ```text
  <start_offset>\t<end_offset>\t<pattern_id>\t<pattern>\n
  ```
  where `start_offset` and `end_offset` are 0-based byte offsets (`input[start_offset..end_offset] == pattern`).
  - **Verified Worked Example**: patterns `he`, `she`, `his`, `hers` (IDs `0, 1, 2, 3`) against `"ushers"`:
    ```text
    1	4	1	she
    2	4	0	he
    2	6	3	hers
    ```
- **`--count-only` Output (`stdout`, exit `0`)**: Emits one summary line:
  ```text
  matches=<M> unique_patterns=<U>\n
  ```
  where `<M>` is total match occurrences emitted and `<U>` is count of distinct `pattern_id`s matched at least once (for `"ushers"` above: `matches=3 unique_patterns=3\n`).

#### 2. `aho-fuzzy prefix --dict <DICT_FILE> --query <PREFIX> [--top <K>]`
- `--dict <DICT_FILE>`: Required UTF-8 wordlist, one word per line (strip `\r?\n`, skip blank lines, deduplicate identical words; invalid UTF-8 or missing file → exit `1`).
- `--query <PREFIX>`: Required UTF-8 prefix string (`""` matches all words in the dictionary; invalid UTF-8 → exit `1`).
- `--top <K>`: Integer `>= 0` (default `10`; `0` emits ALL matching words; `< 0` → exit `2`).
- Builds a **compressed Radix Trie** over the deduplicated words and emits up to `K` words starting with `<PREFIX>` in **ascending UTF-8 byte order**, one word per line (`\n`-terminated). Zero matches → empty `stdout`, exit `0`.

#### 3. `aho-fuzzy fuzzy --dict <DICT_FILE> --query <WORD> [--max-dist <D>] [--top <K>]`
- `--dict <DICT_FILE>`: Required UTF-8 wordlist (strip `\r?\n`, skip blank lines, deduplicate identical words; invalid UTF-8 or missing file → exit `1`).
- `--query <WORD>`: Required UTF-8 query word (invalid UTF-8 → exit `1`).
- `--max-dist <D>`: Maximum edit distance in `[0..4]` (default `2`; outside `[0..4]` → exit `2`).
- `--top <K>`: Integer `>= 0` (default `10`; `0` emits ALL matches with `dist <= D`; `< 0` → exit `2`).
- **Distance Metric**: **Optimal String Alignment (OSA / restricted Damerau-Levenshtein)** computed over **Unicode scalar values (`#02 utf8x`)**:
  - Insertion = `1`, Deletion = `1`, Substitution = `1`, Adjacent Transposition (`ab` ↔ `ba`) = `1` (no substring may be edited more than once; e.g., `OSA("ca", "abc") == 3`, `OSA("hte", "the") == 1`, `OSA("café", "caéf") == 1`).
- **Ranking & Output (`stdout`, exit `0`)**: Sort all deduplicated dictionary words with `OSA(query, word) <= D` by **`(dist ASC, word UTF-8 byte order ASC)`**, take the first `K` (or all if `K == 0`), and emit:
  ```text
  <dist>\t<word>\n
  ```
  Zero matches → empty `stdout`, exit `0`.

### Exit Codes
- `0`: Success.
- `1`: Blank pattern line in `--patterns`, invalid UTF-8 in `prefix`/`fuzzy`, or file I/O error.
- `2`: Invalid CLI subcommand, missing required flags, or out-of-range `--top`/`--max-dist`.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### Flat Arena Aho-Corasick with Dictionary-Suffix Output Links (`triex`)
```text
STRUCT ACNode {
    // Use compact sorted edge list / small map per node (NOT a 256-pointer table on every node!)
    // so 2,000 patterns fit in just a few MiB of RAM!
    edges:     SortedList<(byte, node_id)>
    fail:      int                                         // failure link (root = 0)
    dict_link: int                                         // nearest strict suffix node with len(outputs) > 0, else 0
    outputs:   Array<PatternID>                            // sorted ascending by PatternID
}

FUNCTION ac_build(patterns: Array<Bytes>) -> Automaton:
    nodes = [ACNode{fail: 0, dict_link: 0}]                // node 0 = root
    FOR pid = 0 TO len(patterns) - 1:
        u = 0
        FOR b IN patterns[pid]:
            nxt = find_edge(nodes[u], b)
            IF nxt == NONE:
                nxt = len(nodes); push_back(nodes, ACNode{})
                insert_edge(nodes[u], b, nxt)
            u = nxt
        push_back(nodes[u].outputs, pid)                   // automatically sorted ASC by pid!

    // BFS to compute failure links & compressed dictionary-suffix links
    q = deque()
    FOR (b, child) IN nodes[0].edges:
        nodes[child].fail = 0; nodes[child].dict_link = 0
        q.push_back(child)

    WHILE NOT q.empty():
        u = q.pop_front()
        FOR (b, v) IN nodes[u].edges:
            f = nodes[u].fail
            WHILE f != 0 AND find_edge(nodes[f], b) == NONE:
                f = nodes[f].fail
            target = find_edge(nodes[f], b)
            nodes[v].fail = (target != NONE) ? target : 0
            // Dictionary suffix link skips non-output failure states in O(1)!
            fl = nodes[v].fail
            nodes[v].dict_link = (len(nodes[fl].outputs) > 0) ? fl : nodes[fl].dict_link
            q.push_back(v)
    RETURN Automaton{nodes, patterns}

// Single-pass streaming scan: walking dict_link from deepest match toward root yields
// strictly increasing start_offset (= end_pos - len(pat)) -> exact (end ASC, start ASC, pid ASC)!
FUNCTION ac_scan_stream(ac: Automaton, stream):
    state = 0; pos: i64 = 0
    FOR chunk IN coreio.ReadChunks(stream, 65536):
        FOR b IN chunk:
            WHILE state != 0 AND find_edge(ac.nodes[state], b) == NONE:
                state = ac.nodes[state].fail
            nxt = find_edge(ac.nodes[state], b)
            state = (nxt != NONE) ? nxt : 0
            pos += 1
            // Walk output chain: deepest state first (smallest start_offset first!)
            curr = (len(ac.nodes[state].outputs) > 0) ? state : ac.nodes[state].dict_link
            WHILE curr != 0:
                FOR pid IN ac.nodes[curr].outputs:
                    emit_match(start = pos - len(ac.patterns[pid]), end = pos, pid = pid)
                curr = ac.nodes[curr].dict_link
```

### Compressed Radix Trie Edge Split & Banded Unicode-Scalar OSA Edit Distance
```text
// Radix Trie insert(word: Bytes):
//   Start at root with rem = word.
//   Find child edge whose first byte == rem[0] (edges kept sorted by first byte!).
//   - If none: insert leaf child with edge_label = rem, is_word = true.
//   - Else compute lcp = common_prefix_len(child.label, rem):
//       * lcp == len(child.label) == len(rem): child.is_word = true; return.
//       * lcp == len(child.label) < len(rem):  descend into child with rem = rem[lcp..].
//       * lcp < len(child.label):              SPLIT child into intermediate node `mid`
//           with label = child.label[0..lcp], re-attach old child under `mid` with
//           label = child.label[lcp..]; if lcp == len(rem) mark mid.is_word = true,
//           else attach new leaf under `mid` with label = rem[lcp..], is_word = true.

// Bounded OSA (Restricted Damerau-Levenshtein) over Unicode scalar slices a[0..n), b[0..m):
FUNCTION osa_bounded(a: Array<Rune>, b: Array<Rune>, max_d: int) -> int:
    n = len(a); m = len(b)
    IF abs(n - m) > max_d: RETURN max_d + 1                // O(1) length pruning!
    INF = max_d + 1
    prev2 = fill(m + 1, INF)
    prev1 = [ (j <= max_d) ? j : INF FOR j = 0..m ]
    curr  = fill(m + 1, INF)

    FOR i = 1 TO n:
        lo = max(1, i - max_d); hi = min(m, i + max_d)
        fill(curr, INF)
        IF i <= max_d: curr[0] = i
        row_min = curr[0]
        FOR j = lo TO hi:
            cost = (a[i - 1] == b[j - 1]) ? 0 : 1
            best = min(prev1[j] + 1,                       // deletion
                       curr[j - 1] + 1,                    // insertion
                       prev1[j - 1] + cost)                // substitution
            IF i > 1 AND j > 1 AND a[i - 1] == b[j - 2] AND a[i - 2] == b[j - 1]:
                best = min(best, prev2[j - 2] + 1)         // adjacent transposition!
            curr[j] = best
            IF best < row_min: row_min = best
        IF row_min > max_d: RETURN max_d + 1               // early band termination!
        rotate(prev2, prev1, curr)
    RETURN prev1[m]
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `aho_corasick_ushers_and_overlap` | Classic `"ushers"` (`["he","she","his","hers"]` → exact 3 TSV lines + `--count-only`), overlapping self-prefix patterns (`["a","aa","aaa"]` on `"aaaa"` → exact 9 matches in `(end ASC, start ASC, pid ASC)` order), and duplicate patterns in `<PAT_FILE>` | `ExactBytes` |
| `conformance` | `aho_corasick_suffix_chain_and_empty` | Deep nested suffix chain (`["abcde","bcde","cde","de","e"]`), multi-byte UTF-8 patterns (byte offsets verified!), empty 0-pattern file (`0` matches), and streaming match spanning a 64 KB chunk boundary | `ExactBytes` |
| `conformance` | `radix_trie_prefix_and_edge_splits` | Dictionary exercising every Radix Trie split case (prefix of existing edge, shared partial prefix split, exact duplicate word deduplication, empty `--query ""`, `--top 0` returning all, `--top 3` truncating in strict UTF-8 byte order, non-matching prefix returning empty `stdout`) | `ExactBytes` |
| `conformance` | `fuzzy_osa_unicode_and_transposition` | Verifies adjacent transposition cost `1` (`"hte"` → `"the"`), multi-byte Unicode scalar transposition (`"café"` → `"caéf"` dist `1`, CJK `"東京"` → `"京東"` dist `1`), OSA semantics (`OSA("ca", "abc") == 3`, NOT returned at `--max-dist 2`!), tie-breaking `(dist ASC, word ASC)`, and `--max-dist 0` exact match | `ExactBytes` |
| `adversarial` | `blank_pattern_utf8_and_cli_errors` | Blank pattern line in `--patterns`, invalid UTF-8 in `prefix`/`fuzzy`, missing files → exit `1`; `--max-dist 5`, `--max-dist -1`, `--top -1`, missing `--dict`/`--patterns`/`--query` → exit `2` | `ExitAndNonEmptyStderr` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_aho_corasick_2k_patterns_2mb` | `scan --count-only` with **2,000 overlapping patterns** (shared prefixes & suffixes) streaming across `N=200 KB` vs `10N=2 MB` deterministic synthetic corpus | Exact verified `matches=<M> unique_patterns=<U>`, `PeakRSS <= M_base + 48 MiB`, `ScalingRatio <= 25.0`, timeout `30s` | `DP-01`, `DP-12` |
| `stress_radix_and_fuzzy_20k_words` | (a) `prefix --query "mod_1"` and (b) `fuzzy --query "mod_1024_x" --max-dist 2 --top 20` over deterministic dictionaries of `N=2,000` vs `10N=20,000` UTF-8 words | Exact verified output SHA-256, `PeakRSS <= M_base + 48 MiB`, `ScalingRatio <= 25.0`, timeout `30s` | `DP-01`, `DP-02`, `DP-12` |

---

## 6. Stdlib Reuse Contract (`triex`)

Export from `triex` for `#41–#100`:
- `AhoCorasick` (`Build`, `ScanStream`) — directly reused by `#73` (full-text search) & `#76` (log/security alert engine)!
- `RadixTrie` (`Insert`, `PrefixSearch`, `Lookup`) — directly reused by `#65` (HTTP URL path router) & `#75` (LSP autocomplete)!
- `OSADistance` / `FuzzySearch` — directly reused by `#75` (typo suggestions / "did you mean") & `#92` (compiler unknown-identifier diagnostics)!
