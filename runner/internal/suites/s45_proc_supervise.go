package suites

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

func suite45ProcSupervise() ChallengeSuite {
	return ChallengeSuite{
		ID:              45,
		Slug:            "proc-supervise",
		Title:           "Dual-Pipe Process Supervisor with Timeout & Group Teardown",
		Stage:           5,
		HostTier:        "L2+L3",
		HarnessMode:     "fs-sandbox+cli-stdio",
		DesignPressures: []string{"DP-07", "DP-09"},
		Reuses:          []int{11, 12, 20, 43},
		Cases:           buildCases45ProcSupervise,
	}
}

const procHelperC = `
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#ifdef _WIN32
#include <windows.h>
#include <io.h>
#include <fcntl.h>
static void sleep_ms(int ms) { Sleep((DWORD)ms); }
#else
#include <unistd.h>
#include <signal.h>
static void sleep_ms(int ms) { usleep((useconds_t)ms * 1000); }
static volatile sig_atomic_t got_sig = 0;
static void on_term(int sig) { (void)sig; got_sig = 1; }
#endif

int main(int argc, char **argv) {
#ifdef _WIN32
    _setmode(_fileno(stdin), _O_BINARY);
    _setmode(_fileno(stdout), _O_BINARY);
    _setmode(_fileno(stderr), _O_BINARY);
#endif
    if (argc < 2) return 2;
    if (strcmp(argv[1], "basic") == 0) {
        fwrite("hello-out", 1, 9, stdout);
        fwrite("hello-err", 1, 9, stderr);
        return 0;
    }
    if (strcmp(argv[1], "flaky") == 0 && argc >= 4) {
        int pass_on = atoi(argv[3]);
        int count = 0;
        FILE *f = fopen(argv[2], "rb");
        if (f) { fscanf(f, "%d", &count); fclose(f); }
        count++;
        f = fopen(argv[2], "wb");
        if (f) { fprintf(f, "%d", count); fclose(f); }
        if (count >= pass_on) {
            fwrite("ok", 1, 2, stdout);
            return 0;
        }
        return 3;
    }
    if (strcmp(argv[1], "coop_stdin") == 0) {
#ifndef _WIN32
        signal(SIGTERM, on_term);
#endif
        char buf[64];
        while (fread(buf, 1, sizeof(buf), stdin) > 0) {
#ifndef _WIN32
            if (got_sig) break;
#endif
        }
        fwrite("graceful", 1, 8, stdout);
        fflush(stdout);
        return 0;
    }
    if (strcmp(argv[1], "flood_err_then_out") == 0 && argc >= 3) {
        long sz = atol(argv[2]);
        char *ebuf = (char*)malloc(32768);
        char *obuf = (char*)malloc(32768);
        memset(ebuf, 'E', 32768);
        memset(obuf, 'O', 32768);
        long rem = sz;
        while (rem > 0) {
            size_t w = rem > 32768 ? 32768 : (size_t)rem;
            fwrite(ebuf, 1, w, stderr);
            rem -= (long)w;
        }
        fflush(stderr);
        rem = sz;
        while (rem > 0) {
            size_t w = rem > 32768 ? 32768 : (size_t)rem;
            fwrite(obuf, 1, w, stdout);
            rem -= (long)w;
        }
        fflush(stdout);
        free(ebuf); free(obuf);
        return 0;
    }
    if (strcmp(argv[1], "interleaved") == 0 && argc >= 3) {
        long sz = atol(argv[2]);
        char *ebuf = (char*)malloc(32768);
        char *obuf = (char*)malloc(32768);
        memset(ebuf, 'E', 32768);
        memset(obuf, 'O', 32768);
        long rem = sz;
        while (rem > 0) {
            size_t w = rem > 32768 ? 32768 : (size_t)rem;
            fwrite(ebuf, 1, w, stderr);
            fwrite(obuf, 1, w, stdout);
            rem -= (long)w;
        }
        fflush(stderr);
        fflush(stdout);
        free(ebuf); free(obuf);
        return 0;
    }
    if (strcmp(argv[1], "grandchild_worker") == 0 && argc >= 4) {
        FILE *rf = fopen(argv[2], "wb");
        if (rf) { fprintf(rf, "ready\n"); fclose(rf); }
        for (int i = 0; i < 250; i++) {
            FILE *hf = fopen(argv[3], "ab");
            if (hf) { fwrite("X", 1, 1, hf); fflush(hf); fclose(hf); }
            sleep_ms(40);
        }
        return 0;
    }
    if (strcmp(argv[1], "rogue_parent") == 0 && argc >= 4) {
#ifdef _WIN32
        char exePath[MAX_PATH];
        GetModuleFileNameA(NULL, exePath, MAX_PATH);
        char cmdLine[4096];
        snprintf(cmdLine, sizeof(cmdLine), "\"%s\" grandchild_worker \"%s\" \"%s\"", exePath, argv[2], argv[3]);
        STARTUPINFOA si; PROCESS_INFORMATION pi;
        ZeroMemory(&si, sizeof(si)); si.cb = sizeof(si);
        ZeroMemory(&pi, sizeof(pi));
        CreateProcessA(exePath, cmdLine, NULL, NULL, FALSE, 0, NULL, NULL, &si, &pi);
        if (pi.hThread) CloseHandle(pi.hThread);
        if (pi.hProcess) CloseHandle(pi.hProcess);
        while (1) { sleep_ms(100); }
#else
        signal(SIGTERM, SIG_IGN);
        pid_t pid = fork();
        if (pid == 0) {
            signal(SIGTERM, SIG_IGN);
            execl(argv[0], argv[0], "grandchild_worker", argv[2], argv[3], (char*)NULL);
            _exit(1);
        }
        while (1) { sleep_ms(100); }
#endif
    }
    return 2;
}
`

