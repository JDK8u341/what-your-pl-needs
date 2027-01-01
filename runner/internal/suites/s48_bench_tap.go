package suites

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func suite48BenchTap() ChallengeSuite {
	return ChallengeSuite{
		ID:              48,
		Slug:            "bench-tap",
		Title:           "Subprocess Test & Statistical Benchmark Runner",
		Stage:           5,
		HostTier:        "L2+L3",
		HarnessMode:     "fs-sandbox+cli-stdio",
		DesignPressures: []string{"DP-07", "DP-14", "DP-15"},
		Reuses:          []int{6, 9, 10, 11, 12, 13, 17, 20, 31, 41, 45},
		Cases:           buildCases48BenchTap,
	}
}

const benchHelperC = `
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#ifdef _WIN32
#include <windows.h>
#include <io.h>
#include <fcntl.h>
static void sleep_ms(int ms) { Sleep((DWORD)ms); }
#else
#include <unistd.h>
static void sleep_ms(int ms) { usleep((useconds_t)ms * 1000); }
#endif

int main(int argc, char **argv) {
#ifdef _WIN32
    _setmode(_fileno(stdout), _O_BINARY);
    _setmode(_fileno(stderr), _O_BINARY);
#endif
    if (argc < 2) return 2;
    if (strcmp(argv[1], "tap_ok") == 0) {
        printf("TAP version 14\n1..2\nok 1 - alpha\nok 2 - beta\n");
        return 0;
    }
    if (strcmp(argv[1], "tap_skip") == 0) {
        printf("TAP version 14\n1..1\nok 1 - optional # SKIP disabled\n");
        return 0;
    }
    if (strcmp(argv[1], "exit_fail") == 0) {
        printf("failed assertion\n");
        return 1;
    }
    if (strcmp(argv[1], "exit_crash") == 0) {
        return 139;
    }
    if (strcmp(argv[1], "xml_chars") == 0) {
        printf("bad <tag> & \"quote\" 'apos' here\n");
        return 1;
    }
    if (strcmp(argv[1], "heavy") == 0) {
        char b[8192]; memset(b,'x',sizeof(b));
        for (int i=0;i<16;i++) { if(fwrite(b,1,sizeof(b),stdout)!=sizeof(b) || fwrite(b,1,sizeof(b),stderr)!=sizeof(b)) return 3; }
        return 0;
    }
    if (strcmp(argv[1], "spin") == 0) {
        while (1) { sleep_ms(100); }
        return 0;
    }
    if (strcmp(argv[1], "count_run") == 0 && argc >= 3) {
        int c = 0;
        FILE *f = fopen(argv[2], "rb");
        if (f) { fscanf(f, "%d", &c); fclose(f); }
        c++;
        f = fopen(argv[2], "wb");
        if (f) { fprintf(f, "%d", c); fclose(f); }
        return 0;
    }
    return 2;
}
`

func buildBenchHelper(ctx CustomRunContext) (string, error) {
	return ctx.BuildCFixtureExec("bt_helper", map[string][]byte{
		"main.c": []byte(benchHelperC),
	})
}

