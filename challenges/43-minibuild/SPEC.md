# Challenge #43: DAG-Based Incremental Build & Task Runner (`minibuild`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#43` / `minibuild` |
| **Stage** | Stage 5 — OS Automation, Processes, WAL & Local IPC (`#41–#50`) |
| **Host Primitive Tier** | `L3` (direct `argv` subprocess `spawn`/`exec`, `waitpid`, isolated `cwd`/`env`, `stdout`/`stderr` capture) |
| **Harness Mode** | `fs-sandbox` |
| **Primary Breakthrough** | **Local, sequential, non-hermetic DAG build orchestration** combining `#38` iterative Tarjan cycle detection + `#19` structured cycle diagnostics, persistent **input-content + recipe-command + environment SHA-256 build cache** (`.minibuild-cache.json`), and clean OS subprocess lifecycle management without shelling out |
| **Design Pressures** | `DP-04` (Subprocess failure propagation & `#19` cycle diagnostic rendering before spawning anything), `DP-07` (Deterministic subprocess wait/reaping with zero zombie processes), `DP-13` (Incremental DAG invalidation on input OR command-recipe OR upstream-target changes), `DP-15` (First integration of 9 prior stdlib modules) |
| **Contributes Stdlib** | `buildx` — TOML build graph loader, input+recipe+env fingerprint cache, topological DAG executor, and safe `argv` subprocess runner (reused by `#44`, `#45`, `#97`) |
| **Reuses Stdlib** | `#03` (`envx`), `#12` (`clispec`), `#13` (`tomlx`), `#19` (`diagx`), `#23` (`cryptox`), `#31` (`globx`), `#38` (`graphx`), `#41` (`walkx`), `#42` (`snapx`) |

---

## 1. Objective & Real-World Utility

Build `minibuild`, a practical local incremental build runner (`make`/`just` core) and reusable library (`buildx`). `minibuild` reads a declarative `build.toml` manifest, constructs a target dependency graph via `#38 graphx`, rejects dependency cycles statically before running any task, fingerprints each target using **inputs + command recipe + environment + upstream fingerprints** (persisted in `.minibuild-cache.json`), and sequentially executes only dirty targets via direct `argv` subprocess spawning. *(Boundary with Stage 10 `#97`: `#43` focuses on sequential local non-hermetic orchestration; sandboxing, output-hash early cutoff, parallel worker pools, and remote `#79` CAS caching belong to `#97`.)*

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L3`)**: `argv`, `env`, regular file I/O (`L1`), direct subprocess spawning with explicit `argv`, `cwd`, `env`, `stdout`/`stderr` capture, and `waitpid`/exit-code collection (`L3`).
- **Honor-System Guideline**: Implement `build.toml` parsing (`#13`), DAG sorting/cycle rejection (`#38`), cache fingerprinting (`#23`/`#42`), and direct `argv` process execution yourself in `buildx`; do not invoke `make`, `ninja`, `just`, or wrap commands inside `/bin/sh -c` / `cmd /c`.

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
minibuild [-f <BUILD_TOML>] [--dry-run] [--explain] [--keep-going] [--json] [TARGET...]
```
Default manifest is `build.toml` in `cwd`. If `[TARGET...]` is omitted, build all targets marked `default = true`, or if none are marked, build all targets in topological order. Unknown flags or missing manifest → diagnostic to `stderr`, exit `2` (CLI) or `1` (missing/invalid manifest).

### `build.toml` Schema
```toml
[targets.compile]
deps = ["gen"]
inputs = ["src/*.txt", "config.in"]   # glob patterns resolved via #41 walkx + #31 globx
outputs = ["out/app.bin"]
cmd = ["tool_exe", "--in", "src/a.txt", "--out", "out/app.bin"]
cwd = "."                             # optional, relative to manifest dir
env = { MODE = "release" }            # optional; values may use #03 envx ${VAR} expansion
phony = false                         # optional; if true, always dirty when requested
default = true                        # optional
```
- **Strict Validation (exit `1` + diagnostic to `stderr`, zero subprocesses spawned)**:
  - Invalid TOML (`#13`), empty `cmd` on non-empty action? (empty `cmd` allowed ONLY for pure aggregator targets with `deps`), unknown `dep` target name, or cyclic dependency graph (diagnosed via `#38` shortest-cycle witness + `#19 diagx`!).

### Execution & Incremental Cache Semantics
- **Fingerprint Key** per target `T`: SHA-256 over canonical serialization of:
  1. Sorted resolved input `(rel_path, sha256)` pairs (via `#42`/`#23`);
  2. Exact `cmd` array strings;
  3. Sorted `(key, expanded_value)` pairs from `T.env`;
  4. Sorted `(dep_name, dep_fingerprint)` pairs of `T.deps`.
- **Dirty Check**: A target `T` is dirty iff:
  - `T.phony == true`, OR
  - Any `dep` of `T` ran/is dirty in this invocation, OR
  - `.minibuild-cache.json` lacks a matching `fingerprint` for `T`, OR
  - Any declared path in `T.outputs` does not exist on disk (or its output hash differs from the cached output hash).
- **Sequential Execution**:
  - Traverse reachable subgraph of requested `TARGET...` in deterministic topological order (`#38`).
  - Forward/capture each child's `stdout`/`stderr` (unless suppressed; on failure always report failing target and child exit code on `stderr`).
  - On non-zero child exit:
    - Default: stop immediately, do NOT run downstream or unrelated remaining targets, do NOT update cache for failed target, exit `1` (preserving cache entries of previously succeeded upstream targets!).
    - `--keep-going`: skip downstream dependents of failed targets, continue running independent healthy branches, and exit `1` at the end if any target failed.
