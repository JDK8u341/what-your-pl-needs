package harness

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/runner/internal/config"
	"github.com/JDK8u341/what-your-pl-needs/runner/internal/oracle"
	"github.com/JDK8u341/what-your-pl-needs/runner/internal/suites"
)

// TestHelperProcess is a subprocess entrypoint invoked by harness unit tests via os.Executable().
func TestHelperProcess(t *testing.T) {
	if os.Getenv("WYPN_TEST_HELPER") != "1" {
		return
	}
	// Args after "--" are passed directly by our test runner.
	args := os.Args
	idx := -1
	for i, a := range args {
		if a == "--" {
			idx = i + 1
			break
		}
	}
	if idx < 0 || idx >= len(args) {
		os.Exit(0)
	}
	mode := args[idx]
	rest := args[idx+1:]

	switch mode {
	case "noop":
		os.Exit(0)
	case "alloc":
		mb := 24
		if len(rest) > 0 {
			if n, err := strconv.Atoi(rest[0]); err == nil && n > 0 {
				mb = n
			}
		}
		size := mb * 1024 * 1024
		buf := make([]byte, size)
		// Touch every 4 KiB page so OS commits real physical pages into Working Set / RSS.
		var sum byte
		for i := 0; i < size; i += 4096 {
			buf[i] = byte(i)
			sum ^= buf[i]
		}
		fmt.Printf("allocated=%dMB checksum=%d\n", mb, sum)
		os.Exit(0)
	case "echo":
		_, _ = io.Copy(os.Stdout, os.Stdin)
		os.Exit(0)
	case "sleep":
		ms := 5000
		if len(rest) > 0 {
			if n, err := strconv.Atoi(rest[0]); err == nil {
				ms = n
			}
		}
		time.Sleep(time.Duration(ms) * time.Millisecond)
		fmt.Print("slept\n")
		os.Exit(0)
	case "sandbox-check":
		data, err := os.ReadFile(filepath.Join("sub", "data.txt"))
		if err != nil {
			fmt.Fprintf(os.Stderr, "read error: %v\n", err)
			os.Exit(2)
		}
		pathPresent := os.Getenv("PATH") != ""
		fmt.Printf("file=%s custom=%s unset=%q path=%v\n",
			strings.TrimSpace(string(data)),
			os.Getenv("WYPN_CUSTOM"),
			os.Getenv("WYPN_SHOULD_UNSET"),
			pathPresent,
		)
		os.Exit(0)
	case "fail":
		fmt.Fprint(os.Stdout, "wrong-output\n")
		fmt.Fprint(os.Stderr, "diagnostic error detail\n")
		os.Exit(1)
	case "build-copy":
		// Copies self executable to rest[0] and logs rest[1] to WYPN_BUILD_LOG.
		if len(rest) < 2 {
			fmt.Fprintln(os.Stderr, "build-copy requires <dst> <tag>")
			os.Exit(2)
		}
		selfExe, err := os.Executable()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		data, err := os.ReadFile(selfExe)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		if err := os.WriteFile(rest[0], data, 0o755); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		if logPath := os.Getenv("WYPN_BUILD_LOG"); logPath != "" {
			f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
			if err == nil {
				_, _ = fmt.Fprintln(f, rest[1])
				_ = f.Close()
			}
		}
		os.Exit(0)
	default:
		fmt.Fprintf(os.Stderr, "unknown helper mode %q\n", mode)
		os.Exit(2)
	}
}

func helperRunCmd(t *testing.T) []string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	return []string{exe, "-test.run=^TestHelperProcess$", "--"}
}

func TestPeakRSSMeasurement(t *testing.T) {
	baseCmd := helperRunCmd(t)
	env := map[string]string{"WYPN_TEST_HELPER": "1"}

	noopRes := RunProcess(context.Background(), ProcessSpec{
		Argv:    append(append([]string(nil), baseCmd...), "noop"),
		Env:     env,
		Timeout: 10 * time.Second,
	})
	if noopRes.StartErr != nil || noopRes.ExitCode != 0 {
		t.Fatalf("noop failed: err=%v exit=%d stderr=%q", noopRes.StartErr, noopRes.ExitCode, noopRes.Stderr)
	}
	if noopRes.PeakRSSBytes == 0 {
		t.Fatalf("expected non-zero PeakRSSBytes for noop process, got 0")
	}

	allocRes := RunProcess(context.Background(), ProcessSpec{
		Argv:    append(append([]string(nil), baseCmd...), "alloc", "28"),
		Env:     env,
		Timeout: 10 * time.Second,
	})
	if allocRes.StartErr != nil || allocRes.ExitCode != 0 {
		t.Fatalf("alloc failed: err=%v exit=%d stderr=%q", allocRes.StartErr, allocRes.ExitCode, allocRes.Stderr)
	}
	const minExpectedDelta = 16 * 1024 * 1024
	if allocRes.PeakRSSBytes < noopRes.PeakRSSBytes+minExpectedDelta {
		t.Fatalf("expected alloc PeakRSS (%d) >= noop PeakRSS (%d) + %d; stdout=%q",
			allocRes.PeakRSSBytes, noopRes.PeakRSSBytes, minExpectedDelta, allocRes.Stdout)
	}
	t.Logf("Verified real Peak RSS: noop=%.2f MiB, alloc(28MB)=%.2f MiB (delta=%.2f MiB)",
		bytesToMiB(noopRes.PeakRSSBytes),
		bytesToMiB(allocRes.PeakRSSBytes),
		bytesToMiB(allocRes.PeakRSSBytes-noopRes.PeakRSSBytes))
}

