package suites

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func suite46Tarbackup() ChallengeSuite {
	return ChallengeSuite{
		ID:              46,
		Slug:            "tarbackup",
		Title:           "Incremental Compressed & Authenticated Backup Tool",
		Stage:           5,
		HostTier:        "L3",
		HarnessMode:     "fs-sandbox",
		DesignPressures: []string{"DP-06", "DP-11", "DP-15"},
		Reuses:          []int{7, 11, 12, 23, 25, 27, 30, 31, 41, 42},
		Cases:           buildCases46Tarbackup,
	}
}

func buildCases46Tarbackup() []TestCase {
	const testKey = "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f"
	return []TestCase{
		{
			Name:     "full_backup_and_host_tar_interop",
			Category: CategorySmoke,
			Sandbox:  true,
			Timeout:  15 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				src := filepath.Join(ctx.WorkDir, "src")
				_ = os.MkdirAll(filepath.Join(src, "sub"), 0o755)
				_ = os.MkdirAll(filepath.Join(src, "empty"), 0o755)
				_ = os.WriteFile(filepath.Join(src, "a.txt"), []byte("hello archive"), 0o644)
				_ = os.WriteFile(filepath.Join(src, "sub", "b.bin"), []byte{1, 2, 3, 4, 5}, 0o644)

				arc := filepath.Join(ctx.WorkDir, "full.tar.gz")
				man := filepath.Join(ctx.WorkDir, "full.man.json")
				r1 := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "create", "--src", src, "--out", arc, "--manifest", man), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
				if r1.ExitCode != 0 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("create exit=%d stderr=%s", r1.ExitCode, r1.Stderr)}
				}
				var m1 map[string]any
				_ = json.Unmarshal(r1.Stdout, &m1)
				root1, _ := m1["merkle_root"].(string)

				// Standard Go gzip+tar interop check
				f, err := os.Open(arc)
				if err != nil {
					return CustomRunResult{Passed: false, Message: err.Error()}
				}
				gzr, err := gzip.NewReader(f)
				if err != nil {
					_ = f.Close()
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("standard gzip failed: %v", err)}
				}
				tr := tar.NewReader(gzr)
				seenFiles := 0
				for {
					hdr, terr := tr.Next()
					if terr == io.EOF {
						break
					}
					if terr != nil {
						_ = gzr.Close()
						_ = f.Close()
						return CustomRunResult{Passed: false, Message: fmt.Sprintf("standard tar failed: %v", terr)}
					}
					if hdr.Typeflag == tar.TypeReg {
						seenFiles++
					}
				}
				_ = gzr.Close()
				_ = f.Close()
				if seenFiles != 2 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("tar interop expected 2 files, got %d", seenFiles)}
				}

				dest := filepath.Join(ctx.WorkDir, "dest")
				r2 := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "restore", "--archive", arc, "--manifest", man, "--dest", dest), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
				if r2.ExitCode != 0 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("restore exit=%d stderr=%s", r2.ExitCode, r2.Stderr)}
				}
				var m2 map[string]any
				_ = json.Unmarshal(r2.Stdout, &m2)
				if m2["merkle_root"] != root1 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("merkle mismatch %v != %v", m2["merkle_root"], root1)}
				}
				return CustomRunResult{Passed: true, Duration: r1.Duration + r2.Duration, PeakRSSBytes: maxU64(r1.PeakRSSBytes, r2.PeakRSSBytes)}
			},
		},
		{
			Name:     "incremental_add_mod_delete_restore",
			Category: CategoryConformance,
			Sandbox:  true,
			Timeout:  15 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				src := filepath.Join(ctx.WorkDir, "inc_src")
				_ = os.MkdirAll(filepath.Join(src, "dir"), 0o755)
				_ = os.WriteFile(filepath.Join(src, "keep.txt"), []byte("keep"), 0o644)
				_ = os.WriteFile(filepath.Join(src, "mod.txt"), []byte("v1"), 0o644)
				_ = os.WriteFile(filepath.Join(src, "dir", "gone.txt"), []byte("bye"), 0o644)

				baseArc := filepath.Join(ctx.WorkDir, "base.tar.gz")
				baseMan := filepath.Join(ctx.WorkDir, "base.man.json")
				r1 := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "create", "--src", src, "--out", baseArc, "--manifest", baseMan), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
				if r1.ExitCode != 0 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("base create failed: %s", r1.Stderr)}
				}

				_ = os.WriteFile(filepath.Join(src, "mod.txt"), []byte("v2_longer"), 0o644)
				_ = os.WriteFile(filepath.Join(src, "added.txt"), []byte("new"), 0o644)
				_ = os.RemoveAll(filepath.Join(src, "dir"))

				incArc := filepath.Join(ctx.WorkDir, "inc.tar.gz")
				incMan := filepath.Join(ctx.WorkDir, "inc.man.json")
				r2 := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "incremental", "--src", src, "--base", baseMan, "--out", incArc, "--manifest", incMan), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
				if r2.ExitCode != 0 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("incremental failed: %s", r2.Stderr)}
				}
				var m2 map[string]any
				_ = json.Unmarshal(r2.Stdout, &m2)
				targetRoot, _ := m2["merkle_root"].(string)

				dest := filepath.Join(ctx.WorkDir, "inc_dest")
				r3 := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "restore", "--base-archive", baseArc, "--archive", incArc, "--manifest", incMan, "--dest", dest), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
				if r3.ExitCode != 0 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("inc restore failed: %s", r3.Stderr)}
				}
				var m3 map[string]any
				_ = json.Unmarshal(r3.Stdout, &m3)
				if m3["merkle_root"] != targetRoot {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("inc restore merkle %v != %v", m3["merkle_root"], targetRoot)}
				}
				if _, err := os.Stat(filepath.Join(dest, "dir", "gone.txt")); !os.IsNotExist(err) {
					return CustomRunResult{Passed: false, Message: "deleted file survived incremental restore"}
				}
				return CustomRunResult{Passed: true, Duration: r1.Duration + r2.Duration + r3.Duration, PeakRSSBytes: maxU64(r1.PeakRSSBytes, r3.PeakRSSBytes)}
			},
		},
		{
			Name:     "encrypted_aead_roundtrip",
			Category: CategoryConformance,
			Sandbox:  true,
			Timeout:  15 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				src := filepath.Join(ctx.WorkDir, "enc_src")
				_ = os.MkdirAll(src, 0o755)
				_ = os.WriteFile(filepath.Join(src, "secret.txt"), []byte("top secret payload"), 0o644)

				arc := filepath.Join(ctx.WorkDir, "enc.tar.gz.enc")
				man := filepath.Join(ctx.WorkDir, "enc.man.json")
				r1 := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "create", "--src", src, "--out", arc, "--manifest", man, "--encrypt", "--key", testKey), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
				if r1.ExitCode != 0 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("enc create failed: %s", r1.Stderr)}
				}
				var m1 map[string]any
				_ = json.Unmarshal(r1.Stdout, &m1)

				rv := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "verify", "--archive", arc, "--manifest", man, "--key", testKey), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
				if rv.ExitCode != 0 || !strings.Contains(string(rv.Stdout), `"ok":true`) {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("enc verify failed: %s", rv.Stderr)}
				}

				dest := filepath.Join(ctx.WorkDir, "enc_dest")
				r2 := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "restore", "--archive", arc, "--manifest", man, "--dest", dest, "--key", testKey), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
				if r2.ExitCode != 0 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("enc restore failed: %s", r2.Stderr)}
				}
				var m2 map[string]any
				_ = json.Unmarshal(r2.Stdout, &m2)
				if m2["merkle_root"] != m1["merkle_root"] {
					return CustomRunResult{Passed: false, Message: "enc merkle mismatch"}
				}
				return CustomRunResult{Passed: true, Duration: r1.Duration + rv.Duration + r2.Duration, PeakRSSBytes: maxU64(r1.PeakRSSBytes, r2.PeakRSSBytes)}
			},
		},
		{
			Name:     "aead_one_bit_tamper_fail_closed",
			Category: CategoryAdversarial,
			Sandbox:  true,
			Timeout:  15 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				src := filepath.Join(ctx.WorkDir, "t_src")
				_ = os.MkdirAll(src, 0o755)
				_ = os.WriteFile(filepath.Join(src, "f.txt"), []byte("authentic data"), 0o644)

				arc := filepath.Join(ctx.WorkDir, "t.enc")
				man := filepath.Join(ctx.WorkDir, "t.man.json")
				r1 := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "create", "--src", src, "--out", arc, "--manifest", man, "--encrypt", "--key", testKey), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
				if r1.ExitCode != 0 {
					return CustomRunResult{Passed: false, Message: "create failed"}
				}
				raw, rerr := os.ReadFile(arc)
				if rerr != nil || len(raw) < 4 {
					return CustomRunResult{Passed: false, Message: "missing or truncated archive"}
				}
				raw[len(raw)-3] ^= 0x01
				badArc := filepath.Join(ctx.WorkDir, "t_bad.enc")
				_ = os.WriteFile(badArc, raw, 0o644)

				rv := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "verify", "--archive", badArc, "--key", testKey), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
				if rv.ExitCode != 1 || len(bytes.TrimSpace(rv.Stderr)) == 0 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("verify tampered expected exit 1, got %d", rv.ExitCode)}
				}
				dest := filepath.Join(ctx.WorkDir, "tamper_dest")
				rr := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "restore", "--archive", badArc, "--dest", dest, "--key", testKey), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
				if rr.ExitCode != 1 || len(bytes.TrimSpace(rr.Stderr)) == 0 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("restore tampered expected exit 1, got %d", rr.ExitCode)}
				}
				if entries, _ := os.ReadDir(dest); len(entries) != 0 {
					return CustomRunResult{Passed: false, Message: "tampered restore wrote files to dest"}
				}
				return CustomRunResult{Passed: true, Duration: rv.Duration + rr.Duration}
			},
		},
		{
			Name:     "two_step_symlink_escape_blocked",
			Category: CategoryAdversarial,
			Sandbox:  true,
			Timeout:  15 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				// Craft malicious .tar.gz with link -> ../outside, link/evil.txt, and ../../pwn.txt
				sandbox := filepath.Join(ctx.WorkDir, "jail_box")
				outside := filepath.Join(sandbox, "outside")
				dest := filepath.Join(sandbox, "dest")
				_ = os.MkdirAll(outside, 0o755)
				_ = os.MkdirAll(dest, 0o755)

				malPath := filepath.Join(ctx.WorkDir, "evil.tar.gz")
				var buf bytes.Buffer
				gzw := gzip.NewWriter(&buf)
				tw := tar.NewWriter(gzw)
				_ = tw.WriteHeader(&tar.Header{Name: "link", Typeflag: tar.TypeSymlink, Linkname: "../outside", Mode: 0o777})
				_ = tw.WriteHeader(&tar.Header{Name: "link/evil.txt", Typeflag: tar.TypeReg, Size: 4, Mode: 0o644})
				_, _ = tw.Write([]byte("evil"))
				_ = tw.WriteHeader(&tar.Header{Name: "../../pwn.txt", Typeflag: tar.TypeReg, Size: 3, Mode: 0o644})
				_, _ = tw.Write([]byte("pwn"))
				_ = tw.Close()
				_ = gzw.Close()
				_ = os.WriteFile(malPath, buf.Bytes(), 0o644)

				rr := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "restore", "--archive", malPath, "--dest", dest), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
				if rr.ExitCode != 1 || len(bytes.TrimSpace(rr.Stderr)) == 0 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("expected exit 1 on symlink escape, got %d stderr=%q", rr.ExitCode, rr.Stderr)}
				}
				if outEntries, _ := os.ReadDir(outside); len(outEntries) != 0 {
					return CustomRunResult{Passed: false, Message: "symlink escape wrote files outside dest"}
				}
				if _, err := os.Stat(filepath.Join(ctx.WorkDir, "pwn.txt")); !os.IsNotExist(err) {
					return CustomRunResult{Passed: false, Message: "../../pwn.txt created outside dest"}
				}
				return CustomRunResult{Passed: true, Duration: rr.Duration}
			},
		},
		{
			Name:     "stress_encrypted_streaming_32mb",
			Category: CategoryStress,
			Sandbox:  true,
			Timeout:  45 * time.Second,
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 32 << 20,
				Scaling: &ScalingSpec{
					MaxRatio:       25.0,
					SmallCustomRun: makeBackupStreamingRun(3_200_000, testKey),
				},
			},
			CustomRun: makeBackupStreamingRun(32_000_000, testKey),
		},
	}
}

