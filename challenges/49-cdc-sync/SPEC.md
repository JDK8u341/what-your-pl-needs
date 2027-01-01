# Challenge #49: FastCDC Content-Defined Chunking & Binary Delta Sync (`cdc-sync`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#49` / `cdc-sync` |
| **Stage** | Stage 5 — OS Automation, Processes, WAL & Local IPC (`#41–#50`) |
| **Host Primitive Tier** | `L3` (streaming file read/seek, `fsync` + atomic `rename`) |
| **Harness Mode** | `fs-sandbox` + `cli-stdio` |
| **Primary Breakthrough** | **Wen Xia et al. (USENIX ATC 2016) FastCDC** algorithm: 64-bit unsigned Gear lookup-table rolling hash, `MinSize` cut-point skipping, and dual normalized masks (`MaskS` / `MaskL`) producing shift-invariant content-addressed variable chunks, paired with compact CBOR binary delta encoding and bit-exact atomic target reconstruction |
| **Design Pressures** | `DP-05` (Exact 64-bit unsigned wrapping left-shift + Gear table addition and bitmask cut-point testing), `DP-06` (Streaming chunking and delta application in constant memory), `DP-12` (Hot byte-by-byte rolling hash loop with zero per-byte heap allocation) |
| **Contributes Stdlib** | `cdcx` — FastCDC Gear rolling-hash chunker, CBOR binary delta generator, and atomic patch applier |
| **Reuses Stdlib** | `#04` (`ringbuf`), `#05` (`mapx`), `#12` (`clispec`), `#21` (`binx`), `#23` (`cryptox`), `#24` (`cborx`) |

---

## 1. Objective & Real-World Utility

Build `cdc-sync`, a modern binary delta synchronization engine (`rsync`/`restic` core) and library (`cdcx`). Unlike fixed-size chunking—where inserting 1 byte at offset 100 invalidates 100% of subsequent blocks—FastCDC shifts chunk boundaries seamlessly along with the data, achieving $> 90\%$ block reuse after single-byte insertions, middle deletions, tail appends, and block swaps. `cdc-sync` provides `chunk` (index chunks), `delta` (emit compact CBOR delta referencing reusable base chunks + literal new chunks), `apply` (reconstruct target atomically via `temp -> fsync -> rename`), and `dedup-stats`.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L3`)**: `argv`, `stdin`/`stdout`/`stderr`, streaming file read/seek/write (`L1`), `fsync` + atomic `rename` (`L3`).
- **Honor-System Guideline**: Implement the deterministic 256-entry 64-bit Gear table, FastCDC dual-mask cut-point scanner, CBOR delta encoding (`#24`), and atomic reconstruction yourself in `cdcx`; do not call `librsync`, `zsync`, `restic`, or `borg`.

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
cdc-sync <subcommand> [FLAGS]
```
Default FastCDC parameters: `--min-size 2048 --avg-size 8192 --max-size 32768` (invariant: `64 <= min <= avg <= max`, `avg` power of 2 or general mask derivation; let's require `avg` power of 2 in `[256..1048576]` or derive `bits = log2(avg)` cleanly; invalid parameter relationship → exit `2`).

### Deterministic 256-Entry 64-bit Gear Table
- Generated deterministically via SplitMix64 with fixed seed `0x5759504E43444331` (`"WYPNCUC1"` / `"WYPNCDC1"`):
  - `state = 0x5759504E43444331`; for `i = 0..255`: `state += 0x9E3779B97F4A7C15` (mod $2^{64}$); `z = state`; `z = (z ^ (z >> 30)) * 0xBF58476D1CE4E5B9`; `z = (z ^ (z >> 27)) * 0x94D049BB133111EB`; `GEAR[i] = z ^ (z >> 31)`.
- **Normalized Masks (Xia et al. USENIX ATC 2016, NC=2)**:
  - Let `b = floor(log2(avg_size))`.
  - `MaskS` (stricter mask for `pos < avg_size`, `b + 1` or `b + 2` bits set): `bitmask(b + 2)` (e.g., for `avg=8192`, `b=13`, 15 ones: `(1 << 15) - 1`, or spread mask `0x0003_5907_0353_0000`? Using a bit-spread mask or simple `(1 << k) - 1`? Note: FastCDC checks `(fp & Mask) == 0` where `fp = (fp << 1) + GEAR[byte]`. Because `(fp << 1)` shifts new entropy into low bits and discards high bits, a low-bit mask `(1 << k) - 1` or scattered mask across low 48 bits works identically if `GEAR[b]` is full 64-bit uniform random! Using `MaskS = (1 << min(b + 1, 63)) - 1` (or `b + 2`) and `MaskL = (1 << max(b - 1, 1)) - 1` guarantees exact uniform cut-point probability $2^{-(b+1)}$ before `avg` and $2^{-(b-1)}$ after `avg`!).

### Subcommands

#### 1. `cdc-sync chunk [--min-size <M>] [--avg-size <A>] [--max-size <X>] <FILE>`
- Streams `<FILE>` through FastCDC and emits Canonical JSON (`#11`/`#24`) OR TSV? Let's emit Canonical JSON to `stdout`, exit `0`:
  ```json
  {
    "file_size": 4194304,
    "file_sha256": "<64-hex>",
    "min_size": 2048,
    "avg_size": 8192,
    "max_size": 32768,
    "chunks": [
      {"offset": 0, "length": 7412, "sha256": "<64-hex>"}
    ]
  }
  ```

