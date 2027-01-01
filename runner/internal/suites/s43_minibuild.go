package suites

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func suite43Minibuild() ChallengeSuite {
	return ChallengeSuite{
		ID:              43,
		Slug:            "minibuild",
		Title:           "Incremental DAG Build Runner & Content-Addressed Action Cache",
		Stage:           5,
		HostTier:        "L3",
		HarnessMode:     "fs-sandbox",
		DesignPressures: []string{"DP-07", "DP-13", "DP-15"},
		Reuses:          []int{3, 5, 6, 11, 12, 13, 19, 21, 23, 31, 38, 41, 42},
		Cases:           buildCases43Minibuild,
	}
}

const minibuildHelperC = `
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#ifdef _WIN32
#include <io.h>
#include <fcntl.h>
#endif

int main(int argc, char **argv) {
#ifdef _WIN32
    _setmode(_fileno(stdout), _O_BINARY);
    _setmode(_fileno(stderr), _O_BINARY);
#endif
    if (argc < 2) return 2;
    if (strcmp(argv[1], "write") == 0 && argc >= 4) {
        FILE *f = fopen(argv[2], "wb");
        if (!f) return 1;
        fwrite(argv[3], 1, strlen(argv[3]), f);
        fclose(f);
        return 0;
    }
    if (strcmp(argv[1], "log_write") == 0 && argc >= 6) {
        FILE *lf = fopen(argv[2], "ab");
        if (!lf) return 1;
        fprintf(lf, "%s\n", argv[3]);
        fclose(lf);
        FILE *of = fopen(argv[4], "wb");
        if (!of) return 1;
        for (int i = 5; i < argc; i++) {
            fwrite(argv[i], 1, strlen(argv[i]), of);
            if (i + 1 < argc) fputc(' ', of);
        }
        fclose(of);
        return 0;
    }
    if (strcmp(argv[1], "copy_cat") == 0 && argc >= 6) {
        FILE *lf = fopen(argv[2], "ab");
        if (!lf) return 1;
        fprintf(lf, "%s\n", argv[3]);
        fclose(lf);
        FILE *in = fopen(argv[4], "rb");
        if (!in) return 1;
        FILE *of = fopen(argv[5], "wb");
        if (!of) { fclose(in); return 1; }
        char buf[4096];
        size_t n;
        while ((n = fread(buf, 1, sizeof(buf), in)) > 0) fwrite(buf, 1, n, of);
        if (argc >= 7) fwrite(argv[6], 1, strlen(argv[6]), of);
        fclose(in);
        fclose(of);
        return 0;
    }
    if (strcmp(argv[1], "exit") == 0 && argc >= 3) {
        if (argc >= 5) {
            FILE *lf = fopen(argv[3], "ab");
            if (lf) { fprintf(lf, "%s\n", argv[4]); fclose(lf); }
        }
        return atoi(argv[2]);
    }
    return 2;
}
`

func buildMinibuildHelper(ctx CustomRunContext) (string, error) {
	return ctx.BuildCFixtureExec("mbuild_helper", map[string][]byte{
		"main.c": []byte(minibuildHelperC),
	})
}

