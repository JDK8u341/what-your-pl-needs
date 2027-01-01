# Challenge #61: Bounded-Concurrency Polite Web Crawler & Link Graph Builder (`polite-crawler`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#61` / `polite-crawler` |
| **Stage** | Stage 7 — Concurrency, Resilience & Distributed Systems (`#61–#70`) |
| **Host Primitive Tier** | `L3+L4+L5` (`SIGTERM`/checkpoint `fsync`, TCP sockets, concurrent worker pool & monotonic timers) |
| **Harness Mode** | `net-protocol` (`fs-sandbox`) |
| **Primary Breakthrough** | Deadlock-free **bounded-concurrency web crawler** with coordinator-driven backpressure, per-host monotonic `robots.txt` (`Allow`/`Disallow`/`Crawl-delay`) rate limiting, cycle-safe URL normalization/deduplication (`frontier == empty && in_flight == 0` termination), and `SIGTERM`/stdin-EOF checkpoint resume |
| **Design Pressures** | `DP-07` (Resource lifecycle: clean HTTP connection/FD reuse and zero leaked worker/socket handles on interrupt), `DP-09` (Classic bounded-queue crawler deadlock when workers block pushing newly discovered links while all workers await queue space; per-host politeness vs global concurrency), `DP-13` (Cyclic graph `A -> B -> C -> A` and query-equivalent URL deduplication preventing livelock) |
| **Contributes Stdlib** | `crawlerx` — Bounded-frontier polite crawler scheduler, `robots.txt` evaluator, HTML link extractor, and WAL-backed crawl checkpoint graph builder |
| **Reuses Stdlib** | `#06` (`sortx`), `#07` (`pathurl`), `#11` (`jsonx`), `#31` (`globx`), `#32` (`regexx`), `#47` (`walx`), `#53` (`httpclientx`) |

---

## 1. Objective & Real-World Utility

Build `polite-crawler`, a polite, bounded-concurrency web crawler and link-graph analyzer (`crawlerx`) that crawls multi-host HTTP sites from a seed URL while respecting `robots.txt` rules and per-host `Crawl-delay`, enforces a strict `--max-concurrency` cap and bounded frontier budget without deadlocking, deduplicates cyclic and relative links via RFC 3986 normalization, checkpoints progress to a crash-safe WAL for `--resume`, and emits a canonically sorted link graph in JSON or Graphviz DOT format.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L3+L4+L5`)**: Process signals (`SIGTERM`/`SIGINT`), `fsync` checkpoint persistence (`L3`), raw TCP sockets via `#53 httpclientx` (`L4`), concurrent worker pool / channels / monotonic timers (`L5`).
- **Honor-System Guideline**: Implement the bounded crawl coordinator, `robots.txt` parser/matcher, per-host rate limiter, HTML link extractor, and checkpoint WAL state machine yourself using `#06`, `#07`, `#11`, `#31`, `#32`, `#47`, `#53`; do not call external crawler frameworks (`colly`, `scrapy`, `gocolly`) or `net/http`.

---

## 3. Exact CLI & Wire Contract

### Invocation Modes

#### 1. One-Shot / Resumable Crawl Mode
```text
polite-crawler crawl --seed <URL> [FLAGS]
```
Flags:
- `--seed <URL>`: Required HTTP seed URL (invalid URL -> `stderr`, exit `2`).
- `--max-concurrency <C>`: Integer `>= 1` (default `4`; `< 1` -> exit `2`).
- `--max-queue <Q>`: Integer `>= 1` (default `1024`; `< 1` -> exit `2`).
- `--default-delay-ms <D>`: Default per-host politeness delay in milliseconds when `robots.txt` omits `Crawl-delay` (default `0`, `>= 0`).
- `--max-pages <M>`: Optional maximum pages to fetch (`0` = unlimited until graph exhaustion).
- `--state-dir <DIR>`: Directory for WAL checkpoint (`crawl.wal` via `#47 walx`; required if `--resume` is set).
- `--resume`: Resume from existing `--state-dir` checkpoint without re-fetching already completed URLs.
- `--graceful-eof`: Treat `stdin` EOF (in addition to `SIGTERM`/`SIGINT`) as a graceful interrupt trigger.
- `--format json|dot`: Output format (default `json`; invalid format -> exit `2`).
- `--out <FILE>`: Write output graph to `<FILE>` instead of `stdout`.

