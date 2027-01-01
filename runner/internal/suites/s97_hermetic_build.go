package suites

import (
	"bytes"
	"crypto/sha256"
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
    if (strcmp(argv[1], "noisy") == 0 && argc >= 4) {
        if (getenv("SECRET_LEAK_TOKEN") != NULL) return 99;
        for (int i=0;i<64;i++) {
            fprintf(stdout,"%s:stdout:%02d:abcdefghijklmnopqrstuvwxyz\n",argv[2],i);
            fprintf(stderr,"%s:stderr:%02d:ABCDEFGHIJKLMNOPQRSTUVWXYZ\n",argv[2],i);
            fflush(stdout);fflush(stderr);
        }
        FILE *out=fopen(argv[3],"wb");
        if(!out)return 1;
        fputs("clean\n",out);fclose(out);return 0;
    }
    if (strcmp(argv[1], "readhost") == 0 && argc >= 4) {
        FILE *in=fopen(argv[2],"rb");
        if(!in) return 1;
        FILE *out=fopen(argv[3],"wb");
        if(!out){fclose(in);return 1;}
        int b; while((b=fgetc(in))!=EOF)fputc(b,out);
        fclose(in);fclose(out);return 0;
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
			count = n - idx - 1 // reserve one of the n actions for the aggregate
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
	// The aggregate also needs the third-layer tail whose fourth-layer
	// leaf was replaced by the aggregate itself.
	layer3 = append(layer3, fmt.Sprintf("%q", fmt.Sprintf("t%d", 3*cols-1)))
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

		tmp := filepath.Join(dir, "build-temp")
		if e := os.Mkdir(tmp, 0o755); e != nil {
			return CustomRunResult{Message: e.Error()}
		}
		run := func() SubprocessOutcome {
			args := append(append([]string{}, ctx.BaseCmd...), "build", "--manifest", mPath, "--jobs", "4", "--trace", tracePath, "--json", "all")
			return ctx.RunProcess(args, dir, map[string]string{"TMPDIR": tmp, "TMP": tmp, "TEMP": tmp}, nil, s7CtxRemaining(ctx, 60*time.Second))
		}
		// The fixture's tool prefixes each input with its target's literal name.
		// Compute digests from the manifest, never from the candidate's old output.
		checkTree := func(changed bool) error {
			cols := n / 4
			want := map[string]string{"done.txt": "clean\n"}
			for idx := 0; idx < n-1; idx++ {
				base := idx % cols
				v := fmt.Sprintf("payload-%d", base)
				if changed && base == 0 {
					v = "updated-source-0"
				}
				for at := base; at <= idx; at += cols {
					v = fmt.Sprintf("[t%d]%s", at, v)
				}
				want[fmt.Sprintf("t%d.out", idx)] = v
			}
			ds, e := os.ReadDir(filepath.Join(dir, "out"))
			if e != nil {
				return e
			}
			if len(ds) != len(want) {
				return fmt.Errorf("output tree has %d entries, want %d", len(ds), len(want))
			}
			for _, d := range ds {
				v, ok := want[d.Name()]
				if !ok || d.IsDir() {
					return fmt.Errorf("unexpected output %s", d.Name())
				}
				b, e := os.ReadFile(filepath.Join(dir, "out", d.Name()))
				if e != nil || sha256.Sum256(b) != sha256.Sum256([]byte(v)) {
					return fmt.Errorf("wrong output SHA-256 for %s", d.Name())
				}
			}
			entries, e := os.ReadDir(tmp)
			if e != nil {
				return e
			}
			if len(entries) > 0 {
				return fmt.Errorf("temporary sandbox left behind in build TMPDIR: %s", entries[0].Name())
			}
			return nil
		}
		out := run()
		if out.ExitCode != 0 {
			return s8Fail(fmt.Sprintf("hermetic build exit=%d", out.ExitCode), 1, out.PeakRSSBytes, out.Duration, out)
		}
		obj, perr := s8ParseJSONObject(out.Stdout)
		total, tok := s7ToInt64(obj["total_targets"])
		built, bok := s7ToInt64(obj["executed_actions"])
		if perr != nil || obj["ok"] != true || !tok || !bok || total != int64(n) || built != int64(n) {
			return s8Fail(fmt.Sprintf("expected %d cold executed actions, got %s", n, out.Stdout), 1, out.PeakRSSBytes, out.Duration, out)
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
		if e := checkTree(false); e != nil {
			return s8Fail("cold build: "+e.Error(), 1, out.PeakRSSBytes, out.Duration, out)
		}
		if e := s8WriteFile(filepath.Join(dir, "src", "t0.txt"), []byte("updated-source-0")); e != nil {
			return CustomRunResult{Message: e.Error()}
		}
		inc := run()
		peak := s7MaxU64(out.PeakRSSBytes, inc.PeakRSSBytes)
		dur := out.Duration + inc.Duration
		z, e := s8ParseJSONObject(inc.Stdout)
		execs, _ := s7ToInt64(z["executed_actions"])
		total, tok = s7ToInt64(z["total_targets"])
		hits, hok := s7ToInt64(z["local_cache_hits"])
		if inc.ExitCode != 0 || e != nil || z["ok"] != true || execs != 5 || !tok || !hok || total != int64(n) || hits != int64(n-5) {
			return s8Fail(fmt.Sprintf("incremental build: exit=%d executed=%d (want 4 column targets + aggregate)", inc.ExitCode, execs), 2, peak, dur, inc)
		}
		if e := checkTree(true); e != nil {
			return s8Fail("incremental build: "+e.Error(), 2, peak, dur, inc)
		}
		return CustomRunResult{Passed: true, ExitCode: 0, Duration: dur, PeakRSSBytes: peak, InvocationCount: 2, Message: "ok"}
	}
}

func s97Cases() []TestCase {
	return []TestCase{
		{
			Name: "hermes_cold_build_and_touch_noop", Category: CategorySmoke,
			Description: "40 actual layered targets, trace overlap and byte-identical touch-only rebuild",
			Timeout:     20 * time.Second, CustomRun: s97Gate1Project("touch"),
		},
		{
			Name: "hermes_output_hash_early_cutoff", Category: CategoryConformance,
			Description: "One comment-only producer rerun; 39 downstream targets restored without execution",
			Timeout:     20 * time.Second, CustomRun: s97Gate1Project("cutoff"),
		},
		{
			Name: "hermes_remote_cache_zero_exec", Category: CategoryConformance,
			Description: "Populate 40 remote action entries; new workspace restores every output, zero local actions",
			Timeout:     20 * time.Second, CustomRun: s97Gate1Project("remote"),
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
				if o1.ExitCode != 1 || len(bytes.TrimSpace(o1.Stderr)) == 0 {
					return s8Fail("expected cyclic DAG rejection", 1, o1.PeakRSSBytes, o1.Duration, o1)
				}

				_ = s8WriteFile(filepath.Join(dir, "secret.txt"), []byte("undeclared"))
				escManifest := fmt.Sprintf(`
[[target]]
name = "esc"
inputs = []
outputs = ["out/ok.txt"]
cmd = [%q, "readhost", "../../secret.txt", "out/ok.txt"]
`, tool)
				mEsc := filepath.Join(dir, "esc.toml")
				_ = s8WriteFile(mEsc, []byte(escManifest))
				o2 := s8RunCLI(ctx, dir, nil, s7CtxRemaining(ctx, 10*time.Second), "build", "--manifest", mEsc, "esc")
				peak := s7MaxU64(o1.PeakRSSBytes, o2.PeakRSSBytes)
				dur := o1.Duration + o2.Duration
				_, rerr := os.Stat(filepath.Join(dir, "out", "ok.txt"))
				if o2.ExitCode != 1 || !os.IsNotExist(rerr) || len(bytes.TrimSpace(o2.Stderr)) == 0 {
					return s8Fail("undeclared host read must fail without promoted output", 2, peak, dur, o2)
				}
				return CustomRunResult{Passed: true, Duration: dur, PeakRSSBytes: peak, InvocationCount: 2}
			},
		},
		{
			Name: "hermes_eight_noisy_targets", Category: CategoryConformance,
			Description: "Eight independent concurrent subprocesses; exact complete noninterleaved stdout and stderr, sanitized environment",
			Timeout:     20 * time.Second, CustomRun: s97NoisyTargets,
		},
		{
			Name:        "stress_parallel_40_targets_dag",
			Category:    CategoryStress,
			Description: "Build 120 vs 12 total parallel fan-out targets (--jobs 4) with linear scaling",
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

// 1 producer plus thirteen independent downstream chains of length 3:
// four layers, exactly 40 targets. Oracle is derived solely from literal inputs.
func s97FortyTargets(tool string) (string, map[string]string) {
	var sb strings.Builder
	sb.WriteString("[build]\ncache_dir = \".hermes-cache\"\n")
	fmt.Fprintf(&sb, "[[target]]\nname=\"root\"\ninputs=[\"src.txt\"]\noutputs=[\"out/root.txt\"]\ncmd=[%q,\"strip\",\"src.txt\",\"out/root.txt\"]\n", tool)
	wants := map[string]string{"root.txt": "hello\n"}
	for chain := 0; chain < 13; chain++ {
		prev := "root"
		payload := "hello\n"
		for layer := 1; layer <= 3; layer++ {
			name := fmt.Sprintf("l%d_%02d", layer, chain)
			fmt.Fprintf(&sb, "[[target]]\nname=%q\ndeps=[%q]\ninputs=[]\noutputs=[%q]\ncmd=[%q,\"copy\",%q,%q,%q]\n", name, prev, "out/"+name+".txt", tool, "out/"+prev+".txt", "out/"+name+".txt", name)
			payload = "[" + name + "]" + payload
			wants[name+".txt"] = payload
			prev = name
		}
	}
	return sb.String(), wants
}
func s97CheckForty(dir string, wants map[string]string) error {
	ds, e := os.ReadDir(filepath.Join(dir, "out"))
	if e != nil {
		return e
	}
	if len(ds) != len(wants) {
		return fmt.Errorf("got %d output files, want %d", len(ds), len(wants))
	}
	for _, entry := range ds {
		expected, ok := wants[entry.Name()]
		b, e := os.ReadFile(filepath.Join(dir, "out", entry.Name()))
		if !ok || entry.IsDir() || e != nil || !bytes.Equal(b, []byte(expected)) {
			return fmt.Errorf("incorrect output %s", entry.Name())
		}
	}
	return nil
}
func s97Stats(o SubprocessOutcome, exec, local, remote, cutoff int) bool {
	m, e := s8ParseJSONObject(o.Stdout)
	if o.ExitCode != 0 || e != nil || m["ok"] != true {
		return false
	}
	spec := map[string]int{"total_targets": 40, "executed_actions": exec, "local_cache_hits": local, "remote_cache_hits": remote, "early_cutoffs": cutoff}
	for k, v := range spec {
		got, ok := s7ToInt64(m[k])
		if k == "early_cutoffs" && cutoff == 39 {
			// Published minimum is 30; zero downstream executions and all
			// 39 cache hits are independently required by the other fields.
			if !ok || got < 30 || got > 39 {
				return false
			}
			continue
		}
		if !ok || got != int64(v) {
			return false
		}
	}
	return true
}
func s97TraceForty(file string, wants map[string]string) error {
	data, e := os.ReadFile(file)
	if e != nil {
		return e
	}
	type ev struct {
		Name string `json:"name"`
		PH   string `json:"ph"`
		TS   int64  `json:"ts"`
		Dur  int64  `json:"dur"`
		TID  int    `json:"tid"`
	}
	var events []ev
	if e = json.Unmarshal(data, &events); e != nil {
		return e
	}
	seen := map[string]bool{}
	overlap := false
	for i, a := range events {
		if _, ok := wants[a.Name+".txt"]; !ok || seen[a.Name] || a.PH != "X" || a.Dur < 0 || a.TS < 0 {
			return fmt.Errorf("invalid trace event %s", a.Name)
		}
		seen[a.Name] = true
		for _, b := range events[i+1:] {
			if a.Dur > 0 && b.Dur > 0 && a.TID != b.TID && a.TS < b.TS+b.Dur && b.TS < a.TS+a.Dur {
				overlap = true
			}
		}
	}
	if len(seen) != len(wants) || !overlap {
		return fmt.Errorf("trace incomplete or no concurrent intervals: %d events", len(seen))
	}
	return nil
}
func s97Gate1Project(mode string) func(CustomRunContext) CustomRunResult {
	return func(ctx CustomRunContext) CustomRunResult {
		dir, clean, e := s8MakeDir(ctx, "s97-forty-"+mode)
		if e != nil {
			return CustomRunResult{Message: e.Error()}
		}
		defer clean()
		tool, e := s97BuildHelperTool(ctx, dir)
		if e != nil {
			return CustomRunResult{Message: e.Error()}
		}
		manifest, wants := s97FortyTargets(tool)
		initProject := func(work string) error {
			if e := s8WriteFile(filepath.Join(work, "src.txt"), []byte("# initial comment\nhello\n")); e != nil {
				return e
			}
			return s8WriteFile(filepath.Join(work, "hermes.toml"), []byte(manifest))
		}
		if e = initProject(dir); e != nil {
			return CustomRunResult{Message: e.Error()}
		}
		var remoteURL string
		var mu sync.Mutex
		cache := map[string][]byte{}
		if mode == "remote" {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				path := r.URL.Path
				if !strings.HasPrefix(path, "/v1/actions/") && !strings.HasPrefix(path, "/v1/blobs/") {
					http.NotFound(w, r)
					return
				}
				if r.Method == "PUT" {
					b, e := io.ReadAll(r.Body)
					if e != nil {
						http.Error(w, e.Error(), 400)
						return
					}
					if strings.HasPrefix(path, "/v1/blobs/") && strings.TrimPrefix(path, "/v1/blobs/") != fmt.Sprintf("%x", sha256.Sum256(b)) {
						http.Error(w, "blob digest mismatch", 400)
						return
					}
					cache[path] = b
					w.WriteHeader(200)
					return
				}
				if r.Method == "GET" {
					if b, ok := cache[path]; ok {
						_, _ = w.Write(b)
						return
					}
				}
				http.NotFound(w, r)
			}))
			defer srv.Close()
			remoteURL = srv.URL
		}
		run := func(work string, trace bool) SubprocessOutcome {
			args := append(append([]string{}, ctx.BaseCmd...), "build", "--manifest", filepath.Join(work, "hermes.toml"), "--jobs", "4", "--json")
			if remoteURL != "" {
				args = append(args, "--remote-cache", remoteURL)
			}
			if trace {
				args = append(args, "--trace", filepath.Join(work, "trace.json"))
			}
			return ctx.RunProcess(args, work, map[string]string{"SECRET_LEAK_TOKEN": "sentinel"}, nil, s7CtxRemaining(ctx, ctx.Timeout))
		}
		first := run(dir, true)
		if !s97Stats(first, 40, 0, 0, 0) {
			return s8Fail("cold forty-target stats mismatch", 1, first.PeakRSSBytes, first.Duration, first)
		}
		if e = s97CheckForty(dir, wants); e != nil {
			return s8Fail("cold output: "+e.Error(), 1, first.PeakRSSBytes, first.Duration, first)
		}
		if e = s97TraceForty(filepath.Join(dir, "trace.json"), wants); e != nil {
			return s8Fail(e.Error(), 1, first.PeakRSSBytes, first.Duration, first)
		}
		nextWork := dir
		exec, local, rem, cut := 0, 40, 0, 0
		switch mode {
		case "touch":
			// Only static source input. Dependencies are generated files,
			// not independently declared sources.
			t := time.Now().Add(time.Minute)
			if e = os.Chtimes(filepath.Join(dir, "src.txt"), t, t); e != nil {
				return CustomRunResult{Message: e.Error()}
			}
		case "cutoff":
			if e = s8WriteFile(filepath.Join(dir, "src.txt"), []byte("# changed comment only\nhello\n")); e != nil {
				return CustomRunResult{Message: e.Error()}
			}
			exec, local, cut = 1, 39, 39
		case "remote":
			mu.Lock()
			actions := 0
			for path := range cache {
				if strings.HasPrefix(path, "/v1/actions/") {
					actions++
				}
			}
			mu.Unlock()
			if actions != 40 {
				return s8Fail(fmt.Sprintf("remote cache received %d action entries, want 40", actions), 1, first.PeakRSSBytes, first.Duration, first)
			}
			fresh, done, e := s8MakeDir(ctx, "s97-clean-workspace")
			if e != nil {
				return CustomRunResult{Message: e.Error()}
			}
			defer done()
			if e = initProject(fresh); e != nil {
				return CustomRunResult{Message: e.Error()}
			}
			nextWork = fresh
			local, rem = 0, 40
		}
		second := run(nextWork, false)
		peak := s7MaxU64(first.PeakRSSBytes, second.PeakRSSBytes)
		dur := first.Duration + second.Duration
		if !s97Stats(second, exec, local, rem, cut) {
			return s8Fail(fmt.Sprintf("%s stats mismatch: %s", mode, second.Stdout), 2, peak, dur, second)
		}
		if e = s97CheckForty(nextWork, wants); e != nil {
			return s8Fail(mode+" output: "+e.Error(), 2, peak, dur, second)
		}
		return CustomRunResult{Passed: true, Duration: dur, PeakRSSBytes: peak, InvocationCount: 2}
	}
}

