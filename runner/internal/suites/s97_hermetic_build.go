package suites

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

func s97BuildHelperTool(ctx CustomRunContext, dir string) (string, error) {
	code := []byte(`#include <stdio.h>
#include <stdlib.h>
#include <string.h>

int main(int argc, char **argv) {
	if (argc < 2) return 2;
	if (strcmp(argv[1], "strip") == 0 && argc >= 4) {
		FILE *in = fopen(argv[2], "rb");
		if (!in) return 1;
		FILE *out = fopen(argv[3], "wb");
		if (!out) { fclose(in); return 1; }
		char buf[4096];
		while (fgets(buf, sizeof(buf), in)) {
			char *p = buf;
			while (*p == ' ' || *p == '\t') p++;
			if (*p != '#') fputs(buf, out);
		}
		fclose(in); fclose(out);
		return 0;
	}
	if (strcmp(argv[1], "copy") == 0 && argc >= 4) {
		FILE *in = fopen(argv[2], "rb");
		if (!in) return 1;
		FILE *out = fopen(argv[3], "wb");
		if (!out) { fclose(in); return 1; }
		if (argc >= 5) fprintf(out, "[%s]", argv[4]);
		char buf[4096];
		size_t n;
		while ((n = fread(buf, 1, sizeof(buf), in)) > 0) {
			fwrite(buf, 1, n, out);
		}
		fclose(in); fclose(out);
		return 0;
	}
	if (strcmp(argv[1], "envleak") == 0 && argc >= 4) {
		if (getenv("SECRET_LEAK_TOKEN") != NULL) return 99;
		FILE *out = fopen(argv[3], "wb");
		if (!out) return 1;
		fputs("clean\n", out);
		fclose(out);
		return 0;
	}
	if (strcmp(argv[1], "escape") == 0 && argc >= 4) {
		FILE *f = fopen(argv[2], "rb");
		if (!f) {
			FILE *out = fopen(argv[3], "wb");
			if (!out) return 1;
			fputs("blocked\n", out);
			fclose(out);
			return 0;
		}
		fclose(f);
		return 98;
	}
	return 2;
}
`)
	_ = dir
	return ctx.BuildCFixtureExec("s97tool", map[string][]byte{"main.c": code})
}

func s97MakeFanoutManifest(toolPath string, n int) string {
	var sb strings.Builder
	sb.WriteString("cache_dir = \".hermes-cache\"\n\n")
	// 4-layer DAG totaling n targets (without 120-way fan-in staging overhead)
	cols := n / 4
	if cols < 1 {
		cols = 1
	}
	var layer3 []string
	idx := 0
	for layer := 0; layer < 4; layer++ {
		count := cols
		if layer == 3 {
			count = n - idx
		}
		for c := 0; c < count; c++ {
			name := fmt.Sprintf("t%d", idx)
			if layer == 0 {
				sb.WriteString(fmt.Sprintf("[[target]]\nname = %q\ninputs = [\"src/%s.txt\"]\noutputs = [\"out/%s.out\"]\ncmd = [%q, \"copy\", \"src/%s.txt\", \"out/%s.out\", %q]\n\n",
					name, name, name, toolPath, name, name, name))
			} else {
				prevCol := c
				if prevCol >= cols {
					prevCol = cols - 1
				}
				prevName := fmt.Sprintf("t%d", (layer-1)*cols+prevCol)
				sb.WriteString(fmt.Sprintf("[[target]]\nname = %q\ndeps = [%q]\ninputs = [\"out/%s.out\"]\noutputs = [\"out/%s.out\"]\ncmd = [%q, \"copy\", \"out/%s.out\", \"out/%s.out\", %q]\n\n",
					name, prevName, prevName, name, toolPath, prevName, name, name))
			}
			if layer == 3 {
				layer3 = append(layer3, fmt.Sprintf("%q", name))
			}
			idx++
		}
	}
	sb.WriteString(fmt.Sprintf("[[target]]\nname = \"all\"\ndeps = [%s]\ninputs = []\noutputs = [\"out/done.txt\"]\ncmd = [%q, \"envleak\", \"ignored\", \"out/done.txt\"]\n",
		strings.Join(layer3, ", "), toolPath))
	return sb.String()
}

