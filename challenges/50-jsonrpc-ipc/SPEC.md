# Challenge #50: `Content-Length` Framed JSON-RPC 2.0 Local IPC Bridge (`jsonrpc-ipc`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#50` / `jsonrpc-ipc` |
| **Stage** | Stage 5 — OS Automation, Processes, WAL & Local IPC (`#41–#50`, Stage 5 Capstone → **`Progress = 50`**) |
| **Host Primitive Tier** | `L3` (unbuffered/flushed bidirectional `stdin`/`stdout` byte-stream pipes, `stderr` logging, WAL `fsync` via `#47`) |
| **Harness Mode** | `cli-stdio` + `fs-sandbox` |
| **Primary Breakthrough** | Transport-agnostic **`Content-Length: <N>\r\n\r\n<UTF-8 JSON>` byte-stream framer** (identical to LSP/MCP/DAP wire framing) surviving **1-byte drip writes** and **multi-frame coalesced writes**, full **JSON-RPC 2.0** request/notification/batch/error-code state machine, and stateful persistence backed by `#47 walx` with graceful **stdin-EOF half-close drain** |
| **Design Pressures** | `DP-07` (Flushing & releasing WAL `LOCK` cleanly on graceful shutdown), `DP-08` (1-byte drip framing across header & multi-byte UTF-8 JSON body + 10 coalesced frames in one write + immediate stdin EOF half-close), `DP-15` (Stage 5 capstone integrating `#01`, `#11`, `#12`, `#20`, `#45`, `#47` and bridging directly to Stage 6 & `#95` LSP) |
| **Contributes Stdlib** | `jsonrpcx` — Transport-agnostic `Content-Length` byte-stream framer and JSON-RPC 2.0 dispatcher/client (reused by `#65`, `#95`) |
| **Reuses Stdlib** | `#01` (`coreio`), `#11` (`jsonx`), `#12` (`clispec`), `#20` (`logx`), `#45` (`procx`), `#47` (`walx`) |

---

## 1. Objective & Real-World Utility

