# Challenge #18: Unicode UAX #29 Grapheme Segmenter & East-Asian Width Formatter (`grapheme-fmt`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#18` / `grapheme-fmt` |
| **Stage** | Stage 2 — Structured Data, Streaming Markup, Diagnostics & Clock (`#11–#20`) |
| **Host Primitive Tier** | `L1` (`argv`, regular file I/O; Honor System allows embedding static Unicode UCD range tables) |
| **Harness Mode** | `cli-stdio` + `fs-sandbox` |
| **Primary Breakthrough** | Compact binary-search sorted Unicode property interval tables, UAX #29 Extended Grapheme Cluster state machine (GB1–GB13), UAX #11 East Asian display width (`wcwidth`), and grapheme-safe terminal wrapping/truncation/table alignment |
| **Design Pressures** | `DP-02` (Bytes ≠ Codepoints ≠ Grapheme Clusters ≠ Display Columns), `DP-01` ($O(\log R)$ binary search over range tables vs $O(R)$ linear scan) |
| **Contributes Stdlib** | `unicodex` — Extended Grapheme Cluster iterator, `GraphemeWidth`/`StringWidth`, width-aware truncation & wrapping (directly reused by `#19 errdiag` and `#81` PTY editor!) |
| **Reuses Stdlib** | `#01` (`coreio`), `#02` (`utf8x`), `#12` (`clispec`) |

---

## 1. Objective & Real-World Utility

