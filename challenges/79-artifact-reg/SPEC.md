# Challenge #79: Content-Addressed Artifact Registry & Blob/Manifest Server (`artifact-reg`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#79` / `artifact-reg` |
| **Stage** | Stage 8 — Storage Engines, Search & Data Systems (`#71–#80`) |
| **Host Primitive Tier** | `L1+L3+L4+L5` (atomic `rename`, `fsync`, TCP HTTP/1.1 server, concurrent uploads & online mark-and-sweep GC) |
| **Harness Mode** | `net-protocol` (`fs-sandbox`) |
| **Primary Breakthrough** | OCI-style **Content-Addressed Artifact Registry** (`regx`) supporting **resumable chunked uploads** (`POST` -> `PATCH Content-Range` -> `PUT?digest=sha256:...`), **HMAC-verified immutable manifests** & atomic tag swaps, `ETag`/`If-None-Match` conditional caching (`304`), and **concurrent-safe online Mark-and-Sweep GC** with upload-lease grace windows |
| **Design Pressures** | `DP-07` (Failed/aborted/digest-mismatched upload staging files cleaned up with zero FD/disk leaks), `DP-09` (Online GC running concurrently with multi-chunk `PATCH` uploads and newly finished unreferenced blobs protected by upload-lease grace window!), `DP-11` (Atomic `temp + fsync + rename` manifest & tag updates ensuring concurrent readers never see half-written manifests; restart persistence) |
| **Contributes Stdlib** | `regx` — Resumable chunked CAS upload state machine, HMAC manifest store, and lease-aware online mark-and-sweep GC |
| **Reuses Stdlib** | `#11` (`jsonx`), `#23` (`cryptox`), `#25` (`tarx`), `#27` (`deflatex`), `#47` (`walx`), `#52` (`http1x`), `#78` (`gitx`) |

---

## 1. Objective & Real-World Utility

Build `artifact-reg`, a local OCI/Cargo-style content-addressed artifact registry (`regx`) over `#52 http1x`. Clients upload large multi-megabyte artifacts via resumable `POST` / `PATCH Content-Range` / `PUT` sessions, publish JSON manifests (referencing blob digests and optionally signed with HMAC-SHA256 `#23 cryptox`) under mutable tags, fetch blobs/manifests with `ETag`/`304 Not Modified`, and trigger online Mark-and-Sweep GC without racing active uploads.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L1+L3+L4+L5`)**: Regular file I/O & atomic `rename` (`L1`), `fsync` (`L3`), raw TCP sockets via `#52 http1x` (`L4`), concurrent request serving & online GC scheduling (`L5`).
- **Honor-System Guideline**: Implement the resumable upload session manager, SHA-256 content-addressed blob store, HMAC manifest verifier, conditional HTTP caching, and lease-protected online Mark-and-Sweep GC yourself in `regx`; do not call external Docker/OCI registry libraries.

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
artifact-reg --listen 127.0.0.1:0 --data-dir <DIR> [--hmac-secret <HEX>] [--upload-grace-ms 30000] [--clock-mode real|virtual]
```
- Invalid flags or missing `--listen` / `--data-dir` -> `stderr`, exit `2`.
- Binds TCP listener and immediately flushes `READY 127.0.0.1:<port>\n` to `stdout`.
- **Graceful Shutdown Contract**: On **`stdin` EOF**, `SIGTERM`, or `SIGINT`, drains active HTTP requests, `fsync`s metadata/WAL, closes FDs, and exits `0`.

### HTTP/1.1 Registry Wire Protocol (`#52 http1x`)
1. **Resumable Chunked Blob Upload**:
   - `POST /v2/blobs/uploads`: Opens upload session `<uuid>`, creates staging file in `uploads/`, records lease `expires_at = now + upload_grace_ms`. Returns `202 Accepted` with `Location: /v2/blobs/uploads/<uuid>` and `Range: 0-0`.
   - `PATCH /v2/blobs/uploads/<uuid>` with `Content-Range: <start>-<end>` (inclusive byte range, e.g. `0-1048575` for 1 MiB):
     - Validates `start == current_offset` and `end >= start` and `end - start + 1 == len(body)`; mismatches return `416 Range Not Satisfiable`.
     - Appends chunk, updates running SHA-256 state + lease expiry, returns `202 Accepted` with `Range: 0-<end>`.
   - `PUT /v2/blobs/uploads/<uuid>?digest=sha256:<hex>` (optional trailing chunk in body):
     - Computes final SHA-256 (`#23 cryptox`). If mismatch -> **deletes staging file**, removes session, returns `400 Bad Request` (or `409 Conflict`).
     - If match -> `fsync`s staging file, atomically renames to `blobs/sha256/<hex>`, records a **post-commit grace lease** (`now + upload_grace_ms`) so online GC won't sweep the freshly uploaded blob before its manifest arrives! Returns `201 Created` with `Docker-Content-Digest: sha256:<hex>`.
2. **Blob Fetch & Caching**:
   - `GET /v2/blobs/sha256:<hex>` & `HEAD /v2/blobs/sha256:<hex>`:
     - Sets `ETag: "sha256:<hex>"`. If `If-None-Match` matches `"sha256:<hex>"` -> returns `304 Not Modified` (empty body).
     - Else streams blob bytes (`200 OK`, bounded RAM!).
