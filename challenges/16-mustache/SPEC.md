# Challenge #16: Logic-Less Mustache Template Engine (`mustache`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#16` / `mustache` |
| **Stage** | Stage 2 — Structured Data, Streaming Markup, Diagnostics & Clock (`#11–#20`) |
| **Host Primitive Tier** | `L1` (`argv`, regular file I/O) |
| **Harness Mode** | `cli-stdio` + `fs-sandbox` |
| **Primary Breakthrough** | Lexical dotted context-stack lookup, runtime dynamic delimiter switching (`{{=<% %>=}}`), standalone-tag line whitespace trimming, and indentation-preserving recursive partials with cycle guard |
| **Design Pressures** | `DP-03` (Recursive partial cycle guard & deep section nesting), `DP-04` (Unclosed/mismatched section diagnostics & exact Mustache truthiness vs host truthiness) |
| **Contributes Stdlib** | `mustachex` — Logic-less Mustache lexer/compiler, context-stack resolver, and renderer |
| **Reuses Stdlib** | `#01` (`coreio`), `#02` (`utf8x`), `#11` (`jsonx`), `#12` (`clispec`) |

---

## 1. Objective & Real-World Utility

Build `mustache`, a logic-less template engine conforming to the official **Mustache specification** (`mustache/spec` core: `interpolation`, `sections`, `inverted`, `comments`, `delimiters`, `partials`). Templates power HTML rendering, config generation, emails, and code generators. Because `{{=<% %>=}}` switches tag delimiters **at parse time** inside the same template, static regex splitters fail immediately, forcing a genuine stateful scanner paired with a lexical context stack.

*(Optional `~lambdas` from `mustache/spec` are intentionally excluded because they rely on dynamic host `eval`, preserving 100% fairness across static compiled, pure functional, and scripting languages.)*

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L1`)**: `argv`, `stdin`/`stdout`/`stderr`, regular file read, `exit`.
- **Honor-System Guideline**: Implement the Mustache delimiter-aware lexer, standalone trimmer, section/context-stack evaluator, and partial indentation renderer in `mustachex` using `#11` (`jsonx`) for JSON data; do not call external Mustache/Handlebars/template libraries (`text/template`, `html/template`, `jinja2`, etc.).

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
mustache --template <FILE|-> --data <FILE|-> [--partials <DIR>] [--partials-json <FILE>] [--max-depth <N>]
```
- `--template <FILE|->`: Required. Path to UTF-8 template file, or `-` to read from `stdin`.
- `--data <FILE|->`: Required. Path to UTF-8 JSON context file, or `-` to read from `stdin`. Passing `-` for both `--template` and `--data` is a CLI error (exit `2`).
- `--partials <DIR>`: Optional directory for partial lookup (`{{> name}}` resolves `<DIR>/<name>.mustache`). Reject any partial name containing `..`, `\`, or a leading `/` (path traversal → diagnostic to `stderr`, exit `1`).
- `--partials-json <FILE>`: Optional JSON object mapping partial names (`string`) to template bodies (`string`). If both `--partials-json` and `--partials` are supplied, look up `--partials-json` first, then fall back to `<DIR>/<name>.mustache`.
- `--max-depth <N>`: Positive integer maximum partial recursion depth (default `64`; `<= 0` or non-integer → exit `2`). Exceeding `--max-depth` (e.g., `a -> a` or `a -> b -> a`) → diagnostic to `stderr`, exit `1`.
- Missing partial: Per official `mustache/spec` (`partials.json`), an unfound partial renders as empty string `""` (not an error).
- Output: Rendered UTF-8 bytes written verbatim to `stdout` (preserve the template's exact `\n` / `\r\n` endings in literal text!).

### Exact Mustache Specification Rules

1. **Delimiters (`open`, `close`)**:
   - Initial delimiters for every template and every partial: `open = "{{"`, `close = "}}"`.
   - **Set Delimiter Tag**: `{{=NEW_OPEN NEW_CLOSE=}}` (with current `open` / `close`, e.g., `<%={{ }}=%>` when switching back).
     - Content between leading `=` and trailing `=` is trimmed of ASCII spaces/tabs and split on ASCII spaces/tabs into **exactly two** non-empty tokens (`NEW_OPEN`, `NEW_CLOSE`). Neither token may contain `=` or whitespace. Invalid syntax → stderr, exit `1`.
     - Delimiter changes take effect immediately for subsequent tokens in the **current template/partial only** (lexically scoped: partials always start with `{{` / `}}`, and changes inside a partial never leak back to the caller).
2. **Tag Forms** (tag name trimmed of leading/trailing ASCII space `' '` and tab `'\t'`):
   - **Comment**: `{{! ... }}` — ignored (may span multiple lines).
   - **Triple Mustache (Unescaped)**: `{{{ name }}}` — recognized ONLY when active `open == "{{"` and `close == "}}"`; closes on `}}}` (missing closing `}}}` → exit `1`). Emits raw stringified value without HTML escaping.
   - **Ampersand (Unescaped)**: `{{& name }}` — works with **any** active delimiters; emits raw stringified value without HTML escaping.
   - **Standard Variable (HTML-Escaped)**: `{{ name }}` — HTML-escapes the exact 4 characters:
     - `&` → `&amp;`
     - `<` → `&lt;`
     - `>` → `&gt;`
     - `"` → `&quot;`
     - *(Leave single quote `'` unescaped for 100% deterministic alignment across all implementations.)*
   - **Section Open / Close**: `{{# name }}` ... `{{/ name }}`. Mismatched closing tag name or unclosed section at EOF → stderr, exit `1`.
   - **Inverted Section Open**: `{{^ name }}` ... `{{/ name }}`.
   - **Partial**: `{{> name }}`.
   - **Unclosed Tag**: Any `open` delimiter without a matching `close` delimiter before EOF → stderr, exit `1`.
