# Challenge #53: HTTP/1.1 Client with Connection Pooling & Streaming (`http1-client`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#53` / `http1-client` |
| **Stage** | Stage 6 — Networking, Wire Protocols & Secure Channels (`#51–#60`) |
| **Host Primitive Tier** | `L1+L4` (`L1` streaming file read/write; `L4` TCP client sockets, `connect`/read/write timeouts) |
| **Harness Mode** | `net-protocol` |
| **Primary Breakthrough** | **Origin-keyed `(scheme, host, port)` Keep-Alive TCP connection pool** with **stale idle `FIN` detection & idempotent retry**, RFC 6265 Cookie Jar with domain/path isolation, redirect-chain loop detection, and **constant-memory streaming transfer + Gzip decompression + SHA-256 verification** (`<= M_base + 24 MiB` on a 50 MB stream!) |
| **Design Pressures** | `DP-06` (50 MiB chunked response streamed to disk + SHA-256 within `M_base + 24 MiB` kills full-body buffering!), `DP-07` (300 sequential requests under `ulimit -n 64` requires pooling & zero FD leaks!), `DP-08` (Server sending `FIN` on an idle pooled socket requires transparent reconnect + retry for idempotent methods) |
| **Contributes Stdlib** | `httpclientx` — Pooled streaming HTTP/1.1 client, RFC 6265 cookie jar, and redirect resolver (reused by `#56`, `#60`, `#61`, `#96`, `#97`, `#99`, `#100`) |
| **Reuses Stdlib** | `#07` (`pathurl`), `#11` (`jsonx`), `#12` (`clispec`), `#23` (`cryptox`), `#27` (`deflatex`), `#51` (`dnsx`), `#52` (`http1x`) |

---

## 1. Objective & Real-World Utility

Build `http1-client`, a `curl`-like HTTP/1.1 client CLI and reusable client library (`httpclientx`). `http1-client` executes single or batch HTTP requests reusing persistent Keep-Alive connections keyed by `(scheme, host, port)`, transparently recovers when an idle pooled socket receives an unexpected server `FIN`, follows redirects (`301`/`302`/`303`/`307`/`308`) with loop/hop limits, enforces RFC 6265 domain/path cookie isolation, streams multi-megabyte chunked/compressed payloads directly to disk in constant memory, and optionally resolves hostnames via `#51 dnsx`.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L1+L4`)**: `argv`, `stdin`/`stdout`/`stderr`, regular file streaming (`L1`), `L4` raw TCP client sockets with deadlines.
- **Honor-System Guideline**: Implement the Keep-Alive connection pool, stale-`FIN` retry logic, redirect state machine, RFC 6265 cookie matching, and streaming chunked/Gzip reader yourself in `httpclientx` atop `#52 http1x`; do not call `net/http.Client`, `urllib`, `requests`, `aiohttp`, or `libcurl`.

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
http1-client request [--method <M>] [--header <K:V>] [--body <FILE|->] [--out <FILE>] [--max-redirects <N>] [--timeout-ms <T>] [--dns-server <HOST:PORT>] <URL>
http1-client batch   --requests <BATCH_JSON> [--max-redirects <N>] [--timeout-ms <T>] [--dns-server <HOST:PORT>]
```
Invalid flags, unsupported URL scheme (only `http://` required here), or negative `--max-redirects`/`--timeout-ms` → diagnostic to `stderr`, exit `2`.

### Protocol & Pooling Semantics
1. **Connection Pooling & Stale-`FIN` Retry**:
   - Maintain a pool keyed by `(scheme, host_lower, port)`. Return idle Keep-Alive connections to the pool ONLY after draining the entire response body cleanly and confirming neither request nor response carried `Connection: close`.
   - When reusing a pooled connection, if reading the response status/header hits immediate EOF (`FIN`) or write-side broken pipe **before any response bytes are received** AND the HTTP method is idempotent (`GET`, `HEAD`, `PUT`, `DELETE`, `OPTIONS`), discard the dead socket, dial a fresh connection, and retry once transparently. (Non-idempotent `POST` MUST NOT blindly retry on partial network uncertainty unless connection failed before sending; standardize: retry stale pooled connection if EOF occurs on first read before response status line).
2. **Redirects (`--max-redirects`, default `10`)**:
   - `301`/`302`/`303`: switch `POST` → `GET` (drop body) per RFC 9110 (`303` always `GET`; `301`/`302` switch `POST` to `GET`).
   - `307`/`308`: preserve original method and body.
   - Exceeding `--max-redirects` (e.g., 10-hop redirect loop) → diagnostic `ERR too_many_redirects\n` to `stderr`, exit **`1`**.
3. **RFC 6265 Cookie Jar (`batch` & across redirects)**:
   - Store `Set-Cookie` cookies per session; send matching `Cookie` headers ONLY when domain matches (exact or `.domain` suffix) AND request path matches cookie `Path` prefix (`/app` matches `/app` and `/app/x`, NOT `/apple`!) AND not `Expired`/`Max-Age <= 0`.