#### 2. Daemon / Control-Plane Mode (`net-protocol` Server)
```text
polite-crawler serve --listen 127.0.0.1:0 [--state-dir <DIR>]
```
- Binds TCP listener and immediately flushes `READY 127.0.0.1:<port>\n` to `stdout`.
- Exposes HTTP/1.1 endpoints:
  - `POST /crawl` with JSON `{"seed": "...", "max_concurrency": 4, "max_queue": 64, "default_delay_ms": 0, "max_pages": 0}` -> runs crawl and returns `200 OK` canonical graph JSON.
  - `GET /status` -> returns `200 OK` JSON `{"fetched": <int>, "in_flight": <int>, "queued": <int>}`.
- **Graceful Shutdown Contract**: On **`stdin` EOF**, `SIGTERM`, or `SIGINT`, both `serve` and `crawl` (when `--graceful-eof` is active or on `SIGTERM`/`SIGINT`) stop dispatching new fetches, wait for in-flight HTTP requests to settle (within shutdown grace), `fsync` the WAL checkpoint in `--state-dir`, emit current output if `--out` is set in `crawl`, close all sockets/FDs, and exit `0`.

### URL Normalization, `robots.txt` & Redirect Rules
- Normalize every discovered `<a href="...">` / `<link href="...">` / HTTP `Location` redirect relative to the final fetched page URL (`#07 pathurl`):
  - Resolve relative paths, collapse `.` and `..`, strip `#fragment`, lowercase scheme and host, remove default `:80` port, ignore non-HTTP(S) schemes (`mailto:`, `javascript:`, `data:`), and deduplicate identical normalized URLs.
- Before fetching any page on host `H = (scheme, host, port)`, fetch `http://<host>:<port>/robots.txt` once and cache it for `H`:
  - Parse `User-agent: *` (and `User-agent: wypn-crawler` if present, preferring specific group).
  - Evaluate `Allow` and `Disallow` path-prefix rules (longest matching path prefix wins; on equal length `Allow` wins over `Disallow`). Disallowed URLs MUST receive `0` HTTP requests.
  - Parse `Crawl-delay: <seconds>` (fractional or integer) into `delay_ms = max(robots_delay_ms, default_delay_ms)`.
- Enforce per-host monotonic spacing: consecutive requests to host `H` MUST start at least `delay_ms` apart on the monotonic clock.

### Canonical JSON Output (`stdout` or `--out`, exit `0`)
```json
{
  "seed": "http://127.0.0.1:8080/",
  "nodes": ["http://127.0.0.1:8080/", "http://127.0.0.1:8080/a"],
  "edges": [
    {"from": "http://127.0.0.1:8080/", "to": "http://127.0.0.1:8080/a"}
  ],
  "fetched_count": 2,
  "skipped_robots_count": 1
}
```
- `nodes` sorted lexicographically ASC (`#06 sortx`); `edges` deduplicated and sorted by `(from ASC, to ASC)`.
- `--format dot` emits deterministic `digraph crawl {` with sorted quoted edges `"u" -> "v";` and `}`.

### Exit Codes
- `0`: Crawl completed (or cleanly checkpointed on graceful interrupt) / `serve` cleanly shut down.
- `1`: Checkpoint/I/O error or unrecoverable seed failure.
- `2`: Invalid CLI flags or missing required `--seed`/`--listen`.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