3. **Immutable Manifests & Atomic Tag Switching**:
   - `PUT /v2/manifests/<name>/<tag>`:
     - Body JSON: `{"schemaVersion": 1, "layers": [{"digest": "sha256:...", "size": ...}, ...]}`.
     - If `--hmac-secret` configured, requires valid `X-Signature-HMAC: sha256=<hex>` over raw manifest bytes (`401`/`403` on missing/invalid signature via constant-time compare `#23 cryptox`).
     - Verifies every referenced layer blob exists in `blobs/` (`400` if missing).
     - Stores manifest under `blobs/sha256/<manifest_hex>` and atomically updates `tags/<name>/<tag>` (`temp + fsync + rename`), returning `201 Created` with `Docker-Content-Digest: sha256:<manifest_hex>`.
   - `GET /v2/manifests/<name>/<ref>` (`ref` = `<tag>` or `sha256:<hex>`): supports `ETag` / `If-None-Match` -> `304 Not Modified` or `200 OK` manifest JSON.
4. **Online Mark-and-Sweep GC & Virtual Clock**:
   - `POST /v2/_gc`: Runs concurrent-safe Mark-and-Sweep; returns `200 OK {"kept_blobs": <int>, "deleted_blobs": <int>, "reclaimed_bytes": <int64>}`.
   - `POST /_clock/advance` (`{"ms": <int64>}` when `--clock-mode virtual`): advances virtual clock for deterministic upload-lease expiration tests.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

```text
// Concurrent-Safe Online Mark-and-Sweep GC with Upload & Post-Commit Lease Grace
FUNCTION run_online_gc(reg) -> GCStats:
    now = reg.clock.now_ms()
    // 1. Snapshot GC Roots atomically under metadata lock (fast pointer snapshot, no I/O stall!)
    roots = Set<Digest>()
    FOR (name, tag, manifest_digest) IN list_all_tags(reg):
        roots.add(manifest_digest)
        manifest = read_manifest(reg, manifest_digest)
        FOR layer IN manifest.layers:
            roots.add(layer.digest)

    // Protect blobs committed recently within upload_grace_ms (waiting for their PUT manifest!)
    // AND protect active unexpired upload sessions!
    FOR (digest, grace_until) IN reg.recent_blob_leases:
        IF grace_until > now:
            roots.add(digest)
    clean_expired_upload_sessions(reg, now)

    // 2. Sweep only blobs NOT in roots (re-checking lease table right before unlink!)
    deleted = 0; reclaimed = 0
    FOR blob_digest IN list_blob_files(reg):
        IF blob_digest IN roots: CONTINUE
        IF reg.is_protected_or_tagged(blob_digest, reg.clock.now_ms()): CONTINUE
        sz = file_size(blob_path(reg, blob_digest))
        unlink(blob_path(reg, blob_digest))
        deleted += 1; reclaimed += sz
    RETURN {kept: len(roots), deleted: deleted, reclaimed_bytes: reclaimed}
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `chunked_upload_manifest_etag` | 3-chunk `POST` -> `PATCH` -> `PUT?digest=` upload, `PUT /v2/manifests/app/v1` (with HMAC), `GET` blob + manifest, `If-None-Match` returns `304 Not Modified` | `CustomFunc` |
| `conformance` | `resumable_patch_and_gc_grace_race` | Upload 5 chunks with `PATCH`, overwrite tag `v1` -> `v2` making `v1`'s orphan blob unreachable, upload a **new un-manifested blob B** inside grace window and run `POST /v2/_gc` concurrently -> **B survives** (grace lease!), old `v1` orphan blob is **reclaimed**, `v2` intact; after advancing virtual clock past grace, GC reclaims orphaned B | `CustomFunc` |
| `conformance` | `restart_persistence_and_atomic_tag` | Restart registry on same `--data-dir`; verify all published manifests & blobs serve identical SHA-256 bytes | `CustomFunc` |
| `adversarial` | `digest_mismatch_bad_range_and_hmac` | Tampered 1-byte `PUT?digest=` -> `400`/`409` AND staging file deleted (0 leaked temp files!); out-of-order `PATCH Content-Range` -> `416`; invalid `X-Signature-HMAC` -> `401`/`403`; `stdin` EOF exits `0` | `CustomFunc` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_10mb_chunked_concurrent_gc` | Concurrent 5-chunk `PATCH` uploads (`N = 1 MiB` vs `10 MiB` total streamed blobs), rapid atomic tag flips, and concurrent `POST /v2/_gc` sweeps | Exact SHA-256 on all published artifacts, 0 staging leaks, `PeakRSS <= M_base + 48 MiB`, `ScalingRatio <= 25.0`, timeout `60s` | `DP-07`, `DP-09`, `DP-11` |

---

## 6. Stdlib Reuse Contract (`regx`)

Export from `regx` for `#80–#100`:
- `Registry`, `BlobStore`, `UploadManager`, `GCReport`
- Directly reused by `#96 pubgrub-pkg` & `#97 hermetic-build` artifact caching/fetching.
