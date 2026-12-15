# Challenge #33: Two-Phase CommonMark 0.31.2 Core Markdown Compiler (`commonmark`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#33` / `commonmark` |
| **Stage** | Stage 4 — Automata, Parsing, Diff, Time & Graph Engines (`#31–#40`) |
| **Host Primitive Tier** | `L1` (`argv`, regular file I/O, stdio) |
| **Harness Mode** | `cli-stdio` + `fs-sandbox` |
| **Primary Breakthrough** | Context-sensitive **two-phase AST compiler** (Phase 1 incremental open-block tree construction → Phase 2 inline delimiter-stack resolution) and context-aware HTML5 code generation |
| **Design Pressures** | `DP-01` (Pathological unclosed `*a *a ...` & `[[[[...` delimiter-stack quadratic trap), `DP-03` (Deep nested blockquotes/lists) |
| **Contributes Stdlib** | `mdownx` — Two-phase CommonMark 0.31.2 core parser, AST & HTML5 renderer |
| **Reuses Stdlib** | `#02` (`utf8x`), `#05` (`mapx`), `#07` (`pathurl`), `#11` (`jsonx`), `#12` (`clispec`) |

---

## 1. Objective & Real-World Utility

Build `commonmark`, a clean-room Markdown-to-HTML compiler implementing the **CommonMark 0.31.2** two-phase parsing architecture (block structure + inline delimiter stack) over an explicitly pinned, XSS-safe core subset so every implementation agrees byte-for-byte on official CommonMark HTML5 outputs.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L1`)**: `argv`, `stdin`/`stdout`/`stderr`, regular file read, `exit`.
- **Honor-System Guideline**: Implement both the Phase 1 block tree builder and Phase 2 inline delimiter-stack resolver directly in `mdownx`; do not call `goldmark`, `blackfriday`, `cmark`, `pulldown-cmark`, or `markdown-it`.

---

## 3. Exact CLI & Wire Contract

### Subcommands
```text
commonmark render [FILE]
commonmark ast    [FILE]
```
- `[FILE]`: Optional Markdown input file (`-` or omitted reads `stdin`; normalize `\r\n` and `\r` to `\n`, replace NUL `0x00` with `U+FFFD` per CommonMark §2.3!).
- Unknown subcommand/flags → exit `2`; missing/unreadable file → exit `1`.

### Pinned CommonMark 0.31.2 Core Specification (Byte-Exact HTML5!)

#### Phase 1 — Block Structure
1. **Thematic breaks**: 0–3 leading spaces + 3 or more matching `-`, `*`, or `_` (optional spaces/tabs between) → `<hr />\n`.
2. **ATX headings**: 0–3 leading spaces + 1–6 `#` + space/tab/EOL; optional closing sequence of `#` preceded by space/tab; trim surrounding spaces/tabs → `<hN>...</hN>\n`.
3. **Setext headings**: Non-empty paragraph followed immediately by 0–3 spaces + one or more `=` (`h1`) or `-` (`h2`) with optional trailing spaces/tabs → `<h1|h2>...</h1|h2>\n`.
4. **Indented code blocks**: 4+ leading spaces (tabs expanded to 4-column tab stops) not interrupting a paragraph; blank lines trimmed from start/end → `<pre><code>...</code></pre>\n`.
5. **Fenced code blocks**: 0–3 leading spaces + 3+ backticks `` ` `` (info string may not contain `` ` ``) or 3+ tildes `~`; first whitespace-delimited word of info string (with backslash unescaping + entity decoding) emits `<pre><code class="language-<word>">...</code></pre>\n` (no `class` if empty); closing fence of same char with length $\ge$ opening fence; strip up to opening-fence indentation spaces from content lines.
6. **Blockquotes**: 0–3 leading spaces + `>` + optional 1 space (supports nested `> >`, lazy paragraph continuation) → `<blockquote>\n...</blockquote>\n`.
7. **Lists (Unordered & Ordered, Tight vs Loose)**:
   - Unordered markers `-`, `+`, `*`; ordered markers 1–9 digits + `.` or `)` (emit ` start="N"` on `<ol>` iff `N != 1`).
   - Adjacent lists with different bullet chars or different ordered delimiters (`.` vs `)`) start separate lists.
   - **Tight vs Loose**: A list is **loose** if any two of its constituent block elements are separated by a blank line, or if any item directly contains two block-level elements separated by a blank line; otherwise **tight**. Tight list items omit `<p>...</p>` around direct paragraph children; loose list items wrap paragraphs in `<p>...</p>`.
8. **Link reference definitions**: `[label]: destination` with optional `"title"` / `'title'` / `(title)` (label normalized by trimming, collapsing internal whitespace to single space, and ASCII case-folding; **first definition wins**!). Consumed before paragraph rendering; produces no HTML block of its own.
9. **Paragraphs**: `<p>...</p>\n` (trim leading/trailing spaces on lines).
10. **Safe-HTML Rule**: Raw HTML blocks and raw inline HTML tags are **NOT passed through raw** — `<` is escaped to `&lt;` and `>` to `&gt;` everywhere outside valid CommonMark autolinks, making output 100% XSS-safe and unambiguous!

