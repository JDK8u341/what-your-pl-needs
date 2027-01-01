# Challenge #17: Streaming W3C XML 1.0 Pull-Parser, Namespace Scoper & C14N Canonicalizer (`xml-stream`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#17` / `xml-stream` |
| **Stage** | Stage 2 — Structured Data, Streaming Markup, Diagnostics & Clock (`#11–#20`) |
| **Host Primitive Tier** | `L1` (`argv`, regular file I/O) |
| **Harness Mode** | `cli-stdio` + `fs-sandbox` |
| **Primary Breakthrough** | Constant-memory pull/StAX streaming tree parser, lexical `xmlns`/`xmlns:prefix` namespace scope stack, mixed-content & duplicate-attribute validation, Billion-Laughs DTD entity-bomb defense, and W3C Canonical XML (C14N 1.0 core) |
| **Design Pressures** | `DP-02` (XML 1.0 legal char set & `\r\n`/`\r` normalization), `DP-03` (Mismatched tag stack & max depth guard), `DP-06` (50 MB streaming `validate` / `query-path` in `M_base + 24 MiB` RSS) |
| **Contributes Stdlib** | `xmlx` — Streaming W3C XML 1.0 pull-parser (`NextEvent`), namespace resolver, and C14N 1.0 serializer (reused by `#48` JUnit XML & `#82` SVG!) |
| **Reuses Stdlib** | `#01` (`coreio`), `#02` (`utf8x`), `#05` (`mapx`), `#06` (`sortx`), `#11` (`jsonx`), `#12` (`clispec`) |

---

## 1. Objective & Real-World Utility

Build `xml-stream`, a streaming **W3C XML 1.0 (Fifth Edition)** pull-parser (StAX-style), namespace resolver, and **W3C Canonical XML (C14N 1.0)** serializer. Unlike JSON (`#11`, pure recursive value trees) and TOML (`#13`, path-indexed config maps), XML combines ordered mixed content, attributes, lexical namespace inheritance (`xmlns`), entity expansion security boundaries (Billion Laughs / XXE), and giant streaming documents (JUnit reports, SVG graphics, RSS/Atom feeds, SAML/XMLDSig).

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L1`)**: `argv`, `stdin`/`stdout`/`stderr`, regular file read, `exit`.
- **Honor-System Guideline**: Implement the streaming XML 1.0 pull state machine, namespace scope stack, DTD entity-budget guard, and C14N 1.0 serializer in `xmlx`; do not call `encoding/xml`, `libxml2`, `expat`, Python `xml.etree`, or JVM JAXP.

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
xml-stream <subcommand> [FLAGS] [FILE]
```
If `FILE` is omitted or `-`, read from `stdin`.

### Core XML 1.0 & Namespaces 1.0 Well-Formedness Rules
1. **UTF-8 & Legal XML 1.0 Characters**:
   - Input must be valid UTF-8 (strip optional leading UTF-8 BOM `0xEF 0xBB 0xBF`).
   - Every decoded character (both literal and decoded from `&#DDD;` / `&#xHHH;`) MUST satisfy XML 1.0 Fifth Edition `Char`:
     `#x9 | #xA | #xD | [#x20-#xD7FF] | [#xE000-#xFFFD] | [#x10000-#x10FFFF]`.
   - Control bytes `0x00–0x08`, `0x0B`, `0x0C`, `0x0E–0x1F`, surrogates, `U+FFFE`, `U+FFFF`, or `&#0;` → well-formedness error (exit `1`).
2. **End-of-Line Normalization (XML 1.0 §2.11)**:
   - Before parsing, normalize literal `\r\n` and standalone `\r` to `\n` (character references `&#13;` / `&#xD;` produce literal `\r` without normalization).
3. **Document Structure**:
   - Optional XML declaration `<?xml version="1.0" ...?>` only at byte 0 (after optional BOM); optional comments, PIs, whitespace, and optional single `<!DOCTYPE ...>` prolog.
   - **Exactly one root element**: 0 root elements, 2 root elements, or non-whitespace text outside the root element → exit `1`.
   - Start/end tags must match exactly (`<a><b></a></b>` → exit `1`); self-closing `<a/>` emits `StartElement` immediately followed by `EndElement`.
   - Element nesting depth exceeding `--max-depth` (default `256`) → exit `1`.
