# Challenge #37: Wadler-Lindig Linear-Time Pretty-Printer & JSON/TOML Formatter (`doc-fmt`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#37` / `doc-fmt` |
| **Stage** | Stage 4 — Automata, Parsing, Diff, Time & Graph Engines (`#31–#40`) |
| **Host Primitive Tier** | `L1` (`argv`, regular file I/O) |
| **Harness Mode** | `cli-stdio` + `fs-sandbox` |
| **Primary Breakthrough** | **Wadler-Lindig ("Strictly Pretty")** explicit-stack algebraic document layout engine with bounded-lookahead $O(N \cdot W)$ `fits()` (strictly eliminating $O(2^N)$ group-backtracking blowup and call-stack overflow), Unicode display-width column accounting via `#18 unicodex`, and deterministic idempotent JSON & TOML pretty-formatters |
| **Design Pressures** | `DP-01` (500 nested `Group` nodes kill $O(2^N)$ recursive backtracking!), `DP-03` (Deeply nested 500-level `Doc` trees kill naive recursive layout on bounded stacks), `DP-02` (CJK double-width & combining-mark column measurement inside `fits()`) |
| **Contributes Stdlib** | `prettyx` — Algebraic `Doc` IR (`Nil`, `Text`, `Line`, `SoftLine`, `HardLine`, `Nest`, `Group`, `Concat`) & linear-time iterative `Render(doc, width)` engine (reused by `#94` CST formatter & `#97` compiler pretty-printer!) |
| **Reuses Stdlib** | `#11` (`jsonx`), `#12` (`clispec`), `#13` (`tomlx`), `#18` (`unicodex` `StringWidth`) |

---

## 1. Objective & Real-World Utility

Build `doc-fmt`, a Wadler-Lindig pretty-printing engine (`prettyx`) and real-world code/config formatter (`format-doc`, `format-json`, `format-toml`) modeled on the exact layout algorithm powering `Prettier`, `rustfmt`, `gofmt`, and `ocamlformat`. Naive recursive pretty-printers either suffer catastrophic $O(2^N)$ exponential backtracking on nested `Group`s or smash the call stack on deep documents; Lindig's explicit-stack `fits(remaining, stack)` algorithm renders arbitrarily deep documents in strict linear time with exact CJK/combining-mark column accounting via `#18 unicodex`.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L1`)**: `argv`, `stdin`/`stdout`/`stderr`, regular file read, `exit`.
- **Honor-System Guideline**: Implement the algebraic `Doc` IR, explicit-stack `fits()` lookahead, iterative `Render()` layout loop, and JSON/TOML lowerers yourself in `prettyx` (reusing `#11 jsonx`, `#13 tomlx`, and `#18 unicodex`); do not call external pretty-printing libraries or shell out to `prettier`/`jq`.

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
doc-fmt <subcommand> [FLAGS] [FILE]
```
If `FILE` is omitted or `-`, read UTF-8 input from `stdin`. Unknown subcommand/flags, `--width < 1`, or `--indent < 0` → diagnostic to `stderr`, exit `2`.

### Subcommands

#### 1. `doc-fmt format-doc --width <W> [FILE]`
- `--width <W>`: target maximum line width in visual display columns (integer `>= 1`, default `80`; `< 1` → exit `2`).
- Reads a UTF-8 JSON **Doc IR** tree (parsed via `#11 jsonx`) from `FILE`/`stdin` and emits exact `Render(doc, W)` bytes to `stdout` (NO extra trailing newline beyond what the Doc IR itself emits!).
- **Exact JSON Doc IR Schema** (any unknown `op`, missing required field, negative `nest` `n`, non-string `text`, or `\n`/`\r` inside `text.s` → diagnostic to `stderr`, exit `1`):
  - `{"op": "nil"}` — emits nothing.
  - `{"op": "text", "s": "<UTF-8>"}` — emits literal `s` (MUST NOT contain `\n` or `\r`); visual width is `#18 unicodex.StringWidth(s)`.
  - `{"op": "line"}` — in `Flat` mode emits `" "` (width 1); in `Break` mode emits `\n` followed by `indent` ASCII spaces (`0x20`).
  - `{"op": "softline"}` — in `Flat` mode emits `""` (width 0); in `Break` mode emits `\n` followed by `indent` ASCII spaces.
  - `{"op": "hardline"}` — ALWAYS emits `\n` followed by `indent` ASCII spaces AND forces any enclosing `Group` being tested in `Flat` mode to break (`fits` returns `false`!).
  - `{"op": "nest", "n": <INT>=0, "doc": <DOC>}` — increases current indentation by `n` for child `doc`.
  - `{"op": "group", "doc": <DOC>}` — if enclosing mode is `Flat`, remains `Flat`; if enclosing mode is `Break`, tests whether rendering `doc` in `Flat` mode (together with the remainder of the current line on the layout stack!) fits within `W - col` columns — if yes, renders `doc` in `Flat` mode, else renders `doc` in `Break` mode.
  - `{"op": "concat", "items": [<DOC>, ...]}` — renders `items` sequentially left-to-right (empty `items` is equivalent to `nil`).

