# Challenge #02: Strict RFC 3629 UTF-8 Validator & Sanitizer (`utf8check`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#02` / `utf8check` |
| **Stage** | Stage 1 — Bootstrap, UTF-8 Text & Core CLI Foundations (`#01–#10`) |
| **Host Primitive Tier** | `L0` (Minimal Compute & Standard Byte Streams ONLY) |
| **Harness Mode** | `cli-stdio` |
| **Primary Breakthrough** | Strict separation of raw bytes (`u8`) vs Unicode scalar values (`U+0000..U+10FFFF`), bit-level RFC 3629 state machine, and maximal-subpart resynchronization |
| **Design Pressures** | `DP-02` (UTF-8 vs raw bytes, UTF-16 surrogates, overlong encodings), `DP-06` (Cross-chunk streaming without loading entire file) |
| **Contributes Stdlib** | `utf8x` — Strict RFC 3629 UTF-8 decoder, encoder, validator & streaming sanitizer |
| **Reuses Stdlib** | `#01` (`coreio`) |

---

## 1. Objective & Real-World Utility

Build `utf8check`, a zero-argument streaming UTF-8 validator and sanitizer that reads arbitrary raw bytes from `stdin`, copies valid UTF-8 sequences verbatim to `stdout`, replaces every ill-formed byte sequence with `U+FFFD` (`0xEF 0xBF 0xBD`) using the normative **Unicode Standard Maximal Subpart** rule, and reports exact stream statistics to `stderr`.

