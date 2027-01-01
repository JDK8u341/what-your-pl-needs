# Challenge #36: Civil Calendar, RFC 9636 TZif v2/v3, POSIX TZ & Vixie Cron (`chrono-tz`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#36` / `chrono-tz` |
| **Stage** | Stage 4 — Automata, Parsing, Diff, Time & Graph Engines (`#31–#40`) |
| **Host Primitive Tier** | **`L2`** (UTC wall clock via `#20 logx` ONLY when `cron-next` omits `--from`/`--now-ms`) + `L1` (`argv`, regular file I/O) |
| **Harness Mode** | `cli-stdio` + `fs-sandbox` |
| **Primary Breakthrough** | Proleptic Gregorian civil/epoch arithmetic (Howard Hinnant's $O(1)$ algorithm including negative pre-1970 dates & ISO-8601 week dates), binary **RFC 9636 TZif v2/v3** parser with POSIX TZ footer projection past 2038 (inverted signs, Southern Hemisphere DST, non-hour offsets, v3 extended hours `[-167..+167]`), DST gap/fold disambiguation, and DST-aware jumping **Vixie Cron** solver |
| **Design Pressures** | `DP-04` (Spring-forward gap & fall-back fold disambiguation policies), `DP-05` (Signed 64-bit big-endian TZif transition timestamps, pre-1970 negative floor division, POSIX inverted offset sign `EST5 = UTC-5`), `DP-01` (Jumping Cron solver across 8-year leap-day gaps `2096→2104` skipping non-leap `2100`, rejecting impossible schedules like `0 0 31 2 *` without brute-force minute looping) |
| **Contributes Stdlib** | `chronox` — Civil date/ISO-week math, RFC 3339 codec, RFC 9636 TZif v2/v3 + POSIX TZ resolver & Vixie Cron next-fire scheduler (reused by `#46`, `#48`, `#65`, `#68`, `#84`, `#88`!) |
| **Reuses Stdlib** | `#11` (`jsonx`), `#12` (`clispec`), `#20` (`logx` L2 UTC clock), `#21` (`binx`), `#24` (`cborx`) |

---

## 1. Objective & Real-World Utility

Build `chrono-tz`, a self-contained civil calendar, binary timezone database (**RFC 9636 TZif v2/v3**), and **Vixie Cron** scheduler library (`chronox`) + CLI. Time handling is one of the highest-defect surfaces in real software: negative modulo bugs on pre-1970 dates, 2038 32-bit overflow, POSIX TZ sign inversion (`EST5` means UTC−5, NOT UTC+5!), Southern Hemisphere DST wrapping across New Year's Day, 30-minute DST transitions (`Australia/Lord_Howe`), non-existent spring-forward hours, ambiguous fall-back hours, and non-leap century years (`2100`). Every modern PL needs a battle-tested, clean-room `chronox` module that does not silently depend on OS-specific `localtime` tables or locale state.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L2` + `L1`)**: `L2` current UTC epoch milliseconds (reusing `#20 logx`, ONLY invoked when `cron-next` omits both `--from` and `--now-ms`), `L1` `argv`, `stdin`/`stdout`/`stderr`, regular file read, `exit`.
- **Honor-System Guideline**: Implement proleptic Gregorian arithmetic (Hinnant algorithm), ISO-8601 week numbering, RFC 3339 parsing/formatting, binary TZif v2/v3 + POSIX TZ footer decoding, DST gap/fold resolution, and the jumping Vixie Cron solver yourself in `chronox`; do not call OS `localtime`/`mktime`/`tzset`, host zoneinfo loaders (`time.LoadLocation`, `zoneinfo`, `Intl.DateTimeFormat`, `chrono-tz` crate), or external cron libraries.

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
chrono-tz <subcommand> [FLAGS]
```
Unknown subcommand, missing required flags, mutually exclusive flags, or invalid flag values → diagnostic to `stderr`, exit `2`.

### Subcommands

#### 1. `chrono-tz calendar --date <YYYY-MM-DD> [--diff <YYYY-MM-DD>] [--add-days <INT64>]`
- Strictly validates `--date` (and `--diff` if provided) as proleptic Gregorian `YYYY-MM-DD` (4-digit year `0001..9999`, valid month `01..12`, valid day for month & Gregorian leap year rule: `(y % 4 == 0 && y % 100 != 0) || (y % 400 == 0)`; e.g. `2000-02-29` valid, `1900-02-29` and `2100-02-29` invalid → diagnostic to `stderr`, exit `1`).
- Emits Canonical JSON (`\n`-terminated) to `stdout`:
  ```json
  {
    "date": "2024-02-29",
    "epoch_days": 19782,
    "leap_year": true,
    "day_of_year": 60,
    "weekday": 4,
    "iso_year": 2024,
    "iso_week": 9
  }
  ```
  - `epoch_days`: signed 64-bit days since `1970-01-01` (`1969-12-31` → `-1`, `1970-01-01` → `0`, `2024-02-29` → `19782`, `2104-02-29` → `49001`).
  - `weekday`: ISO-8601 day of week: `1` = Monday .. `7` = Sunday.
  - `iso_year`, `iso_week`: ISO-8601 week date (week 1 is the week containing the first Thursday of the year; e.g., `1969-12-31` → `1970-W01`, `2019-12-30` → `2020-W01`, `2021-01-01` → `2020-W53`).
  - Optional `"diff_days"`: integer `epoch_days(--diff) - epoch_days(--date)` (included ONLY when `--diff` is given).
  - Optional `"added_date"`: `"YYYY-MM-DD"` formatted result of `civil_from_days(epoch_days(--date) + --add-days)` (included ONLY when `--add-days` is given; reject if resulting year falls outside `0001..9999` → exit `1`).

#### 2. `chrono-tz tz-info --tzfile <PATH>`
- Reads an **RFC 9636** binary TZif file from `<PATH>` (missing/unreadable → exit `1`).
- Validates:
  - Header 1 (44 bytes): magic `"TZif"`, version byte MUST be `'2'`, `'3'`, or `'4'` (reject version 1 `0x00` or unknown version → diagnostic to `stderr`, exit `1`).
  - Skips the v1 32-bit data block (`timecnt*4 + timecnt + typecnt*6 + charcnt + leapcnt*8 + isstdcnt + isutcnt` bytes).
  - Header 2 (44 bytes): magic `"TZif"`, matching version byte `'2'`/`'3'`/`'4'`, `typecnt >= 1`, `charcnt >= 1`, `isstdcnt in {0, typecnt}`, `isutcnt in {0, typecnt}`.
  - Parses v2/v3/v4 64-bit transition table: verifies `transition_times` are strictly ascending, every `transition_types[i] < typecnt`, every `local_time_types[t].idx < charcnt` with NUL terminator inside `abbreviations`, `dst in {0, 1}`, and footer framed as `'\n' <POSIX_TZ> '\n'` with valid POSIX TZ syntax (if non-empty). Any truncation or violation → diagnostic to `stderr`, exit `1`.
- Emits Canonical JSON to `stdout`:
  ```json
  {
    "version": 2,
    "transitions": 236,
    "types": [
      {"offset_sec": -18000, "is_dst": false, "abbr": "EST"},
      {"offset_sec": -14400, "is_dst": true, "abbr": "EDT"}
    ],
    "posix_tz": "EST5EDT,M3.2.0,M11.1.0"
  }
  ```
  where `version` is integer `2`, `3`, or `4`, `transitions` is `v2.timecnt`, `types` preserves the exact v2 `local_time_types` table order (`0..typecnt-1`), and `posix_tz` is the stripped footer string (`""` if empty `\n\n`).

#### 3. `chrono-tz convert --tzfile <PATH> (--epoch <INT64> | --rfc3339 <STR> | --local <YYYY-MM-DDTHH:MM:SS>) [--fold early|late|reject] [--gap shift|reject]`
- Exactly one of `--epoch`, `--rfc3339`, or `--local` is required (0 or >1 → exit `2`).
- `--fold` (default `early`) and `--gap` (default `shift`) apply to `--local` resolution (invalid values → exit `2`).
- **Inputs**:
  - `--epoch <INT64>`: signed 64-bit Unix timestamp in seconds (supports pre-1970 negative epochs, e.g. `-1` → `1969-12-31T23:59:59Z`, and post-2038 epochs evaluated via POSIX TZ footer, e.g. year `2100`). Status is always `"unique"`.
  - `--rfc3339 <STR>`: strict RFC 3339 timestamp with `Z`/`z` or `[+-]HH:MM` offset (truncate the signed Unix instant toward zero to whole seconds after applying the timezone offset, e.g. `1969-12-31T23:59:59.5Z` → epoch `0`, but `1969-12-31T23:59:59.0Z` → epoch `-1`; invalid date/time/offset → exit `1`). Converts instant to target TZ; status is `"unique"`.
  - `--local <YYYY-MM-DDTHH:MM:SS>`: naive wall-clock time in the target TZ (invalid calendar date/time → exit `1`). Resolves against timezone intervals:
    - **Unique wall time** (1 matching UTC instant): `status = "unique"`.
    - **Fall-back fold** (2 matching UTC instants `e_early < e_late`):
      - `--fold early`: select `e_early`, `status = "fold_early"`.
      - `--fold late`: select `e_late`, `status = "fold_late"`.
      - `--fold reject`: diagnostic to `stderr`, exit `1`.
    - **Spring-forward gap** (0 matching UTC instants across transition from `off_prev` to `off_next` with `gap = off_next - off_prev > 0`):
      - `--gap shift`: shift forward by exact `gap` (`epoch = naive_epoch - off_prev`, preserving exact non-hour gaps such as 30-min Lord Howe!), `status = "gap_shifted"`.
      - `--gap reject`: diagnostic to `stderr`, exit `1`.
- **Output (`stdout`, Canonical JSON)**:
  ```json
  {
    "epoch": 1710055800,
    "rfc3339": "2024-03-10T03:30:00-04:00",
    "utc": "2024-03-10T07:30:00Z",
    "offset_sec": -14400,
    "is_dst": true,
    "abbr": "EDT",
    "status": "gap_shifted"
  }
  ```
  - Offset formatting in `rfc3339`: ALWAYS emit an explicit numeric offset (`[+-]HH:MM` whenever `offset_sec % 60 == 0`, using `+00:00` for zero offset; `[+-]HH:MM:SS` for historical LMT offsets with non-zero seconds). The `utc` field ALWAYS ends in `Z`.
  - **POSIX TZ Footer Semantics (RFC 9636 §3.3.1)**: For epochs at or after the final TZif transition (`timecnt == 0` or `epoch >= transition_times[timecnt-1]`), evaluate the non-empty `posix_tz` footer string (`std offset[dst[offset][,start[/time],end[/time]]]`). Remember that POSIX offset signs are **inverted** relative to ISO-8601/UT (`EST5` → `offset_sec = -18000`, `IST-5:30` → `offset_sec = +19800`, `<+1030>-10:30` → abbr `"+1030"`, `offset_sec = +37800`); omitted `dst` offset defaults to `std_offset_sec + 3600`; transition rules support `Mm.w.d`, `Jn` (`1..365`, no leap day), and `n` (`0..365`, with leap day) with optional `/time` supporting TZif v3/v4 extended hours `[-167..+167]`. For epochs strictly before `transition_times[0]`, use `local_time_types[0]`.
  - **Verified Worked Examples (`America/New_York`, `EST5EDT,M3.2.0,M11.1.0`)**:
    - `--local 2024-03-10T02:30:00 --gap shift` → `epoch: 1710055800`, `rfc3339: "2024-03-10T03:30:00-04:00"`, `utc: "2024-03-10T07:30:00Z"`, `offset_sec: -14400`, `is_dst: true`, `abbr: "EDT"`, `status: "gap_shifted"`.
    - `--local 2024-11-03T01:30:00 --fold early` → `epoch: 1730611800`, `rfc3339: "2024-11-03T01:30:00-04:00"`, `utc: "2024-11-03T05:30:00Z"`, `offset_sec: -14400`, `is_dst: true`, `abbr: "EDT"`, `status: "fold_early"`.
    - `--local 2024-11-03T01:30:00 --fold late` → `epoch: 1730615400`, `rfc3339: "2024-11-03T01:30:00-05:00"`, `utc: "2024-11-03T06:30:00Z"`, `offset_sec: -18000`, `is_dst: false`, `abbr: "EST"`, `status: "fold_late"`.

#### 4. `chrono-tz cron-next --expr <5-FIELD> --tzfile <PATH> [--from <RFC3339> | --now-ms <INT64>] [--count <N>]`
- `--expr`: 5 whitespace-separated fields: `minute(0-59) hour(0-23) dom(1-31) month(1-12) dow(0-7, 0==7==Sunday)`.
  - Case-insensitive aliases: `JAN..DEC` (`1..12`) for `month`, `SUN..SAT` (`0..6`) for `dow`.
  - Per-field grammar: comma-separated items; each item is `base[/step]` (`step >= 1`), where `base` is `*` (`min..max`), `val` (`val` without `/step`, or `val..max` with `/step`), or `lo-hi` (`lo <= hi`, both within field bounds). Invalid syntax, out-of-range, `lo > hi`, `step <= 0`, or field count `!= 5` → diagnostic to `stderr`, exit `1`.
  - **Classic Vixie DOM/DOW Rule**: Let `dom_star = (raw_dom == "*")`, `dow_star = (raw_dow == "*")` (note: `*/2` is NOT `*`!).
    - If both restricted (`!dom_star && !dow_star`): day matches iff `(dom in dom_set) OR (dow in dow_set)`.
    - Otherwise: day matches iff `(dom_star || dom in dom_set) AND (dow_star || dow in dow_set)`.
- `--from <RFC3339>` or `--now-ms <INT64>` (mutually exclusive → both is exit `2`): reference instant `T_0` (truncated to whole seconds). If BOTH are omitted, read current UTC time from **L2 OS wall clock (`#20 logx`)**.
- `--count <N>`: number of upcoming fire instants to emit (`1 <= N <= 1000`, default `1`; invalid → exit `2`).
- **DST & Search Semantics**:
  - Every emitted instant MUST satisfy `epoch > T_0` strictly (at `:00` seconds).
  - **DST Gap**: non-existent local wall-clock minutes (e.g., `02:30` on NY spring-forward day) are **SKIPPED** (do NOT fire!).
  - **DST Fold**: repeated local wall-clock minutes (e.g., `01:30` on NY fall-back day) fire **EXACTLY ONCE** at `fold_early` (if `e_early > T_0`; NEVER a second time at `fold_late`!).
  - **Impossible schedule**: if no match exists within 400 Gregorian years of `T_0` (e.g., `0 0 31 2 *` or `0 0 31 4 *`), reject immediately with diagnostic to `stderr`, exit `1`.
- **Output (`stdout`)**: One formatted RFC 3339 timestamp per line (`\n`-terminated) in the target TZ (`YYYY-MM-DDTHH:MM:00[+-]HH:MM`), exact `N` lines.

### Exit Codes
- `0`: Success.
- `1`: Invalid date/RFC3339/TZif/POSIX TZ/Cron syntax, impossible Cron schedule, rejected `--gap reject` or `--fold reject`, or file I/O error.
- `2`: Invalid CLI subcommand, missing required flags, mutually exclusive flags, or out-of-range CLI arguments.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### Howard Hinnant's $O(1)$ Civil Calendar & ISO-8601 Week Date (`chronox`)
```text
// Floor division toward -infinity (required for negative pre-1970 years & epochs!)
FUNCTION floor_div(a: i64, b: i64) -> i64:
    q = a / b; r = a % b
    IF r != 0 AND ((r < 0) != (b < 0)): q -= 1
    RETURN q

FUNCTION days_from_civil(y: i64, m: i64, d: i64) -> i64:
    IF m <= 2: y -= 1
    era = floor_div(y, 400)
    yoe = y - era * 400                                    // [0, 399]
    mp  = (m > 2) ? (m - 3) : (m + 9)                      // Mar=0 .. Feb=11
    doy = (153 * mp + 2) / 5 + d - 1                       // [0, 365]
    doe = yoe * 365 + yoe / 4 - yoe / 100 + doy            // [0, 146096]
    RETURN era * 146097 + doe - 719468

FUNCTION civil_from_days(z: i64) -> (y: i64, m: i64, d: i64):
    z = z + 719468
    era = floor_div(z, 146097)
    doe = z - era * 146097                                 // [0, 146096]
    yoe = (doe - doe/1460 + doe/36524 - doe/146096) / 365  // [0, 399]
    y   = yoe + era * 400
    doy = doe - (365*yoe + yoe/4 - yoe/100)                // [0, 365]
    mp  = (5 * doy + 2) / 153                              // [0, 11]
    d   = doy - (153 * mp + 2) / 5 + 1                     // [1, 31]
    m   = (mp < 10) ? (mp + 3) : (mp - 9)                  // [1, 12]
    IF m <= 2: y += 1
    RETURN (y, m, d)

FUNCTION iso_weekday(epoch_days: i64) -> i64:
    // 1970-01-01 was Thursday (4); floor_mod maps to 1=Mon..7=Sun
    RETURN ((epoch_days + 3) mod_floor 7) + 1

FUNCTION iso_week_date(y, m, d) -> (iso_year, iso_week):
    ed = days_from_civil(y, m, d)
    wd = iso_weekday(ed)                                   // 1..7
    thu_ed = ed + (4 - wd)                                 // Thursday of the same ISO week!
    (iso_y, _, _) = civil_from_days(thu_ed)
    jan4_ed = days_from_civil(iso_y, 1, 4)
    week1_mon = jan4_ed - (iso_weekday(jan4_ed) - 1)
    iso_w = (thu_ed - week1_mon) / 7 + 1
    RETURN (iso_y, iso_w)
```

### RFC 9636 TZif + Hemisphere-Safe POSIX TZ Evaluation & Jumping Cron Solver
```text
// Evaluate POSIX TZ rule (supports Northern & Southern Hemisphere + v3 [-167..+167]h times!)
FUNCTION eval_posix_tz(tz: PosixTZ, epoch: i64) -> (offset_sec, is_dst, abbr, interval_start, interval_end):
    IF NOT tz.has_dst:
        RETURN (tz.std_off, false, tz.std_abbr, I64_MIN, I64_MAX)
    (approx_y, _, _) = civil_from_days(floor_div(epoch, 86400))
    // Build sorted transition list across (approx_y - 1 .. approx_y + 1):
    // For each year Y:
    //   t_start = rule_to_local_epoch(Y, tz.start_rule) - tz.std_off  (transitions INTO dst)
    //   t_end   = rule_to_local_epoch(Y, tz.end_rule)   - tz.dst_off  (transitions INTO std)
    events = sort_by_time([ (t_start(Y), dst_type), (t_end(Y), std_type) FOR Y IN [approx_y-1, approx_y, approx_y+1] ])
    // Find largest k such that events[k].time <= epoch
    k = upper_bound(events, epoch) - 1
    RETURN (events[k].off, events[k].is_dst, events[k].abbr, events[k].time, events[k+1].time)

// Jumping Vixie Cron Solver (never iterates non-matching months/days!)
FUNCTION cron_next(spec: CronSpec, tz: TZif, from_epoch: i64, count: int) -> Result<List<i64>, Error>:
    // Pre-check impossible (month, dom) when dow is '*' (e.g., Feb 31 or Apr 31)
    IF spec.dow_star AND NOT any_valid_month_day_in_leap_year(spec.months, spec.doms):
        RETURN Err("impossible cron schedule")
    (y, m, d, hh, mm, _) = local_ymdhms(tz, from_epoch)
    start_year = y
    results = []
    WHILE len(results) < count:
        IF y > start_year + 400: RETURN Err("no matching fire time within 400 years")
        IF m NOT IN spec.months:
            m += 1; IF m > 12: y += 1; m = 1
            d = 1; hh = 0; mm = 0; CONTINUE
        IF d > days_in_month(y, m) OR NOT day_matches_vixie(spec, y, m, d):
            d += 1; IF d > days_in_month(y, m): m += 1; d = 1; IF m > 12: y += 1; m = 1
            hh = 0; mm = 0; CONTINUE
        IF hh NOT IN spec.hours:
            hh += 1; IF hh > 23: d += 1; hh = 0
            mm = 0; CONTINUE
        IF mm NOT IN spec.minutes:
            mm += 1; IF mm > 59: hh += 1; mm = 0
            CONTINUE
        // Resolve local (y, m, d, hh, mm, 00):
        //   unique     -> if e > from_epoch: append(results, e)
        //   fold       -> if e_early > from_epoch: append(results, e_early)  (NEVER e_late!)
        //   gap        -> skip!
        advance_one_minute(y, m, d, hh, mm)
    RETURN Ok(results)
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `calendar_hinnant_and_iso_weeks` | Verified `calendar` vectors: `1969-12-31` (`epoch_days=-1`, `1970-W01`), `1970-01-01`, `2000-02-29` (leap), `2019-12-30` (`2020-W01`), `2021-01-01` (`2020-W53`), `2024-02-29` (`19782`, `2024-W09`), `--diff` & negative `--add-days` | `CanonicalJSON` |
| `conformance` | `tzif_v2_v3_parse_and_convert` | Embedded RFC 9636 TZif v2/v3 fixtures (`America/New_York`, `UTC`, `Australia/Lord_Howe` 30-min Southern Hemisphere DST, `Asia/Kolkata` `+05:30`, synthetic v3 `[-167..+167]`h rule): `tz-info` metadata + pre-1970 negative epoch + post-2038 year `2100` POSIX TZ evaluation | `CanonicalJSON` |
| `conformance` | `dst_gap_and_fold_policies` | `America/New_York` `2024-03-10T02:30:00` (`--gap shift` → `1710055800` / `03:30:00-04:00`, `--gap reject` → exit `1`); `2024-11-03T01:30:00` (`--fold early` → `1730611800`, `--fold late` → `1730615400`, `--fold reject` → exit `1`); `Australia/Lord_Howe` 30-min spring-forward gap shifts by **+30 min** (not +60!) | `CanonicalJSON` / `ExitAndNonEmptyStderr` |
| `conformance` | `cron_vixie_and_dst_rules` | Vixie DOM/DOW OR semantics (`0 9 15 * 1`), named aliases `JAN-DEC`/`SUN-SAT` & `7==0`, step lists `5/15`, DST gap skipped (`30 2 * * *` across NY spring-forward), DST fold fires once at `fold_early` (`30 1 * * *` across NY fall-back), leap-century jump `0 0 29 2 *` from `2096-03-01T00:00:00Z` → `2104-02-29` (skips non-leap `2100`!), plus live L2 wall-clock check when `--from`/`--now-ms` omitted | `ExactTextLines` / `CustomFunc` |
| `adversarial` | `invalid_calendar_tzif_cron_reject` | Invalid dates (`1900-02-29`, `2100-02-29`, `2024-04-31`), TZif v1 (`0x00`), truncated TZif, unsorted transitions, bad POSIX footer, impossible cron (`0 0 31 2 *`, `0 0 31 4 *`), out-of-range cron fields → exit `1`; mutually exclusive `--epoch`+`--local` or invalid `--fold` → exit `2` | `ExitAndNonEmptyStderr` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_cron_leap_200y` | Cron-next for leap day, count 50, from 2000-01-01 UTC, America/New_York, spanning 200+ years | Exact verified output lines (SHA-256 match), `PeakRSS <= M_base + 32 MiB`, timeout `30s` | `DP-01`, `DP-04`, `DP-05` |
| `stress_tz_and_cron_scale` | Synthetic TZif v2 N=500 vs 10N=5,000 transitions + cron-next count 100 vs 1000 | Exact verified output lines (SHA-256 match), `PeakRSS <= M_base + 32 MiB`, `ScalingRatio <= 25.0`, timeout `30s` | `DP-01`, `DP-04`, `DP-05` |

---

## 6. Stdlib Reuse Contract (`chronox`)

Export from `chronox` for `#37–#100`:
- `DaysFromCivil` / `CivilFromDays` / `ISOWeekDate`
- `ParseRFC3339` / `FormatRFC3339`
- `ParseTZif` / `ResolveEpoch` / `ResolveLocal`
- `ParseCron` / `CronNext` (reused by `#46` backup retention timestamps, `#65`/`#68` HTTP `Date` headers, `#84`/`#88` task scheduler cron triggers!)
