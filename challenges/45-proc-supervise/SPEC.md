# Challenge #45: Dual-Pipe Process Supervisor with Timeout & Group Teardown (`proc-supervise`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#45` / `proc-supervise` |
| **Stage** | Stage 5 — OS Automation, Processes, WAL & Local IPC (`#41–#50`) |
| **Host Primitive Tier** | `L2+L3` (`L2` monotonic clock; `L3` single-child independent process-group/JobObject spawn, dual `stdout`+`stderr` concurrent pipe multiplexing, `SIGTERM` → `SIGKILL` / Windows graceful-close → `TerminateJobObject`) |
| **Harness Mode** | `fs-sandbox` + `cli-stdio` |
| **Primary Breakthrough** | **Deadlock-free concurrent dual-pipe (`stdout` + `stderr`) draining** (defeating the classic 64 KB OS pipe buffer deadlock when a child writes 1 MB to `stderr` before writing to `stdout`), monotonic-clock deadline escalation (`SIGTERM` / graceful close → grace window → process-group `SIGKILL` / Job Object kill wiping out orphan grandchildren), and deterministic retry backoff |
| **Design Pressures** | `DP-07` (64 KB OS pipe deadlock when child floods `stderr` before `stdout`, plus orphan grandchild process leakage when a rogue child traps/ignores termination signals), `DP-09` (Accurate wall-time timeout cancellation and multi-stream capture) |
| **Contributes Stdlib** | `procx` — Dual-pipe deadlock-free process supervisor, monotonic timeout/graceful-teardown state machine, and retry runner (reused by `#48`, `#50`, `#65`, `#97`) |
| **Reuses Stdlib** | `#11` (`jsonx`), `#12` (`clispec`), `#20` (`logx`), `#43` (`buildx`) |

---

## 1. Objective & Real-World Utility

Build `proc-supervise`, a production-grade process wrapper and reusable supervision library (`procx`). `proc-supervise` launches a target command in an isolated process group (POSIX `setpgid` / Windows Job Object), drains `stdout` and `stderr` concurrently without deadlocking regardless of write order or volume, enforces a monotonic wall-clock `--timeout-ms` with two-phase teardown (graceful signal/close followed by hard process-group termination after `--grace-ms`), supports exponential-backoff retries on non-zero exit (with `--no-sleep-backoff` for deterministic testing), and emits a structured Canonical JSON execution report. `procx` is directly reused by `#48` (`bench-tap`), `#50` (`jsonrpc-ipc`), `#65` (`supervise-tree`), and `#97` (`hermetic-build`).

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L2+L3`)**: `L2` monotonic clock & sleep; `L3` direct subprocess spawn in isolated process group (`setpgid`/`kill(-pgid)` on POSIX; `CreateJobObject`/`AssignProcessToJobObject`/`TerminateJobObject` on Windows), dual-pipe `stdout`+`stderr` concurrent capture (`poll`/`select` or lightweight dual-reader tasks), `waitpid`/process exit status.
- **Honor-System Guideline**: Implement dual-pipe concurrent multiplexing, monotonic timeout escalation, process-group cleanup, and JSON report generation yourself in `procx`; do not call external supervisors (`timeout`, `supervisord`, `systemd-run`).

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
proc-supervise [--timeout-ms <T>] [--grace-ms <G>] [--retries <R>] [--backoff-ms <B>] [--no-sleep-backoff] [--json] -- <CMD> [ARGS...]
```
Missing `-- <CMD>`, negative `--timeout-ms`/`--grace-ms`/`--retries`/`--backoff-ms`, or unknown flags → diagnostic to `stderr`, exit `2`.

### Flags & Defaults
- `--timeout-ms <T>`: Per-attempt monotonic timeout in milliseconds (`0` = no timeout; default `0`).
- `--grace-ms <G>`: Grace period after sending graceful termination before escalating to hard process-group kill (default `500`).
- `--retries <R>`: Maximum retry attempts AFTER initial failure (`0` = single attempt; total max attempts = `R + 1`; default `0`). Retries trigger only on non-zero exit or timeout.
- `--backoff-ms <B>`: Base backoff delay before retry `k` (`B * 2^k` ms; default `50`).
- `--no-sleep-backoff`: Record computed backoff schedule in the report without sleeping between retries (deterministic test mode).
- `--json`: Emit Canonical JSON report to `stdout` (instead of forwarding raw child streams directly). When `--json` is omitted, forward child `stdout` to supervisor `stdout` and child `stderr` to supervisor `stderr`.

