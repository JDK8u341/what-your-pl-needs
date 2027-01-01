# Challenge #46: Incremental Compressed & Authenticated Backup Tool (`tarbackup`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#46` / `tarbackup` |
| **Stage** | Stage 5 — OS Automation, Processes, WAL & Local IPC (`#41–#50`) |
| **Host Primitive Tier** | `L3` (`mkdir`, `chmod`, `unlink`, `fsync`, atomic `rename`, directory traversal, regular file streaming) |
| **Harness Mode** | `fs-sandbox` |
| **Primary Breakthrough** | End-to-end **10-module stdlib composition** combining deterministic tree walking (`#41`), Merkle snapshots (`#42`), POSIX USTAR (`#25`) + Gzip (`#27`), HMAC-SHA256 signed incremental manifests (`#23`), optional ChaCha20-Poly1305 AEAD encryption (`#30`), atomic `temp -> fsync -> rename` file restoration, and **fail-closed two-step symlink-escape interception** |
| **Design Pressures** | `DP-06` (Streaming archive creation/extraction in bounded memory without buffering whole files or archives), `DP-11` (Atomic write-temp-`fsync`-rename & HMAC/AEAD fail-closed tampering rejection leaving destination untouched), `DP-15` (Large-scale composition across 10 prior stdlib modules) |
| **Contributes Stdlib** | `backupx` — Incremental USTAR+Gzip+AEAD backup archiver, HMAC-signed manifest manager, and sandbox-safe atomic restorer |
| **Reuses Stdlib** | `#07` (`pathurl`), `#11` (`jsonx`), `#12` (`clispec`), `#23` (`cryptox`), `#25` (`tarx`), `#27` (`deflatex`), `#30` (`aeadx`), `#31` (`globx`), `#41` (`walkx`), `#42` (`snapx`) |

---

## 1. Objective & Real-World Utility

Build `tarbackup`, a production-grade incremental backup CLI and reusable library (`backupx`). `tarbackup` archives a directory tree into standard `.tar.gz` (compatible with host `tar -xzf`) or authenticated-encrypted `.tar.gz.enc` (`#30` ChaCha20-Poly1305), produces an HMAC-SHA256-authenticated manifest (`#42` + `#23`), creates incremental delta archives containing only added/modified entries plus deletion tombstones relative to `--base <MANIFEST>`, verifies archive & manifest integrity (`verify`), and restores full or incremental chains (`restore`) atomically while blocking Zip-Slip and two-step symlink-escape attacks.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L3`)**: `argv`, `stdin`/`stdout`/`stderr`, directory walk (`L1`), `mkdir`/`chmod`/`unlink`/`symlink`, streaming file I/O (`L1`), `fsync` + atomic `rename` (`L3`).
- **Honor-System Guideline**: Implement backup orchestration, incremental manifest diffing/signing, streaming USTAR+Gzip+AEAD pipelining, and symlink-escape path verification yourself in `backupx` atop `#25`/`#27`/`#30`/`#41`/`#42`; do not shell out to `tar`, `gzip`, `openssl`, or `restic`.

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
tarbackup <subcommand> [FLAGS]
```
Unknown subcommand, missing required flags, or invalid key hex → diagnostic to `stderr`, exit `2`.

### Flags & Keys
- `--key <HEX64>`: 64-char hex (32-byte) key for HMAC-SHA256 manifest signing and (with `--encrypt`) ChaCha20-Poly1305 AEAD archive encryption. Default when omitted for unencrypted manifests: deterministic zero-key or manifest SHA-256 integrity tag; when `--encrypt` is passed, `--key` (or `--key-file <PATH>`) is REQUIRED (missing → exit `2`).

### Subcommands

#### 1. `tarbackup create --src <DIR> --out <ARCHIVE> --manifest <MANIFEST_JSON> [--encrypt --key <HEX64>] [--no-ignore]`
- Walks `<DIR>` via `#41 walkx` (respecting `.gitignore` unless `--no-ignore`).
- Writes standard `.tar.gz` via `#25 tarx` + `#27 deflatex` (all entry paths normalized relative with `/`, sorted ASC lexicographically; files, empty dirs, and symlinks included).
- If `--encrypt`: frames encrypted output using `#30 aeadx` with a fresh 12-byte L2 CSPRNG nonce (or chunked AEAD stream `[magic="WYPNBK01" | chunk_size:u32_be | base_nonce:12B | {seq:u64_be, len:u32_be, ct_and_tag}...]` with AAD binding chunk index & final-chunk flag so large encrypted backups stream in bounded memory AND reject truncation/reordering!).
- Computes `#42 snapx` manifest + `merkle_root`, signs canonical manifest payload with HMAC-SHA256 (or SHA-256 if no `--key`), and writes `<MANIFEST_JSON>` atomically (`write temp -> fsync -> rename`).
- Emits Canonical JSON summary to `stdout`, exit `0`:
  `{"mode":"full","entries":N,"archive_bytes":B,"merkle_root":"<hex>"}`

