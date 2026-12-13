# Challenge #20: Structured Logger, Injectable Clock/Entropy, UUIDv7 & Rotating Sink (`structlog`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#20` / `structlog` |
| **Stage** | Stage 2 — Structured Data, Streaming Markup, Diagnostics & Clock (`#11–#20`, Stage 2 Capstone → **`Progress = 20`**) |
| **Host Primitive Tier** | **`L2` (FIRST UNLOCK!)** — OS UTC wall clock, monotonic clock, OS CSPRNG raw entropy bytes + `L1` file/env/argv |
| **Harness Mode** | `cli-stdio` + `fs-sandbox` |
| **Primary Breakthrough** | Dependency-injected host clock & entropy abstraction (seamlessly switching between live `L2` OS primitives and deterministic virtual clock/seed without `libfaketime`), RFC 9562 UUIDv7 bit-packing with same-millisecond monotonic sequencing, hierarchical `RUST_LOG`-style routing, recursive field redaction, and size-based log rotation with FD cleanup |
| **Design Pressures** | `DP-05` (RFC 9562 UUIDv7 48-bit big-endian ms + ver/var bit masks), `DP-07` (Strict FD close & zero lost/split lines across hundreds of log rotations), `DP-15` (Stage 2 capstone integrating `#03`, `#05`, `#11`, `#12`, `#13`) |
| **Contributes Stdlib** | `logx` — Injectable `Clock` & `Entropy` interfaces, monotonic `UUIDv7` generator, hierarchical level filter, sensitive redactor, and rotating JSONL logger |
| **Reuses Stdlib** | `#01` (`coreio`), `#03` (`envx`), `#05` (`mapx`), `#11` (`jsonx`), `#12` (`clispec`), `#13` (`tomlx`) |

---

## 1. Objective & Real-World Utility

Build `structlog`, the Stage 2 capstone (`Progress = 20`) and the **first challenge unlocking `L2` host primitives** (UTC wall clock, monotonic clock, and OS CSPRNG). Real production software needs structured JSONL logging with module-level filtering, secret redaction, size-bounded log rotation, and time-ordered globally unique IDs (**RFC 9562 UUIDv7**). Crucially, hard-coding OS wall-clock calls inside application logic makes systems untestable (and `libfaketime` breaks static binaries), so `structlog` enforces clean **clock & entropy dependency injection** via explicit CLI/env controls while defaulting to live `L2` OS primitives.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L2` + `L1`)**:
  - `L2`: OS UTC wall clock (`CLOCK_REALTIME` / `GetSystemTimePreciseAsFileTime`), monotonic clock (`CLOCK_MONOTONIC` / `QueryPerformanceCounter`), and OS CSPRNG raw entropy bytes (`getrandom` / `/dev/urandom` / `BCryptGenRandom` / Go `crypto/rand.Read`).
  - `L1`: `argv`, `env`, regular file create/write/close/rename/unlink.
- **Honor-System Guideline**: Implement the RFC 9562 UUIDv7 bit-packer, monotonic sub-millisecond counter, SplitMix64 deterministic PRNG (for `--seed`), Euclidean UTC timestamp formatter, hierarchical filter, recursive redactor, and size-based log rotator in `logx`; do not call third-party logging (`slog`/`zap`/`zerolog`) or UUID libraries (`google/uuid`).

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
structlog <subcommand> [FLAGS]
```

### Shared Clock & Entropy Injection Contract (No `libfaketime`!)
Both subcommands support deterministic virtual clock & entropy injection:
- `--now-ms <INT64>` (fallback env `WYPN_NOW_MS`; CLI overrides env): Non-negative Unix epoch milliseconds (`0 <= ms <= 281474976710655`, i.e., fits in 48 bits; negative or non-integer → exit `2`). When omitted, read live **L2** OS UTC wall clock milliseconds.
- `--step-ms <INT64>`: Milliseconds to advance virtual clock **after** each generated UUID / emitted log record (default `0`; ignored in live-clock mode; non-integer → exit `2`). Note: negative `--step-ms` is allowed in `uuidv7` to test clock-regression monotonicity!
- `--seed <HEX>`: 1–16 hex digits (unsigned 64-bit seed; fallback env `WYPN_RNG_SEED`; invalid hex → exit `2`). Initializes the pinned **SplitMix64** PRNG specified in §4 for 100% cross-language deterministic output. When omitted (and `--rand-hex` omitted), read live **L2** OS CSPRNG bytes!

---

