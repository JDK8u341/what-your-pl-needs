# Challenge #55: RFC 6455 WebSocket Server & Full-Duplex Multiplexer (`ws-server`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#55` / `ws-server` |
| **Stage** | Stage 6 — Networking, Wire Protocols & Secure Channels (`#51–#60`) |
| **Host Primitive Tier** | `L4+L5` (`L4` TCP socket; `L5` full-duplex concurrent read/write & multi-client broadcast) |
| **Harness Mode** | `net-protocol` |
| **Primary Breakthrough** | **HTTP/1.1 → RFC 6455 full-duplex WebSocket upgrade**, 7/16/64-bit extended frame length & masking codec, **mid-fragment control-frame interleaving (`Ping`/`Pong`/`Close` answered immediately while a fragmented message is mid-flight!)**, **incremental streaming DFA UTF-8 validation** failing immediately on invalid split/overlong/surrogate bytes with `1007`, and export of **clean-room `SHA1Sum`** (reused by `#60` and `#78`) |
| **Design Pressures** | `DP-02` (Autobahn §6 split multi-byte UTF-8 across frames & immediate `1007` rejection on the first invalid fragment rather than buffering the whole message!), `DP-08` (1-byte drip frames, coalesced frames, and control frames interleaved inside fragmented text/binary sequences), `DP-09` (Multi-room concurrent broadcast without slow-client blocking) |
| **Contributes Stdlib** | `wsx` — RFC 6455 WebSocket upgrade/framing engine, incremental UTF-8 frame validator, room broadcaster, and `SHA1Sum` (reused by `#60`, `#78`, `#100`) |
| **Reuses Stdlib** | `#02` (`utf8x`), `#21` (`binx`), `#23` (`cryptox`), `#24` (`cborx`), `#52` (`http1x`) |

---

## 1. Objective & Real-World Utility

Build `ws-server`, an RFC 6455 compliant WebSocket echo + multi-room broadcast server and reusable library (`wsx`). `ws-server` performs the HTTP/1.1 `Upgrade: websocket` handshake (`SHA1(Sec-WebSocket-Key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11")` Base64-encoded via `#21 binx`), handles 7/16/64-bit payload lengths, enforces client masking, interleaves control frames (`Ping`/`Pong`/`Close`) inside fragmented data frames, validates UTF-8 incrementally across fragment boundaries (`#02 utf8x`), and cleanly broadcasts across rooms. `wsx` also contributes clean-room `SHA1Sum` for `#60` (`bittorrent-peer`) and `#78` (`git-pack`).

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L4+L5`)**: `argv`, `stdin`/`stdout`/`stderr`, `L4` TCP sockets, `L5` full-duplex concurrent read/write & multi-client broadcast.
- **Honor-System Guideline**: Implement SHA-1 (`SHA1Sum`), the RFC 6455 frame state machine, masking, incremental UTF-8 validation (`#02`), and room broadcasting yourself in `wsx`; do not call external WebSocket or `crypto/sha1` libraries.

---

## 3. Exact CLI & Wire Contract

### Invocation & Lifecycle
```text
ws-server --listen <HOST:PORT> [--max-frame-bytes <N>] [--max-msg-bytes <M>]
```
- **Readiness Line**: Prints **`READY 127.0.0.1:<port>\n`** (flushed) to `stdout` after binding `--listen 127.0.0.1:0`.
- **Graceful Shutdown**: On **stdin EOF** OR **`SIGTERM`/`SIGINT`**, send `Close(1001)` (or close active listeners/sessions cleanly), drain, and exit **`0`**.