#### 2. `tarbackup incremental --src <DIR> --base <BASE_MANIFEST> --out <ARCHIVE> --manifest <NEW_MANIFEST> [--encrypt --key <HEX64>] [--no-ignore]`
- Verifies `<BASE_MANIFEST>` signature (if `--key` provided; invalid signature → exit `1`).
- Computes current snapshot of `<DIR>` and diffs against `<BASE_MANIFEST>` (`#42`):
  - Only `added` and `modified` files/symlinks/empty-dirs (and `mode_changed` metadata) are written into `<ARCHIVE>`.
  - `deleted` paths are recorded in `<NEW_MANIFEST>` under `"deleted_from_base": [...]` (and full current `"snapshot"` entries are preserved so `<NEW_MANIFEST>` also records the expected target `merkle_root`).
- Emits Canonical JSON summary to `stdout`, exit `0`:
  `{"mode":"incremental","packed":P,"deleted":D,"merkle_root":"<hex>"}`

#### 3. `tarbackup restore --archive <ARCHIVE> [--base-archive <BASE_ARC>] [--manifest <MANIFEST_JSON>] --dest <DEST_DIR> [--key <HEX64>]`
- **Fail-Closed Validation BEFORE Modifying `<DEST_DIR>`**:
  - If `--manifest` provided, verify HMAC/hash integrity first (mismatch → exit `1`, zero writes to `<DEST_DIR>`).
  - If `--base-archive` is provided (incremental restore), validate and apply `<BASE_ARC>` first, then apply `<ARCHIVE>` and remove entries in `manifest.deleted_from_base` (verifying `deleted_from_base` paths are strictly confined inside `<DEST_DIR>`!).
  - If encrypted (`--key` required when archive starts with `WYPNBK01`, or `--encrypt` flag): authenticate every AEAD chunk BEFORE committing files to `<DEST_DIR>`.
  - **Path-Traversal & Two-Step Symlink-Escape Defense**:
    1. Reject any tar entry with absolute path, `..` segment, `\0` byte, or drive prefix (`#07 pathurl` lexical check).
    2. Reject any symlink whose resolved target escapes `<DEST_DIR>` OR **any subsequent entry whose parent path traverses through an already-extracted symlink** inside `<DEST_DIR>` (e.g., `escape -> /tmp` followed by `escape/pwn.txt`, or `link -> ../outside` followed by `link/evil.txt`)! On detection, abort immediately, leave no files written outside `<DEST_DIR>`, and exit `1`!
  - Regular files are written via `temp file in target parent -> fsync -> atomic rename` + `chmod`.
  - If `--manifest` is present, verify restored `<DEST_DIR>` Merkle root matches `manifest.merkle_root` (mismatch → exit `1`).
- Emits Canonical JSON summary to `stdout`, exit `0`:
  `{"restored":R,"deleted":D,"merkle_root":"<hex>"}`

#### 4. `tarbackup verify --archive <ARCHIVE> [--manifest <MANIFEST_JSON>] [--key <HEX64>]`
- Streams and validates Gzip CRC-32 + USTAR headers + optional AEAD tags + optional manifest HMAC.
- Emits `{"ok": true, "entries": N}` to `stdout` and exits `0`; on any 1-bit corruption or truncation, emits diagnostic to `stderr` and exits `1`.

