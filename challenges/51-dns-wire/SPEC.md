# Challenge #51: DNS Wire Codec & UDP/TCP Resolver Client (`dns-wire`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#51` / `dns-wire` |
| **Stage** | Stage 6 — Networking, Wire Protocols & Secure Channels (`#51–#60`) |
| **Host Primitive Tier** | `L2+L4` (`L2` monotonic clock & CSPRNG transaction IDs; `L4` raw UDP & TCP sockets with read/write deadlines) |
| **Harness Mode** | `net-protocol` |
| **Primary Breakthrough** | **RFC 1035 compact binary DNS wire codec** with bitfield header packing, **cycle-guarded domain-name compression pointer decompression** (`0xC0` offset tracking + hop cap), UDP packet loss timeout/retry, and automatic **`TC=1` truncation fallback over 2-byte length-prefixed TCP** |
| **Design Pressures** | `DP-03` (Malicious `0xC0` compression pointer self-loops `0xC0 0x0C` & mutual cycles killing naive recursive label decoders!), `DP-05` (Big-endian 16-bit flags bitfield & RDATA length framing), `DP-08` (First-packet UDP silent drop requiring bounded timeout retransmission + 2-byte length-prefixed TCP framing) |
| **Contributes Stdlib** | `dnsx` — RFC 1035 DNS packet encoder/decoder, loop-safe name decompression, and UDP-with-TCP-fallback resolver client (reused by `#53`, `#57`) |
| **Reuses Stdlib** | `#11` (`jsonx`), `#12` (`clispec`), `#20` (`logx`), `#24` (`cborx`) |

---

## 1. Objective & Real-World Utility

Build `dns-wire`, a `dig`-like DNS wire resolver CLI and reusable protocol library (`dnsx`). `dns-wire` encodes and decodes raw RFC 1035 binary DNS queries and responses over UDP and TCP (`A`, `AAAA`, `CNAME`, `TXT`, `MX`, `SRV` records), safely decompresses chained DNS label pointers while rejecting infinite pointer loops and out-of-bounds offsets, retries dropped UDP datagrams using bounded monotonic timeouts, and automatically upgrades to 2-byte big-endian length-prefixed TCP when a UDP response carries `TC=1` (Truncated).

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L2+L4`)**: `argv`, `stdin`/`stdout`/`stderr` (`L0–L1`), `L2` monotonic clock & CSPRNG (for 16-bit Transaction IDs), `L4` raw UDP and TCP sockets + socket deadlines.
- **Honor-System Guideline**: Construct and parse RFC 1035 wire packets, compression pointers, UDP retry, and TCP fallback directly in `dnsx` over raw `L4` sockets; do not call OS `getaddrinfo`, system DNS resolvers, or external `dns` libraries.

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
dns-wire query --server <HOST:PORT> --name <DOMAIN> [--type <RRTYPE>] [--timeout-ms <T>] [--retries <R>] [--tcp]
```
Default `--type A`, `--timeout-ms 400`, `--retries 2`. Missing `--server` or `--name`, invalid `--type` (supported: `A`, `AAAA`, `CNAME`, `TXT`, `MX`, `SRV`), or out-of-range `--timeout-ms` (`<= 0`) / `--retries` (`< 0`) → diagnostic to `stderr`, exit `2`.

### Wire Protocol Details (RFC 1035)
- **Header (12 bytes)**: `[ID:u16_be | Flags:u16_be | QDCOUNT:u16_be | ANCOUNT:u16_be | NSCOUNT:u16_be | ARCOUNT:u16_be]`.
  - Query sets `RD=1` (`Flags = 0x0100`), `QDCOUNT = 1`.
  - Response validation: verify `QR == 1` and `response.ID == query.ID` (ignore/reject mismatched Transaction IDs).
- **Name Encoding / Decompression**:
  - Labels encoded as `[len:u8 (1..63) | label_bytes...]` terminated by `0x00`.
  - Pointer `0b11xxxxxx yyyyyyyy` (`(b & 0xC0) == 0xC0`): 14-bit offset `((b & 0x3F) << 8) | next_byte`.
  - **Strict Loop & Bounds Guard**: reject any pointer pointing forward or into invalid bounds (`offset >= len(pkt)` or `offset < 12` header), any offset already visited in the current name decode, any label length `0x40..0xBF` (reserved tag), total decoded name length `> 255` bytes, or pointer jump count `> 64`.
- **Supported RDATA Formats**:
  - `A` (`1`): 4-byte IPv4 dotted quad `"1.2.3.4"`.
  - `AAAA` (`28`): 16-byte IPv6 colon-hex (canonical RFC 5952 or full lowercase hex; standardize on canonical RFC 5952 compressed lowercase hex e.g. `"2001:db8::1"`).
  - `CNAME` (`5`): decompressed domain name string (without trailing root dot, or `"."` for root).
  - `TXT` (`16`): concatenated `<len:u8><bytes>` strings inside RDATA (or array of strings; standardize on joined UTF-8/raw string or array of strings—let's emit array of strings `["v=spf1 ..."]` or joined string; let's specify exact JSON schema below!).
  - `MX` (`15`): `[pref:u16_be | exchange_name]` → `{"preference": P, "exchange": "..."}`.
  - `SRV` (`33`): `[prio:u16_be | weight:u16_be | port:u16_be | target_name]` → `{"priority": P, "weight": W, "port": Port, "target": "..."}`.
