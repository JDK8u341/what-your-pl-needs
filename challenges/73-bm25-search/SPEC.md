# Challenge #73: Full-Text Inverted Index & BM25/Phrase Search Engine (`bm25-search`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#73` / `bm25-search` |
| **Stage** | Stage 8 — Storage Engines, Search & Data Systems (`#71–#80`) |
| **Host Primitive Tier** | `L1+L2` (regular file I/O, `libm` `log` for Okapi BM25 IDF) |
| **Harness Mode** | `fs-sandbox` (`cli-stdio`) |
| **Primary Breakthrough** | Disk-persisted **Inverted Index** with **Delta + Varint** compressed posting lists (`#26`), **Skip Pointers** enabling sublinear `AND` intersection (`high_freq AND low_freq`), **positional phrase & `NEAR/k` proximity** verification, boolean query AST (`#34`), and **Okapi BM25** Top-K MinHeap ranking |
| **Design Pressures** | `DP-01` (High-frequency 10k-doc posting list intersected with 5-doc rare term MUST use skip pointers rather than scanning all 10k postings; Top-K heap avoids full-corpus sort), `DP-02` (UTF-8 tokenization across combining accents, punctuation, and CJK characters via `#02 utf8x`), `DP-12` (Compressed Delta+Varint posting size `< 45%` of raw 32-bit docID arrays), `DP-14` (Deterministic Okapi BM25 `f64` scoring within `1e-5` tolerance and `(score DESC, doc_id ASC)` tie-breaking) |
| **Contributes Stdlib** | `bm25x` — UTF-8 tokenizer/normalizer, Delta+Varint skip-list posting codec, boolean/phrase/NEAR evaluator, and Okapi BM25 Top-K ranker |
| **Reuses Stdlib** | `#02` (`utf8x`), `#05` (`mapx`), `#06` (`sortx`), `#11` (`jsonx`), `#26` (`bitpackx`), `#32` (`regexx`), `#34` (`jpathx`) |

---

## 1. Objective & Real-World Utility

Build `bm25-search`, a Mini-Lucene/Tantivy disk-persisted full-text search engine (`bm25x`) strictly within `L1+L2` primitives. Given a JSONL corpus of documents, `bm25-search` tokenizes UTF-8 text, builds compressed Delta+Varint posting lists with skip blocks on disk, and evaluates boolean queries (`AND`, `OR`, `NOT`), exact/proximity phrases (`"quick fox"`, `NEAR/3`), and Okapi BM25 Top-K ranked queries.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L1+L2`)**: `argv`, `stdin`/`stdout`/`stderr`, regular file read/write (`L1`), and `libm` natural logarithm `log` (`L2`). Zero networking (`L4`) or concurrency (`L5`) required.
- **Honor-System Guideline**: Implement the UTF-8 tokenizer, Delta+Varint posting compression (`#26 bitpackx`), skip-pointer intersection, phrase/proximity position matcher, and Okapi BM25 ranker yourself in `bm25x`; do not call Lucene, Tantivy, Bleve, SQLite FTS5, or external search libraries.

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
bm25-search <subcommand> [FLAGS]
```
Unknown subcommand or invalid flags -> `stderr`, exit `2`.

### Subcommands
1. **`bm25-search index --input <CORPUS.jsonl> --index <INDEX_DIR> [--skip-stride 128]`**:
   - Input JSONL: one object per line `{"id": <uint32 doc_id>, "text": "<utf8>"}` (missing/invalid JSON or non-UTF8 -> `stderr`, exit `1`).
   - **Canonical Tokenization**:
     - Scan Unicode scalar values (`#02 utf8x`): split on any scalar that is NOT an ASCII letter/digit or non-ASCII Unicode letter/digit (`> 0x7F` non-punctuation/non-whitespace); lowercase ASCII `A-Z -> a-z` (`#32 regexx` / scalar classification). Each emitted token receives sequential 0-based `pos = 0, 1, 2, ...` within the document (`doc_len` = total token count).
   - Writes disk index into `<INDEX_DIR>`:
     - `postings.bin`: Delta+Varint (`#26 bitpackx`) compressed `(doc_id, tf, pos_deltas...)` per term, partitioned into blocks of `skip_stride` postings with a skip table `(max_doc_id, byte_offset)`.
     - `dict.bin` / `docs.bin` / `meta.json`: term -> `(df, postings_offset, postings_len, skip_offset)`, per-doc `doc_len`, `total_docs (N)`, `avg_doc_len (avgdl)`, and `raw_docid_bytes` vs `compressed_postings_bytes`.
   - Prints JSON summary `{"docs": <N>, "terms": <V>, "compressed_postings_bytes": <B>, "raw_docid_bytes": <R>}` to `stdout`, exit `0`.
