# Challenge #19: Source-Span Diagnostic Renderer & SARIF Exporter (`errdiag`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#19` / `errdiag` |
| **Stage** | Stage 2 — Structured Data, Streaming Markup, Diagnostics & Clock (`#11–#20`) |
| **Host Primitive Tier** | `L1` (`argv`, `env` for `NO_COLOR`/`FORCE_COLOR`, regular file I/O) |
| **Harness Mode** | `cli-stdio` + `fs-sandbox` |
| **Primary Breakthrough** | Exact 2D source geometry projection (byte offset ↔ 1-based line, UTF-8 codepoint column, and visual display column across CJK `#18`, Emoji, combining marks, CRLF, EOF, and configurable Tab stops), overlapping/multi-line span rendering, and OASIS SARIF 2.1.0 export |
| **Design Pressures** | `DP-02` (Byte vs codepoint vs CJK/Emoji/Tab visual-column underline misalignment), `DP-04` (Unified multi-diagnostic, multi-span error rendering across tools) |
| **Contributes Stdlib** | `diagx` — Rustc/Ariadne-style source-span diagnostic renderer & SARIF serializer (reused by `#32`, `#34`, `#39`, `#43`, `#75`, `#92`, `#94`!) |
| **Reuses Stdlib** | `#02` (`utf8x`), `#06` (`sortx`), `#11` (`jsonx`), `#12` (`clispec`), `#18` (`unicodex`) |

---

## 1. Objective & Real-World Utility

Build `errdiag`, a reusable compiler/linter diagnostic library (`diagx`) and CLI renderer. Great programming languages and tools distinguish themselves through crystal-clear diagnostics pointing at exact source spans. Getting underline alignment right across multi-byte UTF-8, double-width CJK characters, combining marks, Emoji ZWJ sequences, CRLF endings, Tab stops, overlapping spans, and zero-width EOF spans is a notorious edge-case minefield that directly builds on `#18` (`unicodex`).

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L1`)**: `argv`, `env` (`NO_COLOR`, `FORCE_COLOR`), `stdin`/`stdout`/`stderr`, regular file read, `exit`.
- **Honor-System Guideline**: Implement line-offset indexing, UTF-8/Tab/visual-column projection (reusing `#18` `unicodex`), plain/ANSI renderer, and SARIF 2.1.0 serializer in `diagx`; do not call external diagnostic/Ariadne/SARIF libraries.

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
errdiag --source <FILE> --diag <FILE|-> [--format text|sarif|json] [--color auto|always|never] [--tab-width <N>]
```
- `--source <FILE>`: Required path to UTF-8 source file (missing or invalid UTF-8 → diagnostic to `stderr`, exit `1`).
- `--diag <FILE|->`: Required path (or `-` for `stdin`) to UTF-8 JSON diagnostic input (invalid JSON or schema violation → exit `1`).
- `--format`: `text` (default), `sarif`, or `json`. Unknown format → exit `2`.
- `--color`: `auto` (default), `always`, or `never` (unknown → exit `2`). Only affects `--format text`:
  - `never`: Never emit ANSI escape codes.
  - `always`: Always emit ANSI SGR escape codes (explicit CLI flag overrides `NO_COLOR`).
  - `auto`: Honors [`no-color.org`](https://no-color.org/) — if `NO_COLOR` env var is set and non-empty → plain text; else if `FORCE_COLOR` env var equals `"1"` → ANSI; else plain text (100% deterministic in pipes without requiring a TTY!).
- `--tab-width <N>`: Positive integer Tab stop width (default `4`; `<= 0` or non-integer → exit `2`).

### Input Diagnostic JSON Schema (`--diag`)
```json
{
  "file": "example.ml",
  "diagnostics": [
    {
      "severity": "error",
      "code": "E0308",
      "message": "mismatched types",
      "note": "expected Int, found String",
      "spans": [
        {"start": 12, "end": 18, "label": "found here", "primary": true},
        {"start": 4, "end": 10, "label": "defined here", "primary": false}
      ]
    }
  ]
}
```
- `file`: Required non-empty string (display filename / SARIF artifact URI).
- `diagnostics`: Required JSON array (may be empty → emits empty `stdout` in `text`, empty `results: []` in `sarif`, `{"file":...,"diagnostics":[]}` in `json`).
- Each diagnostic:
  - `severity`: Required `"error"` | `"warning"` | `"info"`.
  - `code`: Optional string (`""` or omitted means no code bracket).
  - `message`: Required string.
  - `note`: Optional string.
  - `spans`: Required non-empty array of span objects:
    - `start`, `end`: Required integers satisfying `0 <= start <= end <= len(source)`. Neither `start` nor `end` may fall on a UTF-8 continuation byte (mid-codepoint offset → exit `1`!).
    - `label`: Optional string (default `""`).
    - `primary`: Optional boolean (default `false`).

### Exact Line Index & Coordinate Projection Rules
1. **Line Table (`line_starts`)**:
   - `line_starts = [0]`. For every byte index `i` where `source[i] == '\n'`, append `i + 1` to `line_starts`.
   - For 0-based line index `idx` (1-based line number `L = idx + 1`):
     - `raw_end = (idx + 1 < len(line_starts)) ? line_starts[idx+1] - 1 : len(source)` (excludes `\n`).
     - `content_end = (raw_end > line_starts[idx] && source[raw_end-1] == '\r') ? raw_end - 1 : raw_end` (excludes `\r` of `\r\n`).
     - Line content bytes are `source[line_starts[idx] .. content_end]`.
2. **Byte Offset → `(line_1based, char_col_1based, visual_col_0based)`**:
   - Find `idx = upper_bound(line_starts, offset) - 1` via binary search ($O(\log L)$).
   - Clamp `rel_end = min(offset, content_end)` for column walking inside `line_bytes = source[line_starts[idx] .. content_end]`.
   - Walk `line_bytes[0 .. rel_end - line_starts[idx]]` grapheme cluster by grapheme cluster using `#18` (`unicodex`):
     - `char_col_1based = 1 + (total Unicode scalar values before rel_end)`.
     - `visual_col_0based`: start at `v = 0`. For each grapheme cluster `g`:
       - If `g == "\t"`: `v += tab_width - (v % tab_width)` (advance to next Tab stop!).
       - Else: `v += unicodex.GraphemeWidth(g)`.