#### 2. `doc-fmt format-json [--width <W>] [--indent <N>] [FILE]`
- `--width <W>`: integer `>= 1` (default `80`). `--indent <N>`: integer `0..16` (default `2`).
- Parses strict JSON via `#11 jsonx` (invalid JSON → diagnostic to `stderr`, exit `1`).
- Lowers the JSON value deterministically into a `prettyx.Doc` tree, renders at width `W`, and appends a single trailing `\n`:
  - Primitives (`null`, `true`, `false`, numbers, strings): canonical `#11 jsonx` JSON token as `Text(...)`.
  - Empty array `[]` → `Text("[]")`; empty object `{}` → `Text("{}")`.
  - Non-empty array `[e_0, ..., e_{k-1}]`:
    `Group(Concat([Text("["), Nest(N, Concat([SoftLine, join(lower(e_i), Concat([Text(","), Line]))])), SoftLine, Text("]")]))`
  - Non-empty object (keys sorted lexicographically by UTF-8 byte order):
    `Group(Concat([Text("{"), Nest(N, Concat([SoftLine, join(pairs, Concat([Text(","), Line]))])), SoftLine, Text("}")]))`
    where each pair is `Concat([Text(json_string(k)), Text(": "), lower(v)])`.
- **Invariants**:
  - **Strict Idempotence**: `format-json(format-json(x)) == format-json(x)` byte-for-byte at every width `W`.
  - **Semantic Equivalence**: output parses via `#11 jsonx` to the exact same `CanonicalJSON` value as the input.
  - **Example** at `--width 20 --indent 2`:
    - Input `{"b":[1,2],"a":true}` does NOT fit flat in 20 cols (`{"a": true, "b": [1, 2]}` is 24 cols > 20), so the outer object breaks while `[1, 2]` stays flat:
      ```json
      {
        "a": true,
        "b": [1, 2]
      }
      ```