3. **Context Stack & Dotted Name Lookup**:
   - Initial context stack is `[root_json_value]`.
   - **Implicit Iterator `.`**: Returns the top element of the context stack.
   - **Simple Name `k`**: Search stack from top (`len-1`) down to bottom (`0`) for the **first JSON object** that has property `k`. If found, return its value (even if `null`, `false`, `""`, `0`, or `[]` — **key presence shadows outer frames!**). If no frame has `k`, return `MISS`.
   - **Dotted Name `a.b.c`**:
     1. Resolve first segment `a` up the stack using Simple Name lookup. If `MISS`, return `MISS`.
     2. For each subsequent segment `seg` (`b`, `c`, ...): if current value is a JSON object containing key `seg`, advance current value to `cur[seg]`; otherwise return `MISS` (**never** fall back up the stack after the first segment!).
4. **Exact Truthiness & Section Dispatch**:
   - **Falsy values**: `MISS`, `null`, `false`, empty array `[]`, empty string `""`.
   - **Truthy values**:
     - `true`, **all numbers (including `0` and `0.0`!)**, non-empty strings → for `#`: push value onto context stack (so `{{.}}` works) and render section body once; for `^`: skip.
     - Any JSON object (including empty `{}`!) → for `#`: push object onto context stack and render section body once; for `^`: skip.
     - Non-empty JSON array `[e_0, ..., e_{m-1}]` → for `#`: for each element `e_i`, push `e_i` onto context stack and render body once; for `^`: skip.
   - For falsy values: `#` skips body; `^` renders body once with current stack unchanged.
5. **Value Stringification (for `{{...}}`, `{{{...}}}`, `{{&...}}`)**:
   - `MISS`, `null`, `array`, `object` → `""` (empty string).
   - `string` → literal string.
   - `bool` → `"true"` or `"false"`.
   - `number` → canonical JSON number formatting from `#11` (`0` → `"0"`, `1.21` → `"1.21"`, integers without `.0`).
