# Challenge #42: Content-Addressed Directory Merkle Snapshotter & Change Detector (`fs-snap`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#42` / `fs-snap` |
| **Stage** | Stage 5 — OS Automation, Processes, WAL & Local IPC (`#41–#50`) |
| **Host Primitive Tier** | `L1` (`argv`, `lstat` metadata, streaming regular file read/write) |
| **Harness Mode** | `fs-sandbox` |
| **Primary Breakthrough** | Deterministic **directory-level Merkle root hashing** (SHA-256 over sorted canonical entries), metadata `(size, mtime_ns)` fast-path incremental snapshotting vs `--verify-hashes` full-byte re-hashing (catching same-second same-length tampering), and content-hash pairing for **cross-directory rename/move detection** |
| **Design Pressures** | `DP-06` (Streaming SHA-256 over large files in constant buffer memory without loading entire files into RAM), `DP-11` (Same-second, identical-byte-length file tampering defeating naive `stat`-only mtime checks unless `--verify-hashes` is used) |
| **Contributes Stdlib** | `snapx` — Content-addressed directory Merkle snapshotter, incremental fast-path updater, rename-pairing diff engine, and integrity verifier (reused by `#43`, `#46`, `#69`, `#78`) |
| **Reuses Stdlib** | `#05` (`mapx`), `#11` (`jsonx`), `#12` (`clispec`), `#23` (`cryptox`), `#41` (`walkx`) |

---

## 1. Objective & Real-World Utility

Build `fs-snap`, a content-addressed directory snapshot and change-detection tool + library (`snapx`). Given a directory tree, `fs-snap` computes a reproducible Canonical JSON snapshot manifest and hierarchical SHA-256 Merkle root (`create`), detects added, deleted, modified, mode-changed, and cross-directory renamed files between two snapshots (`diff`), and verifies an existing directory against a saved snapshot to catch 1-bit silent corruption (`verify`). `snapx` directly underpins `#43` (`minibuild` input fingerprinting), `#46` (`tarbackup` incremental manifests), `#69` (`mini-dynamo` Merkle anti-entropy), and `#78` (`git-pack` tree hashing).

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L1`)**: `argv`, `stdin`/`stdout`/`stderr`, directory traversal via `walkx`, `lstat`, streaming regular file read/write, `exit`.
- **Honor-System Guideline**: Implement Merkle tree construction, streaming SHA-256 hashing (`#23`), fast-path stat reuse, content-paired rename detection, and verification yourself in `snapx`; do not call `git`, `rsync`, `rclone`, or external snapshot/hash tools.

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
fs-snap <subcommand> [FLAGS]
```
Unknown subcommand, missing required flags, or invalid arguments → diagnostic to `stderr`, exit `2`.

### Subcommands

#### 1. `fs-snap create --dir <DIR> --out <SNAP_JSON> [--base <PREV_SNAP>] [--verify-hashes] [--ignore-hidden]`
- Walks `<DIR>` deterministically via `#41 walkx` (with `.gitignore` disabled by default so all files in `<DIR>` are captured unless `--ignore-hidden` skips dotfiles; symlinks recorded as type `"symlink"` with `target` string, never followed).
- File hashing:
  - If `--base <PREV_SNAP>` is provided AND `--verify-hashes` is NOT set: for any regular file whose `rel_path`, `size`, and `mtime_ns` match `<PREV_SNAP>` identically, reuse its recorded `sha256` without re-reading file bytes (fast path!).
  - Otherwise (new file, metadata change, or `--verify-hashes` set): stream file bytes in `64 KiB` chunks through `#23 cryptox` SHA-256.
