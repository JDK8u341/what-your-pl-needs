# Challenge #81: PTY/ANSI Modal Terminal Text Editor (`pty-editor`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#81` / `pty-editor` |
| **Stage** | Stage 9 — TUI, Media, Simulation, ISA & Native ABI (`#81–#90`) |
| **Host Primitive Tier** | `L1+L6` (Regular file I/O + Raw TTY/ConPTY & terminal resize) |
| **Harness Mode** | `pty-interactive` |
| **Primary Breakthrough** | **Piece Table** (or balanced Rope) $O(\log N)$ local edits on 100,000-line buffers, Raw TTY / ConPTY input & resize decoding (`termios`/`SIGWINCH` on POSIX; `ReadConsoleInputW`/`GetConsoleScreenBufferInfo` on Windows), `#18 unicodex` grapheme-safe East Asian width cursor math, and dirty-line VT100 differential screen rendering |
| **Design Pressures** | `DP-01` (200 head-of-file edits in a 100,000-line file kill $O(N)$ flat-buffer copies), `DP-02` (Mixed ASCII, double-width CJK, combining marks, and 4-byte Emoji cursor movement & backspace without splitting grapheme clusters), `DP-07` (Full TTY mode restoration on normal exit or error, zero leaked console state), `DP-12` (Compact piece descriptors keeping 100k-line edit RSS within `M_base + 48 MiB`), `DP-15` (Multi-module editor + TUI + regex integration) |
| **Contributes Stdlib** | `tuix` — Raw TTY/ConPTY terminal controller, Piece Table text buffer, VT100 differential renderer, and modal editor state machine |
| **Reuses Stdlib** | `#02` (`utf8x`), `#12` (`clispec`), `#18` (`unicodex`), `#32` (`regexx`), `#35` (`diffx`) |

---

## 1. Objective & Real-World Utility