#### Phase 2 — Inline Structure (Delimiter Stack)
1. **Backslash escapes**: `\` before any of the 32 ASCII punctuation characters (`!"#$%&'()*+,-./:;<=>?@[\]^_`{|}~`) emits the literal character (HTML-escaped on output).
2. **Entities & numeric character references**:
   - Decimal `&#1..7digits;` and hex `&#x1..6hex;` (codepoint `0`, surrogates `0xD800..0xDFFF`, or `> 0x10FFFF` decode to `U+FFFD` per CommonMark §2.5).
   - Pinned named entities: `&amp;` (`&`), `&lt;` (`<`), `&gt;` (`>`), `&quot;` (`"`), `&apos;` (`'`), `&nbsp;` (`U+00A0`), `&copy;` (`©`), `&mdash;` (`—`), `&ndash;` (`–`), `&hellip;` (`…`).
3. **Code spans**: $k$ backticks matched by exact $k$ backticks (higher precedence than emphasis/links!); convert `\n` to `' '`; if non-empty, not all spaces, and starts AND ends with `' '`, strip one space from each end → `<code>...</code>`.
4. **Emphasis & Strong (`*` and `_`, CommonMark §6.2)**:
   - Compute exact `left_flanking` and `right_flanking` flags using Unicode whitespace & ASCII punctuation rules.
   - `_` intraword rule: `_` can open iff `left_flanking && (!right_flanking || preceded_by_punct)`; can close iff `right_flanking && (!left_flanking || followed_by_punct)` (so `foo_bar_baz` stays literal while `foo*bar*baz` becomes `foo<em>bar</em>baz`!).
   - **Rule of 3**: if either opener or closer can BOTH open and close, and `(opener_orig_len + closer_orig_len) % 3 == 0` while NOT both divisible by 3, they CANNOT match!
   - Match 2 chars at a time for `<strong>`, 1 char for `<em>`; links take precedence over emphasis so emphasis never crosses link boundaries (CommonMark 0.31.2 Example 517: `*foo [bar*](url)` → `*foo <a href="url">bar*</a>`).
5. **Links & Images**:
   - Inline `[text](dest "title")` (angle-bracket `<dest>` or balanced-paren `dest`), full reference `[text][label]`, collapsed `[label][]`, shortcut `[label]`.
   - Images `![alt](dest "title")` / reference images: alt text is plain rendered text of child inlines (`alt="..."`).
   - Percent-encode unsafe URL characters (` `, `<`, `>`, `"`, non-ASCII UTF-8 bytes) via `#07` `pathurl` while preserving already-valid `%XX` escapes!
   - Nested links are disallowed (inner link wins; outer `[` becomes literal text!).
6. **Autolinks**:
   - URI autolink `<scheme:rest>` (scheme 2–32 chars `[A-Za-z][A-Za-z0-9+.-]*`, no spaces/`<`/`>`) → `<a href="...">...</a>`.
   - Email autolink `<local@domain>` → `<a href="mailto:...">...</a>`.
7. **Line breaks**:
   - Hard break: 2+ spaces before `\n` OR `\` immediately before `\n` → `<br />\n`.
   - Soft break: `\n` inside paragraph → `\n`.
8. **HTML Escaping**: `&` → `&amp;`, `<` → `&lt;`, `>` → `&gt;`, `"` → `&quot;`.

### Subcommand 2: `commonmark ast [FILE]`
Emits deterministic JSON AST + `\n` (`CanonicalJSON` oracle):
- Node types and exact fields:
  - `"document"`, `"paragraph"`, `"blockquote"`, `"list_item"`: `{"type": "...", "children": [...]}`
  - `"heading"`: `{"type": "heading", "level": 1..6, "children": [...]}`
  - `"list"`: `{"type": "list", "ordered": bool, "tight": bool, "children": [...]}` (plus `"start": int` **only when `ordered == true`**, omitted when `ordered == false`!)
  - `"code_block"`: `{"type": "code_block", "info": string, "literal": string}` (`"info": ""` when none)
  - `"thematic_break"`, `"soft_break"`, `"hard_break"`: `{"type": "..."}`
  - `"text"`, `"code"`: `{"type": "...", "literal": string}`
  - `"emph"`, `"strong"`: `{"type": "...", "children": [...]}`
  - `"link"`, `"image"`: `{"type": "...", "destination": string, "title": string, "children": [...]}` (`"title": ""` always present when no title)