- Writes Canonical JSON manifest (`#11 jsonx`) to `<SNAP_JSON>` (or `stdout` if `--out -`) AND prints the 64-char hex `merkle_root` line (`<merkle_root>\n`) to `stdout` when `--out` is a file path:
  ```json
  {
    "version": 1,
    "merkle_root": "<64-hex-sha256>",
    "entries": [
      {"path": "a/b.txt", "type": "file", "size": 12, "mode": "0644", "mtime_ns": 1700000000000000000, "sha256": "<64-hex>"},
      {"path": "link", "type": "symlink", "size": 6, "mode": "0777", "mtime_ns": 0, "target": "a/b.txt", "sha256": "<64-hex-of-target>"}
    ]
  }
  ```
  - `entries` is sorted strictly ASC by `path` (UTF-8 byte order). Directories with no files still contribute to Merkle tree structure if empty? Specify cleanly: include explicit `"type": "dir"` entries for empty directories (or all directories? Let's include `"type": "dir"` ONLY for empty leaf directories? No, even cleaner: include all files and symlinks, plus `"type": "dir"` entries for empty directories so empty-dir creation/deletion is also tracked; or include every entry visited. Let's specify: `entries` contains all regular files, symlinks, and empty directories, sorted ASC by `path`).
  - `mode` is normalized cross-platform octal permission string (e.g. `"0644"` or `"0755"` for executable regular files, `"0777"` for symlinks, `"0755"` for dirs; on Windows map read-only vs writable + `.exe`/executable bit cleanly and deterministically).

#### 2. `fs-snap diff --old <SNAP_A> --new <SNAP_B>`
- Compares two snapshot JSON files and emits Canonical JSON to `stdout`, exit `0`:
  ```json
  {
    "old_root": "<64-hex>",
    "new_root": "<64-hex>",
    "added": ["new.txt"],
    "deleted": ["gone.txt"],
    "modified": ["changed.txt"],
    "mode_changed": ["script.sh"],
    "renamed": [{"from": "old/a.txt", "to": "new/b.txt", "sha256": "<64-hex>"}]
  }
  ```
- **Exact Classification & Rename Pairing Rules**:
  - Paths present in both `old` and `new`:
    - If `type` differs OR `sha256` differs OR (`type == "file"` and `size` differs): classify as `"modified"`.
    - Else if `mode` differs: classify as `"mode_changed"`.
  - Unmatched deleted paths (`D`, only in `old`) and unmatched added paths (`A`, only in `new`) of `"type": "file"`:
    - Group by `sha256`. For each `sha256` present in both `D` and `A`, pair `min(len(D_h), len(A_h))` entries in ascending lexicographical path order (`D_h[i] -> A_h[i]`) as `"renamed"` and remove those paired paths from `"deleted"` / `"added"`.
  - All output arrays sorted ASC lexicographically (for `renamed`, sorted ASC by `("from", "to")`).

#### 3. `fs-snap verify --dir <DIR> --snap <SNAP_JSON>`
- Re-walks `<DIR>` and performs full streaming SHA-256 verification (ignoring `mtime_ns` fast path!) against `<SNAP_JSON>`.
- Emits Canonical JSON report to `stdout`:
  ```json
  {"ok": true, "expected_root": "<hex>", "actual_root": "<hex>", "mismatches": []}
  ```
  where each mismatch entry is `{"path": "<rel>", "reason": "corrupted|missing|unexpected|mode_changed"}` sorted ASC by `path`.
- Exits **`0`** if `ok == true`, **`1`** if any mismatch exists (with non-empty diagnostic summary on `stderr`), or `1` on unreadable files / invalid JSON.

