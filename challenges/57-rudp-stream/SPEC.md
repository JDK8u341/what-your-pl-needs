# Challenge #57: Reliable Ordered Session Transport over Lossy UDP (`rudp-stream`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#57` / `rudp-stream` |
| **Stage** | Stage 6 — Networking, Wire Protocols & Secure Channels (`#51–#60`) |
| **Host Primitive Tier** | `L4+L5` (`L4` raw UDP sockets; `L5` concurrent timer/event loop for multi-session sliding windows and RTO timers) |
| **Harness Mode** | `net-protocol` |
| **Primary Breakthrough** | **Sans-I/O reliable ordered byte-stream protocol over lossy/reordering UDP** (inspired by QUIC core / LRCP): `CONNECT`/`DATA`/`ACK`/`CLOSE` state machine, sliding-window flow control, out-of-order receive reassembly buffer, cumulative + selective ACK processing, exponential RTO backoff, **anti-amplification duplicate-ACK storm guard**, and idle session expiry |
| **Design Pressures** | `DP-08` (20% packet reordering + 15% packet loss + 10% packet duplication + 5–30ms jitter without losing or corrupting any byte!), `DP-09` (Multi-session independent RTO timers without busy-polling + idle session cleanup), `DP-10` (Preventing duplicate-ACK retransmission storms under strict retransmission-amplification ceiling) |
| **Contributes Stdlib** | `rudpx` — Reliable ordered RUDP stream codec, Sans-I/O sliding-window/RTO state machine, and concurrent client/server transport |
| **Reuses Stdlib** | `#20` (`logx`), `#22` (`crcx`), `#24` (`cborx`), `#51` (`dnsx`) |

---

## 1. Objective & Real-World Utility

Build `rudp-stream`, a reliable, ordered, full-duplex byte-stream transport layer over raw unreliable UDP (`rudpx`) with `serve` and `transfer` CLI modes. Operating through a deterministic seeded UDP chaos proxy (injecting 15% drops, 20% reordering, 10% duplicates, and jitter), `rudp-stream` establishes multiplexed sessions over a single UDP socket, sequences payloads with sliding-window flow control and CRC-32 integrity checks (`#22`), reassembles out-of-order packets, recovers from packet loss via RTO + bounded fast retransmit without ACK storms, and expires silent peers cleanly.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L4+L5`)**: `argv`, `stdin`/`stdout`/`stderr`, regular file I/O (`L1`), `L2` monotonic clock & CSPRNG (initial session IDs), `L4` raw UDP sockets, `L5` non-blocking I/O / timers / concurrent tasks.
- **Honor-System Guideline**: Implement the packet framing, sliding window, out-of-order reassembly, RTO timers, duplicate-ACK suppression, and session state machine yourself in `rudpx`; do not use QUIC (`quic-go`, `quinn`), KCP, ENet, or TCP fallback.

---

## 3. Exact CLI & Wire Contract

### Invocation & Modes
```text
rudp-stream serve    --listen <HOST:PORT> [--idle-timeout-ms <T>] [--window-bytes <W>]
rudp-stream transfer --server <HOST:PORT> --sessions <K> --in-dir <DIR> --out-dir <DIR> [--timeout-ms <T>]
```
- **`serve` mode**: Echoes (or transforms/mirrors) each reliable stream back to the client (`ECHO` stream: every byte received on session `S` is reliably sent back on session `S` until client closes write side, then server cleanly finishes sending and closes session!).
  - Prints **`READY 127.0.0.1:<port>\n`** (flushed) to `stdout`.
  - Gracefully shuts down on **stdin EOF** OR **`SIGTERM`/`SIGINT`**, exiting **`0`**.
- **`transfer` mode**: Opens `<K>` concurrent RUDP sessions to `--server`, reads `session_0.bin .. session_{K-1}.bin` from `--in-dir`, streams each session reliably over RUDP (via the chaos proxy `--server`), receives the echoed stream into `--out-dir/session_<i>.bin`, closes all sessions cleanly, and emits Canonical JSON stats:
  `{"sessions":K,"total_bytes":B,"retransmits":R,"all_ok":true}` to `stdout`, exit `0` (or `1` on unrecoverable timeout/mismatch).

### Canonical RUDP Wire Packet Format (Big-Endian, `#24`)
Every UDP datagram carries one packet (`18 + PayloadLen` bytes; max payload `<= 1024` bytes per datagram):
```text
[Magic: u16_be = 0x5255]     // "RU"
[Type: u8]                   // 1=CONNECT, 2=DATA, 3=ACK, 4=CLOSE, 5=RESET
[Flags: u8]                  // bit 0 = SYN_ACK / FIN
[SessionID: u32_be]
[Offset: u32_be]             // byte stream offset (DATA) or cumulative ACK offset (ACK)
[Window: u16_be]             // advertised receive window in 64-byte units (or bytes up to 65535)
[PayloadLen: u16_be]
[CRC32: u32_be]              // #22 IEEE CRC-32 over header bytes [0..16] with CRC zeroed + Payload
[Payload: PayloadLen bytes]
```
- **Corrupted packets** (bad Magic or CRC32 mismatch): silently dropped (never corrupt stream or crash!).
- **Anti-Amplification & Retransmit Rules (`DP-10`)**:
  - Track `inflight` segments with `sent_at`, `retransmit_count`, and `rto_ms` (initial `80ms`, exponential backoff `min(rto * 2, 1000ms)`).
  - Fast retransmit triggers ONLY on `dup_ack_count == 3` for the same `ack_offset` AND resets `dup_ack_count = 0` (plus minimum spacing / one fast-retransmit per recovery epoch) so duplicated network packets NEVER trigger an unbounded retransmit storm!
  - Out-of-order `DATA` segments within `[rcv_nxt, rcv_nxt + rcv_wnd)` are buffered in the receive map/ring and delivered in strict offset order once gaps fill; duplicate segments `< rcv_nxt` are acknowledged idempotently without duplicating delivered bytes.
  - Idle session timeout (`--idle-timeout-ms`, default `2000`): evict silent sessions cleanly, freeing buffer memory.