3. **Effective Span Projection onto Source Lines**:
   - **Zero-width span** (`start == end`, including EOF `start == end == len(source)`): lives on `start_line` with visual interval `[v_start, v_start + 1)` (width `1`).
   - **Single-line span** (`start_line == end_line`): lives on `start_line` with `[v_start, max(v_end, v_start + 1))`.
   - **Multi-line span** (`start_line < end_line`):
     - If `end == line_starts[end_line - 1]` (byte 0 of `end_line`, meaning span ended immediately after `\n` of the previous line), clamp `eff_end_line = end_line - 1` and cover through `line_visual_width(eff_end_line)`.
     - Otherwise spans lines `L` from `start_line` through `end_line`:
       - On `L == start_line`: `[v_start, max(line_visual_width(L), v_start + 1))`
       - On `start_line < L < end_line`: `[0, max(line_visual_width(L), 1)]`
       - On `L == end_line`: `[0, max(v_end, 1)]`

### Exact Output Formats

#### 1. `--format text` (Deterministic Plain Layout when `--color never`)
Multiple diagnostics are separated by a single blank line (`\n`). For each diagnostic:
1. **Header**:
   - With non-empty `code`: `<severity>[<code>]: <message>\n`
   - Without `code`: `<severity>: <message>\n`
2. **Gutter Width**: `gw = len(decimal(max_rendered_line_num))` (`pad = repeat(" ", gw)`).
3. **Location Arrow** (uses first span with `primary == true`, else `spans[0]`):
   - `<pad>--> <file>:<start_line>:<start_char_col>\n`
   - `<pad> |\n`
