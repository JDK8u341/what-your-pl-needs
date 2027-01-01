package suites

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

func s96BuildTarGz(files map[string]string) ([]byte, string) {
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)
	for name, content := range files {
		hdr := &tar.Header{
			Name: name,
			Mode: 0o644,
			Size: int64(len(content)),
		}
		_ = tw.WriteHeader(hdr)
		_, _ = tw.Write([]byte(content))
	}
	_ = tw.Close()
	_ = gw.Close()
	raw := buf.Bytes()
	sum := sha256.Sum256(raw)
	return raw, hex.EncodeToString(sum[:])
}

func s96CliffIndexJSON(nVers int, baseURL string) []byte {
	pkgs := map[string]any{}
	var aVers []map[string]any
	var bVers []map[string]any
	var cVers []map[string]any
	for i := 1; i <= nVers; i++ {
		aVers = append(aVers, map[string]any{
			"version":      fmt.Sprintf("1.%d.0", i),
			"sha256":       strings.Repeat("0", 64),
			"url":          baseURL + "/a.tgz",
			"dependencies": map[string]string{"c": "^1.0.0"},
		})
		cVers = append(cVers, map[string]any{
			"version":      fmt.Sprintf("1.%d.0", i),
			"sha256":       strings.Repeat("0", 64),
			"url":          baseURL + "/c.tgz",
			"dependencies": map[string]string{},
		})
		bVers = append(bVers, map[string]any{
			"version":      fmt.Sprintf("1.%d.0", i),
			"sha256":       strings.Repeat("0", 64),
			"url":          baseURL + "/b.tgz",
			"dependencies": map[string]string{"c": "^2.0.0"},
		})
	}
	// Provide an actual satisfying candidate for each side in isolation.
	cVers = append(cVers, map[string]any{"version": "2.0.0", "sha256": strings.Repeat("0", 64), "url": baseURL + "/c.tgz", "dependencies": map[string]string{}})
	pkgs["a"] = aVers
	pkgs["b"] = bVers
	pkgs["c"] = cVers
	b, _ := json.Marshal(pkgs)
	return b
}

