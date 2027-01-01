# Challenge #15: JSON Schema Draft 2020-12 Core Validator (`json-schema`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#15` / `json-schema` |
| **Stage** | Stage 2 — Structured Data, Schemas, Layout & Observability (`#11–#20`) |
| **Host Primitive Tier** | `L1` (`argv`, regular file I/O, stdio) |
| **Harness Mode** | `cli-stdio` + `fs-sandbox` |
| **Primary Breakthrough** | Self-referential / cyclic `$ref` graph resolution with active-stack cycle detection, declarative boolean combinators (`allOf`/`anyOf`/`oneOf`/`not`, `if`/`then`/`else`), and full non-short-circuiting error-path aggregation |
| **Design Pressures** | `DP-03` (Deep recursive schema traversal), `DP-04` (Collecting ALL violation paths rather than throwing on the first error), `DP-13` (Direct & mutually recursive cyclic `$ref` infinite-loop guard) |
| **Contributes Stdlib** | `jsonschema` — JSON Schema Draft 2020-12 core validator & error-path reporter |
| **Reuses Stdlib** | `#02` (`utf8x`), `#05` (`mapx`), `#06` (`sortx`), `#11` (`jsonx`), `#12` (`clispec`), `#14` (`jsonpatch`) |

---

## 1. Objective & Real-World Utility

Build `json-schema`, a production-grade runtime data-contract validator implementing the **JSON Schema Draft 2020-12** core specification (excluding regex `pattern` and remote HTTP `$ref`, which unlock in Stages 4 and 6). It returns a complete, deterministically sorted JSON validation report listing every failing `instanceLocation` and `keywordLocation`.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L1`)**: `argv`, `stdin`/`stdout`/`stderr`, regular file read, `exit`.
- **Honor-System Guideline**: Implement schema validation, `$ref` resolution, cycle detection, and error aggregation directly in `jsonschema` using your own `#11` `jsonx` and `#14` `jsonpatch`; do not call third-party JSON Schema libraries.

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
json-schema --schema <SCHEMA.json> [DATA.json]
```
- `--schema <SCHEMA.json>`: Required path to JSON Schema document.
- `DATA.json`: Optional path to instance JSON document (`-` or omitted reads `stdin`).
- Missing `--schema`, unknown flags, unreadable file, invalid JSON syntax in schema or instance, or non-boolean/non-object root schema → exit `2` + non-empty `stderr`.

### Supported Draft 2020-12 Core Keyword Set
1. **Boolean Schemas**:
   - `true`: always valid.
   - `false`: always invalid (records keyword `"false"`).
2. **References & Cycle Guard (`$defs` / `definitions` / `$ref`)**:
   - Local fragment JSON Pointers (`"#"`, `"#/$defs/node"`, `"#/definitions/item"`, RFC 6901 §6 percent-decoding e.g. `"#/$defs/a%20b"`).
   - Draft 2020-12 semantics: sibling keywords alongside `$ref` ARE evaluated in addition to the referenced target!
   - Dangling `$ref` pointing to non-existent location → invalid schema (exit `2` + stderr).
   - **Productive recursion vs Non-productive cycle**:
     - Track the active call stack of `(target_schema_pointer, instance_pointer)` pairs.
     - A recursive tree/linked-list schema (e.g., `node.next` references `#/$defs/node`) visits `("#/$defs/node", "")`, then `("#/$defs/node", "/next")`, etc. — **distinct pairs, ALLOWED and valid!**
     - A non-productive cycle (e.g., `{"$ref": "#"}` or `A → B → A` at the **same** `instanceLocation`) re-enters an identical `(schema_ptr, instance_ptr)` already on the active stack → MUST NOT loop infinitely! Abort that branch cleanly and record error with `keyword: "$ref_cycle"` (`valid: false`, exit `1`).