4. **Rendered Source Lines** (sorted unique affected 1-based line numbers `L_0 < L_1 < ...`; if `L_k > L_{k-1} + 1`, insert `<pad> ...\n` before `L_k`):
   - Source line (with every `\t` expanded to exact Tab-stop spaces!):
     `<right_aligned_L_in_gw> | <tab_expanded_source_line>\n`
   - **Annotation rows** — collect all spans intersecting line `L`, sort deterministically by `(v_start ASC, primary DESC, v_end ASC, original_index ASC)`, and emit **one row per intersecting span**:
     - `marker = primary ? '^' : '-'`
     - `width = max(v_end - v_start, 1)`
     - Emit `<label>` on the span's ending line (`L == eff_end_line`) if `label != ""`; omit label on earlier lines of a multi-line span.
     - Row format: `<pad> | <repeat(" ", v_start)><repeat(marker, width)>[ <label>]\n` (NO trailing space when label is omitted/empty!).
5. **Optional Note** (if `note != ""`):
   - `<pad> = note: <note>\n`

**ANSI Color Mode (`--color always` or `auto` with `FORCE_COLOR=1` and unset `NO_COLOR`)**:
- Severity token (`error` → `\x1b[1;31m`, `warning` → `\x1b[1;33m`, `info` → `\x1b[1;36m`, reset `\x1b[0m`).
- Gutter (`-->`, `|`, `...`, `=`, line numbers) & secondary markers/labels → `\x1b[1;34m...\x1b[0m`.
- Primary markers+label → same bold color as severity (`\x1b[1;31m` / `\x1b[1;33m` / `\x1b[1;36m`).

#### Concrete Worked Example (`--tab-width 4 --color never`)
Source (`example.ml`, note `\t` at line 1 col 0 and CJK `变量` = 4 visual columns):
```text
\tlet 变量 = "hi"
```
Span: `start=14, end=18` (`"hi"`), `primary=true`, `label="expected Int"`.
- `\t` → 4 spaces (`v=0..4`), `let ` → `v=4..8`, `变量` → 2 CJK chars = 4 visual cols (`v=8..12`), ` = ` → `v=12..15`, `"hi"` → `v=15..19` (width 4).
Output:
```text
error[E0308]: mismatched types
 --> example.ml:1:11
  |
1 |     let 变量 = "hi"
  |                ^^^^ expected Int
```
*(Notice byte offset 14 = 1-based char col 11, and visual col 15: 15 spaces precede `^^^^` so it aligns **directly** under `"hi"`!)*

#### 2. `--format json` (Resolved Geometry JSON)
```json
{
  "file": "example.ml",
  "diagnostics": [
    {
      "severity": "error",
      "code": "E0308",
      "message": "mismatched types",
      "spans": [
        {
          "start": 14, "end": 18, "primary": true, "label": "expected Int",
          "start_line": 1, "start_col": 11, "start_visual_col": 15,
          "end_line": 1, "end_col": 15, "end_visual_col": 19
        }
      ]
    }
  ]
}
```

#### 3. `--format sarif` (OASIS SARIF 2.1.0 Core)
Emits valid JSON with:
- `"$schema": "https://json.schemastore.org/sarif-2.1.0.json"`, `"version": "2.1.0"`
- `"runs": [{"tool": {"driver": {"name": "errdiag"}}, "results": [...]}]`
- Each result maps severity `"error"→"error"`, `"warning"→"warning"`, `"info"→"note"`, includes `"ruleId"` (when code present), `"message": {"text": ...}`, `"locations"` (primary span with `artifactLocation.uri`, `region: {startLine, startColumn, endLine, endColumn, byteOffset, byteLength}`), and `"relatedLocations"` (all remaining spans with 1-based `id`, `message.text`, and `physicalLocation`).

