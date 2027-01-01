# Challenge #95: LSP 3.17 Language Server (`lsp-server`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#95` / `lsp-server` |
| **Stage** | Stage 10 — Language Engineering, Toolchains & Production Capstone (`#91–#100`) |
| **Host Primitive Tier** | `L0+L1+L5` (Binary-safe stdio, workspace file read, concurrent request dispatch & `$/cancelRequest`) |
| **Harness Mode** | `cli-stdio` |
| **Primary Breakthrough** | Full **[Microsoft LSP 3.17](https://microsoft.github.io/language-server-protocol/specifications/lsp/3.17/specification/)** semantic server layered cleanly over `#50 jsonrpcx`: exact **UTF-8 byte ↔ UTF-16 code-unit** position mapping (surrogate pairs for Emoji), incremental range `didChange`, fault-tolerant recovery parsing on incomplete keystrokes (`let x = foo.`), cross-file workspace index (`hover`/`definition`/`completion`), formatting via `#94 cstlintx`, and async `$/cancelRequest` (`-32800`) |
| **Design Pressures** | `DP-02` (UTF-8 vs UTF-16 offset mismatch on lines mixing 4-byte Emoji `🚀` = 2 UTF-16 code units + CJK characters), `DP-04` (Error-tolerant partial AST recovery mid-edit without crashing diagnostics/completion), `DP-08` (Fragmented 1-byte / coalesced `Content-Length` JSON-RPC 2.0 framing via `#50`), `DP-09` (Concurrent slow analysis cancellation via `$/cancelRequest` returning `-32800 RequestCancelled`), `DP-13` (Cross-file workspace dependency invalidation inspired by `#85`) |
| **Contributes Stdlib** | `lspx` — UTF-8↔UTF-16 line-offset mapper, incremental document store, tolerant `MiniML` workspace engine, and LSP 3.17 dispatcher |
| **Reuses Stdlib** | `#02` (`utf8x`), `#50` (`jsonrpcx`), `#85` (`sheetx`), `#92` (`minimlx`), `#94` (`cstlintx`) |

---

## 1. Objective & Real-World Utility

Build `lsp-server`, a production-ready **LSP 3.17** language server (`lspx`) for **`MiniML`** workspaces directly usable by VS Code or Neovim. Reusing `#50 jsonrpcx` for `Content-Length` transport framing, `#95` focuses on IDE-grade language server semantics: exact UTF-16 coordinate projection across Emoji/CJK lines, incremental range edits, error-tolerant parsing for incomplete code, cross-file symbol indexing, and prompt request cancellation.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L0+L1+L5`)**:
  - `L0+L1`: Binary-safe `stdin`/`stdout`/`stderr`, `argv`, workspace file reads (`file://` URIs), `exit`.
  - `L5`: Concurrent request dispatch / cancellation tracking (`$/cancelRequest`).
- **Honor-System Guideline (Non-Self-Hosting Stage 10 Target)**: `#95` serves canonical **`MiniML`** workspaces. Implement the UTF-8↔UTF-16 mapper (`#02 utf8x`), incremental document range patcher, error-tolerant parser recovery, cross-file semantic symbol index (`#85`/`#92`), formatting adapter (`#94`), and LSP 3.17 handlers yourself in `lspx` over `#50 jsonrpcx`. Zero anti-cheat policing is performed by `wypn`.

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
lsp-server [--stdio] [--listen 127.0.0.1:0] [--slow-test-delay-ms <N>]
```
Default transport is `--stdio` (`Content-Length: <N>\r\n\r\n<JSON>` via `#50 jsonrpcx`, logs on `stderr`). If `--listen` is specified, prints `READY 127.0.0.1:<port>\n` and accepts LSP framing over TCP (treating stdin EOF / `SIGTERM` as graceful shutdown).

### LSP 3.17 Protocol Contract
1. **Lifecycle**:
   - `initialize` → returns `capabilities` (`textDocumentSync: 2` Incremental, `hoverProvider: true`, `definitionProvider: true`, `completionProvider: {"triggerCharacters": ["."]}`, `documentFormattingProvider: true`, `positionEncoding: "utf-16"`).
   - `initialized` notification → acknowledged.
   - `shutdown` → returns `null` result, marks server shutting down (subsequent non-`exit` requests return `-32600 InvalidRequest`).
   - `exit` notification → exits `0` if `shutdown` was received, else exits `1`! (Also exits `0` cleanly on `stdin` EOF after `shutdown`.)
2. **Document Sync & Tolerant Diagnostics**:
   - `textDocument/didOpen`: registers document, indexes symbols/types (`#92`), emits `textDocument/publishDiagnostics` notification with UTF-16 ranges.
   - `textDocument/didChange`: applies incremental `contentChanges` (`range: {start, end}, text`) using exact **UTF-16 code-unit** offsets (where codepoints `>= U+10000` such as `🚀` count as `2` UTF-16 units!), re-indexes only dirty document + transitive dependents (`#85`), and publishes updated `publishDiagnostics`.
   - `textDocument/didClose`: removes open buffer state (clears diagnostics).
3. **Language Intelligence**:
   - `textDocument/hover`: returns `{"contents": {"kind": "markdown", "value": "```miniml\n...\n```"}}` showing inferred principal type (`#92 minimlx`) at exact `(line, character)` UTF-16 position.
   - `textDocument/definition`: resolves local or cross-file (`Module.ident` / `open Module`) symbol to exact `{"uri": "...", "range": {...}}` in UTF-16 coordinates.
   - `textDocument/completion`: **fault-tolerant recovery** on incomplete syntax (e.g., `let x = Mod.` or `let y = ma`) returns `CompletionList` items (`label`, `kind`, `detail` type) without crashing.
   - `textDocument/formatting`: formats via `#94 cstlintx`, returning a single full-document `TextEdit` (with exact UTF-16 end position).
4. **Cancellation (`$/cancelRequest`)**:
   - Receiving `$/cancelRequest {"id": <id>}` cancels an in-flight/queued cancellable request (`hover`/`completion`/`formatting`) and causes that request's response to be JSON-RPC error code **`-32800`** (`RequestCancelled`).

### Exit Codes
- `0`: Clean `shutdown` followed by `exit` (or EOF after `shutdown`).
- `1`: `exit` received without prior `shutdown`, or fatal I/O error.
- `2`: Invalid CLI flags.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### Exact UTF-8 Byte ↔ LSP UTF-16 Code-Unit Mapping (`lspx`)
```text
FUNCTION utf16_pos_to_byte_offset(text: String, line: int, utf16_col: int) -> Result<int, Error>:
    line_start = find_line_start_byte(text, line)          // handles \n and \r\n
    line_end   = find_line_end_byte(text, line_start)
    cur_u16 = 0; i = line_start
    WHILE i < line_end AND cur_u16 < utf16_col:
        (cp, width_bytes) = utf8x.DecodeRune(text[i .. line_end])
        cur_u16 += (cp >= 0x10000) ? 2 : 1                 // surrogate pair = 2 UTF-16 units!
        i += width_bytes
    IF cur_u16 != utf16_col: RETURN Err("E_UTF16_COL_OOB")
    RETURN Ok(i)

FUNCTION byte_offset_to_utf16_pos(text: String, byte_off: int) -> (line: int, utf16_col: int):
    // Binary-search line_starts[] for `line`, then scan runes from line_starts[line] to `byte_off`
    // summing (cp >= 0x10000 ? 2 : 1).

// Tolerant parser recovery on incomplete `let x = Mod.` / `let x = foo`:
//   On unexpected EOF or missing token inside expression/dot-access, emit SyntheticErrorNode
//   (preserving enclosing `let` / `module` scope!) so symbol table & completion remain populated.
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `lsp_lifecycle_hover_and_formatting` | Full `initialize` → `initialized` → `didOpen` → `hover` → `formatting` → `shutdown` → `exit` (exit `0`) | `CustomRun` / `CanonicalJSON` |
| `conformance` | `lsp_utf16_emoji_didchange_and_crossfile_def` | Multi-file `MiniML` workspace with 4B Emoji `🚀` + CJK on edited line: 15 incremental `didChange` patches, verify `publishDiagnostics`, `hover` at post-Emoji UTF-16 column, and cross-file `definition` coordinates | `CustomRun` |
| `conformance` | `lsp_tolerant_completion_and_cancel_request` | (a) Trigger `completion` on incomplete `let x = Foo.` and `let y = ma` (must return valid candidates without crash); (b) send `$/cancelRequest` during `--slow-test-delay-ms` request → verify `-32800 RequestCancelled` | `CustomRun` |
| `adversarial` | `lsp_drip_framing_and_exit_without_shutdown` | 1-byte drip `Content-Length` JSON-RPC framing (`#50`); `exit` without `shutdown` returns exit code `1` | `CustomRun` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_workspace_200_incremental_edits` | Workspace of `N=10` vs `10N=100` files (~2,000 total lines) receiving 200 incremental `didChange` + `hover`/`completion` requests | Exact final diagnostics & hover types, `PeakRSS <= M_base + 48 MiB`, `ScalingRatio <= 25.0`, timeout `45s` | `DP-02`, `DP-04`, `DP-08`, `DP-09`, `DP-13` |

---

## 6. Stdlib Reuse Contract (`lspx`)

Export from `lspx` for `#96–#100`:
- `UTF8ToUTF16Pos`, `UTF16ToByteOffset`
- `Workspace` (`OpenDoc`, `ApplyIncrementalChange`, `Hover`, `Definition`, `Complete`)
- `ServeLSP`