3. **Type & Value Constraints**:
   - `type`: string or array of strings from `{"null", "boolean", "integer", "number", "string", "array", "object"}`.
     - Per JSON Schema Draft 2020-12: JSON numbers with zero fractional part (`1`, `1.0`, `1e2`, `-0.0`) satisfy BOTH `"integer"` AND `"number"`; booleans NEVER satisfy `"number"`/`"integer"`.
   - `const`: instance must deeply equal `const` (via `#14` `DeepEqual`).
   - `enum`: instance must deeply equal at least one element of `enum` array (via `#14` `DeepEqual`).
4. **Numeric Keywords** *(ignored if instance is not a JSON number)*:
   - `minimum`, `maximum`, `exclusiveMinimum`, `exclusiveMaximum`.
   - `multipleOf`: positive number `m > 0`; valid iff `instance / m` is an integer within floating tolerance `1e-9` (or exact rational/decimal arithmetic for decimals like `0.01` so `0.3` is a valid multiple of `0.1`!).
5. **String Keywords** *(ignored if instance is not a JSON string)*:
   - `minLength`, `maxLength`: counted strictly in **Unicode scalar values** (via `#02` `utf8x` `RuneCount`, NOT UTF-8 bytes and NOT UTF-16 code units — `"🚀"` has length `1`!).
6. **Array Keywords** *(ignored if instance is not a JSON array)*:
   - `minItems`, `maxItems`.
   - `uniqueItems`: if `true`, all elements must be pairwise distinct under `#14` `DeepEqual` (e.g., `[1, 1.0]` and `[{"a":1,"b":2}, {"b":2,"a":1}]` are duplicates!).
   - `prefixItems`: array of schemas validating element `i` for `0 <= i < min(len(instance), len(prefixItems))`.
   - `items`: schema validating elements at indices `i >= len(prefixItems)` (or all indices `i >= 0` if `prefixItems` is absent).
   - `contains` (with optional `minContains` default `1` and `maxContains`): counts array elements matching `contains` schema; valid iff `minContains <= matches` and (if `maxContains` present) `matches <= maxContains`.
7. **Object Keywords** *(ignored if instance is not a JSON object)*:
   - `minProperties`, `maxProperties`.
   - `required`: array of property names; emits one error per missing required key (full error aggregation!).
   - `properties`: map of `key → subschema`; evaluates every key present in BOTH instance and `properties`.
   - `additionalProperties`: schema applied to every instance key NOT listed in `properties` (if `additionalProperties: false`, each disallowed extra key records an error at `instanceLocation + "/" + escape(key)`!).
   - `dependentRequired`: map of `key → [req_keys...]`; if `key` is present in instance, every listed `req_key` must also be present.
8. **Boolean Combinators & Conditionals**:
   - `allOf`: every subschema must pass (collects errors from ALL failing branches!).
   - `anyOf`: at least one subschema must pass (if 0 pass, records error with `keyword: "anyOf"` at current `instanceLocation`).
   - `oneOf`: **exactly one** subschema must pass (if 0 or $\ge 2$ pass, records error with `keyword: "oneOf"` at current `instanceLocation`).
   - `not`: subschema must fail (if it passes, records error with `keyword: "not"` at current `instanceLocation`).
   - `if` / `then` / `else`: if `if` is present, evaluate it without leaking its sub-errors; if valid evaluate `then` (if present), else evaluate `else` (if present). (`then`/`else` without `if` are ignored.)

### Exact Output Format (`stdout`)
Always emit valid JSON + `\n`:
- **Valid instance (exit `0`)**:
  ```json
  {"valid": true, "errors": []}
  ```
