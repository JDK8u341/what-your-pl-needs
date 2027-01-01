# Challenge #11: Strict RFC 8259 JSON Codec & RFC 8785 JCS Canonicalizer (`jsoncodec`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#11` / `jsoncodec` |
| **Stage** | Stage 2 — Structured Data, Schemas, Layout & Observability (`#11–#20`) |
| **Host Primitive Tier** | `L1` (`argv`, regular file I/O, stdio) |
| **Harness Mode** | `cli-stdio` + `fs-sandbox` |
| **Primary Breakthrough** | Recursive Algebraic Data Types (heterogeneous JSON Value tree), explicit-stack/depth-safe parsing & serialization, UTF-16 surrogate pair decoding/rejection, and RFC 8785 JCS canonical serialization |
| **Design Pressures** | `DP-02` (UTF-16 surrogate pairs & unescaped control bytes), `DP-03` (2,500+ deep valid nesting without stack overflow + 100,000-deep DoS depth guard), `DP-14` (IEEE-754 shortest round-trip number canonicalization) |
| **Contributes Stdlib** | `jsonx` — Strict RFC 8259 JSON parser, pretty/compact encoder & RFC 8785 JCS canonicalizer |
| **Reuses Stdlib** | `#01` (`coreio`), `#02` (`utf8x`), `#05` (`mapx`), `#06` (`sortx`), `#09` (`numx`) |

---

## 1. Objective & Real-World Utility

Build `jsoncodec`, a strict **RFC 8259** JSON parser, formatter, and **RFC 8785 (JSON Canonicalization Scheme, JCS)** canonicalizer. It establishes `jsonx`, the single most widely reused structured-data library across `#12–#100` (powering `cli-spec`, `toml-cfg`, `json-patch`, `json-schema`, `mustache`, `errdiag`, `structlog`, `jsonrpc-ipc`, HTTP APIs, and LSP).

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L1`)**: `argv`, `stdin`/`stdout`/`stderr`, regular file read, `exit`, `L0` basic integer/float arithmetic.
- **Honor-System Guideline**: Implement the JSON lexer, explicit-stack parser, UTF-16 surrogate pair codec, and JCS serializer in your own `jsonx` module rather than calling `encoding/json`, `JSON.parse`, or Python's `json` module.

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
jsoncodec validate  [--max-depth D] [FILE]
jsoncodec minify    [--max-depth D] [FILE]
jsoncodec pretty    [--indent N] [--max-depth D] [FILE]
jsoncodec canonical [--max-depth D] [FILE]
```
- `FILE`: Optional single file path (or `-` / omitted for `stdin`). Multiple files, unknown subcommand, or unknown flags → exit `2` + non-empty `stderr`.
- `--max-depth D`: Positive integer (`>= 1`, default **`4096`**). Maximum allowed container nesting depth (`[` and `{`). Exceeding `D` MUST fail cleanly with exit `1` and non-empty `stderr` (never stack-overflow or crash!).
- `--indent N` (`pretty` only): Integer `0 <= N <= 8` (default `2`), ASCII spaces per indentation level. Passing `--indent` to other subcommands or out-of-range `N` → exit `2`.

### Strict RFC 8259 Parsing Rules
1. **Encoding**: Input MUST be valid UTF-8 (validated via `#02` `utf8x`). Reject UTF-8 BOM (`0xEF 0xBB 0xBF`) and any malformed UTF-8 byte sequence (exit `1`).
2. **Whitespace**: ONLY ASCII `0x20` (space), `0x09` (`\t`), `0x0A` (`\n`), `0x0D` (`\r`). Reject `\v`, `\f`, NBSP (`U+00A0`), comments, and trailing commas.
3. **Top-level value**: Exactly ONE JSON value (`null`, `true`, `false`, number, string, array, or object), surrounded by optional whitespace. Empty/whitespace-only input or trailing non-whitespace tokens → exit `1`.
4. **Numbers** (RFC 8259 §6):
   - Grammar: `-?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]+)?`.
   - Reject leading `+`, leading zeros (`01`, `-01`), missing integer digits (`.5`), missing fraction digits (`1.`), missing exponent digits (`1e`, `1e+`), hex (`0x10`), and `NaN`/`Infinity`.
   - Preserve exact raw numeric lexeme in `Value` (so `validate`/`minify`/`pretty` remain exact even for arbitrary-precision integers like `123456789012345678901234567890`, while `canonical` converts per RFC 8785 §3.2.2.3!).