```text
// Deadlock-free Coordinator + Worker Pool:
// Workers NEVER push directly into a blocking bounded queue while holding a worker slot!
// Instead, the single Coordinator owns `seen`, `frontier` (plus WAL spill if len > max_queue),
// `host_next_ready_at`, and `in_flight`.

FUNCTION crawl_run(cfg):
    state = load_wal_checkpoint(cfg.state_dir) IF cfg.resume ELSE empty_state()
    IF NOT cfg.resume:
        enqueue_if_new(state, normalize(cfg.seed))

    WHILE NOT stopping:
        IF state.in_flight == 0 AND frontier_empty(state):
            BREAK                                          // exact termination!

        // Dispatch ready URLs up to cfg.max_concurrency whose host cooldown elapsed
        now = monotonic_now_ms()
        WHILE state.in_flight < cfg.max_concurrency:
            url = pop_next_host_ready_url(state, now)
            IF url == NONE: BREAK
            host = host_key(url)
            IF robots_not_loaded(state, host):
                fetch_and_cache_robots_sync_or_worker(state, host)
            IF NOT robots_allowed(state, host, path(url)):
                state.skipped_robots += 1
                append_wal(WAL_SKIP_ROBOTS, url)
                CONTINUE
            state.host_next_at[host] = monotonic_now_ms() + host_delay_ms(state, host)
            state.in_flight += 1
            spawn_worker(url)                              // worker ONLY fetches & returns result!

        // Wait for either: next worker completion, earliest host cooldown timer, or stop signal
        event = wait_next_event(earliest_host_ready_at(state))
        MATCH event:
            WorkerDone(url, final_url, status, links, err):
                state.in_flight -= 1
                mark_fetched(state, url)
                FOR link IN links:
                    norm = normalize_relative(final_url, link)
                    IF norm != NONE AND NOT seen(state, norm):
                        mark_seen(state, norm)
                        IF len(state.frontier) < cfg.max_queue:
                            push_frontier(state, norm)
                        ELSE:
                            append_wal(WAL_SPILL_PENDING, norm)   // never blocks workers!
                append_wal_batch(WAL_DONE, url, final_url, links)
                refill_frontier_from_spill_if_room(state, cfg.max_queue)
            StopSignal:
                stopping = true

    wait_all_in_flight_workers()
    fsync_wal(state)
    RETURN build_sorted_graph(state)
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `crawl_basic_graph_and_robots` | Local HTTP mock server hosting 12 pages with `/robots.txt` (`Disallow: /private/`, `Allow: /private/public.html`), relative links, `#fragment`, and sorted canonical JSON output | `CanonicalJSON` |
| `conformance` | `cyclic_redirects_and_dedup` | Cyclic graph `A -> B -> C -> A`, 301/302 relative redirects, non-HTTP `mailto:`/`javascript:` links, and duplicate query/path normalization; verifies zero livelock and exact edges | `CanonicalJSON` |
| `conformance` | `politeness_concurrency_and_bounded_queue` | 60-page multi-vhost mock with `--max-concurrency 3`, `--max-queue 4` (20+ links per page forcing backpressure!), and `Crawl-delay: 0.1` (`100 ms`); mock audits `peak_concurrent <= 3`, `min_host_gap >= 90 ms` (`0.9 * Crawl-delay`), and `0` forbidden `/robots.txt` hits | `CustomFunc` (audit + graph) |
| `conformance` | `sigterm_eof_checkpoint_resume` | Interrupt crawl mid-flight via `SIGTERM` / `stdin` EOF (`serve` and `crawl --graceful-eof`), inspect WAL checkpoint, restart with `--resume`, verify **0 duplicate fetches** of completed pages and 100% final graph match | `CustomFunc` |
| `adversarial` | `bad_flags_and_unreachable_links` | Invalid `--max-concurrency 0` / missing `--seed` -> exit `2`; unreachable secondary links / HTTP 500 pages recorded cleanly without crashing coordinator | `ExitAndNonEmptyStderr` / `CustomFunc` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_400_page_cyclic_crawl` | Local 3-vhost mock serving `N = 40` vs `10N = 400` cyclic interconnected pages (`--max-concurrency 8 --max-queue 16`, `Crawl-delay: 0` / `20ms`) | Exact sorted graph match, `peak_concurrent <= 8`, `0` `/robots.txt` violations, `PeakRSS <= M_base + 48 MiB`, `ScalingRatio <= 25.0`, timeout `45s` | `DP-07`, `DP-09`, `DP-13` |
| `stress_low_fd_and_resume` | 200-page crawl with `max-concurrency 16` + mid-crawl `SIGTERM` + `--resume`, under 64-FD process limit on POSIX (Windows checks clean completion and duplicate-fetch oracle without POSIX RLIMIT) | Clean exit `0`, zero re-fetched completed pages, `PeakRSS <= M_base + 48 MiB`, timeout `30s` | `DP-07`, `DP-09` |

---

## 6. Stdlib Reuse Contract (`crawlerx`)

Export from `crawlerx` for `#62–#100`:
- `Config`, `CrawlResult`, `Edge`, `Crawl(ctx, cfg) -> CrawlResult`
- `RobotsPolicy` (`ParseRobots`, `Allowed`, `CrawlDelay`)
- `ExtractLinks(baseURL, htmlBytes)` — reused by `#97 hermetic-build` for URL/mirror fetching validation.
