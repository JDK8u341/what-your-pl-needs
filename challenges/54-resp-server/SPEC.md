# Challenge #54: Redis-Compatible RESP2/RESP3 Memory Data Server (`resp-server`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#54` / `resp-server` |
| **Stage** | Stage 6 — Networking, Wire Protocols & Secure Channels (`#51–#60`) |
| **Host Primitive Tier** | `L3+L4+L5` (`L3` AOF `fsync`; `L4` TCP socket; `L5` high-fan-in multi-client multiplexing & periodic TTL timers) |
| **Harness Mode** | `net-protocol` + `fs-sandbox` |
| **Primary Breakthrough** | **Binary-safe RESP2/RESP3 incremental frame parser** (handling `\r\n`, `$`, and `\0` bytes inside Bulk Strings), high-concurrency **pipelined command execution** (20 concurrent clients × 500 `INCR` = exact `10000`), atomic `MULTI`/`EXEC`/`DISCARD` transaction queuing, active+lazy TTL expiration without O(N) stall, and **crash-safe AOF WAL persistence (`#47`)** |
| **Design Pressures** | `DP-02` (Binary-safe Bulk Strings containing `\r\n`, `$`, and `\0` bytes defeating naive line-splitters), `DP-08` (1,000 pipelined commands packed in a single TCP write + 1-byte drips), `DP-09` (20 concurrent clients incrementing the same key with zero lost updates + 10,000 TTL keys without blocking `PING`), `DP-11` (AOF durability across hard `SIGKILL` restarts) |
| **Contributes Stdlib** | `respx` — Binary-safe RESP2/RESP3 codec, concurrent command dispatcher, TTL store, and AOF server (reused by `#59`, `#64`, `#70`, `#76`) |
| **Reuses Stdlib** | `#04` (`ringbuf`), `#05` (`mapx`), `#12` (`clispec`), `#20` (`logx`), `#47` (`walx`) |

---

## 1. Objective & Real-World Utility

Build `resp-server`, a Redis-compatible in-memory data structure server and reusable RESP2/RESP3 protocol library (`respx`). Supporting strings, integers, lists, hashes, TTL expiration (`EX`/`PX`/`EXPIRE`/`TTL`), atomic `MULTI`/`EXEC`/`DISCARD` transactions, `HELLO 2|3` RESP2/RESP3 negotiation, command pipelining, and Append-Only File (AOF) persistence (`#47`), `resp-server` interoperates directly with standard RESP drivers. `respx` is also reused as a fast binary-safe protocol layer by `#59`, `#64`, `#70`, and `#76`.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L3+L4+L5`)**: `argv`, `stdin`/`stdout`/`stderr`, `L3` AOF file append/`fsync`/recovery, `L4` TCP sockets, `L5` multi-client I/O multiplexing / concurrent actors + monotonic TTL timers.
- **Honor-System Guideline**: Implement the RESP2/RESP3 wire codec, in-memory data structures (`#05 mapx`), atomic `INCR`/`MULTI`/`EXEC` serialization, sampled active TTL expiration, and AOF persistence yourself in `respx`; do not embed Redis, Valkey, or external RESP libraries.

---

## 3. Exact CLI & Wire Contract

### Invocation & Lifecycle
```text
resp-server --listen <HOST:PORT> [--aof-dir <DIR>] [--fsync always|everysec|no]
```
- **Readiness Line**: Prints **`READY 127.0.0.1:<port>\n`** to `stdout` (flushed) after binding `--listen` (and replaying AOF if `--aof-dir` is provided).
- **Graceful Shutdown**: Upon **stdin EOF** OR **`SIGTERM`/`SIGINT`**, stop accepting new clients, finish queued commands, flush/`fsync` AOF, close DB lock cleanly, and exit **`0`**.

### Supported RESP2 / RESP3 Wire Types & Commands
- **Wire Types**:
  - RESP2: Simple String (`+`), Error (`-`), Integer (`:`), Bulk String (`$<len>\r\n<bytes>\r\n` and `$-1\r\n` Null), Array (`*<n>\r\n...` and `*-1\r\n` Null).
  - RESP3 (negotiated via `HELLO 3`): Null (`_\r\n`), Boolean (`#t\r\n`/`#f\r\n`), Double (`,<f>\r\n`), Map (`%<n>\r\n...`), Set (`~<n>\r\n...`).
  - Reject malformed negative bulk lengths (`< -1`), non-numeric lengths, or missing `\r\n` terminator with `-ERR protocol error\r\n` and close connection.
- **Required Commands** (case-insensitive command name):
  - Connection/Meta: `PING [msg]`, `ECHO <msg>`, `HELLO [2|3]`, `QUIT`, `INFO`
  - Strings/Counters: `GET <k>`, `SET <k> <v> [EX s | PX ms] [NX | XX]`, `DEL <k...>`, `INCR <k>`, `MGET <k...>`
  - Expiration (monotonic clock): `EXPIRE <k> <sec>`, `PEXPIRE <k> <ms>`, `TTL <k>` (`-2` missing, `-1` no TTL, else remaining seconds)
  - Lists & Hashes: `LPUSH <k> <v...>`, `RPOP <k>`, `LLEN <k>`, `HSET <k> <f> <v> [...]`, `HGET <k> <f>`
  - Transactions (per-connection queue): `MULTI` (`+OK`), `EXEC` (executes queued commands atomically in sequence returning array of results, or `*-1` if syntax error aborted transaction), `DISCARD` (`+OK`)