2. **`bm25-search query --index <INDEX_DIR> --q <QUERY> [--top 20] [--k1 1.2] [--b 0.75]`**:
   - Query Syntax (parsed with `#34 jpathx` Pratt precedence style):
     - Terms: `word`
     - Phrase: `"word1 word2 ..."` (exact consecutive token positions `p, p+1, ...`)
     - Proximity: `NEAR/k(word1, word2)` or `"word1 word2"~k` (match if `0 < abs(pos1 - pos2) <= k` or `pos2 - pos1` within `k`, specify: `abs(pos(w1) - pos(w2)) <= k` when `w1 != w2` and distinct positions!)
     - Boolean operators: `AND`, `OR`, `NOT`, parentheses `(...)` (precedence: `NOT` > `AND` > `OR`; default implicit `AND` or explicit; `NOT` only unary filter `A AND NOT B` or universe minus `B`).
   - **Okapi BM25 Formula**:
     $$\text{IDF}(t) = \ln\!\left(\frac{N - \text{df}(t) + 0.5}{\text{df}(t) + 0.5} + 1.0\right)$$
     $$\text{score}(D, Q) = \sum_{t \in Q \cap D} \text{IDF}(t) \cdot \frac{\text{tf}(t, D) \cdot (k_1 + 1)}{\text{tf}(t, D) + k_1 \cdot \left(1 - b + b \cdot \frac{|D|}{\text{avgdl}}\right)}$$
   - Ranking: sort matched documents by `(score DESC, doc_id ASC)` (using `#26 bitpackx` Top-K MinHeap + `#06 sortx`), return top `K` (`--top 0` returns all matches).
   - Output Canonical JSON (`stdout`, exit `0`):
     `{"total_hits": <int>, "hits": [{"doc_id": <u32>, "score": <f64>}, ...]}`
3. **`bm25-search batch --index <INDEX_DIR> [--top 20] [--k1 1.2] [--b 0.75]`**:
   - Reads one query string per line from `stdin`, emits one JSON result line per query to `stdout` (used for 100-query benchmark/conformance batches).

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

```text
// Delta+Varint Posting List with Skip-Pointer Galloping AND Intersection
STRUCT PostingCursor:
    skips:      Array<(max_doc_id: u32, block_off: u64)>
    block_idx:  int
    buf:        Array<(doc_id, tf, positions)>              // only 1 decoded skip block (<= 128) in RAM!
    cur_in_blk: int

FUNCTION cursor_advance_to(c: PostingCursor, target: u32) -> bool:
    IF c.cur_doc >= target: RETURN NOT c.eof
    // Jump over entire compressed blocks via binary search / linear scan on skip table!
    IF c.block_idx < len(c.skips) AND target > c.skips[c.block_idx].max_doc_id:
        idx = lower_bound(c.skips, target, from = c.block_idx + 1)
        IF idx >= len(c.skips): c.eof = true; RETURN false
        c.block_idx = idx
        decode_block(c, c.skips[idx].block_off)           // decompress ONLY the target block!
    WHILE NOT c.eof AND c.cur_doc < target:
        step_next_in_block(c)
    RETURN NOT c.eof

FUNCTION intersect_and(cursors: Array<PostingCursor>) -> Array<u32>:
    sort_by_df_ascending(cursors)                          // drive from RAREST term!
    results = []
    lead = cursors[0]
    WHILE NOT lead.eof:
        cand = lead.cur_doc
        matched = true
        FOR i = 1 TO len(cursors) - 1:
            IF NOT cursor_advance_to(cursors[i], cand): RETURN results
            IF cursors[i].cur_doc != cand:
                // Jump lead directly to cursors[i].cur_doc!
                IF NOT cursor_advance_to(lead, cursors[i].cur_doc): RETURN results
                matched = false; BREAK
        IF matched:
            push_back(results, cand)
            lead.next()
    RETURN results
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `bm25_index_and_ranking` | Index 20 documents; verify Okapi BM25 scores within `1e-5`, `(score DESC, doc_id ASC)` tie-breaking, and `AND`/`OR`/`NOT` boolean filtering | `CustomFunc` (numeric tol `1e-5`) |
| `conformance` | `phrase_proximity_and_utf8` | Verify exact `"new york"` matches only adjacent in-order tokens (rejects `"york new"` and `"new ... york"`); `NEAR/2(alpha, beta)` matches gap `<= 2` and rejects gap `>= 3`; UTF-8 accented & CJK tokens indexed cleanly | `CustomFunc` |
| `conformance` | `skip_pointer_high_low_intersection` | Term `common` in 1,000 docs intersected with `rare` in 3 docs -> verify exact 3 hits and skip blocks jumped without full-list decode | `CustomFunc` |
| `adversarial` | `invalid_query_utf8_and_missing_index` | Unclosed quote/paren in `--q`, invalid UTF-8 input, or missing `--index` -> diagnostic to `stderr`, exit `1`; invalid `--top -1` -> exit `2` | `ExitAndNonEmptyStderr` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_10k_corpus_100_queries` | Index `N = 1,000` vs `10N = 10,000` synthetic UTF-8 documents + execute `batch` of 100 composite boolean / phrase / `high_freq AND low_freq` BM25 Top-20 queries | **100% exact hit sets**, BM25 scores within **`1e-5`**, **`compressed_postings_bytes < 0.45 * raw_docid_bytes`**, `PeakRSS <= M_base + 48 MiB`, `ScalingRatio <= 25.0`, timeout `45s` | `DP-01`, `DP-02`, `DP-12`, `DP-14` |

---

## 6. Stdlib Reuse Contract (`bm25x`)

Export from `bm25x` for `#74–#100`:
- `IndexWriter`, `IndexReader`, `Tokenize`, `QueryAST`, `ScoreBM25`
- Directly reused by `#100 plforge` integrated full-text search service.
