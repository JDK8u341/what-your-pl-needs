# Challenge #34: RFC 9535 JSONPath Pratt Parser & Query Evaluator (`jsonpath-eval`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#34` / `jsonpath-eval` |
| **Stage** | Stage 4 — Automata, Parsing, Diff, Time & Graph Engines (`#31–#40`) |
| **Host Primitive Tier** | `L1` (`argv`, regular file I/O, stdio) |
| **Harness Mode** | `cli-stdio` + `fs-sandbox` |
| **Primary Breakthrough** | **Pratt / Top-Down Operator Precedence** expression parsing, scoped tree-walking AST evaluation (`$` root + `@` current), **RFC 9535 three-valued static type checking** (`ValueType`/`LogicalType`/`NodesType`), and cross-module regex function integration (`#32`) |
| **Design Pressures** | `DP-03` (Deep `..` recursive descendant traversal & nested parentheses), `DP-04` (Compile-time static type rejection vs runtime empty nodelist + `#19` span diagnostics), `DP-14` (Exact `#11` JSON decimal numeric comparison: `9007199254740992 != 9007199254740993`) |
| **Contributes Stdlib** | `jpathx` — IETF RFC 9535 JSONPath Pratt parser, type checker & evaluator |
| **Reuses Stdlib** | `#02` (`utf8x`), `#11` (`jsonx`), `#12` (`clispec`), `#14` (`jsonpatch`), `#19` (`diagx`), `#32` (`regexx`) |

---

## 1. Objective & Real-World Utility

Build `jsonpath-eval`, an **IETF RFC 9535** compliant JSONPath query engine (`jpathx`) implementing full selector traversal, Pratt-parsed filter expressions with exact JSON decimal comparison, RFC 9535's strict static type system, and all 5 standard function extensions (`length()`, `count()`, `match()`, `search()` via `#32 regexx`, `value()`).

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L1`)**: `argv`, `stdin`/`stdout`/`stderr`, regular file read, `exit`.
- **Honor-System Guideline**: Implement the JSONPath lexer, Pratt expression parser, static type checker, and evaluator directly in `jpathx`, reusing your own `#11 jsonx`, `#14 jsonpatch`, `#19 diagx`, and `#32 regexx` (do not call third-party JSONPath/jq libraries or Go's `regexp`).

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
jsonpath-eval query --path <EXPR> [--normalized-paths] [FILE]
```
- `--path <EXPR>`: Required RFC 9535 JSONPath expression.
- `--normalized-paths`: Output a JSON array of **RFC 9535 §2.7 Normalized Path** strings (e.g., `["$['store']['book'][0]['title']"]`) instead of the matched JSON values array.
- `[FILE]`: Optional JSON document file (`-` or omitted reads `stdin`).
- Missing `--path` or unknown subcommand/flags → exit `2` + `stderr`.

### Exact RFC 9535 Language, Static Type & Evaluation Semantics
1. **Query Root & Segments**:
   - Every query MUST begin with `$` (reject leading/trailing garbage!).
   - Child segments: `.name`, `.*`, `[sel1, sel2, ...]`.
   - Descendant segments: `..name`, `..*`, `..[sel1, sel2, ...]` — visits each node in pre-order (node itself, then its array elements in index order or object members in **RFC 8785 UTF-16 key order** for 100% deterministic output across implementations!).
2. **Selectors**:
   - **Name**: `.ident` or `['str']` / `["str"]` (supports escapes `\'`, `\"`, `\\`, `\b`, `\f`, `\n`, `\r`, `\t`, `\uXXXX` surrogate pairs).
   - **Wildcard**: `*` (all array elements in index order, or all object values in deterministic UTF-8/UTF-16 key order — specifically **RFC 8785 UTF-16 key order** matching `#11 jsonx`!).
   - **Index**: integer in `[-(2^53-1), 2^53-1]` (negative counts from `len(arr) + idx`; reject `-0` and leading zeros like `01` per RFC 9535 §2.3.3!).
   - **Slice `[start:end:step]`**: full RFC 9535 §2.3.4 semantics (default `step=1`, negative `step` reverses direction with defaults `start=len-1, end=-len-1`; `step == 0` produces empty nodelist!).
   - **Filter `[?<logical-expr>]`**: evaluates `<logical-expr>` with `@` bound to each child element/member value; retains nodes where expression evaluates to `LogicalTrue`.
