# Challenge #03: Environment Variable Template Substitutor (`envsubst`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#03` / `envsubst` |
| **Stage** | Stage 1 — Bootstrap, UTF-8 Text & Core CLI Foundations (`#01–#10`) |
| **Host Primitive Tier** | `L1` (First unlock of `argv` & process `env`) |
| **Harness Mode** | `cli-stdio` |
| **Primary Breakthrough** | OS process boundary (`argv` + `env`), single-pass lexical escape/parameter scanner, and deterministic error exit codes |
| **Design Pressures** | `DP-04` (Error handling & unset-vs-empty semantics) |
| **Contributes Stdlib** | `envx` — Minimal CLI flag/env helper & POSIX parameter template expander |
| **Reuses Stdlib** | `#01` (`coreio`), `#02` (`utf8x`) |

---

## 1. Objective & Real-World Utility

Build `envsubst`, a DevOps/configuration template expander that reads text from `stdin`, substitutes `${VAR}` parameter expressions from the process environment (plus optional `-e KEY=VAL` overrides), supports POSIX default/error modifiers and `$$` escaping, and writes the expanded result to `stdout`.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L1` minimal subset)**: `stdin`/`stdout`/`stderr`, `exit`, `argv`, process `env` lookup. (No filesystem access required yet.)
- **Honor-System Guideline**: Implement the CLI argument loop and template scanner directly; do not shell out to `/bin/sh` or GNU `envsubst`.

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
envsubst [--strict] [-e KEY=VAL]...
```
- `--strict`: Referencing an **unset** bare `${VAR}` (with no modifier) is an error (diagnostic to `stderr`, exit `1`). Without `--strict`, an unset `${VAR}` expands to `""`.
- `-e KEY=VAL` (repeatable): Sets or overrides `KEY` to `VAL` (split on the **first** `=`; `VAL` may be empty as in `-e FOO=` or contain `=` as in `-e DSN=a=1`). Later `-e` flags override earlier `-e` flags and process `env`. Passing `-e` with missing value or without `=` is a CLI error (exit `2`).
- Unknown flags (e.g., `--bogus`) or unexpected positional arguments → non-empty message to `stderr`, exit `2`.

### Exact Template Syntax & Expansion Rules
Scan `stdin` strictly **left-to-right in a single pass**. Expanded values are emitted literally and are **NEVER re-scanned** (so if `A="${B}"`, expanding `${A}` produces literal `${B}`, preventing infinite expansion loops and injection!).

1. **Escape `$$`**:
   - Two consecutive `$` characters emit a single literal `$` and consume both bytes.
   - Example: `$${FOO}` → literal `${FOO}`; `$$$$` → `$$`; `$$$` → `$$` (first `$$` → `$`, third `$` not followed by `{` or `$` → `$`).
2. **Literal `$`**:
   - A `$` NOT followed by `{` or `$` (e.g., `$FOO`, `$1`, `$ `, or trailing `$` at EOF) is emitted literally as `$`.
3. **Parameter expression `${...}`**:
   - Variable name `NAME` MUST match `[A-Za-z_][A-Za-z0-9_]*`.
   - Supported forms (terminated by the first `}`):
     | Form | `NAME` is set & non-empty | `NAME` is set & empty (`""`) | `NAME` is unset |
     | :--- | :--- | :--- | :--- |
     | `${NAME}` | value of `NAME` | `""` | `""` (or **error exit `1`** if `--strict`) |
     | `${NAME:-WORD}` | value of `NAME` | `WORD` | `WORD` |
     | `${NAME-WORD}` | value of `NAME` | `""` | `WORD` |
     | `${NAME:?MSG}` | value of `NAME` | **error exit `1`** | **error exit `1`** |
     | `${NAME?MSG}` | value of `NAME` | `""` | **error exit `1`** |
   - `WORD` and `MSG` may be empty (`${A:-}`), may contain UTF-8, spaces, `:`, `-`, `?`, `=`, `$`, etc., up to the first `}`. (Nested `${...}` inside `WORD` is NOT interpreted; everything until `}` is literal text.)
4. **Syntax & runtime errors (exit `1`)**:
   - Unclosed `${...` reaching EOF.
   - Empty or invalid variable name (e.g., `${}`, `${1ABC}`, `${A B}`, `${A+B}` unsupported operator).
   - `${NAME:?MSG}` / `${NAME?MSG}` triggered: `stderr` MUST include `NAME` and (if non-empty) `MSG`.
   - `--strict` triggered on unset `${NAME}`: `stderr` MUST include `NAME`.
5. **Line endings & UTF-8**: Preserve exact `\n` / `\r\n` and UTF-8 bytes outside expressions.
6. **Exit codes**: `0` success, `1` template syntax or missing-var error, `2` CLI usage error.