This establishes `utf8x`, the language's core text-decoding module used by virtually every parser and tool from `#03` onward.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L0` only)**: Raw byte `stdin`/`stdout`/`stderr`, `exit`, heap allocation, bitwise/integer ops. Zero `argv`, `env`, or FS primitives required.
- **Honor-System Guideline**: Implement the RFC 3629 byte-range DFA and maximal-subpart logic yourself rather than delegating to `unicode/utf8`, ICU, or host string-decode fallbacks.

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
utf8check
```
Takes **zero CLI arguments** (pure `L0`).

### Exact RFC 3629 / Unicode Table 3-7 Validity Ranges
A byte sequence is valid UTF-8 if and only if it matches one of the 9 rows of **Unicode Standard Table 3-7 (Well-Formed UTF-8 Byte Sequences)**:

| Code Point Range | Byte 1 | Byte 2 | Byte 3 | Byte 4 |
| :--- | :--- | :--- | :--- | :--- |
| `U+0000..U+007F` | `00..7F` | — | — | — |
| `U+0080..U+07FF` | `C2..DF` | `80..BF` | — | — |
| `U+0800..U+0FFF` | `E0` | `A0..BF` | `80..BF` | — |
| `U+1000..U+CFFF` | `E1..EC` | `80..BF` | `80..BF` | — |
| `U+D000..U+D7FF` | `ED` | `80..9F` | `80..BF` | — |
| `U+E000..U+FFFF` | `EE..EF` | `80..BF` | `80..BF` | — |
| `U+10000..U+3FFFF` | `F0` | `90..BF` | `80..BF` | `80..BF` |
| `U+40000..U+FFFFF` | `F1..F3` | `80..BF` | `80..BF` | `80..BF` |
| `U+100000..U+10FFFF` | `F4` | `80..8F` | `80..BF` | `80..BF` |

*(Notice this automatically rejects all overlong encodings `C0`/`C1`/`E0 80..9F`/`F0 80..8F`, all UTF-16 surrogates `ED A0..BF` = `U+D800..U+DFFF`, and all code points above `U+10FFFF` including `F4 90..BF` and `F5..FF`.)*

### Exact Maximal-Subpart Replacement Rule (`stdout`)
- Valid sequence: emit its exact bytes to `stdout`, increment `chars` by `1`.
- Ill-formed sequence: consume the **maximal subpart** (longest prefix matching the start of a legal Table 3-7 sequence, or 1 byte if Byte 1 itself cannot start any legal sequence), emit **`0xEF 0xBF 0xBD`** (`U+FFFD`) to `stdout`, increment `chars` by `1`, increment `invalid` by `1`, and **immediately resume decoding at the next unread byte** (do NOT swallow a valid following starter byte!).
- Concrete illustrations:
  - `C0 AF` (2-byte overlong `/`): `C0` cannot start any legal sequence → 1-byte subpart `C0` → `U+FFFD`; `AF` is an unexpected continuation byte → 1-byte subpart `AF` → `U+FFFD` (total `invalid=2`).
  - `E0 80 AF` (3-byte overlong `/`): `E0` requires Byte 2 in `A0..BF`, so `80` fails immediately → `E0` → `U+FFFD`, `80` → `U+FFFD`, `AF` → `U+FFFD` (total `invalid=3`).
  - `ED A0 80` (surrogate `U+D800`): `ED` requires Byte 2 in `80..9F` → `ED` → `U+FFFD`, `A0` → `U+FFFD`, `80` → `U+FFFD` (total `invalid=3`).
  - `F0 90 80 41` (truncated 4-byte sequence followed by `'A'`): `F0 90 80` IS a valid 3-byte prefix of a 4-byte sequence, then `41` (`'A'`) is not `80..BF` → all 3 bytes `F0 90 80` form ONE maximal subpart → ONE `U+FFFD`, then `'A'` decodes normally (`stdout = "\uFFFDA"`, `invalid=1`, `chars=2`).
  - `E2 82` at EOF: valid 2-byte prefix truncated by EOF → ONE `U+FFFD` (`invalid=1`, `chars=1`).

### Exact `stderr` Metric Line
Always emit exactly one ASCII line terminated by `\n`:
```text
bytes=<B> chars=<C> lines=<L> invalid=<I>\n
```
- `bytes`: total raw bytes read from `stdin`.
- `chars`: total Unicode scalar values emitted to `stdout` (valid decoded scalars + emitted `U+FFFD` replacements).
- `lines`: exact count of `0x0A` (`\n`) bytes in `stdin` (matches POSIX `wc -l`).
- `invalid`: exact count of maximal-subpart invalid sequences replaced.

### Exit Codes
- `0`: Input was 100% valid UTF-8 (`invalid == 0`), including empty input (`bytes=0 chars=0 lines=0 invalid=0`).
- `1`: Input contained one or more invalid UTF-8 sequences (`invalid > 0`) — note sanitized output and `stderr` summary are STILL emitted completely before exiting `1`!

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

Streaming byte-by-byte Table 3-7 DFA with zero cross-chunk bugs:

```text
STRUCT DecoderState:
    pending_buf: byte[4]
    pending_len: int      // 0..3 bytes currently buffered
    need_total:  int      // 0 (ground state) or 2, 3, 4
    min_next:    byte     // lower bound for next continuation byte
    max_next:    byte     // upper bound for next continuation byte

FUNCTION emit_fffd(out, stats):
    out.write([0xEF, 0xBF, 0xBD])
    stats.chars   += 1
    stats.invalid += 1

FUNCTION feed_byte(st: DecoderState, b: byte, out, stats):
    stats.bytes += 1
    IF b == 0x0A: stats.lines += 1

    // Step 1: If we are mid-sequence, validate continuation byte b
    IF st.need_total > 0:
        IF b >= st.min_next AND b <= st.max_next:
            st.pending_buf[st.pending_len] = b
            st.pending_len += 1
            st.min_next = 0x80
            st.max_next = 0xBF
            IF st.pending_len == st.need_total:
                out.write(st.pending_buf[0 .. st.need_total])
                stats.chars   += 1
                st.pending_len = 0
                st.need_total  = 0
            RETURN
        ELSE:
            // Current pending_buf[0..pending_len] is one maximal subpart!
            emit_fffd(out, stats)
            st.pending_len = 0
            st.need_total  = 0
            // Fall through to re-process byte b from ground state!

    // Step 2: Ground state classification (Unicode Table 3-7)
    IF b <= 0x7F:
        out.write_byte(b)
        stats.chars += 1
    ELSE IF b >= 0xC2 AND b <= 0xDF:
        start_seq(st, b, need=2, min2=0x80, max2=0xBF)
    ELSE IF b == 0xE0:
        start_seq(st, b, need=3, min2=0xA0, max2=0xBF)
    ELSE IF (b >= 0xE1 AND b <= 0xEC) OR (b >= 0xEE AND b <= 0xEF):
        start_seq(st, b, need=3, min2=0x80, max2=0xBF)
    ELSE IF b == 0xED:
        start_seq(st, b, need=3, min2=0x80, max2=0x9F)   // reject surrogates
    ELSE IF b == 0xF0:
        start_seq(st, b, need=4, min2=0x90, max2=0xBF)
    ELSE IF b >= 0xF1 AND b <= 0xF3:
        start_seq(st, b, need=4, min2=0x80, max2=0xBF)
    ELSE IF b == 0xF4:
        start_seq(st, b, need=4, min2=0x80, max2=0x8F)   // reject > U+10FFFF
    ELSE:
        // 0x80..0xC1 or 0xF5..0xFF: illegal lead byte (1-byte maximal subpart)
        emit_fffd(out, stats)