### Exit Codes
- `0`: Success.
- `1`: File open/read error.
- `2`: CLI usage error.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### Two-Phase Parser + $O(n)$ Pruned Delimiter Stack (`DP-01` Anti-Quadratic!)
```text
FUNCTION parse_commonmark(input: String) -> DocNode:
    // Phase 1: Incremental block structure
    doc = DocNode{type: "document", children: [], open: true}
    refs = Map<String, LinkDef>{}
    FOR line IN split_lines(normalize_newlines(input)):
        process_block_line(doc, refs, line)
    close_all_open_blocks(doc, refs)

    // Phase 2: Resolve inlines on every leaf block (headings & paragraphs)
    FOR leaf IN walk_leaf_blocks(doc):
        leaf.children = parse_inlines(leaf.raw_text, refs)
    RETURN doc

// CommonMark §6.2 process_emphasis with openers_bottom pruning (O(n) worst-case!)
FUNCTION process_emphasis(delims: List<Delim>, stack_bottom: int):
    // openers_bottom[delim_char][closer_len % 3][can_open] prevents re-scanning dead openers!
    openers_bottom = init_table(stack_bottom)
    closer_idx = stack_bottom + 1

    WHILE closer_idx < len(delims):
        closer = delims[closer_idx]
        IF NOT closer.can_close OR (closer.ch != '*' AND closer.ch != '_'):
            closer_idx += 1; CONTINUE

        // Search backwards ONLY down to openers_bottom!
        bottom = openers_bottom[closer.ch][closer.orig_len MOD 3][closer.can_open]
        opener_idx = find_matching_opener(delims, closer_idx - 1, bottom, closer)

        IF opener_idx >= 0:
            use_delims = if delims[opener_idx].len >= 2 AND closer.len >= 2 then 2 else 1
            wrap_nodes_in_emph_or_strong(delims[opener_idx].node, closer.node, use_delims)
            remove_delimiters_between(delims, opener_idx, closer_idx)
            delims[opener_idx].len -= use_delims
            closer.len             -= use_delims
            IF delims[opener_idx].len == 0: remove_delim(delims, opener_idx)
            IF closer.len == 0: remove_delim(delims, closer_idx)
        ELSE:
            // Record new floor so future closers of same class never re-scan failed prefix!
            openers_bottom[closer.ch][closer.orig_len MOD 3][closer.can_open] = closer_idx - 1
            IF NOT closer.can_open: remove_delim(delims, closer_idx)
            ELSE: closer_idx += 1
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `headings_paragraphs_breaks` | ATX `#`..`######`, Setext `===`/`---`, thematic break `---`, hard breaks (`  \n`, `\\\n`) + `ast` JSON check | `ExactBytes` / `CanonicalJSON` |
| `conformance` | `code_blocks_and_spans` | Indented code, backtick/tilde fenced code with `language-go`, code spans stripping outer spaces & higher precedence than `*` | `ExactBytes` |
| `conformance` | `lists_tight_loose_quotes` | Nested tight vs loose `<ul>`/`<ol start="3">`, marker-change list splits, nested `<blockquote>` with lazy continuation | `ExactBytes` |
| `conformance` | `emphasis_rule_of_3` | CommonMark §6.2 official vectors: `foo*bar*baz` vs `foo_bar_baz`, `***foo***`, `**foo*bar***`, `*foo [bar*](url)` | `ExactBytes` |
| `conformance` | `links_refs_images_auto` | Inline, full/collapsed/shortcut reference links (first-def-wins, case-folded), images with nested emph in alt, URI & email autolinks, URL `%`-encoding | `ExactBytes` |
| `conformance` | `escapes_entities_safe_html` | All punctuation escapes, `&#x1F600;`, `&#0;`→`U+FFFD`, pinned named entities, raw `<script>` safely escaped to `&lt;script&gt;` | `ExactBytes` |
| `adversarial` | `empty_nul_crlf_cli` | Empty input, `\r\n`, NUL `0x00`→`U+FFFD`, nested links `[a [b](u1)](u2)` (inner link wins); bad subcmd → exit `2` | `ExactBytes` / `ExitAndNonEmptyStderr` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_pathological_delims` | CommonMark quadratic killers: 5,000 × `*a `, 5,000 × `[` brackets, 2,000 × `*_a `, 200-deep `> > ...` blockquotes | Exact HTML SHA-256 verified, `PeakRSS <= M_base + 32 MiB`, timeout `10s` | `DP-01` (proves `openers_bottom` pruning!), `DP-03` |
| `stress_scaling_doc` | $N = 200$ vs $10N = 2{,}000$ rich Markdown sections | Exact HTML SHA-256 verified, `ScalingRatio <= 25.0`, `PeakRSS <= M_base + 48 MiB`, timeout `30s` | `DP-01` |

---

## 6. Stdlib Reuse Contract (`mdownx`)

Export from `mdownx` for `#34–#100`:
- `Parse(markdown) -> DocNode` (two-phase AST)
- `RenderHTML(doc) -> String`