### Exit Codes
- `0`: Success.
- `1`: Integrity/HMAC/AEAD failure, Zip-Slip or symlink-escape violation, missing archive/source, or I/O error.
- `2`: Invalid CLI subcommand, missing required flags, or invalid `--key`.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### Two-Step Symlink-Escape Guard & Chunked Streaming AEAD
```text
// Guard executed on EVERY tar entry during restore BEFORE creating/opening target:
FUNCTION validate_restore_entry(dest_root_real: String, entry: TarEntry) -> Result<SafePath, Error>:
    // Step 1: Lexical containment via #07 pathurl (rejects absolute paths, "..", NUL, backslashes)
    rel = pathurl.CleanRel(entry.name)
    IF rel.invalid OR rel == "" OR starts_with(rel, ".."):
        RETURN Err("unsafe_path")

    // Step 2: Walk EVERY parent path component on disk inside dest_root_real.
    // If ANY existing ancestor component is a symlink (via lstat), REJECT immediately!
    // This stops both `link -> /outside` + `link/evil.txt` AND multi-hop symlink chains!
    parts = split(rel, "/")
    cur = dest_root_real
    FOR i = 0 TO len(parts) - 2:
        cur = join(cur, parts[i])
        st = lstat_if_exists(cur)
        IF st.exists AND st.is_symlink:
            RETURN Err("symlink_parent_escape")
        IF st.exists AND NOT st.is_dir:
            RETURN Err("non_dir_parent")

    // Step 3: For symlink entries themselves, verify lexical target stays within dest_root_real
    IF entry.type == SYMLINK:
        parent_rel = join(parts[0 .. len(parts) - 1])
        resolved = pathurl.ResolveRel(parent_rel, entry.linkname)
        IF resolved.escapes_root:
            RETURN Err("symlink_target_escape")

    RETURN Ok(join(dest_root_real, rel))

// Streaming Chunked AEAD (DP-06 + DP-11):
// Format: "WYPNBK01" (8B) | chunk_cap (4B BE) | base_nonce (12B)
// Each chunk i (0, 1, ...):
//   nonce_i = base_nonce XOR u64_be_in_last_8_bytes(i)
//   aad_i   = "WYPNBK01" || u64_be(i) || u8(is_final ? 1 : 0)
//   frame   = u32_be(len(ct_and_tag)) || aead_seal(key, nonce_i, plaintext_chunk, aad_i)
// On decrypt: if ANY tag fails OR stream hits EOF before a chunk with is_final==1,
// FAIL CLOSED (exit 1) BEFORE committing extracted files!
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `full_backup_and_host_tar_interop` | Creates unencrypted `.tar.gz` and restores to new dir verifying identical Merkle root (`#42`); also extracts `.tar.gz` with clean-room `#25`/`#27` (and host `tar -xzf` when available) | `AllOf` (`CanonicalJSON` + `CustomFunc` Merkle equality) |
| `conformance` | `incremental_add_mod_delete_restore` | Full base + incremental backup after adding, modifying, and deleting files; restoring base + incremental yields exact target Merkle root with deleted files removed | `AllOf` (`CanonicalJSON` + `CustomFunc` Merkle equality) |
| `conformance` | `encrypted_aead_roundtrip` | `--encrypt --key <64hex>` full + incremental backup → `verify` → `restore` matches source Merkle root identically | `CanonicalJSON` |
| `adversarial` | `aead_one_bit_tamper_fail_closed` | Flips 1 bit in encrypted archive (or truncates final chunk); `restore` & `verify` exit `1` with non-empty `stderr` and **zero files written** to `--dest` | `AllOf` (`ExitCode(1)` + `NonEmptyStderr` + `CustomFunc` empty dest) |
| `adversarial` | `two_step_symlink_escape_blocked` | Malicious `.tar.gz` containing `link -> ../outside` followed by `link/evil.txt`, plus `../../pwn.txt` → `restore` exits `1` with **zero files created outside `--dest`** | `AllOf` (`ExitCode(1)` + `NonEmptyStderr` + `CustomFunc` outside clean) |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_encrypted_streaming_32mb` | Backup (`create --encrypt`) + `verify` + `restore` of a tree with `N=3.2 MB` vs `10N=32 MB` compressible+random files | Exact restored Merkle root SHA-256, `ScalingRatio <= 25.0`, `PeakRSS <= M_base + 32 MiB`, timeout `45s` | `DP-06`, `DP-11`, `DP-15` |

---

## 6. Stdlib Reuse Contract (`backupx`)

Export from `backupx` for `#47–#100`:
- `CreateBackup(opts BackupOpts) (BackupSummary, error)`, `CreateIncremental(opts IncOpts) (BackupSummary, error)`, `RestoreBackup(opts RestoreOpts) (RestoreSummary, error)`, and `VerifyBackup(opts VerifyOpts) error`.
