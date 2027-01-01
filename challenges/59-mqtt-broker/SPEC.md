# Challenge #59: MQTT 3.1.1 IoT Broker with QoS 0/1/2 & Wildcard Trie (`mqtt-broker`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#59` / `mqtt-broker` |
| **Stage** | Stage 6 — Networking, Wire Protocols & Secure Channels (`#51–#60`) |
| **Host Primitive Tier** | `L3+L4+L5` (`L3` WAL `fsync` for retained messages & persistent sessions; `L4` TCP sockets; `L5` concurrent client multiplexing & KeepAlive timers) |
| **Harness Mode** | `net-protocol` + `fs-sandbox` |
| **Primary Breakthrough** | **OASIS MQTT 3.1.1 binary broker** featuring Base-128 Remaining Length codec (`#26`), **hierarchical topic wildcard trie** (`+`, `#`, `$SYS` isolation per OASIS §4.7), **QoS 0/1/2 multi-step delivery state machines** (exact-once 4-step `PUBLISH`/`PUBREC`/`PUBREL`/`PUBCOMP` + `CleanSession=0` disconnect/reconnect resume), Retained message store, and **Last Will and Testament (LWT)** firing on abrupt drop or `1.5 × KeepAlive` timeout (never on clean `DISCONNECT`) |
| **Design Pressures** | `DP-08` (Variable-length Base-128 Remaining Length split across 1-byte TCP reads), `DP-09` (KeepAlive `1.5x` timeout detection, duplicate `ClientId` takeover kicking old session, and fan-out across subscribers), `DP-11` (QoS 2 exactly-once deduplication across reconnect before `PUBREL` + WAL persistence of retained/session state) |
| **Contributes Stdlib** | `mqttx` — MQTT 3.1.1 packet codec, OASIS wildcard topic trie, QoS 0/1/2 session engine, and broker |
| **Reuses Stdlib** | `#20` (`logx`), `#26` (`bitpackx`), `#40` (`triex`), `#47` (`walx`), `#54` (`respx`) |

---

## 1. Objective & Real-World Utility

Build `mqtt-broker`, an OASIS MQTT 3.1.1 compliant IoT message broker and reusable protocol library (`mqttx`). Supporting `CONNECT`/`CONNACK`, `PINGREQ`/`PINGRESP`, `PUBLISH`/`PUBACK`/`PUBREC`/`PUBREL`/`PUBCOMP`, `SUBSCRIBE`/`SUBACK`, `UNSUBSCRIBE`/`UNSUBACK`, and `DISCONNECT`, `mqtt-broker` routes topics through a wildcard trie (`+` single-level, `#` multi-level, `$SYS` isolation), persists retained messages and `CleanSession=0` sessions via `#47 walx`, enforces QoS 2 exact-once delivery across mid-handshake disconnects, and triggers LWT on unexpected disconnects or KeepAlive expiry.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L3+L4+L5`)**: `argv`, `stdin`/`stdout`/`stderr`, `L3` WAL `fsync` (`#47 walx`), `L4` TCP sockets, `L5` multi-client I/O concurrency & monotonic KeepAlive timers.
- **Honor-System Guideline**: Implement the MQTT 3.1.1 packet codec, Base-128 Remaining Length framing (`#26`), OASIS §4.7 topic trie, QoS 0/1/2 state machines, Retained store, and LWT lifecycle yourself in `mqttx`; do not embed Mosquitto, EMQX, or external MQTT libraries.

---

## 3. Exact CLI & Wire Contract

### Invocation & Lifecycle
```text
mqtt-broker --listen <HOST:PORT> [--data-dir <WAL_DIR>] [--keepalive-grace-ms <G>]
```
- **Readiness Line**: Prints **`READY 127.0.0.1:<port>\n`** (flushed) to `stdout` after binding `--listen 127.0.0.1:0` and restoring retained/session state from `--data-dir` (if provided).
- **Graceful Shutdown**: On **stdin EOF** OR **`SIGTERM`/`SIGINT`**, flush WAL state, close client connections cleanly (without triggering LWT on shutdown itself unless specified? Standard: close listener, flush WAL, close sockets, exit **`0`**).

### OASIS MQTT 3.1.1 Rules Enforced
1. **CONNECT / ClientId Takeover**:
   - Validate protocol name `"MQTT"` (level `4`). Empty `ClientId` allowed ONLY with `CleanSession=1` (assign generated ID); empty `ClientId` with `CleanSession=0` → `CONNACK(0x02 Identifier Rejected)` and close.
   - **Duplicate `ClientId`**: If an active connection exists for `ClientId`, disconnect the old connection (without firing old LWT on takeover or per OASIS §3.1.4) and bind the new connection.
2. **Topic Wildcard Trie (OASIS §4.7)**:
   - Topic levels split on `/`.
   - `+` matches exactly one topic level (`a/b/+` matches `a/b/c` AND `a/b/`, but does NOT match `a/b` or `a/b/c/d`!).
   - `#` MUST be the last character/level (`a/#` matches `a`, `a/b`, `a/b/c`; `#` alone matches any non-`$` topic).
   - **`$SYS` Isolation (OASIS §4.7.2)**: Subscriptions starting with `#` or `+/...` MUST NOT match topics beginning with `$` (e.g., `$SYS/stats`); only explicit `$SYS/...` or `$SYS/#` matches them!
   - Invalid topic filters (e.g. `a/#/b`, `a+b`, empty topic in `PUBLISH`) → reject / close connection.