### Subcommand 1: `structlog uuidv7`
```text
structlog uuidv7 [--count <N>] [--now-ms <MS>] [--step-ms <DELTA>] [--seed <HEX>] [--rand-hex <HEX20>]
```
- `--count <N>`: Positive integer count of UUIDs to generate (default `1`; `<= 0` → exit `2`).
- `--rand-hex <HEX20>`: Exactly 20 hex characters (10 raw entropy bytes `R[0..9]`, case-insensitive; invalid length/hex or used with `--count > 1` → exit `2`). Used to directly verify bit-exact RFC 9562 packing.
- **Output**: `<N>` lines on `stdout`, each lowercase canonical 36-char UUIDv7 followed by `\n`:
  `xxxxxxxx-xxxx-7xxx-[89ab]xxx-xxxxxxxxxxxx\n`

#### Exact RFC 9562 UUIDv7 Bit Layout & Monotonicity Rules
A 16-byte (`B[0..15]`) UUIDv7 packs:
- `B[0..5]`: 48-bit big-endian unsigned integer `effective_ms`.
- `B[6]`: `(0x70) | ((rand_a >> 8) & 0x0F)` → 4-bit version `0111` + high 4 bits of 12-bit `rand_a`.
- `B[7]`: `rand_a & 0xFF` → low 8 bits of 12-bit `rand_a`.
- `B[8]`: `(0x80) | (R[2] & 0x3F)` → 2-bit RFC 9562 variant `10` + high 6 bits of 62-bit `rand_b`.
- `B[9..15]`: `R[3..9]` → low 56 bits of 62-bit `rand_b`.

**Two Exact Packing Modes**:
1. **Direct Raw Vector Mode (`--rand-hex <20 hex chars>`)**:
   - `effective_ms = ts_ms`
   - `rand_a = ((R[0] & 0x0F) << 8) | R[1]` (all 12 bits preserved verbatim, NO MSB masking!)
   - `B[8..15]` from `R[2..9]` with variant `0b10` stamped into top 2 bits of `B[8]`.
   - **RFC 9562 Appendix A.6 Exact Vector**:
     `--now-ms 1645557742000 --rand-hex 0cc318c4dc0c0c07398f`
     → **`017f22e2-79b0-7cc3-98c4-dc0c0c07398f\n`**
2. **Monotonic Sequence Mode (RFC 9562 §6.2 Method 1 — default, `--seed`, or live L2 CSPRNG)**:
   - Generator state: `(has_last: bool, last_ms: u64, seq: u16)`.
   - Draw 10 random bytes `R[0..9]` from PRNG/CSPRNG.
   - If `NOT has_last` OR `ts_ms > last_ms`:
     - `last_ms = ts_ms`
     - `seq = (((R[0] & 0x0F) << 8) | R[1]) & 0x07FF` (clear MSB bit 11 so `seq ∈ [0..2047]`, guaranteeing >=2,048 same-ms headroom before rollover)
     - `has_last = true`
   - Else (`ts_ms <= last_ms`, same millisecond OR clock moved backward!):
     - `seq += 1`
     - If `seq > 0x0FFF`: `last_ms += 1; seq = 0`
   - Pack with `effective_ms = last_ms`, `rand_a = seq`, and `rand_b` from `R[2..9]`!
   - **Guarantee**: Every consecutive pair satisfies strict byte-lexicographical order `uuid[i] < uuid[i+1]` even at 5,000 UUIDs in the same millisecond or under backward clock jumps!

---

### Subcommand 2: `structlog log`
```text
structlog log [--config <FILE.toml>] [--filter <SPEC>] [--redact <K1,K2,...>]
              [--out <FILE>] [--max-bytes <B>] [--max-backups <K>]
              [--now-ms <MS>] [--step-ms <DELTA>] [--seed <HEX>] [INPUT_JSONL]
```
Reads UTF-8 JSONL event records from `INPUT_JSONL` (or `stdin` if omitted or `-`), ignoring blank lines.

#### Input Event Record Schema (one JSON object per line)
```json
{"level":"info","target":"app::db","msg":"connected","fields":{"user":"alice","password":"s3cr3t"}}
```
- Required keys: `"level"` (case-insensitive `trace|debug|info|warn|error`), `"target"` (string), `"msg"` (string).
- Optional key: `"fields"` (JSON object; defaults to `{}`). Malformed JSON, non-object line, missing required keys, or unknown level → diagnostic to `stderr`, exit `1`.

#### Configuration Precedence (`#13 tomlx` + `#03 envx`)
Optional `--config <FILE.toml>` supports top-level keys:
```toml
filter = "app::db=debug,app=info,warn"
redact = ["password", "token", "api_key"]
max_bytes = 4096
max_backups = 3
```
- **Filter precedence**: `--filter` CLI > `WYPN_LOG` env var > `config.toml` `filter` > `"info"`.
- **Redaction keys**: Union of `config.toml` `redact` list and `--redact` comma-separated list (trimmed, non-empty). Matching is **ASCII case-insensitive** on object keys at **any nesting depth** inside `"fields"` (including objects inside arrays!). Every matching key's value (of any JSON type) is replaced with the JSON string `"[REDACTED]"`.
- **Rotation params**: CLI `--max-bytes` / `--max-backups` override `config.toml` values (defaults: `max_bytes = 0` meaning disabled, `max_backups = 3`; negative values → exit `2`).