5. **Strings** (RFC 8259 §7):
   - Unescaped ASCII control characters `0x00..0x1F` inside `"..."` MUST be rejected (exit `1`).
   - Allowed escape sequences ONLY: `\"`, `\\`, `\/`, `\b`, `\f`, `\n`, `\r`, `\t`, and `\uXXXX` (4 ASCII hex digits). Reject all other escapes (`\'`, `\a`, `\x20`, truncated `\u12`).
   - **UTF-16 Surrogate Pairs**:
     - A high surrogate (`\uD800..\uDBFF`) immediately followed by a low surrogate (`\uDC00..\uDFFF`) MUST decode to the single Unicode scalar value:
       $$\text{cp} = \text{0x10000} + ((\text{hi} - \text{0xD800}) \ll 10) + (\text{lo} - \text{0xDC00})$$
       and serialize as its 4-byte UTF-8 sequence (e.g., `"\uD83D\uDE00"` → `"😀"`).
     - **Lone / unpaired surrogates** (high surrogate not followed by low surrogate, or lone low surrogate `\uDC00..\uDFFF`) MUST be **rejected** with exit `1`!
6. **Duplicate object keys**: Deterministic **last-value-wins** semantics (updating existing key in place or replacing prior entry).

### Exact Subcommand Output Formats (`stdout`)
All output subcommands terminate output with a single `\n` (`0x0A`).

1. **`validate`**: Emits `0` bytes to `stdout`, exits `0` on valid JSON (or exit `1` + non-empty `stderr` on error).
2. **`minify`**: Compact single-line JSON with zero spaces after `,` or `:` and minimal string escaping (`\"`, `\\`, `\b`, `\f`, `\n`, `\r`, `\t`, lowercase `\u00xx` for other `0x00..0x1F`; raw UTF-8 for `>= 0x20`). Keys sorted in RFC 8785 UTF-16 code-unit order for deterministic output.
3. **`pretty`**: Multi-line formatted JSON:
   - Empty `[]` and `{}` stay on one line (`[]`, `{}`).
   - Non-empty arrays/objects put each element/member on its own line indented by `depth * N` spaces, with `": "` between object key and value, and closing `]`/`}` on its own line at `(depth - 1) * N` spaces.
   - Object keys sorted in RFC 8785 UTF-16 code-unit order (deterministic!).
4. **`canonical` (RFC 8785 JCS)**:
   - **Object key sorting (RFC 8785 §3.2.3)**: Sort keys recursively by **UTF-16 code-unit sequence order** (NOT UTF-8 byte order!). Specifically, when comparing two Unicode scalar values $a$ and $b$:
     - Scalars `U+0000..U+D7FF` have UTF-16 lead unit `cp`.
     - Astral scalars `U+10000..U+10FFFF` encode to UTF-16 surrogate pair `(0xD800 + ((cp-0x10000)>>10), 0xDC00 + ((cp-0x10000)&0x3FF))`, whose lead unit is in `0xD800..0xDBFF`.
     - BMP scalars `U+E000..U+FFFF` have UTF-16 unit `0xE000..0xFFFF`.
     - Therefore: **`U+10000..U+10FFFF` (astral, e.g. `"😀"`) MUST sort BEFORE `U+E000..U+FFFF` (e.g. `"\uE000"`, `"\uFB33"`)!**
   - **String serialization (RFC 8785 §3.2.2.2)**: Escape ONLY `0x00..0x1F` (`\b`, `\t`, `\n`, `\f`, `\r`, else lowercase `\u00xx`), `\"`, and `\\`. Emit `/` and all non-ASCII UTF-8 bytes unescaped.
   - **Number serialization (RFC 8785 §3.2.2.3 / ES6)**:
     - Parse to IEEE-754 `f64`. If the number overflows to `+Inf` or `-Inf`, reject with exit `1` + `stderr`!
     - `-0.0` and `+0.0` both serialize as `0`.
     - Shortest decimal representation that rounds back to the same IEEE-754 `f64`:
       - Let $n$ be the decimal exponent such that $|x| = m \times 10^n$ with $1 \le m < 10$ (or exact shortest significant digit sequence $d_1 d_2 \dots d_k$ with $k \ge 1$ and $d_k \ne 0$).
       - If $-6 \le n < 21$: fixed notation without exponent (`100` not `100.0`, `0.000001` not `1e-6`, `100000000000000000000` for $10^{20}$).
       - Otherwise ($n < -6$ or $n \ge 21$): exponential notation with lowercase `e`, explicit `+` or `-` sign, and NO leading zeros on the exponent (`1e+21`, `1e-7`, `5e-324`).
   - Zero extraneous whitespace + single trailing `\n`.