- **Invalid instance (exit `1` + brief non-empty `stderr`)**:
  ```json
  {
    "valid": false,
    "errors": [
      {
        "instanceLocation": "/users/0/age",
        "keywordLocation": "#/properties/users/items/properties/age/minimum",
        "keyword": "minimum",
        "message": "value -5 is less than minimum 0"
      }
    ]
  }
  ```
  - `instanceLocation`: RFC 6901 JSON Pointer to the failing value (`""` for root).
  - `keywordLocation`: JSON Pointer from root schema `#` to the failing keyword (e.g., `"#/properties/age/minimum"` or `"#/$defs/node/required"`).
  - `keyword`: Exact failing keyword string (`"type"`, `"minimum"`, `"required"`, `"oneOf"`, `"false"`, `"$ref_cycle"`, etc.).
  - `message`: Non-empty human-readable diagnostic string (not matched verbatim by oracle per `T13`).
  - **Deterministic ordering**: Sort `errors` ascending by `(instanceLocation, keywordLocation, keyword)` via `#06` `sortx`!

### Exit Codes
- `0`: Instance is valid.
- `1`: Instance failed validation (or hit non-productive `$ref_cycle`).
- `2`: CLI error, unreadable file, malformed JSON, or invalid schema / dangling `$ref`.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### Cyclic-Safe Validator with Full Error Aggregation
```text
FUNCTION validate_node(root_schema, schema_node, schema_ptr, inst, inst_ptr, active_refs, errors):
    IF schema_node is Bool(true):  RETURN
    IF schema_node is Bool(false):
        append(errors, Err{inst_ptr, schema_ptr, "false", "disallowed by false schema"})
        RETURN

    // 1. Evaluate $ref with (target_ptr, inst_ptr) active-stack cycle guard
    IF map_has(schema_node, "$ref"):
        ref_str = schema_node["$ref"]
        target  = resolve_local_ref(root_schema, ref_str)?   // dangling -> exit 2
        cycle_key = ref_str + "\x00" + inst_ptr
        IF set_contains(active_refs, cycle_key):
            append(errors, Err{inst_ptr, schema_ptr + "/$ref", "$ref_cycle", "non-productive $ref cycle"})
            RETURN
        active_next = set_insert(active_refs, cycle_key)
        validate_node(root_schema, target, ref_str, inst, inst_ptr, active_next, errors)

    // 2. Evaluate all applicable independent keywords (NEVER short-circuit!)
    check_type_const_enum(schema_node, schema_ptr, inst, inst_ptr, errors)
    IF inst is Number: check_numeric(schema_node, schema_ptr, inst, inst_ptr, errors)
    IF inst is String: check_string_scalars(schema_node, schema_ptr, inst, inst_ptr, errors)
    IF inst is Array:  check_array(root_schema, schema_node, schema_ptr, inst, inst_ptr, active_refs, errors)
    IF inst is Object: check_object(root_schema, schema_node, schema_ptr, inst, inst_ptr, active_refs, errors)

    // 3. Boolean combinators (evaluate sub-branches into isolated temp error lists)
    IF map_has(schema_node, "allOf"):
        FOR i, sub IN enumerate(schema_node["allOf"]):
            validate_node(root_schema, sub, schema_ptr + "/allOf/" + i, inst, inst_ptr, active_refs, errors)

    IF map_has(schema_node, "anyOf"):
        passed = 0
        FOR i, sub IN enumerate(schema_node["anyOf"]):
            tmp = []
            validate_node(root_schema, sub, schema_ptr + "/anyOf/" + i, inst, inst_ptr, active_refs, tmp)
            IF len(tmp) == 0: passed += 1
        IF passed == 0:
            append(errors, Err{inst_ptr, schema_ptr + "/anyOf", "anyOf", "matched 0 branches"})

    IF map_has(schema_node, "oneOf"):
        passed = 0
        FOR i, sub IN enumerate(schema_node["oneOf"]):
            tmp = []
            validate_node(root_schema, sub, schema_ptr + "/oneOf/" + i, inst, inst_ptr, active_refs, tmp)
            IF len(tmp) == 0: passed += 1
        IF passed != 1:
            append(errors, Err{inst_ptr, schema_ptr + "/oneOf", "oneOf", "expected exactly 1 match"})

    IF map_has(schema_node, "not"):
        tmp = []
        validate_node(root_schema, schema_node["not"], schema_ptr + "/not", inst, inst_ptr, active_refs, tmp)
        IF len(tmp) == 0:
            append(errors, Err{inst_ptr, schema_ptr + "/not", "not", "matched negated schema"})

    IF map_has(schema_node, "if"):
        cond_errs = []
        validate_node(root_schema, schema_node["if"], schema_ptr + "/if", inst, inst_ptr, active_refs, cond_errs)
        IF len(cond_errs) == 0 AND map_has(schema_node, "then"):
            validate_node(root_schema, schema_node["then"], schema_ptr + "/then", inst, inst_ptr, active_refs, errors)
        ELSE IF len(cond_errs) > 0 AND map_has(schema_node, "else"):
            validate_node(root_schema, schema_node["else"], schema_ptr + "/else", inst, inst_ptr, active_refs, errors)
```