### Exit Codes
- `0`: Success.
- `1`: Missing/unreadable file, invalid UTF-8, invalid diagnostic JSON, out-of-bounds or mid-codepoint byte span.
- `2`: Invalid CLI flags/arguments.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### Binary-Search Line Index & Visual-Column Projector (`diagx`)
```text
FUNCTION build_line_index(src: Bytes) -> Array<int>:
    starts = [0]
    FOR i = 0 TO len(src) - 1:
        IF src[i] == '\n': append(starts, i + 1)
    RETURN starts

FUNCTION project_offset(src: Bytes, starts: Array<int>, offset: int, tab_width: int) -> Coord:
    // Binary search largest idx with starts[idx] <= offset
    lo = 0; hi = len(starts) - 1
    WHILE lo < hi:
        mid = (lo + hi + 1) / 2
        IF starts[mid] <= offset: lo = mid ELSE: hi = mid - 1
    idx = lo
    line_start = starts[idx]
    raw_end = (idx + 1 < len(starts)) ? starts[idx+1] - 1 : len(src)
    content_end = (raw_end > line_start AND src[raw_end-1] == '\r') ? raw_end - 1 : raw_end
    target = min(offset, content_end)

    char_col = 1; vis_col = 0
    slice = src[line_start .. target]
    FOR cluster IN unicodex.graphemes(slice):
        char_col += count_codepoints(cluster)
        IF cluster == "\t":
            vis_col += tab_width - (vis_col % tab_width)
        ELSE:
            vis_col += unicodex.grapheme_width(cluster)
    RETURN Coord{line: idx + 1, char_col: char_col, visual_col: vis_col}
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `single_span_plain_and_json` | Single-line ASCII error with code & note in `--format text --color never` and `--format json` | `ExactBytes` / `CanonicalJSON` |
| `conformance` | `cjk_emoji_tab_crlf_alignment` | Line with `\t` (`--tab-width 4` & `--tab-width 8`), CJK double-width, combining `e\u0301`, Emoji ZWJ `👨‍👩‍👧‍👦`, and `\r\n` → exact caret visual column | `ExactBytes` |
| `conformance` | `overlapping_and_multiline_spans` | Two overlapping primary+secondary spans on the same line, 3-line multi-line span, non-adjacent spans with `...` gap, gutter width rollover (`9`→`10`) | `ExactBytes` |
| `conformance` | `eof_zero_width_span` | Zero-width span (`start == end == len(src)`) on files both with and without trailing `\n` | `ExactBytes` |
| `conformance` | `color_and_no_color_env` | `--color always` emits ANSI SGR; `--color auto` with `FORCE_COLOR=1` emits ANSI; adding `NO_COLOR=1` strips all ANSI; `--color never` strips all ANSI | `ExactBytes` |
| `conformance` | `sarif_210_export` | Multi-diagnostic SARIF 2.1.0 output with primary `locations` + secondary `relatedLocations` + exact `byteOffset`/`byteLength` | `CanonicalJSON` |
| `adversarial` | `invalid_spans_and_cli` | `start > end`, `end > len(src)`, mid-UTF-8 continuation-byte offset, bad severity, empty spans array → exit `1`; `--tab-width 0`, unknown format → exit `2` | `ExitAndNonEmptyStderr` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_large_source_diags` | 50,000-line source file with `N=500` vs `10N=5,000` diagnostics scattered across lines (tests $O(\log L)$ binary-search line projection vs $O(L)$ linear scan per span!) | Exact JSON count/checksum, `PeakRSS <= M_base + 48 MiB`, `ScalingRatio <= 25.0`, timeout `30s` | `DP-01`, `DP-02`, `DP-04` |

---

## 6. Stdlib Reuse Contract (`diagx`)

Export from `diagx` for `#20–#100`:
- `SourceFile` (`NewSourceFile`, `ProjectOffset(offset, tabWidth)`)
- `Diagnostic`, `Span`, `RenderText(src, diags, opts)`, `RenderSARIF(src, diags)` — directly reused across Stage 4 parsers (`#32`, `#34`, `#39`), `#75` MiniSQL, and Stage 10 `#92`/`#94`!