func buildProcHelper(ctx CustomRunContext) (string, error) {
	return ctx.BuildCFixtureExec("proc_helper", map[string][]byte{
		"main.c": []byte(procHelperC),
	})
}

func buildCases45ProcSupervise() []TestCase {
	return []TestCase{
		{
			Name:     "basic_exec_and_json_report",
			Category: CategorySmoke,
			Sandbox:  true,
			Timeout:  10 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				helper, err := buildProcHelper(ctx)
				if err != nil {
					return CustomRunResult{Passed: false, Message: err.Error()}
				}
				argv := append(append([]string(nil), ctx.BaseCmd...), "--json", "--", helper, "basic")
				res := ctx.RunProcess(argv, ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
				if res.ExitCode != 0 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("exit=%d err=%s", res.ExitCode, res.Stderr)}
				}
				var m map[string]any
				if err := json.Unmarshal(res.Stdout, &m); err != nil {
					return CustomRunResult{Passed: false, Message: err.Error()}
				}
				oh := sha256.Sum256([]byte("hello-out"))
				eh := sha256.Sum256([]byte("hello-err"))
				if m["ok"] != true || m["reason"] != "exited" || m["stdout_len"] != float64(len("hello-out")) || m["stderr_len"] != float64(len("hello-err")) ||
					m["stdout_sha256"] != hex.EncodeToString(oh[:]) ||
					m["stderr_sha256"] != hex.EncodeToString(eh[:]) {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("report mismatch: %v", m)}
				}
				return CustomRunResult{Passed: true, Duration: res.Duration, PeakRSSBytes: res.PeakRSSBytes}
			},
		},
		{
			Name:     "retries_and_deterministic_backoff",
			Category: CategoryConformance,
			Sandbox:  true,
			Timeout:  10 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				helper, err := buildProcHelper(ctx)
				if err != nil {
					return CustomRunResult{Passed: false, Message: err.Error()}
				}
				state := filepath.Join(ctx.WorkDir, "flaky.state")
				argv := append(append([]string(nil), ctx.BaseCmd...), "--retries", "3", "--backoff-ms", "25", "--no-sleep-backoff", "--json", "--", helper, "flaky", state, "3")
				res := ctx.RunProcess(argv, ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
				if res.ExitCode != 0 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("expected exit 0 after retries, got %d out=%s err=%s", res.ExitCode, res.Stdout, res.Stderr)}
				}
				var m map[string]any
				_ = json.Unmarshal(res.Stdout, &m)
				if m["ok"] != true || m["attempts"] != float64(3) {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("expected attempts=3, got %v", m)}
				}
				sched, _ := m["backoff_schedule_ms"].([]any)
				if len(sched) != 2 || sched[0] != float64(25) || sched[1] != float64(50) {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("expected [25,50], got %v", sched)}
				}
				return CustomRunResult{Passed: true, Duration: res.Duration, PeakRSSBytes: res.PeakRSSBytes}
			},
		},
		{
			Name:     "graceful_timeout_term",
			Category: CategoryConformance,
			Sandbox:  true,
			Timeout:  10 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				helper, err := buildProcHelper(ctx)
				if err != nil {
					return CustomRunResult{Passed: false, Message: err.Error()}
				}
				argv := append(append([]string(nil), ctx.BaseCmd...), "--timeout-ms", "150", "--grace-ms", "1000", "--json", "--", helper, "coop_stdin")
				res := ctx.RunProcess(argv, ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
				if res.ExitCode == 0 {
					return CustomRunResult{Passed: false, Message: "expected non-zero exit on timeout_term"}
				}
				var m map[string]any
				if err := json.Unmarshal(res.Stdout, &m); err != nil {
					return CustomRunResult{Passed: false, Message: err.Error()}
				}
				if m["reason"] != "timeout_term" || m["ok"] != false {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("expected reason=timeout_term, got %v", m)}
				}
				return CustomRunResult{Passed: true, Duration: res.Duration, PeakRSSBytes: res.PeakRSSBytes}
			},
		},
		{
			Name:     "dual_pipe_1mb_stderr_before_stdout",
			Category: CategoryAdversarial,
			Sandbox:  true,
			Timeout:  15 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				helper, err := buildProcHelper(ctx)
				if err != nil {
					return CustomRunResult{Passed: false, Message: err.Error()}
				}
				const sz = 1048576
				argv := append(append([]string(nil), ctx.BaseCmd...), "--timeout-ms", "10000", "--json", "--", helper, "flood_err_then_out", "1048576")
				res := ctx.RunProcess(argv, ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
				if res.ExitCode != 0 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("flood failed exit=%d err=%s", res.ExitCode, res.Stderr)}
				}
				var m map[string]any
				_ = json.Unmarshal(res.Stdout, &m)
				wantE := sha256.Sum256(bytes.Repeat([]byte{'E'}, sz))
				wantO := sha256.Sum256(bytes.Repeat([]byte{'O'}, sz))
				if m["stdout_len"] != float64(sz) || m["stderr_len"] != float64(sz) ||
					m["stdout_sha256"] != hex.EncodeToString(wantO[:]) ||
					m["stderr_sha256"] != hex.EncodeToString(wantE[:]) {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("1MB dual-pipe sha/len mismatch: %v", m)}
				}
				return CustomRunResult{Passed: true, Duration: res.Duration, PeakRSSBytes: res.PeakRSSBytes}
			},
		},
		{
			Name:     "rogue_grandchild_group_kill",
			Category: CategoryAdversarial,
			Sandbox:  true,
			Timeout:  15 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				helper, err := buildProcHelper(ctx)
				if err != nil {
					return CustomRunResult{Passed: false, Message: err.Error()}
				}
				ready := filepath.Join(ctx.WorkDir, "gc.ready")
				hb := filepath.Join(ctx.WorkDir, "gc.hb")
				argv := append(append([]string(nil), ctx.BaseCmd...), "--timeout-ms", "350", "--grace-ms", "150", "--json", "--", helper, "rogue_parent", ready, hb)
				res := ctx.RunProcess(argv, ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
				if res.ExitCode == 0 {
					return CustomRunResult{Passed: false, Message: "expected non-zero exit on timeout_kill"}
				}
				var m map[string]any
				if err := json.Unmarshal(res.Stdout, &m); err != nil {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("bad json %v out=%s", err, res.Stdout)}
				}
				if m["reason"] != "timeout_kill" {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("expected timeout_kill, got %v", m)}
				}
				if _, rerr := os.Stat(ready); rerr != nil {
					return CustomRunResult{Passed: false, Message: "grandchild never started before timeout"}
				}
				st1, _ := os.Stat(hb)
				time.Sleep(180 * time.Millisecond)
				st2, _ := os.Stat(hb)
				var sz1, sz2 int64
				if st1 != nil {
					sz1 = st1.Size()
				}
				if st2 != nil {
					sz2 = st2.Size()
				}
				if sz2 > sz1 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("grandchild still ticking after timeout_kill: %d -> %d", sz1, sz2)}
				}
				return CustomRunResult{Passed: true, Duration: res.Duration, PeakRSSBytes: res.PeakRSSBytes}
			},
		},
		{
			Name:     "cli_errors_missing_cmd",
			Category: CategoryAdversarial,
			Sandbox:  true,
			Timeout:  10 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				bad := [][]string{
					{"--json"},
					{"--timeout-ms", "-1", "--", "echo", "hi"},
					{"--retries", "-2", "--", "echo", "hi"},
				}
				for _, b := range bad {
					r := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), b...), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
					if r.ExitCode != 2 || len(bytes.TrimSpace(r.Stderr)) == 0 {
						return CustomRunResult{Passed: false, Message: fmt.Sprintf("bad args %v expected exit 2, got %d stderr=%q", b, r.ExitCode, r.Stderr)}
					}
				}
				return CustomRunResult{Passed: true}
			},
		},
		{
			Name:     "stress_dual_pipe_10mb_streams",
			Category: CategoryStress,
			Sandbox:  true,
			Timeout:  30 * time.Second,
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 32 << 20,
				Scaling: &ScalingSpec{
					MaxRatio:       25.0,
					SmallCustomRun: makeDualPipeScalingRun(1 << 20),
				},
			},
			CustomRun: makeDualPipeScalingRun(10 << 20),
		},
	}
}

