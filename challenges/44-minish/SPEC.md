# Challenge #44: POSIX-Subset Shell with Pipes, Redirections & Quoting (`minish`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#44` / `minish` |
| **Stage** | Stage 5 — OS Automation, Processes, WAL & Local IPC (`#41–#50`) |
| **Host Primitive Tier** | `L3` (`pipe`, `dup2`/stdio redirection, direct `argv` `spawn`/`exec`, `waitpid`, `chdir`/`getcwd`, `SIGPIPE` handling) |
| **Harness Mode** | `fs-sandbox` + `cli-stdio` |
| **Primary Breakthrough** | Multi-stage anonymous **OS pipeline wiring (`cmd1 \| cmd2 \| cmd3`)** with deterministic parent pipe-FD closure (preventing EOF deadlocks), `SIGPIPE`/broken-pipe tolerance on early downstream exit (`high_throughput_gen \| head -n 5`), POSIX single/double quote & backslash lexical rules, and exact expansion ordering (quotes → `$VAR` → glob → redirection) |
| **Design Pressures** | `DP-07` (Parent forgetting to close pipe write-ends causes downstream EOF hang + zombie child leaks + `SIGPIPE` killing the shell itself!), `DP-08` (5 MB streaming backpressure across 3-stage and 5-stage OS pipes) |
| **Contributes Stdlib** | `shellx` — POSIX-subset lexer, AST parser, variable/glob expander, builtins, and multi-process pipeline executor |
| **Reuses Stdlib** | `#03` (`envx`), `#07` (`pathurl`), `#31` (`globx`), `#41` (`walkx`), `#43` (`buildx`) |

---

## 1. Objective & Real-World Utility

