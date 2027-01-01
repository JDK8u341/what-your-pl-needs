# Challenge #13: TOML v1.0 Codec & Layered Config Merger (`toml-cfg`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#13` / `toml-cfg` |
| **Stage** | Stage 2 — Structured Data, Schemas, Layout & Observability (`#11–#20`) |
| **Host Primitive Tier** | `L1` (`argv`, `env`, regular file I/O) |
| **Harness Mode** | `cli-stdio` + `fs-sandbox` |
| **Primary Breakthrough** | Path-indexed nested table tree construction (`[a.b]`, `[[a.b]]`, dotted keys), strict TOML v1.0 redefinition/immutability conflict invariants, rich literal & civil date/time parsing, and layered deep-merge with provenance tracking |
| **Design Pressures** | `DP-04` (Fine-grained semantic conflict diagnostics), `DP-13` (Nested immutable tree updates vs mutable table aliasing hazards) |
| **Contributes Stdlib** | `tomlx` — Full TOML v1.0 decoder, encoder & layered provenance merger |
| **Reuses Stdlib** | `#02` (`utf8x`), `#05` (`mapx`), `#11` (`jsonx`), `#12` (`clispec`) |

---

## 1. Objective & Real-World Utility

Build `toml-cfg`, a full **TOML v1.0** decoder/encoder implementing the official language-agnostic **`toml-lang/toml-test` v1.0** tagged-JSON protocol, plus a real-world layered configuration merger (`base.toml` ← `override.toml` ← `ENV_PREFIX__*` ← `--set key=val`) with leaf-level provenance tracking.

