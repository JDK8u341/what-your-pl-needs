# Challenge #41: Safe Directory Walker, Symlink Loop Guard & `.gitignore` Finder (`fswalk`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#41` / `fswalk` |
| **Stage** | Stage 5 — OS Automation, Processes, WAL & Local IPC (`#41–#50`) |
| **Host Primitive Tier** | `L1` (`argv`, `readdir`, `stat`/`lstat`, `readlink`, regular file read) |
| **Harness Mode** | `fs-sandbox` + `cli-stdio` |
| **Primary Breakthrough** | Explicit-stack directory traversal that closes each directory handle immediately after reading its entries (surviving 200-deep trees under `ulimit -n 64`), cross-platform ancestor file-identity symlink-loop guard (`(dev, ino)` on POSIX / volume serial + file index on Windows), and hierarchical scoped `.gitignore` rule evaluation with strict deterministic lexicographical output |
| **Design Pressures** | `DP-07` (200-level deep directory traversal under a strict 64-FD limit kills recursive traversals that hold `DIR*` handles open across recursion!), `DP-13` (Symlink self-loops `a -> .` and mutual cycles `a/b -> ../c`, `c/d -> ../a` when `--follow-symlinks` is enabled) |
| **Contributes Stdlib** | `walkx` — Safe deterministic directory walker, symlink loop detector, and scoped `.gitignore` matcher (reused by `#42`, `#43`, `#44`, `#46`, `#47`, `#48`, `#78`) |
| **Reuses Stdlib** | `#06` (`sortx`), `#07` (`pathurl`), `#12` (`clispec`), `#31` (`globx`), `#32` (`regexx`) |

---

## 1. Objective & Real-World Utility

Build `fswalk`, a fast, deterministic, `fd`/`rg --files`-style filesystem finder and reusable library (`walkx`). `fswalk` traverses directory trees with scoped `.gitignore` filtering (reusing `#31`), optional symlink dereferencing with cycle protection, type/extension/depth filters, optional `#32` regex content grep (`--grep`), and strictly sorted deterministic path output (eliminating OS `readdir` ordering nondeterminism). `walkx` serves as the filesystem traversal foundation for `#42` (`fs-snap`), `#43` (`minibuild`), `#44` (`minish`), `#46` (`tarbackup`), `#47` (`wal-kv`), `#48` (`bench-tap`), and `#78` (`git-pack`).

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L1`)**: `argv`, `stdin`/`stdout`/`stderr`, `readdir`, `stat`, `lstat`, `readlink`, regular file `open`/`read`/`close`, `exit`.
- **Honor-System Guideline**: Implement the explicit-stack directory walker, per-directory immediate handle closing, `(dev, ino)` / Windows file-ID ancestor cycle detector, and scoped `.gitignore` stack yourself in `walkx`; do not call external `find`, `fd`, `rg`, or host `filepath.WalkDir`/`os.walk`/`walkdir` libraries.

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
fswalk [FLAGS] [ROOT]
```
Default `ROOT` is `.` if omitted. Unknown flags or out-of-range numeric flags → diagnostic to `stderr`, exit `2`.

### Flags
- `--max-depth <N>`: Non-negative integer (`0` = root entries at depth `1`? Specifically: depth `0` emits nothing except root if `--type d`? Standard `fd` rule: entries directly inside `ROOT` have depth `1`; `--max-depth 0` emits only `ROOT` if matched, or if `--max-depth N >= 1`, descends up to depth `N`; `< 0` → exit `2`; omitted = unlimited).
- `--type <f|d|l>`: Filter by entry type (`f` = regular file, `d` = directory, `l` = symlink). Can be repeated or comma-separated; invalid type char → exit `2`.
- `--ext <EXT>`: Filter regular files by case-sensitive extension without leading dot (e.g., `--ext go`, can be repeated).
- `--hidden`: Include dotfiles/dotdirs (entries whose basename starts with `.`; by default hidden entries are skipped unless explicitly `ROOT`).
- `--no-ignore`: Disable `.gitignore` rule loading and matching (by default `.gitignore` files at `ROOT` and each visited directory are loaded in scoped stack order).
- `--follow-symlinks` / `-L`: Follow symlinked directories (using ancestor file-identity loop detection) and resolve symlinked targets for `--type` checks. Without `-L`, symlinks are never descended into and report as type `l` (even if dangling).
- `--grep <PATTERN>`: Optional `#32` regex pattern; when set, only regular files (or symlinked regular files under `-L`) whose contents match `<PATTERN>` are emitted. Invalid regex → diagnostic to `stderr`, exit `2`.
- `--null` / `-0`: Delimit output paths with `\0` instead of `\n`.