Build `jsonrpc-ipc`, the **Stage 5 Capstone (`Progress = 50`)** delivering a reusable framed JSON-RPC 2.0 protocol library (`jsonrpcx`) and stateful local IPC daemon (`serve`) + driver (`call`). Using the exact `Content-Length: <N>\r\n\r\n<payload>` wire framing shared by **LSP, MCP, and DAP**, `jsonrpc-ipc serve` exposes `#47 wal-kv` over bidirectional `stdin`/`stdout` pipes (`kv.put`, `kv.get`, `kv.del`, `kv.compact`, `rpc.echo`, `rpc.shutdown`), handling single requests, silent notifications, batch arrays, and all 5 standard JSON-RPC 2.0 error codes (`-32700` to `-32603`) without leaking any diagnostic bytes onto `stdout`.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L3`)**: `argv`, `stdin`/`stdout`/`stderr` raw byte streams, `L3` WAL persistence (`#47 walx`) and optional test subprocess driving (`#45 procx`). (Note: Stage 5 remains strictly pre-`L4`—no TCP/UDP sockets required.)
- **Honor-System Guideline**: Implement the `Content-Length` incremental header/body framer, JSON-RPC 2.0 validator/dispatcher, and `walx` method handlers yourself in `jsonrpcx`; do not import external JSON-RPC or LSP libraries.

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
jsonrpc-ipc serve --db <DB_DIR> [--max-frame-bytes <N>]
jsonrpc-ipc call  --cmd <SERVER_CMD...>   (optional helper mode piping requests from stdin/args)
```
Invalid flags or missing `--db` → diagnostic to `stderr`, exit `2`.

### Wire Framing Contract (LSP / DAP / MCP Standard)
- **Header**: One or more ASCII header lines terminated by `\r\n`, ending with an empty line `\r\n`:
  - `Content-Length: <N>\r\n` (case-insensitive header name; `<N>` is non-negative base-10 **exact UTF-8 byte count** of the JSON body, NOT character/rune count!).
  - Optional `Content-Type: ...` header allowed and ignored.
  - Missing `Content-Length`, non-numeric `<N>`, or `<N> > max-frame-bytes` (default `16 MiB`) → write JSON-RPC `-32700` (or `-32600`) error response (or diagnostic to `stderr` + exit `1` on unrecoverable framing desync).
- **Body**: Exactly `<N>` raw bytes, flushed cleanly on every emitted response frame (`Content-Length: <M>\r\n\r\n<JSON>`). **Zero non-frame bytes** may ever be written to `stdout` (all logs go strictly to `stderr`).

### JSON-RPC 2.0 Semantics
- **Request**: `{"jsonrpc": "2.0", "method": "<name>", "params": <obj|arr|omitted>, "id": <str|num|null>}` (note: if `"id"` key is omitted, it is a **Notification** and MUST produce **zero response bytes**—even on method/param error except `-32700` Parse Error or `-32600` Invalid Request without `id` where `"id": null` is returned per spec!).
- **Error Codes**:
  - `-32700`: Parse error (invalid JSON).
  - `-32600`: Invalid Request (not an object/non-empty array, wrong `"jsonrpc"` version != `"2.0"`, missing/non-string `"method"`, invalid `"params"` type, or empty batch `[]`).
  - `-32601`: Method not found.
  - `-32602`: Invalid params (missing/wrong-typed required param).
  - `-32603`: Internal error.
- **Batch Requests**: JSON array `[req1, req2, ...]`:
  - Empty batch `[]` → single error response `{"jsonrpc":"2.0","error":{"code":-32600,"message":"..."},"id":null}`.
  - Non-empty batch → evaluate each element (notifications produce no element in output array; invalid elements produce error objects with `"id": null`). If ALL elements are valid notifications, emit **nothing**; otherwise emit a single framed JSON array containing all non-notification responses.
- **Exposed RPC Methods** (accepting either named object params or positional array params):
  - `rpc.echo`: returns `params` verbatim (or `{"echo": params}`? Standard: return `params` directly if provided, or `null`).
  - `kv.put` (`{"key": "<str>", "value": "<str>"}` or `[key, value]`): writes to `#47 walx` and returns `{"ok": true}`.
  - `kv.get` (`{"key": "<str>"}` or `[key]`): returns `{"found": true, "value": "<str>"}` or `{"found": false, "value": null}`.
  - `kv.del` (`{"key": "<str>"}` or `[key]`): deletes from `#47 walx` and returns `{"ok": true}`.
  - `kv.compact` (`{}` or `[]` or omitted): runs `#47 walx.Compact()` and returns `{"before_bytes": ..., "after_bytes": ..., "live_keys": ...}`.
  - `rpc.shutdown`: flushes WAL, closes DB releasing `LOCK`, emits `{"ok": true}` response, drains/exits `0`.
- **Half-Close Stdin EOF Contract**: When `stdin` hits EOF after one or more complete frames (even if multiple frames arrived coalesced in a single write right before `CloseWrite`), finish processing all queued frames, flush all responses, close WAL cleanly releasing `LOCK`, and exit **`0`**. (EOF mid-frame with partial header/body → diagnostic to `stderr`, close WAL, exit `1`.)

