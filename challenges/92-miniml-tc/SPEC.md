# Challenge #92: Hindley-Milner Static Type Checker for `MiniML` (`miniml-tc`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#92` / `miniml-tc` |
| **Stage** | Stage 10 — Language Engineering, Toolchains & Production Capstone (`#91–#100`) |
| **Host Primitive Tier** | `L1` (Regular file read + `stdout`/`stderr`) |
| **Harness Mode** | `fs-sandbox` |
| **Primary Breakthrough** | **Damas-Hindley-Milner** type inference with path-compressed Union-Find unification & **Occurs-Check** (rejecting `fun x -> x x`), Let-polymorphism with **Value Restriction**, **Maranget pattern matrix** exhaustiveness & unreachable-arm verification for ADTs/tuples/records, and multi-error recovery with exact `(start_line, start_col, end_line, end_col)` diagnostics via `#19 diagx` |
| **Design Pressures** | `DP-01` (5,000-line nested modules kill $O(N^2)$ deep substitution-map cloning; requires Union-Find path compression / lazy substitution), `DP-03` (Deep expression/type trees), `DP-04` (Multi-error recovery with exact source spans, missing pattern counterexamples, and structured error codes), `DP-13` (Shared type-variable graphs, recursive ADTs, and cyclic module dependency detection via `#38 graphx`) |
| **Contributes Stdlib** | `minimlx` — Canonical `MiniML` lexer, parser, AST, HM type inferencer, and Maranget pattern exhaustiveness checker (reused by `#93 minimlcc`, `#94 cstlintx`, `#95 lspx`!) |
| **Reuses Stdlib** | `#11` (`jsonx`), `#12` (`clispec`), `#19` (`diagx`), `#34` (`jpathx`), `#38` (`graphx`) |

---

## 1. Objective & Real-World Utility

Build `miniml-tc`, a static type checker (`minimlx`) for the canonical **`MiniML`** reference language defined in Stage 10. It implements industrial compiler-frontend semantics: Damas-Hindley-Milner polymorphic type inference, recursive algebraic data types (ADTs), records, module namespaces, Maranget pattern-match exhaustiveness & redundancy checking, and multi-diagnostic source-span reporting (`#19 diagx`).

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L1`)**: `argv`, `stdin`/`stdout`/`stderr`, regular file read, `exit`.
- **Honor-System Guideline (Non-Self-Hosting Stage 10 Target)**: `#92` targets the **canonical `MiniML` grammar and semantics** (not self-hosting the host language). Implement the `MiniML` lexer/parser, AST, Union-Find HM unification + occurs-check, level-based generalization with value restriction, Maranget pattern matrix checker, and diagnostic emitter (`#19 diagx`) yourself in `minimlx`. Zero anti-cheat policing is performed by `wypn`.

---

## 3. Exact CLI & Canonical `MiniML` Contract

### Invocation
```text
miniml-tc <subcommand> [FLAGS] <FILE...>
```
Unknown subcommand or missing files → diagnostic to `stderr`, exit `2`.

### Canonical `MiniML` Grammar & Semantics
```ebnf
program  ::= decl* expr? EOF
decl     ::= "type" type_params? ident "=" type_rhs
           | "let" "rec"? ident param* (":" type_expr)? "=" expr
           | "module" UIdent "=" "struct" decl* "end"
           | "open" UIdent
type_rhs ::= "|"? ctor_decl ("|" ctor_decl)*
           | "{" field_decl (";" field_decl)* ";"? "}"
           | type_expr
expr     ::= "let" "rec"? ident param* (":" type_expr)? "=" expr "in" expr
           | "fun" param+ "->" expr
           | "if" expr "then" expr "else" expr
           | "match" expr "with" "|"? match_arm ("|" match_arm)*
           | app_expr (binop app_expr)*
pat      ::= "_" | ident | literal | UIdent pat? | "(" pat ("," pat)* ")" | "{" ... "}"
```
- **Comments**: `(* ... *)` with **arbitrary nesting depth**.
- **Built-in Types & Primitives**: `int` (64-bit signed), `bool` (`true`/`false`), `string`, `unit` (`()`), type variables `'a`, tuples `'a * 'b`, records `{ x: int; y: int }`, ADTs (`type 'a list = Nil | Cons of 'a * 'a list`), functions `'a -> 'b`. Built-in ops: `+`, `-`, `*`, `/`, `%`, `=`, `<>`, `<`, `<=`, `>`, `>=`, `&&`, `||`, `not`, `^` (string concat).
- **Let-Polymorphism & Value Restriction**: Only syntactic values (`fun`, literals, constructors of values, variables, tuples of values) are generalized in `let x = e1 in e2` (non-value expressions remain monomorphic to preserve soundness).
- **Occurs-Check**: Unifying `'a` with `'a -> 'b` MUST fail with `E_OCCURS_CHECK` (`infinite type`) without infinite recursion.
- **Maranget Exhaustiveness & Redundancy**: Every `match` checks:
  - Missing case(s) → `E_NON_EXHAUSTIVE` with a concrete synthesized missing pattern counterexample (e.g., `Cons(_, Nil)`).
  - Unreachable arm → `W_REDUNDANT_ARM` / `E_REDUNDANT_ARM` (reported as diagnostic).

