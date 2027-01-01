# Challenge #07: Semantic Path Normalizer & RFC 3986 URL Parser (`pathutil`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#07` / `pathutil` |
| **Stage** | Stage 1 — Bootstrap, UTF-8 Text & Core CLI Foundations (`#01–#10`) |
| **Host Primitive Tier** | `L1` (`argv`, stdio — pure lexical computation, NEVER touches disk!) |
| **Harness Mode** | `cli-stdio` |
| **Primary Breakthrough** | Structured algebraic/record value decomposition, lexical path-traversal jail invariant, RFC 3986 URI state-machine parsing, §5.2/§5.4 relative resolution, and percent-encoding fidelity |
| **Design Pressures** | `DP-02` (Percent-encoding & control-byte boundaries), `DP-04` (Path-traversal jail escape & optional field ergonomics) |
| **Contributes Stdlib** | `pathurl` — Lexical POSIX path normalizer/jail + RFC 3986 URL parser, resolver & query codec |
| **Reuses Stdlib** | `#01` (`coreio`), `#02` (`utf8x`), `#05` (`mapx`) |

---

## 1. Objective & Real-World Utility

Build `pathutil`, a reusable `path` + `url` standard library module with a clean CLI frontend. It provides OS-independent lexical POSIX path normalization and jail confinement (preventing Zip-Slip and directory-traversal vulnerabilities in `#25`, `#46`, `#52`), alongside a strict **RFC 3986** URL parser, relative-reference resolver, and `application/x-www-form-urlencoded` query decoder (directly reused by `#33`, `#52`, `#53`, `#56`, `#61`).

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L1`)**: `argv`, `stdout`/`stderr`, `exit`. Pure lexical computation — do **not** call OS filesystem `realpath`/`stat`!
- **Honor-System Guideline**: Implement lexical path normalization, RFC 3986 parsing/resolution, and percent-decoding yourself; do not delegate to `net/url`, `path.Clean`, `urllib.parse`, or host `URL` classes.

---

## 3. Exact CLI & Wire Contract

All path subcommands treat `/` as the logical separator **regardless of host OS** (Windows or Unix).

### Subcommands
1. **`pathutil norm <PATH>`**
   - Lexically normalizes POSIX `<PATH>`:
     - Collapses repeated `/` into a single `/`.
     - Eliminates `.` segments.
     - Resolves `..` segments: above `/` (absolute paths) `..` clamps to `/`; in relative paths leading `..` segments are preserved.
     - Removes trailing `/` except for root `"/"`.
     - Empty result for relative path becomes `"."`.
   - Prints `<normalized>\n`, exits `0`. Rejects NUL (`\x00`) bytes → exit `1`.
   - Examples: `"/a/b/../c//./"` → `"/a/c"`; `"/../../a"` → `"/a"`; `"a/b/../../.."` → `".."`; `""` or `"."` → `"."`.

2. **`pathutil rel <BASE> <TARGET>`**
   - Normalizes both `<BASE>` and `<TARGET>` via `norm`.
   - Both MUST be absolute OR both MUST be relative; mixing absolute and relative → diagnostic to `stderr`, exit `1`.
   - Computes shortest relative POSIX path from `<BASE>` to `<TARGET>` (equal paths → `"."`). Prints `<rel>\n`, exits `0`.
   - Examples: `rel /a/b/c /a/d/e` → `"../../d/e"`; `rel /a/b /a/b` → `"."`; `rel a/b a/b/c/d` → `"c/d"`.

3. **`pathutil jail <ROOT> <REL>`**
   - Normalizes `<ROOT>`; `<ROOT>` MUST start with `/` (otherwise exit `1`).
   - Rejects `<REL>` if it starts with `/`, contains `\x00`, or contains `\` backslash traversal attempts (exit `1`).
   - Resolves `<REL>` step-by-step against `<ROOT>`: if any `..` step would ever climb above `<ROOT>` (even if followed by re-entry!), OR if the final normalized path is not equal to `norm(ROOT)` and does not start with `norm(ROOT) + "/"` (preventing the classic `/srv/www` vs `/srv/www2` prefix bug!), print diagnostic to `stderr` and exit `1`!
   - Otherwise print `<resolved_abs_path>\n` and exit `0`.

4. **`pathutil url-parse <URL>`**
   - Strictly parses `<URL>` per **RFC 3986 §3** (supports absolute URIs and relative references).
   - Rejects (exit `1` + stderr): ASCII control chars (`0x00..0x1F`, `0x7F`), raw ASCII space (`0x20`), invalid scheme characters (scheme MUST match `[A-Za-z][A-Za-z0-9+.-]*`), unclosed IPv6 `[` literal, non-numeric or out-of-range port (`> 65535`), or invalid `%` escape (non-hex digits after `%`).
   - Normalizes `scheme` and ASCII `host` to lowercase; preserves IPv6 brackets `[::1]` in `host`.
   - Emits **exactly 7 lines** in fixed order (absent component emits empty value after `=`):
     ```text
     scheme=<val>
     userinfo=<val>
     host=<val>
     port=<val>
     path=<val>
     query=<val>
     fragment=<val>
     ```

5. **`pathutil url-resolve <BASE_URL> <REF_URL>`**
   - `<BASE_URL>` MUST be a valid RFC 3986 URI with a non-empty `scheme` (otherwise exit `1`).
   - `<REF_URL>` MUST be a valid RFC 3986 URI or relative reference (otherwise exit `1`).
   - Resolves `<REF_URL>` against `<BASE_URL>` strictly per **RFC 3986 §5.2** (`Transform References`, `merge`, `remove_dot_segments`) and recomposes via **§5.3**.
   - Prints `<resolved_url>\n`, exits `0`.

6. **`pathutil query-parse <QUERY>`**
   - Strips a single optional leading `?`.
   - If empty, prints `0` bytes and exits `0`.
   - Splits on `&`, skipping empty pairs (e.g., `a=1&&b=2`).
   - For each pair, splits on the **first** `=` (`key` only without `=` yields empty value `""`).
   - Decodes `+` → space (`0x20`) and `%XX` (2 ASCII hex digits) for both `key` and `value`. Malformed `%` (fewer than 2 trailing chars or non-hex digit) → exit `1` + stderr.
   - Emits `<decoded_key>\t<decoded_value>\n` in exact input order, exits `0`.

### Exit Codes
- `0`: Valid input / safe jail path.
- `1`: Path jail escape, incompatible `rel` paths, or malformed URL/percent-encoding.
- `2`: Unknown subcommand or wrong argument count.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### Step-by-Step Lexical Path Jail (`jail`)
```text
FUNCTION jail_resolve(root: String, rel: String) -> Result<String, Error>:
    IF NOT starts_with(root, "/") OR contains_byte(root, 0x00):
        RETURN Err("root must be absolute POSIX path")
    IF starts_with(rel, "/") OR contains_byte(rel, 0x00) OR contains_byte(rel, '\\'):
        RETURN Err("relative path escapes jail")

    base_segs = split_nonempty_segments(norm(root))
    rel_stack = []

    FOR seg IN split(rel, '/'):
        IF seg == "" OR seg == ".":
            CONTINUE
        ELSE IF seg == "..":
            IF len(rel_stack) == 0:
                RETURN Err("path traversal above jail root")   // catches ../www/x!
            pop(rel_stack)
        ELSE:
            push(rel_stack, seg)

    all_segs = concat(base_segs, rel_stack)
    IF len(all_segs) == 0: RETURN Ok("/")
    RETURN Ok("/" + join(all_segs, "/"))
```

### RFC 3986 §5.2.4 `remove_dot_segments`
```text
FUNCTION remove_dot_segments(input: String) -> String:
    in_buf  = input
    out_buf = ""
    WHILE len(in_buf) > 0:
        IF starts_with(in_buf, "../"):
            in_buf = in_buf[3..]
        ELSE IF starts_with(in_buf, "./"):
            in_buf = in_buf[2..]
        ELSE IF starts_with(in_buf, "/./"):
            in_buf = "/" + in_buf[3..]
        ELSE IF in_buf == "/.":
            in_buf = "/"
        ELSE IF starts_with(in_buf, "/../"):
            in_buf = "/" + in_buf[4..]
            out_buf = drop_last_segment(out_buf)
        ELSE IF in_buf == "/..":
            in_buf = "/"
            out_buf = drop_last_segment(out_buf)
        ELSE IF in_buf == "." OR in_buf == "..":
            in_buf = ""
        ELSE:
            // Move first path segment (including optional leading '/') to out_buf
            (seg, rest) = pop_first_segment(in_buf)
            out_buf = out_buf + seg
            in_buf  = rest
    RETURN out_buf
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `norm_and_rel` | `norm` (abs, rel, `//`, `.`, `..`, root clamp) & `rel` (common prefix, sibling, identical) | `ExactBytes` |
| `smoke` | `url_parse_full` | Full URL with userinfo, IPv6 `[2001:db8::1]`, port `8443`, path, query, fragment; lowercase scheme/host | `ExactBytes` |
| `conformance` | `rfc3986_sec541_normal` | All 23 official **RFC 3986 §5.4.1** normal relative resolution vectors against `http://a/b/c/d;p?q` | `ExactBytes` |
| `conformance` | `rfc3986_sec542_abnormal` | All 19 official **RFC 3986 §5.4.2** abnormal relative resolution vectors (`../../../g`, `/./g`, `g;x=1/../y`, etc.) | `ExactBytes` |
| `conformance` | `query_parse_codec` | `?a=hello+world&b=%E6%B1%89%E5%AD%97&flag&a=2` (duplicate keys, UTF-8 `%XX`, `+` space) | `ExactBytes` |
| `adversarial` | `jail_escapes` | Rejects `../etc/passwd`, `../www2/x` (prefix trap!), `sub/../../www/x`, `/abs`, `a\..\b`; accepts `sub/../ok.txt` | `ExactBytes` / `ExitAndNonEmptyStderr` |
| `adversarial` | `malformed_urls_and_pct` | Bad port `:70000`, unclosed `[::1`, bad scheme `1http://a`, raw space, bad `%ZZ` → exit `1`; bad subcmd → exit `2` | `ExitAndNonEmptyStderr` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_deep_dot_segments_norm` | Deep alternating d/../ argv segments via norm (20,000 on Unix; 4,000 on Windows to fit argv) | Exact output, timeout `10s`, `PeakRSS <= M_base + 24 MiB` | `DP-01` (catches $O(n^2)$ string re-slicing in `remove_dot_segments`) |
| `stress_deep_dot_segments_resolve` | Same deep alternating path segments via url-resolve (20,000 on Unix; 4,000 on Windows) | Exact output, timeout `10s`, `PeakRSS <= M_base + 24 MiB` | `DP-01` (catches $O(n^2)$ string re-slicing in `remove_dot_segments`) |

---

## 6. Stdlib Reuse Contract (`pathurl`)

Export from `pathurl` for `#08–#100`:
- `NormPosix(p)`, `RelPosix(base, target)`, `JailResolve(root, rel)` (reused in `#25 tar-arch`, `#31 glob-match`, `#41 fswalk`, `#46 tarbackup`, `#52 http-server`)
- `ParseURL(s)`, `ResolveURL(base, ref)`, `FormatURL(u)`, `PercentDecode(s)`, `ParseQuery(q)` (reused in `#33 commonmark`, `#52`, `#53`, `#56`, `#61`)
