# Challenge #12: Declarative POSIX/GNU CLI & Subcommand Parser (`cli-spec`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#12` / `cli-spec` |
| **Stage** | Stage 2 — Structured Data, Schemas, Layout & Observability (`#11–#20`) |
| **Host Primitive Tier** | `L1` (`argv`, `env`, regular file I/O) |
| **Harness Mode** | `cli-stdio` + `fs-sandbox` |
| **Primary Breakthrough** | Schema-driven configuration binding, typed coercion & validation, nested subcommand routing, multi-error accumulation, and automated `--help` synthesis |
| **Design Pressures** | `DP-04` (Distinguishing unset vs default vs env vs explicit empty CLI value `--tag=""`, plus collecting ALL errors rather than bailing on the first) |
| **Contributes Stdlib** | `clispec` — Reusable declarative CLI flag/subcommand/env parser & help generator for `#13–#100` |
| **Reuses Stdlib** | `#03` (`envx`), `#05` (`mapx`), `#11` (`jsonx`) |

---

## 1. Objective & Real-World Utility

Build `cli-spec`, a reusable declarative CLI argument & subcommand parser framework (`clispec`, inspired by `clap`/`getopt_long`) paired with a black-box JSON-driven harness CLI. By reading any CLI specification as JSON and emitting typed bindings + provenance + structured errors as JSON, `cli-spec` is 100% black-box testable across all paradigms while immediately serving as the CLI parsing library for `#13–#100`.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L1`)**: `argv`, `env`, regular file read, `stdout`/`stderr`, `exit`.
- **Honor-System Guideline**: Implement flag clustering, subcommand dispatch, type coercion, env fallback, and help generation directly in `clispec` rather than delegating to Go `flag`, Python `argparse`, `getopt`, or `clap`.

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
cli-spec parse --schema <SPEC.json> [-- <TARGET_ARGV...>]
cli-spec help  --schema <SPEC.json> [--subcommand <PATH>]
```
- `--schema <SPEC.json>`: Required path to CLI schema JSON file (or `-` to read schema from `stdin`).
- In `parse`: every argument AFTER `--` is passed as `TARGET_ARGV` to the parser defined by `SPEC.json` (if `--` is omitted, `TARGET_ARGV` is empty `[]`).
- In `help`: optional `--subcommand "a b"` (space-separated nested subcommand path) prints help for that subcommand; unknown subcommand path → exit `2`.
- Missing `--schema`, invalid `SPEC.json`, or bad `cli-spec` invocation itself → exit `2` + non-empty `stderr`.

### Input Schema Format (`SPEC.json`)
```json
{
  "name": "mytool",
  "description": "Demo CLI",
  "flags": [
    {
      "name": "verbose",
      "short": "v",
      "type": "bool",
      "default": false,
      "repeatable": true,
      "description": "Enable verbose logging"
    },
    {
      "name": "output",
      "short": "o",
      "type": "string",
      "env": "MYTOOL_OUT",
      "required": false,
      "default": "out.txt",
      "description": "Output file path"
    },
    {
      "name": "format",
      "type": "enum",
      "enum": ["json", "toml", "csv"],
      "default": "json"
    },
    { "name": "count", "short": "n", "type": "int", "default": 10 },
    { "name": "ratio", "type": "float" }
  ],
  "positionals": [
    { "name": "input", "type": "string", "required": true },
    { "name": "extra", "type": "string", "variadic": true }
  ],
  "subcommands": [
    {
      "name": "build",
      "description": "Build target",
      "flags": [],
      "positionals": [],
      "subcommands": []
    }
  ]
}
```
- **Flag types**: `"bool"`, `"int"` (signed 64-bit decimal integer, no spaces/trailing chars), `"float"` (finite IEEE-754 `f64`, reject `NaN`/`Inf`), `"string"`, `"enum"` (string matching an entry in `"enum": [...]`).
- **Flag fields**: `name` (required long name `--<name>`), `short` (optional 1-char ASCII `A-Za-z0-9` for `-<c>`), `type` (required), `default` (optional), `required` (bool, default `false`), `repeatable` (bool, default `false`), `env` (optional process env var name), `description` (optional).
- **Flag inheritance**: Flags declared on a parent command remain available inside nested subcommands (a child flag with the same `name` or `short` shadows the parent flag).
- **Positional fields**: `name` (required), `type` (default `"string"`), `required` (bool, default `false`), `default` (optional), `variadic` (bool, default `false`; valid only on the last positional, collects 0+ values as a JSON array).

