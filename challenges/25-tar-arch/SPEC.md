# Challenge #25: POSIX.1-1988 USTAR Archive Codec (`tar-arch`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#25` / `tar-arch` |
| **Stage** | Stage 3 — Binary Codecs, Checksums, Crypto, Compression & BigInt (`#21–#30`) |
| **Host Primitive Tier** | `L1` (`argv`, regular file I/O + `mkdir` for `extract`, raw binary stdio) |
| **Harness Mode** | `fs-sandbox` + `cli-stdio` |
| **Primary Breakthrough** | Fixed 512-byte binary record layout packing/unpacking, 512-byte block alignment padding, ASCII octal field & header checksum verification, USTAR `prefix`+`name` 255-byte path splitting, and Zip-Slip path-jail extraction safety |
| **Design Pressures** | `DP-02` (NUL-padded fixed ASCII header fields & binary payloads), `DP-05` (512-byte block boundary alignment, octal formatting & unsigned checksums), `DP-06` (Streaming 16 MiB archive payloads) |
| **Contributes Stdlib** | `tarx` — POSIX.1-1988 USTAR streaming archive reader, writer, verifier & path-jail extractor |
| **Reuses Stdlib** | `#01` (`coreio`), `#06` (`sortx`), `#07` (`pathurl`), `#11` (`jsonx`), `#12` (`clispec`), `#21` (`binx`) |

---

## 1. Objective & Real-World Utility

Build `tar-arch`, a streaming **POSIX.1-1988 USTAR** `.tar` archive codec (`create`, `list`, `verify`, `extract`, `extract-one`) that interoperates directly with standard OS `tar` implementations while enforcing strict **Zip-Slip** path-traversal and symlink-escape defenses via `#07` `pathurl`. `tarx` directly combines with `#27` (`gzip-deflate`) and `#41` (`fswalk`) in Stage 5 `#46` (`tarbackup`).

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L1`)**: `argv`, raw binary `stdin`/`stdout`/`stderr`, regular file `open`/`read`/`write`/`close`, `stat` (file size), `mkdir` (creating subdirectories during `extract`), `exit`.
- **Honor-System Guideline**: Implement the 512-byte USTAR header parser/serializer, octal codec, and extraction jail directly in `tarx`; do not call Go's `archive/tar`, Python's `tarfile`, or shell out to `/bin/tar`.

---

## 3. Exact CLI & Wire Contract

### Subcommands
```text
tar-arch create      --output <OUT.tar> [--mtime <EPOCH>] <REL_FILE>...
tar-arch list        <ARCHIVE.tar | ->
tar-arch verify      <ARCHIVE.tar | ->
tar-arch extract     --dest <DIR> <ARCHIVE.tar | ->
tar-arch extract-one --path <POSIX_PATH> <ARCHIVE.tar | ->
```
- Unknown subcommand/flags, missing required flags, or invalid `--mtime` → exit `2` + non-empty `stderr`.

### POSIX.1-1988 USTAR 512-Byte Header Layout
| Byte Offset | Size | Field | Encoding / Notes |
| :---: | :---: | :--- | :--- |
| `0..99` | `100` | `name` | NUL-terminated/padded POSIX `/` path (or suffix when `prefix` used) |
| `100..107` | `8` | `mode` | Octal ASCII + `\0` (e.g., `"0000644\0"`) |
| `108..115` | `8` | `uid` | Octal ASCII (`"0000000\0"`) |
| `116..123` | `8` | `gid` | Octal ASCII (`"0000000\0"`) |
| `124..135` | `12` | `size` | 11 octal digits + `\0` (max $8^{11}-1 \approx 8\text{ GiB}$) |
| `136..147` | `12` | `mtime` | 11 octal digits + `\0` (Unix epoch seconds) |
| `148..155` | `8` | `chksum` | Unsigned byte sum of all 512 bytes (with `148..155` treated as `0x20` spaces), written as 6 octal digits + `\0` + `' '` |
| `156` | `1` | `typeflag` | `'0'` or `'\0'` = regular file; `'5'` = dir; `'2'` = symlink; `'1'` = hardlink |
| `157..256` | `100` | `linkname` | Link target for `'1'` / `'2'` |
| `257..262` | `6` | `magic` | `"ustar\0"` (accept `"ustar "` GNU magic on read for interop!) |
| `263..264` | `2` | `version` | `"00"` |
| `265..296` | `32` | `uname` | NUL-padded owner name (empty `""` on `create`) |
| `297..328` | `32` | `gname` | NUL-padded group name (empty `""` on `create`) |
| `329..336` | `8` | `devmajor` | `"0000000\0"` |
| `337..344` | `8` | `devminor` | `"0000000\0"` |
| `345..499` | `155` | `prefix` | Optional POSIX path prefix; full path = `prefix + "/" + name` when non-empty |
| `500..511` | `12` | padding | Zero bytes `0x00` |

### Subcommand Specifications
1. **`tar-arch create --output <OUT.tar> [--mtime <EPOCH>] <REL_FILE>...`**
   - Always stores clean **POSIX `/` paths** inside tar headers (even when running on Windows where CLI paths might contain `\`; normalize `\` → `/` on input, reject absolute paths, drive prefixes like `C:`, or `..` traversal with exit `1`!).
   - Sorts input entries lexicographically by their normalized POSIX archive path (via `#06` `sortx`) for **100% deterministic archives**.
   - `--mtime <EPOCH>`: unsigned integer Unix timestamp written to every header (default `0`, guaranteeing bit-exact reproducibility across OSes!).
   - **USTAR long-path split (`len > 100`)**: If `len(path) <= 100`, `prefix = ""`, `name = path`. If `101 <= len(path) <= 255`, find the rightmost `/` at index `i` with `1 <= i <= 155` and `len(path) - i - 1 <= 100`, setting `prefix = path[0..i]`, `name = path[i+1..]`. If no valid USTAR split exists (`len > 255` or single filename `> 100`) → exit `1` + `stderr`.
   - Streams each file's exact raw bytes, zero-pads payload to next 512-byte multiple, and appends **two 512-byte zero blocks** (1,024 zero bytes) at EOF.