func TestTimeoutAndSandboxAndStreaming(t *testing.T) {
	baseCmd := helperRunCmd(t)
	env := map[string]string{"WYPN_TEST_HELPER": "1"}

	// 1. Timeout kills child cleanly.
	start := time.Now()
	tRes := RunProcess(context.Background(), ProcessSpec{
		Argv:    append(append([]string(nil), baseCmd...), "sleep", "10000"),
		Env:     env,
		Timeout: 250 * time.Millisecond,
	})
	elapsed := time.Since(start)
	if !tRes.TimedOut {
		t.Fatalf("expected TimedOut=true, got false (exit=%d)", tRes.ExitCode)
	}
	if elapsed > 4*time.Second {
		t.Fatalf("timeout took too long to terminate child: %s", elapsed)
	}

	// 2. Streaming stdin/stdout works without buffering entire payload in runner.
	const chunks = 128
	chunk := bytes.Repeat([]byte("A"), 4096)
	var readCount int
	sRes := RunProcess(context.Background(), ProcessSpec{
		Argv: append(append([]string(nil), baseCmd...), "echo"),
		Env:  env,
		StdinGen: func(w io.Writer) error {
			for i := 0; i < chunks; i++ {
				if _, err := w.Write(chunk); err != nil {
					return err
				}
			}
			return nil
		},
		StdoutConsumer: func(r io.Reader) error {
			n, err := io.Copy(io.Discard, r)
			readCount = int(n)
			return err
		},
		Timeout: 10 * time.Second,
	})
	if sRes.StartErr != nil || sRes.StdoutErr != nil || sRes.ExitCode != 0 {
		t.Fatalf("streaming failed: start=%v stdout=%v exit=%d", sRes.StartErr, sRes.StdoutErr, sRes.ExitCode)
	}
	if readCount != chunks*len(chunk) {
		t.Fatalf("streamed bytes = %d, want %d", readCount, chunks*len(chunk))
	}

	// 3. Sandbox fixture + env overlay + UnsetEnv + PATH preserved (no anti-cheat stripping).
	t.Setenv("WYPN_SHOULD_UNSET", "must-disappear")
	cfg := &config.Config{
		Language: config.LanguageConfig{Name: "TestHelper"},
		Lifecycle: config.LifecycleConfig{
			RunCmd: baseCmd,
		},
		Env:     map[string]string{"WYPN_TEST_HELPER": "1"},
		BaseDir: t.TempDir(),
	}
	r := NewRunner(cfg, RunOptions{SkipCalibrate: true})
	suite := suites.ChallengeSuite{
		ID: 4, Slug: "sandbox", Stage: 1, HostTier: "L1", HarnessMode: "fs-sandbox",
		Cases: func() []suites.TestCase {
			return []suites.TestCase{{
				Name:     "fixture-read",
				Category: suites.CategorySmoke,
				Argv:     []string{"sandbox-check"},
				Env:      map[string]string{"WYPN_CUSTOM": "hello"},
				UnsetEnv: []string{"WYPN_SHOULD_UNSET"},
				Fixtures: []suites.FixtureFile{
					{RelPath: "sub/data.txt", Content: []byte("fixture-ok\n")},
				},
				Oracle: oracle.ExactBytes{
					Expected: []byte("file=fixture-ok custom=hello unset=\"\" path=true\n"),
					WantExit: 0,
				},
			}}
		},
	}
	cr := r.RunSuite(context.Background(), suite, Baseline{})
	if cr.Status != StatusPass {
		t.Fatalf("sandbox suite failed: %+v", cr)
	}
}

