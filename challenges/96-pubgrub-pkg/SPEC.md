# Challenge #96: Package Manager with PubGrub CDCL Solver & Lockfile (`pubgrub-pkg`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#96` / `pubgrub-pkg` |
| **Stage** | Stage 10 — Language Engineering, Toolchains & Production Capstone (`#91–#100`) |
| **Host Primitive Tier** | `L1+L4` (Filesystem + HTTP client to `#79` artifact registry) |
| **Harness Mode** | `net-protocol` |
| **Primary Breakthrough** | **SemVer 2.0** version & interval-set algebra (`^`, `~`, unions, intersections, complements), **PubGrub Conflict-Driven Clause Learning (CDCL)** dependency version solver (unit propagation, decision making, conflict resolution learning incompatibility clauses to prune $100^4$ backtracking cliffs to milliseconds, and human-readable derivation trees on unsatisfiable graphs), deterministic SHA-256 Lockfile, and tamper-verified `--frozen` installation from `#79` registry |
| **Design Pressures** | `DP-01` (Pathological PubGrub graph: `root` requires `a >= 1.0` & `b >= 1.0` where `a` has 100 versions all indirectly incompatible with `b` — naive DFS explodes to $100^4$, CDCL solves in milliseconds!), `DP-04` (Exact root-cause conflict package set & derivation explanation on unsolvable graphs), `DP-13` (Cyclic dependency handling & diamond SemVer interval intersection) |
| **Contributes Stdlib** | `pubgrubx` — SemVer 2.0 interval algebra, PubGrub CDCL solver, deterministic TOML lockfile codec, and registry installer |
| **Reuses Stdlib** | `#11` (`jsonx`), `#12` (`clispec`), `#13` (`tomlx`), `#23` (`cryptox`), `#25` (`tarx`), `#27` (`deflatex`), `#38` (`graphx`), `#53` (`httpclientx`), `#79` (`regx`) |

---

## 1. Objective & Real-World Utility

Build `pubgrub-pkg`, a package manager core (`pubgrubx`) modeled on `uv` / `cargo` / `dart pub`. Dependency resolution is NP-complete in general, and naive backtracking resolvers hang indefinitely on real ecosystems where 100 versions of package `a` all share the same transitive conflict with `b`. The **PubGrub** algorithm adapts CDCL SAT solving to SemVer version intervals: when a version fails, it learns a generalized **incompatibility** covering the entire conflicting version range at once and either solves in linear/near-linear time or emits an exact incompatibility derivation proof.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L1+L4`)**:
  - `L1`: `argv`, `stdin`/`stdout`/`stderr`, regular file/directory read/write, atomic lockfile/cache writes, `exit`.
  - `L4`: Raw TCP sockets via `#53 httpclientx` for fetching package indices and `.tar.gz` tarballs from a local `#79` registry (`--registry http://127.0.0.1:<port>`).
- **Honor-System Guideline**: Implement SemVer 2.0 parsing/comparison, version interval set algebra, PubGrub unit propagation + conflict resolution + incompatibility learning, deterministic Lockfile generation, and SHA-256 tarball verification (`#23`, `#25`, `#27`, `#53`) yourself in `pubgrubx`. Do **not** shell out to `cargo`, `uv`, `pip`, `npm`, or call external SAT/`pubgrub`/`z3` crates. Zero anti-cheat policing is performed by `wypn`.

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
pubgrub-pkg <subcommand> [FLAGS]
```
Unknown subcommand or missing required flags → diagnostic to `stderr`, exit `2`.

### SemVer 2.0 & Registry/Manifest Format
- **SemVer 2.0**: `MAJOR.MINOR.PATCH[-prerelease][+build]` (build metadata ignored in ordering; prerelease `< normal`; numeric prerelease identifiers compare numerically `<` alphanumeric).
- **Constraint Syntax**: `=1.2.3`, `>=1.0.0`, `<=2.0.0`, `>1.0.0`, `<2.0.0`, `^1.2.3` (`>=1.2.3 <2.0.0`; `^0.2.3` → `>=0.2.3 <0.3.0`; `^0.0.3` → `>=0.0.3 <0.0.4`), `~1.2.3` (`>=1.2.3 <1.3.0`), `*`, space/comma-separated intersections (`>=1.0.0 <1.5.0`), `||` unions.
- **Manifest (`pkg.toml`, `#13 tomlx`)**:
  ```toml
  [package]
  name = "app"
  version = "0.1.0"

  [dependencies]
  a = "^1.0.0"
  b = ">=1.0.0"
  ```
- **Index Input**: Either local `--index <INDEX.json>` or `--registry http://127.0.0.1:<port>` (serving `/v1/index/<pkg>.json` or `/index.json` + artifact blobs `/v1/blobs/<sha256>` / `/v1/packages/<name>/<version>.tar.gz` via `#79`/`#53`).

### Subcommands
1. **`pubgrub-pkg resolve [--manifest <pkg.toml>] [--index <INDEX.json> | --registry <URL>] [--lockfile <pkg.lock>] [--json]`**
   - Runs PubGrub CDCL solver.
   - On **SAT**: writes deterministic `<pkg.lock>` (sorted by package name, storing `name`, `version`, `sha256`, `dependencies`) and (with `--json`) prints canonical JSON:
     ```json
     {"ok": true, "resolved": {"a": "1.2.0", "b": "1.0.0"}, "conflicts": []}
     ```
   - On **UNSAT**: prints human/structured conflict root-cause derivation (`--json` outputs `{"ok": false, "root_cause_packages": ["app", "a", "b"], "derivation": [...]}`) and exits `1`!