6. **Standalone Tags & Partial Indentation Propagation (Crucial Spec Rule)**:
   - **Standalone-eligible tag types**: `#`, `^`, `/`, `!`, `=`, `>` (NEVER variables `{{x}}`, `{{{x}}}`, `{{&x}}`).
   - A line (bounded by start-of-template or previous `\n`, and by `\r\n`, `\n`, or EOF) is **standalone** if and only if it contains:
     - at least one standalone-eligible tag, AND
     - **zero** variable tags, AND
     - **zero** non-whitespace literal characters (only `' '` and `'\t'` outside the standalone-eligible tags).
   - When a line is standalone:
     - Strip all leading/trailing horizontal whitespace (`' '` / `'\t'`) on that line AND strip its line ending (`\r\n` or `\n`, if present).
     - **Partial Indentation**: If the line contained a standalone partial tag `{{> name}}` preceded on that line by `indent` (exact `' '` / `'\t'` bytes before the tag), pass `indent` into the partial rendering!
     - When rendering a partial with non-empty `indent`: prepend `indent` to the start of the partial's output (if non-empty) AND immediately after every `\n` inside the partial's output that is **followed by at least one more byte** (do NOT indent the trailing empty line after a final `\n`!).
     - Nested partials compose indentation cumulatively (`outer_indent + inner_indent`).