func TestTwoGateEngineCalibrationAndRepro(t *testing.T) {
	baseCmd := helperRunCmd(t)
	reproDir := filepath.Join(t.TempDir(), ".wypn-repro")

	cfg := &config.Config{
		Language: config.LanguageConfig{Name: "TestHelper"},
		Lifecycle: config.LifecycleConfig{
			RunCmd:       baseCmd,
			CalibrateCmd: append(append([]string(nil), baseCmd...), "noop"),
		},
		Env:     map[string]string{"WYPN_TEST_HELPER": "1"},
		BaseDir: t.TempDir(),
	}

	r := NewRunner(cfg, RunOptions{ReproDir: reproDir})
	base, err := r.Calibrate(context.Background())
	if err != nil {
		t.Fatalf("Calibrate failed: %v", err)
	}
	if !base.Calibrated || base.MBaseBytes == 0 || len(base.Samples) != 3 {
		t.Fatalf("unexpected calibration result: %+v", base)
	}

	// Suite 1: Passes Gate 1 and Gate 2 (RSS within ceiling).
	passSuite := suites.ChallengeSuite{
		ID: 1, Slug: "pass-one", Stage: 1, HostTier: "L0", HarnessMode: "cli-stdio",
		Cases: func() []suites.TestCase {
			return []suites.TestCase{
				{
					Name:     "smoke",
					Category: suites.CategorySmoke,
					Argv:     []string{"echo"},
					Stdin:    []byte("hello\n"),
					Oracle:   oracle.ExactBytes{Expected: []byte("hello\n")},
				},
				{
					Name:     "stress-rss-ok",
					Category: suites.CategoryStress,
					Argv:     []string{"noop"},
					Oracle:   oracle.ExactBytes{Expected: nil},
					Stress: &suites.StressSpec{
						MaxWorkingRSSBytes: 32 * 1024 * 1024,
					},
				},
			}
		},
	}
	resPass := r.RunSuite(context.Background(), passSuite, base)
	if resPass.Status != StatusPass || !resPass.Gate1Passed || !resPass.Gate2Passed {
		t.Fatalf("expected PASS, got %+v", resPass)
	}

	// Suite 2: Gate 1 failure writes complete repro bundle.
	failG1Suite := suites.ChallengeSuite{
		ID: 2, Slug: "fail-g1", Stage: 1, HostTier: "L0", HarnessMode: "cli-stdio",
		Cases: func() []suites.TestCase {
			return []suites.TestCase{
				{
					Name:     "bad output/case",
					Category: suites.CategoryConformance,
					Argv:     []string{"fail"},
					Stdin:    []byte("raw-input\x00bytes"),
					Oracle:   oracle.ExactBytes{Expected: []byte("right-output\n"), WantExit: 0},
				},
			}
		},
	}
	resG1 := r.RunSuite(context.Background(), failG1Suite, base)
	if resG1.Status != StatusFailGate1 {
		t.Fatalf("expected FAIL_GATE1, got %s", resG1.Status)
	}
	bundleDir := resG1.Cases[0].ReproDir
	if bundleDir == "" {
		t.Fatal("expected repro bundle dir to be populated")
	}
	for _, fn := range []string{"meta.json", "stdin.bin", "expected.txt", "actual.txt", "stderr.txt"} {
		if _, err := os.Stat(filepath.Join(bundleDir, fn)); err != nil {
			t.Fatalf("missing repro file %s: %v", fn, err)
		}
	}
	stdinSaved, _ := os.ReadFile(filepath.Join(bundleDir, "stdin.bin"))
	if !bytes.Equal(stdinSaved, []byte("raw-input\x00bytes")) {
		t.Fatalf("repro stdin.bin mismatch: %q", stdinSaved)
	}
	var meta ReproMeta
	metaBytes, _ := os.ReadFile(filepath.Join(bundleDir, "meta.json"))
	if err := json.Unmarshal(metaBytes, &meta); err != nil || meta.ChallengeID != 2 || meta.ExitCode != 1 {
		t.Fatalf("unexpected repro meta: %v %+v", err, meta)
	}

	// Suite 3: Gate 1 passes, Gate 2 fails RSS ceiling (alloc 28MB vs 8MB working budget).
	failRSSSuite := suites.ChallengeSuite{
		ID: 3, Slug: "fail-rss", Stage: 1, HostTier: "L0", HarnessMode: "cli-stdio",
		Cases: func() []suites.TestCase {
			return []suites.TestCase{
				{
					Name:     "smoke",
					Category: suites.CategorySmoke,
					Argv:     []string{"noop"},
					Oracle:   oracle.ExactBytes{Expected: nil},
				},
				{
					Name:     "stress-rss-blowup",
					Category: suites.CategoryStress,
					Argv:     []string{"alloc", "28"},
					Oracle:   oracle.CustomFunc{Label: "exit0", Fn: func(a oracle.Actual) oracle.Result { return oracle.Result{Passed: a.ExitCode == 0} }},
					Stress: &suites.StressSpec{
						MaxWorkingRSSBytes: 8 * 1024 * 1024,
					},
				},
			}
		},
	}
	resRSS := r.RunSuite(context.Background(), failRSSSuite, base)
	if resRSS.Status != StatusFailGate2 || !resRSS.Gate1Passed || resRSS.Gate2Passed {
		t.Fatalf("expected FAIL_GATE2 on RSS blowup, got %+v", resRSS)
	}
	if !strings.Contains(resRSS.Cases[1].Message, "peak RSS exceeded ceiling") {
		t.Fatalf("unexpected Gate 2 message: %q", resRSS.Cases[1].Message)
	}

	// Suite 4: Gate 2 fails ScalingRatio (sleep 30ms vs sleep 280ms with rho_max=3.0).
	failScaleSuite := suites.ChallengeSuite{
		ID: 4, Slug: "fail-scale", Stage: 1, HostTier: "L0", HarnessMode: "cli-stdio",
		Cases: func() []suites.TestCase {
			return []suites.TestCase{
				{
					Name:     "smoke",
					Category: suites.CategorySmoke,
					Argv:     []string{"noop"},
					Oracle:   oracle.ExactBytes{Expected: nil},
				},
				{
					Name:     "stress-scaling",
					Category: suites.CategoryStress,
					Argv:     []string{"sleep", "280"},
					Oracle:   oracle.ExactBytes{Expected: []byte("slept\n")},
					Stress: &suites.StressSpec{
						Scaling: &suites.ScalingSpec{
							SmallArgv:       []string{"sleep", "25"},
							SmallOracle:     oracle.ExactBytes{Expected: []byte("slept\n")},
							MaxRatio:        3.0,
							MinBaseDuration: 10 * time.Millisecond,
						},
					},
				},
			}
		},
	}
	resScale := r.RunSuite(context.Background(), failScaleSuite, base)
	if resScale.Status != StatusFailGate2 {
		t.Fatalf("expected FAIL_GATE2 on scaling blowup, got %+v", resScale)
	}
	if !strings.Contains(resScale.Cases[1].Message, "scaling ratio exceeded") {
		t.Fatalf("unexpected scaling message: %q", resScale.Cases[1].Message)
	}

	// SkipStress marks suite as PASS_NO_STRESS.
	rSkip := NewRunner(cfg, RunOptions{SkipStress: true})
	resSkip := rSkip.RunSuite(context.Background(), failRSSSuite, base)
	if resSkip.Status != StatusPassNoStress || !resSkip.Gate2Skipped {
		t.Fatalf("expected PASS_NO_STRESS, got %+v", resSkip)
	}
}

