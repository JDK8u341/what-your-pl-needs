# Challenge #85: Incremental Reactive Spreadsheet & Formula Engine (`reactive-sheet`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#85` / `reactive-sheet` |
| **Stage** | Stage 9 — TUI, Media, Simulation, ISA & Native ABI (`#81–#90`) |
| **Host Primitive Tier** | `L1` (File I/O, `argv`, standard streams) |
| **Harness Mode** | `fs-sandbox` |
| **Primary Breakthrough** | Fine-grained incremental **reactive computation graph** with dynamic dependency rebinding (`IF` branches), **topological dirty propagation** (eliminating $2^{40}$ exponential diamond re-evaluation), **Early Cutoff** when a cell's evaluated value is unchanged, and real-time cycle detection (`#CYCLE!`) via `#38 graphx` |
| **Design Pressures** | `DP-01` (40-layer diamond dependency chain `A0 -> (A1, B1) -> ... -> A40` triggers $2^{40}$ evaluations under naive push recursion; 1,000 local edits on a 50,000-cell workbook kill full-sheet recalculation), `DP-13` (Dynamic dependency edge add/remove on `IF` condition flips, incremental cycle introduction/resolution, and Early Cutoff skipping 10,000 downstream cells) |
| **Contributes Stdlib** | `sheetx` — Cell/range reference parser, Pratt spreadsheet formula evaluator, dynamic reactive dependency tracker, topological dirty scheduler with Early Cutoff (reused by `#95` LSP incremental document invalidation!) |
| **Reuses Stdlib** | `#08` (`csvx`), `#11` (`jsonx`), `#34` (`jpathx`), `#38` (`graphx`) |

---

## 1. Objective & Real-World Utility

Build `reactive-sheet`, a headless incremental spreadsheet calculation engine (`sheetx`) and batch CLI. Naive spreadsheets either recompute the entire workbook on every keystroke or push naive recursive dirty notifications down a DAG — both break catastrophically on 40-deep diamond formulas ($2^{40}$ steps!) or 50,000-cell sheets. `sheetx` models Salsa/Adapton-style incremental computation: exact topological dirty ordering, dynamic edge tracking on conditional formulas, cycle reporting (`#CYCLE!`), and **Early Cutoff** to prune downstream recalculation when a formula's output value does not change.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L1`)**: `argv`, `stdin`/`stdout`/`stderr`, regular file read/write, `exit`.
- **Honor-System Guideline**: Implement the cell/range reference parser, formula evaluator (reusing `#34` Pratt precedence ideas), dynamic dependency graph (reusing `#38 graphx`), topological dirty propagator, Early Cutoff value-equality check, and CSV/JSON loaders (`#08`, `#11`) yourself in `sheetx`. Do **not** call external spreadsheet/formula engines or graph libraries. Zero anti-cheat policing is performed by `wypn`.

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
reactive-sheet <subcommand> [FLAGS] [FILE]
```
Unknown subcommand or missing required flags → diagnostic to `stderr`, exit `2`.

### Formula Language & Error Semantics
- **Cell References**: `A1`..`ZZ99999` (1-based row, base-26 column `A..Z`, `AA..ZZ`), optional `$` anchors (`$A$1`, `$A1`, `A$1`), ranges `A1:C100`. Out-of-bounds or invalid reference → `#REF!`.
- **Values**: `number` (IEEE-754 `f64`), `string` (`"..."`), `bool` (`TRUE`/`FALSE`), `empty` (coerces to `0` in arithmetic, `""` in string ops), or `error` (`#CYCLE!`, `#DIV/0!`, `#REF!`, `#VALUE!`, `#NAME?`, `#N/A`).
- **Operators**: unary `+`/`-`, binary `+`, `-`, `*`, `/`, `^`, comparisons `=`, `<>`, `<`, `<=`, `>`, `>=`, string concat `&`. Division by `0` → `#DIV/0!`.
- **Core Functions**:
  - `SUM(arg...)`, `AVG(arg...)`, `MIN(arg...)`, `MAX(arg...)`, `COUNT(arg...)` (ranges flatten; empty cells ignored in `AVG`/`COUNT`/`MIN`/`MAX`).
  - `IF(cond, then_expr, else_expr)`: **short-circuiting / lazy branch evaluation** — only evaluates and records dynamic dependencies for the taken branch!
  - `VLOOKUP(key, range, col_idx, [exact])`, `INDEX(range, row, col)`, `MATCH(key, range, [match_type])` (not found → `#N/A`).
- **Error Propagation**: Any error operand propagates immediately except inside the untaken branch of `IF`. Cycles detected via `#38 graphx` set every cell in the cycle (and its transitive dependents) to `#CYCLE!`.

### Subcommands
1. **`reactive-sheet eval [--csv <FILE.csv> | --workbook <WB.json>] [--edits <EDITS.json>]`**
   - Loads initial workbook from CSV (`#08 csvx`, formulas prefixed with `=`) or JSON (`{"cells": {"A1": 10, "B1": "=A1*2"}}`).
   - Optionally applies an ordered array of edits (`[{"op":"set","cell":"A1","value":20}, {"op":"snapshot","cells":["B1","C1"]}]` or `{"op":"clear","cell":"A1"}`), outputting JSON snapshots + cumulative metrics to `stdout`:
     ```json
     {
       "snapshots": [{"cells": {"B1": 40, "C1": 40}}],
       "final_recalc_count": 3,
       "early_cutoffs": 1,
       "eval_calls": 3
     }
     ```
   - `eval_calls` / `final_recalc_count` MUST reflect actual incremental cell evaluations (NOT full-workbook sweeps!).