func buildCases48BenchTap() []TestCase {
	return []TestCase{
		{
			Name:     "mixed_6_case_suite_and_junit_xml",
			Category: CategorySmoke,
			Sandbox:  true,
			Timeout:  20 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				helper, err := buildBenchHelper(ctx)
				if err != nil {
					return CustomRunResult{Passed: false, Message: err.Error()}
				}
				h := tomlEscPath(helper)
				suitePath := filepath.Join(ctx.WorkDir, "suite.toml")
				junitPath := filepath.Join(ctx.WorkDir, "junit.xml")
				suiteTOML := fmt.Sprintf(`
timeout_ms = 200
[[tests]]
name = "t_tap_pass"
cmd = ["%s", "tap_ok"]
mode = "tap"

[[tests]]
name = "t_tap_skip"
cmd = ["%s", "tap_skip"]
mode = "tap"

[[tests]]
name = "t_exit_fail"
cmd = ["%s", "exit_fail"]
mode = "exit"

[[tests]]
name = "t_crash"
cmd = ["%s", "exit_crash"]
mode = "exit"

[[tests]]
name = "t_xml_chars"
cmd = ["%s", "xml_chars"]
mode = "exit"

[[tests]]
name = "t_timeout"
cmd = ["%s", "spin"]
mode = "exit"
`, h, h, h, h, h, h)
				_ = os.WriteFile(suitePath, []byte(suiteTOML), 0o644)

				res := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "test", "--suite", suitePath, "--junit", junitPath, "--json"), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
				if res.ExitCode != 1 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("expected exit 1, got %d out=%s err=%s", res.ExitCode, res.Stdout, res.Stderr)}
				}
				var m map[string]any
				if err := json.Unmarshal(res.Stdout, &m); err != nil {
					return CustomRunResult{Passed: false, Message: err.Error()}
				}
				if int(m["total"].(float64)) != 6 || int(m["passed"].(float64)) != 1 || int(m["skipped"].(float64)) != 1 ||
					int(m["failed"].(float64)) != 2 || int(m["timeout"].(float64)) != 1 || int(m["crashed"].(float64)) != 1 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("unexpected suite counts: %v", m)}
				}

				xmlBytes, err := os.ReadFile(junitPath)
				if err != nil {
					return CustomRunResult{Passed: false, Message: err.Error()}
				}
				var parsed struct {
					XMLName xml.Name `xml:"testsuite"`
					Tests   int      `xml:"tests,attr"`
				}
				if err := xml.Unmarshal(xmlBytes, &parsed); err != nil || parsed.Tests != 6 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("invalid JUnit XML: err=%v xml=%s", err, xmlBytes)}
				}
				return CustomRunResult{Passed: true, Duration: res.Duration, PeakRSSBytes: res.PeakRSSBytes}
			},
		},
		{
			Name:     "bench_samples_json_quantiles_and_iqr",
			Category: CategoryConformance,
			Sandbox:  true,
			Timeout:  10 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				samplesP := filepath.Join(ctx.WorkDir, "samples.json")
				_ = os.WriteFile(samplesP, []byte(`{"samples_us":[10,12,11,13,12,14,100]}`), 0o644)
				res := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "bench", "--samples-json", samplesP), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
				if res.ExitCode != 0 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("bench exit=%d err=%s", res.ExitCode, res.Stderr)}
				}
				var m map[string]any
				_ = json.Unmarshal(res.Stdout, &m)
				// Sorted: [10, 11, 12, 12, 13, 14, 100]
				// Q1 (p=0.25, idx=1.5) = 11.5, Median (p=0.5, idx=3) = 12, Q3 (p=0.75, idx=4.5) = 13.5, IQR = 2.0
				// Upper fence = 13.5 + 3.0 = 16.5 -> 100 is 1 outlier! Filtered mean = (10+11+12+12+13+14)/6 = 12.0
				// Raw mean = 172/7 = 24.571428571428573, sample stddev = 33.2959314
				// p95 (idx=0.95*6=5.7) = 14*0.3 + 100*0.7 = 74.2
				if int(m["outliers"].(float64)) != 1 || int(m["filtered_count"].(float64)) != 6 ||
					math.Abs(m["median_us"].(float64)-12.0) > 1e-6 ||
					math.Abs(m["iqr_us"].(float64)-2.0) > 1e-6 ||
					math.Abs(m["filtered_mean_us"].(float64)-12.0) > 1e-6 ||
					math.Abs(m["mean_us"].(float64)-172.0/7.0) > 1e-6 ||
					math.Abs(m["p95_us"].(float64)-74.2) > 1e-6 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("stats mismatch: %v", m)}
				}
				return CustomRunResult{Passed: true, Duration: res.Duration}
			},
		},
		{
			Name:     "bench_regression_threshold_fail",
			Category: CategoryConformance,
			Sandbox:  true,
			Timeout:  10 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				baseP := filepath.Join(ctx.WorkDir, "base.json")
				_ = os.WriteFile(baseP, []byte(`{"median_us":100.0}`), 0o644)
				okP := filepath.Join(ctx.WorkDir, "ok.json")
				_ = os.WriteFile(okP, []byte(`{"samples_us":[105,105,105]}`), 0o644)
				badP := filepath.Join(ctx.WorkDir, "bad.json")
				_ = os.WriteFile(badP, []byte(`{"samples_us":[120,120,120]}`), 0o644)

				r1 := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "bench", "--samples-json", okP, "--baseline", baseP, "--fail-on-regression", "10.0"), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
				if r1.ExitCode != 0 || !strings.Contains(string(r1.Stdout), `"regressed":false`) {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("+5%% should pass: code=%d out=%s", r1.ExitCode, r1.Stdout)}
				}
				r2 := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "bench", "--samples-json", badP, "--baseline", baseP, "--fail-on-regression", "10.0"), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
				if r2.ExitCode != 1 || !strings.Contains(string(r2.Stdout), `"regressed":true`) {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("+20%% should fail exit 1: code=%d out=%s", r2.ExitCode, r2.Stdout)}
				}
				return CustomRunResult{Passed: true, Duration: r1.Duration + r2.Duration}
			},
		},
		{
			Name:     "bench_live_warmup_and_iters",
			Category: CategoryConformance,
			Sandbox:  true,
			Timeout:  15 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				helper, err := buildBenchHelper(ctx)
				if err != nil {
					return CustomRunResult{Passed: false, Message: err.Error()}
				}
				cntP := filepath.Join(ctx.WorkDir, "run.count")
				res := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "bench", "--warmup", "2", "--iters", "5", "--", helper, "count_run", cntP), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
				if res.ExitCode != 0 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("live bench failed: %s", res.Stderr)}
				}
				rawCnt, _ := os.ReadFile(cntP)
				if strings.TrimSpace(string(rawCnt)) != "7" {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("expected 7 executions (2+5), got %q", string(rawCnt))}
				}
				return CustomRunResult{Passed: true, Duration: res.Duration, PeakRSSBytes: res.PeakRSSBytes}
			},
		},
		{
			Name:     "invalid_suite_and_cli_errors",
			Category: CategoryAdversarial,
			Sandbox:  true,
			Timeout:  10 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				badTOML := filepath.Join(ctx.WorkDir, "bad.toml")
				_ = os.WriteFile(badTOML, []byte(`not valid = [toml`), 0o644)
				r1 := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "test", "--suite", badTOML), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
				if r1.ExitCode != 1 || len(bytes.TrimSpace(r1.Stderr)) == 0 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("bad TOML expected exit 1, got %d", r1.ExitCode)}
				}
				r2 := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "bench", "--iters", "-3", "--", "noop"), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
				if r2.ExitCode != 2 || len(bytes.TrimSpace(r2.Stderr)) == 0 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("negative iters expected exit 2, got %d", r2.ExitCode)}
				}
				r3 := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "bench"), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
				if r3.ExitCode != 2 || len(bytes.TrimSpace(r3.Stderr)) == 0 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("missing cmd expected exit 2, got %d", r3.ExitCode)}
				}
				return CustomRunResult{Passed: true, Duration: r1.Duration + r2.Duration + r3.Duration}
			},
		},
		{
			Name:     "stress_suite_50_mixed_processes",
			Category: CategoryStress,
			Sandbox:  true,
			Timeout:  45 * time.Second,
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 32 << 20,
				Scaling: &ScalingSpec{
					MaxRatio:       25.0,
					SmallCustomRun: makeBenchSuiteScalingRun(5),
				},
			},
			CustomRun: makeBenchSuiteScalingRun(50),
		},
	}
}