func tomlEscPath(p string) string {
	return strings.ReplaceAll(p, `\`, `\\`)
}

func buildCases43Minibuild() []TestCase {
	return []TestCase{
		{
			Name:     "diamond_dag_and_noop_rebuild",
			Category: CategorySmoke,
			Sandbox:  true,
			Timeout:  15 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				helper, err := buildMinibuildHelper(ctx)
				if err != nil {
					return CustomRunResult{Passed: false, Message: err.Error()}
				}
				ws := filepath.Join(ctx.WorkDir, "diamond")
				_ = os.MkdirAll(ws, 0o755)
				_ = os.WriteFile(filepath.Join(ws, "in.txt"), []byte("seed"), 0o644)
				logP := filepath.Join(ws, "exec.log")
				h := tomlEscPath(helper)
				l := tomlEscPath(logP)

				manifest := fmt.Sprintf(`
[targets.a]
cmd = ["%s", "copy_cat", "%s", "a", "in.txt", "a.out", ":A"]
inputs = ["in.txt"]
outputs = ["a.out"]

[targets.b]
deps = ["a"]
cmd = ["%s", "copy_cat", "%s", "b", "a.out", "b.out", ":B"]
inputs = ["a.out"]
outputs = ["b.out"]

[targets.c]
deps = ["a"]
cmd = ["%s", "copy_cat", "%s", "c", "a.out", "c.out", ":C"]
inputs = ["a.out"]
outputs = ["c.out"]

[targets.d]
deps = ["b", "c"]
cmd = ["%s", "log_write", "%s", "d", "d.out", "doneD"]
inputs = ["b.out", "c.out"]
outputs = ["d.out"]

[targets.e]
deps = ["d"]
cmd = ["%s", "log_write", "%s", "e", "e.out", "doneE"]
inputs = ["d.out"]
outputs = ["e.out"]

[targets.f]
deps = ["e"]
cmd = ["%s", "log_write", "%s", "f", "f.out", "doneF"]
inputs = ["e.out"]
outputs = ["f.out"]
`, h, l, h, l, h, l, h, l, h, l, h, l)
				manPath := filepath.Join(ws, "build.toml")
				_ = os.WriteFile(manPath, []byte(manifest), 0o644)

				r1 := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "-f", manPath, "--json"), ws, ctx.Env, nil, ctx.Timeout)
				if r1.ExitCode != 0 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("pass1 exit=%d stderr=%s", r1.ExitCode, r1.Stderr), ExitCode: r1.ExitCode}
				}
				_ = os.Remove(logP)

				r2 := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "-f", manPath, "--json"), ws, ctx.Env, nil, ctx.Timeout)
				if r2.ExitCode != 0 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("pass2 exit=%d stderr=%s", r2.ExitCode, r2.Stderr), ExitCode: r2.ExitCode}
				}
				if _, statErr := os.Stat(logP); !os.IsNotExist(statErr) {
					return CustomRunResult{Passed: false, Message: "expected 0 executions on pass2"}
				}
				var m2 map[string]any
				if err := json.Unmarshal(r2.Stdout, &m2); err != nil {
					return CustomRunResult{Passed: false, Message: err.Error()}
				}
				if execArr, _ := m2["executed"].([]any); len(execArr) != 0 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("expected executed=[] on noop, got %v", execArr)}
				}
				return CustomRunResult{Passed: true, Duration: r1.Duration + r2.Duration, PeakRSSBytes: maxU64(r1.PeakRSSBytes, r2.PeakRSSBytes)}
			},
		},
		{
			Name:     "input_and_recipe_invalidation",
			Category: CategoryConformance,
			Sandbox:  true,
			Timeout:  15 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				helper, err := buildMinibuildHelper(ctx)
				if err != nil {
					return CustomRunResult{Passed: false, Message: err.Error()}
				}
				ws := filepath.Join(ctx.WorkDir, "inv")
				_ = os.MkdirAll(ws, 0o755)
				_ = os.WriteFile(filepath.Join(ws, "leaf1.txt"), []byte("L1"), 0o644)
				_ = os.WriteFile(filepath.Join(ws, "leaf2.txt"), []byte("L2"), 0o644)
				logP := filepath.Join(ws, "exec.log")
				h := tomlEscPath(helper)
				l := tomlEscPath(logP)

				writeMan := func(tag string) string {
					return fmt.Sprintf(`
[targets.left]
cmd = ["%s", "copy_cat", "%s", "left", "leaf1.txt", "left.out", "%s"]
inputs = ["leaf1.txt"]
outputs = ["left.out"]

[targets.left_top]
deps = ["left"]
cmd = ["%s", "copy_cat", "%s", "left_top", "left.out", "left_top.out", ":T"]
inputs = ["left.out"]
outputs = ["left_top.out"]

[targets.right]
cmd = ["%s", "copy_cat", "%s", "right", "leaf2.txt", "right.out", ":R"]
inputs = ["leaf2.txt"]
outputs = ["right.out"]
`, h, l, tag, h, l, h, l)
				}
				manPath := filepath.Join(ws, "build.toml")
				_ = os.WriteFile(manPath, []byte(writeMan(":v1")), 0o644)

				r1 := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "-f", manPath, "--json"), ws, ctx.Env, nil, ctx.Timeout)
				if r1.ExitCode != 0 {
					return CustomRunResult{Passed: false, Message: "build1 failed"}
				}

				// 1. Modify leaf1.txt -> only left + left_top run (right skipped)
				_ = os.Remove(logP)
				_ = os.WriteFile(filepath.Join(ws, "leaf1.txt"), []byte("L1-mod"), 0o644)
				r2 := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "-f", manPath, "--json"), ws, ctx.Env, nil, ctx.Timeout)
				log2, _ := os.ReadFile(logP)
				if r2.ExitCode != 0 || string(log2) != "left\nleft_top\n" {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("input invalidation log=%q", string(log2))}
				}

				// 2. Modify cmd argument without touching inputs -> left + left_top run
				_ = os.Remove(logP)
				_ = os.WriteFile(manPath, []byte(writeMan(":v2")), 0o644)
				r3 := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "-f", manPath, "--json"), ws, ctx.Env, nil, ctx.Timeout)
				log3, _ := os.ReadFile(logP)
				if r3.ExitCode != 0 || string(log3) != "left\nleft_top\n" {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("recipe invalidation log=%q", string(log3))}
				}

				// 3. Delete output file -> right runs
				_ = os.Remove(logP)
				_ = os.Remove(filepath.Join(ws, "right.out"))
				r4 := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "-f", manPath, "--json"), ws, ctx.Env, nil, ctx.Timeout)
				log4, _ := os.ReadFile(logP)
				if r4.ExitCode != 0 || string(log4) != "right\n" {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("missing output invalidation log=%q", string(log4))}
				}
				return CustomRunResult{Passed: true, Duration: r1.Duration + r2.Duration + r3.Duration + r4.Duration, PeakRSSBytes: r1.PeakRSSBytes}
			},
		},
		{
			Name:     "dry_run_explain_and_keep_going",
			Category: CategoryConformance,
			Sandbox:  true,
			Timeout:  15 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				helper, err := buildMinibuildHelper(ctx)
				if err != nil {
					return CustomRunResult{Passed: false, Message: err.Error()}
				}
				ws := filepath.Join(ctx.WorkDir, "kg")
				_ = os.MkdirAll(ws, 0o755)
				logP := filepath.Join(ws, "exec.log")
				h := tomlEscPath(helper)
				l := tomlEscPath(logP)

				manifest := fmt.Sprintf(`
[targets.bad]
cmd = ["%s", "exit", "9", "%s", "bad"]
outputs = ["bad.out"]

[targets.bad_child]
deps = ["bad"]
cmd = ["%s", "log_write", "%s", "bad_child", "bc.out", "ok"]
outputs = ["bc.out"]

[targets.good]
cmd = ["%s", "log_write", "%s", "good", "good.out", "ok"]
outputs = ["good.out"]
`, h, l, h, l, h, l)
				manPath := filepath.Join(ws, "build.toml")
				_ = os.WriteFile(manPath, []byte(manifest), 0o644)

				rDry := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "-f", manPath, "--dry-run", "--explain"), ws, ctx.Env, nil, ctx.Timeout)
				if rDry.ExitCode != 0 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("dry-run failed: %d", rDry.ExitCode)}
				}
				if _, err := os.Stat(logP); !os.IsNotExist(err) {
					return CustomRunResult{Passed: false, Message: "dry-run spawned commands"}
				}

				rKG := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "-f", manPath, "--keep-going", "--json"), ws, ctx.Env, nil, ctx.Timeout)
				if rKG.ExitCode != 1 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("keep-going expected exit 1, got %d", rKG.ExitCode)}
				}
				logBytes, _ := os.ReadFile(logP)
				logStr := string(logBytes)
				if !strings.Contains(logStr, "good\n") || strings.Contains(logStr, "bad_child\n") {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("keep-going wrong execution set: %q", logStr)}
				}
				return CustomRunResult{Passed: true, Duration: rDry.Duration + rKG.Duration}
			},
		},
		{
			Name:     "cycle_rejection_before_spawn",
			Category: CategoryAdversarial,
			Sandbox:  true,
			Timeout:  10 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				helper, err := buildMinibuildHelper(ctx)
				if err != nil {
					return CustomRunResult{Passed: false, Message: err.Error()}
				}
				ws := filepath.Join(ctx.WorkDir, "cyc")
				_ = os.MkdirAll(ws, 0o755)
				logP := filepath.Join(ws, "exec.log")
				h := tomlEscPath(helper)
				l := tomlEscPath(logP)
				man := fmt.Sprintf(`
[targets.a]
deps = ["c"]
cmd = ["%s", "log_write", "%s", "a", "a.out", "x"]
[targets.b]
deps = ["a"]
cmd = ["%s", "log_write", "%s", "b", "b.out", "x"]
[targets.c]
deps = ["b"]
cmd = ["%s", "log_write", "%s", "c", "c.out", "x"]
`, h, l, h, l, h, l)
				manP := filepath.Join(ws, "build.toml")
				_ = os.WriteFile(manP, []byte(man), 0o644)
				res := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "-f", manP), ws, ctx.Env, nil, ctx.Timeout)
				if res.ExitCode != 1 || len(bytes.TrimSpace(res.Stderr)) == 0 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("expected exit 1 + stderr on cycle, got %d %q", res.ExitCode, res.Stderr)}
				}
				if _, err := os.Stat(logP); !os.IsNotExist(err) {
					return CustomRunResult{Passed: false, Message: "cycle spawned commands"}
				}
				return CustomRunResult{Passed: true, Duration: res.Duration}
			},
		},
		{
			Name:     "nonzero_child_abort_and_cli_errors",
			Category: CategoryAdversarial,
			Sandbox:  true,
			Timeout:  10 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				helper, err := buildMinibuildHelper(ctx)
				if err != nil {
					return CustomRunResult{Passed: false, Message: err.Error()}
				}
				ws := filepath.Join(ctx.WorkDir, "nz")
				_ = os.MkdirAll(ws, 0o755)
				logP := filepath.Join(ws, "exec.log")
				h := tomlEscPath(helper)
				l := tomlEscPath(logP)
				man := fmt.Sprintf(`
[targets.a]
cmd = ["%s", "log_write", "%s", "a", "a.out", "ok"]
outputs = ["a.out"]
[targets.b]
deps = ["a"]
cmd = ["%s", "exit", "42", "%s", "b"]
[targets.c]
deps = ["b"]
cmd = ["%s", "log_write", "%s", "c", "c.out", "no"]
`, h, l, h, l, h, l)
				manP := filepath.Join(ws, "build.toml")
				_ = os.WriteFile(manP, []byte(man), 0o644)
				r1 := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "-f", manP), ws, ctx.Env, nil, ctx.Timeout)
				if r1.ExitCode != 1 || len(bytes.TrimSpace(r1.Stderr)) == 0 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("expected exit 1 on failing child, got %d", r1.ExitCode)}
				}
				logB, _ := os.ReadFile(logP)
				if strings.Contains(string(logB), "c\n") {
					return CustomRunResult{Passed: false, Message: "downstream target c ran after b failed"}
				}
				r2 := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "--bad-flag"), ws, ctx.Env, nil, ctx.Timeout)
				if r2.ExitCode != 2 || len(bytes.TrimSpace(r2.Stderr)) == 0 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("expected exit 2 on bad flag, got %d", r2.ExitCode)}
				}
				return CustomRunResult{Passed: true, Duration: r1.Duration + r2.Duration}
			},
		},
		{
			Name:     "stress_dag_100_targets_incremental",
			Category: CategoryStress,
			Sandbox:  true,
			Timeout:  30 * time.Second,
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 32 << 20,
				Scaling: &ScalingSpec{
					MaxRatio:       25.0,
					SmallCustomRun: makeBuildDryDAGRun(10),
				},
			},
			CustomRun: makeBuildDryDAGRun(100),
		},
		{
			Name:     "stress_200_sequential_spawns",
			Category: CategoryStress,
			Sandbox:  true,
			Timeout:  45 * time.Second,
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 32 << 20,
			},
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				helper, err := buildMinibuildHelper(ctx)
				if err != nil {
					return CustomRunResult{Passed: false, Message: err.Error()}
				}
				ws := filepath.Join(ctx.WorkDir, "seq100")
				_ = os.MkdirAll(ws, 0o755)
				h := tomlEscPath(helper)
				var b strings.Builder
				for i := 0; i < 100; i++ {
					fmt.Fprintf(&b, "[targets.t%03d]\ncmd = [\"%s\", \"write\", \"o%03d.txt\", \"v%d\"]\noutputs = [\"o%03d.txt\"]\n\n", i, h, i, i, i)
				}
				manP := filepath.Join(ws, "build.toml")
				_ = os.WriteFile(manP, []byte(b.String()), 0o644)

				r1 := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "-f", manP, "--json"), ws, ctx.Env, nil, ctx.Timeout)
				if r1.ExitCode != 0 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("pass1 failed: %d %s", r1.ExitCode, r1.Stderr), ExitCode: r1.ExitCode}
				}
				r2 := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "-f", manP, "--json"), ws, ctx.Env, nil, ctx.Timeout)
				if r2.ExitCode != 0 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("pass2 failed: %d", r2.ExitCode)}
				}
				var m2 map[string]any
				_ = json.Unmarshal(r2.Stdout, &m2)
				if sk, _ := m2["skipped"].([]any); len(sk) != 100 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("expected 100 skipped on pass2, got %d", len(sk))}
				}
				return CustomRunResult{Passed: true, Duration: r1.Duration + r2.Duration, PeakRSSBytes: maxU64(r1.PeakRSSBytes, r2.PeakRSSBytes)}
			},
		},
	}
}

func makeBuildDryDAGRun(n int) func(CustomRunContext) CustomRunResult {
	return func(ctx CustomRunContext) CustomRunResult {
		ws := filepath.Join(ctx.WorkDir, fmt.Sprintf("dag_%d", n))
		_ = os.MkdirAll(ws, 0o755)
		_ = os.WriteFile(filepath.Join(ws, "leaf.txt"), []byte("1"), 0o644)
		var b strings.Builder
		for i := 0; i < n; i++ {
			if i == 0 {
				fmt.Fprintf(&b, "[targets.n%03d]\ncmd = [\"noop\"]\ninputs = [\"leaf.txt\"]\noutputs = [\"o0.txt\"]\n\n", i)
			} else {
				fmt.Fprintf(&b, "[targets.n%03d]\ndeps = [\"n%03d\"]\ncmd = [\"noop\"]\ninputs = [\"o%d.txt\"]\noutputs = [\"o%d.txt\"]\n\n", i, i-1, i-1, i)
			}
		}
		manP := filepath.Join(ws, "build.toml")
		_ = os.WriteFile(manP, []byte(b.String()), 0o644)
		res := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "-f", manP, "--dry-run", "--json"), ws, ctx.Env, nil, ctx.Timeout)
		if res.ExitCode != 0 {
			return CustomRunResult{Passed: false, Message: fmt.Sprintf("dry dag %d exit=%d stderr=%s", n, res.ExitCode, res.Stderr), ExitCode: res.ExitCode, Duration: res.Duration, PeakRSSBytes: res.PeakRSSBytes}
		}
		return CustomRunResult{Passed: true, ExitCode: 0, Duration: res.Duration, PeakRSSBytes: res.PeakRSSBytes}
	}
}