func TestComputeScalingRatio(t *testing.T) {
	// T(N)=15ms, T(10N)=105ms, T_boot=5ms -> (100ms)/(10ms) = 10.0
	r := ComputeScalingRatio(15*time.Millisecond, 105*time.Millisecond, 5*time.Millisecond, 10*time.Millisecond)
	if r < 9.99 || r > 10.01 {
		t.Fatalf("ratio = %f, want 10.0", r)
	}
	// Very fast T(N)=6ms clamped to minBase=10ms -> (50-5)/10 = 4.5
	r = ComputeScalingRatio(6*time.Millisecond, 50*time.Millisecond, 5*time.Millisecond, 10*time.Millisecond)
	if r < 4.49 || r > 4.51 {
		t.Fatalf("clamped ratio = %f, want 4.5", r)
	}
}

func TestCalibrationAutoBuildsID01OnFreshDir(t *testing.T) {
	baseCmd := helperRunCmd(t)

	// Subtest 1: Fresh build_dir with explicit calibrate_cmd + RunAll([#01, #05])
	// verifies #01 is auto-built for calibration and NOT rebuilt a second time during suite #01.
	t.Run("fresh_dir_run_all_caches_build01", func(t *testing.T) {
		workDir := t.TempDir()
		buildLog := filepath.Join(workDir, "builds.log")
		cfg := &config.Config{
			Language: config.LanguageConfig{Name: "FreshPL"},
			Lifecycle: config.LifecycleConfig{
				BuildCmd:     append(append([]string(nil), baseCmd...), "build-copy", "{build_dir}/{id}-{slug}{exe}", "{id}-{slug}"),
				RunCmd:       []string{"{build_dir}/{id}-{slug}{exe}", "-test.run=^TestHelperProcess$", "--"},
				BuildDir:     ".wypn-build",
				CalibrateCmd: []string{"{build_dir}/01-mininl{exe}", "-test.run=^TestHelperProcess$", "--", "noop"},
			},
			Env: map[string]string{
				"WYPN_TEST_HELPER": "1",
				"WYPN_BUILD_LOG":   buildLog,
			},
			BaseDir: workDir,
		}

		// Ensure build_dir does NOT exist before running.
		if _, err := os.Stat(cfg.ResolvedBuildDir()); !os.IsNotExist(err) {
			t.Fatalf("expected fresh non-existent build_dir")
		}

		s1 := suites.ChallengeSuite{
			ID: 1, Slug: "mininl", Stage: 1, HostTier: "L0", HarnessMode: "cli-stdio",
			Cases: func() []suites.TestCase {
				return []suites.TestCase{{
					Name: "echo", Category: suites.CategorySmoke, Argv: []string{"echo"},
					Stdin: []byte("ok\n"), Oracle: oracle.ExactBytes{Expected: []byte("ok\n")},
				}}
			},
		}
		s5 := suites.ChallengeSuite{
			ID: 5, Slug: "freqcount", Stage: 1, HostTier: "L1", HarnessMode: "cli-stdio",
			Cases: func() []suites.TestCase {
				return []suites.TestCase{{
					Name: "echo", Category: suites.CategorySmoke, Argv: []string{"echo"},
					Stdin: []byte("five\n"), Oracle: oracle.ExactBytes{Expected: []byte("five\n")},
				}}
			},
		}

		runner := NewRunner(cfg, RunOptions{})
		res := runner.RunAll(context.Background(), []suites.ChallengeSuite{s1, s5})
		if !res.Baseline.Calibrated || res.Baseline.MBaseBytes == 0 {
			t.Fatalf("expected successful calibration on fresh build_dir, got %+v", res.Baseline)
		}
		if len(res.Challenges) != 2 || res.Challenges[0].Status != StatusPass || res.Challenges[1].Status != StatusPass {
			t.Fatalf("expected both challenges to PASS, got %+v", res.Challenges)
		}

		logBytes, err := os.ReadFile(buildLog)
		if err != nil {
			t.Fatalf("read build log: %v", err)
		}
		lines := strings.Fields(string(logBytes))
		if len(lines) != 2 || lines[0] != "01-mininl" || lines[1] != "05-freqcount" {
			t.Fatalf("expected #01 built once and #05 built once, got build log: %v", lines)
		}
	})

	// Subtest 2: Targeted run `wypn test 5` on fresh build_dir auto-builds #01 for calibration then builds #05.
	t.Run("fresh_dir_targeted_test_05", func(t *testing.T) {
		workDir := t.TempDir()
		buildLog := filepath.Join(workDir, "builds.log")
		cfg := &config.Config{
			Language: config.LanguageConfig{Name: "FreshPL"},
			Lifecycle: config.LifecycleConfig{
				BuildCmd:     append(append([]string(nil), baseCmd...), "build-copy", "{build_dir}/{id}-{slug}{exe}", "{id}-{slug}"),
				RunCmd:       []string{"{build_dir}/{id}-{slug}{exe}", "-test.run=^TestHelperProcess$", "--"},
				BuildDir:     ".wypn-build",
				CalibrateCmd: []string{"{build_dir}/01-mininl{exe}", "-test.run=^TestHelperProcess$", "--", "noop"},
			},
			Env: map[string]string{
				"WYPN_TEST_HELPER": "1",
				"WYPN_BUILD_LOG":   buildLog,
			},
			BaseDir: workDir,
		}

		s5 := suites.ChallengeSuite{
			ID: 5, Slug: "freqcount", Stage: 1, HostTier: "L1", HarnessMode: "cli-stdio",
			Cases: func() []suites.TestCase {
				return []suites.TestCase{{
					Name: "echo", Category: suites.CategorySmoke, Argv: []string{"echo"},
					Stdin: []byte("target\n"), Oracle: oracle.ExactBytes{Expected: []byte("target\n")},
				}}
			},
		}

		runner := NewRunner(cfg, RunOptions{})
		res := runner.RunAll(context.Background(), []suites.ChallengeSuite{s5})
		if !res.Baseline.Calibrated || res.Baseline.MBaseBytes == 0 {
			t.Fatalf("expected successful calibration for targeted #05 run, got %+v", res.Baseline)
		}
		if len(res.Challenges) != 1 || res.Challenges[0].Status != StatusPass {
			t.Fatalf("expected #05 PASS, got %+v", res.Challenges)
		}
	})
}