3. **Pratt Filter Expression Precedence (Low → High)**:
   - `||` (left-associative, short-circuiting)
   - `&&` (left-associative, short-circuiting)
   - `!` (prefix logical negation)
   - Comparison operators: `==`, `!=`, `<`, `<=`, `>`, `>=` (non-associative)
   - Primary: `(...)`, singular/filter queries (`$`/`@`), literals (`null`, `true`, `false`, numbers, `'...'`/`"..."`), function calls.
4. **RFC 9535 §2.3.5.2.2 Comparison Rules (`DP-14`)**:
   - `==`: deep JSON equality (`#14 jsonpatch.DeepEqual` + `#11 jsonx` **exact decimal comparison** so `1 == 1.0`, `-0 == 0`, AND `9007199254740992 != 9007199254740993`!), and `Nothing == Nothing` is `true`! `!=` is `!(a == b)`.
   - `<`: `true` ONLY when BOTH operands are JSON numbers (`exact decimal a < b`) OR BOTH are JSON strings (Unicode scalar lexicographical order); otherwise `false`!
   - `<=` is `(a < b) || (a == b)`; `>` is `b < a`; `>=` is `(b < a) || (a == b)`.
5. **RFC 9535 §2.4 Static Type System (`DP-04`, Compile-Time Errors!)**:
   Every expression has a static type: `ValueType`, `LogicalType`, or `NodesType`. The following MUST be rejected at parse/typecheck time with **`#19 diagx`** span diagnostic to `stderr` and exit `1`:
   - Using a **non-singular** query (anything containing `*`, `..`, slice, filter, or multi-selector `[a,b]`) directly as a comparison operand (e.g., `$[?@.a[*] == 1]` → INVALID!).
   - Using a bare literal (`true`, `false`, `1`, `"x"`, `null`) directly as a `LogicalType` test (e.g., `$[?true]`, `$[?1]`, `$[?!false]` → INVALID!).
   - Using a `ValueType`-returning function (`length`, `count`, `value`) directly as a `LogicalType` test (e.g., `$[?length(@.a)]` → INVALID!), or a `LogicalType` function (`match`, `search`) as a comparison operand (e.g., `$[?match(@.a, "x") == true]` → INVALID!).
   - Wrong argument count or incompatible argument type to any standard function.
6. **All 5 RFC 9535 §2.4 Standard Function Extensions**:
   - `length(ValueType) -> ValueType`: string → Unicode scalar count (`#02 utf8x`), array → len, object → member count, else `Nothing`.
   - `count(NodesType) -> ValueType`: integer count of nodes in the nodelist.
   - `match(ValueType, ValueType) -> LogicalType`: full-string regex match (`^(?:pat)$` via **`#32 regexx`**!) if both args are strings and `pat` compiles cleanly; else `LogicalFalse` (invalid runtime regex pattern returns `false`, never crashes!).
   - `search(ValueType, ValueType) -> LogicalType`: substring regex match (via **`#32 regexx`**!) if both args are strings and `pat` compiles; else `LogicalFalse`.
   - `value(NodesType) -> ValueType`: returns the value iff nodelist contains **exactly 1** node; else `Nothing`.
