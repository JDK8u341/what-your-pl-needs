# Challenge #78: Git-Compatible Content-Addressed Object Store & Packfile v2 Engine (`git-pack`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#78` / `git-pack` |
| **Stage** | Stage 8 — Storage Engines, Search & Data Systems (`#71–#80`) |
| **Host Primitive Tier** | `L1` (`argv`, regular file I/O, executable permission bits) |
| **Harness Mode** | `fs-sandbox` |
| **Primary Breakthrough** | Byte-exact **Git Merkle DAG & Packfile v2 (`.pack` + `.idx`) Engine** implementing canonical Git blob/tree/commit serialization (mode `40000`, directory trailing-`/` tree sort), RFC 1950 zlib compression (`#27`), `OBJ_OFS_DELTA` & `OBJ_REF_DELTA` binary delta encoding/decoding (`COPY`/`INSERT`), **iterative** deep delta-chain reconstruction (50+ layers without stack overflow), and Lowest Common Ancestor (LCA) commit traversal |
| **Design Pressures** | `DP-03` (50-layer deep `OBJ_OFS_DELTA` chains from `git gc --aggressive` MUST reconstruct iteratively without stack overflow!), `DP-05` (Exact bit/byte wire compatibility: `40000` tree mode, trailing-`/` tree entry sorting, `OBJ_OFS_DELTA` MSB-varint offset encoding, Packfile v2 `.idx` fanout table, SHA-1 trailer `#55 wsx.SHA1Sum`), `DP-11` (Strict Merkle integrity verified externally by `git fsck --strict --full`), `DP-13` (DAG reachability & LCA commit ancestor resolution), `DP-15` (8-package stdlib composition) |
| **Contributes Stdlib** | `gitx` — Loose Git object store, Packfile v2 `.pack`/`.idx` reader & writer, binary delta encoder/decoder, index/tree/commit builder, and commit-graph LCA engine |
| **Reuses Stdlib** | `#23` (`cryptox`), `#26` (`bitpackx`), `#27` (`deflatex`), `#31` (`globx`), `#35` (`diffx`), `#41` (`walkx`), `#42` (`snapx`), `#55` (`wsx`) |

---

## 1. Objective & Real-World Utility

Build `git-pack` (`minigit` / `gitx`), a real-world Git-wire-compatible content-addressed VCS engine. Repositories created and packed by `git-pack` must pass external `git fsck --strict --full`, `git verify-pack -v`, and `git checkout` cleanly; conversely, `git-pack` must read and check out repositories packed aggressively by `git gc --aggressive --prune=now` containing zero loose objects and 50-layer deep `OBJ_OFS_DELTA` chains.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L1`)**: `argv`, `stdin`/`stdout`/`stderr`, regular file read/write/stat/mode (`L1`).
- **Honor-System Guideline**: Implement Git's object framing (`<type> <size>\0`), tree sorting rules, Packfile v2 `.pack` and `.idx` binary formats, `OBJ_OFS_DELTA` / `OBJ_REF_DELTA` delta codec, and commit-graph traversal yourself in `gitx` using `#26`, `#27`, `#31`, `#35`, `#41`, `#42`, `#55`; do not invoke `git` subprocesses or bind `libgit2`/`go-git`. (External `git` is invoked purely outside the process by the acceptance test harness for bidirectional verification.)

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
git-pack <subcommand> [ARGS]
```
Unknown subcommand or invalid flags -> `stderr`, exit `2`. Object/pack/format errors -> `stderr`, exit `1`.

### Subcommands (operated in current working directory or `-C <REPO_DIR>`)
1. `init`: Initializes `.git/{objects/info,objects/pack,refs/heads}`, `.git/HEAD` (`ref: refs/heads/main\n`), `.git/config` (`repositoryformatversion = 0`).
2. `hash-object [-w] [-t blob|tree|commit] <FILE>`: Computes SHA-1 (`#55 wsx.SHA1Sum`) of `"<type> <len>\0<bytes>"`, optionally zlib-compresses (`#27 deflatex`) into `.git/objects/xx/yyyy...`, prints 40-char hex OID + `\n`.
3. `cat-file (-p|-t|-s) <OID>`: Reads object from loose store OR `.git/objects/pack/*.{idx,pack}` (resolving `OBJ_OFS_DELTA` / `OBJ_REF_DELTA` chains iteratively!), prints pretty content / type / byte size.
4. `add <PATH>...` / `write-tree`: Stages files into `.git/index` (v2 index format) respecting `.gitignore` (`#31 globx`) and `#41 walkx`; `write-tree` writes hierarchical `tree` objects using mode **`40000`** for directories (`100644` / `100755` / `120000` for files/symlinks) sorted by Git's **directory trailing-`/` comparison rule** (`name + "/"` for directories vs `name` for blobs!).
5. `commit-tree <TREE_OID> [-p <PARENT_OID>]* -m <MSG>` & `commit -m <MSG>`: Creates canonical `commit` object (`tree`, `parent` lines, `author`, `committer`, blank line, message) and updates current branch ref atomically.
6. `status`, `diff`, `log [--oneline]`, `branch [<NAME>]`, `checkout <REF_OR_OID>`, `merge-base <OID1> <OID2>` (LCA).
7. `repack`: Packs all reachable objects into `.git/objects/pack/pack-<sha1>.pack` + `pack-<sha1>.idx` (v2) using sliding/window delta compression (`OBJ_OFS_DELTA` with Git `COPY`/`INSERT` opcodes) and optionally prunes loose objects (`--prune`).
8. `verify-pack <PACK_OR_IDX>`: Verifies `.pack` & `.idx` trailing SHA-1s, CRC-32s, fanout table order, and reconstructs every object cleanly.