#### 2. `cdc-sync delta --old <OLD_FILE> --new <NEW_FILE> --out <DELTA_CBOR> [--min-size ...] [--avg-size ...] [--max-size ...]`
- Chunks `<OLD_FILE>` into `mapx` keyed by chunk `sha256` → `(old_offset, length)`.
- Chunks `<NEW_FILE>`: for each new chunk, if its `sha256` exists in `old_map`, emit a `CopyOp{offset, length}`; else emit a `DataOp{bytes}` (raw chunk payload).
- Writes CBOR (`#24 cborx`) delta envelope to `<DELTA_CBOR>`:
  `{"v": 1, "new_size": <u64>, "new_sha256": <32B>, "ops": [[0, old_offset, length] | [1, raw_bytes], ...]}`.
- Emits Canonical JSON stats to `stdout`, exit `0`:
  `{"old_size":S1,"new_size":S2,"reused_bytes":R,"literal_bytes":L,"reuse_ratio":0.95,"delta_bytes":D}`

#### 3. `cdc-sync apply --old <OLD_FILE> --delta <DELTA_CBOR> --out <OUT_FILE>`
- Decodes `<DELTA_CBOR>` (`#24`). Note: `--out` MAY equal `--old` (in-place update)! Because we write to a temp file in `<OUT_FILE>`'s directory, `fsync`, verify streaming `SHA-256 == new_sha256` AND `size == new_size`, and ONLY THEN atomic-`rename` over `<OUT_FILE>`!
- If CBOR is corrupted, any `CopyOp` bounds exceed `<OLD_FILE>`, or final SHA-256 mismatches `new_sha256` → remove temp file, leave `<OUT_FILE>` untouched, emit diagnostic to `stderr`, exit `1`.
- Emits `{"ok":true,"size":S,"sha256":"<64-hex>"}\n` to `stdout`, exit `0`.

#### 4. `cdc-sync dedup-stats --old <OLD_FILE> --new <NEW_FILE> [--min-size ...] [--avg-size ...] [--max-size ...]`
- Computes chunk reuse metrics without writing a delta file and emits the same Canonical JSON stats object to `stdout`, exit `0`.

### Exit Codes
- `0`: Success.
- `1`: File missing/unreadable, corrupted CBOR delta, out-of-bounds copy instruction, or SHA-256 verification failure.
- `2`: Invalid CLI subcommand, missing required flags, or invalid chunk-size bounds.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### FastCDC Gear Rolling Hash & Dual-Mask Normalized Chunking
```text
FUNCTION fastcdc_next_cut(buf: Bytes, start: int, end: int, min_sz: int, avg_sz: int, max_sz: int) -> int:
    avail = end - start
    IF avail <= min_sz:
        RETURN end

    limit = min(avail, max_sz)
    norm_point = min(avg_sz, limit)

    // Key FastCDC optimization: skip scanning bytes [0 .. min_sz - 1]! (DP-12)
    i = min_sz
    fp: u64 = 0

    // Phase 1: Stricter mask MaskS in [min_sz .. norm_point) prevents tiny chunks
    WHILE i < norm_point:
        fp = (fp << 1) + GEAR[buf[start + i]]    // unsigned 64-bit wrapping arithmetic!
        IF (fp & MASK_S) == 0:
            RETURN start + i + 1
        i += 1

    // Phase 2: Looser mask MaskL in [norm_point .. limit) avoids hitting max_sz prematurely
    WHILE i < limit:
        fp = (fp << 1) + GEAR[buf[start + i]]
        IF (fp & MASK_L) == 0:
            RETURN start + i + 1
        i += 1

    RETURN start + limit
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `chunk_bounds_and_determinism` | Chunks deterministic 256 KB binary file; every non-final chunk satisfies `min_size <= len <= max_size`, sum of lengths equals file size, repeated runs identical | `CanonicalJSON` |
| `conformance` | `shift_invariant_insert_delete_append_swap` | 4 binary edit scenarios on 512 KB pseudo-random payload: (a) insert 1 byte at offset 100 (`reuse_ratio >= 0.90`), (b) delete 37 bytes in middle (`>= 0.90`), (c) append 8 KB at tail (`>= 0.95`), (d) swap two 128 KB blocks (`>= 0.85`); `apply` matches `new` SHA-256 bit-for-bit in all 4 | `AllOf` (`CanonicalJSON` + `CustomFunc` SHA-256 & reuse ratio) |
| `conformance` | `in_place_apply_atomic` | Runs `apply --old target --delta d --out target` verifying bit-exact reconstruction | `CustomFunc` |
| `adversarial` | `corrupt_delta_no_clobber` | Flips 1 byte in `<DELTA_CBOR>` (both payload & copy offset) and runs `apply --out target` → exits `1`, non-empty `stderr`, existing `target` untouched | `AllOf` (`ExitCode(1)` + `NonEmptyStderr` + `CustomFunc`) |
| `adversarial` | `invalid_bounds_and_cli_errors` | `min > avg`, `avg > max`, non-power-of-2 `avg`, missing flags → exit `2` | `ExitAndNonEmptyStderr` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_4mb_single_byte_insert_sync` | `N=400 KB` vs `10N=4 MB` pseudo-random binary files with **1 byte inserted at offset 100** → `delta` + `apply` | `reuse_ratio >= 0.90`, `delta_bytes < 0.15 * new_size`, exact `apply` SHA-256, `ScalingRatio <= 25.0`, `PeakRSS <= M_base + 32 MiB`, timeout `30s` | `DP-05`, `DP-06`, `DP-12` |

---

## 6. Stdlib Reuse Contract (`cdcx`)

Export from `cdcx` for `#50–#100`:
- `ChunkStream(r io.Reader, opts CDCConfig, onChunk func(ChunkMeta, []byte) error) error` — constant-memory streaming FastCDC chunker.
- `BuildDelta(oldPath, newPath, deltaPath string, opts CDCConfig) (DeltaStats, error)` & `ApplyDelta(oldPath, deltaPath, outPath string) (ApplyResult, error)`.