func makeDualPipeScalingRun(sz int) func(CustomRunContext) CustomRunResult {
	return func(ctx CustomRunContext) CustomRunResult {
		helper, err := buildProcHelper(ctx)
		if err != nil {
			return CustomRunResult{Passed: false, Message: err.Error()}
		}
		argv := append(append([]string(nil), ctx.BaseCmd...), "--json", "--", helper, "interleaved", fmt.Sprintf("%d", sz))
		res := ctx.RunProcess(argv, ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
		if res.ExitCode != 0 {
			return CustomRunResult{Passed: false, Message: fmt.Sprintf("interleaved %d exit=%d stderr=%s", sz, res.ExitCode, res.Stderr), ExitCode: res.ExitCode, Duration: res.Duration, PeakRSSBytes: res.PeakRSSBytes}
		}
		var m map[string]any
		_ = json.Unmarshal(res.Stdout, &m)
		wantO := sha256.Sum256(bytes.Repeat([]byte{'O'}, sz))
		wantE := sha256.Sum256(bytes.Repeat([]byte{'E'}, sz))
		if m["stdout_len"] != float64(sz) || m["stderr_len"] != float64(sz) ||
			m["stdout_sha256"] != hex.EncodeToString(wantO[:]) ||
			m["stderr_sha256"] != hex.EncodeToString(wantE[:]) {
			return CustomRunResult{Passed: false, Message: "10MB interleaved sha mismatch", Duration: res.Duration, PeakRSSBytes: res.PeakRSSBytes}
		}
		return CustomRunResult{Passed: true, ExitCode: 0, Duration: res.Duration, PeakRSSBytes: res.PeakRSSBytes}
	}
}