- **`--dry-run` / `--explain` / `--json`**:
  - `--dry-run`: compute plan and print `RUN <target>\n` or `SKIP <target>\n` without spawning subprocesses or writing cache.
  - `--explain`: emit reason (`inputs_changed`, `recipe_changed`, `missing_output`, `dep_dirty`, `phony`, `up_to_date`) alongside `RUN`/`SKIP`.
  - `--json`: emit Canonical JSON summary `{"ok": true, "executed": [...], "skipped": [...], "failed": [...]}` to `stdout` (diagnostic logs go to `stderr`).

### Exit Codes
- `0`: Build succeeded (including no-op incremental rebuild).
- `1`: Build target failed, cyclic/invalid `build.toml`, missing input glob? (missing explicit non-glob file or unreadable manifest), or child non-zero exit.
- `2`: Invalid CLI flags.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### DAG Validation, Fingerprinting & Sequential Scheduler
```text
FUNCTION run_build(manifest_path, requested_targets, opts):
    cfg = parse_toml_and_validate(manifest_path)        // #13 + schema check
    g = build_graph_from_targets(cfg.targets)           // edge: dep -> target (#38)
    topo = kahn_topo_sort(g)                            // #38 graphx
    IF topo.has_cycle:
        render_cycle_diag_with_diagx(topo.cycle)        // #19 diagx to stderr
        RETURN exit_code = 1                            // ZERO processes spawned!

    needed = reverse_reachable_subgraph(cfg, requested_targets)
    plan_order = [t FOR t IN topo.order IF t IN needed]
    cache = load_json_cache(".minibuild-cache.json")    // #11 / #42

    dirty_set = set(); failed_set = set(); executed = []; skipped = []
    FOR t_name IN plan_order:
        t = cfg.targets[t_name]
        IF any_dep_in(t.deps, failed_set):
            mark_failed(t_name, "upstream_failed", failed_set)
            CONTINUE

        fp, reason = compute_target_fingerprint(t, cache, dirty_set)
        IF reason == "up_to_date":
            push(skipped, t_name)
            IF opts.explain OR opts.dry_run: emit_line("SKIP " + t_name + " (" + reason + ")")
            CONTINUE

        IF opts.dry_run:
            push(dirty_set, t_name); push(executed, t_name)
            emit_line("RUN " + t_name + " (" + reason + ")")
            CONTINUE

        IF len(t.cmd) > 0:
            res = spawn_direct_argv(t.cmd, t.cwd, expand_env(t.env))
            // spawn_direct_argv waits synchronously and reaps child exit status (DP-07!)
            IF res.exit_code != 0:
                mark_failed(t_name, "exit_" + str(res.exit_code), failed_set)
                save_json_cache(".minibuild-cache.json", cache)
                IF NOT opts.keep_going: RETURN 1
                CONTINUE

        push(dirty_set, t_name); push(executed, t_name)
        cache[t_name] = CacheEntry{fingerprint: fp, output_hashes: hash_outputs(t.outputs)}
        save_json_cache(".minibuild-cache.json", cache)

    IF len(failed_set) > 0: RETURN 1
    RETURN 0
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `diamond_dag_and_noop_rebuild` | 6-node diamond DAG executes in valid topological order producing all outputs; immediate second run executes **0** commands (`skipped` all 6) | `AllOf` (`CanonicalJSON` + `CustomFunc` invocation count == 0) |
| `conformance` | `input_and_recipe_invalidation` | Modifying a leaf input re-runs only the affected chain (skipping unrelated branch); modifying an intermediate `cmd` argument without touching inputs invalidates and re-runs that target + downstream; deleting an output file triggers rebuild | `AllOf` (`CanonicalJSON` + `CustomFunc` execution log) |
| `conformance` | `dry_run_explain_and_keep_going` | `--dry-run --explain` emits planned `RUN`/`SKIP` reasons with zero executions; `--keep-going` skips failed target's dependents while still running healthy sibling branch and exits `1` | `AllOf` (`ExitCode(1)` + `CanonicalJSON`) |
| `adversarial` | `cycle_rejection_before_spawn` | 3-node cycle (`a -> b -> c -> a`) in `build.toml` exits `1` with `#19` cycle diagnostic and **0** subprocesses spawned | `AllOf` (`ExitCode(1)` + `NonEmptyStderr` + `CustomFunc` zero-spawn check) |
| `adversarial` | `nonzero_child_abort_and_cli_errors` | Child returning exit `42` aborts downstream targets cleanly, preserves prior valid cache entries, and exits `1`; bad flags → exit `2` | `ExitAndNonEmptyStderr` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_dag_100_targets_incremental` | `N=10` vs `10N=100` target layered DAG (`minibuild --dry-run --json` + 1-leaf invalidation) | Exact topological order & invalidated target set, `ScalingRatio <= 25.0`, `PeakRSS <= M_base + 32 MiB`, timeout `30s` | `DP-13`, `DP-15` |
| `stress_100_sequential_spawns` | 100-target sequential build executing portable echo/touch helper commands + zero-exec incremental second pass | All 100 targets built once, 0 executed on pass 2 (independent child log and real outputs; completion under the process budget is not an OS-wide handle/zombie count), `PeakRSS <= M_base + 32 MiB`, timeout `45s` | `DP-07`, `DP-15` |

---

## 6. Stdlib Reuse Contract (`buildx`)

Export from `buildx` for `#44–#100`:
- `RunSubprocess(spec SpawnSpec) (SpawnResult, error)` — direct `argv` child spawn, `cwd`/`env` setup, stdio capture, and guaranteed synchronous wait/reaping (`reused by #44, #45, #97`).
- `LoadManifest(path string) (Manifest, error)` & `ExecuteBuild(m Manifest, targets []string, opts BuildOpts) (BuildReport, error)` (`reused by #97`).
