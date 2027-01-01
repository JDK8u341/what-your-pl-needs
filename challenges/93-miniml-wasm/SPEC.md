# Challenge #93: Optimizing `MiniML` → WebAssembly Compiler & Linear-Memory GC (`miniml-wasm`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#93` / `miniml-wasm` |
| **Stage** | Stage 10 — Language Engineering, Toolchains & Production Capstone (`#91–#100`) |
| **Host Primitive Tier** | `L1` (Regular file read/write + `stdout`/`stderr`) |
| **Harness Mode** | `fs-sandbox` |
| **Primary Breakthrough** | Multi-pass AOT optimizing compiler lowering typed `MiniML` (`#92 minimlx`) to **ANF/SSA IR**, **Closure Conversion**, mid-end optimization passes (**Constant Folding, DCE, CSE, TCO-to-loop**), binary **Wasm 1.0 `.wasm` emission** via `#26 bitpackx`, and an embedded **4 MiB (`max_pages = 64`) linear-memory heap allocator + Mark-Sweep GC** with shadow root-stack reclaiming 100,000 short-lived closures/ADT nodes |
| **Design Pressures** | `DP-03` (1,000,000-iteration self/mutual tail recursion compiled via TCO loop without triggering Wasm `call stack exhausted`), `DP-12` (Fixed `4 MiB` `max_pages = 64` Wasm linear memory running 100,000 short-lived closure & ADT allocations — non-reclaiming bump allocators OOM-trap immediately!), `DP-15` (8–10 cohesive compiler passes integrated over `#91` and `#92`) |
| **Contributes Stdlib** | `minimlcc` — ANF lowering, Closure Conversion, IR optimizer (`-O0`/`-O1`), Wasm 1.0 code generator, and embedded linear-memory Mark-Sweep GC runtime |
| **Reuses Stdlib** | `#12` (`clispec`), `#26` (`bitpackx`), `#91` (`wasmx`), `#92` (`minimlx`) |

---

## 1. Objective & Real-World Utility

Build `miniml-wasm`, an optimizing ahead-of-time compiler (`minimlcc`) that compiles canonical **`MiniML`** programs into valid **W3C WebAssembly 1.0 Core MVP** `.wasm` binaries executable on `#91 wasmx` (and external `wasm-validate`/`wasmtime`). Because Wasm 1.0 Core MVP has no built-in garbage collector, `minimlcc` must emit a self-contained **4 MiB (`max_pages = 64`) linear-memory heap allocator + Mark-Sweep GC** alongside tail-call optimization (TCO), closure conversion, constant folding, CSE, and dead code elimination (DCE).

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L1`)**: `argv`, `stdin`/`stdout`/`stderr`, regular file read/write, `exit`.
- **Honor-System Guideline (Non-Self-Hosting Stage 10 Target)**: `#93` targets canonical **`MiniML`** → standard **W3C WebAssembly 1.0 Core MVP**. Implement AST→ANF lowering, closure conversion, optimization passes (`-O0`/`-O1`), LEB128 Wasm binary emission (`#26 bitpackx`), and the Wasm-hosted bump/freelist + Mark-Sweep GC runtime yourself in `minimlcc` (reusing `#92 minimlx` frontend and `#91 wasmx` for `--run` verification). Do **not** invoke external `ocamlc`, `clang`, `llvm`, `binaryen`, or `wasm-opt`. Zero anti-cheat policing is performed by `wypn`.

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
miniml-wasm <subcommand> [FLAGS] <INPUT.ml>
```
Unknown subcommand, missing required flags, or invalid `-O0`/`-O1` → diagnostic to `stderr`, exit `2`.

### Compiler Pipeline & Embedded GC Runtime Contract
1. **Frontend**: Parses & type-checks `<INPUT.ml>` via `#92 minimlx` (any type/parse error → diagnostic to `stderr`, exit `1`).
2. **Lowering & Optimizations**:
   - **Closure Conversion**: Converts nested `fun` / local bindings into flat `(fn_table_idx, env_ptr)` heap-allocated closure pairs dispatched via Wasm `call_indirect`.
   - **ANF/SSA IR & Passes**:
     - `-O0`: Direct lowering without folding/DCE/CSE (still performs TCO and GC safety!).
     - `-O1` (default): Constant folding & algebraic simplification, Common Subexpression Elimination (CSE), Dead Code Elimination (DCE), and Tail-Call-to-Loop Optimization (TCO). `-O1` MUST emit strictly fewer Wasm `code` section bytes/instructions than `-O0` on reducible programs!
3. **Embedded Wasm Linear-Memory GC Runtime**:
   - Declares memory `(memory 1 64)` (`max_pages = 64`, i.e., strict **4 MiB** ceiling!).
   - Reserves a deterministic **shadow root stack** in low linear memory (or Wasm global pointer) holding live heap object references across calls and loops so Mark-Sweep traverses all reachable closures, tuples, records, strings, and ADT nodes accurately without false reclamation.
   - Heap objects carry compact 8-byte headers `[size_words | mark_bit | tag_and_ptrmask]`; when free-list allocation cannot satisfy a request, triggers Mark-Sweep (mark from root stack → sweep & coalesce free blocks → retry) BEFORE calling `memory.grow` up to `64` pages.
