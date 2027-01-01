# Challenge #97: Content-Addressed Hermetic Incremental Build Engine (`hermetic-build`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#97` / `hermetic-build` |
| **Stage** | Stage 10 — Language Engineering, Toolchains & Production Capstone (`#91–#100`) |
| **Host Primitive Tier** | `L1+L3+L4+L5` (Sandbox dirs + parallel subprocesses/pipes + remote cache HTTP + concurrent DAG worker pool) |
| **Harness Mode** | `fs-sandbox` |
| **Primary Breakthrough** | **Hermetic input-isolated sandbox** per build action (exposing only declared inputs with sanitized environment so undeclared host reads fail deterministically), **Output-Hash Early Cutoff** (downstream subgraph skipped when an upstream action re-runs on a comment edit yet emits an identical output SHA-256), bounded parallel DAG execution with non-interleaved stdout/stderr + **Chrome Trace Event JSON** flamegraph export, and remote Action Cache integration with `#79` |
| **Design Pressures** | `DP-07` (Non-interleaved stdout/stderr capture across 8 concurrent build subprocesses + zero leaked processes/temp sandboxes), `DP-09` (Concurrent DAG worker pool via `#61`/`#45`), `DP-13` (Output-Hash Early Cutoff pruning 30+ downstream targets across 3 layers when layer-1 output SHA-256 is unchanged), `DP-15` (Composing `#38` + `#43` + `#45` + `#53` + `#79`) |
| **Contributes Stdlib** | `hermesx` — Hermetic action sandboxer, CAS action-key hasher, Output-Hash Early Cutoff DAG scheduler, Chrome Trace exporter, and `#79` remote cache client |
| **Reuses Stdlib** | `#11` (`jsonx`), `#13` (`tomlx`), `#23` (`cryptox`), `#38` (`graphx`), `#43` (`buildx`), `#45` (`procx`), `#53` (`httpclientx`), `#61` (`crawlerx`), `#79` (`regx`) |

---

## 1. Objective & Real-World Utility

Build `hermetic-build`, a Bazel/Buck2-grade hermetic incremental build engine (`hermesx`). Whereas `#43 minibuild` ran local unisolated commands sequentially using input-only hashes, `hermetic-build` enforces true hermeticity (staging only declared inputs in an isolated temporary sandbox directory with a stripped `env`), achieves **Output-Hash Early Cutoff** (re-running a parser/preprocessor whose comment change yields identical intermediate bytes skips the entire downstream compile/link subgraph), executes independent DAG nodes concurrently across `--jobs <K>` workers without interleaving logs, exports Chrome Trace Event JSON flamegraphs, and restores builds with `0` local executions from a `#79` remote Action Cache.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L1+L3+L4+L5`)**:
  - `L1`: `argv`, `stdin`/`stdout`/`stderr`, sandbox directory creation, hardlink/copy of declared inputs, atomic output promotion, `exit`.
  - `L3`: Concurrent subprocess execution with dual-pipe capture and process-group/JobObject teardown (`#45 procx`), sanitized environment (`PATH` limited to explicitly allowed tool bins, zero ambient `HOME`/`USER`/custom vars).
  - `L4+L5`: Concurrent DAG worker pool (`L5`) + HTTP client (`#53 httpclientx`) to `#79` remote Action Cache (`L4`).
