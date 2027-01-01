# Challenge #77: Event-Time Stateful Stream Processor with Watermarks & Checkpoints (`stream-window`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#77` / `stream-window` |
| **Stage** | Stage 8 — Storage Engines, Search & Data Systems (`#71–#80`) |
| **Host Primitive Tier** | `L1+L3` (+ optional `L4`/`L5` when consuming `#64 commitlogx` streams) |
| **Harness Mode** | `fs-sandbox` (`cli-stdio`) |
| **Primary Breakthrough** | **Event-Time Stateful Stream Engine** driven exclusively by embedded RFC 3339 / epoch timestamps (`#36 chronox`) and monotonic **Watermarks** (never wall clock!), supporting **Tumbling**, **Sliding**, and **Dynamic Merging Session Windows**, late-event **Side Outputs**, aggressive watermark eviction (`PeakRSS <= M_base + 32 MiB`), and **exactly-once-emitted atomic Checkpoints** |
| **Design Pressures** | `DP-06` (100,000 historical events replayed in `< 1s` MUST evict expired windows on watermark advance so RSS stays `<= M_base + 32 MiB`), `DP-10` (Out-of-order bridge event `t=20s` uniting separate `[10s, 20s]` and `[25s, 35s]` sessions into one merged window; using system wall clock fails immediately on 2020-01-01 historical data!), `DP-11` (`SIGKILL` right after checkpoint + `--resume` MUST match single-shot output byte-for-byte with zero duplicate window emissions) |
| **Contributes Stdlib** | `streamx` — Watermark tracker, tumbling/sliding/merging-session window assigners, late-event side output router, and atomic checkpoint state store |
| **Reuses Stdlib** | `#11` (`jsonx`), `#20` (`logx`), `#36` (`chronox`), `#47` (`walx`), `#64` (`commitlogx`) |

---

## 1. Objective & Real-World Utility

Build `stream-window`, a Flink/Kafka-Streams core stateful stream processor (`streamx`). It ingests out-of-order JSONL event streams (or `#64 commitlogx` topic partitions) carrying event timestamps, advances a bounded-out-of-orderness watermark, aggregates keyed values over Tumbling, Sliding, or dynamic merging Session windows, routes tardy events exceeding `--allowed-lateness-ms` to a side output, and persists atomic checkpoints so a crash-restarted pipeline resumes without losing state or re-emitting already closed windows.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L1+L3`, optional `L4`/`L5`)**: Regular file I/O & atomic `rename` (`L1`), checkpoint `fsync` (`L3`), optional `#64 commitlogx` TCP stream consumption (`L4`/`L5`).
- **Honor-System Guideline**: Implement the event-time watermark logic, tumbling/sliding/merging-session window state machines, late-event side output, and atomic checkpoint/resume recovery yourself in `streamx`; do not call Flink, Spark, Beam, or external stream engines.

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
stream-window run --input <EVENTS.jsonl> --window tumbling|sliding|session --size-ms <W> [FLAGS]
```
Flags:
- `--input <PATH>`: Required JSONL event file (or `-` for `stdin`, or `commitlog://host:port/topic/part`).
- `--window tumbling|sliding|session`: Required window semantics.
- `--size-ms <W>`: Window length `> 0` for `tumbling`/`sliding` (optional/ignored for `session`).
- `--slide-ms <S>`: Slide step `> 0` (required for `sliding`).
- `--gap-ms <G>`: Inactivity gap `> 0` (required for `session`: an event at `t` spans `[t, t + G)`).
- `--max-ooo-ms <D>`: Bounded out-of-orderness delay (`>= 0`, default `0`): `watermark = max_event_ms - max_ooo_ms`.
- `--allowed-lateness-ms <L>`: Late arrival grace after window end (`>= 0`, default `0`).
- `--checkpoint-dir <DIR>`: Directory for atomic checkpoint snapshots (`ckpt.bin` + `.tmp` `fsync`/`rename`).
- `--checkpoint-every <N>`: Persist checkpoint after every `N` processed input events (`0` = disabled).
- `--resume`: Restore state, `input_offset`, `watermark`, and `emitted_windows` from `--checkpoint-dir` before continuing.
- `--stop-after <N>`: Deterministic test helper / clean checkpoint stop after processing `N` events (or `SIGTERM` / `stdin` EOF).
- `--out <OUT.jsonl>`: Destination for emitted window aggregates (default `stdout`).
- `--late-out <LATE.jsonl>`: Destination for late events dropped to side output.

Invalid flags or missing required parameters -> `stderr`, exit `2`.