Build `grapheme-fmt`, a Unicode-aware text segmentation and terminal formatting utility/library (`unicodex`). Naive string slicing by byte or codepoint corrupts accented letters (`e` + U+0301), splits Hangul Jamo syllables, tears country flag pairs (`🇺🇸`) in half, shreds Emoji ZWJ families (`👨‍👩‍👧‍👦`), and misaligns CJK terminal columns. This challenge pins **Unicode 15.0.0** (`UAX #29` GB1–GB13 + `UAX #11` East Asian Width) so every programming language agrees 100% on every boundary and column width.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L1`)**: `argv`, `stdin`/`stdout`/`stderr`, regular file read, `exit`.
- **Honor-System Guideline (Static Data vs. Code)**: Embedding or pre-generating **static read-only range tables** from Unicode 15.0.0 (`GraphemeBreakProperty.txt`, `emoji-data.txt`, `EastAsianWidth.txt`) — or directly encoding the pinned Unicode 15.0.0 core property ranges specified in §3 below — is **explicitly allowed** (specification tables are static data, not external code). Implement the binary-search lookup, UAX #29 GB1–GB13 state machine, width rules, and line/table formatters in `unicodex` yourself; do not call `libicu`, `Intl.Segmenter`, Python `unicodedata`/`grapheme`, or third-party `runewidth`/`unicode-width` libraries.

---

## 3. Exact CLI & Pinned Unicode 15.0.0 Contract

### Invocation
```text
grapheme-fmt <subcommand> [FLAGS] [FILE]
```
If `FILE` is omitted or `-`, read UTF-8 input from `stdin`. Invalid UTF-8 input → diagnostic to `stderr`, exit `1`.

### Pinned Unicode 15.0.0 UAX #29 Rules (GB1–GB13)
Every Unicode scalar value `cp` is assigned a `Grapheme_Cluster_Break` property (`CR`, `LF`, `Control`, `Extend`, `ZWJ`, `Regional_Indicator`, `Prepend`, `SpacingMark`, `L`, `V`, `T`, `LV`, `LVT`, `Other`) and a boolean `Extended_Pictographic`:
- **Exact Algorithmic Ranges** (zero table bloat):
  - `CR = U+000D`, `LF = U+000A`, `ZWJ = U+200D`.
  - `Regional_Indicator`: `U+1F1E6..U+1F1FF`.
  - Hangul Syllables `U+AC00..U+D7A3`: `LV` if `(cp - 0xAC00) % 28 == 0`, else `LVT`.
  - Hangul Jamo: `L` = `[U+1100..U+115F, U+A960..U+A97C]`; `V` = `[U+1160..U+11A7, U+D7B0..U+D7C6]`; `T` = `[U+11A8..U+11FF, U+D7CB..U+D7FB]`.
- **Sorted Range Tables (Unicode 15.0.0)** — implement via binary search over sorted `[lo, hi]` intervals:
  - `Control`: `U+0000..U+0009`, `U+000B..U+000C`, `U+000E..U+001F`, `U+007F..U+009F`, `U+00AD`, `U+061C`, `U+200B`, `U+200E..U+200F`, `U+2028..U+202E`, `U+2060..U+206F`, `U+FEFF`, `U+FFF0..U+FFFB` (full Unicode 15.0.0 `Control` table also accepted).
  - `Extend`: Combining Diacritical Marks (`U+0300..U+036F`), Combining Diacritical Extended/Supplement/Symbols/Half-Marks (`U+1AB0..U+1AFF`, `U+1DC0..U+1DFF`, `U+20D0..U+20FF`, `U+FE20..U+FE2F`), Variation Selectors (`U+FE00..U+FE0F`, `U+E0100..U+E01EF`), Emoji Skin-Tone Modifiers (`U+1F3FB..U+1F3FF`), Tag Characters (`U+E0020..U+E007F`), Hiragana/Katakana Voicing Marks (`U+3099..U+309A`), Arabic/Hebrew/Devanagari/Thai non-spacing marks (`U+0591..U+05BD`, `U+05BF`, `U+05C1..U+05C2`, `U+05C4..U+05C5`, `U+05C7`, `U+0610..U+061A`, `U+064B..U+065F`, `U+0670`, `U+093C`, `U+0941..U+0948`, `U+094D`, `U+0E31`, `U+0E34..U+0E3A`, `U+0E47..U+0E4E`), `U+200C` (ZWNJ) (full Unicode 15.0.0 `Extend` table also accepted).
  - `SpacingMark`: Devanagari/Bengali/Tamil/etc. spacing combining marks (`U+0903`, `U+093B`, `U+093E..U+0940`, `U+0949..U+094C`, `U+094E..U+094F`, `U+0982..U+0983`, `U+09BE..U+09C0`, `U+0BBE..U+0BBF`, `U+0BC1..U+0BC2`, `U+0BC6..U+0BC8`, `U+0BCA..U+0BCC`) (full Unicode 15.0.0 `SpacingMark` table also accepted).
  - `Prepend`: `U+0600..U+0605`, `U+06DD`, `U+070F`, `U+0890..U+0891`, `U+08E2`, `U+110BD`, `U+110CD` (full Unicode 15.0.0 `Prepend` table also accepted).
  - `Extended_Pictographic`: Unicode 15.0.0 pictographs (`U+00A9`, `U+00AE`, `U+203C`, `U+2049`, `U+2122`, `U+2139`, `U+2194..U+2199`, `U+21A9..U+21AA`, `U+231A..U+231B`, `U+2328`, `U+23CF`, `U+23E9..U+23F3`, `U+23F8..U+23FA`, `U+24C2`, `U+25AA..U+25AB`, `U+25B6`, `U+25C0`, `U+25FB..U+25FE`, `U+2600..U+27BF`, `U+2934..U+2935`, `U+2B05..U+2B07`, `U+2B1B..U+2B1C`, `U+2B50`, `U+2B55`, `U+3030`, `U+303D`, `U+3297`, `U+3299`, `U+1F000..U+1FAFF`).
- **Boundary Rules Applied in Exact Order** (`×` = do not break, `÷` = break):
  - `GB1`: `sot ÷ Any`; `GB2`: `Any ÷ eot`
  - `GB3`: `CR × LF`
  - `GB4`: `(Control | CR | LF) ÷`
  - `GB5`: `÷ (Control | CR | LF)`
  - `GB6`: `L × (L | V | LV | LVT)`
  - `GB7`: `(LV | V) × (V | T)`
  - `GB8`: `(LVT | T) × T`
  - `GB9`: `× (Extend | ZWJ)`
  - `GB9a`: `× SpacingMark`
  - `GB9b`: `Prepend ×`
  - `GB11`: `\p{Extended_Pictographic} Extend* ZWJ × \p{Extended_Pictographic}`
  - `GB12`/`GB13`: `sot (RI RI)* RI × RI` and `[^RI] (RI RI)* RI × RI` (pair RIs two at a time!)
  - `GB999`: `Any ÷ Any`
- *(All conformance test vectors use codepoints whose Unicode 15.0.0 classifications agree identically between both the compact core table above and the full UCD 15.0.0 files.)*

### Pinned Terminal Display Width Rules (`GraphemeWidth(cluster)`)
1. **Controls / CRLF**: If first codepoint is `CR`, `LF`, or `Control` → width **`0`**.
2. **Regional Indicator Pair** (exactly 2 `RI` codepoints, e.g., `🇺🇸`) → width **`2`**; single unpaired `RI` → width **`1`**.
3. **Emoji / `Extended_Pictographic` Cluster**:
   - If cluster contains `U+FE0F` (VS16) → width **`2`**.
   - Else if cluster contains `U+FE0E` (VS15) → width **`1`**.
   - Else if cluster contains `ZWJ` (`U+200D`) joining `Extended_Pictographic` OR first codepoint has `Emoji_Presentation=Yes` (including `U+231A..U+231B`, `U+23E9..U+23EC`, `U+23F0`, `U+23F3`, `U+25FD..U+25FE`, `U+2614..U+2615`, `U+2648..U+2653`, `U+267F`, `U+2693`, `U+26A1`, `U+26AA..U+26AB`, `U+26BD..U+26BE`, `U+26C4..U+26C5`, `U+26CE`, `U+26D4`, `U+26EA`, `U+26F2..U+26F3`, `U+26F5`, `U+26FA`, `U+26FD`, `U+2705`, `U+270A..U+270B`, `U+2728`, `U+274C`, `U+274E`, `U+2753..U+2755`, `U+2757`, `U+2795..U+2797`, `U+27B0`, `U+27BF`, `U+2B1B..U+2B1C`, `U+2B50`, `U+2B55`, `U+1F004`, `U+1F0CF`, `U+1F18E`, `U+1F191..U+1F19A`, `U+1F201`, `U+1F21A`, `U+1F22F`, `U+1F232..U+1F236`, `U+1F238..U+1F23A`, `U+1F250..U+1F251`, `U+1F300..U+1F320`, `U+1F32D..U+1F335`, `U+1F337..U+1F37C`, `U+1F37E..U+1F393`, `U+1F3A0..U+1F3CA`, `U+1F3CF..U+1F3D3`, `U+1F3E0..U+1F3F0`, `U+1F3F4`, `U+1F3F8..U+1F43E`, `U+1F440`, `U+1F442..U+1F4FC`, `U+1F4FF..U+1F53D`, `U+1F54B..U+1F54E`, `U+1F550..U+1F567`, `U+1F57A`, `U+1F595..U+1F596`, `U+1F5A4`, `U+1F5FB..U+1F64F`, `U+1F680..U+1F6C5`, `U+1F6CC`, `U+1F6D0..U+1F6D2`, `U+1F6D5..U+1F6D7`, `U+1F6DC..U+1F6DF`, `U+1F6EB..U+1F6EC`, `U+1F6F4..U+1F6FC`, `U+1F7E0..U+1F7EB`, `U+1F7F0`, `U+1F90C..U+1F93A`, `U+1F93C..U+1F945`, `U+1F947..U+1F9FF`, `U+1FA70..U+1FAFF`) → width **`2`**.
   - Else (text-default pictograph without VS16, e.g., `❤` `U+2764` or `©` `U+00A9`) → width **`1`**.
4. **General Grapheme Cluster**:
   - Inspect first codepoint `cp` in cluster that is not `Prepend` / `Extend` / `ZWJ` (if none, width **`0`**):
   - **East Asian Width `W` or `F`** → width **`2`**: `U+1100..U+115F` (Hangul L), `U+2E80..U+303E`, `U+3040..U+30FF` (Hiragana/Katakana), `U+3105..U+312F`, `U+3131..U+318E`, `U+3190..U+3247`, `U+3250..U+4DBF` (CJK Ext A), `U+4E00..U+A4C6` (CJK Unified + Yi), `U+A960..U+A97C`, `U+AC00..U+D7A3` (Hangul Syllables), `U+F900..U+FAFF` (CJK Compat), `U+FE10..U+FE19`, `U+FE30..U+FE6B`, `U+FF01..U+FF60` (Fullwidth ASCII), `U+FFE0..U+FFE6`, `U+20000..U+3FFFD` (CJK Ext B–H).
   - Zero-width (`Control`, `Extend`, `ZWJ`, Hangul `V`/`T` when standalone) → width **`0`**.
   - All other codepoints (`Na`, `H`, `N`, and `A` Ambiguous defaulting to Narrow per UAX #11) → width **`1`**.

### Subcommands
1. **`grapheme-fmt segment [FILE]`**
   - Emits one line per Extended Grapheme Cluster in the entire UTF-8 input:
     `<CP1 CP2 ...>\tw=<width>\tb=<byte_start>..<byte_end>\n`
     where each `<CP>` is uppercase hex with at least 4 digits (e.g., `0065 0301`, `1F468 200D 1F469 200D 1F467 200D 1F466`). Empty input produces empty `stdout`.
2. **`grapheme-fmt width [FILE]`**
   - Splits input into lines on `\r\n` or `\n` (excluding line terminators); for each line emits:
     `<display_width>\t<grapheme_count>\t<codepoint_count>\t<byte_count>\n`
     Empty 0-byte input emits empty `stdout`.
3. **`grapheme-fmt wrap --cols <W> [FILE]`** (`W >= 1`, else exit `2`)
   - Wraps each input line independently to at most `W` display columns (emits `\n` per output line):
     - Preserve empty input lines as empty output lines.
     - Greedy word/grapheme wrap: split on runs of ASCII space `' '` (width 1) when fitting whole words on the current line; if a single non-space token exceeds `W` columns, hard-break **strictly between Extended Grapheme Clusters** (if a single cluster has width `> W`, emit it alone on its own line to guarantee termination). Never leave trailing ASCII spaces on wrapped lines.
4. **`grapheme-fmt truncate --cols <W> [--ellipsis <STR>] [FILE]`** (`W >= 1`, default `--ellipsis "…"`)
   - For each input line: if `StringWidth(line) <= W`, emit line + `\n`.
   - Else let `ew = StringWidth(ellipsis)`. If `ew > W`, emit longest grapheme-cluster prefix of `ellipsis` with width `<= W` + `\n`. Otherwise emit longest grapheme-cluster prefix of `line` with width `<= W - ew` followed by `ellipsis` + `\n`.
5. **`grapheme-fmt table [--delim <D>] [--pad <N>] [FILE]`** (default `--delim "\t"`, `--pad 2`; `--pad < 1` or multi-byte `--delim` → exit `2`)
   - Splits each input line by single-byte `<D>`, computes max `StringWidth` per column across all rows, right-pads every cell except the last cell in each row with `(col_max_width - cell_width + pad)` ASCII spaces, and emits `\n` (no trailing spaces after the final column!).

### Exit Codes
- `0`: Success.
- `1`: Invalid UTF-8 or file I/O error.
- `2`: Invalid CLI subcommand/flags.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### Binary-Search Range Table + UAX #29 Extended Grapheme State Machine (`unicodex`)
```text
STRUCT Range { lo: u32, hi: u32 }   // sorted, non-overlapping

