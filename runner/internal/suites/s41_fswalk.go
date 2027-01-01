package suites

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

func suite41Fswalk() ChallengeSuite {
	return ChallengeSuite{
		ID:              41,
		Slug:            "fswalk",
		Title:           "Clean-Room Directory Walker, Scoped .gitignore & Symlink-Loop Guard",
		Stage:           5,
		HostTier:        "L1",
		HarnessMode:     "fs-sandbox",
		DesignPressures: []string{"DP-07", "DP-13"},
		Reuses:          []int{6, 7, 12, 31, 32},
		Cases:           buildCases41Fswalk,
	}
}

func buildCases41Fswalk() []TestCase {
	return []TestCase{
		{
			Name:     "basic_walk_sort_and_filters",
			Category: CategorySmoke,
			Sandbox:  true,
			Timeout:  10 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				root := filepath.Join(ctx.WorkDir, "tree")
				_ = os.MkdirAll(filepath.Join(root, "b_dir"), 0o755)
				_ = os.MkdirAll(filepath.Join(root, "a_dir", "sub"), 0o755)
				_ = os.WriteFile(filepath.Join(root, "z.txt"), []byte("hello world"), 0o644)
				_ = os.WriteFile(filepath.Join(root, ".secret"), []byte("hidden NEEDLE"), 0o644)
				_ = os.WriteFile(filepath.Join(root, "a_dir", "one.go"), []byte("package main\n// NEEDLE\n"), 0o644)
				_ = os.WriteFile(filepath.Join(root, "a_dir", "sub", "deep.go"), []byte("package sub\n"), 0o644)
				_ = os.WriteFile(filepath.Join(root, "b_dir", "two.md"), []byte("markdown NEEDLE"), 0o644)

				// 1. Default walk (no hidden, sorted UTF-8 ASC)
				argv1 := append(append([]string(nil), ctx.BaseCmd...), ".")
				res1 := ctx.RunProcess(argv1, root, ctx.Env, nil, ctx.Timeout)
				want1 := "a_dir\na_dir/one.go\na_dir/sub\na_dir/sub/deep.go\nb_dir\nb_dir/two.md\nz.txt\n"
				if res1.ExitCode != 0 || string(res1.Stdout) != want1 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("default walk mismatch: code=%d got=%q want=%q stderr=%s", res1.ExitCode, res1.Stdout, want1, res1.Stderr), ExitCode: res1.ExitCode, Duration: res1.Duration, PeakRSSBytes: res1.PeakRSSBytes}
				}

				// 2. --type f --ext go --hidden --grep NEEDLE
				argv2 := append(append([]string(nil), ctx.BaseCmd...), "--type", "f", "--ext", "go", "--hidden", "--grep", "NEEDLE", ".")
				res2 := ctx.RunProcess(argv2, root, ctx.Env, nil, ctx.Timeout)
				want2 := "a_dir/one.go\n"
				if res2.ExitCode != 0 || string(res2.Stdout) != want2 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("filtered walk mismatch: code=%d got=%q want=%q", res2.ExitCode, res2.Stdout, want2), ExitCode: res2.ExitCode, Duration: res2.Duration, PeakRSSBytes: res2.PeakRSSBytes}
				}

				// 3. --max-depth 1 --type d
				argv3 := append(append([]string(nil), ctx.BaseCmd...), "--max-depth", "1", "--type", "d", ".")
				res3 := ctx.RunProcess(argv3, root, ctx.Env, nil, ctx.Timeout)
				want3 := "a_dir\nb_dir\n"
				if res3.ExitCode != 0 || string(res3.Stdout) != want3 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("max-depth mismatch: code=%d got=%q want=%q", res3.ExitCode, res3.Stdout, want3), ExitCode: res3.ExitCode, Duration: res3.Duration, PeakRSSBytes: res3.PeakRSSBytes}
				}

				return CustomRunResult{Passed: true, ExitCode: 0, Duration: res1.Duration + res2.Duration + res3.Duration, PeakRSSBytes: maxU64(res1.PeakRSSBytes, maxU64(res2.PeakRSSBytes, res3.PeakRSSBytes))}
			},
		},
		{
			Name:     "nested_gitignore_negation_and_scope",
			Category: CategoryConformance,
			Sandbox:  true,
			Timeout:  10 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				root := filepath.Join(ctx.WorkDir, "ig")
				_ = os.MkdirAll(filepath.Join(root, "build"), 0o755)
				_ = os.MkdirAll(filepath.Join(root, "sub", "build"), 0o755)
				_ = os.WriteFile(filepath.Join(root, ".gitignore"), []byte("*.log\n!keep.log\nbuild/\n"), 0o644)
				_ = os.WriteFile(filepath.Join(root, "app.log"), []byte("x"), 0o644)
				_ = os.WriteFile(filepath.Join(root, "keep.log"), []byte("x"), 0o644)
				_ = os.WriteFile(filepath.Join(root, "build", "out.o"), []byte("x"), 0o644)
				_ = os.WriteFile(filepath.Join(root, "sub", ".gitignore"), []byte("!app.log\n"), 0o644)
				_ = os.WriteFile(filepath.Join(root, "sub", "app.log"), []byte("x"), 0o644)
				_ = os.WriteFile(filepath.Join(root, "sub", "main.go"), []byte("x"), 0o644)

				argv1 := append(append([]string(nil), ctx.BaseCmd...), ".")
				res1 := ctx.RunProcess(argv1, root, ctx.Env, nil, ctx.Timeout)
				want1 := "keep.log\nsub\nsub/app.log\nsub/main.go\n"
				if res1.ExitCode != 0 || string(res1.Stdout) != want1 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("gitignore mismatch: code=%d got=%q want=%q", res1.ExitCode, res1.Stdout, want1), ExitCode: res1.ExitCode}
				}

				argv2 := append(append([]string(nil), ctx.BaseCmd...), "--no-ignore", "--type", "f", ".")
				res2 := ctx.RunProcess(argv2, root, ctx.Env, nil, ctx.Timeout)
				if res2.ExitCode != 0 || !strings.Contains(string(res2.Stdout), "build/out.o\n") || !strings.Contains(string(res2.Stdout), "app.log\n") {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("--no-ignore mismatch: got=%q", res2.Stdout), ExitCode: res2.ExitCode}
				}
				return CustomRunResult{Passed: true, Duration: res1.Duration + res2.Duration, PeakRSSBytes: maxU64(res1.PeakRSSBytes, res2.PeakRSSBytes)}
			},
		},
		{
			Name:     "symlinks_dangling_and_follow",
			Category: CategoryConformance,
			Sandbox:  true,
			Timeout:  10 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				root := filepath.Join(ctx.WorkDir, "sym")
				_ = os.MkdirAll(filepath.Join(root, "real"), 0o755)
				_ = os.WriteFile(filepath.Join(root, "real", "inside.txt"), []byte("ok"), 0o644)
				err1 := os.Symlink("real", filepath.Join(root, "link_dir"))
				err2 := os.Symlink("missing_target", filepath.Join(root, "dangling"))
				hasSymlinks := err1 == nil && err2 == nil

				argvNoL := append(append([]string(nil), ctx.BaseCmd...), ".")
				r1 := ctx.RunProcess(argvNoL, root, ctx.Env, nil, ctx.Timeout)
				want1 := "real\nreal/inside.txt\n"
				if hasSymlinks {
					want1 = "dangling\nlink_dir\nreal\nreal/inside.txt\n"
				}
				if r1.ExitCode != 0 || string(r1.Stdout) != want1 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("no -L mismatch: code=%d got=%q want=%q", r1.ExitCode, r1.Stdout, want1), ExitCode: r1.ExitCode}
				}

				argvL := append(append([]string(nil), ctx.BaseCmd...), "-L", ".")
				r2 := ctx.RunProcess(argvL, root, ctx.Env, nil, ctx.Timeout)
				want2 := "real\nreal/inside.txt\n"
				if hasSymlinks {
					want2 = "dangling\nlink_dir\nlink_dir/inside.txt\nreal\nreal/inside.txt\n"
				}
				if r2.ExitCode != 0 || string(r2.Stdout) != want2 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("-L mismatch: code=%d got=%q want=%q", r2.ExitCode, r2.Stdout, want2), ExitCode: r2.ExitCode}
				}
				return CustomRunResult{Passed: true, Duration: r1.Duration + r2.Duration, PeakRSSBytes: maxU64(r1.PeakRSSBytes, r2.PeakRSSBytes)}
			},
		},
		{
			Name:     "symlink_self_and_mutual_loops",
			Category: CategoryAdversarial,
			Sandbox:  true,
			Timeout:  10 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				root := filepath.Join(ctx.WorkDir, "loops")
				_ = os.MkdirAll(filepath.Join(root, "a"), 0o755)
				_ = os.MkdirAll(filepath.Join(root, "c"), 0o755)
				_ = os.MkdirAll(filepath.Join(root, "healthy"), 0o755)
				_ = os.WriteFile(filepath.Join(root, "healthy", "ok.txt"), []byte("1"), 0o644)
				e1 := os.Symlink(".", filepath.Join(root, "a", "self"))
				e2 := os.Symlink(filepath.Join("..", "c"), filepath.Join(root, "a", "to_c"))
				e3 := os.Symlink(filepath.Join("..", "a"), filepath.Join(root, "c", "to_a"))

				// Only require a permission-denied result on hosts where this directory
				// is actually unreadable (root and Windows ACLs need not honor 000).
				blocked := filepath.Join(root, "restricted")
				unreadable := false
				if err := os.Mkdir(blocked, 0755); err != nil {
					return CustomRunResult{Message: err.Error()}
				}
				if err := os.Chmod(blocked, 0); err == nil {
					defer os.Chmod(blocked, 0755)
					_, err = os.ReadDir(blocked)
					unreadable = os.IsPermission(err)
				}
				argv := append(append([]string(nil), ctx.BaseCmd...), "-L", ".")
				res := ctx.RunProcess(argv, root, ctx.Env, nil, ctx.Timeout)
				if unreadable || e1 == nil && e2 == nil && e3 == nil {
					if res.TimedOut || res.ExitCode != 1 || len(bytes.TrimSpace(res.Stderr)) == 0 {
						return CustomRunResult{Passed: false, Message: fmt.Sprintf("expected exit 1 + warning stderr, got code=%d timedOut=%v stderr=%q", res.ExitCode, res.TimedOut, res.Stderr), ExitCode: res.ExitCode}
					}
				} else if res.TimedOut {
					return CustomRunResult{Passed: false, Message: "walk timed out"}
				}
				if !strings.Contains(string(res.Stdout), "healthy/ok.txt\n") {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("healthy sibling missing from stdout: %q", res.Stdout), ExitCode: res.ExitCode}
				}
				return CustomRunResult{Passed: true, ExitCode: res.ExitCode, Duration: res.Duration, PeakRSSBytes: res.PeakRSSBytes}
			},
		},
		{
			Name:     "cli_errors_and_missing_root",
			Category: CategoryAdversarial,
			Sandbox:  true,
			Timeout:  10 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				r1 := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), filepath.Join(ctx.WorkDir, "does_not_exist")), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
				if r1.ExitCode != 1 || len(bytes.TrimSpace(r1.Stderr)) == 0 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("missing root expected exit 1, got %d stderr=%q", r1.ExitCode, r1.Stderr)}
				}
				badCases := [][]string{
					{"--type", "z", ctx.WorkDir},
					{"--max-depth", "-2", ctx.WorkDir},
					{"--grep", "[unclosed", ctx.WorkDir},
					{"--no-such-flag", ctx.WorkDir},
				}
				for _, bc := range badCases {
					r := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), bc...), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
					if r.ExitCode != 2 || len(bytes.TrimSpace(r.Stderr)) == 0 {
						return CustomRunResult{Passed: false, Message: fmt.Sprintf("bad CLI %v expected exit 2, got %d stderr=%q", bc, r.ExitCode, r.Stderr)}
					}
				}
				return CustomRunResult{Passed: true, Duration: r1.Duration}
			},
		},
		{
			Name:     "stress_deep_200_levels_low_fd",
			Category: CategoryStress,
			Sandbox:  true,
			Timeout:  20 * time.Second,
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 32 << 20,
			},
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				root := filepath.Join(ctx.WorkDir, "deep200")
				cur := root
				var wantLines strings.Builder
				var fanout []string
				var prefix string
				for i := 0; i < 200; i++ {
					seg := fmt.Sprintf("d%03d", i)
					cur = filepath.Join(cur, seg)
					if prefix == "" {
						prefix = seg
					} else {
						prefix += "/" + seg
					}
					wantLines.WriteString(prefix)
					wantLines.WriteByte('\n')
					if i%10 == 0 {
						if err := os.MkdirAll(cur, 0755); err != nil {
							return CustomRunResult{Message: err.Error()}
						}
						if err := os.WriteFile(filepath.Join(cur, "z.txt"), []byte("fanout"), 0644); err != nil {
							return CustomRunResult{Message: err.Error()}
						}
						fanout = append(fanout, prefix+"/z.txt\n")
					}
				}
				_ = os.MkdirAll(cur, 0o755)
				_ = os.WriteFile(filepath.Join(cur, "leaf.txt"), []byte("leaf"), 0o644)
				wantLines.WriteString(prefix)
				wantLines.WriteString("/leaf.txt\n")
				for i := len(fanout) - 1; i >= 0; i-- {
					wantLines.WriteString(fanout[i])
				}

				var res SubprocessOutcome
				if runtime.GOOS != "windows" {
					cmd0 := ctx.BaseCmd[0]
					if !filepath.IsAbs(cmd0) && strings.ContainsAny(cmd0, "/\\") && ctx.CommandBaseDir != "" {
						cmd0 = filepath.Join(ctx.CommandBaseDir, cmd0)
					}
					shArgs := []string{"/bin/sh", "-c", `ulimit -n 64 && exec "$@"`, "_", cmd0}
					shArgs = append(shArgs, ctx.BaseCmd[1:]...)
					shArgs = append(shArgs, ".")
					res = ctx.RunProcess(shArgs, root, ctx.Env, nil, ctx.Timeout)
				} else {
					argv := append(append([]string(nil), ctx.BaseCmd...), ".")
					res = ctx.RunProcess(argv, root, ctx.Env, nil, ctx.Timeout)
				}
				if res.ExitCode != 0 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("deep200 exit=%d stderr=%s", res.ExitCode, res.Stderr), ExitCode: res.ExitCode, Duration: res.Duration, PeakRSSBytes: res.PeakRSSBytes}
				}
				if string(res.Stdout) != wantLines.String() {
					return CustomRunResult{Passed: false, Message: "deep200 exact path list mismatch", ExitCode: res.ExitCode, Duration: res.Duration, PeakRSSBytes: res.PeakRSSBytes}
				}
				return CustomRunResult{Passed: true, ExitCode: 0, Duration: res.Duration, PeakRSSBytes: res.PeakRSSBytes}
			},
		},
		{
			Name:     "stress_scaling_10k_entries",
			Category: CategoryStress,
			Sandbox:  true,
			Timeout:  30 * time.Second,
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 32 << 20,
				Scaling: &ScalingSpec{
					MaxRatio:       25.0,
					SmallCustomRun: makeWalkScalingRun(1000),
				},
			},
			CustomRun: makeWalkScalingRun(10000),
		},
	}
}