2. **`pubgrub-pkg install [--manifest <pkg.toml>] [--lockfile <pkg.lock>] [--registry <URL>] [--cache-dir <DIR>] [--dest <DIR>] [--frozen]`**
   - Reads `<pkg.lock>` (under `--frozen`, refuses if lockfile missing or out-of-sync with `pkg.toml`), fetches missing `.tar.gz` tarballs from `--registry` into CAS `<cache-dir>`, verifies **exact SHA-256** (`#23 cryptox`) BEFORE unpacking (`#27 deflatex` + `#25 tarx` with path-traversal guard `#07`!) into `<dest>`. Any 1-bit hash mismatch in cache or network → diagnostic to `stderr`, exit `1` without touching `<dest>`.
3. **`pubgrub-pkg verify [--lockfile <pkg.lock>] [--dest <DIR>]`**
   - Verifies installed files & lockfile integrity hashes; mismatch → exit `1`.
4. **`pubgrub-pkg tree [--lockfile <pkg.lock>]`**
   - Prints deterministic ASCII dependency tree sorted lexicographically at each level.

### Exit Codes
- `0`: Success.
- `1`: Unsatisfiable dependency graph, SHA-256 verification failure, `--frozen` mismatch, network/registry error, or malformed manifest/lockfile.
- `2`: Invalid CLI subcommand/flags.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### PubGrub CDCL Solver (`pubgrubx`)
```text
// VersionSet: sorted disjoint union of SemVer intervals [lo, hi) -> closed under union, intersect, complement!
// Term: Positive(pkg, VersionSet) | Negative(pkg, VersionSet)
// Incompatibility: { terms: Array<Term>, cause: Root | Depend(pkg, range) | Conflict(id1, id2) }

FUNCTION pubgrub_solve(root_pkg, root_ver, provider) -> Result<Map<Pkg, Ver>, DerivationTree>:
    incompats = [Incompat{terms: [Negative(root_pkg, {root_ver})], cause: Root}]
    solution  = PartialSolution{}   // decision_level, ordered assignments (Decision | Derivation)
    next_pkg  = root_pkg

    LOOP:
        // 1. Unit Propagation: find incompatibilities where all terms except one are Satisfied,
        //    and that remaining term is Inconclusive (not yet Contradicted):
        //    derive its negation at current decision_level!
        //    If an incompatibility becomes fully Satisfied (conflict!):
        conflict = unit_propagate(&solution, &incompats, next_pkg)
        IF conflict.some:
            IF conflict.level == 0:
                RETURN Err(build_derivation_tree(conflict))
            // Conflict Resolution: resolve `conflict` with the derivation cause of its latest term
            // until only ONE term remains at `conflict.level`, creating a learned Incompatibility!
            // Backjump `solution` to `max_previous_level`, add learned incompatibility, and loop!
            learned = resolve_conflict(&solution, conflict)
            backjump(&solution, max_prior_level(learned))
            push_back(incompats, learned)
            next_pkg = most_recent_derived_pkg(learned)
            CONTINUE

        // 2. Decision Making: pick an undecided package with positive unsatisfied constraint
        //    (prefer fewest remaining versions / MRV!), choose its highest allowed version `v`,
        //    fetch `v`'s dependency constraints from `provider` -> add Depend incompatibilities!
        pick = choose_next_undecided(&solution, provider)
        IF pick == NONE:
            RETURN Ok(extract_selected_versions(solution))
        solution.decide(pick.pkg, pick.highest_version)
        add_dependency_incompatibilities(&incompats, pick.pkg, pick.highest_version, provider)
        next_pkg = pick.pkg
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `pubgrub_diamond_and_prerelease` | SemVer 2.0 diamond constraint intersection (`^1.2.0` + `<1.5.0`), `~` / `^0.x` rules, prerelease ordering (`1.0.0-alpha.1 < 1.0.0-beta < 1.0.0`), and `tree` output | `CanonicalJSON` / `ExactTextLines` |
| `conformance` | `pubgrub_50_conflict_and_unsat_proof` | 50 independently generated PubGrub-style conformance cases (rather than a verbatim import of upstream suites) (diamond conflicts, dependency cycles, incompatible transitive ranges, unsolvable graphs reporting exact `root_cause_packages`) | `CustomFunc` (constraint satisfaction + UNSAT root cause check) |
| `conformance` | `pubgrub_registry_install_and_tamper_reject` | End-to-end against live `#79` HTTP registry (`net-protocol`): `resolve` → lockfile → `install --frozen` → verify unpacked files; flip 1 bit in cached/remote `.tar.gz` → `install --frozen` rejects with `exit 1` | `CustomRun` (`net-protocol`) |
| `adversarial` | `pubgrub_bad_semver_missing_frozen_and_flags` | Invalid SemVer `"1.2"`, missing lockfile under `--frozen`, nonexistent registry → exit `1`; invalid subcommand → exit `2` | `ExitAndNonEmptyStderr` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_pubgrub_backtracking_cliff` | Classic PubGrub pathological graph: `root` requires `a >= 1.0` & `b >= 1.0`; `a` has `N=10` vs `10N=100` versions `1.0..100.0`, all depending on `c ^1.0` while `b` requires `c ^2.0` (plus 500-package solvable deep DAG) | Exact solution / exact UNSAT root cause `[root, a, b, c]`, `PeakRSS <= M_base + 48 MiB`, `ScalingRatio <= 25.0`, timeout `15s` | `DP-01`, `DP-04`, `DP-13` (kills $O(100^4)$ DFS!) |

---

## 6. Stdlib Reuse Contract (`pubgrubx`)

Export from `pubgrubx` for `#97–#100`:
- `SemVer`, `VersionRange`, `VersionSet`
- `Solve(root, provider) -> Result<Resolution, ConflictProof>`
- `Lockfile` (`Read`, `Write`, `Verify`)