func s97MakeStress(n int) func(CustomRunContext) CustomRunResult {
	return func(ctx CustomRunContext) CustomRunResult {
		dir, clean, err := s8MakeDir(ctx, "s97-stress")
		if err != nil {
			return CustomRunResult{Message: err.Error()}
		}
		defer clean()
		tool, err := s97BuildHelperTool(ctx, dir)
		if err != nil {
			return CustomRunResult{Message: "build c tool: " + err.Error()}
		}
		for i := 0; i < n; i++ {
			_ = s8WriteFile(filepath.Join(dir, "src", fmt.Sprintf("t%d.txt", i)), []byte(fmt.Sprintf("payload-%d", i)))
		}
		mPath := filepath.Join(dir, "hermes.toml")
		tracePath := filepath.Join(dir, "trace.json")
		_ = s8WriteFile(mPath, []byte(s97MakeFanoutManifest(tool, n)))

		out := s8RunCLI(ctx, dir, nil, s7CtxRemaining(ctx, 45*time.Second), "build", "--manifest", mPath, "--jobs", "4", "--trace", tracePath, "--json", "all")
		if out.ExitCode != 0 {
			return s8Fail(fmt.Sprintf("hermetic build exit=%d", out.ExitCode), 1, out.PeakRSSBytes, out.Duration, out)
		}
		obj, perr := s8ParseJSONObject(out.Stdout)
		if perr != nil || obj["ok"] != true {
			return s8Fail("expected ok:true build json, got "+string(out.Stdout), 1, out.PeakRSSBytes, out.Duration, out)
		}
		trRaw, terr := os.ReadFile(tracePath)
		if terr != nil {
			return s8Fail("missing trace file: "+terr.Error(), 1, out.PeakRSSBytes, out.Duration, out)
		}
		type s97TraceEv struct {
			PH  string `json:"ph"`
			TS  int64  `json:"ts"`
			Dur int64  `json:"dur"`
			TID int    `json:"tid"`
		}
		var events []s97TraceEv
		var jerr error
		trimmed := bytes.TrimSpace(trRaw)
		if len(trimmed) > 0 && trimmed[0] == '{' {
			var objTrace struct {
				TraceEvents []s97TraceEv `json:"traceEvents"`
			}
			jerr = json.Unmarshal(trimmed, &objTrace)
			events = objTrace.TraceEvents
		} else {
			jerr = json.Unmarshal(trimmed, &events)
		}
		if jerr != nil || len(events) < n {
			return s8Fail(fmt.Sprintf("invalid trace events (%v): %d", jerr, len(events)), 1, out.PeakRSSBytes, out.Duration, out)
		}
		hasOverlap := false
		for i := 0; i < len(events) && !hasOverlap; i++ {
			a := events[i]
			if a.PH != "X" || a.Dur <= 0 {
				continue
			}
			for j := i + 1; j < len(events); j++ {
				b := events[j]
				if b.PH != "X" || b.Dur <= 0 {
					continue
				}
				if a.TS < b.TS+b.Dur && b.TS < a.TS+a.Dur && a.TID != b.TID {
					hasOverlap = true
					break
				}
			}
		}
		if !hasOverlap {
			return s8Fail("expected Chrome Trace events from --jobs 4 to show parallel interval overlap", 1, out.PeakRSSBytes, out.Duration, out)
		}
		return CustomRunResult{Passed: true, ExitCode: 0, Duration: out.Duration, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: "ok"}
	}
}