### Exit Codes
- `0`: Clean exit after `stdin` EOF (on frame boundary) or `rpc.shutdown`.
- `1`: Truncated/malformed frame on EOF, WAL lock/I/O error, or framing limit violation.
- `2`: Invalid CLI flags or missing `--db`.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### Drip-Safe & Coalesced-Frame `Content-Length` Stream Framer
```text
FUNCTION read_next_frame(reader: BufferedByteReader, max_bytes: int) -> Result<Option<Bytes>, Error>:
    // Read header lines until empty "\r\n" line. Must tolerate 1-byte drips!
    headers = []
    LOOP:
        line, eof = read_crlf_line_incremental(reader)
        IF eof AND len(headers) == 0 AND len(line) == 0:
            RETURN Ok(NONE)                  // clean EOF between frames!
        IF eof:
            RETURN Err("truncated_header_eof")
        IF line == "":                       // blank line ends header block
            BREAK
        push(headers, line)

    content_len = parse_content_length(headers)   // case-insensitive "Content-Length"
    IF content_len < 0 OR content_len > max_bytes:
        RETURN Err("invalid_content_length")

    // Read EXACTLY content_len bytes (looping across partial reads/drips!)
    body = read_exact_bytes(reader, content_len)
    IF len(body) < content_len:
        RETURN Err("truncated_body_eof")
    RETURN Ok(Some(body))

FUNCTION serve_loop(stdin_r, stdout_w, db, max_bytes):
    LOOP:
        frame = read_next_frame(stdin_r, max_bytes)
        IF frame.is_err():
            close_db(db); RETURN exit_code = 1
        IF frame.is_none():
            close_db(db); RETURN exit_code = 0   // clean half-close exit!

        resp_opt, should_stop = dispatch_jsonrpc_message(frame.bytes, db)
        IF resp_opt.is_some():
            payload = encode_canonical_json(resp_opt.value)
            write_all(stdout_w, "Content-Length: " + str(len(payload)) + "\r\n\r\n")
            write_all(stdout_w, payload)
            flush(stdout_w)
        IF should_stop:
            close_db(db); RETURN exit_code = 0
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `jsonrpc_kv_lifecycle_and_restart` | Sends framed `kv.put`, `kv.get`, `kv.del`, `kv.compact`, `rpc.shutdown`; restarts `serve` on same `--db` and verifies persisted keys survive | `AllOf` (`ExitCode(0)` + `CustomFunc` JSON-RPC responses) |
| `conformance` | `jsonrpc20_spec_errors_notifications_batches` | Verifies positional & named params, silent notifications (`0` bytes emitted), mixed valid/error batch array, all-notification silent batch, empty batch (`-32600`), and `-32700` / `-32600` / `-32601` / `-32602` codes | `CustomFunc` |
| `adversarial` | `one_byte_drip_utf8_and_coalesced_half_close` | Sends a multi-byte UTF-8 / Emoji (`"café🚀"`) JSON-RPC frame **1 byte per write** (verifying byte-count `Content-Length`), followed by **10 complete frames coalesced into a single `write()`** and immediate `stdin` EOF → all 11 responses arrive intact and server exits `0` | `AllOf` (`ExitCode(0)` + `CustomFunc` 11 responses) |
| `adversarial` | `truncated_frame_and_oversized_length` | Truncated body before EOF or `Content-Length` exceeding `--max-frame-bytes` → exits `1` cleanly releasing WAL `LOCK` | `ExitAndNonEmptyStderr` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_5k_coalesced_and_chunked_frames` | Streams `N=500` vs `10N=5,000` framed JSON-RPC `kv.put`/`kv.get` requests (mixed coalesced & split frames) over stdio pipes | 100% exact response IDs & values, `ScalingRatio <= 25.0`, `PeakRSS <= M_base + 48 MiB`, timeout `45s` | `DP-07`, `DP-08`, `DP-15` |

---

## 6. Stdlib Reuse Contract (`jsonrpcx`)

Export from `jsonrpcx` for `#51–#100`:
- `ReadFrame(r io.Reader, maxBytes int) ([]byte, error)` & `WriteFrame(w io.Writer, payload []byte) error` (`reused by #95` LSP server!).
- `Server` / `Handler` (`Register(method, fn)`, `Serve(r io.Reader, w io.Writer) error`) and `Request`/`Response`/`ErrorObj` types (`reused by #65, #95`).