### Cross-Platform Graceful vs Hard-Kill Teardown Contract
- **POSIX**: Spawn child with `Setpgid: true` (`pgid = child.pid`). On timeout:
  1. Send `SIGTERM` to `-pgid` (entire process group).
  2. Wait up to `--grace-ms` while continuing to drain `stdout` and `stderr` pipes until EOF.
  3. If still alive after `--grace-ms`: send `SIGKILL` to `-pgid`, drain pipes to EOF, and reap child.
- **Windows**: Spawn child attached to a Windows Job Object (`JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE`) with an open `stdin` pipe (or `CTRL_BREAK_EVENT` / stdin EOF close signal). On timeout:
  1. Initiate graceful close by closing the supervisor's `stdin` handle to the child (and sending `CTRL_BREAK_EVENT` when applicable), allowing cooperative children to flush and exit cleanly (`timeout_term`).
  2. Wait up to `--grace-ms` while continuing to drain `stdout` and `stderr`.
  3. If any process in the Job Object remains alive after `--grace-ms`: call `TerminateJobObject` (killing the child AND any spawned grandchild processes!) and wait/drain pipes to EOF (`timeout_kill`).
- *(Test fixture compatibility: cooperative test helpers exit cleanly upon `SIGTERM` or `stdin` EOF; rogue test helpers ignore `SIGTERM`/ignore `stdin` EOF and spawn a detached grandchild holding a lock/file so both graceful `timeout_term` and hard `timeout_kill` paths are identically verified on POSIX and Windows!)*

### Canonical JSON Output Schema (`--json`)
```json
{
  "ok": true,
  "exit_code": 0,
  "reason": "exited",
  "attempts": 1,
  "duration_ms": 12,
  "stdout_len": 1048576,
  "stderr_len": 1048576,
  "stdout_sha256": "<64-hex>",
  "stderr_sha256": "<64-hex>",
  "backoff_schedule_ms": []
}
```
- `reason`: `"exited"` (normal exit), `"timeout_term"` (exited during graceful phase), `"timeout_kill"` (required hard kill after `--grace-ms`), or `"spawn_error"`.
- `stdout_sha256` / `stderr_sha256`: `#23` SHA-256 hex digest of full captured bytes (computed streaming or over captured buffer so even multi-MB streams are verified bit-for-bit!).
- Include `"stdout_preview"` / `"stderr_preview"` (first 256 UTF-8-safe bytes or base64? Keep exact fields above; optional `"stdout_head"` if needed, never altering core keys).