func s96MakeStress(nVers int) func(CustomRunContext) CustomRunResult {
	return func(ctx CustomRunContext) CustomRunResult {
		dir, clean, err := s8MakeDir(ctx, "s96-stress")
		if err != nil {
			return CustomRunResult{Message: err.Error()}
		}
		defer clean()
		mPath := filepath.Join(dir, "pkg.toml")
		idxPath := filepath.Join(dir, "index.json")
		lockPath := filepath.Join(dir, "pkg.lock")
		_ = s8WriteFile(mPath, []byte("[package]\nname = \"root\"\nversion = \"1.0.0\"\n\n[dependencies]\na = \"^1.0.0\"\nb = \"^1.0.0\"\n"))
		_ = s8WriteFile(idxPath, s96CliffIndexJSON(nVers, "http://127.0.0.1:0"))

		out := s8RunCLI(ctx, dir, nil, s7CtxRemaining(ctx, 45*time.Second), "resolve", "--manifest", mPath, "--index", idxPath, "--lockfile", lockPath, "--json")
		if out.ExitCode != 1 {
			return s8Fail(fmt.Sprintf("cliff expected exit 1 conflict proof, got %d", out.ExitCode), 1, out.PeakRSSBytes, out.Duration, out)
		}
		obj, perr := s8ParseJSONObject(out.Stdout)
		if perr != nil || obj["ok"] != false {
			return s8Fail(fmt.Sprintf("expected ok:false conflict proof, got %s", string(out.Stdout)), 1, out.PeakRSSBytes, out.Duration, out)
		}

		arr, _ := obj["root_cause_packages"].([]any)
		var cause []string
		for _, v := range arr {
			s, ok := v.(string)
			if ok {
				cause = append(cause, s)
			}
		}
		slices.Sort(cause)
		proof, _ := obj["derivation"].([]any)
		if !slices.Equal(cause, []string{"a", "b", "c", "root"}) || len(proof) == 0 {
			return s8Fail(fmt.Sprintf("incorrect conflict explanation: causes=%v proof entries=%d", cause, len(proof)), 1, out.PeakRSSBytes, out.Duration, out)
		}
		// A 500-vertex chain of overlapping diamonds; every constraint has exactly
		// one satisfying version, so no particular solver or search order is required.
		sat := map[string]any{}
		for i := 499; i >= 0; i-- {
			deps := map[string]string{}
			for _, j := range []int{i + 1, i + 2} {
				if j < 500 {
					deps[fmt.Sprintf("p%03d", j)] = "=1.0.0"
				}
			}
			sat[fmt.Sprintf("p%03d", i)] = []any{map[string]any{"version": "1.0.0", "sha256": strings.Repeat("0", 64), "url": "http://127.0.0.1:0/not-downloaded.tgz", "dependencies": deps}}
		}
		sb, _ := json.Marshal(sat)
		if e := s8WriteFile(mPath, []byte("[package]\nname = \"root\"\nversion = \"1.0.0\"\n[dependencies]\np000 = \"=1.0.0\"\n")); e != nil {
			return CustomRunResult{Message: e.Error()}
		}
		if e := s8WriteFile(idxPath, sb); e != nil {
			return CustomRunResult{Message: e.Error()}
		}
		o := s8RunCLI(ctx, dir, nil, s7CtxRemaining(ctx, 15*time.Second), "resolve", "--manifest", mPath, "--index", idxPath, "--lockfile", lockPath, "--json")
		peak := s7MaxU64(out.PeakRSSBytes, o.PeakRSSBytes)
		dur := out.Duration + o.Duration
		z, e := s8ParseJSONObject(o.Stdout)
		resolved, _ := z["resolved"].(map[string]any)
		if o.ExitCode != 0 || e != nil || z["ok"] != true || len(resolved) != 500 {
			return s8Fail(fmt.Sprintf("500-package DAG: exit %d, resolution size %d: %v", o.ExitCode, len(resolved), e), 2, peak, dur, o)
		}
		for name := range sat {
			if resolved[name] != "1.0.0" {
				return s8Fail("wrong/missing resolution: "+name, 2, peak, dur, o)
			}
		}
		return CustomRunResult{Passed: true, ExitCode: 0, Duration: dur, PeakRSSBytes: peak, InvocationCount: 2, Message: "ok"}
	}
}

