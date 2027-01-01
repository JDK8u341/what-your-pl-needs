# Challenge #52: RFC 9112 HTTP/1.1 Server & Streaming Router (`http1-server`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#52` / `http1-server` |
| **Stage** | Stage 6 — Networking, Wire Protocols & Secure Channels (`#51–#60`) |
| **Host Primitive Tier** | `L4+L5` (`L4` TCP server socket, `TCP_NODELAY`, read/write timeouts; `L5` multi-client concurrency / non-blocking `poll` — first unlock of `L5`!) |
| **Harness Mode** | `net-protocol` |
| **Primary Breakthrough** | **Incremental TCP byte-stream HTTP/1.1 state machine (RFC 9110 / RFC 9112)** supporting `Keep-Alive` connection reuse, **HTTP request-smuggling rejection** (`CL` + `TE` or conflicting `CL` → `400` + close), `Transfer-Encoding: chunked` request/response bodies with trailers, `Range` byte-range (`206`), `ETag`/`If-None-Match` (`304`), Gzip content negotiation (`#27`), and path-traversal sandboxing (`#07`) |
| **Design Pressures** | `DP-07` (32+ concurrent clients, Slowloris header-size/timeout protection, zero FD leaks on abrupt disconnect), `DP-08` (1-byte drip request headers + 3 pipelined requests coalesced in a single `write()`), `DP-09` (Concurrent client fairness without head-of-line blocking across clients) |
| **Contributes Stdlib** | `http1x` — RFC 9112 incremental HTTP/1.1 parser/serializer, static/streaming router, and concurrent server (reused by `#53`, `#55`, `#56`, `#58`, `#63`, `#79`, `#99`, `#100`) |
| **Reuses Stdlib** | `#07` (`pathurl`), `#12` (`clispec`), `#20` (`logx`), `#23` (`cryptox`), `#27` (`deflatex`) |

---

## 1. Objective & Real-World Utility

Build `http1-server`, a standalone RFC 9110/9112 compliant HTTP/1.1 server and reusable protocol library (`http1x`). Serving static files from `--root <DIR>` plus built-in dynamic endpoints (`/health`, `/echo`, `/stream`), `http1-server` cleanly handles fragmented 1-byte TCP reads, HTTP pipelining, persistent `Keep-Alive` connections, chunked encoding with trailers, byte `Range` requests, strong SHA-256 `ETag` conditional `304`, Gzip encoding, and strict anti-smuggling validation. `http1x` becomes the core HTTP foundation for `#53`, `#55`, `#56`, `#63`, `#79`, `#99`, and `#100`.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L4+L5`)**: `argv`, `stdin`/`stdout`/`stderr`, regular file read (`L1`), `L4` TCP server socket (`listen`/`accept`/`read`/`write`/deadlines), `L5` multi-connection concurrency (event loop, threads, or lightweight tasks/goroutines).
- **Honor-System Guideline**: Implement the RFC 9112 incremental request parser, smuggling guards, chunked codec, range parser, ETag/304 handler, and Gzip content negotiation (`#27`) yourself in `http1x`; do not import `net/http`, `http.server`, `hyper`, or `aiohttp`.

---

## 3. Exact CLI & Wire Contract

### Invocation & Lifecycle
```text
http1-server --listen <HOST:PORT> --root <STATIC_DIR> [--read-timeout-ms <T>] [--max-header-bytes <N>]
```
- **Readiness Line**: Bind listener first (supporting `--listen 127.0.0.1:0`), then immediately write **`READY 127.0.0.1:<port>\n`** to `stdout` and flush. All operational logs go strictly to `stderr`.
- **Cross-Platform Graceful Shutdown**: Upon **stdin EOF** OR **`SIGTERM`/`SIGINT`**, stop accepting new connections, finish/drain in-flight requests within a short grace window, close all sockets, and exit **`0`**.
- Invalid flags or missing/nonexistent `--root` → exit `2` / `1` with `stderr` diagnostic.

### Routes & HTTP/1.1 Semantics (RFC 9110 / RFC 9112)
1. **Built-in Endpoints**:
   - `GET /health`: `200 OK`, `Content-Type: application/json`, body `{"ok":true}`.
   - `POST /echo`: reads full request body (supporting `Content-Length` OR `Transfer-Encoding: chunked` with optional trailers) and echoes exact body bytes back with `200 OK`.
   - `GET /static/<path>` (and `GET /<path>` fallback into `--root`): serves regular files from `--root` safely sandboxed via `#07 pathurl` (any `..` escape, `%2e%2e`, NUL byte, or symlink escaping `--root` → `403` or `404`; never access outside `--root`!).
     - Strong `ETag`: `"<first-16-hex-of-sha256>"` (`#23`). If `If-None-Match` matches → `304 Not Modified` (empty body).
     - `Range: bytes=<start>-<end>` (and `bytes=<start>-` / `bytes=-<suffix>`): returns `206 Partial Content` with exact `Content-Range: bytes <s >-<e>/<total>` and slice bytes; unsatisfiable range → `416 Range Not Satisfiable` with `Content-Range: bytes */<total>`.
     - `Accept-Encoding: gzip` (when not `206` partial? Or on `200 OK` when requested): compresses body using `#27 deflatex` Gzip and sets `Content-Encoding: gzip` + `Vary: Accept-Encoding`.