### Endpoints & RFC 6455 Wire Rules
1. **HTTP Upgrade Handshake**:
   - Path `/echo` (or `/`): echoes every received complete text/binary message back with the same opcode (`0x1` text or `0x2` binary).
   - Path `/room/<NAME>`: joins broadcast room `<NAME>`; every complete message sent by one client is broadcast to all other (or all? Specify: all connected clients in `<NAME>` including or excluding sender—let's broadcast to **all other** clients in `<NAME>`, or configurable? Standard chat broadcast: send to all peers in room `<NAME>`!).
   - Validate `Upgrade: websocket` (case-insensitive), `Connection` contains `Upgrade`, `Sec-WebSocket-Version: 13`, and valid 16-byte Base64 `Sec-WebSocket-Key`; reject invalid handshakes with `400 Bad Request` and close.
   - Respond `101 Switching Protocols` with `Sec-WebSocket-Accept: Base64(SHA1(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))`.
2. **Strict RFC 6455 Frame Rules**:
   - **RSV1/RSV2/RSV3 != 0**: immediately send `Close(1002)` and close TCP connection.
   - **Unmasked client frame (`MASK == 0`)**: immediately send `Close(1002)` and close.
   - **Reserved opcode** (`3..7`, `11..15`): immediately send `Close(1002)` and close.
   - **Control frames (`0x8` Close, `0x9` Ping, `0xA` Pong)**:
     - MUST have `FIN == 1` and payload length `<= 125` (else `Close(1002)` + close!).
     - MAY appear between fragments of a fragmented data message (`0x1`/`0x2` with `FIN=0` followed by `0x0` continuation frames) without disrupting the in-progress message buffer!
     - `Ping`: immediately reply with unmasked `Pong` carrying identical payload bytes.
     - `Close`: validate close payload length (`0` OR `>= 2`; length `1` → `Close(1002)`), validate status code (`1000..1003`, `1007..1011`, `3000..4999` valid; invalid codes like `1004`/`1005`/`1006`/`1015`/`<1000`/`>=5000` → `Close(1002)`), validate UTF-8 of close reason (`#02` invalid → `Close(1007)`), echo `Close(1000)` (or client's valid code) and close.
   - **Fragmentation & Incremental UTF-8 (`DP-02`)**:
     - Unexpected continuation `0x0` when no message is open, OR new `0x1`/`0x2` before previous `FIN=1` → `Close(1002)` + close.
     - For Text messages (`0x1` + `0x0...`): feed each fragment's unmasked bytes into a **persistent per-message incremental UTF-8 validator** (supporting a 4-byte UTF-8 character split 1 byte per fragment across 4 frames!). If an invalid byte sequence (overlong, surrogate, `> U+10FFFF`, stray continuation, unexpected start) occurs mid-fragment, **immediately send `Close(1007)` and close** without waiting for `FIN=1`; on `FIN=1`, if incomplete trailing UTF-8 sequence remains, send `Close(1007)` and close!
   - **64-bit Payload Length**: MSB must be `0` (`< 2^63`) and non-minimal encoding? (RFC 6455 allows/checks `> max_msg_bytes` → `Close(1009)`).

### Exit Codes
- `0`: Graceful shutdown via `stdin` EOF or `SIGTERM`/`SIGINT`.
- `1`: Failed to bind `--listen`.
- `2`: Invalid CLI flags.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### Incremental UTF-8 & Interleaved-Control WebSocket Session State Machine
```text
FUNCTION ws_session_loop(conn, path, opts):
    msg_active = false
    msg_opcode = 0
    msg_buf = ByteBuffer.new()
    utf8_state = utf8x.StreamValidator.init()    // #02 incremental UTF-8 state machine (DP-02!)

    LOOP:
        frame, err = read_ws_frame_incremental(conn, opts.max_frame_bytes)
        IF err == EOF: BREAK
        IF err == TOO_LARGE: send_close(conn, 1009); BREAK
        IF err != NONE:      send_close(conn, 1002); BREAK

        IF frame.rsv != 0 OR NOT frame.masked:
            send_close(conn, 1002); BREAK
        unmask_inplace(frame.payload, frame.mask_key)

        IF is_control_opcode(frame.opcode):
            IF NOT frame.fin OR len(frame.payload) > 125:
                send_close(conn, 1002); BREAK
            IF frame.opcode == OP_PING:
                send_ws_frame(conn, fin=true, OP_PONG, frame.payload)
            ELSE IF frame.opcode == OP_CLOSE:
                code = validate_close_payload(frame.payload)   // checks len!=1, valid code, UTF-8 reason
                IF code.invalid_proto: send_close(conn, 1002)
                ELSE IF code.invalid_utf8: send_close(conn, 1007)
                ELSE: send_close(conn, code.reply_code)
                BREAK
            CONTINUE   // note: msg_active & utf8_state remain completely intact!

        // Data frames: TEXT(1), BINARY(2), CONT(0)
        IF frame.opcode == OP_CONT:
            IF NOT msg_active: send_close(conn, 1002); BREAK
        ELSE IF frame.opcode IN (OP_TEXT, OP_BINARY):
            IF msg_active: send_close(conn, 1002); BREAK
            msg_active = true
            msg_opcode = frame.opcode
            msg_buf.clear()
            utf8_state.reset()
        ELSE:
            send_close(conn, 1002); BREAK

        IF len(msg_buf) + len(frame.payload) > opts.max_msg_bytes:
            send_close(conn, 1009); BREAK

        IF msg_opcode == OP_TEXT:
            IF NOT utf8_state.feed(frame.payload):
                send_close(conn, 1007); BREAK    // fail immediately on invalid split UTF-8!
            IF frame.fin AND NOT utf8_state.is_clean_boundary():
                send_close(conn, 1007); BREAK

        msg_buf.append(frame.payload)
        IF frame.fin:
            dispatch_complete_message(path, msg_opcode, msg_buf.bytes())
            msg_active = false
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `handshake_echo_text_binary_and_sha1` | Verifies HTTP/1.1 Upgrade `Sec-WebSocket-Accept` RFC 6455 §1.3 test vector (`s3pPLMBiTxaQ9kYGzzhZRbK+xOo=`), text/binary echo, and clean `Close(1000)` + `stdin` EOF shutdown | `CustomFunc` |
| `conformance` | `fragmented_interleaved_ping_and_split_utf8` | Sends a 4-byte emoji (`🚀`) split across **4 separate fragments** with a `Ping("hi")` interleaved between fragment 2 and 3 → immediate `Pong("hi")` + complete echoed `🚀`! | `CustomFunc` |
| `conformance` | `multi_room_broadcast_10_clients` | 10 clients across `/room/alpha` and `/room/beta` exchange text/binary messages verifying room isolation and zero cross-room leakage | `CustomFunc` |
| `adversarial` | `autobahn_utf8_close_and_protocol_violations` | Exercises Autobahn §6/§7 violations: invalid UTF-8 in 1st fragment (`1007` immediate close before `FIN`), incomplete UTF-8 at `FIN=1` (`1007`), unmasked frame (`1002`), nonzero RSV (`1002`), fragmented Ping (`1002`), 126-byte Ping (`1002`), invalid close codes (`1005`/`1006`/`999` → `1002`), and 1-byte drip framing | `CustomFunc` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_ws_10_rooms_10k_frames` | `N=1,000` vs `10N=10,000` WebSocket frames (echo + room broadcast + interleaved Pings) across 16 concurrent clients | 100% lossless ordered echo/broadcast SHA-256, `ScalingRatio <= 25.0`, `PeakRSS <= M_base + 48 MiB`, timeout `30s` | `DP-02`, `DP-08`, `DP-09` |

---

## 6. Stdlib Reuse Contract (`wsx`)

Export from `wsx` for `#60–#100`:
- `SHA1Sum(data []byte) [20]byte` — clean-room RFC 3174 SHA-1 (`reused by #60, #78`).
- `Server`, `Conn` (`ReadMessage`, `WriteMessage`, `WriteControl`, `Close`), and `RoomHub` (`reused by #100`).