### Deterministic Output & Path Normalization (`stdout`)
- Paths are emitted relative to `ROOT` using forward slashes `/` (e.g., `src/main.txt`, or `./...` normalized via `#07 pathurl` with no trailing slash on directories). If `ROOT` itself is an absolute path, output paths retain `ROOT` prefix with `/` separators.
- **Strict Deterministic Order**: At every directory level, read all entries, **immediately close the directory handle**, sort entry basenames lexicographically ASC (UTF-8 byte order via `#06 sortx`), and traverse in pre-order (emitting a matched directory before descending into its children).
- **Non-fatal Traverse Errors**: Unreadable subdirectories, permission errors, or detected symlink loops emit a structured warning line to `stderr` (e.g., `WARN loop: <path>\n` or `WARN unreadable: <path>\n`), skip the offending branch, continue traversing remaining siblings, and cause the process to exit **`1`** (unless all branches succeeded, in which case exit `0`). Missing `ROOT` → diagnostic to `stderr`, exit `1`.

### Exit Codes
- `0`: Traversal completed with zero I/O or loop warnings.
- `1`: Traversal completed with one or more unreadable-entry / symlink-loop warnings, or missing `ROOT`.
- `2`: Invalid CLI flag, invalid `--type`, negative `--max-depth`, or invalid `--grep` regex.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### Explicit-Stack FD-Safe Walker with Ancestor File-ID Loop Guard & Scoped `.gitignore`
```text
STRUCT FileID {
    dev: u64    // POSIX st_dev; Windows dwVolumeSerialNumber
    ino: u64    // POSIX st_ino; Windows (nFileIndexHigh << 32) | nFileIndexLow
}

STRUCT DirFrame {
    dir_path:   String
    rel_prefix: String          // "" at root, else "a/b"
    depth:      int             // 0 at root
    entries:    Array<DirEntry> // sorted ASC by basename, loaded & closed BEFORE push!
    next_idx:   int
    has_ignore: bool            // whether this frame pushed a .gitignore scope onto ignore_stack
    anc_pushed: bool            // whether this frame pushed a FileID onto ancestor_set
}

FUNCTION walk_root(root: String, opts: WalkOpts):
    root_info, err = stat_or_lstat(root, opts.follow_symlinks)
    IF err != NONE:
        emit_stderr("ERR root: " + root); RETURN exit_code = 1

    stack = []
    ignore_stack = []           // stack of (base_rel_dir, parsed #31 GitIgnore rules)
    ancestors = []              // active ancestor FileID stack from root to current dir
    had_warning = false

    IF root_info.is_dir:
        push_dir_frame(root, "", 0, root_info.file_id, stack, ignore_stack, ancestors, opts, &had_warning)
    ELSE:
        maybe_emit(root, root_info, opts)
        RETURN 0

    WHILE len(stack) > 0:
        top = &stack[len(stack) - 1]
        IF top.next_idx >= len(top.entries):
            popped = pop(stack)
            IF popped.has_ignore: pop(ignore_stack)
            IF popped.anc_pushed: pop(ancestors)
            CONTINUE

        ent = top.entries[top.next_idx]
        top.next_idx += 1

        rel_path = (top.rel_prefix == "") ? ent.name : top.rel_prefix + "/" + ent.name
        full_path = join_slash(top.dir_path, ent.name)

        IF NOT opts.hidden AND starts_with(ent.name, "."):
            CONTINUE

        // Check scoped .gitignore rules (most-recent directory scope wins via #31!)
        is_dir_hint = ent.is_dir_or_followed_dir
        IF NOT opts.no_ignore AND is_ignored_by_stack(ignore_stack, rel_path, is_dir_hint):
            CONTINUE

        IF matches_filters(full_path, ent, opts):
            emit_path(rel_path_or_full(root, rel_path), opts.null_delim)

        IF ent.should_descend AND (opts.max_depth < 0 OR top.depth + 1 < opts.max_depth):
            IF ent.is_symlink AND opts.follow_symlinks:
                IF contains_file_id(ancestors, ent.target_file_id):
                    emit_stderr("WARN loop: " + full_path)
                    had_warning = true
                    CONTINUE
            push_dir_frame(full_path, rel_path, top.depth + 1, ent.file_id_for_ancestor,
                           stack, ignore_stack, ancestors, opts, &had_warning)

    RETURN had_warning ? 1 : 0

FUNCTION push_dir_frame(dir_path, rel_prefix, depth, file_id, stack, ignore_stack, ancestors, opts, had_warning):
    // CRITICAL DP-07 INVARIANT: open dir, read ALL entries, CLOSE dir handle immediately!
    raw_entries, err = read_all_and_close_dir(dir_path)
    IF err != NONE:
        emit_stderr("WARN unreadable: " + dir_path)
        *had_warning = true
        RETURN

    sort_by_name_utf8_asc(raw_entries)
    has_ig = false
    IF NOT opts.no_ignore AND exists_regular(join_slash(dir_path, ".gitignore")):
        rules = parse_gitignore(read_file(join_slash(dir_path, ".gitignore")))
        push(ignore_stack, Scope{base: rel_prefix, rules: rules})
        has_ig = true

    anc_pushed = false
    IF file_id != ZERO_ID:
        push(ancestors, file_id)
        anc_pushed = true

    push(stack, DirFrame{
        dir_path: dir_path, rel_prefix: rel_prefix, depth: depth,
        entries: resolve_entry_metadata(dir_path, raw_entries, opts.follow_symlinks),
        next_idx: 0, has_ignore: has_ig, anc_pushed: anc_pushed
    })
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `basic_walk_sort_and_filters` | Traverses nested tree, verifies strict UTF-8 lexicographical path ordering, `--type f/d/l`, `--ext`, `--max-depth`, `--hidden`, and `--grep` | `ExactBytes` |
| `conformance` | `nested_gitignore_negation_and_scope` | 3-level nested `.gitignore` files with `!` negation overrides, directory-only `dir/` patterns, and `--no-ignore` override | `ExactBytes` |
| `conformance` | `symlinks_dangling_and_follow` | Without `-L`, dangling and directory symlinks appear as type `l` without descending; with `-L`, valid symlinked subtrees are entered while respecting ancestor set | `ExactBytes` |
| `adversarial` | `symlink_self_and_mutual_loops` | Self-loop (`a -> .`), mutual cycle (`a/b -> ../c`, `c/d -> ../a`), and unreadable directory → emits warning on `stderr`, continues traversing healthy siblings, exits `1` with zero hang | `AllOf` (`ExitCode(1)` + `ExactBytes` stdout + `NonEmptyStderr`) |
| `adversarial` | `cli_errors_and_missing_root` | Missing root → exit `1`; invalid `--type`, negative `--max-depth`, invalid `--grep` regex, unknown flag → exit `2` | `ExitAndNonEmptyStderr` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_deep_200_levels_low_fd` | 200-level deep directory chain + fan-out under `ulimit -n 64` (POSIX) / constrained handle budget | Exact deterministic path list SHA-256, `ExitCode == 0`, `PeakRSS <= M_base + 32 MiB`, timeout `20s` | `DP-07` (kills open-`DIR*` recursion via `EMFILE`!) |
| `stress_scaling_10k_entries` | Deterministic tree of `N=1,000` vs `10N=10,000` files across nested `.gitignore` directories | Exact output SHA-256, `ScalingRatio <= 25.0`, `PeakRSS <= M_base + 32 MiB`, timeout `30s` | `DP-07`, `DP-13` |

---

## 6. Stdlib Reuse Contract (`walkx`)

Export from `walkx` for `#42–#100`:
- `Walk(root string, opts WalkOptions) (WalkResult, error)` / streaming callback `WalkFunc` with immediate directory-handle closure, ancestor file-ID loop guard, and scoped `.gitignore` evaluation (`reused by #42, #43, #44, #46, #47, #48, #78`).
- `FileIdentity(path string, follow bool) (FileID, EntryKind, error)` — cross-platform `(dev, ino)` / Win32 volume+index abstraction.