3. **QoS 0 / 1 / 2 Delivery & `CleanSession=0` Recovery**:
   - **QoS 0**: At-most-once direct delivery.
   - **QoS 1**: Broker replies `PUBACK(pid)`, delivers to subscribers with `QoS = min(pub_qos, sub_qos)`, queuing unacked `QoS >= 1` outbound messages for `CleanSession=0` offline clients and redelivering on reconnect.
   - **QoS 2 (Exact-Once)**:
     - Inbound from publisher: on `PUBLISH(QoS=2, pid)`, store `pid` in `inbound_qos2` set, **deliver once** to matching subscribers (do NOT deliver again on `DUP=1`!), reply `PUBREC(pid)`. Wait for `PUBREL(pid)` -> remove `pid` from `inbound_qos2` and reply `PUBCOMP(pid)`.
     - If publisher disconnects after `PUBREC` and reconnects with `CleanSession=0` sending `PUBREL(pid)`, broker MUST reply `PUBCOMP(pid)` and ensure subscribers received the message **exactly 1 time**!
4. **Retained Messages & LWT**:
   - `PUBLISH` with `RETAIN=1` and non-empty payload stores/overwrites retained message for that exact topic (persisted in `--data-dir` if set); `RETAIN=1` with **0-byte payload** deletes any stored retained message without persisting an empty one! New subscribers immediately receive matching retained messages.
   - **LWT**: Registered in `CONNECT`. If client disconnects abnormally (TCP drop/EOF/`SIGKILL` without sending `DISCONNECT`, OR no control packet received within **`1.5 × KeepAlive`** seconds), publish the Will Message to Will Topic (respecting Will QoS and Will Retain!). If client sends valid `DISCONNECT` (`0xE0 0x00`), discard Will Message and never publish it!

### Exit Codes
- `0`: Graceful shutdown via `stdin` EOF or `SIGTERM`/`SIGINT`.
- `1`: Failed to bind `--listen` or corrupted/locked `--data-dir`.
- `2`: Invalid CLI flags.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### OASIS Topic Trie Match & QoS 2 Inbound Exactly-Once State Machine
```text
// Topic Wildcard Trie: split filter/topic on "/" keeping empty segments ("a/b/" -> ["a","b",""])
FUNCTION match_topic_levels(node: &TrieNode, levels: Array<String>, idx: int, is_dollar: bool, out: &Set<Sub>) :
    // OASIS §4.7.2: wildcards at root ('+' or '#') NEVER match '$'-prefixed topics!
    IF idx == 0 AND is_dollar:
        IF child = node.children.get(levels[0]):
            match_topic_levels(child, levels, 1, false, out)
        RETURN

    IF idx == len(levels):
        add_all(out, node.exact_subs)
        // OASIS §4.7.1.2: "sport/tennis/player1/#" ALSO matches "sport/tennis/player1"!
        IF hash_node = node.children.get("#"):
            add_all(out, hash_node.exact_subs)
        RETURN

    IF hash_node = node.children.get("#"):
        add_all(out, hash_node.exact_subs)
    IF plus_node = node.children.get("+"):
        match_topic_levels(plus_node, levels, idx + 1, false, out)
    IF exact_node = node.children.get(levels[idx]):
        match_topic_levels(exact_node, levels, idx + 1, false, out)

// QoS 2 Inbound Receiver (CleanSession=0 persistent across reconnects):
FUNCTION on_publish_qos2(sess: &Session, pkt: PublishPkt):
    IF NOT sess.inbound_qos2_pids.contains(pkt.pid):
        sess.inbound_qos2_pids.insert(pkt.pid)
        persist_session(sess)
        route_to_subscribers(pkt.topic, pkt.payload, pkt.retain)  // delivered EXACTLY ONCE!
    send_packet(sess.conn, PUBREC(pkt.pid))

FUNCTION on_pubrel(sess: &Session, pid: u16):
    sess.inbound_qos2_pids.remove(pid)
    persist_session(sess)
    send_packet(sess.conn, PUBCOMP(pid))
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `connect_pub_sub_qos0_and_retained` | Connects publisher & subscriber, verifies QoS 0 delivery, Retained storage, and 0-byte Retained deletion | `CustomFunc` |
| `conformance` | `oasis_20_wildcard_and_syssys_matrix` | Tests 20 OASIS §4.7 wildcard edge cases (`+`, `#`, trailing slash `a/b/+` vs `a/b/`, `a/#` matching `a`, `#` / `+/x` NOT matching `$SYS/x`) | `CustomFunc` |
| `conformance` | `qos2_disconnect_before_pubrel_exact_once` | Publisher sends `PUBLISH(QoS=2)`, receives `PUBREC`, disconnects TCP, reconnects with `CleanSession=0` and sends `PUBREL` → receives `PUBCOMP` and subscriber receives **exact count = 1** | `CustomFunc` |
| `adversarial` | `lwt_clean_disconnect_vs_drop_and_keepalive` | Control A sends `DISCONNECT` (LWT MUST NOT fire); Client B drops TCP abruptly (LWT fires!); Client C goes silent past `1.5 × KeepAlive` (LWT fires!); duplicate `ClientId` kicks older session; restart with `--data-dir` restores Retained | `CustomFunc` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_mqtt_fanout_10k_msgs` | `N=1,000` vs `10N=10,000` QoS 1 messages routed across 200 wildcard subscriptions and 20 clients (including 1-byte split Base-128 frames) | 100% lossless exact delivery counts & payloads, `ScalingRatio <= 25.0`, `PeakRSS <= M_base + 48 MiB`, timeout `35s` | `DP-08`, `DP-09`, `DP-11` |

---

## 6. Stdlib Reuse Contract (`mqttx`)

Export from `mqttx` for `#60–#100`:
- `TopicTrie` (`Subscribe`, `Unsubscribe`, `Match`) & `Broker` (`NewBroker`, `Serve`, `Shutdown`).
- `EncodePacket` / `DecodePacket` — Base-128 framed MQTT 3.1.1 wire codec.