### Subcommands
1. **`miniml-tc check [--format json|sarif|text] <FILE...>`**
   - Lexes, parses, type-checks, and runs pattern exhaustiveness checks across all `<FILE...>` (preserving multi-error recovery within independent top-level declarations).
   - `--format json` (canonical JSON via `#11 jsonx`) outputs:
     ```json
     {
       "ok": true,
       "bindings": [{"name": "id", "type": "'a -> 'a"}],
       "diagnostics": []
     }
     ```
     Each diagnostic carries `{"code": "E_TYPE_MISMATCH", "severity": "error", "span": {"file": "...", "start_line": 3, "start_col": 12, "end_line": 3, "end_col": 15}, "counterexample": "..."}` (`counterexample` present for `E_NON_EXHAUSTIVE`).
   - `--format text` / `sarif` renders via `#19 diagx`.
   - Exit `0` if zero `error` diagnostics, exit `1` otherwise.
2. **`miniml-tc infer <FILE>`**
   - Prints inferred principal type of each top-level `let` binding as `<name> : <canonical_type>\n` (type variables normalized left-to-right as `'a`, `'b`, ...).

### Exit Codes
- `0`: Type-check succeeded (`0` errors).
- `1`: Lex/parse error, type mismatch, occurs-check failure, unbound identifier, non-exhaustive match, cyclic `type`/`module` dependency, or file I/O error.
- `2`: Invalid CLI subcommand/flags.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### Path-Compressed Level-Based Hindley-Milner Unification (`minimlx`)
```text
ENUM TVarState = Unbound(id: int, level: int) | Link(target: Type)

FUNCTION prune(t: Type) -> Type:
    IF t IS TVar(ref) AND ref.state IS Link(inner):
        root = prune(inner)
        ref.state = Link(root)                 // path compression -> O(alpha(N))!
        RETURN root
    RETURN t

FUNCTION occurs(v_id: int, level: int, t: Type) -> bool:
    t = prune(t)
    MATCH t:
        TVar(ref):
            IF ref.id == v_id: RETURN true
            IF ref.level > level: ref.level = level   // adjust level during occurs-check!
            RETURN false
        TArrow(a, b): RETURN occurs(v_id, level, a) OR occurs(v_id, level, b)
        TTuple(xs):   RETURN any(occurs(v_id, level, x) FOR x IN xs)
        TCon(_, args): RETURN any(occurs(v_id, level, a) FOR a IN args)
        _:            RETURN false

FUNCTION unify(a: Type, b: Type) -> Result<(), Error>:
    a = prune(a); b = prune(b)
    IF a == b: RETURN Ok(())
    IF a IS TVar(va):
        IF occurs(va.id, va.level, b): RETURN Err("E_OCCURS_CHECK")
        va.state = Link(b); RETURN Ok(())
    IF b IS TVar(vb):
        IF occurs(vb.id, vb.level, a): RETURN Err("E_OCCURS_CHECK")
        vb.state = Link(a); RETURN Ok(())
    // Structural match for TArrow, TTuple, TRecord, TCon (name + arity); else Err("E_TYPE_MISMATCH")
```

### Maranget Pattern Matrix Usefulness `U(P, q)`
```text
// Returns witness counterexample if vector `q` is not covered by pattern matrix `P`:
FUNCTION missing_witness(P: Matrix, q: Row, sigma_ctors) -> Option<Row>:
    IF len(q) == 0:
        RETURN (len(P) == 0) ? Some([]) : None
    // Column 0 specialization:
    // - If q[0] is wildcard `_`: inspect root constructors present in column 0 of P.
    //     * If all constructors of ADT appear in P[:,0]: recurse on each ctor c with S(c, P) and c(args).
    //     * Else: recurse on default matrix D(P) and q[1..]; if witness `w` returned, prepend unused ctor (or `_`).
    // - If q[0] is constructor c(r1..rk): recurse on S(c, P) and [r1..rk] + q[1..].
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `tc_polymorphic_let_and_adt` | Infer canonical principal types (`'a -> 'a`, `('a -> 'b) -> ('c -> 'a) -> 'c -> 'b`, `map`, recursive `'a list` ADT, records, modules) | `CanonicalJSON` / `ExactTextLines` |
| `conformance` | `tc_occurs_value_restriction_and_maranget` | Reject `fun x -> x x` (`E_OCCURS_CHECK`); enforce Value Restriction (`let r = ref_like ()`); detect missing ADT pattern (`E_NON_EXHAUSTIVE` with exact counterexample) and redundant arm; verify source-anchored, one-based Unicode-scalar coordinates with exclusive ends across a multi-error file (the relevant token or enclosing offending construct), with recovery for later independent declarations | `CanonicalJSON` |
| `adversarial` | `tc_nested_comments_unbound_and_cycles` | 128-level nested comments (valid), unclosed nested comments, unbound identifiers (`E_UNBOUND_IDENT`), cyclic type aliases (`E_CYCLIC_TYPE`) / mutually dependent module opens (`E_CYCLIC_MODULE` or `E_UNBOUND_MODULE` for sequential imports), bad CLI flags → exit `1`/`2` cleanly | `ExitAndNonEmptyStderr` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_5k_line_nested_modules` | Type-check deterministic `MiniML` multi-module programs of `N=500` vs `10N=5,000` lines with deep polymorphic function chains & ADTs | Exact principal type JSON SHA-256, `PeakRSS <= M_base + 48 MiB`, `ScalingRatio <= 25.0`, timeout `45s` | `DP-01`, `DP-03`, `DP-13` (kills $O(N^2)$ substitution cloning!) |

---

## 6. Stdlib Reuse Contract (`minimlx`)

Export from `minimlx` for `#93–#100`:
- `Lex`, `ParseProgram`, `AST` (reused by `#93`, `#94`, `#95`)
- `TypeCheck`, `Scheme`, `Type`, `Diagnostic` (reused by `#93`, `#94`, `#95`)