4. **Attributes, Comments, CDATA, PIs**:
   - Attribute values must be quoted with `"..."` or `'...'`, cannot contain raw `<`, and undergo XML 1.0 §3.3.3 whitespace normalization (literal `\t`, `\n`, `\r` → single ASCII space `' '`; `&#x9;`, `&#xA;`, `&#xD;` stay literal `\t`, `\n`, `\r`).
   - Duplicate raw attribute names (`<a x="1" x="2"/>`) OR duplicate expanded `(ns_uri, local_name)` attributes (`<a xmlns:p="urn:u" xmlns:q="urn:u" p:k="1" q:k="2"/>`) → exit `1`.
   - Comments `<!-- ... -->`: MUST NOT contain `--` inside the comment body and MUST NOT end with `--->` → exit `1`.
   - CDATA `<![CDATA[ ... ]]>`: valid only inside the root element; `]]>` is prohibited in ordinary element text → exit `1`.
   - Processing Instructions `<?target data?>`: target cannot be case-insensitive `xml` (except initial XML declaration).
5. **Namespaces (`xmlns` / `xmlns:prefix`)**:
   - Implicit built-in binding: `xml` → `"http://www.w3.org/XML/1998/namespace"`. Prefix `xmlns` is reserved.
   - `xmlns="uri"` sets the default element namespace for this element and descendants (`xmlns=""` unbinds default namespace).
   - `xmlns:p="uri"` binds prefix `p` to `uri` (`uri` MUST NOT be empty `""` in XML Namespaces 1.0 → exit `1`; cannot rebind `xml` to another URI or bind any prefix to `http://www.w3.org/2000/xmlns/` → exit `1`).
   - **Critical Rule**: Unprefixed elements inherit the default `xmlns`; **unprefixed attributes NEVER inherit the default namespace** (their `ns` is always `""`). Any prefixed element or attribute whose prefix is unbound → exit `1`. Multiple colons in a QName (`a:b:c`) or empty prefix/local (`:a`, `a:`) → exit `1`.
6. **Entities & Billion-Laughs / XXE Bomb Defense**:
   - Predefined entities: `&amp;` (`&`), `&lt;` (`<`), `&gt;` (`>`), `&quot;` (`"`), `&apos;` (`'`). Unknown entity `&foo;` → exit `1`.
   - Internal DTD subset `<!DOCTYPE root [ <!ENTITY name "val"> ... ]>`:
     - External entities (`SYSTEM` / `PUBLIC` keywords in `<!ENTITY ...>`) → **XXE rejected immediately** (exit `1`).
     - Maintain active entity expansion stack: if `&name;` expands `&name;` directly or indirectly → **recursive entity rejected** (exit `1`).
     - Track cumulative entity expansions across the document (`--max-entity-expansions`, default `10000`) AND cumulative entity-expanded bytes (`--max-entity-bytes`, default `1048576` = 1 MiB). Exceeding EITHER limit immediately aborts with diagnostic to `stderr` and exits `1`!

### Subcommands
1. **`xml-stream validate [--max-depth <D>] [--max-entity-expansions <E>] [--max-entity-bytes <B>] [FILE]`**
   - Streams the document in $O(\text{depth})$ memory validating all rules above.
   - On success, writes one line to `stdout` and exits `0`:
     `elements=<count> max_depth=<depth> namespaces=<distinct_nonempty_uris>\n`
     *(Count distinct non-empty URIs explicitly declared via `xmlns`/`xmlns:*` in the document.)*
2. **`xml-stream events [FILE]`**
   - Emits one compact JSON object per line (JSONL) to `stdout` for each pull event inside the document (excluding `<?xml ...?>`, `<!DOCTYPE ...>`, and whitespace outside root):
     - Start element: `{"type":"start","name":"<qname>","ns":"<uri>","local":"<local>","attrs":{"<qname>":"<val>",...}}` (`attrs` excludes `xmlns`/`xmlns:*` declarations; keys sorted lexicographically).
     - End element: `{"type":"end","name":"<qname>","ns":"<uri>","local":"<local>"}`
     - Text (coalesced between markup tokens; emit only when non-empty): `{"type":"text","value":"<decoded>"}`
     - CDATA: `{"type":"cdata","value":"<raw>"}`
     - Comment: `{"type":"comment","value":"<body>"}`
     - Processing Instruction: `{"type":"pi","target":"<t>","data":"<d>"}`