### Concrete Examples (given `HOST=db.local`, `EMPTY=""`, `UNSET` unset)
| Template | Flags | `stdout` | Exit |
| :--- | :--- | :--- | :-: |
| `host=${HOST}:${PORT:-5432}` | *(none)* | `host=db.local:5432` | `0` |
| `a=${EMPTY:-def},b=${EMPTY-def}` | *(none)* | `a=def,b=` | `0` |
| `price=$50 $${HOST} ${UNSET}` | *(none)* | `price=$50 ${HOST} ` | `0` |
| `${UNSET}` | `--strict` | *(stderr mentions `UNSET`)* | `1` |
| `${EMPTY:?must set EMPTY}` | *(none)* | *(stderr mentions `EMPTY` & `must set EMPTY`)* | `1` |
| `${EMPTY?must exist}` | *(none)* | `""` | `0` |

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

```text
FUNCTION expand_stream(reader, writer, env_lookup, strict: bool) -> Result<Unit, Error>:
    LOOP:
        b = reader.read_byte()
        IF b == EOF: BREAK

        IF b != '$':
            writer.write_byte(b)
            CONTINUE

        next = reader.peek_byte()
        IF next == '$':
            reader.read_byte()
            writer.write_byte('$')
        ELSE IF next == '{':
            reader.read_byte()                    // consume '{'
            expr = read_until_byte(reader, '}')   // error if EOF before '}'
            IF expr is EOF_ERROR:
                RETURN Err("unclosed ${ expression")
            val = eval_expr(expr, env_lookup, strict)?
            writer.write(val)
        ELSE:
            writer.write_byte('$')

    writer.flush()
    RETURN Ok()

FUNCTION eval_expr(expr: Bytes, env_lookup, strict: bool) -> Result<Bytes, Error>:
    // Parse NAME = [A-Za-z_][A-Za-z0-9_]*
    i = scan_identifier(expr)
    IF i == 0: RETURN Err("invalid variable name")
    name = expr[0 .. i]
    rest = expr[i .. len(expr)]

    (exists, value) = env_lookup(name)

    IF len(rest) == 0:
        IF NOT exists AND strict: RETURN Err("unset variable: " + name)
        RETURN Ok(if exists then value else "")

    // Parse operator: ":-", "-", ":?", "?"
    IF starts_with(rest, ":-"):
        word = rest[2..]
        RETURN Ok(if exists AND len(value) > 0 then value else word)
    ELSE IF starts_with(rest, "-"):
        word = rest[1..]
        RETURN Ok(if exists then value else word)
    ELSE IF starts_with(rest, ":?"):
        msg = rest[2..]
        IF exists AND len(value) > 0: RETURN Ok(value)
        RETURN Err(name + ": " + (if len(msg) > 0 then msg else "parameter null or not set"))
    ELSE IF starts_with(rest, "?"):
        msg = rest[1..]
        IF exists: RETURN Ok(value)
        RETURN Err(name + ": " + (if len(msg) > 0 then msg else "parameter not set"))
    ELSE:
        RETURN Err("unsupported operator in ${" + expr + "}")
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `basic_subst` | Multiple `${VAR}` substitutions from process env + literal text | `ExactBytes` |
| `smoke` | `override_flag` | `-e KEY=VAL` overriding env, `-e DSN=a=b=c`, `-e EMPTY=` | `ExactBytes` |
| `conformance` | `unset_vs_empty` | Full matrix of `:-`, `-`, `:?`, `?` across set/empty/unset vars | `ExactBytes` |
| `conformance` | `escaping_dollars` | `$$`, `$${VAR}`, `$$$`, bare `$VAR`, trailing `$` at EOF | `ExactBytes` |
| `conformance` | `no_rescan_utf8` | Env value containing `${OTHER}` and UTF-8 emoji/CJK is NOT re-expanded | `ExactBytes` |
| `adversarial` | `strict_and_required_err` | `--strict` on unset var & `${VAR:?custom msg}` → exit `1`, stderr contains var & msg | `ExitAndNonEmptyStderr` |
| `adversarial` | `malformed_syntax` | Unclosed `${FOO`, `${}`, `${1BAD}`, `${A+B}` → exit `1` | `ExitAndNonEmptyStderr` |
| `adversarial` | `bad_cli_flags` | Unknown `--nope`, `-e NOEQUALS` → exit `2` | `ExitAndNonEmptyStderr` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_rss_20mb` | 20 MB template with 200,000 `${VAR}` expansions | `PeakRSS <= M_base + 24 MiB`, timeout `30s` | `DP-06` (streaming expansion) |
| `stress_scaling` | $N = 20{,}000$ vs $10N = 200{,}000$ substitutions | `ScalingRatio <= 15.0`, timeout `30s` | `DP-01` (no quadratic concat) |

---

## 6. Stdlib Reuse Contract (`envx`)

Export from `envx` for `#04–#100`:
- `ExpandTemplate(reader, writer, lookupFn, strict)` (reused by `#43 minibuild`, `#44 minish`)
- `OverlayEnv(baseEnv, overrides)` (pure immutable env-map overlay helper)