### Exit Codes
- `0`: Graceful shutdown (`serve`) or all sessions verified (`transfer`).
- `1`: Session timeout, unrecoverable peer failure, or file/bind error.
- `2`: Invalid CLI subcommand or flags.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### Sans-I/O RUDP Sliding Window, Out-of-Order Reassembly & Anti-Storm RTO
```text
STRUCT RudpSession {
    id: u32
    // Send state
    snd_una: u32              // oldest unacknowledged byte offset
    snd_nxt: u32              // next byte offset to send
    peer_wnd: u32             // peer's advertised receive window
    send_buf: Bytes
    inflight: List<Seg{offset, len, sent_ns, rto_ns, retries}>
    last_ack: u32; dup_acks: int; fast_retransmitted_at: u32
    // Receive state
    rcv_nxt: u32              // next expected contiguous byte offset
    ooo_buf: Map<u32, Bytes>  // out-of-order chunks waiting for gap fill (#05)
    closed_by_peer: bool
}

FUNCTION on_packet(sess: &RudpSession, pkt: Packet, now_ns: i64) -> List<Action>:
    IF NOT verify_crc32(pkt): RETURN []
    actions = []

    IF pkt.type == DATA:
        // Trim or ignore bytes already delivered (< rcv_nxt) or past window
        insert_ooo_segment(&sess.ooo_buf, pkt.offset, pkt.payload, sess.rcv_nxt, MAX_WND)
        delivered = drain_contiguous(&sess.ooo_buf, &sess.rcv_nxt)
        IF len(delivered) > 0:
            push(actions, DeliverBytes(delivered))
        IF pkt.flags & FLAG_FIN:
            sess.fin_end_offset = pkt.offset + len(pkt.payload)
            sess.has_fin = true
        // Always reply with cumulative ACK = sess.rcv_nxt
        push(actions, SendAck(sess.id, sess.rcv_nxt, available_wnd(sess)))

    ELSE IF pkt.type == ACK:
        IF pkt.offset > sess.snd_una:
            sess.snd_una = pkt.offset
            drop_acked_inflight(&sess.inflight, sess.snd_una)
            sess.dup_acks = 0
        ELSE IF pkt.offset == sess.last_ack AND sess.snd_una < sess.snd_nxt:
            sess.dup_acks += 1
            // Anti-storm guard (DP-10): retransmit at most once per snd_una epoch!
            IF sess.dup_acks == 3 AND sess.fast_retransmitted_at < sess.snd_una:
                sess.fast_retransmitted_at = sess.snd_una
                retransmit_earliest(&sess.inflight, now_ns, &actions)
        sess.last_ack = pkt.offset
        sess.peer_wnd = pkt.window

    RETURN actions

FUNCTION on_tick(sess: &RudpSession, now_ns: i64) -> List<Action>:
    actions = []
    FOR seg IN sess.inflight:
        IF now_ns - seg.sent_ns >= seg.rto_ns:
            seg.retries += 1
            seg.sent_ns = now_ns
            seg.rto_ns = min(seg.rto_ns * 2, 1_000_000_000)
            push(actions, SendData(sess.id, seg.offset, seg.bytes))
    RETURN actions
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `clean_connect_echo_and_close` | Establishes 2 sessions on direct UDP loopback, transfers 32 KB payloads, verifies bit-exact echo SHA-256 and clean `CLOSE` | `CustomFunc` |
| `conformance` | `lossy_chaos_proxy_8_sessions_256kb` | Routes **8 concurrent sessions** transferring 256 KB total through deterministic seeded UDP `FaultProxy` (**15% drop, 20% reorder, 10% duplicate, 5–30ms jitter**) → 100% bit-exact SHA-256 and bounded retransmission amplification ratio (`total_sent_bytes <= 2.5 * ideal_bytes`) | `CustomFunc` |
| `adversarial` | `corrupt_crc_and_silent_peer_expiry` | Injects corrupted CRC-32 UDP datagrams (must be ignored without stream corruption) and abandons a half-open session verifying clean eviction after `--idle-timeout-ms` | `CustomFunc` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_chaos_1mb_multi_session` | `N=100 KB` vs `10N=1 MB` across 8 concurrent sessions through seeded UDP `FaultProxy` (10% drop, 15% reorder, 10% dup) | 100% bit-exact SHA-256, `retransmit_ratio <= 2.5`, `ScalingRatio <= 25.0`, `PeakRSS <= M_base + 40 MiB`, timeout `45s` | `DP-08`, `DP-09`, `DP-10` |

---

## 6. Stdlib Reuse Contract (`rudpx`)

Export from `rudpx` for `#58–#100`:
- `Session` (`StepPacket`, `StepTick`, `QueueWrite`, `ReadDelivered`) — Sans-I/O RUDP state machine.
- `Listener` & `Dial` — reliable UDP stream endpoints.