3. **`xml-stream c14n [FILE]`**
   - Streams **W3C Canonical XML 1.0 (without comments)** core subset to `stdout` (UTF-8, `\n` line endings, no XML decl, no DTD, no comments, no extra trailing newline):
     - Empty elements expanded: `<a/>` → `<a></a>`.
     - CDATA converted to canonical escaped text.
     - Text escaping: `&` → `&amp;`, `<` → `&lt;`, `>` → `&gt;`, `\r` → `&#xD;`.
     - Attribute value escaping (always double-quoted, single `' '` before each attr): `&` → `&amp;`, `<` → `&lt;`, `"` → `&quot;`, `\t` → `&#x9;`, `\n` → `&#xA;`, `\r` → `&#xD;`.
     - **Canonical Namespace Declarations**: Emit `xmlns="..."` / `xmlns:p="..."` on an element iff declared on this element AND its bound URI differs from the parent scope's active binding for that same prefix (suppress redundant re-declarations and suppress `xmlns=""` when parent default is already `""`). Emit namespace declarations BEFORE regular attributes, sorted lexicographically by prefix (`xmlns` default first, then `xmlns:a`, `xmlns:b`, ... by UTF-8 byte order).
     - **Canonical Regular Attributes**: Sorted by `(namespace_uri ASC, local_name ASC)` by UTF-8 byte order (`namespace_uri = ""` for unprefixed attributes, so unprefixed attributes precede prefixed ones).
     - Outside-root PIs: emit `<?target data?>` (or `<?target?>` if data empty) separated by `\n` before/after the root element per C14N 1.0 §2.3.
4. **`xml-stream query-path --path <SLASH_PATH> [FILE]`**
   - `<SLASH_PATH>` is a `/`-separated sequence of **local** element names starting with `/` (e.g., `/catalog/book/title`; empty or not starting with `/` → exit `2`).
   - Streams the document in $O(\text{depth})$ RAM; for every element whose open-tag local-name stack matches `<SLASH_PATH>`, emits its concatenated text/CDATA content (with `\r`/`\n` replaced by single space `' '`) followed by `\n`.