This module (`tomlx`) powers configuration loading in `#20` (`structlog`), `#43` (`minibuild`), `#48` (`bench-tap`), and Stage 6–10 services.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L1`)**: `argv`, `env`, regular file read, `stdout`/`stderr`, `exit`.
- **Honor-System Guideline**: Implement the TOML v1.0 lexer, table-state tree builder, date-time validator, and encoder yourself in `tomlx` without calling external TOML libraries or `tomllib`.

---

## 3. Exact CLI & Wire Contract

### Subcommands
```text
toml-cfg decode [FILE]
toml-cfg encode [FILE]
toml-cfg merge  --layer NAME=FILE [--layer NAME=FILE]... [--env-prefix PREFIX] [--set PATH=TOML_VAL]...
```
- Unknown subcommand/flags or malformed `--layer`/`--set` syntax → exit `2` + non-empty `stderr`.

### Subcommand 1: `toml-cfg decode [FILE]` (`toml-test` v1.0 Decoder Protocol)
Parses strict **TOML v1.0** from `FILE` (or `-`/omitted `stdin`) and prints **`toml-test` v1.0 tagged JSON** to `stdout` (exit `0`), or rejects invalid TOML with exit `1` + non-empty `stderr`:

| TOML Type | Tagged JSON Representation |
| :--- | :--- |
| Table | `{ "k1": ..., "k2": ... }` |
| Array / `[[array-of-tables]]` | `[ ... ]` |
| String | `{"type": "string", "value": "..."}` |
| Integer | `{"type": "integer", "value": "<base-10 signed i64>"}` |
| Float | `{"type": "float", "value": "<decimal or inf / -inf / nan>"}` |
| Boolean | `{"type": "bool", "value": "true" \| "false"}` |
| Offset Date-Time | `{"type": "datetime", "value": "<RFC 3339 normalized>"}` |
| Local Date-Time | `{"type": "datetime-local", "value": "YYYY-MM-DDTHH:MM:SS[.frac]"}` |
| Local Date | `{"type": "date-local", "value": "YYYY-MM-DD"}` |
| Local Time | `{"type": "time-local", "value": "HH:MM:SS[.frac]"}` |

### Required TOML v1.0 Language & Conflict Rules
1. **UTF-8 & Control Bytes**: Input must be valid UTF-8; bare control chars `0x00..0x08`, `0x0B`, `0x0C`, `0x0E..0x1F`, `0x7F` are forbidden in comments and strings (except `\t` `0x09`; `\r` only as `\r\n`!).
2. **Keys**: Bare `[A-Za-z0-9_-]+`, basic quoted `"..."`, literal quoted `'...'`, and dotted keys `a.b."c.d" = 1`.
3. **Strings**:
   - Basic `"..."` (escapes `\b\t\n\f\r\"\\\uXXXX\UXXXXXXXX`; reject surrogates & codepoints `> U+10FFFF`!).
   - Multi-line basic `"""..."""` (strip single immediate newline after opening `"""`; line-ending backslash `\` trims trailing spaces/tabs/newlines; 1 or 2 `"` before closing `"""` belong to content).
   - Literal `'...'` (no escaping) and multi-line literal `'''...'''` (strip immediate leading newline; 1–2 `'` before closing `'''`).
4. **Numbers**:
   - Integers (signed 64-bit; overflow → exit `1`): decimal (`+`/`-`, no leading zeros like `01`), `0x` hex, `0o` octal, `0b` binary (no leading `+`/`-` on non-decimal bases!). Underscore `_` MUST be surrounded by valid digits on BOTH sides (`1_000` ok; `_1`, `1_`, `1__0`, `0x_1` invalid!).
   - Floats: decimal with `.` and/or `e`/`E`, `inf`/`+inf`/`-inf`/`nan`/`+nan`/`-nan`; require digits on both sides of `.` (`1.` and `.5` invalid!).
5. **Date/Time Validation**:
   - Accept `T`, `t`, or single space `' '` separator between date and time (normalize to `T` in tagged JSON `value`; normalize `z` to `Z`).
   - Strictly validate civil calendar dates (month `01..12`, day valid for month & leap year — reject `2023-02-29`, accept `2024-02-29`, `2000-02-29`, reject `1900-02-29`!), hours `00..23`, minutes `00..59`, seconds `00..59` (allow `60` leap second or reject cleanly — let's accept `00..59`, offsets `-23:59..+23:59`).
6. **Table & Immutability Conflict Invariants (MUST exit `1`!)**:
   Track every table node's origin kind: `EXPLICIT` (`[a.b]`), `IMPLICIT` (auto-created super-table when `[a.b.c]` is seen first), `DOTTED` (created by dotted key `a.b.c = 1`), `INLINE` (`{ x = 1 }`), or `ARRAY_TABLE_ELEM` (element of `[[a.b]]`):
   - Duplicate key in same table → **reject**.
   - Re-declaring an `EXPLICIT` table `[a.b]` → **reject**.
   - Opening `[a.b]` when `a.b` was created as `DOTTED` (`a.b.c = 1` then `[a.b]`) → **reject**!
   - Opening `[a.b]` when `a.b` was created as `IMPLICIT` (`[a.b.c]` then `[a.b]`) → **ALLOWED** (promotes to `EXPLICIT`)!
   - Adding keys via dotted key or `[table]` into an `INLINE` table → **reject** (inline tables are immutable and single-line with no trailing comma in TOML 1.0!).
   - Defining `[[a]]` when `a` was already defined as a static array `a = []` → **reject**!

### Subcommand 2: `toml-cfg encode [FILE]` (`toml-test` v1.0 Encoder Protocol)
Reads `toml-test` v1.0 tagged JSON and emits valid, deterministic TOML v1.0 text (sorted keys, proper key quoting for non-bare keys, proper escaping) to `stdout` (exit `0`; invalid tagged JSON → exit `1`).

### Subcommand 3: `toml-cfg merge` (Layered Config + Provenance)
- `--layer NAME=FILE` (repeatable, at least 1 required): loads each TOML file in order.
  - Deep merge rule: when both old and new values at a path are Tables, recursively merge keys; otherwise (scalar or array) the later layer **replaces** the earlier value wholesale (removing stale provenance entries of any replaced subtree!).
- `--env-prefix PREFIX` (optional, e.g., `APP__`): inspects all process `env` variables starting with `PREFIX` (sorted by variable name for determinism!), splits remainder on `__` into lowercased dotted key segments (e.g., `APP__DB__PORT=5432` → `db.port`). Value parsing: if the env string parses as a valid TOML `bool`, `integer`, `float`, or quoted string `"..."`/`'...'`, use that typed TOML value; otherwise treat it as a TOML `string`. Provenance tag: `"env:<FULL_ENV_VAR_NAME>"`.
- `--set PATH=TOML_VAL` (repeatable): splits on first `=`, parses `PATH` as TOML dotted key path and `TOML_VAL` as any valid TOML value literal (invalid → exit `1`), overlays with provenance tag `"cli"`.
- **Output (`stdout`, exit `0`)**: Valid JSON with two keys:
  ```json
  {
    "config": { ... },
    "provenance": {
      "db.host": "base",
      "db.port": "env:APP__DB__PORT",
      "debug": "cli"
    }
  }
  ```
  where `"config"` is `toml-test` tagged JSON and `"provenance"` maps every leaf dotted path (bare keys unquoted; keys with `.`/spaces escaped as quoted segments) to its winning source name.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### Table-Origin State Machine (`DP-13`)
```text
ENUM TableOrigin { ROOT, EXPLICIT, IMPLICIT, DOTTED, INLINE, ARRAY_ELEM }
STRUCT TableNode:
    origin:  TableOrigin
    entries: Map<String, TomlVal>

FUNCTION navigate_for_table_header(root: TableNode, path: List<String>, is_array_table: bool) -> Result<TableNode, Error>:
    cur = root
    FOR i FROM 0 TO len(path) - 2:
        seg = path[i]
        IF NOT map_has(cur.entries, seg):
            child = TableNode{origin: IMPLICIT, entries: {}}
            map_put(cur.entries, seg, TomlVal.Table(child))
            cur = child
        ELSE:
            v = map_get(cur.entries, seg)
            IF v is TomlVal.Table(t):
                IF t.origin == INLINE: RETURN Err("cannot extend inline table")
                cur = t
            ELSE IF v is TomlVal.ArrayOfTables(arr):
                cur = last(arr)    // [a.b] attaches to most recent [[a]] element!
            ELSE:
                RETURN Err("key conflict: expected table at " + seg)

    last_seg = path[len(path) - 1]
    IF is_array_table:
        IF NOT map_has(cur.entries, last_seg):
            elem = TableNode{origin: ARRAY_ELEM, entries: {}}
            map_put(cur.entries, last_seg, TomlVal.ArrayOfTables([elem]))
            RETURN Ok(elem)
        v = map_get(cur.entries, last_seg)
        IF v is TomlVal.ArrayOfTables(arr):
            elem = TableNode{origin: ARRAY_ELEM, entries: {}}
            append(arr, elem)
            RETURN Ok(elem)
        RETURN Err("cannot append [[array-table]] to non-array-table")
    ELSE:
        IF NOT map_has(cur.entries, last_seg):
            t = TableNode{origin: EXPLICIT, entries: {}}
            map_put(cur.entries, last_seg, TomlVal.Table(t))
            RETURN Ok(t)
        v = map_get(cur.entries, last_seg)
        IF v is TomlVal.Table(t) AND t.origin == IMPLICIT:
            t.origin = EXPLICIT    // allowed: defining super-table after sub-table!
            RETURN Ok(t)
        RETURN Err("redefinition of table: " + last_seg)
```

> **Note for Pure FP PLs**: Thread the root tree via path-update functions `update_path(root, path, updater) -> Result<TableNode, Error>` instead of returning a mutable reference to `cur`; keep `current_header_path` as a `List<String>` in parser state!

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `decode_all_types` | All 10 TOML v1.0 value types (string, int, float, bool, 4 datetimes, array, table) → tagged JSON (floats compared numerically incl. `inf`/`-inf`/`nan`) | `CustomFunc` (tagged-JSON oracle) |
| `conformance` | `strings_and_numbers` | Multi-line `"""`/`'''` leading newline & `\` line-trimming, `\U0001F600`, `0x`/`0o`/`0b`, underscores, `inf`/`-inf`/`nan` | `CustomFunc` (tagged-JSON oracle) |
| `conformance` | `tables_arrays_dotted` | `[a.b.c]` followed by super-table `[a.b]` (valid!), `[[products]]` nested `[[products.tags]]`, inline tables, dotted keys | `CanonicalJSON` |
| `conformance` | `encode_roundtrip` | `encode` tagged JSON → TOML → `decode` produces semantically identical tagged JSON (including special quoted keys & datetimes) | `CanonicalJSON` |
| `conformance` | `layered_merge_provenance` | 2 TOML layers + `APP__DB__PORT=5433` env + `--set debug=true` verifying deep table merge, array replacement, and exact `provenance` map | `CanonicalJSON` |
| `adversarial` | `conflict_invariants` | Duplicate key, duplicate `[a]`, dotted-then-header (`a.b = 1` then `[a]`), extending inline table, `a = []` then `[[a]]`, multiline inline table, bad underscore `1__0`, `01`, `2023-02-29` → ALL exit `1` | `ExitAndNonEmptyStderr` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_scaling_tables` | TOML document with $N = 1{,}000$ vs $10N = 10{,}000$ nested `[[items]]` entries + dotted keys via `decode` | `ScalingRatio <= 25.0`, `PeakRSS <= M_base + 64 MiB`, timeout `30s` | `DP-01`, `DP-13` |

---

## 6. Stdlib Reuse Contract (`tomlx`)

Export from `tomlx` for `#14–#100`:
- `Parse(bytes) -> Result<TomlTable, Error>` & `Encode(table) -> Bytes`
- `ToTaggedJSON(val)` / `FromTaggedJSON(jsonVal)`
- `MergeLayers(layers, envPrefix, overrides) -> (TomlTable, ProvenanceMap)` (reused in `#20 structlog`, `#43 minibuild`, `#48 bench-tap`)