#### Hierarchical Module Level Filter (`RUST_LOG`-style)
- Levels ordered: `trace(0) < debug(1) < info(2) < warn(3) < error(4) < off(5)`.
- Filter string is a comma-separated list of non-empty directives (empty or malformed directive / unknown level → exit `2`):
  - `<level>`: sets the global fallback level (last global directive wins).
  - `<prefix>=<level>`: applies to any event where `target == prefix` OR `starts_with(target, prefix + "::")`.
- Resolution: among all matching `<prefix>=<level>` directives, the **longest `prefix`** wins! If none matches, use global fallback (default `info`).
- Emit event iff `event_level >= effective_level` (note: `off(5)` drops all events).

#### Emitted JSONL Record Schema
Each accepted event emits **one compact single-line JSON object + `\n`** (written to `--out <FILE>` or `stdout`):
```json
{"id":"017f22e2-79b0-7...","ts_ms":1645557742000,"ts":"2022-02-22T19:22:22.000Z","level":"info","target":"app::db","msg":"connected","fields":{"user":"alice","password":"[REDACTED]"}}
```
- `"ts"`: Exact UTC ISO-8601 string `YYYY-MM-DDTHH:MM:SS.mmmZ` derived deterministically from `ts_ms`.
- `"level"`: Normalized lowercase (`trace`/`debug`/`info`/`warn`/`error`).
- Virtual clock steps by `--step-ms` after each **emitted** event.

#### Size-Based Log Rotation Contract (Active when `--out <FILE>` and `max_bytes > 0`)
Before writing a complete encoded JSONL line of `L` bytes to `<FILE>` (whose current written byte size is `cur_size`):
- If `cur_size > 0 && cur_size + L > max_bytes`:
  1. Flush and **close** the active `<FILE>` handle cleanly! (Critical on Windows where open files cannot be renamed, and enforces `DP-07` zero FD leaks!)
  2. If `max_backups == 0`: truncate/recreate `<FILE>` fresh.
  3. Else (`max_backups >= 1`):
     - Delete `<FILE>.<max_backups>` if it exists.
     - For `i = max_backups - 1` down to `1`: if `<FILE>.<i>` exists, rename `<FILE>.<i>` → `<FILE>.<i+1>`.
     - Rename `<FILE>` → `<FILE>.1`.
     - Create fresh `<FILE>` and set `cur_size = 0`.
- Write the entire line (`L` bytes) intact — **never split a JSONL line across files** — and increment `cur_size += L`.
- Always flush and close `<FILE>` before exiting. (If zero events pass the filter and `--out` is set, still create/leave an empty `<FILE>`.)

