# Challenge #90: C ABI / FFI Bridge & Native Dynamic Plugin Host (`c-ffi-bridge`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#90` / `c-ffi-bridge` |
| **Stage** | Stage 9 — TUI, Media, Simulation, ISA & Native ABI (`#81–#90`) |
| **Host Primitive Tier** | `L6` (Dynamic library loading `dlopen`/`LoadLibraryW` + platform C ABI / FFI) |
| **Harness Mode** | `ffi-abi-fixture` |
| **Primary Breakthrough** | Bidirectional **C ABI / FFI interoperability**: dynamic shared-library loading (`libwypn_ffi_fixture.{so,dylib,dll}`), platform struct alignment & implicit padding marshaling (by value and by pointer), NUL-terminated C strings & explicit-length byte buffers, out-parameters, zero-leak native heap ownership audited via `ffi_audit_leaks() == 0`, and stateless `C -> PL` callbacks passing opaque `void* user_ctx` |
| **Design Pressures** | `DP-07` (50,000 native `wypn_alloc_buf` / `wypn_free_buf` cycles audited strictly by `ffi_audit_leaks() == 0` — 1 leaked block fails!), `DP-15` (Platform C struct padding `{ uint8_t tag; double value; int32_t count; uint8_t flag; }` where naive packed-byte marshaling fails, plus safe `C -> PL` callback trampoline across GC/runtime stacks) |
| **Contributes Stdlib** | `ffix` — Dynamic shared-library loader & C ABI fixture bridge (`dlopen`/`LoadLibraryW`, struct/buffer/callback marshaling) |
| **Reuses Stdlib** | `#11` (`jsonx`), `#12` (`clispec`), `#88` (`elfx`) |

---

## 1. Objective & Real-World Utility

Build `c-ffi-bridge`, a native C ABI dynamic plugin bridge (`ffix`) and JSON task dispatcher that loads the cross-platform standard C shared library **`libwypn_ffi_fixture.{so,dylib,dll}`** (compiled on demand by the harness or caller from `wypn_ffi_fixture.h` / `wypn_ffi_fixture.c`) and executes all **12 deterministic C ABI interoperability contracts** including padded structs, out-parameters, zero-leak allocation audits, and `C -> PL` callbacks.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L6`)**:
  - `L6`: Dynamic library loading (`dlopen`/`dlsym`/`dlclose` on POSIX; `LoadLibraryW`/`GetProcAddress`/`FreeLibrary` on Windows) and the target language's standard C ABI / FFI / Host bridge (`cgo`, `extern "C"`, `ctypes`/`libffi`, Haskell `ccall`, BEAM NIF/Port, Roc Platform Host), plus `L1` file/stdio I/O for CLI task JSON.
  - Note for Go implementations: `ffix` uses standard `cgo` on both POSIX (`#include <dlfcn.h>`) and Windows (`#include <windows.h>`) with thin typed C function-pointer dispatchers and `void* user_ctx` trampolines (never unsafe Plan9 goroutine-stack `.s` calls).
- **Honor-System Guideline**: Dynamically load the `--lib <path>` library at runtime and invoke all 12 symbols via the language's genuine C ABI mechanism; do **not** hardcode expected fixture outputs in target language code or re-implement the fixture arithmetic in the target language. Zero anti-cheat policing is performed by `wypn`.

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
c-ffi-bridge --lib <PATH_TO_SHLIB> [--task <TASK.json|->]
```
If `--task` is omitted or `-`, read UTF-8 JSON task specification from `stdin`. Missing `--lib`, nonexistent library/symbol, or invalid flags → diagnostic to `stderr`, exit `1` or `2`.

### Standard C Fixture ABI Contract (`wypn_ffi_fixture.h`)
The loaded shared library exports:
```c
typedef struct {
    uint8_t  tag;
    double   value;
    int32_t  count;
    uint8_t  flag;
} WypnPaddedStruct;

typedef struct {
    uint64_t         id;
    WypnPaddedStruct inner;
    double           score;
} WypnNestedStruct;

