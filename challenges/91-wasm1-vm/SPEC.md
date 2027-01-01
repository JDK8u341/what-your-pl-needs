# Challenge #91: WebAssembly 1.0 Core Runtime & Validator (`wasm1-vm`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#91` / `wasm1-vm` |
| **Stage** | Stage 10 — Language Engineering, Toolchains & Production Capstone (`#91–#100`) |
| **Host Primitive Tier** | `L1+L2` (File I/O + `libm` IEEE-754 float math) |
| **Harness Mode** | `fs-sandbox` |
| **Primary Breakthrough** | Complete **[W3C WebAssembly 1.0 Core MVP](https://webassembly.github.io/spec/core/)** binary decoder (strict overlong LEB128 rejection via `#26 bitpackx`), **pre-execution polymorphic stack validator** (handling `unreachable`/`br`/`br_table`/`return` stack polymorphism), explicit heap value/frame stack interpreter (immune to host stack overflow), 64 KiB paged linear memory bounds trapping, `call_indirect` table dispatch, IEEE-754 `trunc`/div traps, deterministic **`--fuel N`** metering, and minimal WASI Preview 1 (`fd_write`, `proc_exit`) |
| **Design Pressures** | `DP-03` (Infinite-recursion `.wasm` must trigger Wasm `call stack exhausted` trap cleanly without overflowing the host language's own call stack!), `DP-05` (Strict overlong `>5B u32`/`>10B u64` LEB128 rejection, unsigned/signed division/trunc traps, bit-exact `reinterpret`, `rotl`/`rotr`, `clz`/`ctz`/`popcnt`), `DP-12` (Flat value stack & paged linear memory), `DP-14` (IEEE-754 NaN canonicalization, `-0.0`, `nearest`/`trunc` edge cases) |
| **Contributes Stdlib** | `wasmx` — Wasm 1.0 binary decoder, polymorphic static type validator, sandboxed fuel-metered VM, and WASI Preview 1 shim (reused by `#93` MiniML→Wasm compiler & `#100` PlForge Wasm plugin worker!) |
| **Reuses Stdlib** | `#11` (`jsonx`), `#12` (`clispec`), `#24` (`cborx`), `#26` (`bitpackx`), `#87` (`rv32x`) |

---

## 1. Objective & Real-World Utility

Build `wasm1-vm`, a spec-compliant **W3C WebAssembly 1.0 Core MVP** validator and sandboxed bytecode virtual machine (`wasmx`). Rather than requiring a language to compile itself to native machine code (non-self-hosting Stage 10 architecture), `#91` certifies formal bytecode validation and sandboxed VM execution against the official WebAssembly Core 1.0 specification and `wast2json` test vectors, while also serving as the plugin sandbox for `#93` and `#100`.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L1+L2`)**:
  - `L1`: `argv`, `stdin`/`stdout`/`stderr`, regular file read, `exit`.
  - `L2`: `libm` floating-point ops (`sqrt`, `ceil`, `floor`, `trunc`, `rint`/`nearbyint`, `copysign`, `fabs`).
- **Honor-System Guideline (Non-Self-Hosting Stage 10 Target)**: `#91` targets standard **W3C WebAssembly 1.0 Core MVP**. Implement the binary section decoder (reusing `#26 bitpackx` for LEB128), polymorphic stack type validator, linear memory/table/global store, interpreter loop with explicit heap call/value stacks, fuel metering, and WASI `fd_write`/`proc_exit` yourself in `wasmx`. Do **not** embed `wasmtime`, `wasmer`, `wazero`, `v8`, or any external Wasm runtime. Zero anti-cheat policing is performed by `wypn`.

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
wasm1-vm <subcommand> [FLAGS] <FILE>
```
Unknown subcommand or invalid `--fuel < 0` / `--max-depth < 1` → diagnostic to `stderr`, exit `2`.

### Wasm 1.0 Core MVP Compliance Scope
- **Binary Framing**: Exact 8-byte header `\0asm\x01\0\0\0`; sections 0–11 in strictly ascending section ID (except custom section `0`); duplicate standard section → malformed (`exit 1`).
- **LEB128 Strictness (`#26 bitpackx`)**: Reject overlong encodings (`>5` bytes for 32-bit, `>10` bytes for 64-bit, unused padding bits in final byte) at decode time (`malformed`).
- **Pre-Execution Static Validator**: Validates all function bodies BEFORE running any instruction:
  - Type-checks operand stack & control labels (`block`, `loop`, `if`/`else`, `br`, `br_if`, `br_table`, `return`, `call`, `call_indirect`, `select`, `drop`).
  - Implements **polymorphic unreachable stack** (`unreachable`, `br`, `br_table`, `return` mark current control frame `unreachable = true`, where `pop_opd()` succeeds with `Unknown` type until frame `end`/`else`!).
  - Invalid type/stack/local/branch depth → `invalid` (`exit 1`).
- **Runtime Semantics & Traps**:
  - Explicit heap-allocated value stack + call-frame stack (default `--max-depth 1024`; exceeding depth raises clean `"call stack exhausted"` trap, NEVER host stack overflow!).
  - Linear memory: 64 KiB pages (`memory.size`, `memory.grow` enforcing optional `max_pages` and hard safety cap); out-of-bounds load/store traps cleanly.
  - Arithmetic traps: integer divide-by-zero, `INT32_MIN / -1`, `INT64_MIN / -1`, `trunc` on `NaN` or out-of-range float → trap cleanly.
  - `--fuel <N>`: decrements `1` per executed instruction; reaching `0` raises `"fuel exhausted"` trap cleanly.
- **Minimal WASI Preview 1 (`wasi_snapshot_preview1`)**:
  - `fd_write(fd, iovs_ptr, iovs_len, nwritten_ptr) -> errno`: writes scatter-gather `iovec` slices for `fd=1` (`stdout`) / `fd=2` (`stderr`) and writes total bytes to `nwritten_ptr`.
  - `proc_exit(code)`: halts execution cleanly with guest exit code `code`.

### Subcommands
1. **`wasm1-vm validate <FILE.wasm>`**
   - Decodes & statically validates `<FILE.wasm>`. Valid → prints `valid\n` to `stdout`, exit `0`; malformed/invalid → diagnostic to `stderr`, exit `1`.
2. **`wasm1-vm run [--func <NAME>] [--args <v1,v2,...>] [--fuel <N>] [--max-depth <D>] [--wasi] <FILE.wasm>`**
   - Validates and instantiates `<FILE.wasm>` (running `start` function if present, then `--func` or WASI `_start`).
   - If `--wasi`, streams `fd_write` output directly to `stdout`/`stderr` and exits with `proc_exit` code; otherwise prints return values as canonical JSON (`{"results": [...]}`) to `stdout`, exit `0`. Trap → diagnostic to `stderr`, exit `1`.
3. **`wasm1-vm wast-run --manifest <TEST.json>`**
   - Executes a `wast2json`-compatible JSON assertion script (`#11 jsonx`) covering `module`, `assert_return`, `assert_trap`, `assert_invalid`, `assert_malformed`, `assert_exhaustion`, emitting summary JSON `{"passed": P, "failed": F}` to `stdout` (exit `0` if `F == 0`, `1` otherwise).

### Exit Codes
- `0`: Success (or WASI `proc_exit(0)`).
- `1`: Malformed binary, validation failure, runtime trap (OOB memory, div-by-zero, trunc NaN, call stack exhausted, fuel exhausted), or failed `wast-run` assertion.
- `2`: Invalid CLI subcommand/flags.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### Polymorphic Operand-Stack Validator (`wasmx`)
```text
ENUM ValType = I32 | I64 | F32 | F64 | Unknown

STRUCT CtrlFrame {
    opcode:      u8
    start_types: Array<ValType>
    end_types:   Array<ValType>
    height:      int                 // val_stack height upon entering block
    unreachable: bool
}

FUNCTION push_opd(ctx, t: ValType): push_back(ctx.opds, t)

FUNCTION pop_opd(ctx) -> Result<ValType, Error>:
    frame = ctx.ctrls[top]
    IF len(ctx.opds) == frame.height:
        IF frame.unreachable: RETURN Ok(Unknown)
        RETURN Err("E_TYPE_UNDERFLOW")
    RETURN Ok(pop_back(ctx.opds))

FUNCTION pop_expect(ctx, want: ValType) -> Result<ValType, Error>:
    got = TRY pop_opd(ctx)
    IF got != Unknown AND want != Unknown AND got != want:
        RETURN Err("E_TYPE_MISMATCH")
    RETURN Ok(got == Unknown ? want : got)

FUNCTION unreachable_frame(ctx):
    frame = ctx.ctrls[top]
    resize(ctx.opds, frame.height)
    frame.unreachable = true

// Example: validating `unreachable`, `br L`, `return`:
//   `br L`: label_types = get_label_types(ctx.ctrls[top - L]); pop_expect_list(label_types); unreachable_frame(ctx)
//   `select`: t2 = pop_expect(I32); v2 = pop_opd(); v1 = pop_opd(); unify(v1, v2); push_opd(unified)
//   `else`: pop expected end_types, pop ctrl frame, push new `else` ctrl frame with start_types, restore height.
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `wasm_arith_memory_and_wasi` | Run compiled Wasm modules testing `i32`/`i64` math, `memory.grow`, `call_indirect`, and WASI `fd_write` + `proc_exit` | `ExactBytes` / `CanonicalJSON` |
| `conformance` | `wasm_spec_polymorphic_and_ieee754` | Generated `wast2json`-compatible MVP manifest (no external WABT installation or claim of running the entire official upstream suite) covering `module`, `assert_return`, `assert_trap` (OOB memory, `div_s(INT_MIN,-1)`, `trunc_f64_s(NaN)`, uninit/bad `call_indirect`), `assert_invalid` (polymorphic `unreachable`/`br`/`br_table` stack rules), `assert_malformed` (overlong LEB128, bad magic/version), and `assert_exhaustion`; a separate deliberately false manifest must fail and count every command | `CanonicalJSON` (exact `passed`, `failed`, exit) |
| `adversarial` | `wasm_exhaustion_and_fuel_limit` | Infinite recursion `.wasm` hits `"call stack exhausted"` (`exit 1`, zero host stack overflow!); infinite loop `.wasm` under `--fuel 10000` hits `"fuel exhausted"` cleanly in milliseconds | `ExitAndNonEmptyStderr` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_wasm_loop_1m_and_deep_calls` | Run Wasm compute benchmark (sieve/matrix/fib-iter) for `N=100,000` vs `10N=1,000,000` VM instructions + deep valid recursion (`depth=512`) | Exact return value, `PeakRSS <= M_base + 48 MiB`, `ScalingRatio <= 25.0`, timeout `45s` | `DP-03`, `DP-05`, `DP-12`, `DP-14` |

---

## 6. Stdlib Reuse Contract (`wasmx`)

Export from `wasmx` for `#92–#100`:
- `DecodeModule(bytes) -> Result<Module, Error>` & `ValidateModule(mod) -> Result<(), Error>`
- `Instance` (`Instantiate`, `Call`, `RunWASI` with `FuelLimit` — reused by `#93 minimlcc` cross-verification & `#100 plforgex` sandboxed plugin workers!)
