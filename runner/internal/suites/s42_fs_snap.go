package suites

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"time"
)

func suite42FsSnap() ChallengeSuite {
	return ChallengeSuite{
		ID:              42,
		Slug:            "fs-snap",
		Title:           "Content-Addressed Filesystem Snapshotter & Merkle Tree Diff",
		Stage:           5,
		HostTier:        "L1",
		HarnessMode:     "fs-sandbox",
		DesignPressures: []string{"DP-06", "DP-11"},
		Reuses:          []int{5, 11, 12, 23, 41},
		Cases:           buildCases42FsSnap,
	}
}

func buildCases42FsSnap() []TestCase {
	return []TestCase{
		{
			Name:     "create_and_verify_roundtrip",
			Category: CategorySmoke,
			Sandbox:  true,
			Timeout:  10 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				src := filepath.Join(ctx.WorkDir, "src")
				_ = os.MkdirAll(filepath.Join(src, "empty_dir"), 0o755)
				_ = os.MkdirAll(filepath.Join(src, "sub"), 0o755)
				_ = os.WriteFile(filepath.Join(src, "a.txt"), []byte("alpha"), 0o644)
				_ = os.WriteFile(filepath.Join(src, "sub", "b.txt"), []byte("beta"), 0o644)
				_ = os.Symlink("../a.txt", filepath.Join(src, "sub", "link_a"))

				snapPath := filepath.Join(ctx.WorkDir, "snap.json")
				r1 := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "create", "--dir", src, "--out", snapPath), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
				if r1.ExitCode != 0 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("create exit=%d stderr=%s", r1.ExitCode, r1.Stderr), ExitCode: r1.ExitCode}
				}
				rawSnap, err := os.ReadFile(snapPath)
				if err != nil {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("missing snap file: %v", err)}
				}
				var m map[string]any
				if err := json.Unmarshal(rawSnap, &m); err != nil {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("bad snap json: %v", err)}
				}
				root, _ := m["merkle_root"].(string)
				wantRoot, err := fixtureTreeRoot(src)
				if err != nil || root != wantRoot || string(r1.Stdout) != wantRoot+"\n" {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("invalid merkle_root: file=%q stdout=%q", root, r1.Stdout)}
				}

				second := filepath.Join(ctx.WorkDir, "snap2.json")
				again := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "create", "--dir", src, "--out", second), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
				againJSON, err := os.ReadFile(second)
				if again.ExitCode != 0 || err != nil || !bytes.Equal(againJSON, rawSnap) || string(again.Stdout) != wantRoot+"\n" {
					return CustomRunResult{Message: "identical tree produced different manifest or root"}
				}
				r2 := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "verify", "--dir", src, "--snap", snapPath), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
				if r2.ExitCode != 0 || !sameSnapshotJSON(r2.Stdout, map[string]any{"ok": true, "expected_root": wantRoot, "actual_root": wantRoot, "mismatches": []any{}}) {
					return CustomRunResult{Message: "invalid snapshot verification report"}
				}
				return CustomRunResult{Passed: true, Duration: r1.Duration + again.Duration + r2.Duration, PeakRSSBytes: maxU64(r1.PeakRSSBytes, maxU64(again.PeakRSSBytes, r2.PeakRSSBytes))}
			},
		},
		{
			Name:     "diff_add_del_mod_mode_and_rename_pairing",
			Category: CategoryConformance,
			Sandbox:  true,
			Timeout:  10 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				dir := filepath.Join(ctx.WorkDir, "diffdir")
				_ = os.MkdirAll(dir, 0o755)
				_ = os.WriteFile(filepath.Join(dir, "keep.txt"), []byte("same"), 0o644)
				_ = os.WriteFile(filepath.Join(dir, "mod.txt"), []byte("before"), 0o644)
				_ = os.WriteFile(filepath.Join(dir, "del.txt"), []byte("gone"), 0o644)
				for _, sub := range []string{"src", "dst"} {
					if err := os.Mkdir(filepath.Join(dir, sub), 0755); err != nil {
						return CustomRunResult{Message: err.Error()}
					}
					if err := os.WriteFile(filepath.Join(dir, sub, "anchor"), []byte(sub), 0644); err != nil {
						return CustomRunResult{Message: err.Error()}
					}
				}
				for _, nm := range []string{"y.bin", "z.bin"} {
					if err := os.WriteFile(filepath.Join(dir, "src", nm), []byte("same-content"), 0644); err != nil {
						return CustomRunResult{Message: err.Error()}
					}
				}
				oldRoot, err := fixtureTreeRoot(dir)
				if err != nil {
					return CustomRunResult{Message: err.Error()}
				}
				s1 := filepath.Join(ctx.WorkDir, "s1.json")
				s2 := filepath.Join(ctx.WorkDir, "s2.json")
				r1 := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "create", "--dir", dir, "--out", s1), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
				if r1.ExitCode != 0 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("s1 failed: %s", r1.Stderr)}
				}

				_ = os.WriteFile(filepath.Join(dir, "mod.txt"), []byte("after"), 0o644)
				_ = os.Remove(filepath.Join(dir, "del.txt"))
				// File identities cannot decide how to pair identical contents. Pair by
				// lexical path as required, not the order of the physical renames.
				if err := os.Rename(filepath.Join(dir, "src", "z.bin"), filepath.Join(dir, "dst", "a.bin")); err != nil {
					return CustomRunResult{Message: err.Error()}
				}
				if err := os.Rename(filepath.Join(dir, "src", "y.bin"), filepath.Join(dir, "dst", "b.bin")); err != nil {
					return CustomRunResult{Message: err.Error()}
				}
				modeChanged := []any{}
				if runtime.GOOS != "windows" {
					if err := os.Chmod(filepath.Join(dir, "keep.txt"), 0755); err != nil {
						return CustomRunResult{Message: err.Error()}
					}
					modeChanged = append(modeChanged, "keep.txt")
				}
				_ = os.WriteFile(filepath.Join(dir, "added.txt"), []byte("new"), 0o644)

				r2 := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "create", "--dir", dir, "--out", s2), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
				if r2.ExitCode != 0 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("s2 failed: %s", r2.Stderr)}
				}

				rd := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "diff", "--old", s1, "--new", s2), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
				if rd.ExitCode != 0 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("diff failed: code=%d err=%s", rd.ExitCode, rd.Stderr)}
				}
				newRoot, err := fixtureTreeRoot(dir)
				if err != nil {
					return CustomRunResult{Message: err.Error()}
				}
				digest := fmt.Sprintf("%x", sha256.Sum256([]byte("same-content")))
				ren := []any{map[string]any{"from": "src/y.bin", "to": "dst/a.bin", "sha256": digest}, map[string]any{"from": "src/z.bin", "to": "dst/b.bin", "sha256": digest}}
				if !sameSnapshotJSON(rd.Stdout, map[string]any{"old_root": oldRoot, "new_root": newRoot, "added": []any{"added.txt"}, "deleted": []any{"del.txt"}, "modified": []any{"mod.txt"}, "mode_changed": modeChanged, "renamed": ren}) {
					return CustomRunResult{Message: "incorrect diff classifications or duplicate-content pairing"}
				}
				return CustomRunResult{Passed: true, Duration: r1.Duration + r2.Duration + rd.Duration, PeakRSSBytes: maxU64(r1.PeakRSSBytes, rd.PeakRSSBytes)}
			},
		},
		{
			Name:     "verify_tamper_and_unexpected_detection",
			Category: CategoryAdversarial,
			Sandbox:  true,
			Timeout:  10 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				dir := filepath.Join(ctx.WorkDir, "tamp")
				_ = os.MkdirAll(dir, 0o755)
				_ = os.WriteFile(filepath.Join(dir, "f1.bin"), []byte("123456"), 0o644)
				_ = os.WriteFile(filepath.Join(dir, "f2.bin"), []byte("abcdef"), 0o644)
				oldRoot, err := fixtureTreeRoot(dir)
				if err != nil {
					return CustomRunResult{Message: err.Error()}
				}
				man := filepath.Join(ctx.WorkDir, "tamp.json")
				r1 := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "create", "--dir", dir, "--out", man), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
				if r1.ExitCode != 0 {
					return CustomRunResult{Passed: false, Message: "create failed"}
				}

				_ = os.WriteFile(filepath.Join(dir, "f1.bin"), []byte("123457"), 0o644)
				_ = os.Remove(filepath.Join(dir, "f2.bin"))
				_ = os.WriteFile(filepath.Join(dir, "extra.bin"), []byte("x"), 0o644)

				rv := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "verify", "--dir", dir, "--snap", man), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
				if rv.ExitCode != 1 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("expected verify exit 1, got %d out=%s", rv.ExitCode, rv.Stdout)}
				}
				now, err := fixtureTreeRoot(dir)
				if err != nil {
					return CustomRunResult{Message: err.Error()}
				}
				mismatches := []any{map[string]any{"path": "extra.bin", "reason": "unexpected"}, map[string]any{"path": "f1.bin", "reason": "corrupted"}, map[string]any{"path": "f2.bin", "reason": "missing"}}
				if len(bytes.TrimSpace(rv.Stderr)) == 0 || !sameSnapshotJSON(rv.Stdout, map[string]any{"ok": false, "expected_root": oldRoot, "actual_root": now, "mismatches": mismatches}) {
					return CustomRunResult{Message: "incorrect mismatch roots, reasons, ordering or diagnostics"}
				}
				return CustomRunResult{Passed: true, Duration: rv.Duration, PeakRSSBytes: rv.PeakRSSBytes}
			},
		},
		{
			Name:     "base_fastpath_vs_verify_hashes",
			Category: CategoryConformance,
			Sandbox:  true,
			Timeout:  10 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				dir := filepath.Join(ctx.WorkDir, "fp_dir")
				_ = os.MkdirAll(dir, 0o755)
				fpath := filepath.Join(dir, "same_stat.bin")
				_ = os.WriteFile(fpath, []byte("AAAAAA"), 0o644)
				fixedTime := time.Unix(1700000000, 0)
				_ = os.Chtimes(fpath, fixedTime, fixedTime)

				baseSnap := filepath.Join(ctx.WorkDir, "base.json")
				r1 := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "create", "--dir", dir, "--out", baseSnap), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
				if r1.ExitCode != 0 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("base create failed: %s", r1.Stderr)}
				}
				baseRoot, err := fixtureTreeRoot(dir)
				if err != nil || string(r1.Stdout) != baseRoot+"\n" {
					return CustomRunResult{Message: "base root mismatch"}
				}

				// Tamper file content with identical byte length & restore identical mtime
				_ = os.WriteFile(fpath, []byte("BBBBBB"), 0o644)
				_ = os.Chtimes(fpath, fixedTime, fixedTime)

				fastSnap := filepath.Join(ctx.WorkDir, "fast.json")
				r2 := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "create", "--dir", dir, "--base", baseSnap, "--out", fastSnap), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
				if r2.ExitCode != 0 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("fast create failed: %s", r2.Stderr)}
				}
				if strings.TrimSpace(string(r2.Stdout)) != baseRoot {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("expected --base fast-path to reuse base hash, got %q != %q", r2.Stdout, baseRoot)}
				}

				fullSnap := filepath.Join(ctx.WorkDir, "full.json")
				r3 := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "create", "--dir", dir, "--base", baseSnap, "--verify-hashes", "--out", fullSnap), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
				if r3.ExitCode != 0 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("verify-hashes create failed: %s", r3.Stderr)}
				}
				changedRoot, err := fixtureTreeRoot(dir)
				if err != nil || changedRoot == baseRoot || string(r3.Stdout) != changedRoot+"\n" {
					return CustomRunResult{Passed: false, Message: "--verify-hashes failed to detect same-size same-mtime tamper"}
				}
				return CustomRunResult{Passed: true, Duration: r1.Duration + r2.Duration + r3.Duration, PeakRSSBytes: maxU64(r1.PeakRSSBytes, r3.PeakRSSBytes)}
			},
		},
		{
			Name:     "atomic_save_and_cli_errors",
			Category: CategoryAdversarial,
			Sandbox:  true,
			Timeout:  10 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				rBad := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "unknowncmd"), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
				if rBad.ExitCode != 2 || len(bytes.TrimSpace(rBad.Stderr)) == 0 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("expected exit 2 on unknown cmd, got %d", rBad.ExitCode)}
				}
				badMan := filepath.Join(ctx.WorkDir, "bad.json")
				_ = os.WriteFile(badMan, []byte("{corrupt"), 0o644)
				rCor := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "verify", "--dir", ctx.WorkDir, "--snap", badMan), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
				if rCor.ExitCode != 1 || len(bytes.TrimSpace(rCor.Stderr)) == 0 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("expected exit 1 on corrupt manifest, got %d", rCor.ExitCode)}
				}
				for _, v := range []struct {
					code int
					args []string
				}{{2, []string{"diff", "--old", badMan}}, {2, []string{"create", "--out", filepath.Join(ctx.WorkDir, "s.json")}}, {1, []string{"create", "--dir", filepath.Join(ctx.WorkDir, "missing-dir"), "--out", filepath.Join(ctx.WorkDir, "s.json")}}} {
					r := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), v.args...), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
					if r.ExitCode != v.code || len(bytes.TrimSpace(r.Stderr)) == 0 {
						return CustomRunResult{Message: "incorrect missing-flag or missing-directory exit"}
					}
				}
				return CustomRunResult{Passed: true, Duration: rBad.Duration + rCor.Duration}
			},
		},
		{
			Name: "stress_streaming_32mb_tree", Category: CategoryStress, Sandbox: true, Timeout: 25 * time.Second,
			Stress: &StressSpec{MaxWorkingRSSBytes: 24 << 20}, CustomRun: makeSnapshotFixtureRun(200, true),
		}, {
			Name: "stress_scaling_5k_files", Category: CategoryStress, Sandbox: true, Timeout: 30 * time.Second,
			Stress:    &StressSpec{MaxWorkingRSSBytes: 40 << 20, Scaling: &ScalingSpec{MaxRatio: 25, SmallCustomRun: makeSnapshotFixtureRun(500, false)}},
			CustomRun: makeSnapshotFixtureRun(5000, false),
		},
	}
}