func makeBenchSuiteScalingRun(n int) func(CustomRunContext) CustomRunResult {
	return func(ctx CustomRunContext) CustomRunResult {
		helper, err := buildBenchHelper(ctx)
		if err != nil {
			return CustomRunResult{Passed: false, Message: err.Error()}
		}
		h := tomlEscPath(helper)
		var b strings.Builder
		b.WriteString("timeout_ms = 300\n")
		modes := []string{"tap_ok", "tap_skip", "xml_chars", "spin", "heavy"}
		want := make(map[string]string, n)
		for i := 0; i < n; i++ {
			name := fmt.Sprintf("case_%03d", i)
			mode := "exit"
			if i%5 < 2 {
				mode = "tap"
			}
			want[name] = []string{"passed", "skipped", "failed", "timeout", "passed"}[i%5]
			fmt.Fprintf(&b, "[[tests]]\nname = %q\ncmd = [\"%s\", %q]\nmode = %q\n\n", name, h, modes[i%5], mode)
		}
		suiteP := filepath.Join(ctx.WorkDir, fmt.Sprintf("s_%d.toml", n))
		junitP := filepath.Join(ctx.WorkDir, fmt.Sprintf("j_%d.xml", n))
		_ = os.WriteFile(suiteP, []byte(b.String()), 0o644)

		res := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "test", "--suite", suiteP, "--junit", junitP, "--json"), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
		if res.ExitCode != 1 {
			return CustomRunResult{Passed: false, Message: fmt.Sprintf("expected exit 1 (xml_chars fails), got %d stderr=%s", res.ExitCode, res.Stderr), ExitCode: res.ExitCode, Duration: res.Duration, PeakRSSBytes: res.PeakRSSBytes}
		}
		xmlB, _ := os.ReadFile(junitP)
		if err := verifyBenchSuiteReports(res.Stdout, xmlB, want); err != nil {
			return CustomRunResult{Message: err.Error()}
		}
		return CustomRunResult{Passed: true, ExitCode: 1, Duration: res.Duration, PeakRSSBytes: res.PeakRSSBytes}
	}
}