### Exit Codes
- `0`: Success.
- `1`: Invalid TOML/JSONL/event schema or file I/O error.
- `2`: Invalid CLI subcommand, flags, filter syntax, or seed/clock syntax.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### Pinned Deterministic SplitMix64 PRNG (for `--seed`) + RFC 9562 UUIDv7 + Hinnant UTC Date
```text
// 1. Pinned SplitMix64 PRNG (64-bit unsigned wrapping arithmetic)
FUNCTION splitmix64_next(state: u64) -> (val: u64, next_state: u64):
    s = wrapping_add_u64(state, 0x9E3779B97F4A7C15)
    z = s
    z = wrapping_mul_u64(z XOR (z >> 30), 0xBF58476D1CE4E5B9)
    z = wrapping_mul_u64(z XOR (z >> 27), 0x94D049BB133111EB)
    z = z XOR (z >> 31)
    RETURN (z, s)

// Draw 10 random bytes R[0..9] from SplitMix64:
//   (w1, st) = splitmix64_next(st)   -> big-endian 8 bytes R[0..7]
//   (w2, st) = splitmix64_next(st)   -> top 2 big-endian bytes R[8..9]

// 2. RFC 9562 UUIDv7 Bit Packing
FUNCTION format_uuidv7(ms: u64, rand_a_12: u16, r2_to_9: Bytes[8]) -> String:
    B = Bytes[16]
    B[0] = (ms >> 40) & 0xFF;  B[1] = (ms >> 32) & 0xFF
    B[2] = (ms >> 24) & 0xFF;  B[3] = (ms >> 16) & 0xFF
    B[4] = (ms >>  8) & 0xFF;  B[5] =  ms        & 0xFF
    B[6] = 0x70 | ((rand_a_12 >> 8) & 0x0F)        // ver = 0b0111
    B[7] = rand_a_12 & 0xFF
    B[8] = 0x80 | (r2_to_9[0] & 0x3F)              // var = 0b10
    B[9..15] = r2_to_9[1..7]
    RETURN hex(B[0..3]) + "-" + hex(B[4..5]) + "-" + hex(B[6..7])
         + "-" + hex(B[8..9]) + "-" + hex(B[10..15])

// 3. Euclidean Unix-ms to ISO-8601 UTC (Howard Hinnant's civil_from_days)
FUNCTION format_utc_iso8601(ts_ms: u64) -> String:
    ms_part  = ts_ms % 1000
    sec_all  = ts_ms / 1000
    sec      = sec_all % 60
    min      = (sec_all / 60) % 60
    hour     = (sec_all / 3600) % 24
    z        = (sec_all / 86400) + 719468
    era      = z / 146097
    doe      = z - era * 146097
    yoe      = (doe - doe/1460 + doe/36524 - doe/146096) / 365
    y        = yoe + era * 400
    doy      = doe - (365*yoe + yoe/4 - yoe/100)
    mp       = (5*doy + 2) / 153
    day      = doy - (153*mp + 2)/5 + 1
    month    = (mp < 10) ? (mp + 3) : (mp - 9)
    IF month <= 2: y += 1
    RETURN printf("%04d-%02d-%02dT%02d:%02d:%02d.%03dZ", y, month, day, hour, min, sec, ms_part)
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `uuidv7_rfc9562_appendix_a6` | `uuidv7 --now-ms 1645557742000 --rand-hex 0cc318c4dc0c0c07398f` → exact `017f22e2-79b0-7cc3-98c4-dc0c0c07398f\n` | `ExactBytes` |
| `conformance` | `uuidv7_same_ms_monotonic_and_live_l2` | (a) `--count 5000 --now-ms 1700000000000 --seed 1234` → 5,000 valid UUIDv7s strictly increasing (`u[i] < u[i+1]`), handles `seq > 0x0FFF` rollover; (b) `--step-ms -5` backward clock regression stays strictly monotonic; (c) live L2 mode (no `--now-ms`/`--seed`, `--count 5`) produces 5 distinct valid RFC 9562 v7 UUIDs with current Unix epoch year `>= 2024` | `CustomFunc` |
| `conformance` | `log_filter_precedence_and_redact` | TOML `--config` + `WYPN_LOG` env + `--filter` CLI precedence, longest-prefix module matching (`app::db::pool` vs `app::db` vs `app` vs global `warn`), case-insensitive recursive redaction of `password`/`Token` inside nested objects & arrays, exact UTC ISO-8601 `ts` | `CanonicalJSON` |
| `conformance` | `log_size_rotation_integrity` | Write 60 JSONL events to `--out app.log --max-bytes 600 --max-backups 3`: verifies `app.log`, `app.log.1`, `app.log.2`, `app.log.3` exist, `app.log.4` does NOT exist, every file is valid complete JSONL (no split lines), no file > `max_bytes` (unless single line > `max_bytes`), and chronological UUIDv7 ordering across `.3 → .2 → .1 → app.log` | `CustomFunc` |
| `adversarial` | `invalid_inputs_and_cli` | Malformed JSONL, unknown log level, bad TOML config → exit `1`; `--rand-hex` wrong length or with `--count 2`, negative `--now-ms`, bad `--filter app=bogus` → exit `2` | `ExitAndNonEmptyStderr` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_rotation_fd_and_throughput` | Stream `N=2,000` vs `10N=20,000` JSONL log events into `--out app.log --max-bytes 4096 --max-backups 5` (triggers **250+ file rotations**!) with virtual clock & seed | Exact retained backup bounds (`<= 6` files, zero corrupt lines, zero FD leak/EMFILE), `PeakRSS <= M_base + 32 MiB`, `ScalingRatio <= 25.0`, timeout `30s` | `DP-05`, `DP-07`, `DP-15` |

---

## 6. Stdlib Reuse Contract (`logx`)

Export from `logx` for `#21–#100`:
- `Clock` interface (`NowUnixMilli() int64`) & `Entropy` interface (`ReadBytes([]byte) error`) + `SystemClock`, `FixedClock`, `SystemEntropy`, `SplitMix64`
- `UUIDv7Generator` (`Next() string`) & `FormatUTCISO8601(ms int64) string`
- `Logger`, `Filter`, `RedactValue`, `RotatingFileSink` — directly reused across Stage 5–10 services (`#45`, `#47`, `#52`, `#62`, `#99`, `#100`)!