### Exit Codes
- `0`: Success / valid JSON.
- `1`: Invalid JSON syntax, unpaired surrogate, depth `> max-depth`, non-finite JCS number, or file I/O error.
- `2`: Invalid CLI subcommand/flags.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### Explicit-Stack Depth-Safe Parser (`DP-03` Stack-Overflow Proof!)
```text
ENUM FrameKind { ARRAY, OBJECT_KEY, OBJECT_VAL }
STRUCT Frame:
    kind:        FrameKind
    arr_items:   Array<Value>
    obj_entries: Map<String, Value>
    pending_key: String

FUNCTION parse_json(bytes: Bytes, max_depth: int) -> Result<Value, Error>:
    cur   = Cursor{bytes, pos: 0}
    stack = []    // heap-allocated explicit stack -> survives 2,500+ nesting!

    skip_ws(cur)
    IF cur.eof(): RETURN Err("empty input")

    LOOP:
        // Expect a value at cur
        skip_ws(cur)
        b = cur.peek()
        val: Option<Value> = None

        IF b == '[':
            cur.advance()
            IF len(stack) + 1 > max_depth: RETURN Err("max nesting depth exceeded")
            skip_ws(cur)
            IF cur.peek() == ']':
                cur.advance()
                val = Some(Value.Array([]))
            ELSE:
                push(stack, Frame{kind: ARRAY, arr_items: []})
                CONTINUE
        ELSE IF b == '{':
            cur.advance()
            IF len(stack) + 1 > max_depth: RETURN Err("max nesting depth exceeded")
            skip_ws(cur)
            IF cur.peek() == '}':
                cur.advance()
                val = Some(Value.Object({}))
            ELSE:
                k = parse_string(cur)?
                skip_ws(cur)
                expect_byte(cur, ':')?
                push(stack, Frame{kind: OBJECT_VAL, obj_entries: {}, pending_key: k})
                CONTINUE
        ELSE:
            val = Some(parse_primitive(cur)?)   // string, number, true, false, null

        // Attach completed value `val` upward until either root finishes or next sibling starts
        v = val.unwrap()
        LOOP:
            IF len(stack) == 0:
                skip_ws(cur)
                IF NOT cur.eof(): RETURN Err("trailing data after root value")
                RETURN Ok(v)

            top = peek(stack)
            IF top.kind == ARRAY:
                append(top.arr_items, v)
                skip_ws(cur)
                IF cur.peek() == ',':
                    cur.advance(); BREAK        // parse next array element
                ELSE IF cur.peek() == ']':
                    cur.advance()
                    v = Value.Array(pop(stack).arr_items)
                    CONTINUE                    // propagate upward
                ELSE:
                    RETURN Err("expected ',' or ']' in array")
            ELSE:   // OBJECT_VAL
                map_put(top.obj_entries, top.pending_key, v)  // last-value-wins
                skip_ws(cur)
                IF cur.peek() == ',':
                    cur.advance()
                    skip_ws(cur)
                    top.pending_key = parse_string(cur)?
                    skip_ws(cur)
                    expect_byte(cur, ':')?
                    BREAK                       // parse next object value
                ELSE IF cur.peek() == '}':
                    cur.advance()
                    v = Value.Object(pop(stack).obj_entries)
                    CONTINUE                    // propagate upward
                ELSE:
                    RETURN Err("expected ',' or '}' in object")
```