func makeSnapshotFixtureRun(n int, streaming bool) func(CustomRunContext) CustomRunResult {
	return func(ctx CustomRunContext) CustomRunResult {
		dir, err := os.MkdirTemp(ctx.WorkDir, "snap-")
		if err != nil {
			return CustomRunResult{Message: err.Error()}
		}
		write := func(rel string, b []byte) error {
			path := filepath.Join(dir, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
				return err
			}
			return os.WriteFile(path, b, 0644)
		}
		name := func(i int) string { return fmt.Sprintf("nested/d%02d/f%05d.bin", i%20, i) }
		for i := 0; i < n; i++ {
			if err := write(name(i), []byte(fmt.Sprintf("file %d\n", i))); err != nil {
				return CustomRunResult{Message: err.Error()}
			}
		}
		if streaming {
			f, err := os.Create(filepath.Join(dir, "big"))
			if err != nil {
				return CustomRunResult{Message: err.Error()}
			}
			block := deterministicBenchBytes(64 << 10)
			for i := 0; i < 512; i++ {
				if _, err = f.Write(block); err != nil {
					f.Close()
					return CustomRunResult{Message: err.Error()}
				}
			}
			if err = f.Close(); err != nil {
				return CustomRunResult{Message: err.Error()}
			}
		}
		var metrics CustomRunResult
		run := func(args ...string) ([]byte, error) {
			r := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), args...), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
			metrics.InvocationCount++
			metrics.Duration += r.Duration
			metrics.PeakRSSBytes = maxU64(metrics.PeakRSSBytes, r.PeakRSSBytes)
			if r.ExitCode != 0 {
				return nil, fmt.Errorf("%s exited %d: %s", args[0], r.ExitCode, r.Stderr)
			}
			return r.Stdout, nil
		}
		create := func(man string) (string, error) {
			want, err := fixtureTreeRoot(dir)
			if err != nil {
				return "", err
			}
			out, err := run("create", "--dir", dir, "--out", man)
			if err != nil {
				return "", err
			}
			if string(out) != want+"\n" {
				return "", fmt.Errorf("create root %q, want %s", out, want)
			}
			expectedEntries := n
			if streaming {
				expectedEntries++
			}
			b, err := os.ReadFile(man)
			if err != nil {
				return "", err
			}
			var snap struct {
				Root    string `json:"merkle_root"`
				Version int
				Entries []struct{ Path string }
			}
			if json.Unmarshal(b, &snap) != nil || snap.Version != 1 || snap.Root != want || len(snap.Entries) != expectedEntries {
				return "", fmt.Errorf("wrong manifest version, entries or root")
			}
			return want, nil
		}
		old := filepath.Join(ctx.WorkDir, fmt.Sprintf("old-%d.json", n))
		oldRoot, err := create(old)
		if err != nil {
			return CustomRunResult{Message: err.Error()}
		}
		if streaming {
			out, err := run("verify", "--dir", dir, "--snap", old)
			if err != nil {
				return CustomRunResult{Message: err.Error()}
			}
			var v struct {
				Ok         bool
				Expected   string `json:"expected_root"`
				Actual     string `json:"actual_root"`
				Mismatches []json.RawMessage
			}
			if json.Unmarshal(out, &v) != nil || !v.Ok || v.Expected != oldRoot || v.Actual != oldRoot || v.Mismatches == nil || len(v.Mismatches) != 0 {
				return CustomRunResult{Message: "incorrect snapshot verify report"}
			}
		} else {
			if err := os.Remove(filepath.Join(dir, filepath.FromSlash(name(0)))); err != nil {
				return CustomRunResult{Message: err.Error()}
			}
			if err := write(name(1), []byte("different")); err != nil {
				return CustomRunResult{Message: err.Error()}
			}
			if err := write("added.bin", []byte("new addition")); err != nil {
				return CustomRunResult{Message: err.Error()}
			}
			next := filepath.Join(ctx.WorkDir, fmt.Sprintf("new-%d.json", n))
			nextRoot, err := create(next)
			if err != nil {
				return CustomRunResult{Message: err.Error()}
			}
			out, err := run("diff", "--old", old, "--new", next)
			if err != nil {
				return CustomRunResult{Message: err.Error()}
			}
			var actual map[string]any
			want := map[string]any{"old_root": oldRoot, "new_root": nextRoot, "added": []any{"added.bin"}, "deleted": []any{name(0)}, "modified": []any{name(1)}, "mode_changed": []any{}, "renamed": []any{}}
			if json.Unmarshal(out, &actual) != nil || !reflect.DeepEqual(actual, want) {
				return CustomRunResult{Message: "incorrect snapshot diff classes, paths or roots"}
			}
		}
		metrics.Passed = true
		return metrics
	}
}
func sameSnapshotJSON(data []byte, want map[string]any) bool {
	var m map[string]any
	return json.Unmarshal(data, &m) == nil && reflect.DeepEqual(m, want)
}