### Exit Codes
- `0`: Success.
- `1`: Template syntax error (unclosed tag, mismatched/unclosed section, bad delimiter spec), max partial depth exceeded, invalid partial path, invalid JSON data, or file I/O error.
- `2`: Invalid CLI flags/arguments.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### Delimiter-Aware Scanner + Standalone Line Pass + Recursive Renderer (`mustachex`)
```text
ENUM TokKind { TEXT, VAR, RAW_VAR, SEC_OPEN, INV_OPEN, SEC_CLOSE, COMMENT, DELIM, PARTIAL }
STRUCT Token { kind: TokKind, value: String, indent: String }

FUNCTION tokenize(src: String) -> Result<Array<Token>, Error>:
    open = "{{"; close = "}}"; pos = 0; raw = []
    WHILE pos < len(src):
        idx = find_substring(src, open, pos)
        IF idx == -1:
            push(raw, Token{TEXT, src[pos..], ""})
            BREAK
        IF idx > pos:
            push(raw, Token{TEXT, src[pos..idx], ""})
        pos = idx + len(open)

        // Triple mustache only when open=="{{" and close=="}}"
        IF open == "{{" AND close == "}}" AND pos < len(src) AND src[pos] == '{':
            end = find_substring(src, "}}}", pos + 1)
            IF end == -1: RETURN Err("unclosed triple mustache")
            push(raw, Token{RAW_VAR, trim_ws(src[pos+1 .. end]), ""})
            pos = end + 3
            CONTINUE

        end = find_substring(src, close, pos)
        IF end == -1: RETURN Err("unclosed tag")
        inner = src[pos..end]
        pos = end + len(close)
        IF len(inner) == 0: RETURN Err("empty tag")

        sigil = inner[0]
        IF sigil == '=':
            IF len(inner) < 2 OR inner[len(inner)-1] != '=': RETURN Err("bad delimiter tag")
            parts = split_ws(trim_ws(inner[1 .. len(inner)-1]))
            IF len(parts) != 2 OR contains(parts[0], '=') OR contains(parts[1], '='):
                RETURN Err("invalid delimiter pair")
            open = parts[0]; close = parts[1]
            push(raw, Token{DELIM, "", ""})
        ELSE IF sigil == '!': push(raw, Token{COMMENT, "", ""})
        ELSE IF sigil == '#': push(raw, Token{SEC_OPEN, trim_ws(inner[1..]), ""})
        ELSE IF sigil == '^': push(raw, Token{INV_OPEN, trim_ws(inner[1..]), ""})
        ELSE IF sigil == '/': push(raw, Token{SEC_CLOSE, trim_ws(inner[1..]), ""})
        ELSE IF sigil == '>': push(raw, Token{PARTIAL, trim_ws(inner[1..]), ""})
        ELSE IF sigil == '&': push(raw, Token{RAW_VAR, trim_ws(inner[1..]), ""})
        ELSE:                 push(raw, Token{VAR, trim_ws(inner), ""})

    RETURN strip_standalone_lines(raw)   // split TEXT at '\n', inspect per-line tokens,
                                         // record leading ws on standalone PARTIAL, drop ws + EOL

FUNCTION lookup(stack: Array<JsonVal>, name: String) -> Option<JsonVal>:
    IF name == ".": RETURN Some(stack[len(stack)-1])
    parts = split(name, '.')
    first = None
    FOR i = len(stack) - 1 DOWNTO 0:
        IF stack[i].is_object() AND stack[i].has_key(parts[0]):
            first = Some(stack[i].get(parts[0]))
            BREAK
    IF first.is_none(): RETURN None
    cur = first.unwrap()
    FOR j = 1 TO len(parts) - 1:
        IF NOT cur.is_object() OR NOT cur.has_key(parts[j]): RETURN None
        cur = cur.get(parts[j])
    RETURN Some(cur)

FUNCTION render_nodes(nodes, stack, partials, depth, max_depth, out) -> Result<(), Error>:
    FOR node IN nodes:
        MATCH node:
            Text(s):     append(out, s)
            Var(k, esc): v = stringify(lookup(stack, k)); append(out, esc ? html_escape(v) : v)
            Section(k, body):
                v = lookup(stack, k)
                IF is_truthy(v):
                    IF v.is_array():
                        FOR elem IN v.items: render_nodes(body, push(stack, elem), ...)
                    ELSE:
                        render_nodes(body, push(stack, v.unwrap()), ...)
            Inverted(k, body):
                IF NOT is_truthy(lookup(stack, k)):
                    render_nodes(body, stack, ...)
            Partial(name, indent):
                IF depth >= max_depth: RETURN Err("max partial depth exceeded")
                IF Some(ptmpl) = load_partial(partials, name):
                    indented_src = apply_indent(ptmpl, indent)
                    pnodes = parse(tokenize(indented_src)?)?
                    render_nodes(pnodes, stack, partials, depth + 1, max_depth, out)?
```
*(Note: applying `indent` to the partial template source before tokenizing—matching `mustache/spec`—naturally preserves nested standalone tags and cumulative indentation across recursive partials!)*

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `basic_interpolation_escape` | `{{name}}` escapes `& < > "`, `{{{raw}}}` and `{{& raw}}` emit unescaped, numbers/booleans/missing keys | `ExactBytes` |
| `conformance` | `dotted_names_and_shadowing` | `a.b.c` resolution, `.` implicit iterator, outer frame shadowed by `null`/`false` key, broken chain does NOT fall back up stack | `ExactBytes` |
| `conformance` | `sections_and_inverted_truthiness` | List iteration, object push, empty `{}` truthy, **`0` truthy**, `""`/`false`/`null`/`[]` falsy, inverted `{{^k}}` | `ExactBytes` |
| `conformance` | `standalone_lines_and_comments` | Standalone `#`, `^`, `/`, `!`, `=` strip leading whitespace + `\n` / `\r\n`; inline tags preserve surrounding whitespace | `ExactBytes` |
| `conformance` | `dynamic_delimiters` | `{{=<% %>=}}` switches delimiters mid-template, `{{& x}}` works as `<%& x%>`, delimiter scope isolated from partials | `ExactBytes` |
| `conformance` | `partials_indent_and_recursion` | Standalone indented `  {{> item}}` propagates 2-space indent to every non-empty line; recursive tree rendering (`node -> children`); missing partial → `""` | `ExactBytes` |
| `adversarial` | `syntax_and_cycle_guard` | Unclosed `{{#a}}`, mismatched `{{#a}}{{/b}}`, unclosed `{{a`, invalid `{{=a=}}`, infinite self-partial `a -> a` (`--max-depth 16`), `{{> ../secret}}` → exit `1`; `--template - --data -` → exit `2` | `ExitAndNonEmptyStderr` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_render_50k_items` | Template with sections, escaping, dotted lookups, and partial over `N=5,000` vs `10N=50,000` JSON array items | Exact SHA/output check, `PeakRSS <= M_base + 48 MiB`, `ScalingRatio <= 25.0`, timeout `30s` | `DP-01`, `DP-03` (linear string builder + iterative/bounded rendering) |

---

## 6. Stdlib Reuse Contract (`mustachex`)

Export from `mustachex` for `#17–#100`:
- `Compile(template string) (*Template, error)`
- `Render(tmpl *Template, data JsonVal, partials PartialLoader, maxDepth int) (string, error)`