func s97NoisyTargets(ctx CustomRunContext) CustomRunResult {
	dir, clean, e := s8MakeDir(ctx, "s97-noisy")
	if e != nil {
		return CustomRunResult{Message: e.Error()}
	}
	defer clean()
	tool, e := s97BuildHelperTool(ctx, dir)
	if e != nil {
		return CustomRunResult{Message: e.Error()}
	}
	var b strings.Builder
	for i := 0; i < 8; i++ {
		n := fmt.Sprintf("t%d", i)
		fmt.Fprintf(&b, "[[target]]\nname=%q\ninputs=[]\noutputs=[%q]\ncmd=[%q,\"noisy\",%q,%q]\n", n, "out/"+n+".txt", tool, n, "out/"+n+".txt")
	}
	p := filepath.Join(dir, "hermes.toml")
	if e = s8WriteFile(p, []byte(b.String())); e != nil {
		return CustomRunResult{Message: e.Error()}
	}
	o := ctx.RunProcess(append(append([]string{}, ctx.BaseCmd...), "build", "--manifest", p, "--jobs", "8"), dir, map[string]string{"SECRET_LEAK_TOKEN": "sentinel"}, nil, s7CtxRemaining(ctx, ctx.Timeout))
	check := func(raw []byte, stream, tail string) bool {
		lines := strings.Split(strings.TrimSuffix(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n"), "\n")
		if len(lines) != 8*64 {
			return false
		}
		seen := map[string]bool{}
		// Each action's buffer is flushed atomically; blocks may arrive in
		// any completion order, and stdout/stderr order need not match.
		for i := 0; i < len(lines); i += 64 {
			name, _, ok := strings.Cut(lines[i], ":")
			if !ok || seen[name] {
				return false
			}
			seen[name] = true
			for j := 0; j < 64; j++ {
				if lines[i+j] != fmt.Sprintf("%s:%s:%02d:%s", name, stream, j, tail) {
					return false
				}
			}
		}
		for i := 0; i < 8; i++ {
			if !seen[fmt.Sprintf("t%d", i)] {
				return false
			}
		}
		return true
	}
	if o.ExitCode != 0 || !check(o.Stdout, "stdout", "abcdefghijklmnopqrstuvwxyz") || !check(o.Stderr, "stderr", "ABCDEFGHIJKLMNOPQRSTUVWXYZ") {
		return s8Fail("noisy action output missing/interleaved or ambient env visible", 1, o.PeakRSSBytes, o.Duration, o)
	}
	for i := 0; i < 8; i++ {
		b, e := os.ReadFile(filepath.Join(dir, "out", fmt.Sprintf("t%d.txt", i)))
		if e != nil || string(b) != "clean\n" {
			return s8Fail("missing noisy action output", 1, o.PeakRSSBytes, o.Duration, o)
		}
	}
	return CustomRunResult{Passed: true, Duration: o.Duration, PeakRSSBytes: o.PeakRSSBytes, InvocationCount: 1}
}