- **TTL Eviction (`DP-09`)**: Lazy check on every key lookup + periodic randomized sampling (e.g., sample up to 20 keys per 100ms tick, repeating if `> 25%` expired) so 10,000 expiring keys never stall `PING` with full-table scans.
- **AOF Persistence**: Every mutating command (`SET`, `DEL`, `INCR`, `EXPIRE`, `PEXPIRE`, `LPUSH`, `RPOP`, `HSET`, and committed `EXEC` mutations) is appended as raw RESP/framed record to AOF (`#47 walx` or CRC-framed AOF file) and `fsync`ed according to `--fsync` (default `always` when `--aof-dir` is enabled for Gate 1 crash durability; `everysec` / `always` configurable).

### Exit Codes
- `0`: Graceful shutdown via `stdin` EOF or `SIGTERM`/`SIGINT`.
- `1`: Bind failure or corrupted unrecoverable AOF directory/lock.
- `2`: Invalid CLI flags.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### Binary-Safe RESP2/3 Parser & Serialized Store Executor
```text
FUNCTION try_parse_resp_frame(buf: &RingBuffer) -> Result<Option<RespVal>, Error>:
    // Peek first byte without consuming until full frame is verified present! (DP-02, DP-08)
    IF buf.len() == 0: RETURN Ok(NONE)
    prefix = buf.peek_byte(0)
    CASE prefix OF
        '+', '-', ':', '_', '#':
            line, ok = find_crlf_line(buf, start=1)
            IF NOT ok: RETURN Ok(NONE)           // need more TCP bytes
            consume(buf, len(line) + 3)
            RETURN Ok(Some(parse_scalar(prefix, line)))
        '$':
            len_line, ok = find_crlf_line(buf, start=1)
            IF NOT ok: RETURN Ok(NONE)
            n = parse_int(len_line)
            IF n == -1:
                consume(buf, len(len_line) + 3)
                RETURN Ok(Some(RespNull))
            IF n < -1: RETURN Err("invalid_bulk_len")
            header_sz = len(len_line) + 3
            total_sz  = header_sz + n + 2
            IF buf.len() < total_sz: RETURN Ok(NONE)   // wait for full binary payload!
            payload = buf.slice(header_sz, header_sz + n)
            IF buf.slice(header_sz + n, total_sz) != "\r\n":
                RETURN Err("missing_bulk_crlf")
            consume(buf, total_sz)
            RETURN Ok(Some(RespBulk(payload)))
        '*':
            // Parse array recursively using cursor offset without mutating buf until complete!
            ...

// Store serialization: single-actor mailbox OR serialized command queue / mutex
// guarantees 20 concurrent clients executing INCR never drop an increment and
// MULTI/EXEC executes atomically without interleaving other clients!
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `resp2_resp3_core_commands` | `PING`, `ECHO`, `SET`/`GET`/`NX`/`XX`, `DEL`, `MGET`, `LPUSH`/`RPOP`, `HSET`/`HGET`, and `HELLO 3` RESP3 response types | `CustomFunc` |
| `conformance` | `binary_safe_bulk_and_1k_pipeline` | Bulk strings containing `\r\n`, `$5\r\n`, and `\0` bytes, plus 1,000 pipelined commands packed in a single TCP `write()` | `CustomFunc` |
| `conformance` | `multi_exec_discard_and_ttl` | `MULTI`/`EXEC` atomic batch vs `DISCARD` rollback, `SET EX`/`PX`/`EXPIRE`/`TTL` expiration | `CustomFunc` |
| `adversarial` | `20_clients_concurrent_incr_and_sigkill_aof` | 20 concurrent clients each send 500 `INCR counter` commands → exact final `10000`; then `SIGKILL` after acknowledged writes + restart on `--aof-dir` verifies 100% AOF recovery | `CustomFunc` |
| `adversarial` | `malformed_resp_and_ttl_no_stall` | Negative bulk length / bad `\r\n` returns `-ERR` and closes socket; 10,000 TTL keys present while `PING` responds promptly | `CustomFunc` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_pipeline_20k_ops_and_ttl` | `N=2,000` vs `10N=20,000` pipelined `SET`/`INCR`/`GET` commands across 10 concurrent clients with 10,000 active TTL keys | 100% exact final key values & `INCR` totals, `ScalingRatio <= 25.0`, `PeakRSS <= M_base + 48 MiB`, timeout `30s` | `DP-02`, `DP-08`, `DP-09` |

---

## 6. Stdlib Reuse Contract (`respx`)

Export from `respx` for `#59–#100`:
- `EncodeRESP(v Value) []byte` & `DecodeRESP(buf *[]byte) (Value, bool, error)` (`reused by #59, #64, #70, #76`).
- `Server` (`NewServer`, `Start`, `HandleConn`, `Shutdown`).