### Exit Codes
- `0`: Final attempt exited with status `0` (`reason == "exited"`).
- `1`: Final attempt failed (`exit_code != 0`), timed out (`timeout_term` / `timeout_kill`), or failed to spawn. (Wait: in non-`--json` mode, exit `1` on timeout/spawn error or propagate child exit code; in `--json` mode, exit `0` if `ok == true` else `1` or child non-zero? Let's make it crisp: exit `0` iff final attempt exited `0`, else exit `1` on timeout/spawn error or child non-zero exit code—actually exiting `child.exit_code` when `exited` and `124` on timeout, or always `1`? Standard: `0` if final attempt exited `0`; `124` on timeout; `child.exit_code` (clamped non-zero) on child failure; `2` on CLI usage error! Wait—if `--json` is passed and `ok == false`, returning non-zero (`124` for timeout, `child.exit_code` for failure) is both standard `timeout(1)` convention and clean.)

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### Deadlock-Free Dual-Pipe Multiplexer & Escalation State Machine
```text
FUNCTION supervise_once(cmd, args, timeout_ms, grace_ms) -> AttemptResult:
    t0 = monotonic_now_ns()
    proc, stdout_r, stderr_r = spawn_in_isolated_group(cmd, args)
    IF spawn_failed: RETURN AttemptResult{reason: "spawn_error", exit_code: 1}

    // Drain stdout_r and stderr_r CONCURRENTLY (via non-blocking poll/select OR dual reader tasks)
    // so neither 64 KB OS pipe buffer can EVER fill and block the child! (DP-07)
    out_state = StreamHasher.init()
    err_state = StreamHasher.init()
    start_concurrent_drain(stdout_r, &out_state)
    start_concurrent_drain(stderr_r, &err_state)

    deadline = (timeout_ms > 0) ? t0 + timeout_ms * 1_000_000 : INF
    reason = "exited"

    // Wait for child exit OR timeout deadline
    exited = wait_until(proc, deadline)
    IF NOT exited:
        // Phase 1: Graceful termination signal to process group / stdin-EOF close
        send_graceful_group_term(proc)
        grace_deadline = monotonic_now_ns() + grace_ms * 1_000_000
        exited_gracefully = wait_until(proc, grace_deadline)
        IF exited_gracefully:
            reason = "timeout_term"
        ELSE:
            // Phase 2: Hard kill entire process group / Job Object (kills grandchildren!)
            send_hard_group_kill(proc)
            wait_forever_reap(proc)
            reason = "timeout_kill"

    // Wait for both pipe drainers to observe EOF after process group teardown
    join_drainers()
    exit_code = proc.exit_code
    dur_ms = (monotonic_now_ns() - t0) / 1_000_000
    RETURN AttemptResult{
        exit_code: exit_code, reason: reason, duration_ms: dur_ms,
        stdout_len: out_state.len, stdout_sha256: out_state.hex(),
        stderr_len: err_state.len, stderr_sha256: err_state.hex()
    }
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `basic_exec_and_json_report` | Runs portable child emitting known `stdout`/`stderr` bytes; verifies `ok: true`, `reason: "exited"`, exact lengths & SHA-256 digests | `CanonicalJSON` |
| `conformance` | `retries_and_deterministic_backoff` | Flaky child failing twice then succeeding on attempt 3 with `--retries 3 --backoff-ms 25 --no-sleep-backoff` → `ok: true`, `attempts: 3`, `backoff_schedule_ms: [25, 50]` | `CanonicalJSON` |
| `conformance` | `graceful_timeout_term` | Cooperative child ignoring immediate exit until graceful close/`SIGTERM`, running under `--timeout-ms 150 --grace-ms 1000` → `reason: "timeout_term"`, non-zero exit | `AllOf` (`NonZeroExit` + `CanonicalJSON`) |
| `adversarial` | `dual_pipe_1mb_stderr_before_stdout` | Child writes **1 MiB to `stderr` FIRST**, then **1 MiB to `stdout`** (16x the 64 KB pipe buffer!) → zero deadlock, `stdout_len == 1048576`, `stderr_len == 1048576`, exact SHA-256 match | `CanonicalJSON` |
| `adversarial` | `rogue_grandchild_group_kill` | Rogue child ignores graceful close/`SIGTERM` and spawns a sleeping grandchild holding a sentinel/lock; `--timeout-ms 150 --grace-ms 150` triggers `timeout_kill` and **verifies grandchild process is terminated** | `AllOf` (`NonZeroExit` + `CanonicalJSON` + `CustomFunc` grandchild-dead check) |
| `adversarial` | `cli_errors_missing_cmd` | Missing `-- <CMD>` or negative `--timeout-ms` / `--retries` → exit `2` + non-empty `stderr` | `ExitAndNonEmptyStderr` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_dual_pipe_10mb_streams` | Child writes `N=1 MB` vs `10N=10 MB` interleaved across `stderr` and `stdout` in 32 KB bursts | Exact `stdout_sha256` & `stderr_sha256`, `ScalingRatio <= 25.0`, `PeakRSS <= M_base + 32 MiB`, timeout `30s` | `DP-07`, `DP-09` |

---

## 6. Stdlib Reuse Contract (`procx`)

Export from `procx` for `#48–#100`:
- `Supervise(spec SuperviseSpec) (SuperviseReport, error)` — dual-pipe deadlock-free process supervisor with process-group timeout escalation and retries (`reused by #48, #50, #65, #97`).