func makeBackupStreamingRun(totalBytes int, keyHex string) func(CustomRunContext) CustomRunResult {
	return func(ctx CustomRunContext) CustomRunResult {
		src := filepath.Join(ctx.WorkDir, fmt.Sprintf("bk_src_%d", totalBytes))
		dest := filepath.Join(ctx.WorkDir, fmt.Sprintf("bk_dest_%d", totalBytes))
		_ = os.RemoveAll(src)
		_ = os.RemoveAll(dest)
		_ = os.MkdirAll(src, 0o755)

		// Half compressible pattern + half pseudo-random pattern
		half := totalBytes / 2
		compBlk := bytes.Repeat([]byte("COMPRESSIBLE_BACKUP_LINE_0123456789\n"), 1024)
		f1, _ := os.Create(filepath.Join(src, "comp.dat"))
		for rem := half; rem > 0; {
			w := len(compBlk)
			if rem < w {
				w = rem
			}
			_, _ = f1.Write(compBlk[:w])
			rem -= w
		}
		_ = f1.Close()

		randBlk := deterministicBenchBytes(64 * 1024)
		f2, _ := os.Create(filepath.Join(src, "rand.dat"))
		for rem := totalBytes - half; rem > 0; {
			w := len(randBlk)
			if rem < w {
				w = rem
			}
			_, _ = f2.Write(randBlk[:w])
			rem -= w
		}
		_ = f2.Close()

		wantRoot, err := fixtureTreeRoot(src)
		if err != nil {
			return CustomRunResult{Message: err.Error()}
		}
		arc := filepath.Join(ctx.WorkDir, fmt.Sprintf("bk_%d.enc", totalBytes))
		man := filepath.Join(ctx.WorkDir, fmt.Sprintf("bk_%d.man.json", totalBytes))
		r1 := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "create", "--src", src, "--out", arc, "--manifest", man, "--encrypt", "--key", keyHex), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
		if r1.ExitCode != 0 {
			return CustomRunResult{Passed: false, Message: fmt.Sprintf("create %d exit=%d stderr=%s", totalBytes, r1.ExitCode, r1.Stderr), ExitCode: r1.ExitCode, Duration: r1.Duration, PeakRSSBytes: r1.PeakRSSBytes}
		}
		var m1 map[string]any
		if json.Unmarshal(r1.Stdout, &m1) != nil || m1["merkle_root"] != wantRoot {
			return CustomRunResult{Message: "create root differs from input tree"}
		}

		rv := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "verify", "--archive", arc, "--manifest", man, "--key", keyHex), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
		if rv.ExitCode != 0 {
			return CustomRunResult{Passed: false, Message: fmt.Sprintf("verify %d failed: %s", totalBytes, rv.Stderr), ExitCode: rv.ExitCode, Duration: r1.Duration + rv.Duration, PeakRSSBytes: maxU64(r1.PeakRSSBytes, rv.PeakRSSBytes)}
		}

		r2 := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "restore", "--archive", arc, "--manifest", man, "--dest", dest, "--key", keyHex), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
		if r2.ExitCode != 0 {
			return CustomRunResult{Passed: false, Message: fmt.Sprintf("restore %d failed: %s", totalBytes, r2.Stderr), ExitCode: r2.ExitCode, Duration: r1.Duration + rv.Duration + r2.Duration, PeakRSSBytes: maxU64(r1.PeakRSSBytes, r2.PeakRSSBytes)}
		}
		var m2 map[string]any
		actualRoot, rootErr := fixtureTreeRoot(dest)
		if json.Unmarshal(r2.Stdout, &m2) != nil || m2["merkle_root"] != wantRoot || rootErr != nil || actualRoot != wantRoot {
			return CustomRunResult{Passed: false, Message: "streaming restore merkle mismatch"}
		}
		return CustomRunResult{Passed: true, ExitCode: 0, InvocationCount: 3, Duration: r1.Duration + rv.Duration + r2.Duration, PeakRSSBytes: maxU64(r1.PeakRSSBytes, maxU64(rv.PeakRSSBytes, r2.PeakRSSBytes))}
	}
}

func deterministicBenchBytes(n int) []byte {
	out := make([]byte, n)
	x := uint64(0x9E3779B97F4A7C15)
	for i := 0; i < n; i++ {
		x ^= x << 13
		x ^= x >> 7
		x ^= x << 17
		out[i] = byte(x >> 24)
	}
	return out
}