> **Stack-Depth Note (`DP-03`)**: Because Gate 2 tests a 1,500-deep recursive linked-list schema (`stress_recursive_tree_1500`), runtimes with small fixed call stacks (e.g., 1,000-frame limit) should lower `validate_node` to an explicit heap work-stack or trampoline so deep recursive schemas never stack-overflow.

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `valid_and_bool_schemas` | Boolean schemas `true`/`false` + basic object schema (`type`, `required`, `properties`, `minimum`) | `CanonicalJSON` |
| `conformance` | `types_numeric_unicode` | `1.0` matches `"integer"`, `true` fails `"number"`, `multipleOf: 0.1` accepts `0.3`, `minLength`/`maxLength` counts `"🚀"` as `1` Unicode scalar (NOT 4 bytes or 2 UTF-16 units!) | `CustomFunc` (`valid` + sorted error tuples) |
| `conformance` | `arrays_and_objects` | `prefixItems` + `items`, `uniqueItems` (`[1, 1.0]` & reordered objects detected as duplicates!), `contains`/`minContains`/`maxContains`, `additionalProperties: false`, `dependentRequired` | `CustomFunc` |
| `conformance` | `combinators_and_ifthenelse` | `allOf`, `anyOf`, `oneOf` (0 matches & 2 matches both fail; 1 match passes), `not`, `if`/`then`/`else` (without leaking `if` errors) | `CustomFunc` |
| `conformance` | `recursive_ref_tree` | Recursive linked-list / tree schema (`$defs/node` referencing `#/$defs/node` with sibling keywords) validating valid tree & pinpointing deep leaf violation | `CustomFunc` |
| `conformance` | `full_multi_error_aggregation` | Single object with 6 simultaneous violations across nested properties/arrays → ALL 6 exact `(instanceLocation, keywordLocation, keyword)` reported sorted! | `CustomFunc` |
| `adversarial` | `cyclic_ref_and_dangling` | Direct self-cycle `{"$ref": "#"}` and mutual cycle `A ↔ B` terminate cleanly with `keyword: "$ref_cycle"` (exit `1`); dangling `"#/$defs/nope"` → exit `2` | `CustomFunc` / `ExitAndNonEmptyStderr` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_recursive_tree_1500` | 1,500-deep recursive linked-list JSON validated against `$defs/node` schema with an invalid leaf at depth 1,500 | Pinpoints exact depth-1500 `instanceLocation`, `PeakRSS <= M_base + 48 MiB`, timeout `15s` | `DP-03`, `DP-13` |
| `stress_scaling_20k_records` | Array of $N = 2{,}000$ vs $10N = 20{,}000$ objects validated against multi-keyword schema (`allOf`, `if/then/else`, `required`, `enum`, `properties`, `additionalProperties`) | `ScalingRatio <= 25.0`, `PeakRSS <= M_base + 96 MiB`, timeout `30s` | `DP-01`, `DP-04` |

---

## 6. Stdlib Reuse Contract (`jsonschema`)

Export from `jsonschema` for `#16–#100`:
- `Validate(schemaVal, instanceVal) -> Result<ValidationReport, SchemaError>`
- `ValidationError{InstanceLocation, KeywordLocation, Keyword, Message}`