#### 3. `doc-fmt format-toml [--width <W>] [--indent <N>] [FILE]`
- `--width <W>`: integer `>= 1` (default `80`). `--indent <N>`: integer `0..16` (default `2`).
- Parses strict TOML v1.0 via `#13 tomlx` (invalid TOML → diagnostic to `stderr`, exit `1`).
- Lowers the parsed TOML document deterministically into `prettyx.Doc`, renders at width `W`, and appends `\n` (an empty root table emits `""`):
  - Bare key rule: if key is non-empty and every byte matches `[A-Za-z0-9_-]`, emit bare `key`; else emit TOML basic double-quoted escaped string `"..."`.
  - Within every table, sort all keys lexicographically by UTF-8 byte order and partition into:
    1. **Direct entries** (scalars, empty arrays `[]`, arrays whose elements are not all Tables): emit `key = <lower_val(v)>`, joined by `HardLine`.
       - Non-empty arrays use `Group(Concat([Text("["), Nest(N, Concat([SoftLine, join(elems, Concat([Text(","), Line]))])), SoftLine, Text("]")]))`.
       - Inline tables inside mixed arrays emit single-line `{ k1 = v1, k2 = v2 }` (TOML v1.0 forbids newlines inside inline tables!).
    2. **Arrays of Tables** (non-empty arrays where every element is a Table): for each element in original array order, emit a `[[dotted.path]]` block (separated from any previous section or block by a blank line `\n\n`), recursively emitting its direct entries, nested arrays of tables, and subtables.
    3. **Subtables**: emit a `[dotted.path]` header if the subtable has `>= 1` direct entries OR is an empty leaf table (`0` direct entries, `0` subtables, `0` arrays of tables); if a subtable contains ONLY child subtables / arrays-of-tables and zero direct entries, omit the redundant intermediate `[dotted.path]` header and emit its children directly. Separate distinct sections by a single blank line (`\n\n`).
- **Invariants**: strictly idempotent (`format-toml(format-toml(x)) == format-toml(x)`) and decodes via `#13 tomlx` to the exact same `toml-test` tagged JSON!