typedef struct {
    int32_t  key;
    uint32_t flags;
    double   weight;
} WypnSortItem;
```
Exact 12 contracts + audit reset:
1. `double wypn_scalar_arith(int32_t a, uint64_t b, double c)`
2. `uint64_t wypn_u64_mix(uint64_t x, uint64_t y)`
3. `double wypn_struct_eval_val(WypnPaddedStruct s)`
4. `int32_t wypn_struct_eval_ptr(const WypnPaddedStruct* s, WypnNestedStruct* out)`
5. `int32_t wypn_cstr_upper_len(const char* in_cstr, char* out_buf, size_t out_cap)`
6. `uint32_t wypn_bytes_xor(const uint8_t* in_buf, size_t len, uint8_t key, uint8_t* out_buf)`
7. `uint8_t* wypn_alloc_buf(size_t len, uint8_t fill)` *(increments atomic `active_allocs`)*
8. `void wypn_free_buf(uint8_t* ptr)` *(decrements `active_allocs`)*
9. `int32_t wypn_out_param_div(int64_t num, int64_t den, int64_t* out_quot, int64_t* out_rem, int32_t* out_err)`
10. `int32_t wypn_qsort_structs(WypnSortItem* items, size_t count, int32_t (*cmp)(const WypnSortItem*, const WypnSortItem*, void*), void* user_ctx)`
11. `int64_t wypn_fold_i64(const int64_t* vals, size_t count, int64_t init, int64_t (*step)(int64_t, int64_t, void*), void* user_ctx)`
12. `int64_t ffi_audit_leaks(void)` *(returns `active_allocs`, plus `void wypn_reset_audit(void)`)*

### JSON Task Input & Output Schema
Input JSON (`#11 jsonx`):
```json
{
  "ops": [
    {"op": "scalar_arith", "a": -7, "b": 10000000000, "c": 2.5},
    {"op": "u64_mix", "x": 123456789, "y": 987654321},
    {"op": "struct_eval_val", "tag": 3, "value": 4.25, "count": 10, "flag": 1},
    {"op": "struct_eval_ptr", "id": 99, "inner": {"tag": 2, "value": 1.5, "count": 4, "flag": 0}},
    {"op": "cstr_upper_len", "in": "Hello, FFI!", "cap": 64},
    {"op": "bytes_xor", "bytes": [1, 2, 3, 255], "key": 170},
    {"op": "alloc_roundtrip", "count": 50000, "len": 64, "fill": 65},
    {"op": "out_param_div", "num": -17, "den": 5},
    {"op": "qsort_structs", "order": "asc_key_desc_flags", "items": [{"key": 10, "flags": 1, "weight": 7.0}]},
    {"op": "fold_i64", "mode": "weighted_sum", "mul": 3, "init": 10, "vals": [1, 2, 3, 4]}
  ]
}
```
- Before running `"ops"`, calls `wypn_reset_audit()` (if exported); after completing all `"ops"`, calls `ffi_audit_leaks()`.
- Prints canonical JSON to `stdout`:
  ```json
  {
    "results": [ ... ],
    "active_allocs": 0
  }
  ```
- If `active_allocs != 0` or any C function returns an unexpected fatal error, sets `active_allocs` accurately (or exits `1` on missing symbols / bad library).

### Exit Codes
- `0`: Success.
- `1`: Failed to load `--lib`, missing exported symbol, invalid task JSON, or `wypn_free_buf` error.
- `2`: Invalid CLI flags/arguments.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### C ABI Marshaling & Stateless `void* user_ctx` Callback Bridge (`ffix`)
```text
FUNCTION run_ffi_tasks(lib_path: String, tasks: Array<Task>) -> Result<Report, Error>:
    handle = dlopen_or_loadlibrary(lib_path)
    DEFER dlclose_or_freelibrary(handle)
    syms = resolve_all_12_symbols(handle)
    syms.wypn_reset_audit()

    results = []
    FOR t IN tasks:
        MATCH t.op:
            "struct_eval_val":
                // Construct C-ABI-aligned WypnPaddedStruct (NEVER manually pack bytes without alignment!)
                c_s = C_WypnPaddedStruct{tag: t.tag, value: t.value, count: t.count, flag: t.flag}
                push(results, syms.wypn_struct_eval_val(c_s))
            "alloc_roundtrip":
                FOR i = 0 TO t.count - 1:
                    ptr = syms.wypn_alloc_buf(t.len, t.fill)
                    verify_first_and_last_byte(ptr, t.len, t.fill)
                    syms.wypn_free_buf(ptr)                  // immediate paired free!
                push(results, {"verified": t.count})
            "qsort_structs":
                // Register stateless/ctx-only C callback trampoline (passes order_mode via void* user_ctx)
                ctx_token = register_ctx(t.order)
                DEFER unregister_ctx(ctx_token)
                syms.wypn_qsort_structs(c_items, len(c_items), c_cmp_trampoline, ctx_token)
                push(results, copy_back_items(c_items))
            ...
    leaks = syms.ffi_audit_leaks()
    RETURN Ok(Report{results: results, active_allocs: leaks})
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `ffi_all_12_contracts` | Compile `wypn_ffi_fixture.{h,c}` on demand, invoke all 12 contracts (scalars, padded struct val/ptr, C-string, XOR bytes, out-param div & div-by-0, alloc/free, `qsort` callback, `fold_i64` callback) and verify exact results + `active_allocs == 0` | `CustomRun` (`ffi-abi-fixture`) |
| `conformance` | `ffi_padded_struct_and_callback_ctx` | Adversarial struct alignment values (`uint8` + `double` + `int32` + `uint8`), empty/UTF-8 strings, buffer cap truncation, and `qsort_structs` on 1,000 items with distinct `user_ctx` modes (`asc_key_desc_flags` vs `desc_key`) | `CustomRun` (`ffi-abi-fixture`) |
| `adversarial` | `ffi_bad_lib_and_bad_task_json` | Nonexistent `--lib` path, missing symbol shared library, malformed JSON task → exit `1` with non-empty `stderr`; missing `--lib` flag → exit `2` | `CustomRun` (`ffi-abi-fixture`) |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_50k_alloc_free_and_1k_qsort` | `N=5,000` vs `10N=50,000` `wypn_alloc_buf`/`wypn_free_buf` FFI round-trips + `1,000`-item `wypn_qsort_structs` callback sort | `active_allocs == 0` (zero leaks!), exact sorted output, `PeakRSS <= M_base + 32 MiB`, `ScalingRatio <= 25.0`, timeout `30s` | `DP-07`, `DP-15` |

---

## 6. Stdlib Reuse Contract (`ffix`)

Export from `ffix` for `#91–#100`:
- `SharedLib` (`Open`, `Close`, `Resolve`)
- `FixtureBridge` (typed C ABI wrappers + callback context registry)