FUNCTION finish(st: DecoderState, out, stats):
    IF st.pending_len > 0:
        emit_fffd(out, stats)   // truncated sequence at EOF = 1 maximal subpart
        st.pending_len = 0
        st.need_total  = 0
```

> Notice why this DFA is rock-solid: a 4-byte emoji split across a 32 KB `read()` boundary works automatically because `DecoderState` persists across chunk calls!

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `empty` | `""` → stdout `""`, stderr `bytes=0 chars=0 lines=0 invalid=0\n`, exit `0` | `ExactBytes` + `ExactUTF8Metrics` |
| `smoke` | `valid_multibyte` | ASCII + Latin `é` (2B) + CJK `汉字` (3B) + Emoji `🚀` (4B) + `\x00` NUL byte; exit `0` | `ExactBytes` + `ExactUTF8Metrics` |
| `conformance` | `boundary_scalars` | Exact min/max of each byte length (`U+0000`, `U+007F`, `U+0080`, `U+07FF`, `U+0800`, `U+D7FF`, `U+E000`, `U+FFFF`, `U+10000`, `U+10FFFF`); exit `0` | `ExactBytes` + `ExactUTF8Metrics` |
| `conformance` | `overlong_vectors` | Markus Kuhn §4 overlongs (`C0 AF`, `E0 80 AF`, `F0 80 80 AF`, `C1 BF`, `E0 9F BF`, `F0 8F BF BF`); exit `1` | `ExactBytes` + `ExactUTF8Metrics` |
| `conformance` | `surrogates_and_oob` | Markus Kuhn §5 surrogates (`ED A0 80`, `ED BF BF`, paired `ED A0 80 ED B0 80`) & out-of-range (`F4 90 80 80`, `F5 80 80 80`, `FE`, `FF`); exit `1` | `ExactBytes` + `ExactUTF8Metrics` |
| `adversarial` | `truncated_and_resync` | Truncated 2/3/4-byte prefixes followed immediately by valid ASCII/emoji (`F0 90 80 41`, `E2 82` at EOF, lone continuation `80 80`); exit `1` | `ExactBytes` + `ExactUTF8Metrics` |
| `adversarial` | `chunk_boundary_split` | 4-byte emojis positioned directly across offsets `4095`, `8191`, `32767`, `65535`; exit `0` | `ExactBytes` + `ExactUTF8Metrics` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_rss_32mb` | 32 MB mixed valid UTF-8 + injected invalid bytes | `PeakRSS <= M_base + 24 MiB`, timeout `30s` | `DP-06` (streaming bounded RAM) |
| `stress_scaling` | $N = 1\text{ MB}$ vs $10N = 10\text{ MB}$ UTF-8 stream | `ScalingRatio <= 15.0`, timeout `30s` | `DP-01` & `DP-02` (linear decoding) |

---

## 6. Stdlib Reuse Contract (`utf8x`)

Export from `utf8x` for `#03–#100`:
- `DecodeNext(bytes []byte) (rune u32, width int, valid bool)` (maximal-subpart aware)
- `EncodeRune(r u32, dst []byte) int`
- `Validate(bytes []byte) bool`
- `RuneCount(bytes []byte) int`
- `StreamSanitizer` (chunk-boundary-safe RFC 3629 DFA state machine)