### Exact POSIX/GNU Parsing Semantics
1. **Subcommand dispatch**: While the active command declares non-empty `subcommands` and `--` has not been seen, the first positional token matching a child subcommand's `name` transitions into that subcommand (supporting multi-level paths like `remote add`).
2. **Help intercept in `parse`**: If `--help` or `-h` appears in `TARGET_ARGV` before `--` (and no user flag shadows it), print the active command's deterministic help text to `stdout` and exit `0`.
3. **End-of-options `--`**: Standalone `--` terminates option parsing; all subsequent tokens are strictly positional (even tokens starting with `-`, e.g., `-- -weird-file --help`).
4. **Long flags**:
   - `--name=value`: binds `value` verbatim (including empty string `--tag=""` and leading dash `--pattern=-foo`!). For `bool`, accepts case-insensitive `true`/`false`/`1`/`0`; anything else records `INVALID_TYPE`.
   - `--name` (no `=`):
     - For `bool`: binds `true`.
     - For non-bool: consumes next argv token as value; if none left, records `MISSING_VALUE`.
   - `--no-<name>` (when `<name>` is a declared `bool` flag and no flag is literally named `no-<name>`): binds `false`.
5. **Short flags & clustering**:
   - Single `-` is treated as a **positional argument** (stdin convention!), NOT a flag!
   - `-abc` walks characters left-to-right:
     - If char `c` is a `bool` flag: binds `true` and continues to next char in cluster.
     - If char `c` is a non-bool flag: if remaining characters exist in the same token (`-ofile.txt` or `-n42`), binds that remainder immediately as its value! Otherwise consumes the next argv token (or records `MISSING_VALUE`).
     - Unknown short flag char → records `UNKNOWN_FLAG` with target `"-<c>"`.
6. **Repeatable vs Single flags**:
   - `repeatable: false` (default): **last-wins** if specified multiple times on CLI. Output value is the typed scalar (or `null` if unset with no default).
   - `repeatable: true`: collects every CLI occurrence in order into a JSON array (e.g., `-vvv` → `[true, true, true]`; `-e a -e b` → `["a", "b"]`). If unset on CLI and `env` is set, single-element array `[coerced_env]`; else if `default` given, `default`; else `[]`.
7. **Precedence & Source Tracking (`DP-04`)**:
   - Priority order: **`cli` > `env` > `default` > `unset`**.
   - An explicit empty CLI value (`--output=""` or `-o ""`) has source `"cli"` and value `""` — it MUST NOT fall back to `env` or `default`!
   - An environment variable present in process `env` with empty value `""` has source `"env"` and value `""` — it MUST NOT fall back to `default`!
8. **Multi-Error Accumulation (`DP-04`)**:
   - Do **NOT** abort on the first error! Finish scanning all `TARGET_ARGV` tokens and check all required flags/positionals, collecting EVERY error into `"errors"`.
   - Exact error codes:
     - `UNKNOWN_FLAG` (`target`: `"--foo"` or `"-x"`)
     - `MISSING_VALUE` (`target`: `"--out"` or `"-o"`)
     - `INVALID_TYPE` (`target`: `"--count"` or positional `name`)
     - `INVALID_ENUM` (`target`: `"--format"` or positional `name`)
     - `MISSING_REQUIRED` (`target`: `"--<flag_name>"` for required flags, `"<pos_name>"` for required positionals)
     - `UNEXPECTED_POSITIONAL` (`target`: offending token string)

### Exact Output Formats (`stdout`)
- **Success (`cli-spec parse`, exit `0`)** — valid JSON object:
  ```json
  {
    "ok": true,
    "command": ["mytool", "build"],
    "flags": { "verbose": [true], "output": "dist.bin", "ratio": null },
    "sources": { "verbose": "cli", "output": "env", "ratio": "unset" },
    "positionals": { "input": "main.src", "extra": ["a.src"] }
  }
  ```
- **Parse/Validation Failure (`cli-spec parse`, exit `1` + brief non-empty `stderr`)** — valid JSON object to `stdout`:
  ```json
  {
    "ok": false,
    "errors": [
      { "code": "UNKNOWN_FLAG", "target": "--bogus", "message": "..." },
      { "code": "INVALID_TYPE", "target": "--count", "message": "..." },
      { "code": "MISSING_REQUIRED", "target": "input", "message": "..." }
    ]
  }
  ```
- **Help Output (`cli-spec help` or `--help`/`-h`, exit `0`)**:
  Plain text containing: `USAGE: <command path>`, description (if non-empty), `SUBCOMMANDS:` section listing each subcommand's name & description (if any), `FLAGS:` section listing `-s, --name` & description (if any), and `ARGUMENTS:` section listing each positional's name (if any).