### Packfile v2 Binary Specification
- **`.pack` header (12B)**: `"PACK" | version: u32_be(2) | num_objects: u32_be`.
- **Object entry header**: byte 0 `[more(1) | type(3) | size_lo(4)]`, subsequent bytes `[more(1) | size_bits(7)]` (LSB-first 7-bit shifts starting at bit 4).
  - Types: `1=commit, 2=tree, 3=blob, 4=tag, 6=OBJ_OFS_DELTA, 7=OBJ_REF_DELTA`.
  - `OBJ_OFS_DELTA`: big-endian offset encoding where each non-final byte encodes `(val + 1)` shifted left 7 (`n = b & 0x7f; while b & 0x80: b = read(); n = ((n + 1) << 7) | (b & 0x7f)`).
  - `OBJ_REF_DELTA`: 20-byte raw base OID.
  - Followed by RFC 1950 zlib stream (`#27 deflatex`) of raw object or delta instructions.
- **Delta stream**: `src_size` (LEB128 `#26`) | `dst_size` (LEB128) | opcodes:
  - `cmd & 0x80 != 0` (**COPY** from base): low 4 bits select `off0..off3` (LE), bits 4..6 select `len0..len2` (LE; if `len == 0`, `len = 0x10000`).
  - `1 <= cmd <= 0x7f` (**INSERT**): copy next `cmd` literal bytes from delta stream.
  - `cmd == 0`: reserved/invalid -> exit `1`.
- **`.idx` v2**: `\xfftOc` (4B) | `version=2` (4B BE) | 256-entry `u32_be` fanout table | sorted 20B OIDs | `u32_be` CRC-32 table | `u32_be` offsets (with MSB set -> 64-bit table) | 20B pack SHA-1 | 20B idx SHA-1.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