2. **`tar-arch list <ARCHIVE.tar | ->`**
   - Streams headers, verifies unsigned header checksums and payload lengths (truncated file/block → exit `1`), stops cleanly on two consecutive 512-byte zero blocks (or clean EOF after valid blocks), and prints a JSON array to `stdout`:
     ```json
     [
       {"path": "a.txt", "type": "file", "size": 5, "mode": "0644", "mtime": 0},
       {"path": "sub/", "type": "dir", "size": 0, "mode": "0755", "mtime": 0}
     ]
     ```
     (`type` ∈ `{"file", "dir", "symlink", "hardlink", "other"}`; include `"linkname"` field when `type` is `"symlink"` or `"hardlink"`; `mode` formatted as 4-digit octal permission bits `mode & 0o7777`, e.g., `"0644"`, `"0755"`.)
3. **`tar-arch verify <ARCHIVE.tar | ->`**
   - Verifies header checksums, valid octal fields, complete 512-byte aligned payloads, clean EOF, AND **Zip-Slip path-jail safety** on EVERY entry (rejecting absolute paths `/...`, `..` traversal, `\` backslashes, Windows drive letters `C:`, embedded NULs, AND any symlink/hardlink whose target resolves outside the archive root via `#07` `pathurl.JailResolve`!).
   - Valid: prints `OK entries=<N> bytes=<TOTAL_PAYLOAD_BYTES>\n`, exits `0`.
   - Invalid/unsafe: prints `0` bytes to `stdout`, diagnostic to `stderr`, exits `1`.
4. **`tar-arch extract-one --path <POSIX_PATH> <ARCHIVE.tar | ->`**
   - Validates headers while streaming until finding regular file matching `<POSIX_PATH>` (exact normalized match), streams its exact raw bytes to `stdout`, exits `0`. Missing path, non-file entry, or corrupted/unsafe archive → exit `1` + `stderr`.
5. **`tar-arch extract --dest <DIR> <ARCHIVE.tar | ->`**
   - **Pre-validates / checks EVERY entry path via `#07` `pathurl.JailResolve`** BEFORE creating any file or directory:
     - Rejects absolute paths, `..` traversal, `\`, drive prefixes (`C:`), or any symlink/hardlink entry escaping `<DIR>` (to stay 100% portable on unprivileged Windows hosts, reject symlink/hardlink entries targeting outside `<DIR>` with exit `1`, and skip or reject symlinks safely — specifically: **reject any archive containing unsafe paths or escaping symlinks/hardlinks with exit `1` and ZERO writes outside `<DIR>`!**).
   - Creates parent directories under `<DIR>` as needed and streams each regular file payload directly to disk (closing every FD immediately!).

### Exit Codes
- `0`: Success.
- `1`: Corrupted checksum, truncated archive, invalid octal, Zip-Slip / unsafe path, missing entry/file, or path un-splittable in USTAR.
- `2`: CLI usage error.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### 512-Byte USTAR Header Checksum & Block Alignment
```text
FUNCTION compute_ustar_checksum(hdr: byte[512]) -> u32:
    sum: u32 = 0
    FOR i FROM 0 TO 511:
        IF i >= 148 AND i <= 155:
            sum += 0x20                // checksum field treated as 8 ASCII spaces!
        ELSE:
            sum += u32(hdr[i])         // MUST be unsigned byte 0..255!
    RETURN sum

FUNCTION parse_octal_field(field: Bytes) -> Result<u64, Error>:
    // Trim leading spaces/NULs and trailing spaces/NULs
    s = trim_spaces_and_nuls(field)
    IF len(s) == 0: RETURN Ok(0)
    val: u64 = 0
    FOR b IN s:
        IF b < '0' OR b > '7': RETURN Err("invalid octal digit")
        val = (val << 3) | u64(b - '0')
    RETURN Ok(val)

FUNCTION split_ustar_path(path: String) -> Result<(prefix: String, name: String), Error>:
    IF len(path) <= 100: RETURN Ok(("", path))
    IF len(path) > 255:  RETURN Err("path exceeds USTAR 255-byte limit")
    // Find rightmost '/' with 1 <= i <= 155 and len(path) - i - 1 <= 100
    best = -1
    FOR i FROM 1 TO min(155, len(path) - 2):
        IF path[i] == '/' AND (len(path) - i - 1) <= 100:
            best = i
    IF best < 0: RETURN Err("path cannot be split into USTAR prefix(<=155)/name(<=100)")
    RETURN Ok((path[0..best], path[best+1..]))

FUNCTION padded_block_size(size: u64) -> u64:
    rem = size MOD 512
    RETURN if rem == 0 then 0 else (512 - rem)
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `create_list_verify_extract` | Create deterministic `.tar` from 3 files (0 B, 512 B exact boundary, 513 B binary `0x00..0xFF`), verify `list`, `verify`, `extract`, `extract-one` | `CanonicalJSON` / `ExactBytes` |
| `conformance` | `interop_standard_tar` | **Cross-implementation oracle (`T14`)**: standard Go `archive/tar` generates USTAR archives (nested dirs, 0/512/513 B, >100-byte `prefix+name` 180-char path) decoded by `tar-arch`, AND `tar-arch create` output validated by Go `archive/tar`! | `CustomFunc` (`archive/tar` interop) |
| `conformance` | `long_prefix_split_180b` | Creating and extracting a file with a 180-byte nested path (`a/.../file.bin`) proving USTAR `prefix`+`name` split | `ExactBytes` |
| `adversarial` | `zip_slip_and_symlink_escape` | Malicious tar entries: `../../evil.txt`, `/etc/passwd`, `a/../../escape`, `C:\evil.txt`, `sub/link -> ../../../etc/passwd` → `verify` AND `extract` MUST exit `1` with ZERO files created outside `--dest`! | `AllOf` (`ExitAndNonEmptyStderr` + `CustomFunc` outside-clean check) |
| `adversarial` | `corrupt_chksum_and_trunc` | 1-bit flipped header checksum, truncated file payload, invalid octal `'9'` → exit `1`; bad CLI flags → exit `2` | `ExitAndNonEmptyStderr` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_stream_16mb_create` | Create a USTAR archive from a 16 MiB binary payload | Exact SHA-256 payload match, `PeakRSS <= M_base + 24 MiB`, timeout `30s` | `DP-05`, `DP-06` (streaming 512B chunks, zero whole-archive RAM load) |
| `stress_stream_16mb_verify` | Verify 16 MiB USTAR archive via stdin | Exact SHA-256 payload match, `PeakRSS <= M_base + 24 MiB`, timeout `30s` | `DP-05`, `DP-06` (streaming 512B chunks, zero whole-archive RAM load) |
| `stress_stream_16mb_extract_one` | Extract a 16 MiB archive payload via extract-one | Exact SHA-256 payload match, `PeakRSS <= M_base + 24 MiB`, timeout `30s` | `DP-05`, `DP-06` (streaming 512B chunks, zero whole-archive RAM load) |
| `stress_scaling_entries` | `create` + `list` + `verify` over $N = 100$ vs $10N = 1{,}000$ files | `ScalingRatio <= 25.0`, `PeakRSS <= M_base + 32 MiB`, timeout `30s` | `DP-01`, `DP-05` |

---

## 6. Stdlib Reuse Contract (`tarx`)

Export from `tarx` for `#26–#100`:
- `Writer` (`WriteHeader`, `WritePayload`, `Close` writing 1024-byte EOF marker)
- `Reader` (`NextHeader`, `ReadPayload`, `VerifySafePath`) — directly reused in `#46 tarbackup`!