func s96Cases() []TestCase {
	return []TestCase{
		{
			Name:        "pubgrub_semver_diamond_and_install",
			Category:    CategorySmoke,
			Description: "Resolve diamond SemVer graph, write deterministic pkg.lock, download SHA-256 verified tarballs, and verify",
			Timeout:     15 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				dir, clean, err := s8MakeDir(ctx, "s96-smoke")
				if err != nil {
					return CustomRunResult{Message: err.Error()}
				}
				defer clean()
				aTgz, aSha := s96BuildTarGz(map[string]string{"a.txt": "pkg-a"})
				bTgz, bSha := s96BuildTarGz(map[string]string{"b.txt": "pkg-b"})
				cTgz, cSha := s96BuildTarGz(map[string]string{"c.txt": "pkg-c"})

				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/a.tgz":
						_, _ = w.Write(aTgz)
					case "/b.tgz":
						_, _ = w.Write(bTgz)
					case "/c.tgz":
						_, _ = w.Write(cTgz)
					default:
						http.NotFound(w, r)
					}
				}))
				defer srv.Close()

				idx := map[string]any{
					"a": []map[string]any{{"version": "1.0.0", "sha256": aSha, "url": srv.URL + "/a.tgz", "dependencies": map[string]string{"c": "^1.0.0"}}},
					"b": []map[string]any{{"version": "1.0.0", "sha256": bSha, "url": srv.URL + "/b.tgz", "dependencies": map[string]string{"c": ">=1.1.0 <2.0.0"}}},
					"c": []map[string]any{
						{"version": "1.0.0", "sha256": cSha, "url": srv.URL + "/c.tgz", "dependencies": map[string]string{}},
						{"version": "1.2.0", "sha256": cSha, "url": srv.URL + "/c.tgz", "dependencies": map[string]string{}},
						{"version": "2.0.0", "sha256": cSha, "url": srv.URL + "/c.tgz", "dependencies": map[string]string{}},
					},
				}
				idxB, _ := json.Marshal(idx)
				mPath := filepath.Join(dir, "pkg.toml")
				idxPath := filepath.Join(dir, "index.json")
				lockPath := filepath.Join(dir, "pkg.lock")
				vendorDir := filepath.Join(dir, "vendor")
				cacheDir := filepath.Join(dir, ".cache")
				_ = s8WriteFile(mPath, []byte("[package]\nname = \"app\"\nversion = \"1.0.0\"\n\n[dependencies]\na = \"^1.0.0\"\nb = \"^1.0.0\"\n"))
				_ = s8WriteFile(idxPath, idxB)

				o1 := s8RunCLI(ctx, dir, nil, s7CtxRemaining(ctx, 10*time.Second), "resolve", "--manifest", mPath, "--index", idxPath, "--lockfile", lockPath, "--json")
				if o1.ExitCode != 0 {
					return s8Fail(fmt.Sprintf("resolve exit=%d", o1.ExitCode), 1, o1.PeakRSSBytes, o1.Duration, o1)
				}
				if !strings.Contains(string(o1.Stdout), "1.2.0") {
					return s8Fail("expected c=1.2.0 in diamond resolution: "+string(o1.Stdout), 1, o1.PeakRSSBytes, o1.Duration, o1)
				}
				o2 := s8RunCLI(ctx, dir, nil, s7CtxRemaining(ctx, 10*time.Second), "install", "--manifest", mPath, "--lockfile", lockPath, "--registry", srv.URL, "--frozen", "--cache-dir", cacheDir, "--dest", vendorDir)
				if o2.ExitCode != 0 {
					return s8Fail(fmt.Sprintf("install exit=%d", o2.ExitCode), 2, s7MaxU64(o1.PeakRSSBytes, o2.PeakRSSBytes), o1.Duration+o2.Duration, o2)
				}
				o3 := s8RunCLI(ctx, dir, nil, s7CtxRemaining(ctx, 10*time.Second), "verify", "--lockfile", lockPath, "--dest", vendorDir)
				peak := s7MaxU64(s7MaxU64(o1.PeakRSSBytes, o2.PeakRSSBytes), o3.PeakRSSBytes)
				dur := o1.Duration + o2.Duration + o3.Duration
				if o3.ExitCode != 0 {
					return s8Fail(fmt.Sprintf("verify exit=%d", o3.ExitCode), 3, peak, dur, o3)
				}
				return CustomRunResult{Passed: true, ExitCode: 0, Duration: dur, PeakRSSBytes: peak, InvocationCount: 3, Message: "ok"}
			},
		},
		{
			Name:        "pubgrub_100_version_backtracking_cliff",
			Category:    CategoryConformance,
			Description: "Avoid exponential backtracking on 100-version conflict cliff and emit root-cause proof",
			Timeout:     15 * time.Second,
			CustomRun:   s96MakeStress(100),
		},
		{
			Name:        "pubgrub_sha256_tamper_and_frozen_lock",
			Category:    CategoryAdversarial,
			Description: "Reject tampered tarball SHA-256 and reject --frozen install when pkg.toml drifts from pkg.lock",
			Timeout:     15 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				dir, clean, err := s8MakeDir(ctx, "s96-adv")
				if err != nil {
					return CustomRunResult{Message: err.Error()}
				}
				defer clean()
				goodTgz, goodSha := s96BuildTarGz(map[string]string{"x.txt": "authentic"})
				badTgz, _ := s96BuildTarGz(map[string]string{"x.txt": "tampered!!"})
				_ = goodTgz

				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					_, _ = w.Write(badTgz) // Serves wrong bytes for goodSha!
				}))
				defer srv.Close()

				idx := map[string]any{
					"evil": []map[string]any{{"version": "1.0.0", "sha256": goodSha, "url": srv.URL + "/evil.tgz", "dependencies": map[string]string{}}},
				}
				idxB, _ := json.Marshal(idx)
				mPath := filepath.Join(dir, "pkg.toml")
				idxPath := filepath.Join(dir, "index.json")
				lockPath := filepath.Join(dir, "pkg.lock")
				vendorDir := filepath.Join(dir, "vendor")
				cacheDir := filepath.Join(dir, ".cache")
				_ = s8WriteFile(mPath, []byte("[package]\nname = \"app\"\nversion = \"1.0.0\"\n\n[dependencies]\nevil = \"^1.0.0\"\n"))
				_ = s8WriteFile(idxPath, idxB)

				o1 := s8RunCLI(ctx, dir, nil, s7CtxRemaining(ctx, 10*time.Second), "resolve", "--manifest", mPath, "--index", idxPath, "--lockfile", lockPath)
				if o1.ExitCode != 0 {
					return s8Fail("resolve failed", 1, o1.PeakRSSBytes, o1.Duration, o1)
				}
				o2 := s8RunCLI(ctx, dir, nil, s7CtxRemaining(ctx, 10*time.Second), "install", "--manifest", mPath, "--lockfile", lockPath, "--registry", srv.URL, "--frozen", "--cache-dir", cacheDir, "--dest", vendorDir)
				if o2.ExitCode == 0 {
					return s8Fail("expected tampered tarball install to fail", 2, s7MaxU64(o1.PeakRSSBytes, o2.PeakRSSBytes), o1.Duration+o2.Duration, o2)
				}
				if _, err := os.Stat(filepath.Join(vendorDir, "evil", "x.txt")); err == nil {
					return s8Fail("tampered package file was left in vendor dir", 2, o2.PeakRSSBytes, o2.Duration, o2)
				}

				// Drift pkg.toml vs pkg.lock under --frozen
				_ = s8WriteFile(mPath, []byte("[package]\nname = \"app\"\nversion = \"1.0.0\"\n\n[dependencies]\nevil = \"^1.0.0\"\nextra = \"^1.0.0\"\n"))
				o3 := s8RunCLI(ctx, dir, nil, s7CtxRemaining(ctx, 10*time.Second), "install", "--manifest", mPath, "--lockfile", lockPath, "--frozen", "--cache-dir", cacheDir, "--dest", vendorDir)
				peak := s7MaxU64(s7MaxU64(o1.PeakRSSBytes, o2.PeakRSSBytes), o3.PeakRSSBytes)
				dur := o1.Duration + o2.Duration + o3.Duration
				if o3.ExitCode == 0 {
					return s8Fail("expected --frozen drift check to fail", 3, peak, dur, o3)
				}
				return CustomRunResult{Passed: true, ExitCode: 0, Duration: dur, PeakRSSBytes: peak, InvocationCount: 3, Message: "ok"}
			},
		},
		{
			Name:        "stress_pubgrub_backtracking_cliff",
			Category:    CategoryStress,
			Description: "Solve 100-version vs 10-version backtracking cliff in polynomial time",
			Timeout:     15 * time.Second,
			CustomRun:   s96MakeStress(100),
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 48 * mib64,
				Scaling: &ScalingSpec{
					SmallCustomRun: s96MakeStress(10),
					MaxRatio:       25.0,
				},
			},
		},
	}
}