### Input & Output JSONL Schema
- **Input Event**: `{"key": "<str>", "ts": "<RFC3339 or int64_ms>", "val": <f64>}` (`#36 chronox` parses RFC 3339 timestamps with timezone/fractional ms cleanly!).
- **Window Output**:
  `{"key": "<str>", "window_start_ms": <i64>, "window_end_ms": <i64>, "count": <int>, "sum": <f64>, "min": <f64>, "max": <f64>}`
  - Emitted deterministically when `window_end_ms + allowed_lateness_ms <= watermark` (sorted at each watermark advance by `(window_end_ms ASC, window_start_ms ASC, key ASC)`, and flushed at final EOF `watermark = +INF`).
- **Late Side-Output Event**:
  `{"key": "<str>", "ts_ms": <i64>, "val": <f64>, "watermark_ms": <i64>}` (written when event arrives with `event_window_end + allowed_lateness_ms <= watermark` — never merged into already-evicted windows!).

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

```text
// Dynamic Out-of-Order Session Window Merging + Watermark Eviction
// A session for key K covers [start_ms, end_ms) where end_ms = max_t + gap_ms.
FUNCTION add_session_event(state, key, t_ms, val, gap_ms, watermark_ms, allowed_lateness_ms):
    new_start = t_ms; new_end = t_ms + gap_ms
    IF new_end + allowed_lateness_ms <= watermark_ms:
        emit_side_output(key, t_ms, val, watermark_ms)
        RETURN

    sessions = state.sessions[key]                         // sorted by start_ms!
    // Find ALL existing sessions overlapping [new_start, new_end] (inclusive endpoints merge!)
    merged_start = new_start; merged_end = new_end
    acc = Agg(count=1, sum=val, min=val, max=val)
    remaining = []
    FOR s IN sessions:
        IF s.end_ms >= merged_start AND merged_end >= s.start_ms:
            merged_start = min(merged_start, s.start_ms)
            merged_end   = max(merged_end,   s.end_ms)
            acc = merge_agg(acc, s.agg)                    // bridging gap unites two sessions!
        ELSE:
            push_back(remaining, s)
    push_back(remaining, Session{merged_start, merged_end, acc})
    sort_by_start_asc(remaining)
    state.sessions[key] = remaining

FUNCTION advance_watermark(state, new_wm, allowed_lateness_ms):
    IF new_wm <= state.watermark: RETURN
    state.watermark = new_wm
    expired = []
    FOR (key, win) IN state.active_windows:
        IF win.end_ms + allowed_lateness_ms <= new_wm:
            push_back(expired, (key, win))
    sort_by_end_start_key(expired)
    FOR (key, win) IN expired:
        emit_window(key, win)
        delete_window(state, key, win)                     // immediate eviction bounds RSS!
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `tumbling_and_sliding_historical_event_time` | Historical `2020-01-01T00:00:00Z` RFC 3339 stream processed in `< 100ms` wall time: verifies tumbling & sliding windows emit strictly on event-time watermark (proving wall clock unused!) | `ExactTextLines` |
| `conformance` | `session_window_bridge_merge` | Events at `t=10s`, `t=30s` (`gap=12s` -> 2 distinct sessions `[10,22)` and `[30,42)`), followed by out-of-order bridge event `t=21s` (`[21,33)` overlaps BOTH!) -> emits **single merged session `[10, 42)`** with combined `count=3, sum=...` | `ExactTextLines` |
| `conformance` | `late_side_output_and_checkpoint_resume` | Events exceeding `allowed_lateness` routed to `--late-out`; run with `--checkpoint-every 50` + kill at 50% + `--resume` -> combined output & `--late-out` match uninterrupted run line-for-line (0 duplicates, 0 losses!) | `ExactBytes` |
| `adversarial` | `bad_window_flags_and_malformed_ts` | `--window sliding` without `--slide-ms` -> exit `2`; malformed RFC 3339 timestamp -> `stderr`, exit `1` | `ExitAndNonEmptyStderr` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_100k_ooo_stream_checkpoint` | `N = 10,000` vs `10N = 100,000` out-of-order events (`10s` jitter, `2%` extreme late side-output, session gap merges) comparing uninterrupted run vs 50% `SIGKILL`/checkpoint `--resume` run | **Byte-identical** window & late side-output streams, **`PeakRSS <= M_base + 32 MiB`**, `ScalingRatio <= 25.0`, timeout `45s` | `DP-06`, `DP-10`, `DP-11` |

---

## 6. Stdlib Reuse Contract (`streamx`)

Export from `streamx` for `#78–#100`:
- `Processor`, `WatermarkTracker`, `TumblingAssigner`, `SlidingAssigner`, `SessionAssigner`, `CheckpointState`
- Directly reused by `#99 obs-telemetry` real-time alerting/windowed metric rollups.