### RFC 8785 UTF-16 Code-Unit Key Comparator
```text
FUNCTION compare_utf16_units(a: String, b: String) -> int:
    ia = 0; ib = 0
    LOOP:
        (has_a, ua, ia) = next_utf16_unit(a, ia)
        (has_b, ub, ib) = next_utf16_unit(b, ib)
        IF NOT has_a AND NOT has_b: RETURN 0
        IF NOT has_a: RETURN -1
        IF NOT has_b: RETURN 1
        IF ua != ub:  RETURN int(ua) - int(ub)
```
*(Where `next_utf16_unit` decodes each UTF-8 scalar via `utf8x`: BMP `cp <= 0xFFFF` yields 1 unit `cp`; astral `cp > 0xFFFF` yields high surrogate `0xD800 + ((cp-0x10000)>>10)` then low surrogate `0xDC00 + ((cp-0x10000)&0x3FF)`.)*

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `basic_types_all_modes` | `validate`, `minify`, `pretty --indent 2`, `canonical` on nested object/array/primitives | `ExactBytes` |
| `conformance` | `jsontestsuite_y_valid` | Curated `nst/JSONTestSuite` `y_*` valid suite (empty containers, escaped controls, huge exponents, nested arrays, UTF-8 scalars, `0`, `-0`, `1e-5`) → exit `0` | `ExactBytes` |
| `conformance` | `jsontestsuite_n_invalid` | Curated `nst/JSONTestSuite` `n_*` invalid suite (leading zero `01`, trailing comma, single quotes, unescaped tab/newline, `+1`, `.5`, `1.`, `NaN`, trailing token, UTF-8 BOM, empty input) → exit `1` | `ExitAndNonEmptyStderr` |
| `conformance` | `surrogate_pairs_and_lone` | `"\uD83D\uDE00"` → `"😀"` (valid); lone high `"\uD800"`, lone low `"\uDC00"`, reversed `"\uDC00\uD800"` → reject exit `1` | `ExactBytes` / `ExitAndNonEmptyStderr` |
| `conformance` | `rfc8785_jcs_vectors` | Official **RFC 8785 §3.2.3** UTF-16 sorting vector (`"\r"`, `"1"`, `"€"`, `"😀"` `U+1F600`, `"\uE000"`, `"\uFB33"`) + §3.2.2.3 ES6 number vectors (`-0`, `1e20`, `1e21`, `1e-6`, `1e-7`, `100.0`, `333333333.33333329`, `1E30`, `5e-324`) | `ExactBytes` |
| `conformance` | `duplicate_keys_last_wins` | `{"a":1,"b":2,"a":3}` → `{"a":3,"b":2}\n` | `ExactBytes` |
| `adversarial` | `nonfinite_jcs_and_cli` | `1e400` valid in `validate`, rejected in `canonical` (exit `1`); `--max-depth 2` rejects `[[[1]]]` (exit `1`); bad `--indent 9` → exit `2` | `ExitAndNonEmptyStderr` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_deep_nesting_2500_arr` | 2,500-deep nested arrays through canonical | Exact match, exit `0`, `PeakRSS <= M_base + 32 MiB`, timeout `15s` | `DP-03` (proves explicit-stack parser & serializer, zero stack overflow!) |
| `stress_deep_nesting_2500_obj` | 2,500-deep nested objects through canonical | Exact match, exit `0`, `PeakRSS <= M_base + 32 MiB`, timeout `15s` | `DP-03` (proves explicit-stack parser & serializer, zero stack overflow!) |
| `stress_dos_100k_brackets` | 100,000 consecutive `[` bytes (`JSONTestSuite` `n_structure_100000_opening_arrays`) | Clean exit `1` + non-empty `stderr`, timeout `10s` | `DP-03` (depth-guard DoS resilience) |
| `stress_scaling_objects` | JSON array of $N = 5{,}000$ vs $10N = 50{,}000$ multi-field objects via `canonical` | `ScalingRatio <= 25.0`, `PeakRSS <= M_base + 96 MiB`, timeout `30s` | `DP-01`, `DP-12` |

---

## 6. Stdlib Reuse Contract (`jsonx`)

Export from `jsonx` for `#12–#100`:
- `Value` (ADT: `Null | Bool | Number(raw, f64) | String | Array | Object`)
- `Parse(bytes, maxDepth)` (explicit-stack strict RFC 8259 parser)
- `EncodeCompact(v)`, `EncodePretty(v, indent)`, `EncodeCanonicalJCS(v)` (explicit-stack encoders)
- `CompareUTF16(a, b)` (RFC 8785 §3.2.3 comparator)
