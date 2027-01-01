package suites

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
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
		DesignPressures: []string{"DP-04", "DP-07", "DP-13", "DP-15"},
		Reuses:          []int{3, 12, 13, 19, 23, 31, 38, 41, 42},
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
			Name:     "stress_100_sequential_spawns",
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
				var b strings.Builder
				logPath := filepath.Join(ws, "exec.log")
				names := make([]string, 100)
				for i := range names {
					names[i] = fmt.Sprintf("t%03d", i)
					fmt.Fprintf(&b, "[targets.%s]\ncmd = [%q, \"log_write\", %q, %q, \"o%03d.txt\", \"v%d\"]\noutputs = [\"o%03d.txt\"]\n\n", names[i], helper, logPath, names[i], i, i, i)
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
				if !validBuildPlan(r1.Stdout, names, nil) || !validBuildPlan(r2.Stdout, nil, names) {
					return CustomRunResult{Message: "incorrect 100-target build or incremental plan"}
				}
				log, err := os.ReadFile(logPath)
				if err != nil || string(log) != strings.Join(names, "\n")+"\n" {
					return CustomRunResult{Message: "expected exactly 100 child executions across the two passes"}
				}
				for i := range names {
					v, err := os.ReadFile(filepath.Join(ws, fmt.Sprintf("o%03d.txt", i)))
					if err != nil || string(v) != fmt.Sprintf("v%d", i) {
						return CustomRunResult{Message: "missing or incorrect child output"}
					}
				}
				return CustomRunResult{Passed: true, Duration: r1.Duration + r2.Duration, PeakRSSBytes: maxU64(r1.PeakRSSBytes, r2.PeakRSSBytes)}
			},
		},
	}
}

func validBuildPlan(data []byte, executed, skipped []string) bool {
	var rep struct {
		Ok                        bool
		Executed, Skipped, Failed []string
	}
	return json.Unmarshal(data, &rep) == nil && rep.Ok && rep.Executed != nil && rep.Skipped != nil && rep.Failed != nil && len(rep.Failed) == 0 && slices.Equal(rep.Executed, executed) && slices.Equal(rep.Skipped, skipped)
}

func makeBuildDryDAGRun(n int) func(CustomRunContext) CustomRunResult {
	return func(ctx CustomRunContext) CustomRunResult {
		helper, err := buildMinibuildHelper(ctx)
		if err != nil {
			return CustomRunResult{Message: err.Error()}
		}
		ws, err := os.MkdirTemp(ctx.WorkDir, "dag-")
		if err != nil {
			return CustomRunResult{Message: err.Error()}
		}
		leaf := filepath.Join(ws, "leaf.txt")
		if err := os.WriteFile(leaf, []byte("initial"), 0644); err != nil {
			return CustomRunResult{Message: err.Error()}
		}
		log := filepath.Join(ws, "executions")
		var b strings.Builder
		var names, dirty, other []string
		// Two interleaved chains. Changing one source invalidates exactly half
		// the graph, distinguishing true propagation from rebuilding everything.
		for i := 0; i < n; i++ {
			name := fmt.Sprintf("n%03d", i)
			names = append(names, name)
			fmt.Fprintf(&b, "[targets.%s]\ncmd = [%q,\"log_write\",%q,%q,%q,%q]\noutputs=[%q]\n", name, helper, log, name, name+".out", name, name+".out")
			if i >= 2 {
				fmt.Fprintf(&b, "deps=[\"n%03d\"]\n", i-2)
			} else if i == 0 {
				b.WriteString("inputs=[\"leaf.txt\"]\n")
			}
			if i%2 == 0 {
				dirty = append(dirty, name)
			} else {
				other = append(other, name)
			}
		}
		man := filepath.Join(ws, "build.toml")
		if err := os.WriteFile(man, []byte(b.String()), 0644); err != nil {
			return CustomRunResult{Message: err.Error()}
		}
		run := func(dry bool) SubprocessOutcome {
			argv := append(append([]string(nil), ctx.BaseCmd...), "-f", man, "--json")
			if dry {
				argv = append(argv, "--dry-run")
			}
			return ctx.RunProcess(argv, ws, ctx.Env, nil, ctx.Timeout)
		}
		cold := run(true)
		if cold.ExitCode != 0 || !validBuildPlan(cold.Stdout, names, nil) {
			return CustomRunResult{Message: "wrong cold dry-run plan"}
		}
		if _, err = os.Stat(log); !os.IsNotExist(err) {
			return CustomRunResult{Message: "dry-run spawned children"}
		}
		if _, err = os.Stat(filepath.Join(ws, ".minibuild-cache.json")); !os.IsNotExist(err) {
			return CustomRunResult{Message: "dry-run wrote cache"}
		}
		prime := run(false)
		if prime.ExitCode != 0 || !validBuildPlan(prime.Stdout, names, nil) {
			return CustomRunResult{Message: "could not prime incremental cache"}
		}
		if err := os.WriteFile(leaf, []byte("changed"), 0644); err != nil {
			return CustomRunResult{Message: err.Error()}
		}
		hot := run(true)
		if hot.ExitCode != 0 || !validBuildPlan(hot.Stdout, dirty, other) {
			return CustomRunResult{Message: "wrong one-leaf invalidation set/order"}
		}
		raw, err := os.ReadFile(log)
		if err != nil || string(raw) != strings.Join(names, "\n")+"\n" {
			return CustomRunResult{Message: "unexpected subprocesses during dry-run"}
		}
		// Cache priming creates the fixture and is not part of timed dry-run scaling.
		return CustomRunResult{Passed: true, InvocationCount: 2, Duration: cold.Duration + hot.Duration, PeakRSSBytes: maxU64(cold.PeakRSSBytes, hot.PeakRSSBytes)}
	}
}