4. **Streaming Body & Gzip (`DP-06`)**:
   - Send `Accept-Encoding: gzip` by default; if response carries `Content-Encoding: gzip`, decompress stream incrementally through `#27 deflatex` into `--out <FILE>` (or streaming SHA-256 hash for `batch`) in constant `64 KiB` buffers—never buffering the whole response in RAM!
5. **Batch Mode (`--requests <BATCH_JSON>`)**:
   - `<BATCH_JSON>`: JSON array `[{"url":"http://...","method":"GET","out":"optional_path"}, ...]`.
   - Executes all requests sequentially sharing the same connection pool and cookie jar!
   - Emits Canonical JSON array to `stdout`, exit `0`:
     `[{"status":200,"headers":{"content-type":"..."},"body_len":N,"body_sha256":"<64-hex>"}, ...]`
- Single `request` mode: if `--out <FILE>` is set, writes decoded body bytes to `<FILE>` and emits Canonical JSON metadata `{"status":200,"body_len":N,"body_sha256":"<64-hex>"}` to `stdout`; if `--out` is omitted, emits raw decoded body bytes to `stdout` (exit `0` on valid HTTP response, `1` on network/redirect/protocol failure).

### Exit Codes
- `0`: HTTP exchange(s) completed cleanly.
- `1`: Connection error, timeout, malformed HTTP response, redirect loop, or file I/O error.
- `2`: Invalid CLI subcommand, URL, or flags.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### Pooled Client with Stale-FIN Retry & Constant-Memory Streaming
```text
FUNCTION exec_one_hop(pool: &ConnPool, jar: &CookieJar, req: HttpReq, out_sink: Writer) -> Result<HttpRespMeta, Error>:
    key = (req.scheme, lower(req.host), req.port)
    attach_matching_cookies(jar, &req)
    req.set_header("Accept-Encoding", "gzip")
    req.set_header("Connection", "keep-alive")

    FOR attempt = 0 TO 1:
        conn, from_pool = pool.acquire_or_dial(key, req.timeout_ms)
        write_err = write_http_request(conn, req)
        IF write_err != NONE:
            close(conn)
            IF from_pool AND attempt == 0 AND is_idempotent(req.method): CONTINUE
            RETURN Err("write_failed")

        resp_head, head_err = read_response_head(conn, req.timeout_ms)
        IF head_err != NONE:
            close(conn)
            // Stale idle FIN from server on pooled socket -> transparent retry! (DP-08)
            IF from_pool AND attempt == 0 AND head_err.is_eof AND is_idempotent(req.method):
                CONTINUE
            RETURN Err("read_head_failed")

        // Stream body incrementally through optional Gzip decoder directly to out_sink + SHA-256! (DP-06)
        hasher = sha256_init()
        body_len, stream_err = stream_body_to_sink_and_hash(conn, resp_head, out_sink, hasher)
        IF stream_err != NONE:
            close(conn)
            RETURN Err("body_stream_error")

        store_set_cookies(jar, req, resp_head)
        IF resp_head.wants_keep_alive():
            pool.release(key, conn)
        ELSE:
            close(conn)
        RETURN Ok(HttpRespMeta{status: resp_head.status, body_len: body_len, sha256: hasher.hex(), headers: resp_head.headers})
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `pool_reuse_100_requests_max_4_conns` | `batch` runs 100 requests to same `127.0.0.1:<port>` mock server; mock audits `accept_count <= 4` (actual `1`) and exact SHA-256 responses | `AllOf` (`CanonicalJSON` + `CustomFunc` accept audit) |
| `conformance` | `stale_fin_retry_and_redirects` | Mock closes idle pooled socket with `FIN` before 2nd `GET` (verifies transparent reconnect succeeds); verifies `301`/`302`/`303`/`307`/`308` method & body rules | `CanonicalJSON` |
| `conformance` | `rfc6265_cookie_domain_path_isolation` | Verifies cookies set on `/app` are sent to `/app/sub` and NOT sent to `/apple` or different domain/port, and `Max-Age=0` deletes cookie | `CanonicalJSON` |
| `adversarial` | `redirect_loop_and_malformed_server` | 10-hop redirect cycle → exit `1` (`stderr` non-empty); truncated chunked body / invalid status line → exit `1` | `ExitAndNonEmptyStderr` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_50mb_chunked_gzip_stream` | Streams `N=5 MB` vs `10N=50 MB` chunked (and gzip-compressed) response to disk/SHA-256 | Exact output SHA-256, `ScalingRatio <= 25.0`, `PeakRSS <= M_base + 24 MiB`, timeout `45s` | `DP-06`, `DP-08` (kills full-body RAM buffering!) |
| `stress_300_requests_low_fd` | `batch` of 300 sequential requests under `ulimit -n 64` (across 5 distinct mock ports) | 100% valid responses, zero `EMFILE` errors, `PeakRSS <= M_base + 24 MiB`, timeout `30s` | `DP-07` |

---

## 6. Stdlib Reuse Contract (`httpclientx`)

Export from `httpclientx` for `#56–#100`:
- `Client` (`NewClient`, `Do(req) (Response, error)`, `CloseIdleConnections`) with origin-keyed Keep-Alive pooling, stale-FIN retry, redirect tracking, cookie jar, and streaming body reader (`reused by #56, #60, #61, #96, #97, #99, #100`).
