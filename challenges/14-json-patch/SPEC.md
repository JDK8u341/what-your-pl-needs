# Challenge #14: RFC 6901 JSON Pointer & RFC 6902 Atomic JSON Patch (`json-patch`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#14` / `json-patch` |
| **Stage** | Stage 2 — Structured Data, Schemas, Layout & Observability (`#11–#20`) |
| **Host Primitive Tier** | `L1` (`argv`, regular file I/O, stdio) |
| **Harness Mode** | `cli-stdio` + `fs-sandbox` |
| **Primary Breakthrough** | All-or-nothing **transactional rollback semantics** (copy-on-write / persistent structural sharing / undo log), RFC 6901 pointer addressing, deep structural equality, and structural JSON diff synthesis |
| **Design Pressures** | `DP-04` (Atomic rollback when late op fails), `DP-13` (Deep-copy vs shallow-alias corruption on `copy`/`move` & self-descendant move rejection) |
| **Contributes Stdlib** | `jsonpatch` — RFC 6901 Pointer, RFC 6902 Atomic Patcher, Deep JSON Equality & Structural Diff |
| **Reuses Stdlib** | `#11` (`jsonx`), `#12` (`clispec`) |

---

## 1. Objective & Real-World Utility

Build `json-patch`, a structured JSON addressing and transactional patching library + CLI implementing **RFC 6901 (JSON Pointer)** and **RFC 6902 (JSON Patch)**. Its `PointerResolve` and `DeepEqual` primitives are directly reused by `#15` (`json-schema`) for `$ref` dereferencing, `const`/`enum`, and `uniqueItems`.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L1`)**: `argv`, `stdin`/`stdout`/`stderr`, regular file read/write, `exit`.
- **Honor-System Guideline**: Implement RFC 6901 unescaping, all 6 RFC 6902 operations, deep structural equality, and atomic rollback directly in `jsonpatch` without external patch libraries.

---

## 3. Exact CLI & Wire Contract

### Subcommands
```text
json-patch get   --pointer <PTR> [DOC.json]
json-patch apply --patch <PATCH.json> [--in-place <DOC.json> | DOC.json]
json-patch diff  <FROM.json> <TO.json>
```
- Unknown subcommand/flags, missing required flags, or passing both `--in-place` and positional `DOC.json` → exit `2` + non-empty `stderr`.

### Subcommand 1: `json-patch get --pointer <PTR> [DOC.json]`
- Evaluates **RFC 6901** `<PTR>` against JSON document (`DOC.json` or `-`/omitted `stdin`):
  - `""` (empty string) refers to the entire root document.
  - Any non-empty pointer MUST begin with `/` (otherwise exit `1`).
  - Split on `/` after the leading `/` into reference tokens; for each token decode **`~1` → `/` FIRST, then `~0` → `~`** (so `~01` decodes to `~1`, NOT `/`!).
  - Object lookup: exact key match (including empty key `""` addressed by `"/"`).
  - Array lookup: token MUST match `0|[1-9][0-9]*` (reject leading zeros like `"01"`, negative `"-1"`, and `"-"` on `get`!) and be `< len(array)`.
- Prints resolved JSON value (compact or canonical + `\n`), exits `0`. Missing target or invalid pointer → exit `1` + non-empty `stderr`.

### Subcommand 2: `json-patch apply --patch <PATCH.json> [--in-place <DOC.json> | DOC.json]`
- `<PATCH.json>` MUST be a JSON array of operation objects (non-array or invalid JSON → exit `1`).
- Supported **RFC 6902** operations (every op MUST have string `"op"` and valid RFC 6901 string `"path"`):
  1. **`add`** (`path`, `value` required):
     - If `path == ""`: replaces entire root document with deep copy of `value`.
     - If parent is Object: creates or replaces member key.
     - If parent is Array: token `"-"` appends to end; valid index `0 <= idx <= len` inserts before `idx` shifting elements right (`idx > len` or leading zero → fail!).
     - Missing parent container → fail!
  2. **`remove`** (`path` required):
     - Target MUST exist (`path == ""` or missing key or out-of-bounds index → fail!). Removes key or array element shifting subsequent elements left.
  3. **`replace`** (`path`, `value` required):
     - Target MUST exist (for `path == ""`, replaces whole root). Equivalent to atomic `remove` + `add` at `path`.
  4. **`move`** (`from`, `path` required):
     - `from` MUST exist.
     - **RFC 6902 §4.4 self-nesting guard**: `path` MUST NOT be a proper child/descendant of `from` (e.g., `from="/a/b"`, `path="/a/b/c"` → MUST fail with exit `1`!). Note `from == path` is a valid no-op if `from` exists.
     - Equivalent to `remove(from)` then `add(path, removed_val)`.
  5. **`copy`** (`from`, `path` required):
     - `from` MUST exist. **Deep-clones** the value at `from` (subsequent mutations to the copy MUST NOT mutate the original subtree!) and executes `add(path, clone)`.
  6. **`test`** (`path`, `value` required):
     - Target MUST exist and satisfy **RFC 6902 §4.6 deep structural equality**:
       - `null == null`, `bool == bool`, `string == string` (exact codepoints).
       - Numbers: mathematically equal (`1 == 1.0 == 1e0`, `-0 == 0`!).
       - Arrays: same length and pairwise deep-equal elements in order.
       - Objects: same key set and pairwise deep-equal values (independent of key order!).
     - Mismatch → fail!
- **Strict All-or-Nothing Atomicity (`DP-04`)**:
  - If operation `i` fails for ANY reason:
    - Exit `1`, emit diagnostic mentioning 0-based op index `i` to `stderr`.
    - In `stdout` mode: emit **0 bytes** to `stdout`.
    - In `--in-place <DOC.json>` mode: `<DOC.json>` on disk MUST remain **100% byte-for-byte identical** to before invocation!
  - On full success: emit resulting JSON + `\n` to `stdout` (or atomically overwrite `<DOC.json>` when `--in-place` is given, printing `0` bytes to `stdout`) and exit `0`.

### Subcommand 3: `json-patch diff <FROM.json> <TO.json>`
- Computes a valid RFC 6902 JSON Patch array transforming `<FROM.json>` into `<TO.json>` (handling object key add/remove/replace, recursive nested diffs, RFC 6901 `~0`/`~1` escaping for keys containing `~` or `/`, and array diffs).
- Prints patch JSON array + `\n` to `stdout`, exits `0`.

### Exit Codes
- `0`: Success.
- `1`: Pointer not found, patch/test failed (atomically rolled back), invalid JSON document/patch.
- `2`: CLI usage error.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### Atomic Patch Applier (Persistent / Copy-on-Write Strategy)
```text
FUNCTION apply_patch_atomic(root: Value, ops: Array<PatchOp>) -> Result<Value, Error>:
    // Pure FP languages use immutable persistent trees directly (zero upfront clone!).
    // Imperative languages clone once (or maintain an explicit undo log) so original `root` is untouched on error.
    working = deep_clone(root)

    FOR idx, op IN enumerate(ops):
        res = apply_single_op(working, op)
        IF res is Err(e):
            RETURN Err("op " + int_to_str(idx) + " (" + op.kind + ") failed: " + e)
        working = res.unwrap()

    RETURN Ok(working)

