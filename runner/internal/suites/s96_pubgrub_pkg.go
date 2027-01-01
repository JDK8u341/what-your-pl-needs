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

				var idxB []byte
				var perPkg map[string]any
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/index.json":
						w.Header().Set("Content-Type", "application/json")
						_, _ = w.Write(idxB)
					case "/a.tgz", "/v1/blobs/" + aSha, "/v1/packages/a/1.0.0.tar.gz":
						_, _ = w.Write(aTgz)
					case "/b.tgz", "/v1/blobs/" + bSha, "/v1/packages/b/1.0.0.tar.gz":
						_, _ = w.Write(bTgz)
					case "/c.tgz", "/v1/blobs/" + cSha, "/v1/packages/c/1.2.0.tar.gz":
						_, _ = w.Write(cTgz)
					default:
						if pkg, ok := strings.CutPrefix(r.URL.Path, "/v1/index/"); ok {
							if versions, ok := perPkg[strings.TrimSuffix(pkg, ".json")]; ok {
								w.Header().Set("Content-Type", "application/json")
								_ = json.NewEncoder(w).Encode(map[string]any{"versions": versions})
								return
							}
						}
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
				perPkg = idx
				idxB, _ = json.Marshal(idx)
				mPath := filepath.Join(dir, "pkg.toml")
				lockPath := filepath.Join(dir, "pkg.lock")
				vendorDir := filepath.Join(dir, "vendor")
				cacheDir := filepath.Join(dir, ".cache")
				_ = s8WriteFile(mPath, []byte("[package]\nname = \"app\"\nversion = \"1.0.0\"\n\n[dependencies]\na = \"^1.0.0\"\nb = \"^1.0.0\"\n"))

				o1 := s8RunCLI(ctx, dir, nil, s7CtxRemaining(ctx, 10*time.Second), "resolve", "--manifest", mPath, "--registry", srv.URL, "--lockfile", lockPath, "--json")
				if o1.ExitCode != 0 {
					return s8Fail(fmt.Sprintf("resolve exit=%d", o1.ExitCode), 1, o1.PeakRSSBytes, o1.Duration, o1)
				}
				m, e := s8ParseJSONObject(o1.Stdout)
				r, _ := m["resolved"].(map[string]any)
				if e != nil || m["ok"] != true || len(r) != 3 || r["a"] != "1.0.0" || r["b"] != "1.0.0" || r["c"] != "1.2.0" {
					return s8Fail("expected c=1.2.0 in diamond resolution: "+string(o1.Stdout), 1, o1.PeakRSSBytes, o1.Duration, o1)
				}
				firstLock, e := os.ReadFile(lockPath)
				if e != nil {
					return CustomRunResult{Message: e.Error()}
				}
				again := s8RunCLI(ctx, dir, nil, s7CtxRemaining(ctx, 10*time.Second), "resolve", "--manifest", mPath, "--registry", srv.URL, "--lockfile", lockPath, "--json")
				secondLock, e := os.ReadFile(lockPath)
				if again.ExitCode != 0 || e != nil || !bytes.Equal(firstLock, secondLock) {
					return s8Fail("lockfile is not deterministic", 2, s7MaxU64(o1.PeakRSSBytes, again.PeakRSSBytes), o1.Duration+again.Duration, again)
				}
				o2 := s8RunCLI(ctx, dir, nil, s7CtxRemaining(ctx, 10*time.Second), "install", "--manifest", mPath, "--lockfile", lockPath, "--registry", srv.URL, "--frozen", "--cache-dir", cacheDir, "--dest", vendorDir)
				if o2.ExitCode != 0 {
					return s8Fail(fmt.Sprintf("install exit=%d", o2.ExitCode), 2, s7MaxU64(o1.PeakRSSBytes, o2.PeakRSSBytes), o1.Duration+o2.Duration, o2)
				}
				for _, name := range []string{"a", "b", "c"} {
					content, e := os.ReadFile(filepath.Join(vendorDir, name, name+".txt"))
					if e != nil || string(content) != "pkg-"+name {
						return s8Fail("missing/incorrect installed package "+name, 3, s7MaxU64(o1.PeakRSSBytes, o2.PeakRSSBytes), o1.Duration+o2.Duration, o2)
					}
				}
				o3 := s8RunCLI(ctx, dir, nil, s7CtxRemaining(ctx, 10*time.Second), "verify", "--lockfile", lockPath, "--dest", vendorDir)
				peak := s7MaxU64(s7MaxU64(o1.PeakRSSBytes, o2.PeakRSSBytes), o3.PeakRSSBytes)
				dur := o1.Duration + o2.Duration + o3.Duration
				if o3.ExitCode != 0 {
					return s8Fail(fmt.Sprintf("verify exit=%d", o3.ExitCode), 3, peak, dur, o3)
				}
				peak = s7MaxU64(peak, again.PeakRSSBytes)
				dur += again.Duration
				t1 := s8RunCLI(ctx, dir, nil, s7CtxRemaining(ctx, ctx.Timeout), "tree", "--lockfile", lockPath)
				t2 := s8RunCLI(ctx, dir, nil, s7CtxRemaining(ctx, ctx.Timeout), "tree", "--lockfile", lockPath)
				peak = s7MaxU64(peak, s7MaxU64(t1.PeakRSSBytes, t2.PeakRSSBytes))
				dur += t1.Duration + t2.Duration
				tree := string(t1.Stdout)
				aa, bb, cc := strings.Index(tree, "a 1.0.0"), strings.Index(tree, "b 1.0.0"), strings.Index(tree, "c 1.2.0")
				if t1.ExitCode != 0 || t2.ExitCode != 0 || !bytes.Equal(t1.Stdout, t2.Stdout) || !strings.Contains(tree, "app 1.0.0") || aa < 0 || bb <= aa || cc <= aa || cc >= bb {
					return s8Fail("missing or nondeterministic sorted dependency tree", 6, peak, dur, t2)
				}
				// CAS layout is not specified; locate one cached exact tarball
				// by its bytes, modify one bit, and check that every installed
				// file remains untouched on the frozen install failure.
				var cached string
				e = filepath.WalkDir(cacheDir, func(path string, d os.DirEntry, e error) error {
					if e != nil {
						return e
					}
					if !d.IsDir() && cached == "" {
						b, e := os.ReadFile(path)
						if e != nil {
							return e
						}
						if bytes.Equal(b, aTgz) {
							cached = path
						}
					}
					return nil
				})
				if e != nil || cached == "" {
					return s8Fail("missing cached tarball CAS bytes", 6, peak, dur, t2)
				}
				bad := append([]byte(nil), aTgz...)
				bad[len(bad)/2] ^= 1
				if e = os.WriteFile(cached, bad, 0644); e != nil {
					return CustomRunResult{Message: e.Error()}
				}
				failed := s8RunCLI(ctx, dir, nil, s7CtxRemaining(ctx, ctx.Timeout), "install", "--manifest", mPath, "--lockfile", lockPath, "--registry", srv.URL, "--frozen", "--cache-dir", cacheDir, "--dest", vendorDir)
				peak = s7MaxU64(peak, failed.PeakRSSBytes)
				dur += failed.Duration
				if failed.ExitCode != 1 || len(bytes.TrimSpace(failed.Stderr)) == 0 {
					return s8Fail("one-bit cache corruption must fail frozen install", 7, peak, dur, failed)
				}
				for _, name := range []string{"a", "b", "c"} {
					b, e := os.ReadFile(filepath.Join(vendorDir, name, name+".txt"))
					if e != nil || string(b) != "pkg-"+name {
						return s8Fail("hash failure clobbered installed file", 7, peak, dur, failed)
					}
				}
				return CustomRunResult{Passed: true, Duration: dur, PeakRSSBytes: peak, InvocationCount: 7}
			},
		},
		{
			Name: "pubgrub_50_conflict_and_unsat_proof", Category: CategoryConformance,
			Description: "50 independent dependency graphs: SAT/UNSAT diamonds, cycles, prerelease and interval constraints",
			Timeout:     30 * time.Second, CustomRun: s96FiftyCorpus,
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
				badTgz := append([]byte(nil), goodTgz...)
				badTgz[len(badTgz)/2] ^= 1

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
				if o2.ExitCode != 1 || len(bytes.TrimSpace(o2.Stderr)) == 0 {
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
				if o3.ExitCode != 1 || len(bytes.TrimSpace(o3.Stderr)) == 0 {
					return s8Fail("expected --frozen drift check to fail", 3, peak, dur, o3)
				}
				return CustomRunResult{Passed: true, ExitCode: 0, Duration: dur, PeakRSSBytes: peak, InvocationCount: 3, Message: "ok"}
			},
		},
		{
			Name: "pubgrub_bad_semver_missing_frozen_and_flags", Category: CategoryAdversarial,
			Description: "Malformed version, missing frozen lock, unusable local registry, invalid subcommand",
			Timeout:     15 * time.Second, CustomRun: s96InvalidInputs,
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

type s96CorpusCase struct {
	name  string
	deps  map[string]string
	index map[string][]map[string]any
	want  map[string]string
	cause []string
}

func s96CorpusVersion(version string, deps map[string]string) map[string]any {
	if deps == nil {
		deps = map[string]string{}
	}
	return map[string]any{"version": version, "dependencies": deps, "sha256": strings.Repeat("0", 64)}
}

// All SAT constraints force a unique reachable assignment; UNSAT examples
// have a single necessary root-cause package set. No solver-source or
// algorithm-specific assumptions are used by these independent oracles.
func s96Corpus() []s96CorpusCase {
	var cases []s96CorpusCase
	for k := 1; k <= 10; k++ {
		low, cur, hi := fmt.Sprintf("1.%d.0", k-1), fmt.Sprintf("1.%d.0", k), fmt.Sprintf("1.%d.0", k+1)
		cases = append(cases, s96CorpusCase{fmt.Sprintf("diamond_sat_%d", k), map[string]string{"a": "=1.0.0", "b": "=1.0.0"}, map[string][]map[string]any{
			"a": {s96CorpusVersion("1.0.0", map[string]string{"c": "^" + cur})},
			"b": {s96CorpusVersion("1.0.0", map[string]string{"c": "<" + hi})},
			"c": {s96CorpusVersion(low, nil), s96CorpusVersion(cur, nil), s96CorpusVersion(hi, nil)},
		}, map[string]string{"a": "1.0.0", "b": "1.0.0", "c": cur}, nil})
		a, b := fmt.Sprintf("%d.0.0", k), fmt.Sprintf("%d.0.0", k+1)
		cases = append(cases, s96CorpusCase{fmt.Sprintf("diamond_unsat_%d", k), map[string]string{"a": "=1.0.0", "b": "=1.0.0"}, map[string][]map[string]any{
			"a": {s96CorpusVersion("1.0.0", map[string]string{"c": "^" + a})},
			"b": {s96CorpusVersion("1.0.0", map[string]string{"c": "^" + b})},
			"c": {s96CorpusVersion(a, nil), s96CorpusVersion(b, nil)},
		}, nil, []string{"a", "b", "c", "root"}})
		// Growing actual cyclic closures rather than repeating a fixed graph.
		for _, unsat := range []bool{false, true} {
			n := k + 1
			idx := map[string][]map[string]any{}
			want := map[string]string{}
			cause := []string{"root"}
			for i := 0; i < n; i++ {
				name, next := fmt.Sprintf("p%02d", i), fmt.Sprintf("p%02d", (i+1)%n)
				constraint := "=1.0.0"
				if i == n-1 && unsat {
					constraint = "=2.0.0"
				}
				idx[name] = []map[string]any{s96CorpusVersion("1.0.0", map[string]string{next: constraint}), s96CorpusVersion("2.0.0", nil)}
				want[name] = "1.0.0"
				cause = append(cause, name)
			}
			label := fmt.Sprintf("cycle_sat_%d", n)
			if unsat {
				label = fmt.Sprintf("cycle_unsat_%d", n)
				want = nil
			} else {
				cause = nil
			}
			cases = append(cases, s96CorpusCase{label, map[string]string{"p00": "=1.0.0"}, idx, want, cause})
		}
	}
	// Interval families and numeric prerelease ordering, each independently
	// selecting one of three candidate versions.
	for i, v := range []struct{ c, low, good, hi string }{
		{"^0.2.3", "0.2.2", "0.2.3", "0.3.0"},
		{"^0.0.3", "0.0.2", "0.0.3", "0.0.4"},
		{"~1.2.3", "1.2.2", "1.2.3", "1.3.0"},
		{"^1.2.3", "1.2.2", "1.2.3", "2.0.0"},
		{">=1.0.0-alpha.2 <1.0.0-beta", "1.0.0-alpha.1", "1.0.0-alpha.10", "1.0.0-beta"},
		{">1.0.0-beta <1.0.0", "1.0.0-alpha.1", "1.0.0-rc.1", "1.0.0"},
		{">=1.0.0, <=1.0.0", "0.9.9", "1.0.0", "1.0.1"},
		{"=1.0.0 || =2.0.0", "0.9.9", "2.0.0", "3.0.0"},
		{">1.0.0 <2.0.0", "1.0.0", "1.9.9", "2.0.0"},
		{"=1.2.3+other", "1.2.2", "1.2.3+build", "1.2.4"},
	} {
		cases = append(cases, s96CorpusCase{fmt.Sprintf("interval_%d", i+1), map[string]string{"a": v.c}, map[string][]map[string]any{"a": {s96CorpusVersion(v.low, nil), s96CorpusVersion(v.good, nil), s96CorpusVersion(v.hi, nil)}}, map[string]string{"a": v.good}, nil})
	}
	return cases
}
func s96FiftyCorpus(ctx CustomRunContext) CustomRunResult {
	dir, clean, e := s8MakeDir(ctx, "s96-corpus")
	if e != nil {
		return CustomRunResult{Message: e.Error()}
	}
	defer clean()
	start := time.Now()
	peak := uint64(0)
	inv := 0
	cases := s96Corpus()
	if len(cases) != 50 {
		return CustomRunResult{Message: fmt.Sprintf("expected 50 corpus cases; got %d", len(cases))}
	}
	for _, tc := range cases {
		work := filepath.Join(dir, tc.name)
		var m strings.Builder
		m.WriteString("[package]\nname=\"root\"\nversion=\"1.0.0\"\n[dependencies]\n")
		for p, r := range tc.deps {
			fmt.Fprintf(&m, "%s=%q\n", p, r)
		}
		manifest, idx, lock := filepath.Join(work, "pkg.toml"), filepath.Join(work, "index.json"), filepath.Join(work, "pkg.lock")
		raw, e := json.Marshal(tc.index)
		if e != nil {
			return CustomRunResult{Message: e.Error()}
		}
		if e = s8WriteFile(manifest, []byte(m.String())); e != nil {
			return CustomRunResult{Message: e.Error()}
		}
		if e = s8WriteFile(idx, raw); e != nil {
			return CustomRunResult{Message: e.Error()}
		}
		o := s8RunCLI(ctx, work, nil, s7CtxRemaining(ctx, ctx.Timeout), "resolve", "--manifest", manifest, "--index", idx, "--lockfile", lock, "--json")
		inv++
		peak = s7MaxU64(peak, o.PeakRSSBytes)
		obj, e := s8ParseJSONObject(o.Stdout)
		fail := func(msg string) CustomRunResult { return s8Fail(tc.name+": "+msg, inv, peak, time.Since(start), o) }
		if e != nil {
			return fail(fmt.Sprintf("invalid resolution JSON: %v; stderr=%s", e, o.Stderr))
		}
		if tc.want != nil {
			got, ok := obj["resolved"].(map[string]any)
			if o.ExitCode != 0 || obj["ok"] != true || !ok || len(got) != len(tc.want) {
				return fail("expected SAT and complete selection")
			}
			for p, v := range tc.want {
				if got[p] != v {
					return fail(fmt.Sprintf("%s version got %v, want %s", p, got[p], v))
				}
			}
		} else {
			arr, ok := obj["root_cause_packages"].([]any)
			proof, pok := obj["derivation"].([]any)
			var got []string
			for _, r := range arr {
				p, ok := r.(string)
				if !ok {
					return fail("invalid cause package")
				}
				got = append(got, p)
			}
			slices.Sort(got)
			want := append([]string(nil), tc.cause...)
			slices.Sort(want)
			if o.ExitCode != 1 || obj["ok"] != false || !ok || !pok || len(proof) == 0 || !slices.Equal(got, want) {
				return fail(fmt.Sprintf("expected UNSAT with cause %v, got %v", want, got))
			}
		}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: inv}
}

func s96InvalidInputs(ctx CustomRunContext) CustomRunResult {
	dir, clean, e := s8MakeDir(ctx, "s96-invalid")
	if e != nil {
		return CustomRunResult{Message: e.Error()}
	}
	defer clean()
	m, idx, l := filepath.Join(dir, "pkg.toml"), filepath.Join(dir, "index.json"), filepath.Join(dir, "missing.lock")
	if e = s8WriteFile(m, []byte("[package]\nname=\"root\"\nversion=\"1.0.0\"\n[dependencies]\na=\"^1.0.0\"\n")); e != nil {
		return CustomRunResult{Message: e.Error()}
	}
	if e = s8WriteFile(idx, []byte(`{"a":[{"version":"1.2","sha256":"0000000000000000000000000000000000000000000000000000000000000000","dependencies":{}}]}`)); e != nil {
		return CustomRunResult{Message: e.Error()}
	}
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	inv := 0
	peak := uint64(0)
	start := time.Now()
	for _, tc := range []struct {
		argv []string
		exit int
	}{
		{[]string{"resolve", "--manifest", m, "--index", idx, "--lockfile", l}, 1},
		{[]string{"install", "--manifest", m, "--lockfile", l, "--frozen", "--registry", srv.URL}, 1},
		{[]string{"resolve", "--manifest", m, "--registry", srv.URL, "--lockfile", l}, 1},
		{[]string{"not-a-subcommand"}, 2},
	} {
		o := s8RunCLI(ctx, dir, nil, s7CtxRemaining(ctx, ctx.Timeout), tc.argv...)
		inv++
		peak = s7MaxU64(peak, o.PeakRSSBytes)
		if o.ExitCode != tc.exit || len(bytes.TrimSpace(o.Stderr)) == 0 {
			return s8Fail(fmt.Sprintf("expected exit %d and diagnostic for %v; got %d", tc.exit, tc.argv, o.ExitCode), inv, peak, time.Since(start), o)
		}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: inv}
}