4. **Target Wasm Entrypoint**:
   - Emits valid Wasm 1.0 Core MVP module exporting `"main" : () -> i64` (and/or `_start` with `wasi_snapshot_preview1.fd_write` + `proc_exit` if `print` is used).

### Subcommands
1. **`miniml-wasm compile [-O0|-O1] --out <OUT.wasm> [--emit-ir] <INPUT.ml>`**
   - Compiles `<INPUT.ml>` to `<OUT.wasm>`, validates it internally via `#91 wasmx.ValidateModule`, and exits `0`.
2. **`miniml-wasm run [-O0|-O1] [--fuel <N>] <INPUT.ml>`**
   - Compiles `<INPUT.ml>` in memory (or temp), executes `"main"` on `#91 wasmx`, and prints the resulting value to `stdout` (`<int>\n` / `<bool>\n` / `<string>\n`), exit `0`.

### Exit Codes
- `0`: Success.
- `1`: `MiniML` syntax/type error, Wasm runtime trap, or I/O error.
- `2`: Invalid CLI subcommand/flags.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### Closure Conversion, TCO & Embedded 4 MiB Mark-Sweep GC (`minimlcc`)
```text
// 1. Closure Conversion + ANF:
//    Each lambda `fun x -> body` with free variables fv_0..fv_{k-1} lowers to:
//      top_fn(env_ptr, x): load fv_0..fv_{k-1} from env_ptr; eval body
//      alloc_closure(table_idx(top_fn), [fv_0, ..., fv_{k-1}])
// 2. Tail-Call Optimization (TCO):
//    Self-tail-recursive `let rec f a b = ... f a' b'`:
//    Emit Wasm `loop $tail` wrapping function body; tail calls overwrite locals `(a, b) = (a', b')`
//    and emit `br $tail` (zero Wasm call-frame growth over 1,000,000 iterations!).

// 3. Embedded Wasm Linear-Memory Heap Allocator & Mark-Sweep GC (max_pages = 64 => 4 MiB):
//    Shadow root stack: `root_sp` global points into `[ROOT_BASE .. ROOT_LIMIT)`.
//    Every function prologue pushes live pointer slots onto shadow root stack and epilogue pops them.
//    Heap blocks at `HEAP_BASE .. heap_end`: header `[block_size:u32, flags_tag_ptrcnt:u32]`.
FUNCTION wasm_gc_alloc(req_bytes: u32, tag: u32, ptr_cnt: u32) -> u32:
    p = freelist_first_fit(req_bytes)
    IF p != 0: RETURN init_header(p, req_bytes, tag, ptr_cnt)
    // Out of free-list space -> run Mark-Sweep from shadow root stack!
    gc_mark_from_roots(ROOT_BASE, root_sp)
    gc_sweep_and_coalesce(HEAP_BASE, heap_end)
    p = freelist_first_fit(req_bytes)
    IF p != 0: RETURN init_header(p, req_bytes, tag, ptr_cnt)
    // Still short -> memory.grow within max_pages = 64 (4 MiB hard ceiling)
    IF NOT try_grow_heap(req_bytes, max_pages=64):
        TRAP("out of heap memory")
    RETURN init_header(freelist_first_fit(req_bytes), req_bytes, tag, ptr_cnt)
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `cc_closures_adt_and_wasm_valid` | Compile higher-order curried closures, recursive `'a list` ADT `fold`/`map`, and records; validate `.wasm` via `#91 wasmx` (and external `wasm-validate` if present) and execute via `#91` | `ExactBytes` |
| `conformance` | `cc_opt_o1_vs_o0_and_tco_1m` | (a) Compile arithmetic/dead-code benchmark with `-O0` vs `-O1`, verify identical output AND strictly smaller `-O1` Wasm `code` section; (b) compile 1,000,000-iteration tail-recursive sum/accumulator, verify exact result with zero call-stack exhaustion | `CustomFunc` (code size reduction + exact output) |
| `adversarial` | `cc_type_error_and_bad_flags` | Invalid `MiniML` program rejected before codegen (`exit 1`); unknown subcommand or `-O9` → exit `2` | `ExitAndNonEmptyStderr` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_4mb_gc_100k_objects` | Compile & run `MiniML` program allocating `N=10,000` vs `10N=100,000` short-lived closures & recursive ADT list nodes inside strict `4 MiB` (`max_pages = 64`) Wasm linear memory | Exact integer result, `0` OOM traps (proving Mark-Sweep GC reclaims >90% of heap!), `.wasm` passes `#91` validation, `PeakRSS <= M_base + 48 MiB`, `ScalingRatio <= 25.0`, timeout `60s` | `DP-03`, `DP-12`, `DP-15` (kills bump-only allocators!) |

---

Oracle coverage: The zero-dependency runner always checks the generated artifact’s section framing, memory limits, exported numeric `main : () -> i64`, and the candidate CLI result. When Node.js is available it additionally instantiates the emitted bytes in that independent Wasm engine and checks the exact return value. Without Node.js the result explicitly reports that the artifact was not independently executed. The oracle’s memory is not charged to the candidate.

## 6. Stdlib Reuse Contract (`minimlcc`)

Export from `minimlcc` for `#94–#100`:
- `CompileToWasm(src, optLevel) -> Result<WasmBytes, Error>`
- `LowerANF`, `OptimizeIR`