Build `minish`, a non-interactive POSIX-subset script runner and reusable command-execution library (`shellx`). `minish` parses and executes scripts containing POSIX quoting (`'...'`, `"..."`, `\`), `#` comments, variable expansion (`$VAR`, `${VAR}`, `$?`), path globbing (`#31` + `#41`), multi-stage pipelines (`|`), file-descriptor redirections (`<`, `>`, `>>`, `2>`, `2>&1`), short-circuit lists (`&&`, `||`, `;`), and essential shell builtins (`cd`, `pwd`, `export`, `unset`, `echo`, `exit`, `true`, `false`).

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L3`)**: `argv`, `env`, `chdir`/`getcwd`, regular file open/create/append for redirections (`L1`), OS anonymous `pipe`, stdio FD wiring (`dup2` / spawn stdio), direct child `spawn`/`exec` + `waitpid`, and `SIGPIPE` ignore/handling (`L3`).
- **Honor-System Guideline**: Implement the lexer, parser, expansion pipeline, builtins, and OS pipe/redirection process wiring yourself in `shellx`; do not delegate execution to `/bin/sh -c`, `bash`, `cmd.exe`, `powershell`, or `system()`.

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
minish -c <SCRIPT> [ARGS...]
minish <SCRIPT_FILE> [ARGS...]
minish                 (reads script from stdin until EOF)
```
Invalid CLI flags (e.g., `-c` with missing script argument) → diagnostic to `stderr`, exit `2`. Missing `<SCRIPT_FILE>` → diagnostic to `stderr`, exit `127` or `1` (specifically exit `1` or `127`; let's standardize: missing script file → exit `1` + `stderr`; unknown external command in script → exit `127` + `stderr` and set `$? = 127`).

### Supported Language Subset
1. **Lexing & Quoting**:
   - `#` begins a comment until `\n` only when unquoted and at token boundary.
   - Single quotes `'...'`: zero expansion, all characters literal until closing `'`. Unterminated quote → syntax error to `stderr`, exit `2`.
   - Double quotes `"..."`: expands `$VAR`, `${VAR}`, `$?`; recognizes `\"`, `\\`, `\$`, `\n` (as newline? In POSIX double quotes `\` only escapes `$`, `` ` ``, `"`, `\`, and `\n` line continuation; other `\x` stay `\x`). Does NOT perform globbing!
   - Unquoted `\x`: escapes `x` literally (making glob metacharacters `\*` literal).
2. **Expansion Order (on each command word)**:
   1. Variable expansion (`$VAR`, `${VAR}`, `$?`; positional `$1..$9` if passed after script). Unset variables expand to `""` (empty string) unless unquoted empty words are elided (unquoted empty expansion drops empty word; `"$EMPTY"` preserves empty word `""`).
   2. Pathname globbing (`*`, `?`, `[...]` via `#31`/`#41`) ONLY on unquoted segments containing unescaped glob characters; if zero matches, keep the literal word unchanged (POSIX default); matches sorted lexicographically ASC.
3. **Redirections** (applied left-to-right per simple command; missing/unopenable target → diagnostic to `stderr`, command exit `1`):
   - `< file`: redirect stdin (`fd 0`) from `file`.
   - `> file`: redirect stdout (`fd 1`) truncate/create `file`.
   - `>> file`: redirect stdout (`fd 1`) append/create `file`.
   - `2> file`: redirect stderr (`fd 2`) truncate/create `file`.
   - `2>&1`: duplicate current stdout (`fd 1`) onto stderr (`fd 2`) (so `> out 2>&1` sends both to `out`, whereas `2>&1 > out` sends stderr to original stdout and stdout to `out`!).
4. **Pipelines & Lists**:
   - `cmd1 | cmd2 | ... | cmdN`: all stages execute concurrently connected by OS anonymous pipes; the shell MUST NOT deadlock on full pipes and MUST close all parent pipe ends immediately after spawning children. Exit status `$?` of a pipeline is the exit code of `cmdN` (the last stage).
   - Broken pipe (`SIGPIPE`/`EPIPE`): `minish` itself ignores `SIGPIPE` so upstream early-exit does not kill `minish`; upstream children receive default `SIGPIPE` / write error and exit cleanly without hanging the pipeline.
   - `list1 && list2` (run `list2` iff `$? == 0`), `list1 || list2` (run `list2` iff `$? != 0`), `;` and `\n` sequential separators.
5. **Builtins**:
   - `cd [DIR]` (default `$HOME`, updates `PWD`), `pwd`, `export [K=V | K]`, `unset K...`, `echo [-n] [ARGS...]`, `true` (0), `false` (1), `exit [N]` (default `$?`). Builtins inside a pipeline run without corrupting parent shell `cd`/`export` state; standalone builtins mutate parent shell state.

### Exit Codes
- Exit code of the last executed command (or `exit N` argument), `2` on syntax/unterminated-quote/CLI error, `127` when an external command is not found.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### Multi-Stage OS Pipeline Wiring & Leak-Free Parent Teardown
```text
FUNCTION exec_pipeline(stages: Array<SimpleCmd>, shell_state: &ShellState) -> int:
    n = len(stages)
    IF n == 1 AND is_builtin(stages[0]):
        RETURN exec_builtin_with_redirects(stages[0], shell_state, mutate_parent=true)

    // Create n - 1 OS pipes: pipes[i] connects stage i stdout -> stage i+1 stdin
    pipes = [ os_pipe() FOR i = 0 TO n - 2 ]
    children = []

    FOR i = 0 TO n - 1:
        in_fd  = (i == 0)     ? PARENT_STDIN  : pipes[i - 1].read_end
        out_fd = (i == n - 1) ? PARENT_STDOUT : pipes[i].write_end
        err_fd = PARENT_STDERR

        // Apply per-stage redirections in left-to-right order onto (in_fd, out_fd, err_fd)
        fds, redir_err = open_redirections(stages[i].redirs, in_fd, out_fd, err_fd)
        IF redir_err != NONE:
            close_unused_pipe_ends_if_needed(...)
            IF i == n - 1: last_status = 1
            CONTINUE

        IF is_builtin(stages[i]):
            // Run builtin in isolated sub-state (e.g. thread/task writing to out_fd and closing it!)
            child = spawn_builtin_stage(stages[i], clone_state(shell_state), fds)
        ELSE:
            child = spawn_external_cmd(stages[i].argv, shell_state.cwd, shell_state.env, fds)
        push(children, child)
        close_stage_opened_redir_files(fds)

    // CRITICAL DP-07 INVARIANT: close ALL pipe read/write ends in the parent IMMEDIATELY
    // after spawning all stages so downstream stages see EOF when upstream exits!
    FOR p IN pipes:
        close(p.read_end)
        close(p.write_end)

    // Wait for ALL children to prevent zombies; capture exit status of final stage
    last_status = 0
    FOR idx, child IN children:
        st = wait_process(child)
        IF idx == len(children) - 1:
            last_status = st
    RETURN last_status
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `quoting_vars_and_builtins` | Single vs double quotes, backslash escapes, `export`, `$VAR`/`${VAR}`, `cd`/`pwd`, `&&`/`||`/`;`, and `$?` propagation | `ExactBytes` |
| `conformance` | `redirections_order_and_globs` | `<`, `>`, `>>`, `2>`, `> out 2>&1` vs `2>&1 > out`, unquoted glob expansion (sorted ASC) vs quoted literal `*` and unmatched literal glob | `ExactBytes` |
| `conformance` | `three_stage_pipeline_and_subshell_isolation` | `cmd1 \| cmd2 \| cmd3` data transformation + verifying `cd`/`export` inside a pipeline stage does NOT mutate parent shell state | `ExactBytes` |
| `adversarial` | `broken_pipe_early_exit` | High-volume upstream producer (generating > 5 MB) piped into an early-exit consumer (`#04 head -n 5`): pipeline completes promptly and `minish` survives the broken pipe. The portable oracle checks completion and exact stdout, not an OS-wide zombie count | `AllOf` (`ExitCode(0)` + `ExactBytes`) |
| `adversarial` | `syntax_and_missing_cmd_errors` | Unterminated quote → exit `2`; missing redirect target → exit `1`; nonexistent command → exit `127` + `$? == 127` | `ExitAndNonEmptyStderr` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_5stage_5mb_pipeline` | 5-stage pipeline streaming `N=512 KiB` vs `10N=5 MiB` payload through byte-transforming child processes | Exact SHA-256 of final output, `ScalingRatio <= 25.0`, `PeakRSS <= M_base + 32 MiB`, timeout `30s` | `DP-07`, `DP-08` |

---

## 6. Stdlib Reuse Contract (`shellx`)

Export from `shellx` for `#45–#100`:
- `ParseScript(src string) (ScriptAST, error)` and `ExecScript(src string, state *ShellState) (int, error)` — reusable script parser and OS pipeline orchestrator.