FUNCTION is_proper_prefix(from_tokens: List<String>, path_tokens: List<String>) -> bool:
    IF len(path_tokens) <= len(from_tokens): RETURN false
    FOR i FROM 0 TO len(from_tokens) - 1:
        IF from_tokens[i] != path_tokens[i]: RETURN false
    RETURN true
```

### RFC 6901 Pointer Token Unescaping
```text
FUNCTION parse_pointer(ptr: String) -> Result<List<String>, Error>:
    IF ptr == "": RETURN Ok([])
    IF ptr[0] != '/': RETURN Err("non-empty pointer must start with '/'")
    raw_tokens = split(ptr[1..], '/')
    out = []
    FOR t IN raw_tokens:
        // Decode ~1 before ~0 (or single-pass state machine!)
        decoded = empty_bytes()
        i = 0
        WHILE i < len(t):
            IF t[i] == '~':
                IF i + 1 >= len(t): RETURN Err("dangling '~' escape in pointer")
                IF t[i + 1] == '0': push_byte(decoded, '~')
                ELSE IF t[i + 1] == '1': push_byte(decoded, '/')
                ELSE: RETURN Err("invalid '~' escape in pointer")
                i += 2
            ELSE:
                push_byte(decoded, t[i]); i += 1
        append(out, decoded)
    RETURN Ok(out)
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `pointer_rfc6901_examples` | All RFC 6901 §5 examples (`""`, `"/foo"`, `"/foo/0"`, `"/"`, `"/a~1b"`, `"/c%d"`, `"/m~0n"`, `"/~01"` → `"~1"`) | `CanonicalJSON` |
| `conformance` | `rfc6902_all_ops` | Curated `json-patch-tests` (`spec_tests.json` & `tests.json`) covering `add`, `remove`, `replace`, `move`, `copy`, `test`, array `-` append, root replace `""`, numeric equality `1 == 1.0` | `CanonicalJSON` |
| `conformance` | `copy_no_aliasing` | `copy /a -> /b`, then `replace /b/x -> 99` leaves `/a/x` completely untouched! | `CanonicalJSON` |
| `conformance` | `diff_roundtrip` | `diff` on nested objects/arrays/escaped `a/b` & `c~d` keys, verified by feeding generated patch back into `apply` == `TO.json` | `CustomFunc` (`CanonicalJSON` round-trip) |
| `adversarial` | `atomic_rollback_inplace` | 10-op patch where ops 0..8 succeed and op 9 `test` fails under `--in-place doc.json` → exit `1` AND `doc.json` bytes 100% unchanged! | `AllOf` (`ExitAndNonEmptyStderr` + `CustomFunc` file-unchanged check) |
| `adversarial` | `self_move_and_bad_index` | `move /a/b -> /a/b/c`, leading-zero array index `/arr/01`, out-of-bounds add `/arr/99`, dangling `/~` → ALL exit `1` | `ExitAndNonEmptyStderr` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_atomic_20k_rollback` | 20,000-node JSON document + 50-op patch failing at op #50 (`--in-place`) | File byte-for-byte unchanged, exit `1`, `PeakRSS <= M_base + 48 MiB`, timeout `15s` | `DP-04`, `DP-13` |
| `stress_scaling_ops` | Applying $N = 1{,}000$ vs $10N = 10{,}000$ `add`/`replace`/`test` ops on an object document | `ScalingRatio <= 25.0`, `PeakRSS <= M_base + 48 MiB`, timeout `30s` | `DP-01`, `DP-13` |

---

## 6. Stdlib Reuse Contract (`jsonpatch`)

Export from `jsonpatch` for `#15–#100`:
- `ParsePointer(ptr)`, `EscapeToken(tok)`, `ResolvePointer(doc, ptr)` (directly reused in `#15 json-schema` `$ref`!)
- `DeepEqual(a, b)` (directly reused in `#15 json-schema` `const`/`enum`/`uniqueItems`!)
- `ApplyAtomic(doc, ops)` & `Diff(from, to)`