```text
// Strictly Iterative Delta Chain Reconstruction (Survives 50+ Layers Without Stack Overflow!)
FUNCTION read_pack_object(pack_fd, idx, offset) -> (type, bytes):
    chain = []                                             // explicit stack of delta frames
    cur_off = offset
    LOOP:
        (obj_type, raw_stream, base_ref) = read_entry_header_and_inflate(pack_fd, cur_off)
        IF obj_type IN {COMMIT, TREE, BLOB, TAG}:
            base_type = obj_type; buf = raw_stream
            BREAK
        ELSE IF obj_type == OBJ_OFS_DELTA:
            push_back(chain, raw_stream)
            cur_off = cur_off - base_ref.neg_offset
        ELSE IF obj_type == OBJ_REF_DELTA:
            push_back(chain, raw_stream)
            cur_off = idx_lookup_offset(idx, base_ref.oid)

    // Replay deltas iteratively from deepest base up to requested object
    FOR i = len(chain) - 1 DOWNTO 0:
        buf = apply_git_delta(buf, chain[i])
    RETURN (base_type, buf)

FUNCTION apply_git_delta(base: Bytes, delta: Bytes) -> Bytes:
    (src_len, p) = read_uvarint(delta, 0)
    (dst_len, p) = read_uvarint(delta, p)
    ASSERT src_len == len(base)
    out = allocate(dst_len); out_pos = 0
    WHILE p < len(delta):
        cmd = delta[p]; p += 1
        IF (cmd & 0x80) != 0:
            off = 0; sz = 0
            IF cmd & 0x01: off |= delta[p]; p += 1
            IF cmd & 0x02: off |= delta[p] << 8; p += 1
            IF cmd & 0x04: off |= delta[p] << 16; p += 1
            IF cmd & 0x08: off |= delta[p] << 24; p += 1
            IF cmd & 0x10: sz  |= delta[p]; p += 1
            IF cmd & 0x20: sz  |= delta[p] << 8; p += 1
            IF cmd & 0x40: sz  |= delta[p] << 16; p += 1
            IF sz == 0: sz = 0x10000
            copy(out[out_pos..], base[off .. off + sz]); out_pos += sz
        ELSE IF cmd > 0:
            copy(out[out_pos..], delta[p .. p + cmd]); p += cmd; out_pos += cmd
        ELSE: ERROR("invalid delta opcode 0x00")
    ASSERT out_pos == dst_len
    RETURN out
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `loose_objects_tree_sort_and_commit` | `init`, nested dirs + files (`a`, `a-file`, `a/b`, verifying trailing-`/` tree sort and mode `40000`), `commit`, `log`, `merge-base`; verified externally by `git fsck --strict --full` | `CustomFunc` |
| `conformance` | `bidir_minigit_pack_to_real_git` | `git-pack` creates multi-branch commits, calls `repack --prune`; external `git fsck --strict --full`, `git verify-pack -v`, and `git checkout` succeed with exit `0` and byte-identical working tree | `CustomFunc` |
| `conformance` | `bidir_real_git_gc_aggressive_50_delta` | External `git` creates 30+ incremental edits across files and runs `git gc --aggressive --prune=now` (zero loose objects, deep `OBJ_OFS_DELTA` chains); `git-pack` executes `log`, `diff`, `checkout`, and `cat-file` verifying byte-identical history | `CustomFunc` |
| `adversarial` | `corrupt_pack_checksum_and_bad_delta` | Flip 1 byte in `.pack` / `.idx`, invalid delta opcode `0x00`, unknown OID -> diagnostic to `stderr`, exit `1` | `ExitAndNonEmptyStderr` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_deep_delta_and_repack_1k` | Repo with `N = 50` vs `10N = 500` incremental file-edit commits packed into deep `OBJ_OFS_DELTA` chains + full `verify-pack` & `checkout` | Clean `git fsck --strict --full` pass (when `git` available) + exact content SHA-256 across all commits, `PeakRSS <= M_base + 48 MiB`, `ScalingRatio <= 25.0`, timeout `60s` | `DP-03`, `DP-05`, `DP-11`, `DP-13`, `DP-15` |

---

## 6. Stdlib Reuse Contract (`gitx`)

Export from `gitx` for `#79–#100`:
- `Repo`, `ObjectStore`, `PackReader`, `PackWriter`, `ApplyDelta`
- Content-addressed blob/tree store patterns — reused by `#79 regx` (`artifact-reg`).