2. **Mandatory Request-Smuggling & Protocol Guards (RFC 9112 §6.3)**:
   - Request carrying **both `Transfer-Encoding` and `Content-Length`** → respond `400 Bad Request` (`Connection: close`) and close TCP connection immediately!
   - Multiple `Content-Length` headers with differing values, negative/non-numeric `Content-Length`, invalid HTTP method/version, missing `Host` header on HTTP/1.1, unsupported `Transfer-Encoding`, or headers exceeding `--max-header-bytes` (default `64 KiB`) → respond `400 Bad Request` and close connection!
   - Request header read timeout (`--read-timeout-ms`, default `5000` ms) → `408 Request Timeout` (or close) preventing Slowloris hangs.
3. **Persistence & Pipelining**:
   - HTTP/1.1 defaults to `Connection: keep-alive` unless `Connection: close` is sent (HTTP/1.0 defaults to close unless `Connection: keep-alive`).
   - Support pipelined requests arriving coalesced in a single TCP segment, responding strictly in request arrival order on that connection.

### Exit Codes
- `0`: Graceful shutdown via `stdin` EOF or `SIGTERM`/`SIGINT`.
- `1`: Failed to bind `--listen` address or unreadable `--root`.
- `2`: Invalid CLI flags.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### Incremental Drip-Safe RFC 9112 Connection Loop & Smuggling Guard
```text
FUNCTION handle_connection(conn, router, opts):
    buf = ByteBuffer.new()
    LOOP:
        // Phase 1: Incrementally read headers up to "\r\n\r\n" (or "\n\n" rejected/strict CRLF)
        // Must tolerate 1-byte TCP drips without losing leftover pipelined bytes in `buf`!
        head_bytes, eof = read_until_crlfcrlf(conn, &buf, opts.max_header_bytes, opts.read_timeout_ms)
        IF eof AND len(buf) == 0: BREAK          // clean idle close
        IF eof OR head_bytes.timed_out:
            IF head_bytes.too_large: write_400_and_close(conn)
            BREAK

        req, err = parse_request_head(head_bytes)
        IF err != NONE:
            write_status_close(conn, 400, "Bad Request"); BREAK

        // DP-08 / RFC 9112 §6.3 Smuggling Checks:
        has_te = req.has_header("transfer-encoding")
        cl_vals = req.all_headers("content-length")
        IF has_te AND len(cl_vals) > 0:
            write_status_close(conn, 400, "Smuggling CL+TE"); BREAK
        IF len(cl_vals) > 1 AND NOT all_equal_uint(cl_vals):
            write_status_close(conn, 400, "Conflicting CL"); BREAK

        // Phase 2: Read request body (chunked vs fixed Content-Length vs 0)
        body, body_err = read_body_incremental(conn, &buf, req)
        IF body_err != NONE:
            write_status_close(conn, 400, "Malformed Body"); BREAK

        // Phase 3: Dispatch route and serialize HTTP/1.1 response
        resp = router.serve(req, body)
        keep_alive = should_keep_alive(req) AND NOT resp.force_close
        resp.set_header("Connection", keep_alive ? "keep-alive" : "close")
        write_response(conn, resp)
        IF NOT keep_alive: BREAK
    close(conn)
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `ready_health_static_and_stdin_eof` | Launches with `--listen 127.0.0.1:0`, parses `READY 127.0.0.1:<port>`, fetches `/health` and static file, then closes `stdin` expecting clean exit `0` | `CustomFunc` |
| `conformance` | `chunked_range_etag_and_gzip` | Chunked `POST /echo` (with trailers), `GET` with `Range: bytes=1024-4095` (`206`), `If-None-Match` (`304`), and `Accept-Encoding: gzip` decoded & verified byte-for-byte via `#27 deflatex` | `CustomFunc` |
| `conformance` | `keepalive_50_and_pipelined_3` | Reuses single TCP connection for 50 sequential requests AND sends 3 pipelined requests in a single `write()` verifying ordered responses | `CustomFunc` |
| `adversarial` | `one_byte_drip_and_6_smuggling_vectors` | Sends a valid request **1 byte per write**, then tests 6 malformed/smuggling requests (`CL+TE`, conflicting `CL`, negative `CL`, missing `Host`, invalid version, oversized headers) asserting `400` + connection closed | `CustomFunc` |
| `adversarial` | `path_traversal_and_slowloris_timeout` | `/static/../../etc/passwd` & `%2e%2e` rejected (`403`/`404`), Slowloris partial header connection closed after `--read-timeout-ms` without blocking other clients | `CustomFunc` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_32_concurrent_clients_requests` | `N=4` vs `10N=32` concurrent clients each running 25 Keep-Alive static/echo requests (plus 1 Slowloris stalled client) | 100% valid responses, Slowloris does not stall healthy clients, `ScalingRatio <= 25.0`, `PeakRSS <= M_base + 40 MiB`, timeout `30s` | `DP-07`, `DP-08`, `DP-09` |

---

## 6. Stdlib Reuse Contract (`http1x`)

Export from `http1x` for `#53–#100`:
- `ParseRequestHead`, `ParseResponseHead`, `ReadChunkedBody`, `WriteChunkedBody` (`reused by #53, #55, #56, #58, #63, #79, #99, #100`).
- `Server` (`ListenAndServe`, `Handler`, `Request`, `Response`) (`reused by #55, #56, #63, #79, #99, #100`).