### Exit Codes
- `0`: Valid parse or help output.
- `1`: One or more CLI validation errors in `TARGET_ARGV` (`"ok": false` JSON on `stdout` + non-empty `stderr`).
- `2`: Invalid `cli-spec` invocation, unreadable file, or invalid `SPEC.json`.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

```text
FUNCTION parse_argv(root_spec, argv, env_lookup) -> ParseOutcome:
    cmd_path    = [root_spec.name]
    active_spec = root_spec
    visible_flags = collect_flags(root_spec)      // name -> FlagDef, short -> FlagDef
    cli_values  = {}                              // name -> List<String>
    pos_tokens  = []
    errors      = []
    end_of_opts = false
    i           = 0

    WHILE i < len(argv):
        tok = argv[i]
        IF NOT end_of_opts AND tok == "--":
            end_of_opts = true; i += 1; CONTINUE

        IF NOT end_of_opts AND (tok == "--help" OR tok == "-h") AND NOT shadowed(visible_flags, tok):
            RETURN HelpRequested(render_help(cmd_path, active_spec, visible_flags))

        IF NOT end_of_opts AND starts_with(tok, "--"):
            i = parse_long_flag(tok, argv, i, visible_flags, cli_values, errors)
            CONTINUE

        IF NOT end_of_opts AND len(tok) >= 2 AND tok[0] == '-':
            i = parse_short_cluster(tok[1..], argv, i, visible_flags, cli_values, errors)
            CONTINUE

        // Positional or subcommand dispatch
        IF NOT end_of_opts AND len(pos_tokens) == 0 AND has_subcommand(active_spec, tok):
            active_spec = get_subcommand(active_spec, tok)
            append(cmd_path, tok)
            visible_flags = merge_flags(visible_flags, active_spec.flags)
            i += 1; CONTINUE

        append(pos_tokens, tok)
        i += 1

    // Phase 2: Resolve precedence (cli > env > default > unset) & coerce all flags
    flags_out = {}; sources_out = {}
    FOR f IN visible_flags:
        resolve_flag(f, cli_values, env_lookup, flags_out, sources_out, errors)

    // Phase 3: Bind & coerce positional arguments
    pos_out = {}
    bind_positionals(active_spec.positionals, pos_tokens, pos_out, errors)

    IF len(errors) > 0: RETURN ValidationFailure(errors)
    RETURN Success(cmd_path, flags_out, sources_out, pos_out)
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `basic_flags_and_pos` | Long `--count 42`, short `-o out.txt`, positional `input` + variadic `extra` | `CanonicalJSON` |
| `conformance` | `short_clustering_attached` | `-vv -ofile.bin` and `-vvofile.bin` + `--no-color` bool negation + `--flag=val` with leading dash `--pat=-x` | `CanonicalJSON` |
| `conformance` | `end_of_opts_and_dash` | Standalone `-` as positional + `-- --not-a-flag --help -x` treated strictly as positionals | `CanonicalJSON` |
| `conformance` | `precedence_empty_values` | Explicit `--tag=""` overrides `ENV_TAG=from_env` (`source="cli"`); `ENV_TAG=""` overrides default (`source="env"`); unset uses default (`source="default"`); no default (`source="unset"`, `null`) | `CanonicalJSON` |
| `conformance` | `nested_subcommands` | 2-level subcommand (`tool remote add`) with inherited global flag + child flag shadowing + `help --subcommand "remote add"` | `CanonicalJSON` / `CustomFunc` |
| `adversarial` | `multi_error_accumulation` | Single invocation triggering `UNKNOWN_FLAG`, `INVALID_TYPE`, `INVALID_ENUM`, `MISSING_REQUIRED`, `UNEXPECTED_POSITIONAL` simultaneously → ALL 5 collected, exit `1` | `CustomFunc` (validates `ok=false` & exact `(code, target)` set) |
| `adversarial` | `missing_value_and_bad_schema` | Trailing `-o` → `MISSING_VALUE` (exit `1`); malformed `SPEC.json` → exit `2` | `CustomFunc` / `ExitAndNonEmptyStderr` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_large_schema_argv` | Schema with 200 flags + $N = 200$ vs $10N = 2{,}000$ repeated short flags & variadic args (~10 KB cmdline, safe under Windows 32 KB limit) | Exact output, `ScalingRatio <= 25.0`, `PeakRSS <= M_base + 32 MiB`, timeout `15s` | `DP-01`, `DP-04` (Windows 32 KB cmdline safe!) |

---

## 6. Stdlib Reuse Contract (`clispec`)

Export from `clispec` for `#13–#100`:
- `CommandSpec`, `FlagSpec`, `PositionalSpec`, `Parse(spec, argv, envLookup)`
- `RenderHelp(cmdPath, spec)` (reused directly by `#13–#20` and beyond!)
