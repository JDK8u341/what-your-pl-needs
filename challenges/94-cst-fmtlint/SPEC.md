# Challenge #94: Lossless CST Formatter & Static Linter with Auto-Fix (`cst-fmtlint`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#94` / `cst-fmtlint` |
| **Stage** | Stage 10 — Language Engineering, Toolchains & Production Capstone (`#91–#100`) |
| **Host Primitive Tier** | `L1` (Regular file read/write + `stdout`/`stderr`) |
| **Harness Mode** | `fs-sandbox` |
| **Primary Breakthrough** | **Lossless Concrete Syntax Tree (CST)** preserving 100% of whitespace/comment trivia (including arbitrarily nested `(* ... *)` comments across binary ops, parameters, and empty blocks), linear-time optimal layout via **`#37 prettyx`** (Wadler-Lindig), multi-rule semantic lint engine (8 rules), `--check` unified diff via `#35 diffx`, and non-overlapping reverse-offset `--fix` refactoring |
| **Design Pressures** | `DP-04` (Precise `(line, col)` spans & non-overlapping `--fix` patch resolution), `DP-13` (Lossless trivia attachment & AST-equivalence + strict idempotence `fmt(fmt(S)) == fmt(S)` across widths `40`/`80`/`120`), `DP-15` (Composing `#19` + `#35` + `#37` + `#92` cleanly) |
| **Contributes Stdlib** | `cstlintx` — Lossless `MiniML` CST & trivia parser, `#37 prettyx` formatter lowerer, 8-rule static linter, and conflict-free span-patcher (reused by `#95 lspx`!) |
| **Reuses Stdlib** | `#11` (`jsonx`), `#12` (`clispec`), `#19` (`diagx`), `#35` (`diffx`), `#37` (`prettyx`), `#92` (`minimlx`) |

---

## 1. Objective & Real-World Utility

