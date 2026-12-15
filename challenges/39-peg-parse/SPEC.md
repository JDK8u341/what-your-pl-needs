# Challenge #39: PEG Grammar Compiler, Left-Recursion Validator & Packrat Parser (`peg-parse`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#39` / `peg-parse` |
| **Stage** | Stage 4 — Automata, Parsing, Diff, Time & Graph Engines (`#31–#40`) |
| **Host Primitive Tier** | `L1` (`argv`, regular file I/O) |
| **Harness Mode** | `cli-stdio` + `fs-sandbox` |
| **Primary Breakthrough** | **Bryan Ford's Parsing Expression Grammar (PEG)** meta-parser, least-fixpoint nullability + static direct/indirect left-recursion rejection (reusing `#38 graphx.TarjanSCC`), **Packrat `(rule_id, pos)` memoization** collapsing exponential backtracking into $O(N \cdot |G|)$, zero-width repetition guards, deterministic AST JSON emission, and farthest-failure diagnostics (reusing `#19 diagx`) |
| **Design Pressures** | `DP-01` (Depth-30 backtracking PEG grammar kills non-memoized $O(2^{30})$ recursive descent in 61 bytes!), `DP-04` (Static direct & indirect left-recursion detection + farthest-failure expected-token reporting suppressing `!e` lookahead noise), `DP-03` (Bounded Packrat memo table memory across multi-kilobyte inputs) |
| **Contributes Stdlib** | `pegx` — Self-contained PEG grammar compiler, left-recursion verifier & Packrat parser generator (reused by `#45`, `#74`, `#75`, `#91`, `#92`!) |
| **Reuses Stdlib** | `#02` (`utf8x`), `#05` (`mapx`), `#06` (`sortx`), `#11` (`jsonx`), `#12` (`clispec`), `#19` (`diagx`), `#38` (`graphx` `TarjanSCC`) |

---

## 1. Objective & Real-World Utility

Build `peg-parse`, a general-purpose **PEG (Parsing Expression Grammar)** compiler and Packrat parser engine (`pegx`) + CLI. Unlike ambiguous context-free grammars requiring external code generators (`yacc`/`bison`), PEGs provide deterministic ordered choice (`/`), syntactic lookahead predicates (`&`, `!`), and scannerless parsing in a single clean formalism. Combining `#38 graphx.TarjanSCC` for static left-recursion validation, Packrat memoization for linear-time backtracking immunity, and `#19 diagx` for pinpoint syntax error reporting delivers a production-grade parsing toolkit for DSLs, query languages, config grammars, and Stage 8–10 compilers.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L1`)**: `argv`, `stdin`/`stdout`/`stderr`, regular file read, `exit`.
- **Honor-System Guideline**: Implement the PEG meta-grammar parser, least-fixpoint nullability analysis, left-corner dependency graph (reusing `#38 graphx`), Packrat memoizer, and farthest-failure tracker yourself in `pegx`; do not call external parser generators or PEG libraries (`pigeon`, `pest`, `nom`, `tree-sitter`, `antlr`).

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
peg-parse <subcommand> [FLAGS] [INPUT_FILE]
```
If `INPUT_FILE` is omitted or `-` in `parse`, read UTF-8 input from `stdin`. Unknown subcommand or invalid flags → diagnostic to `stderr`, exit `2`.

### PEG Grammar Syntax (`--grammar <FILE>`)
UTF-8 text; ASCII whitespace (`' '`, `'\t'`, `'\r'`, `'\n'`) and `#` line comments (to `\n` or EOF) are ignored between grammar tokens. A valid grammar has `>= 1` rules:

```text
Grammar  := Rule+
Rule     := Ident '<-' Expr ';'?
Ident    := [A-Za-z_][A-Za-z0-9_]*
Expr     := Seq ('/' Seq)*                        // Ordered choice (lowest precedence)
Seq      := Prefix+                               // Sequence (stops before `Ident '<-'`)
Prefix   := ('&' | '!') Suffix | Suffix           // Positive / negative lookahead predicates
Suffix   := Primary ('*' | '+' | '?')?            // Greedy zero-or-more, one-or-more, optional
Primary  := Ident                                 // Non-terminal reference (NOT followed by '<-')
          | Literal                               // '...' or "..." with \n \r \t \\ \' \" \uXXXX
          | CharClass                             // [...] or [^...] ranges a-z over UTF-8 scalars
          | '.'                                   // Any single valid UTF-8 scalar value
          | '(' Expr ')'                          // Grouping (does not emit an AST node)
```
- **Grammar Static Validation Rules (enforced by BOTH `check` and `parse`; violation → diagnostic to `stderr`, exit `1`)**:
  1. Empty grammar (0 rules) or syntax error → exit `1`.
  2. Duplicate rule name → exit `1`.
  3. Reference to an undefined rule name → exit `1`.
  4. Invalid character class (empty `[]`, reversed range `z-a`, unclosed `[`) or invalid escape → exit `1`.
  5. **Direct or Indirect Left Recursion**: Build the left-corner graph (rules reachable at byte offset `0` of a rule's body using least-fixpoint `nullable[]` — see Section 4) and run `#38 graphx.TarjanSCC`. Any cyclic SCC (size `> 1` or self-loop `R -> R`) MUST be rejected statically with a diagnostic naming the cycle on `stderr` and exit `1`!
- **Runtime Semantics**:
  - **Zero-Width Repetition Guard**: In `e*` and `e+`, if an iteration succeeds while consuming `0` bytes (`end_pos == pos`), immediately terminate the repetition loop (prevents infinite loops on nullable bodies like `('a'?)*`).
  - **Unicode Scalar Matching**: `.` and `[...]` / `[^...]` consume one valid UTF-8 Unicode scalar value (decoded via `#02 utf8x`; invalid UTF-8 input file → exit `1`).

### Subcommands

#### 1. `peg-parse check --grammar <FILE>`
- Parses and statically validates `<FILE>` (including undefined rules, duplicate rules, nullability, and `#38 graphx.TarjanSCC` left-recursion check).
- On valid grammar, emits Canonical JSON (`\n`-terminated) to `stdout`, exit `0`:
  ```json
  {
    "valid": true,
    "start": "Expr",
    "rules": ["Expr", "Num", "Term"],
    "nullable": []
  }
  ```
  - `start`: name of the first rule declared in `<FILE>`.
  - `rules`: all declared rule names sorted lexicographically ASC (UTF-8 byte order).
  - `nullable`: all rules that can match the empty string `""` (least-fixpoint), sorted lexicographically ASC.
- On invalid grammar (syntax error, duplicate/undefined rule, or direct/indirect left recursion): diagnostic to `stderr`, exit `1`.

#### 2. `peg-parse parse --grammar <FILE> [--start <RULE>] [--prefix] [--diag-format text|json] [INPUT_FILE]`
- Validates `--grammar <FILE>` identically to `check`.
- `--start <RULE>`: start rule name (defaults to the first rule in `<FILE>`; unknown `<RULE>` → diagnostic to `stderr`, exit `1`).
- `--prefix`: if omitted (default), the start rule MUST consume the entire input (`end == len(input)`). If set, succeeds whenever the start rule matches starting at offset `0`.
- `--diag-format`: `text` (default, rendered via `#19 diagx` plain text) or `json` (Canonical JSON error payload) written to `stderr` on parse failure (other values → exit `2`).
- **Success Output (`stdout`, Canonical JSON, exit `0`)** (example for `Expr <- Num (('+' / '*') Num)*; Num <- [0-9]+` on `"1+2*3"`):
  ```json
  {
    "rule": "Expr",
    "start": 0,
    "end": 5,
    "text": "1+2*3",
    "children": [
      {"rule": "Num", "start": 0, "end": 1, "text": "1", "children": []},
      {"rule": "Num", "start": 2, "end": 3, "text": "2", "children": []},
      {"rule": "Num", "start": 4, "end": 5, "text": "3", "children": []}
    ]
  }
  ```
  - Every successful non-terminal rule invocation produces one AST node `{rule, start, end, text, children}` (`start`/`end` are 0-based UTF-8 byte offsets; `text = input[start..end]`).
  - `children` lists all direct non-terminal AST nodes produced inside the rule in left-to-right order (flattened through `Seq`, `Choice`, `*`, `+`, `?`, `( ... )`).
  - Lookahead predicates `&e` and `!e` NEVER emit AST nodes into `children` and NEVER consume input.
  - Terminals (`Literal`, `CharClass`, `.`) do NOT emit AST nodes.
- **Parse Failure Output (`stderr`, exit `1`; `stdout` MUST be empty!)**:
  - Reports the **farthest byte offset** `max_fail_pos` reached by any failing terminal (suppressing expected failures recorded inside negative lookahead `!e`!), together with the deduplicated lexicographically sorted `expected` token labels (e.g. `"'+'"`, `"[0-9]"`, `"<any>"`, `"EOF"`).
  - If the start rule matched a strict prefix `end < len(input)` without `--prefix`: if `end > max_fail_pos`, set `max_fail_pos = end` and `expected = ["EOF"]`; if `end == max_fail_pos`, add `"EOF"` to `expected`.
  - Under `--diag-format json`, emit Canonical JSON on `stderr`:
    ```json
    {"error": "parse_error", "offset": 3, "line": 1, "col": 4, "expected": ["'+'", "EOF"]}
    ```
    (`line` and `col` are 1-based line and UTF-8 codepoint column matching `#19 diagx`!).
  - Under `--diag-format text`, render the error span `[max_fail_pos, span_end]` via `#19 diagx` (`--color never`) with message `"parse error: expected <comma-joined expected>"`.

### Exit Codes
- `0`: Valid grammar (`check`) or successful parse (`parse`).
- `1`: Grammar syntax/validation error, left recursion, unknown `--start`, invalid UTF-8 input, parse failure, or file I/O error.
- `2`: Invalid CLI subcommand or flags.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### Nullability Fixpoint, Left-Corner Graph (`#38 graphx`) & Packrat Memoizer (`pegx`)
```text
// 1. Least-fixpoint nullability + left-corner left-recursion check via #38 graphx.TarjanSCC
FUNCTION validate_left_recursion(grammar) -> Result<Set<RuleID>, Error>:
    nullable = { r: false FOR r IN grammar.rules }
    REPEAT:
        changed = false
        FOR r IN grammar.rules:
            IF NOT nullable[r] AND expr_nullable(r.body, nullable):
                nullable[r] = true; changed = true
    UNTIL NOT changed

    g = graphx.NewGraph(grammar.rule_names)
    FOR r IN grammar.rules:
        FOR q IN left_corner_calls(r.body, nullable):
            g.AddEdge(r.name, q.name)                      // r can invoke q at the same byte offset!
    sccs = graphx.TarjanSCC(g)
    FOR comp IN sccs:
        IF len(comp) > 1 OR g.HasSelfLoop(comp[0]):
            RETURN Err("left recursion detected: " + join(comp, " -> "))
    RETURN Ok(nullable)

FUNCTION left_corner_calls(expr, nullable) -> Set<RuleID>:
    MATCH expr:
        RuleRef(q):           RETURN { q }
        Choice(es):           RETURN union(left_corner_calls(e, nullable) FOR e IN es)
        Seq(es):
            out = {}
            FOR e IN es:
                out = out U left_corner_calls(e, nullable)
                IF NOT expr_nullable(e, nullable): BREAK   // subsequent terms advance offset!
            RETURN out
        Opt(e) | Star(e) | Plus(e) | And(e) | Not(e):
                              RETURN left_corner_calls(e, nullable)
        Literal(_) | Any | CharClass(_):
                              RETURN {}

// 2. Packrat Memoized Rule Evaluation with Farthest-Failure Tracking
STRUCT MemoVal { ok: bool, end_pos: int, node: ASTNode }
STATE memo: Map<(RuleID, int), MemoVal>
STATE max_fail_pos: int = -1
STATE expected: Set<String> = {}
STATE suppress_depth: int = 0                              // > 0 inside `!e`

FUNCTION record_failure(pos: int, label: String):
    IF suppress_depth > 0: RETURN
    IF pos > max_fail_pos:
        max_fail_pos = pos; expected = { label }
    ELSE IF pos == max_fail_pos:
        expected.add(label)

FUNCTION eval_rule(r: RuleID, pos: int) -> (ok: bool, end_pos: int, node: ASTNode):
    key = (r, pos)
    IF key IN memo:
        m = memo[key]
        RETURN (m.ok, m.end_pos, m.node)
    (ok, end_pos, children) = eval_expr(grammar[r].body, pos)
    IF ok:
        node = ASTNode{rule: grammar[r].name, start: pos, end: end_pos, text: input[pos..end_pos], children: children}
        memo[key] = MemoVal{ok: true, end_pos: end_pos, node: node}
        RETURN (true, end_pos, node)
    ELSE:
        memo[key] = MemoVal{ok: false, end_pos: pos, node: NONE}
        RETURN (false, pos, NONE)

// In eval_expr for Star(e) / Plus(e):
//   WHILE true:
//       (ok, next_pos, ch) = eval_expr(e, cur)
//       IF NOT ok: BREAK
//       append_all(out_children, ch)
//       IF next_pos == cur: BREAK                         // zero-width repetition guard!
//       cur = next_pos
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `arith_and_json_peg_parse` | Arithmetic grammar (`Expr`/`Term`/`Factor`/`Num` with precedence & whitespace) and mini-JSON PEG grammar: `check` metadata + exact AST JSON `{rule, start, end, text, children}` | `CanonicalJSON` |
| `conformance` | `ordered_choice_predicates_and_utf8` | Verifies PEG ordered choice (first match wins, unlike CFG ambiguity!), `&` and `!` lookahead emitting **0 AST children** and consuming **0 bytes**, Unicode scalar `.` and `[α-ω]` / `[^0-9]` classes, zero-width repetition guard on `('a'?)*`, and `--prefix` vs full-input consumption | `CanonicalJSON` |
| `conformance` | `static_left_recursion_reject` | Direct left recursion (`E <- E '+' '1' / '1'`), indirect 3-cycle left recursion (`A <- B / 'x'; B <- C; C <- A`), and **nullable-prefix indirect left recursion** (`A <- Opt B; Opt <- 'a'?; B <- A / 'b'`) MUST all be rejected statically by BOTH `check` and `parse` (exit `1`)! | `ExitAndNonEmptyStderr` |
| `conformance` | `farthest_failure_and_diagx` | Syntax error deep inside input reports exact farthest byte offset `max_fail_pos` and deduplicated sorted `expected` tokens under `--diag-format json` AND valid `#19 diagx` source-span rendering under `--diag-format text`, verifying failures inside `!e` do NOT corrupt `expected`! | `CustomFunc` / `CanonicalJSON` |
| `adversarial` | `bad_grammar_and_cli` | Empty grammar, duplicate rule, undefined rule, reversed char range `[z-a]`, unknown `--start`, invalid UTF-8 input → exit `1`; bad `--diag-format` or missing `--grammar` → exit `2` | `ExitAndNonEmptyStderr` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_packrat_anti_exponential` | Grammar `Expr <- '(' Expr ')' '+' Expr / '(' Expr ')' / '1'` on 61-byte input `((((((((((((((((((((((((((((((1))))))))))))))))))))))))))))))` (depth **30** — $O(2^{30})$ without Packrat memoization, $O(30)$ with Packrat!) | Exact verified AST JSON SHA-256 (`start: 0, end: 61`), `PeakRSS <= M_base + 32 MiB`, wall time `<= 5s` | `DP-01` |
| `stress_peg_linear_scaling` | Flat arithmetic/list PEG grammar (`List <- '[' Item (',' Item)* ']'`) parsing deterministic inputs of `N=500` vs `10N=5,000` items | Exact verified AST JSON SHA-256, `PeakRSS <= M_base + 48 MiB`, `ScalingRatio <= 25.0`, timeout `30s` | `DP-01`, `DP-03` |

---

## 6. Stdlib Reuse Contract (`pegx`)

Export from `pegx` for `#40–#100`:
- `CompileGrammar(src)` (with static `#38 graphx.TarjanSCC` left-recursion & nullability validation)
- `Parse(grammar, startRule, input, prefixMode)` → `(ASTNode, ParseError)` — directly reused by `#45` (query/expression parsers), `#74` (SQL parser), `#75` (LSP/language grammar), and Stage 10 compiler frontends!