7. **Normalized Path Formatting (RFC 9535 §2.7)**:
   - Root `$`, object member `['escaped_name']` (single-quoted; escape `'`, `\`, `\b`, `\f`, `\n`, `\r`, `\t`, `\u00xx` for other `0x00..0x1F`), array element `[0]`.

### Exit Codes
- `0`: Query succeeded (prints JSON array + `\n` to `stdout`, even if `[]`).
- `1`: Invalid JSONPath syntax / static type error (with `#19 diagx` diagnostic on `stderr`), invalid JSON data, or file read error.
- `2`: CLI usage error.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### Pratt Parser for RFC 9535 Logical / Comparison Filter Expressions
```text
CONST PREC_NONE = 0, PREC_OR = 1, PREC_AND = 2

FUNCTION parse_logical_expr(cur, min_prec: int) -> Result<Expr, DiagError>:
    lhs = parse_logical_prefix(cur)?
    LOOP:
        tok = cur.peek_token()
        prec = if tok == "||" then PREC_OR else if tok == "&&" then PREC_AND else PREC_NONE
        IF prec <= min_prec: BREAK
        op = cur.next_token()
        rhs = parse_logical_expr(cur, prec)?      // left-associative
        lhs = Expr.LogicalBin(op, lhs, rhs)
    RETURN Ok(lhs)

FUNCTION parse_logical_prefix(cur) -> Result<Expr, DiagError>:
    IF cur.peek_token() == "!":
        cur.next_token()
        inner = parse_logical_prefix(cur)?        // binds tighter than && / ||
        RETURN Ok(Expr.Not(inner))

    IF cur.peek_token() == "(":
        cur.next_token()
        inner = parse_logical_expr(cur, PREC_NONE)?
        expect(cur, ")")?
        RETURN Ok(inner)

    // Parse comparable / test-expr starting with query ($/@), literal, or function call
    left = parse_comparable_or_test(cur)?
    IF is_cmp_op(cur.peek_token()):
        ensure_comparable(left)?                  // rejects non-singular query or LogicalType fn!
        op = cur.next_token()
        right = parse_comparable_or_test(cur)?
        ensure_comparable(right)?
        RETURN Ok(Expr.Compare(op, left, right))

    // Standalone test-expr (no comparison op): MUST be filter-query (NodesType) or LogicalType fn!
    IF left is Literal OR (left is FuncCall AND return_type(left) == ValueType):
        RETURN Err(span_error(left.span, "expected LogicalType or test-expr, got ValueType"))
    RETURN Ok(Expr.TestExists(left))
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `store_book_queries` | Classic RFC 9535 bookstore queries (`$.store.book[*].author`, `$..price`, `$..book[0,1]`, `$..book[-1:]`, `$..book[?@.price < 10].title`) + `--normalized-paths` | `CanonicalJSON` |
| `conformance` | `slices_and_negative_step` | Positive/negative start/end/step (`[1:5:2]`, `[5:1:-2]`, `[::-1]`, `[0:5:0]` → `[]`) | `CanonicalJSON` |
| `conformance` | `all_5_functions_regex` | `length()` (incl. `"🚀"` == `1`!), `count()`, `match()` (full-string vs `search()` substring via `#32 regexx`!), `value()` (0, 1, 2 nodes), `Nothing == Nothing` | `CanonicalJSON` |
| `conformance` | `pratt_prec_and_exact_num` | `a || b && !c` precedence, parentheses, **exact decimal comparison** (`9007199254740992 < 9007199254740993`, `1 == 1.0`, `1 < "2"` → `false`) | `CanonicalJSON` |
| `conformance` | `normalized_path_escaping` | `--normalized-paths` on keys with `'`, `\`, `\n`, Unicode (`$['a\'b']['c\\d']`) | `CanonicalJSON` |
| `adversarial` | `static_type_rejections` | `$[?true]`, `$[?1]`, `$[?@.a[*] == 1]`, `$[?length(@.a)]`, `$[?match(@.a,"x") == true]`, `$[-0]`, `$[01]`, `$.` → ALL exit `1` with `#19` span diagnostic on `stderr`! | `ExitAndNonEmptyStderr` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_deep_descendant_500` | 500-deep nested JSON tree queried with `$..[?@.tag == "target" && match(@.code, "^[A-Z]{2}-[0-9]+$")]` + `--normalized-paths` | Exact matched JSON & normalized paths, `PeakRSS <= M_base + 48 MiB`, timeout `15s` | `DP-03` |
| `stress_scaling_20k` | Array of $N = 2{,}000$ vs $10N = 20{,}000$ objects filtered via Pratt `&&`/`||`/comparisons/`length()`/`search()` | Exact output SHA-256, `ScalingRatio <= 25.0`, `PeakRSS <= M_base + 96 MiB`, timeout `30s` | `DP-01`, `DP-04`, `DP-14` |

---

## 6. Stdlib Reuse Contract (`jpathx`)

Export from `jpathx` for `#35–#100`:
- `Compile(expr) -> Result<Query, DiagError>`
- `Query.Eval(doc) -> List<NodeMatch{NormalizedPath, Value}>`