func makeWalkScalingRun(numFiles int) func(CustomRunContext) CustomRunResult {
	return func(ctx CustomRunContext) CustomRunResult {
		root := filepath.Join(ctx.WorkDir, fmt.Sprintf("scale_%d", numFiles))
		_ = os.RemoveAll(root)
		_ = os.MkdirAll(root, 0o755)
		_ = os.WriteFile(filepath.Join(root, ".gitignore"), []byte("*.skip\n"), 0o644)

		dirs := 20
		for d := 0; d < dirs; d++ {
			_ = os.MkdirAll(filepath.Join(root, fmt.Sprintf("dir_%02d", d)), 0o755)
		}
		var expected strings.Builder
		perDir := numFiles / dirs
		for d := 0; d < dirs; d++ {
			dp := filepath.Join(root, fmt.Sprintf("dir_%02d", d))
			if err := os.WriteFile(filepath.Join(dp, ".gitignore"), []byte("*.local\n!keep.local\n"), 0644); err != nil {
				return CustomRunResult{Message: err.Error()}
			}
			for _, x := range []string{"hidden.skip", "hidden.local", "keep.local"} {
				if err := os.WriteFile(filepath.Join(dp, x), []byte(x), 0644); err != nil {
					return CustomRunResult{Message: err.Error()}
				}
			}
			for f := 0; f < perDir-1; f++ {
				fmt.Fprintf(&expected, "dir_%02d/f_%04d.txt\n", d, f)
				_ = os.WriteFile(filepath.Join(dp, fmt.Sprintf("f_%04d.txt", f)), []byte("x"), 0o644)
			}
			fmt.Fprintf(&expected, "dir_%02d/keep.local\n", d)
		}

		argv := append(append([]string(nil), ctx.BaseCmd...), "--type", "f", ".")
		res := ctx.RunProcess(argv, root, ctx.Env, nil, ctx.Timeout)
		if res.ExitCode != 0 {
			return CustomRunResult{Passed: false, Message: fmt.Sprintf("walk scale %d exit=%d stderr=%s", numFiles, res.ExitCode, res.Stderr), ExitCode: res.ExitCode, Duration: res.Duration, PeakRSSBytes: res.PeakRSSBytes}
		}
		if sha256.Sum256(res.Stdout) != sha256.Sum256([]byte(expected.String())) {
			return CustomRunResult{Message: "wrong ordered path list under nested ignore rules"}
		}
		return CustomRunResult{Passed: true, ExitCode: 0, Duration: res.Duration, PeakRSSBytes: res.PeakRSSBytes}
	}
}

func maxU64(a, b uint64) uint64 {
	if a > b {
		return a
	}
	return b
}