func verifyBenchSuiteReports(data, doc []byte, want map[string]string) error {
	var rep struct {
		Total, Passed, Failed, Skipped, Timeout, Crashed *int
		Cases                                            []struct {
			Name, Status string
			Code         *int     `json:"exit_code"`
			Duration     *float64 `json:"duration_ms"`
		}
	}
	counts := map[string]int{}
	for _, status := range want {
		counts[status]++
	}
	if err := json.Unmarshal(data, &rep); err != nil {
		return err
	}
	eq := func(p *int, n int) bool { return p != nil && *p == n }
	if !eq(rep.Total, len(want)) || !eq(rep.Passed, counts["passed"]) || !eq(rep.Failed, counts["failed"]) || !eq(rep.Skipped, counts["skipped"]) || !eq(rep.Timeout, counts["timeout"]) || !eq(rep.Crashed, counts["crashed"]) || len(rep.Cases) != len(want) {
		return fmt.Errorf("wrong JSON case counts")
	}
	seen := map[string]bool{}
	for _, c := range rep.Cases {
		st, ok := want[c.Name]
		if !ok || seen[c.Name] || c.Status != st || c.Code == nil || c.Duration == nil || *c.Duration < 0 {
			return fmt.Errorf("wrong case report for %q", c.Name)
		}
		seen[c.Name] = true
	}
	var x struct {
		XMLName xml.Name `xml:"testsuite"`
		Tests   *int     `xml:"tests,attr"`
		Fails   *int     `xml:"failures,attr"`
		Errors  *int     `xml:"errors,attr"`
		Skips   *int     `xml:"skipped,attr"`
		Cases   []struct {
			Name    string    `xml:"name,attr"`
			Time    *float64  `xml:"time,attr"`
			Failure *struct{} `xml:"failure"`
			Error   *struct{} `xml:"error"`
			Skip    *struct{} `xml:"skipped"`
		} `xml:"testcase"`
	}
	if err := xml.Unmarshal(doc, &x); err != nil {
		return err
	}
	if !eq(x.Tests, len(want)) || !eq(x.Fails, counts["failed"]) || !eq(x.Errors, counts["crashed"]+counts["timeout"]) || !eq(x.Skips, counts["skipped"]) || len(x.Cases) != len(want) {
		return fmt.Errorf("wrong JUnit case counts")
	}
	seen = map[string]bool{}
	for _, c := range x.Cases {
		st, ok := want[c.Name]
		if !ok || seen[c.Name] || c.Time == nil || *c.Time < 0 || (c.Failure != nil) != (st == "failed") || (c.Skip != nil) != (st == "skipped") || (c.Error != nil) != (st == "timeout" || st == "crashed") {
			return fmt.Errorf("incorrect JUnit case %q", c.Name)
		}
		seen[c.Name] = true
	}
	return nil
}