Build `pty-editor`, a terminal modal text editor (`vi`/`kilo`-inspired core) backed by a reusable TUI/editor library (`tuix`). Real terminal editors must handle three orthogonal challenges simultaneously:
1. **Sublinear Edits (`Piece Table` / `Rope`)**: Inserting or deleting at line 1 of a 100,000-line document must touch only local descriptors rather than copying megabytes of contiguous buffer.
2. **Grapheme & Width Fidelity (`#18 unicodex`)**: Cursor columns, horizontal scrolling, and backspace must operate on UAX #29 grapheme clusters and UAX #11 display widths (`2` columns for CJK/Emoji, `0` for combining marks), never splitting multi-byte UTF-8 sequences.
3. **Cross-Platform Raw PTY & Diff Rendering**: Enter raw mode cleanly, parse split multi-byte ANSI escape sequences (`\x1b[A` arriving 1 byte at a time), handle dynamic terminal resizes (`SIGWINCH` on POSIX, `ReadConsoleInputW` `WINDOW_BUFFER_SIZE_EVENT` / `GetConsoleScreenBufferInfo` on Windows ConPTY), render minimal dirty-line VT100 diffs, and restore terminal state unconditionally on exit.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L1+L6`)**:
  - `L1`: `argv`, `env`, regular file read/write, atomic save (`temp file + rename`).
  - `L6`: Raw TTY / console control:
    - **POSIX**: `tcgetattr` / `tcsetattr` (raw mode: disable `ICANON`, `ECHO`, `ISIG`, `IXON`, `ICRNL`, `OPOST`), `ioctl(TIOCGWINSZ)`, `SIGWINCH` signal handling, `isatty`, non-blocking/timed `read` on fd 0.
    - **Windows**: `GetConsoleMode` / `SetConsoleMode` (`ENABLE_WINDOW_INPUT | ENABLE_VIRTUAL_TERMINAL_INPUT` on stdin; `ENABLE_VIRTUAL_TERMINAL_PROCESSING` on stdout), **`ReadConsoleInputW`** (`KEY_EVENT` / `WINDOW_BUFFER_SIZE_EVENT`), and **`GetConsoleScreenBufferInfo`** (since `ReadFile` on `STD_INPUT_HANDLE` does NOT deliver ConPTY resize events!).
- **Honor-System Guideline**: Implement the Piece Table/Rope, multi-level Undo/Redo stack, ANSI input state machine, grapheme/width cursor projection (`#18`), NFA search (`#32`), and VT100 differential screen buffer yourself in `tuix`. Do **not** call `ncurses`, `termbox`, `tcell`, `bubbletea`, `ratatui`, or external rope/editor libraries. Zero anti-cheat policing is performed by `wypn`.

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
pty-editor [--readonly] [--tab-width <N>] <FILE>
```
- `<FILE>`: Path to UTF-8 text file to open (if missing, starts an empty unnamed/new buffer bound to `<FILE>` and creates it on `:w`; if directory or invalid `--tab-width < 1` → diagnostic to `stderr`, exit `2`).
- Must work cleanly inside a real PTY (`TERM=xterm-256color`) or Windows ConPTY (`80x24` initial size, dynamically resized to e.g. `120x40`).

### Modal Editing & Key Bindings
1. **Modes**: `NORMAL` (default on launch), `INSERT`, `COMMAND` (`:`), `SEARCH` (`/`).
2. **`NORMAL` Mode**:
   - Navigation: `h`/`Left`, `j`/`Down`, `k`/`Up`, `l`/`Right`, `0` (line start), `$` (line end), `g` (twice `gg` → file top), `G` (file bottom).
   - Edits: `i` (enter `INSERT` at cursor), `a` (enter `INSERT` after current grapheme), `o` (open new line below in `INSERT`), `x` (delete grapheme under cursor), `dd` (delete current line), `u` (Undo), `Ctrl-R` (`0x12`, Redo).
   - Mode switches: `:` → `COMMAND` mode, `/` → `SEARCH` mode.
3. **`INSERT` Mode**:
   - Printable UTF-8 characters / graphemes inserted at cursor; `Enter` (`\r` or `\n`) splits line; `Backspace` (`0x7f` or `0x08`) deletes entire previous grapheme cluster (never half a UTF-8 codepoint!); `Left`/`Right`/`Up`/`Down` move cursor; `Esc` (`0x1b` not followed within escape timeout by `[` / `O`) returns to `NORMAL`.
4. **`SEARCH` Mode (`/pattern<Enter>`)**:
   - Compiles `<pattern>` via `#32 regexx` (invalid regex shows error in status bar without crashing); jumps cursor to next match from cursor (wrapping around) and highlights matched span; `n` in `NORMAL` jumps to next match.
5. **`COMMAND` Mode (`:...<Enter>`)**:
   - `:w` — atomic save to `<FILE>` (write sibling temp file + flush + atomic `rename`), update status bar (`written <bytes>B`).
   - `:q` — quit if clean (dirty buffer shows warning in status bar unless `:q!`).
   - `:q!` — quit immediately without saving, exit `0`.
   - `:wq` — atomic save + quit, exit `0`.
   - `:<line_num>` — jump to 1-based line `<line_num>`.

### VT100 Screen Layout & DSR Synchronization Contract
- **Alternate Screen**: Emit `\x1b[?1049h` on startup and `\x1b[?1049l\x1b[?25h` + restore original TTY/Console mode unconditionally on exit.
- **Viewport Layout (`rows × cols`)**:
  - Rows `0 .. rows-3` (0-based): line-number gutter (`"<1-based line> "` right-aligned) + horizontal-scrolled line content (clipped cleanly on grapheme boundaries so double-width CJK/Emoji never overflows `cols`!).
  - Row `rows-2`: Status bar showing mode (`NORMAL`/`INSERT`/`COMMAND`/`SEARCH`), filename, `[+]` if dirty, and `Ln <line>,Col <col>`.
  - Row `rows-1`: Command/search input line (`:<cmd>` or `/<pat>`) or transient message.
  - Physical cursor positioned at the exact 1-based `\x1b[<row>;<col>H` corresponding to the buffer cursor (or command prompt in `COMMAND`/`SEARCH` mode).
- **DSR `\x1b[6n` Direction Invariant**:
  - The editor MAY emit `\x1b[6n` (or resize probes) to stdout if querying terminal state; the harness VT100 emulator automatically answers *child-emitted* `\x1b[6n` with `\x1b[<row>;<col>R` on stdin.
  - The editor MUST **NOT** require or block waiting for an unsolicited `\x1b[6n` probe injected by the harness into stdin! The harness synchronizes frames via output quiescence and 2D VT100 grid predicates, asserting strictly on rendered grid lines, status bar text, cursor `(Row, Col)`, and saved file bytes (never raw ANSI byte sequences).
- **Split ANSI Input**: Multi-byte UTF-8 sequences and escape sequences (e.g., `\x1b`, `[`, `A` delivered across separate reads) MUST be reassembled cleanly via a stateful input decoder.

### Exit Codes
- `0`: Clean exit (`:q`, `:q!`, `:wq`).
- `1`: Fatal I/O error on open/save (after restoring TTY state!).
- `2`: Invalid CLI flags/arguments.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### Piece Table Buffer with Line-Start Index (`tuix`)
```text
ENUM BufferSource = Original | Add

STRUCT Piece {
    source: BufferSource
    start:  int          // byte offset into original_buf or add_buf
    length: int          // byte length
    lf_cnt: int          // cached '\n' count in this piece
}

STRUCT PieceTable {
    original: Bytes      // immutable initial file contents
    add:      Bytes      // append-only buffer of all inserted bytes
    pieces:   Array<Piece>
    total_bytes: int
    total_lines: int     // 1 + sum(lf_cnt)
}

FUNCTION locate(pt: PieceTable, byte_pos: int) -> (piece_idx: int, inner_off: int):
    acc = 0
    FOR i = 0 TO len(pt.pieces) - 1:
        p = pt.pieces[i]
        IF byte_pos <= acc + p.length:
            RETURN (i, byte_pos - acc)
        acc += p.length
    RETURN (len(pt.pieces) - 1, pt.pieces[last].length)

FUNCTION insert_bytes(pt: PieceTable, byte_pos: int, data: Bytes) -> UndoOp:
    add_start = len(pt.add)
    append(pt.add, data)
    new_piece = Piece{Add, add_start, len(data), count_lf(data)}
    // Split piece at byte_pos into [left, new_piece, right] (coalescing adjacent Add pieces when contiguous!)
    (idx, off) = locate(pt, byte_pos)
    split_and_splice(pt.pieces, idx, off, new_piece)
    pt.total_bytes += len(data)
    pt.total_lines += new_piece.lf_cnt
    RETURN UndoOp{Insert, byte_pos, data}

FUNCTION delete_bytes(pt: PieceTable, byte_pos: int, del_len: int) -> UndoOp:
    // Capture deleted slice for Undo, trim/split boundary pieces intersecting [byte_pos, byte_pos+del_len),
    // update total_bytes and total_lines, return UndoOp{Delete, byte_pos, deleted_bytes}.
```

### Differential VT100 Renderer & Grapheme Cursor Projection
```text
FUNCTION render_frame(prev_rows: Array<String>, state: EditorState) -> (next_rows: Array<String>, ansi_out: Bytes):
    // 1. Compute line_text = extract_visible_lines(state.pt, state.scroll_y, state.rows - 2)
    // 2. For current cursor line, segment via unicodex.Graphemes(line_text):
    //      advance visual_col by unicodex.GraphemeWidth(g) (0 for combining, 1 or 2 for others).
    // 3. Adjust scroll_x so visual_col fits inside [scroll_x, scroll_x + text_cols).
    // 4. Build desired screen rows[0 .. state.rows-1] (gutter + clipped graphemes, status row, cmd row).
    // 5. Emit "\x1b[?25l" (hide cursor during update):
    //    FOR r = 0 TO state.rows - 1:
    //        IF r >= len(prev_rows) OR desired[r] != prev_rows[r]:
    //            append "\x1b[" + (r+1) + ";1H\x1b[2K" + desired[r]
    //    append "\x1b[" + (cursor_screen_row+1) + ";" + (cursor_screen_col+1) + "H\x1b[?25h"
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `pty_insert_save_quit` | Launch in `80x24` PTY/ConPTY on empty/seeded file, `ihello world<Esc>:wq<Enter>`, verify rendered VT100 grid, cursor pos, saved file bytes, and clean exit `0` | `CustomRun` (`pty-interactive`) |
| `conformance` | `pty_cjk_emoji_grapheme_cursor` | Insert mixed ASCII + CJK + Emoji (`"a中文🚀b"`), verify double-width cursor column progression, backspace deleting whole `🚀` / `中` without UTF-8 corruption, and saved UTF-8 bytes | `CustomRun` (`pty-interactive`) |
| `conformance` | `pty_modal_undo_redo_search_resize` | Exercise `dd`, `u`, `Ctrl-R`, `/regex<Enter>`, `n`, dynamic PTY resize `80x24` → `120x40` (`SIGWINCH` / ConPTY `ReadConsoleInputW`), verify updated viewport & status bar | `CustomRun` (`pty-interactive`) |
| `adversarial` | `pty_split_escape_and_dirty_quit` | Drip `\x1b`, `[`, `A` across separate writes with delays; attempt `:q` on dirty buffer (must stay open and warn), then `:q!` exits `0` leaving file on disk untouched and TTY restored | `CustomRun` (`pty-interactive`) |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_100k_lines_head_edits` | Open `N=10,000` vs `10N=100,000` line file in PTY, perform 200 insertions/deletions at line 1 (`gg` + edits), `:wq`, verify exact saved file SHA-256 | Exact output SHA-256, `PeakRSS <= M_base + 48 MiB`, `ScalingRatio <= 25.0`, timeout `60s` | `DP-01`, `DP-12` (kills $O(N)$ flat-string copy!) |

---

## 6. Stdlib Reuse Contract (`tuix`)

Export from `tuix` for `#82–#100`:
- `PieceTable` (`NewPieceTable`, `Insert`, `Delete`, `LineCount`, `LineBytes`, `Bytes`)
- `Terminal` (`OpenRaw`, `CloseRestore`, `ReadEvent`, `Size`)
- `DiffRender` (`ScreenBuffer`, `RenderDiff`)