### Exit Codes
- `0`: Success.
- `1`: Invalid Doc IR / JSON / TOML syntax, `\n`/`\r` inside `Text`, or file I/O error.
- `2`: Invalid CLI subcommand/flags or out-of-range `--width`/`--indent`.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### Zero-Copy Explicit-Stack Wadler-Lindig Layout Engine (`prettyx`)
```text
ENUM Mode = Flat | Break
STRUCT Cmd { indent: int, mode: Mode, doc: Doc }

// Bounded-lookahead fits(): NEVER copies the entire main stack!
// Reads from small local `probe` stack first, then lazily peeks down `main_stack` via `cursor`.
FUNCTION fits(remaining: int, main_stack: Array<Cmd>, cursor: int, first: Cmd) -> bool:
    probe = [first]
    WHILE remaining >= 0:
        IF len(probe) > 0:
            cmd = pop_back(probe)
        ELSE IF cursor >= 0:
            cmd = main_stack[cursor]
            cursor -= 1
        ELSE:
            RETURN true
        MATCH cmd.doc:
            Nil:          CONTINUE
            Text(s):      remaining -= unicodex.StringWidth(s)
            Line:
                IF cmd.mode == Break: RETURN true             // end of current line!
                remaining -= 1
            SoftLine:
                IF cmd.mode == Break: RETURN true             // end of current line!
            HardLine:
                IF cmd.mode == Break: RETURN true
                RETURN false                                  // HardLine CANNOT flatten!
            Nest(k, x):   push_back(probe, Cmd{cmd.indent + k, cmd.mode, x})
            Group(x):     push_back(probe, Cmd{cmd.indent, Flat, x})
            Concat(xs):
                FOR j = len(xs) - 1 DOWNTO 0:
                    push_back(probe, Cmd{cmd.indent, cmd.mode, xs[j]})
    RETURN false

FUNCTION render(root: Doc, width: int) -> String:
    out = StringBuilder()
    col = 0
    stack = [Cmd{indent: 0, mode: Break, doc: root}]
    WHILE len(stack) > 0:
        cmd = pop_back(stack)
        MATCH cmd.doc:
            Nil:          CONTINUE
            Text(s):
                out.append(s)
                col += unicodex.StringWidth(s)
            Line:
                IF cmd.mode == Flat:
                    out.append(" "); col += 1
                ELSE:
                    out.append("\n"); out.append_repeat(' ', cmd.indent); col = cmd.indent
            SoftLine:
                IF cmd.mode == Break:
                    out.append("\n"); out.append_repeat(' ', cmd.indent); col = cmd.indent
            HardLine:
                out.append("\n"); out.append_repeat(' ', cmd.indent); col = cmd.indent
            Nest(k, x):
                push_back(stack, Cmd{cmd.indent + k, cmd.mode, x})
            Group(x):
                IF cmd.mode == Flat:
                    // Already proven to fit flat — DO NOT re-run fits()!
                    push_back(stack, Cmd{cmd.indent, Flat, x})
                ELSE:
                    cand = Cmd{cmd.indent, Flat, x}
                    IF fits(width - col, stack, len(stack) - 1, cand):
                        push_back(stack, cand)
                    ELSE:
                        push_back(stack, Cmd{cmd.indent, Break, x})
            Concat(xs):
                FOR j = len(xs) - 1 DOWNTO 0:
                    push_back(stack, Cmd{cmd.indent, cmd.mode, xs[j]})
    RETURN out.to_string()
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `doc_ir_group_width_transitions` | Same Doc IR rendered at `--width 80` (flat), `--width 20` (outer breaks, inner stays flat), and `--width 10` (all groups break with exact `Nest` indentation) | `ExactBytes` |
| `conformance` | `hardline_forces_group_break` | `Group` containing a `HardLine` MUST break even at `--width 200`; `SoftLine` emits `""` in `Flat` and `\n + indent` in `Break`; trailing content after a `Group` on the same line participates in `fits()` lookahead! | `ExactBytes` |
| `conformance` | `unicode_cjk_combining_width` | Doc IR containing CJK full-width characters (`"日本語"`, display width 6) and combining marks (`"e\u0301"`, display width 1) breaks at exact visual display width boundary via `#18 unicodex` (not byte length or codepoint count!) | `ExactBytes` |
| `conformance` | `format_json_exact_and_idempotent` | Nested JSON objects/arrays formatted at `--width 20`, `--width 40`, `--width 80` with `--indent 2` and `--indent 4`: exact output match, `format(format(x)) == format(x)`, and `CanonicalJSON` preservation | `AllOf(ExactBytes, CanonicalJSON)` |
| `conformance` | `format_toml_exact_and_idempotent` | Complex TOML with bare/quoted keys, nested `[a.b]` tables, empty leaf tables, `[[items]]` arrays of tables, long arrays wrapping across `--width 30`, and inline tables inside mixed arrays: exact output + idempotence + `#13 tomlx` semantic equivalence | `ExactBytes` / `CustomFunc` |
| `adversarial` | `invalid_ir_and_cli` | Unknown `op`, negative `nest.n`, newline inside `text.s`, invalid JSON/TOML → exit `1`; `--width 0`, `--indent -1`, unknown subcommand → exit `2` | `ExitAndNonEmptyStderr` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_nested_groups_anti_exp` | `format-doc --width 40` on a **500-level deeply nested `Group(Concat(Text("x"), Line, Group(...)))`** Doc IR tree (exponential $O(2^{500})$ for naive backtracking; stack-overflows naive recursion!) | Exact verified output SHA-256, `PeakRSS <= M_base + 32 MiB`, wall time `<= 5s` | `DP-01`, `DP-03` |
| `stress_json_doc_scaling` | `format-json --width 60` on deterministic nested JSON documents with `N=500` vs `10N=5,000` nodes | Exact verified output SHA-256, `PeakRSS <= M_base + 32 MiB`, `ScalingRatio <= 25.0`, timeout `30s` | `DP-01`, `DP-12` |

---

## 6. Stdlib Reuse Contract (`prettyx`)

Export from `prettyx` for `#38–#100`:
- `Doc` constructors (`Nil`, `Text`, `Line`, `SoftLine`, `HardLine`, `Nest`, `Group`, `Concat`, `Join`)
- `Render(doc, width)` — directly reused by `#94` (CST code formatter/linter) and `#97` (compiler IR/AST pretty-printer)!
- `FormatJSON(val, width, indent)` / `FormatTOML(doc, width, indent)`
