# Challenge #60: BitTorrent BEP 3 Peer Wire Client & Piece Verifier (`bittorrent-peer`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#60` / `bittorrent-peer` |
| **Stage** | Stage 6 — Networking, Wire Protocols & Secure Channels (`#51–#60`, Stage 6 Capstone → **`Progress = 60`**) |
| **Host Primitive Tier** | `L1+L4+L5` (`L1` random-offset file read/write `seek`/`pread`/`pwrite`; `L4` multi-peer inbound/outbound TCP sockets; `L5` concurrent peer scheduler & block request pipeline) |
| **Harness Mode** | `net-protocol` + `fs-sandbox` |
| **Primary Breakthrough** | **BitTorrent BEP 3 Swarm Client & Seeder**: canonical byte-sorted Bencode codec + `info_hash` (`#55 wsx.SHA1Sum`), HTTP Tracker announce (`#53`), **BEP 3 Peer Wire protocol state machine** (`handshake`/`bitfield`/`choke`/`unchoke`/`interested`/`have`/`request`/`piece`), concurrent **16 KiB block pipelining across multiple peers** with disconnect block re-queueing, **per-piece SHA-1 verification with Byzantine peer banning** (isolating poisoned pieces), sparse out-of-order disk assembly, and full seeding capability |
| **Design Pressures** | `DP-07` (5 concurrent peers with mid-transfer disconnects releasing claimed blocks cleanly so the last piece never stalls, plus zero leaked sockets/FDs), `DP-09` (Multi-peer block pipelining & concurrent upload/download scheduling), `DP-10` (Byzantine malicious seeder poisoning Piece #2 detected via SHA-1, dropped, banned, and re-fetched from honest peers!) |
| **Contributes Stdlib** | `btx` — Canonical Bencode codec, `.torrent` metainfo parser, BEP 3 Peer Wire protocol engine, multi-peer block scheduler, and verified piece assembler |
| **Reuses Stdlib** | `#06` (`sortx`), `#12` (`clispec`), `#24` (`cborx`), `#53` (`httpclientx`), `#55` (`wsx`) |

---

## 1. Objective & Real-World Utility

Build `bittorrent-peer`, the **Stage 6 Capstone (`Progress = 60`)** implementing a complete offline-swarm **BitTorrent BEP 3** downloader and seeder (`btx`). Reading a `.torrent` metainfo file, `bittorrent-peer` parses Bencode dictionaries with canonical byte-sorted key encoding to compute the exact 20-byte `info_hash` (`#55 wsx.SHA1Sum`), announces to an HTTP Tracker (`#53 httpclientx`), connects concurrently to multiple peers, pipelines 16 KiB block requests (`request`/`piece`), verifies every completed piece against its SHA-1 hash—rejecting and banning any peer that supplied poisoned data—writes verified pieces at exact file offsets, and serves completed pieces as a leech-ready seeder (`seed` mode or `--seed-listen`).

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L1+L4+L5`)**: `argv`, `stdin`/`stdout`/`stderr`, random-offset regular file I/O (`seek`/`pread`/`pwrite`) (`L1`), `L2` CSPRNG (for 20-byte `peer_id`), `L4` inbound/outbound TCP sockets, `L5` concurrent peer loops & timeouts.
- **Honor-System Guideline**: Implement Bencode parsing/canonical encoding, `info_hash` calculation (`#55 wsx.SHA1Sum`), BEP 3 Peer Wire framing, multi-peer block pipelining, Byzantine peer isolation, and disk assembly yourself in `btx`; do not call external BitTorrent or Bencode libraries.

---

## 3. Exact CLI & Wire Contract

### Invocation & Lifecycle
```text
bittorrent-peer bencode-hash <TORRENT_FILE>
bittorrent-peer download --torrent <TORRENT_FILE> --out <OUT_FILE> [--tracker <URL>] [--listen <HOST:PORT>] [--timeout-ms <T>]
bittorrent-peer seed     --torrent <TORRENT_FILE> --file <DATA_FILE> --listen <HOST:PORT> [--tracker <URL>]
```
Invalid flags or missing required files → diagnostic to `stderr`, exit `2` / `1`.
- **`seed` mode** (and `download` when `--listen 127.0.0.1:0` is passed): prints **`READY 127.0.0.1:<port>\n`** (flushed) to `stdout` after binding TCP listener and responds gracefully to **stdin EOF** OR **`SIGTERM`/`SIGINT`** by closing sockets and exiting **`0`**.

### BEP 3 Protocol & Fault-Tolerance Rules
1. **Canonical Bencode & `info_hash`**:
   - Integers `i<num>e` (reject leading zeros `i03e`, `-0`, non-digits), byte strings `<len>:<bytes>` (negative len or truncated → error), lists `l...e`, dicts `d...e` (keys MUST be byte strings; canonical encoding sorts keys strictly ASC by raw byte order via `#06 sortx`!).
   - `info_hash = SHA1Sum(bencode_canonical_bytes(metainfo["info"]))` (`#55 wsx.SHA1Sum`).
2. **HTTP Tracker Announce (`#53`)**:
   - Send `GET <announce>?info_hash=<pct>&peer_id=<pct>&port=<p>&uploaded=0&downloaded=0&left=<L>&compact=1` (using `#07`/`#53` URL percent-encoding for raw 20-byte `info_hash` & `peer_id`).
   - Support both BEP 23 compact peer list (`peers` byte string of `6 * N` bytes `[ip:4B | port:u16_be]`) and dictionary peer list (`[{"ip":..., "port":...}]`).
3. **BEP 3 Peer Wire Framing**:
   - Handshake (`68` bytes): `[19 | "BitTorrent protocol" | 8 reserved zero bytes | info_hash:20B | peer_id:20B]`. Verify received `info_hash == expected` (else close!).
   - Messages: `[len:u32_be | id:u8 | payload...]` (`len==0` keep-alive; `0=choke, 1=unchoke, 2=interested, 3=not_interested, 4=have(u32), 5=bitfield(bytes), 6=request(idx,begin,len), 7=piece(idx,begin,data), 8=cancel(idx,begin,len)`).
   - Send `interested` upon receiving peer `bitfield`/`have`; pipeline up to `8` outstanding `16384`-byte `request` blocks once `unchoke`d.
4. **Byzantine Piece Verification & Peer Isolation (`DP-10`)**:
   - Track which peer supplied each 16 KiB block of an in-progress piece.
   - Once all blocks of piece `P` arrive, compute `SHA1Sum(piece_bytes)` and compare with `info.pieces[P*20 .. (P+1)*20]`.
   - **If SHA-1 mismatches**:
     - Do **NOT** write piece `P` to disk!
     - Mark all contributor peer(s) for piece `P` (or identify the single/suspect contributor and ban that peer ID/address from further requests) so honest peers re-download piece `P` cleanly!
     - Reset piece `P`'s blocks to `unclaimed` so another peer fetches them.
5. **Disconnect Recovery & Sparse Disk Assembly (`DP-07`)**:
   - If a peer disconnects mid-piece, immediately release all its in-flight claimed blocks back to `unclaimed` so no piece ever stalls!
   - Write verified pieces directly at `offset = piece_index * piece_length` into `--out` (pre-sized or random-offset `seek`+`write`+`fsync`), emit Canonical JSON summary to `stdout`, exit `0`:
     `{"ok":true,"info_hash":"<40-hex>","pieces":N,"bytes":B,"sha256":"<64-hex>","banned_peers":K}`

### Exit Codes
- `0`: Download verified complete (`download`), `bencode-hash` succeeded, or graceful shutdown (`seed`).
- `1`: Tracker error, all peers failed/banned leaving torrent incomplete, malformed `.torrent`, or file I/O error.
- `2`: Invalid CLI subcommand or flags.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### Multi-Peer Block Scheduler, Disconnect Recovery & SHA-1 Poison Guard
```text
STRUCT PieceState {
    index: int
    total_len: int
    blocks: Array<BlockState>    // each 16 KiB (last block may be smaller)
    verified: bool
}

// BlockState: { status: FREE | INFLIGHT | DONE, peer_id: PeerKey, data: Bytes }

FUNCTION assign_blocks_to_peer(swarm: &Swarm, peer: &PeerConn):
    IF peer.choked OR peer.banned: RETURN
    WHILE len(peer.inflight) < PIPELINE_DEPTH:
        blk = find_next_free_block(swarm, peer.bitfield)
        IF blk == NONE:
            // Endgame fallback: if no FREE block, steal an INFLIGHT block from a slower/stalled peer
            blk = find_endgame_block(swarm, peer.bitfield, exclude=peer.id)
            IF blk == NONE: BREAK
        blk.status = INFLIGHT
        blk.owner  = peer.id
        push(peer.inflight, (blk.piece_idx, blk.begin, blk.len))
        send_request(peer, blk.piece_idx, blk.begin, blk.len)

FUNCTION on_piece_block(swarm: &Swarm, peer: &PeerConn, piece_idx, begin, data):
    p = &swarm.pieces[piece_idx]
    IF p.verified: RETURN
    b = find_block(p, begin)
    IF b == NONE OR len(data) != b.len: RETURN
    b.data = copy(data)
    b.status = DONE
    b.contributor = peer.id
    remove_inflight(peer, piece_idx, begin)

    IF all_blocks_done(p):
        assembled = concat_blocks(p)
        IF wsx.SHA1Sum(assembled) == swarm.expected_sha1(piece_idx):
            pwrite_all(swarm.out_file, piece_idx * swarm.piece_len, assembled)
            p.verified = true
            swarm.verified_count += 1
            broadcast_have_if_seeding(swarm, piece_idx)
        ELSE:
            // DP-10: Poisoned piece! Ban contributing peer(s) and reset piece blocks to FREE!
            FOR blk IN p.blocks:
                ban_peer(swarm, blk.contributor)
                blk.status = FREE; blk.data = []
            swarm.banned_count += 1

FUNCTION on_peer_disconnect(swarm: &Swarm, peer: &PeerConn):
    // DP-07: Immediately release every INFLIGHT block owned by the dropped peer!
    FOR (p_idx, begin, _) IN peer.inflight:
        b = find_block(&swarm.pieces[p_idx], begin)
        IF b != NONE AND b.status == INFLIGHT AND b.owner == peer.id:
            b.status = FREE
    close(peer.conn)
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `bencode_canonical_infohash_and_clean_download` | Verifies canonical byte-sorted Bencode `info_hash` + clean download from local HTTP Tracker & single honest seeder, matching source file SHA-256 | `AllOf` (`CanonicalJSON` + `CustomFunc` file SHA-256) |
| `conformance` | `poisoned_peer_ban_and_50pct_disconnect` | Offline swarm with 1 local HTTP Tracker + 3 mock seeders: Seeder A poisons Piece #2 with corrupt bytes (must be banned!), Seeder B disconnects at 50% (blocks cleanly re-queued!), Seeder C completes download → bit-exact file SHA-256 | `AllOf` (`CanonicalJSON` + `CustomFunc`) |
| `conformance` | `seed_mode_uploads_to_fresh_leecher` | Terminates all 3 mock seeders, starts `bittorrent-peer seed` serving the downloaded file, and verifies an independent reference leecher downloads the complete file bit-for-bit | `CustomFunc` |
| `adversarial` | `malformed_bencode_and_mismatched_infohash` | Non-canonical Bencode dict order, leading-zero integer `i01e`, peer handshake with wrong `info_hash`, or all peers banning → clean rejection / exit `1` | `ExitAndNonEmptyStderr` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_swarm_2mb_multi_peer_faults` | `N=256 KB` (8 pieces) vs `10N=2.5 MB` (80 pieces) across 4 concurrent seeders (including 1 poisoned seeder + 1 mid-transfer disconnect) | 100% exact downloaded file SHA-256, `ScalingRatio <= 25.0`, `PeakRSS <= M_base + 48 MiB`, timeout `45s` | `DP-07`, `DP-09`, `DP-10` |

---

## 6. Stdlib Reuse Contract (`btx`)

Export from `btx` for `#61–#100`:
- `DecodeBencode`, `EncodeBencodeCanonical`, `ParseTorrent`.
- `Download(opts DownloadOpts) (DownloadStats, error)` & `Seeder` (`Serve`).