### Exit Codes
- `0`: Success (`create`, `diff`, or `verify` passed).
- `1`: Verification mismatch in `verify`, invalid snapshot JSON, or filesystem I/O error.
- `2`: Invalid CLI subcommand or flags.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### Hierarchical Merkle Root & Content-Paired Rename Diff
```text
// Merkle tree construction: bottom-up over path hierarchy
FUNCTION compute_merkle_root(entries: Array<SnapEntry>) -> Hex256:
    // Build virtual directory tree keyed by parent directory path
    // Leaf hash:
    //   file:    SHA256("blob\x00" + decimal(size) + "\x00" + sha256_bytes)
    //   symlink: SHA256("link\x00" + target_utf8_bytes)
    //   dir:     SHA256("tree\x00" + sorted_child_records)
    //     where each child record is: kind_byte ('F'|'L'|'D') + ":" + basename + "\x00" + child_hash_bytes
    tree = group_by_directory(entries)
    RETURN hash_dir_node(tree, "")

// Streaming constant-memory file SHA-256 (DP-06)
FUNCTION hash_file_streaming(path: String) -> (size: i64, digest: Hex256):
    f = open_read(path)
    h = sha256_init()
    buf = byte_array(65536)
    total = 0
    LOOP:
        n = read(f, buf)
        IF n == 0: BREAK
        sha256_update(h, buf[0..n])
        total += n
    close(f)
    RETURN (total, sha256_final_hex(h))

// Rename-pairing diff
FUNCTION diff_snapshots(old_snap, new_snap) -> DiffReport:
    old_map = index_by_path(old_snap.entries) // #05 mapx
    new_map = index_by_path(new_snap.entries)
    unmatched_del = []; unmatched_add = []; modified = []; mode_changed = []

    FOR path, oe IN sorted_entries(old_map):
        ne = lookup(new_map, path)
        IF ne == NONE:
            push(unmatched_del, oe)
        ELSE IF oe.type != ne.type OR oe.sha256 != ne.sha256 OR oe.size != ne.size:
            push(modified, path)
        ELSE IF oe.mode != ne.mode:
            push(mode_changed, path)

    FOR path, ne IN sorted_entries(new_map):
        IF lookup(old_map, path) == NONE:
            push(unmatched_add, ne)

    // Group unmatched regular files by sha256 to pair renames deterministically
    del_by_hash = group_files_sorted_by_path(unmatched_del)
    add_by_hash = group_files_sorted_by_path(unmatched_add)
    renamed = []; deleted = []; added = []

    FOR hash, d_list IN del_by_hash:
        a_list = lookup(add_by_hash, hash)
        k = min(len(d_list), len(a_list))
        FOR i = 0 TO k - 1:
            push(renamed, Rename{from: d_list[i].path, to: a_list[i].path, sha256: hash})
        FOR i = k TO len(d_list) - 1: push(deleted, d_list[i].path)
    // Add remaining unmatched non-files and unpaired adds to deleted / added
    sort_all_outputs(added, deleted, modified, mode_changed, renamed)
    RETURN DiffReport{...}
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `merkle_determinism_and_diff` | Creating snapshots twice on identical tree yields byte-identical JSON & Merkle root; `diff` detects added, deleted, modified, and mode-changed entries | `CanonicalJSON` |
| `conformance` | `cross_dir_rename_pairing` | Moves multiple files across directories (including duplicate-content files) and verifies deterministic 1-to-1 `renamed` pairing in `diff` | `CanonicalJSON` |
| `conformance` | `same_second_same_len_tamper` | Rewrites a file in-place with identical byte length and identical `mtime_ns`: `--base` fast-path keeps cached hash, whereas `--verify-hashes` and `verify` detect the modification and update/flag `merkle_root` | `AllOf` (`CanonicalJSON` + `ExitCode`) |
| `adversarial` | `one_bit_corruption_verify_fail` | Flips 1 bit in a tree file and deletes another; `verify` exits `1`, emits exact mismatch reasons/paths sorted ASC, and reports `ok: false` | `AllOf` (`ExitCode(1)` + `CanonicalJSON` + `NonEmptyStderr`) |
| `adversarial` | `invalid_snap_and_cli_errors` | Corrupted snapshot JSON or missing `--dir` → exit `1`; invalid subcommand or missing `--old`/`--new` → exit `2` | `ExitAndNonEmptyStderr` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_streaming_32mb_tree` | Directory containing a 32 MiB binary file + 200 small files → `create` + `verify` | Exact Merkle root SHA-256, `PeakRSS <= M_base + 24 MiB`, timeout `25s` | `DP-06` (kills `read_all` buffering of large files!) |
| `stress_scaling_5k_files` | `N=500` vs `10N=5,000` files across nested folders → `create` + `diff` | Exact `merkle_root` & `CanonicalJSON`, `ScalingRatio <= 25.0`, `PeakRSS <= M_base + 40 MiB`, timeout `30s` | `DP-06`, `DP-11` |

---

## 6. Stdlib Reuse Contract (`snapx`)

Export from `snapx` for `#43–#100`:
- `CreateSnapshot(dir string, opts SnapOptions) (Snapshot, error)` & `ComputeMerkleRoot(entries []SnapEntry) string` (`reused by #43, #46, #69, #78`).
- `DiffSnapshots(oldSnap, newSnap Snapshot) DiffReport` & `VerifySnapshot(dir string, snap Snapshot) (VerifyReport, error)` (`reused by #46`).