- **UDP Retry & `TC=1` TCP Fallback**:
  - Send query via UDP; wait up to `--timeout-ms`. On timeout, retry up to `--retries` times (total attempts `1 + retries`).
  - If UDP response has `TC == 1` (`Flags & 0x0200 != 0`) (or `--tcp` is passed): open TCP connection to `--server`, send `[len:u16_be | query_bytes]`, read `[resp_len:u16_be | resp_bytes]` across partial reads, decode and use the TCP response.

### Canonical JSON Output (`stdout`, exit `0`)
```json
{
  "id": 12345,
  "rcode": 0,
  "rcode_name": "NOERROR",
  "transport": "udp",
  "truncated_fallback": false,
  "question": {"name": "example.com", "type": "A"},
  "answers": [
    {"name": "example.com", "type": "A", "ttl": 300, "data": "93.184.216.34"}
  ]
}
```
- `rcode_name`: `"NOERROR"` (0), `"FORMERR"` (1), `"SERVFAIL"` (2), `"NXDOMAIN"` (3), `"NOTIMP"` (4), `"REFUSED"` (5), else `"RCODE_<N>"`.
- `answers` preserves response answer RR order (`[]` for `NXDOMAIN` or empty `ANCOUNT=0`).
- `TXT` `data`: array of character-strings `["txt1", "txt2"]`; `A`/`AAAA`/`CNAME` `data`: string; `MX`/`SRV` `data`: object shown above.

### Exit Codes
- `0`: Valid DNS response decoded (`NOERROR` or `NXDOMAIN` with valid packet).
- `1`: Malformed DNS packet, compression pointer loop/bounds error, truncated RDATA, ID mismatch, or all UDP/TCP attempts timed out/failed.
- `2`: Invalid CLI flags or unsupported RR type.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### Loop-Guarded DNS Name Decompression & UDP/TCP Resolver
```text
FUNCTION decode_dns_name(pkt: Bytes, start_off: int) -> Result<(String, next_off: int), Error>:
    off = start_off
    next_off = -1
    jumped = false
    visited = set()       // visited packet offsets for loop detection (DP-03!)
    jumps = 0
    labels = []
    total_len = 0

    LOOP:
        IF off >= len(pkt): RETURN Err("oob_offset")
        tag = pkt[off]
        IF tag == 0:
            IF NOT jumped: next_off = off + 1
            BREAK
        IF (tag & 0xC0) == 0xC0:
            IF off + 1 >= len(pkt): RETURN Err("truncated_pointer")
            ptr = ((tag & 0x3F) << 8) | pkt[off + 1]
            IF ptr < 12 OR ptr >= len(pkt): RETURN Err("invalid_ptr_target")
            IF ptr IN visited: RETURN Err("pointer_loop")
            add(visited, ptr)
            jumps += 1
            IF jumps > 64: RETURN Err("pointer_hop_limit")
            IF NOT jumped: next_off = off + 2
            jumped = true
            off = ptr
            CONTINUE
        IF (tag & 0xC0) != 0:
            RETURN Err("invalid_label_tag")
        // Normal label of length 1..63
        llen = int(tag)
        IF off + 1 + llen > len(pkt): RETURN Err("truncated_label")
        total_len += llen + 1
        IF total_len > 255: RETURN Err("name_too_long")
        push(labels, string(pkt[off + 1 .. off + 1 + llen]))
        off += 1 + llen

    RETURN Ok((join(labels, "."), next_off))
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `a_aaaa_cname_txt_mx_srv_decode` | Queries mock dual-stack DNS for all 6 RR types (`A`, `AAAA`, `CNAME`, `TXT`, `MX`, `SRV`) including multi-hop chained compression pointers and `NXDOMAIN` | `CanonicalJSON` |
| `conformance` | `udp_drop_retry_and_tc_tcp_fallback` | Mock server silently drops the 1st UDP packet (verifies retry succeeds on 2nd), then returns `TC=1` on a large multi-record response triggering automatic 2-byte length-prefixed TCP fallback (`truncated_fallback: true`) | `CanonicalJSON` |
| `adversarial` | `pointer_loops_and_malformed_packets` | Injects 5 malformed wire packets: (1) self-pointing `0xC0 0x0C` loop, (2) 2-node mutual pointer loop, (3) out-of-bounds pointer, (4) truncated RDATA, (5) `RDLength` overflowing packet → all exit `1` in `< 1s` with non-empty `stderr`, zero hangs/panics | `ExitAndNonEmptyStderr` |
| `adversarial` | `udp_total_timeout_and_cli_errors` | Unresponsive server exhausting retries → exit `1`; invalid `--type` / missing `--server` → exit `2` | `ExitAndNonEmptyStderr` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_chained_compression_and_large_tcp` | `N=20` vs `10N=200` TCP DNS responses each carrying 100 compressed RR answers across chained labels | 100% exact `CanonicalJSON` answers, `ScalingRatio <= 25.0`, `PeakRSS <= M_base + 32 MiB`, timeout `30s` | `DP-03`, `DP-05`, `DP-08` |

---

## 6. Stdlib Reuse Contract (`dnsx`)

Export from `dnsx` for `#52–#100`:
- `EncodeQuery(id uint16, name string, qtype uint16) ([]byte, error)` & `DecodeMessage(pkt []byte) (Message, error)` (`reused by #53, #57`).
- `Resolve(serverAddr, name string, qtype uint16, opts ResolveOpts) (Message, error)` (`reused by #53`).
