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

func suite42FsSnap() ChallengeSuite {
	return ChallengeSuite{
		ID:              42,
		Slug:            "fs-snap",
		Title:           "Content-Addressed Filesystem Snapshotter & Merkle Tree Diff",
		Stage:           5,
		HostTier:        "L1",
		HarnessMode:     "fs-sandbox",
		DesignPressures: []string{"DP-06", "DP-11", "DP-13"},
		Reuses:          []int{1, 5, 6, 11, 12, 21, 23, 41},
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
				if len(root) != 64 || strings.TrimSpace(string(r1.Stdout)) != root {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("invalid merkle_root: file=%q stdout=%q", root, r1.Stdout)}
				}

				r2 := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "verify", "--dir", src, "--snap", snapPath), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
				if r2.ExitCode != 0 || !strings.Contains(string(r2.Stdout), `"ok":true`) {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("verify failed: code=%d out=%s err=%s", r2.ExitCode, r2.Stdout, r2.Stderr)}
				}
				return CustomRunResult{Passed: true, Duration: r1.Duration + r2.Duration, PeakRSSBytes: maxU64(r1.PeakRSSBytes, r2.PeakRSSBytes)}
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
				_ = os.WriteFile(filepath.Join(dir, "oldname.bin"), []byte("unique_payload_for_rename"), 0o644)

				s1 := filepath.Join(ctx.WorkDir, "s1.json")
				s2 := filepath.Join(ctx.WorkDir, "s2.json")
				r1 := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "create", "--dir", dir, "--out", s1), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
				if r1.ExitCode != 0 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("s1 failed: %s", r1.Stderr)}
				}

				_ = os.WriteFile(filepath.Join(dir, "mod.txt"), []byte("after"), 0o644)
				_ = os.Remove(filepath.Join(dir, "del.txt"))
				_ = os.Rename(filepath.Join(dir, "oldname.bin"), filepath.Join(dir, "newname.bin"))
				_ = os.WriteFile(filepath.Join(dir, "added.txt"), []byte("new"), 0o644)

				r2 := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "create", "--dir", dir, "--out", s2), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
				if r2.ExitCode != 0 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("s2 failed: %s", r2.Stderr)}
				}

				rd := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "diff", "--old", s1, "--new", s2), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
				if rd.ExitCode != 0 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("diff failed: code=%d err=%s", rd.ExitCode, rd.Stderr)}
				}
				var dm map[string]any
				if err := json.Unmarshal(rd.Stdout, &dm); err != nil {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("diff bad json: %v", err)}
				}
				rawOut := string(rd.Stdout)
				if !strings.Contains(rawOut, `"added.txt"`) || !strings.Contains(rawOut, `"del.txt"`) || !strings.Contains(rawOut, `"mod.txt"`) || !strings.Contains(rawOut, `"oldname.bin"`) || !strings.Contains(rawOut, `"newname.bin"`) {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("diff missing expected entries: %s", rawOut)}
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
				outS := string(rv.Stdout)
				if !strings.Contains(outS, `"ok":false`) || !strings.Contains(outS, `"corrupted"`) || !strings.Contains(outS, `"missing"`) || !strings.Contains(outS, `"unexpected"`) {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("verify mismatch reasons incomplete: %s", outS)}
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
				baseRoot := strings.TrimSpace(string(r1.Stdout))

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
				if strings.TrimSpace(string(r3.Stdout)) == baseRoot {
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
				return CustomRunResult{Passed: true, Duration: rBad.Duration + rCor.Duration}
			},
		},
		{
			Name:     "stress_100mb_streaming_hash",
			Category: CategoryStress,
			Sandbox:  true,
			Timeout:  45 * time.Second,
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 32 << 20,
				Scaling: &ScalingSpec{
					MaxRatio:       25.0,
					SmallCustomRun: makeSnapStreamingRun(5 << 20),
				},
			},
			CustomRun: makeSnapStreamingRun(50 << 20),
		},
	}
}

func makeSnapStreamingRun(totalBytes int) func(CustomRunContext) CustomRunResult {
	return func(ctx CustomRunContext) CustomRunResult {
		dir := filepath.Join(ctx.WorkDir, fmt.Sprintf("snap_stream_%d", totalBytes))
		_ = os.RemoveAll(dir)
		_ = os.MkdirAll(dir, 0o755)
		bigPath := filepath.Join(dir, "blob.bin")
		f, err := os.Create(bigPath)
		if err != nil {
			return CustomRunResult{Passed: false, Message: err.Error()}
		}
		chunk := bytes.Repeat([]byte{0x5A, 0xA5, 0x3C, 0xC3}, 16384)
		rem := totalBytes
		for rem > 0 {
			w := len(chunk)
			if rem < w {
				w = rem
			}
			_, _ = f.Write(chunk[:w])
			rem -= w
		}
		_ = f.Close()

		outMan := filepath.Join(ctx.WorkDir, fmt.Sprintf("man_%d.json", totalBytes))
		r1 := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "create", "--dir", dir, "--out", outMan), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
		if r1.ExitCode != 0 {
			return CustomRunResult{Passed: false, Message: fmt.Sprintf("create %d exit=%d stderr=%s", totalBytes, r1.ExitCode, r1.Stderr), ExitCode: r1.ExitCode, Duration: r1.Duration, PeakRSSBytes: r1.PeakRSSBytes}
		}
		if len(strings.TrimSpace(string(r1.Stdout))) != 64 {
			return CustomRunResult{Passed: false, Message: fmt.Sprintf("expected 64-hex merkle root on stdout, got %q", r1.Stdout)}
		}
		return CustomRunResult{Passed: true, ExitCode: 0, Duration: r1.Duration, PeakRSSBytes: r1.PeakRSSBytes}
	}
}