- **Honor-System Guideline**: Implement the build manifest parser (`#13`), DAG scheduler (`#38`), input-sandbox staging, SHA-256 Action Key & Output-Hash Early Cutoff memoization (`#23`), non-interleaved output buffering (`#45`), Chrome Trace exporter (`#11`), and remote cache protocol (`#53`/`#79`) yourself in `hermesx`. Do **not** call `bazel`, `buck2`, `ninja`, `make`, or external build engines. Zero anti-cheat policing is performed by `wypn`.

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
hermetic-build <subcommand> [FLAGS]
```
Unknown subcommand or invalid `--jobs < 1` → diagnostic to `stderr`, exit `2`.

### Build Manifest (`hermes.toml`, `#13 tomlx`)
```toml
[build]
cache_dir = ".hermes-cache"

[[target]]
name = "gen_ir"
inputs = ["src/a.txt"]
deps = []
outputs = ["out/a.ir"]
cmd = ["tool", "gen", "src/a.txt", "out/a.ir"]
```
- **Hermetic Sandbox Invariant**: Each running action executes with `cwd = <sandbox_dir>/<action_id>`, containing **only** its declared `inputs` and transitive `deps` `outputs` (copied/hardlinked read-only), plus an empty output staging tree, with sanitized `env = {"PATH": <declared_or_safe_path>, "TZ": "UTC", "LC_ALL": "C.UTF-8"}`. Trying to read an undeclared file via relative path `../other.txt` or undeclared ambient env fails deterministically!
- **Action Key & Output-Hash Early Cutoff**:
  - `action_key = SHA256(target.name || cmd || env || sorted(input_path: file_sha256) || sorted(dep_target: dep_output_sha256))`.
  - Notice `action_key` hashes the **content SHA-256** of upstream `deps` outputs (NOT their timestamps or whether the upstream action executed!). Thus if upstream target `T1` re-runs (due to a source comment edit) and produces the **exact same `out/a.ir` SHA-256**, downstream targets `T2..T40` compute the **exact same `action_key`** and hit the cache (`early_cutoffs += 1`, `0` downstream executions)!

### Subcommands
1. **`hermetic-build build [--manifest <hermes.toml>] [--jobs <K>] [--remote-cache <URL>] [--trace <trace.json>] [--json] [TARGET...]`**
   - Builds requested `[TARGET...]` (or all targets if omitted).
   - Default `--jobs 4`. Captures each action's `stdout`/`stderr` into per-action buffers (`#45 procx`) and flushes atomically per completed action (zero interleaved lines!).
   - With `--remote-cache <URL>`: checks `GET <URL>/v1/actions/<action_key>` (returns JSON `{"outputs": [{"path": "...", "sha256": "..."}]}`) and fetches missing blobs via `GET <URL>/v1/blobs/<sha256>`; on local execution, uploads blobs & action metadata via `PUT` when cache is writable.
   - With `--trace <trace.json>`: writes Chrome Trace Event JSON array (`[{"name": "<target>", "cat": "build", "ph": "X", "ts": <us>, "dur": <us>, "pid": 1, "tid": <worker_id>}, ...]`) where concurrent actions have overlapping `[ts, ts+dur]` intervals!
   - With `--json`: prints canonical JSON summary to `stdout`:
     ```json
     {"ok": true, "total_targets": 40, "executed_actions": 1, "local_cache_hits": 39, "remote_cache_hits": 0, "early_cutoffs": 39}
     ```
2. **`hermetic-build clean [--manifest <hermes.toml>] [--all]`**
   - Removes build outputs (and `--all` clears local `.hermes-cache`), exit `0`.
3. **`hermetic-build graph [--manifest <hermes.toml>]`**
   - Prints deterministic topological target order (`#38 graphx`), exit `0`.