Build `cst-fmtlint`, an industrial `rustfmt`/`prettier` + `clippy` tool (`cstlintx`) for canonical **`MiniML`**. Formatting real source code without losing comments inside expressions or drifting comments across lines requires a **Lossless CST** rather than a comment-discarding AST. `#94` builds that lossless CST, lowers it directly to `#37 prettyx`'s Wadler-Lindig layout engine, runs 8 static lint rules, and applies multi-fix source edits safely in reverse byte-offset order.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L1`)**: `argv`, `stdin`/`stdout`/`stderr`, regular file read/write, `exit`.
- **Honor-System Guideline (Non-Self-Hosting Stage 10 Target)**: `#94` targets canonical **`MiniML`**. Implement the lossless CST + trivia attachment, CST→`#37 prettyx.Doc` lowerer, 8 static lint rules, and non-overlapping reverse-offset `--fix` applier yourself in `cstlintx` (reusing `#37 prettyx` for layout, `#35 diffx` for `--check` diffs, `#19 diagx` for reporting, and `#92 minimlx` for semantic symbol validation). Zero anti-cheat policing is performed by `wypn`.

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
cst-fmtlint <subcommand> [FLAGS] <FILE...>
```
Unknown subcommand, `--print-width < 1`, or missing files → diagnostic to `stderr`, exit `2`.

### Formatting & Lint Rules
1. **Formatting Invariants (`fmt`)**:
   - Preserves **100%** of comment tokens `(* ... *)` (including nested `(* a (* b *) c *)`) in their exact semantic attachment position (`LeadingTrivia` / `TrailingTrivia`).
   - **AST Equivalence**: `parse(#92, fmt(S))` is structurally isomorphic to `parse(#92, S)`.
   - **Zero Comment Loss**: multiset/ordered sequence of extracted comment texts in `fmt(S)` equals `S`.
   - **Strict Idempotence**: `fmt(fmt(S, w), w) == fmt(S, w)` byte-for-byte for every `--print-width` (`40`, `80`, `120`).
   - Uses `#37 prettyx.Render(doc, print_width)` for all line-breaking decisions.
2. **8 Static Lint Rules (`lint`)**:
   - `L001` (`unused-binding`): `let x = ...` never referenced (unless prefixed `_`).
   - `L002` (`variable-shadowing`): inner `let`/`fun`/`match` parameter shadows outer binding of same name.
   - `L003` (`unreachable-arm`): redundant/unreachable `match` arm.
   - `L004` (`redundant-bool`): `if c then true else false`, `x = true`, `not (not x)`. *(Auto-fixable!)*
   - `L005` (`high-complexity`): function cyclomatic complexity (`1 + branches`) exceeds `--max-complexity` (default `10`).
   - `L006` (`constant-condition`): `if true then a else b` or `if false then a else b`. *(Auto-fixable!)*
   - `L007` (`dead-let-unit`): `let _ = () in e` or pure unused `let _ = <literal> in e`. *(Auto-fixable!)*
   - `L008` (`eta-reducible`): `fun x -> f x` where `x` is not free in `f`. *(Auto-fixable!)*

### Subcommands
1. **`cst-fmtlint fmt [--print-width <W>] [--check] [--write] <FILE...>`**
   - Default `--print-width 80`. Without `--write`/`--check`, prints formatted source of `<FILE>` to `stdout`.
   - `--check`: compares original vs formatted via `#35 diffx`, prints unified diff to `stdout` if different, and exits `1` (or `0` if already formatted).
   - `--write`: atomically rewrites changed files on disk.
2. **`cst-fmtlint lint [--json] [--fix] [--max-complexity <K>] <FILE...>`**
   - Runs all 8 lint rules.
   - `--json`: emits canonical JSON array (`#11 jsonx`) of diagnostics `{"rule":"L004","severity":"warning","span":{"file":"...","start_line":1,"start_col":5,"end_line":1,"end_col":29},"fixable":true}`.
   - `--fix`: resolves overlapping fix spans (keeping earliest non-overlapping patches, discarding overlapping secondary patches for next pass, or iterating cleanly), applies replacements in **strictly descending byte-offset order** so earlier offsets remain valid, and writes fixed files! Re-running `lint` after `--fix` on fixable smells produces `0` fixable warnings and valid `#92` code!

### Exit Codes
- `0`: Success (and no diffs in `--check`).
- `1`: Diff found under `--check`, syntax error in input `MiniML`, or file I/O error.
- `2`: Invalid CLI subcommand/flags.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### Lossless CST Trivia Preservation & Non-Overlapping Reverse-Offset `--fix` (`cstlintx`)
```text
STRUCT Token { kind: TokKind, text: String, span: Span, leading: Array<Trivia>, trailing: Array<Trivia> }
// Every byte of input source belongs to exactly one Trivia or Token -> concat(all) == original_src!

FUNCTION lower_cst_to_doc(node: CSTNode) -> prettyx.Doc:
    // Emit leading trivia (preserving comment nesting & single blank-line collapsing),
    // then node content wrapped in prettyx.Group/Nest/Line/SoftLine,
    // then trailing inline comments (forced HardLine after line-end comments so comments never swallow code!).

FUNCTION apply_fixes_safely(src: Bytes, edits: Array<TextEdit>) -> Bytes:
    // Sort edits by (start_byte ASC, end_byte ASC)
    sorted = sort_edits(edits)
    // Filter out any edit overlapping the previous accepted edit (e.start < prev_end)
    accepted = []
    prev_end = 0
    FOR e IN sorted:
        IF e.start >= prev_end:
            push_back(accepted, e)
            prev_end = e.end
    // Apply strictly in REVERSE byte-offset order so later edits never shift earlier byte indices!
    out = copy(src)
    FOR i = len(accepted) - 1 DOWNTO 0:
        e = accepted[i]
        out = out[0 .. e.start] + e.replacement + out[e.end .. len(out)]
    RETURN out
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `fmt_roundtrip_and_check_diff` | Format messy `MiniML` file, verify `--check` reports unified diff (`exit 1`) before formatting and `exit 0` after formatting | `CustomFunc` (`diffx` + exit checks) |
| `conformance` | `fmt_100_comment_trivia_idempotent` | 100 adversarial `MiniML` files with inline/trailing/nested `(* (* ... *) *)` comments inside binary ops, params, and empty blocks across widths `40`/`80`/`120`: verify AST equivalence for the generated, canonical-spelling fixtures by comparing the full MiniML grammatical token sequence (which also checks the exact comment anchors, independent of an installed #92 executable), zero comment text loss, and byte-exact `fmt(fmt(S)) == fmt(S)` | `CustomFunc` (AST eq + comments eq + idempotence) |
| `conformance` | `lint_8_rules_and_same_line_autofix` | Corpus triggering all 8 rules (`L001..L008`), including **multiple fixable smells on the same line** (`if not (not (x = true)) then true else false`): verify `lint --json` spans at the triggering source occurrences, and `--fix` yields the independently known type-correct rewrites with unchanged unaffected tokens and zero fixable warnings | `CustomFunc` + `CanonicalJSON` |
| `adversarial` | `fmtlint_syntax_error_and_bad_flags` | Unclosed nested comment `(* (* *)`, syntax error → exit `1`; `--print-width 0` → exit `2` | `ExitAndNonEmptyStderr` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_deep_nested_cst_formatting` | Format deeply nested `MiniML` source files of `N=500` vs `10N=5,000` lines (500+ nested `let`/`match`/`if` expressions + comments) at width `80` | Exact token/comment sequence vs. input; formatted SHA-256 and bytes identical across two width-80 passes (the CLI does not prescribe a unique whitespace layout), `PeakRSS <= M_base + 48 MiB`, `ScalingRatio <= 25.0`, timeout `30s` | `DP-04`, `DP-13`, `DP-15` |

---

## 6. Stdlib Reuse Contract (`cstlintx`)

Export from `cstlintx` for `#95–#100`:
- `ParseCST(src)`
- `FormatSource(src, printWidth) -> Result<String, Error>` (reused directly by `#95 lspx` `textDocument/formatting`!)
- `LintSource(src, opts) -> Array<LintDiagnostic>`