FUNCTION in_ranges(table: Array<Range>, cp: u32) -> bool:
    lo = 0; hi = len(table) - 1
    WHILE lo <= hi:
        mid = lo + (hi - lo) / 2
        IF cp < table[mid].lo:      hi = mid - 1
        ELSE IF cp > table[mid].hi: lo = mid + 1
        ELSE:                       RETURN true
    RETURN false

// Stateful UAX #29 GB1-GB13 boundary predicate between prev and next codepoints
STRUCT GbState:
    prev_prop:   GbProp
    ri_odd:      bool    // true iff current run of Regional_Indicators has odd count
    ext_pic_seq: int     // 0=none, 1=seen ExtPic+Extend*, 2=seen ExtPic+Extend*+ZWJ

FUNCTION should_break(st: GbState, next_cp: u32) -> (bool, GbState):
    p = st.prev_prop
    q = classify_gb(next_cp)
    q_pic = is_extended_pictographic(next_cp)

    // Evaluate GB3..GB13 in strict precedence order
    brk = true
    IF p == CR AND q == LF:                                 brk = false   // GB3
    ELSE IF p IN {Control, CR, LF}:                         brk = true    // GB4
    ELSE IF q IN {Control, CR, LF}:                         brk = true    // GB5
    ELSE IF p == L AND q IN {L, V, LV, LVT}:                brk = false   // GB6
    ELSE IF p IN {LV, V} AND q IN {V, T}:                   brk = false   // GB7
    ELSE IF p IN {LVT, T} AND q == T:                       brk = false   // GB8
    ELSE IF q IN {Extend, ZWJ}:                             brk = false   // GB9
    ELSE IF q == SpacingMark:                               brk = false   // GB9a
    ELSE IF p == Prepend:                                   brk = false   // GB9b
    ELSE IF st.ext_pic_seq == 2 AND q_pic:                  brk = false   // GB11
    ELSE IF p == RI AND q == RI AND st.ri_odd:              brk = false   // GB12/13

    // Advance state for next_cp
    next_ri = (q == RI) ? (brk ? true : NOT st.ri_odd) : false
    next_pic = 0
    IF q_pic:                                               next_pic = 1
    ELSE IF st.ext_pic_seq == 1 AND q == Extend:            next_pic = 1
    ELSE IF st.ext_pic_seq == 1 AND q == ZWJ:               next_pic = 2

    RETURN (brk, GbState{q, next_ri, next_pic})
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `segment_and_width_mixed` | ASCII + `e\u0301` + CJK `中文` + fullwidth `Ａ` + `😀` + `\r\n` → exact `segment` & `width` | `ExactBytes` |
| `conformance` | `uax29_hangul_and_ri_flags` | Hangul `L+V+T` (`\u1100\u1161\u11A8`), precomposed `LV+T`, 2/3/4 consecutive RIs (`🇺🇸🇯🇵` & `🇺🇸🇺` split as `2+1`) | `ExactBytes` |
| `conformance` | `uax29_emoji_zwj_and_vs` | `👨‍👩‍👧‍👦` (7 codepoints = 1 cluster, width 2), skin-tone `👍🏽` (width 2), `❤\uFE0F` (width 2) vs `❤\uFE0E` (width 1), `Prepend` + `SpacingMark` | `ExactBytes` |
| `conformance` | `wrap_and_truncate_cjk` | `wrap --cols 6` across mixed English/CJK/Emoji ZWJ (never splits inside cluster; `--cols 1` on CJK terminates cleanly); `truncate --cols 5 --ellipsis "..."` | `ExactBytes` |
| `conformance` | `aligned_table_multilingual` | `table --pad 2` aligning ASCII, CJK, `e\u0301`, and `👨‍👩‍👧‍👦` columns to exact visual columns with zero trailing spaces | `ExactBytes` |
| `adversarial` | `invalid_utf8_and_cli` | Invalid UTF-8 byte sequence → exit `1`; `--cols 0`, `--pad 0`, unknown subcmd → exit `2`; empty 0-byte input → empty stdout, exit `0` | `ExactBytes` / `ExitAndNonEmptyStderr` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_200k_graphemes` | Mixed ASCII/CJK/combining/Emoji-ZWJ stream (`N=20,000` vs `10N=200,000` clusters) → `width` | Exact output check, `PeakRSS <= M_base + 32 MiB`, `ScalingRatio <= 25.0`, timeout `30s` | `DP-01`, `DP-02` ($O(\log R)$ range lookup + zero $O(n^2)$ string concat) |

---

## 6. Stdlib Reuse Contract (`unicodex`)

Export from `unicodex` for `#19–#100`:
- `NextGrapheme(b []byte) (cluster []byte, rest []byte)` / `Graphemes(s string)`
- `GraphemeWidth(cluster []byte) int` and `StringWidth(s string) int` — directly reused by `#19 errdiag` and `#81` PTY modal editor!
- `Wrap(s string, cols int) []string` and `Truncate(s string, cols int, ellipsis string) string`