2. **`reactive-sheet stream [FILE.jsonl]`**
   - Reads newline-delimited JSON commands (`set`, `clear`, `snapshot`, `metrics`) from `FILE` or `stdin`, emitting one JSON response per `snapshot`/`metrics` line.

### Exit Codes
- `0`: Success (note: cell formula errors like `#CYCLE!` or `#DIV/0!` are cell values in output JSON, NOT process exit `1`!).
- `1`: Malformed CSV/JSON input or file I/O error.
- `2`: Invalid CLI subcommand/flags.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### Topological Dirty Propagation + Dynamic Rebinding + Early Cutoff (`sheetx`)
```text
STRUCT CellState {
    raw:        RawInput               // literal or parsed AST
    val:        CellValue              // cached evaluated value
    deps:       Set<CellID>            // cells this cell currently reads
    dependents: Set<CellID>            // reverse edges: cells reading this cell
    in_cycle:   bool
}

FUNCTION apply_edit_and_recalc(wb: Workbook, target: CellID, new_raw: RawInput) -> Metrics:
    wb.cells[target].raw = new_raw
    // 1. Collect reachable dirty subgraph from `target` (iterative BFS/DFS over reverse edges `dependents`)
    dirty = collect_reachable_dependents(wb, target)
    // 2. Check cycles in `dirty` (and detect newly introduced cycles during lazy `IF` re-eval via Tarjan SCC!)
    // 3. Compute topological order over `dirty` using in-degree counts restricted to `dirty` (Kahn's algorithm):
    //    `target` has local_in_degree = 0.
    order = kahn_topo_sort_subgraph(wb, dirty)
    //    Any nodes remaining with local_in_degree > 0 belong to or depend on a cycle -> mark `#CYCLE!`!

    recalc_cnt = 0; cutoff_cnt = 0
    actually_changed = { target }        // only cells whose inputs actually changed value need re-eval!
    FOR cid IN order:
        IF cid != target AND NOT has_changed_dep(wb.cells[cid].deps, actually_changed):
            cutoff_cnt += 1
            CONTINUE                     // Early Cutoff: skipped!
        old_val = wb.cells[cid].val
        (new_val, new_deps) = eval_formula_tracking_deps(wb, cid)
        rebind_edges(wb, cid, wb.cells[cid].deps, new_deps)   // detach old `IF` branch, attach new `IF` branch!
        wb.cells[cid].val = new_val
        recalc_cnt += 1
        IF new_val != old_val:
            insert(actually_changed, cid)
    // If dynamic `IF` rebinding introduced a new cycle (detected via graphx SCC), mark cycle SCC `#CYCLE!`
    // and propagate `#CYCLE!` to its dirty dependents.
    RETURN Metrics{recalc_cnt, cutoff_cnt}
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `sheet_csv_formulas_and_edits` | Load CSV workbook with `SUM`, `AVG`, `VLOOKUP`, `INDEX`/`MATCH`, apply 3 edits, verify exact snapshot values | `CanonicalJSON` |
| `conformance` | `sheet_if_dynamic_rebinding_and_early_cutoff` | `B1 = IF(A1 > 0, 1, 0)` feeding 500 downstream cells: change `A1` from `5` to `6` → verify Early Cutoff skips all 500 downstream cells (`recalc_count == 1`!); flip `A1` to `-1` → verify dynamic `IF` rebinds dependencies cleanly | `CanonicalJSON` |
| `conformance` | `sheet_cycle_div0_ref_propagation` | Direct (`A1=B1, B1=A1`) and dynamic `IF`-triggered cycle → `#CYCLE!`; break cycle → recovers cleanly; `#DIV/0!` and `#REF!` propagate accurately | `CanonicalJSON` |
| `adversarial` | `sheet_bad_json_csv_and_flags` | Malformed JSON/CSV, missing `--workbook` file → exit `1`; unknown subcommand → exit `2` | `ExitAndNonEmptyStderr` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_diamond_40_and_50k_cells` | (a) 40-layer diamond dependency chain (`A0 -> (A1,B1) -> ... -> A40`) edited 50 times; (b) `N=5,000` vs `10N=50,000` cell workbook with 1,000 local edits & Early Cutoff | Exact final snapshot values & `final_recalc_count` proving $O(\text{affected})$ (not $2^{40}$ or $50{,}000 \times 1{,}000$), `PeakRSS <= M_base + 48 MiB`, `ScalingRatio <= 25.0`, timeout `45s` | `DP-01`, `DP-13` |

---

## 6. Stdlib Reuse Contract (`sheetx`)

Export from `sheetx` for `#86–#100`:
- `Workbook` (`New`, `SetCell`, `Eval`, `Snapshot`)
- `DependencyTracker` (incremental dirty propagation & Early Cutoff engine — reused by `#95 lspx`!)