func s97Cases() []TestCase {
	return []TestCase{
		{
			Name:        "hermes_early_cutoff_and_trace",
			Category:    CategorySmoke,
			Description: "Trigger output-hash early cutoff on comment-only upstream edit and emit valid Chrome Trace JSON",
			Timeout:     20 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				dir, clean, err := s8MakeDir(ctx, "s97-smoke")
				if err != nil {
					return CustomRunResult{Message: err.Error()}
				}
				defer clean()
				tool, err := s97BuildHelperTool(ctx, dir)
				if err != nil {
					return CustomRunResult{Message: err.Error()}
				}
				_ = s8WriteFile(filepath.Join(dir, "src.txt"), []byte("# comment 1\nhello\n"))
				manifest := fmt.Sprintf(`
cache_dir = ".hermes-cache"

[[target]]
name = "strip"
inputs = ["src.txt"]
outputs = ["out/stripped.txt"]
cmd = [%q, "strip", "src.txt", "out/stripped.txt"]

[[target]]
name = "pack"
deps = ["strip"]
inputs = ["out/stripped.txt"]
outputs = ["out/final.txt"]
cmd = [%q, "copy", "out/stripped.txt", "out/final.txt", "v1"]
`, tool, tool)
				mPath := filepath.Join(dir, "hermes.toml")
				tracePath := filepath.Join(dir, "trace.json")
				_ = s8WriteFile(mPath, []byte(manifest))

				o1 := s8RunCLI(ctx, dir, nil, s7CtxRemaining(ctx, 10*time.Second), "build", "--manifest", mPath, "--trace", tracePath, "--json", "pack")
				if o1.ExitCode != 0 {
					return s8Fail("initial build failed", 1, o1.PeakRSSBytes, o1.Duration, o1)
				}
				trB, err := os.ReadFile(tracePath)
				if err != nil || (!strings.Contains(string(trB), `"ph":"X"`) && !strings.Contains(string(trB), "traceEvents")) {
					return s8Fail("missing Chrome Trace JSON events: "+string(trB), 1, o1.PeakRSSBytes, o1.Duration, o1)
				}

				// Comment-only edit: strip reruns (output unchanged!), pack MUST early-cutoff!
				_ = s8WriteFile(filepath.Join(dir, "src.txt"), []byte("# changed comment only\nhello\n"))
				o2 := s8RunCLI(ctx, dir, nil, s7CtxRemaining(ctx, 10*time.Second), "build", "--manifest", mPath, "--json", "pack")
				peak := s7MaxU64(o1.PeakRSSBytes, o2.PeakRSSBytes)
				dur := o1.Duration + o2.Duration
				if o2.ExitCode != 0 {
					return s8Fail("rebuild failed", 2, peak, dur, o2)
				}
				obj, perr := s8ParseJSONObject(o2.Stdout)
				if perr != nil {
					return s8Fail("invalid json: "+string(o2.Stdout), 2, peak, dur, o2)
				}
				ec, _ := s8ToFloat(obj["early_cutoffs"])
				if ec < 1 {
					return s8Fail(fmt.Sprintf("expected early_cutoffs >= 1, got %s", string(o2.Stdout)), 2, peak, dur, o2)
				}
				return CustomRunResult{Passed: true, ExitCode: 0, Duration: dur, PeakRSSBytes: peak, InvocationCount: 2, Message: "ok"}
			},
		},
		{
			Name:        "hermes_remote_cache_and_sandbox",
			Category:    CategoryConformance,
			Description: "Share action cache across clean directories via remote HTTP cache and sanitize host env secrets",
			Timeout:     20 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				dir1, clean1, err := s8MakeDir(ctx, "s97-rc1")
				if err != nil {
					return CustomRunResult{Message: err.Error()}
				}
				defer clean1()
				dir2, clean2, err := s8MakeDir(ctx, "s97-rc2")
				if err != nil {
					return CustomRunResult{Message: err.Error()}
				}
				defer clean2()
				tool, err := s97BuildHelperTool(ctx, dir1)
				if err != nil {
					return CustomRunResult{Message: err.Error()}
				}

				var mu sync.Mutex
				blobs := map[string][]byte{}
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					mu.Lock()
					defer mu.Unlock()
					if r.Method == "PUT" {
						b, rerr := io.ReadAll(r.Body)
						if rerr != nil {
							http.Error(w, rerr.Error(), 400)
							return
						}
						blobs[r.URL.Path] = b
						w.WriteHeader(200)
						return
					}
					if data, ok := blobs[r.URL.Path]; ok {
						_, _ = w.Write(data)
						return
					}
					http.NotFound(w, r)
				}))
				defer srv.Close()

				manifest := fmt.Sprintf(`
cache_dir = ".hermes-cache"
[[target]]
name = "check"
inputs = ["in.txt"]
outputs = ["out/res.txt"]
cmd = [%q, "envleak", "in.txt", "out/res.txt"]
`, tool)
				_ = s8WriteFile(filepath.Join(dir1, "in.txt"), []byte("shared-input\n"))
				_ = s8WriteFile(filepath.Join(dir1, "hermes.toml"), []byte(manifest))
				_ = s8WriteFile(filepath.Join(dir2, "in.txt"), []byte("shared-input\n"))
				_ = s8WriteFile(filepath.Join(dir2, "hermes.toml"), []byte(manifest))

				env := map[string]string{"SECRET_LEAK_TOKEN": "should-be-sanitized"}
				o1 := ctx.RunProcess(append([]string{}, append(ctx.BaseCmd, "build", "--manifest", filepath.Join(dir1, "hermes.toml"), "--remote-cache", srv.URL, "--json", "check")...), dir1, env, nil, s7CtxRemaining(ctx, 10*time.Second))
				if o1.ExitCode != 0 {
					return s8Fail("build1 failed (env sanitized check?)", 1, o1.PeakRSSBytes, o1.Duration, o1)
				}
				o2 := ctx.RunProcess(append([]string{}, append(ctx.BaseCmd, "build", "--manifest", filepath.Join(dir2, "hermes.toml"), "--remote-cache", srv.URL, "--json", "check")...), dir2, env, nil, s7CtxRemaining(ctx, 10*time.Second))
				peak := s7MaxU64(o1.PeakRSSBytes, o2.PeakRSSBytes)
				dur := o1.Duration + o2.Duration
				if o2.ExitCode != 0 {
					return s8Fail("build2 remote cache failed", 2, peak, dur, o2)
				}
				obj, _ := s8ParseJSONObject(o2.Stdout)
				rcHits, _ := s8ToFloat(obj["remote_cache_hits"])
				if rcHits < 1 {
					return s8Fail("expected remote_cache_hits >= 1, got "+string(o2.Stdout), 2, peak, dur, o2)
				}
				return CustomRunResult{Passed: true, ExitCode: 0, Duration: dur, PeakRSSBytes: peak, InvocationCount: 2, Message: "ok"}
			},
		},
		{
			Name:        "hermes_cycle_and_undeclared_access",
			Category:    CategoryAdversarial,
			Description: "Reject cyclic dependency DAGs and isolate sandbox from undeclared workspace inputs",
			Timeout:     15 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				dir, clean, err := s8MakeDir(ctx, "s97-adv")
				if err != nil {
					return CustomRunResult{Message: err.Error()}
				}
				defer clean()
				tool, err := s97BuildHelperTool(ctx, dir)
				if err != nil {
					return CustomRunResult{Message: err.Error()}
				}
				cycManifest := fmt.Sprintf(`
[[target]]
name = "a"
deps = ["b"]
cmd = [%q, "escape", "secret.txt", "out/ok.txt"]
[[target]]
name = "b"
deps = ["a"]
cmd = [%q, "escape", "secret.txt", "out/ok.txt"]
`, tool, tool)
				mCyc := filepath.Join(dir, "cyc.toml")
				_ = s8WriteFile(mCyc, []byte(cycManifest))
				o1 := s8RunCLI(ctx, dir, nil, s7CtxRemaining(ctx, 10*time.Second), "graph", "--manifest", mCyc)
				if o1.ExitCode == 0 {
					return s8Fail("expected cyclic DAG rejection", 1, o1.PeakRSSBytes, o1.Duration, o1)
				}

				_ = s8WriteFile(filepath.Join(dir, "secret.txt"), []byte("undeclared"))
				escManifest := fmt.Sprintf(`
[[target]]
name = "esc"
inputs = []
outputs = ["out/ok.txt"]
cmd = [%q, "escape", "../../secret.txt", "out/ok.txt"]
`, tool)
				mEsc := filepath.Join(dir, "esc.toml")
				_ = s8WriteFile(mEsc, []byte(escManifest))
				o2 := s8RunCLI(ctx, dir, nil, s7CtxRemaining(ctx, 10*time.Second), "build", "--manifest", mEsc, "esc")
				peak := s7MaxU64(o1.PeakRSSBytes, o2.PeakRSSBytes)
				dur := o1.Duration + o2.Duration
				okRaw, rerr := os.ReadFile(filepath.Join(dir, "out", "ok.txt"))
				if o2.ExitCode != 0 || rerr != nil || string(okRaw) != "blocked\n" {
					return s8Fail(fmt.Sprintf("sandbox escape check failed exit=%d err=%v out=%q", o2.ExitCode, rerr, string(okRaw)), 2, peak, dur, o2)
				}
				return CustomRunResult{Passed: true, ExitCode: 0, Duration: dur, PeakRSSBytes: peak, InvocationCount: 2, Message: "ok"}
			},
		},
		{
			Name:        "stress_parallel_40_targets_dag",
			Category:    CategoryStress,
			Description: "Build 120 vs 12 parallel fan-out targets (--jobs 4) with linear scaling",
			Timeout:     60 * time.Second,
			CustomRun:   s97MakeStress(120),
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 48 * mib64,
				Scaling: &ScalingSpec{
					SmallCustomRun: s97MakeStress(12),
					MaxRatio:       25.0,
				},
			},
		},
	}
}