### Exit Codes
- `0`: Success.
- `1`: Malformed XML, unbound prefix, duplicate attribute, DTD entity bomb / XXE, depth exceeded, or file I/O error.
- `2`: Invalid CLI subcommand/flags.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### StAX Pull-Parser + Namespace Stack + Entity Budget Guard (`xmlx`)
```text
STRUCT NsFrame { bindings: Map<String, String> }   // "" -> default ns, "p" -> uri
STRUCT Parser:
    stream:       BufferedChunkReader              // #01 coreio + #02 utf8x
    elem_stack:   Array<{qname, ns, local}>
    ns_stack:     Array<NsFrame>                   // initialized with {"xml": XML_NS}
    dtd_entities: Map<String, String>
    exp_count:    int; exp_bytes: int
    pending_end:  Option<{qname, ns, local}>       // for <tag/> self-closing!

FUNCTION next_event(p: Parser) -> Result<Option<Event>, Error>:
    IF p.pending_end.is_some():
        ev = p.pending_end.take()
        pop(p.elem_stack); pop(p.ns_stack)
        RETURN Ok(Some(EndElement(ev)))

    IF p.stream.peek() == EOF:
        IF len(p.elem_stack) > 0: RETURN Err("unclosed element at EOF")
        IF NOT p.seen_root: RETURN Err("missing root element")
        RETURN Ok(None)

    IF p.stream.peek() == '<':
        RETURN parse_markup(p)     // <!--, <![CDATA[, <?, <!DOCTYPE, </end>, <start ...>
    ELSE:
        text = read_and_expand_text(p, stop_at='<')?
        IF len(p.elem_stack) == 0:
            IF trim_xml_ws(text) != "": RETURN Err("text outside root")
            RETURN next_event(p)   // skip prolog/epilog whitespace
        RETURN Ok(Some(Text(text)))

FUNCTION expand_entity(p: Parser, name: String, active_stack: Set<String>, out: Bytes) -> Result<(), Error>:
    IF name IN {"amp","lt","gt","quot","apos"}: push_predefined(out, name); RETURN Ok(())
    IF NOT p.dtd_entities.has(name): RETURN Err("unknown entity: " + name)
    IF name IN active_stack: RETURN Err("recursive entity reference: " + name)
    p.exp_count += 1
    IF p.exp_count > p.max_entity_expansions: RETURN Err("DTD entity expansion count exceeded")

    body = p.dtd_entities.get(name)
    add(active_stack, name)
    FOR token IN scan_entity_refs(body):
        IF token.is_ref():
            expand_entity(p, token.name, active_stack, out)?
        ELSE:
            p.exp_bytes += len(token.bytes)
            IF p.exp_bytes > p.max_entity_bytes: RETURN Err("DTD entity expansion byte budget exceeded")
            append(out, token.bytes)
    remove(active_stack, name)
    RETURN Ok(())
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `validate_and_events` | Valid XML with attributes, mixed text/CDATA, comments, PIs, self-closing tags → `validate` summary & JSONL `events` | `ExactBytes` / `CanonicalJSON` |
| `conformance` | `xmlns_scoping_shadowing` | Default `xmlns`, prefixed `xmlns:a`/`xmlns:b`, nested re-binding & `xmlns=""` unbinding, unprefixed attr stays `ns=""`, reserved `xml:lang` | `CanonicalJSON` |
| `conformance` | `c14n_canonical_vectors` | W3C C14N 1.0: self-closing expansion, comment stripping, redundant `xmlns` removal, namespace prefix sort, `(ns_uri, local)` attr sort, `&#xD;`/`&#xA;`/`&#x9;` escaping, CRLF normalization | `ExactBytes` |
| `conformance` | `entities_charrefs_query` | Predefined entities, decimal/hex char refs (`&#x1F600;`), internal benign `<!ENTITY>`, `query-path /catalog/book/title` | `ExactBytes` |
| `adversarial` | `malformed_xml_corpus` | Crossed tags `<a><b></a></b>`, duplicate attr, duplicate expanded `(ns,local)` attr, unbound prefix `<p:a/>`, illegal `0x00`/`&#0;`, `--` in comment, `]]>` in text, two roots, empty input → exit `1` | `ExitAndNonEmptyStderr` |
| `adversarial` | `billion_laughs_and_xxe` | Classic 1 KB `<lol9>` exponential DTD bomb, cyclic `a -> b -> a` entity, `<!ENTITY x SYSTEM "file:///etc/passwd">`, 300-deep nesting (`--max-depth 256`) → exit `1` in `< 500ms`! | `ExitAndNonEmptyStderr` |
| `adversarial` | `cli_errors` | Unknown subcommand, invalid `--path no-leading-slash`, missing file → exit `2` / `1` | `ExitAndNonEmptyStderr` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_stream_50mb_validate` | 50 MB XML (~600,000 items) through validate | Exact counts/hash, `PeakRSS <= M_base + 24 MiB`, timeout `30s` | `DP-06` (true pull-streaming; kills DOM-loading parsers!) |
| `stress_stream_50mb_query` | 50 MB XML (~600,000 items) through query-path | Exact counts/hash, `PeakRSS <= M_base + 24 MiB`, timeout `30s` | `DP-06` (true pull-streaming; kills DOM-loading parsers!) |
| `stress_scaling_xml` | Streaming `validate` on `N=20,000` vs `10N=200,000` elements with attributes & namespaces | `ScalingRatio <= 25.0`, timeout `30s` | `DP-01`, `DP-06` |

---

## 6. Stdlib Reuse Contract (`xmlx`)

Export from `xmlx` for `#18–#100`:
- `PullParser` (`NewPullParser`, `NextEvent() -> (Event, bool, error)`) — directly reused by `#48` (JUnit XML verification) and `#82` (2D SVG vector rasterizer)!
- `Canonicalize(r Reader, w Writer) error` (W3C C14N 1.0)