### Exit Codes
- `0`: Build succeeded.
- `1`: Action failed (e.g. undeclared file access in sandbox), cyclic dependency, remote cache hash mismatch, or malformed manifest.
- `2`: Invalid CLI subcommand/flags.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### Parallel DAG Scheduler with Hermetic Sandbox & Output-Hash Early Cutoff (`hermesx`)
```text
FUNCTION build_dag(targets, jobs, local_cache, remote_cache) -> Result<BuildStats, Error>:
    // 1. Validate acyclic DAG via #38 graphx; compute in-degrees & reverse dependents.
    ready_queue = [t FOR t IN targets WHERE in_degree[t] == 0]   // sorted deterministically
    in_flight = 0

    // 2. Bounded worker pool (size `jobs`):
    WHILE len(ready_queue) > 0 OR in_flight > 0:
        dispatch_up_to(jobs, ready_queue) -> worker executes `run_or_restore(t)`:
            // Compute ActionKey using ACTUAL current SHA-256 of declared inputs + dep outputs!
            key = compute_action_key(t, resolved_dep_output_hashes[t])
            IF local_cache.has(key):
                restore_outputs_from_cas(local_cache, key, t.outputs)
                stats.local_cache_hits += 1
                RETURN Ok((t, output_hashes, executed=false))
            IF remote_cache != NONE AND remote_cache.try_fetch(key, local_cache, t.outputs):
                stats.remote_cache_hits += 1
                RETURN Ok((t, output_hashes, executed=false))

            // Cache miss -> Hermetic Sandbox Execution!
            sandbox = create_isolated_temp_dir()
            DEFER remove_all(sandbox)
            stage_declared_inputs_and_dep_outputs(sandbox, t.inputs, t.deps)
            res = procx.RunCaptured(t.cmd, cwd=sandbox, env=sanitized_env())
            buffer_log_atomically(t.name, res.stdout, res.stderr)
            IF res.exit_code != 0: RETURN Err("E_ACTION_FAILED")
            output_hashes = store_outputs_into_cas_and_workspace(local_cache, key, sandbox, t.outputs)
            stats.executed_actions += 1
            RETURN Ok((t, output_hashes, executed=true))

        // On completion: record Chrome Trace span (tid=worker_id, ts, dur),
        // decrement in_degree of dependents; if 0, push to ready_queue.
        // Note: if upstream executed yet output_hashes matched prior build, downstream computes
        // the SAME ActionKey -> hits cache automatically (Early Cutoff)!
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `hermes_cold_build_and_touch_noop` | Build 4-layer 40-target project with `--jobs 4 --trace trace.json`; verify Chrome Trace JSON shows real concurrent interval overlap; `touch` all inputs and rebuild → `executed_actions == 0`, `local_cache_hits == 40` | `CustomFunc` (trace overlap + JSON stats) |
| `conformance` | `hermes_output_hash_early_cutoff` | Edit a source comment in layer-1 target so layer-1 re-runs (`executed_actions == 1`) but emits byte-identical intermediate output SHA-256: verify all 30+ downstream targets across layers 2–4 have **0 executions** (`early_cutoffs >= 30`) | `CanonicalJSON` / `CustomFunc` |
| `conformance` | `hermes_remote_cache_zero_exec` | Warm `#79` remote cache (`net-protocol`), wipe local outputs & `.hermes-cache`, rebuild with `--remote-cache` → `executed_actions == 0`, `remote_cache_hits == 40`, all output files byte-identical | `CustomRun` (`net-protocol` + `fs-sandbox`) |
| `adversarial` | `hermes_sandbox_escape_and_cycle` | Rule attempts to read undeclared host file outside sandbox → deterministic failure (`exit 1`); cyclic `deps` → `exit 1`; 8 concurrent noisy targets produce zero interleaved log lines | `AllOf` (`ExitAndNonEmptyStderr` + line-integrity check) |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_parallel_40_targets_dag` | Cold + incremental build of `N=12` vs `10N=120` target layered DAG (`--jobs 4`) with subprocess outputs | Exact output tree SHA-256, zero leaked temp sandboxes/processes, `PeakRSS <= M_base + 48 MiB`, `ScalingRatio <= 25.0`, timeout `60s` | `DP-07`, `DP-09`, `DP-13`, `DP-15` |

---

## 6. Stdlib Reuse Contract (`hermesx`)

Export from `hermesx` for `#98–#100`:
- `Manifest`, `BuildDAG`
- `RunHermeticBuild(opts) -> Result<BuildStats, Error>`
- `ChromeTraceWriter`
