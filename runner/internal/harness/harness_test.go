package harness

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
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
	case "spawn-orphan-child":
		// Spawns a descendant holding inherited stdout/stderr for <ms>, waits until it writes <pidFile>,
		// then exits immediately with code 0!
		if len(rest) < 3 {
			os.Exit(2)
		}
		selfExe, err := os.Executable()
		if err != nil {
			os.Exit(1)
		}
		child := exec.Command(selfExe, "-test.run=^TestHelperProcess$", "--", "sleep-with-pid", rest[0], rest[1], rest[2])
		child.Env = os.Environ()
		child.Stdout = os.Stdout
		child.Stderr = os.Stderr
		if err := child.Start(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		// Wait briefly until child has written its PID file so the test can assert child termination.
		for i := 0; i < 100; i++ {
			if _, err := os.Stat(rest[1]); err == nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		os.Exit(0)
	case "sleep-with-pid":
		if len(rest) < 3 {
			os.Exit(2)
		}
		ms, _ := strconv.Atoi(rest[0])
		_ = os.WriteFile(rest[1], []byte(strconv.Itoa(os.Getpid())+"\n"), 0o644)
		time.Sleep(time.Duration(ms) * time.Millisecond)
		_ = os.WriteFile(rest[2], []byte("survived\n"), 0o644)
		fmt.Print("child-done\n")
		os.Exit(0)
	case "retry-spike-rss":
		// Args: <counterFile> <allocMBOnRetry> <firstSleepMs>
		// Attempt 1: sleeps firstSleepMs without allocating (triggers scaling retry!).
		// Attempt 2+: allocates & touches allocMBOnRetry MiB and exits quickly.
		if len(rest) < 3 {
			os.Exit(2)
		}
		counterFile := rest[0]
		allocMB, _ := strconv.Atoi(rest[1])
		firstSleepMs, _ := strconv.Atoi(rest[2])
		count := 0
		if b, err := os.ReadFile(counterFile); err == nil {
			count, _ = strconv.Atoi(strings.TrimSpace(string(b)))
		}
		count++
		_ = os.WriteFile(counterFile, []byte(strconv.Itoa(count)), 0o644)
		if count == 1 {
			time.Sleep(time.Duration(firstSleepMs) * time.Millisecond)
			fmt.Print("ok\n")
			os.Exit(0)
		}
		size := allocMB * 1024 * 1024
		buf := make([]byte, size)
		var sum byte
		for i := 0; i < size; i += 4096 {
			buf[i] = byte(i)
			sum ^= buf[i]
		}
		fmt.Printf("ok\n")
		_ = sum
		os.Exit(0)
	case "interp-run":
		// Simulates an interpreter: rest[0]=<scriptPath> (anchored via {workdir}), rest[1]=<relativeFixture>.
		if len(rest) < 2 {
			fmt.Fprintln(os.Stderr, "interp-run requires <script> <file>")
			os.Exit(2)
		}
		sData, err := os.ReadFile(rest[0])
		if err != nil {
			fmt.Fprintf(os.Stderr, "read script %q: %v\n", rest[0], err)
			os.Exit(1)
		}
		fData, err := os.ReadFile(rest[1])
		if err != nil {
			fmt.Fprintf(os.Stderr, "read fixture %q: %v\n", rest[1], err)
			os.Exit(1)
		}
		fmt.Printf("script=%s data=%s\n", strings.TrimSpace(string(sData)), strings.TrimSpace(string(fData)))
		os.Exit(0)
	case "sandbox-stdin-check":
		// Reads fixture input.dat from cwd and stdin; prints deterministic summary.
		// If rest[0] == "fail", exits 1 with stderr diagnostic.
		fData, err := os.ReadFile("input.dat")
		if err != nil {
			fmt.Fprintf(os.Stderr, "missing input.dat: %v\n", err)
			os.Exit(2)
		}
		inData, _ := io.ReadAll(os.Stdin)
		fmt.Printf("file=%s stdin=%s\n", strings.TrimSpace(string(fData)), strings.TrimSpace(string(inData)))
		if len(rest) > 0 && rest[0] == "fail" {
			fmt.Fprint(os.Stderr, "subcall-sandbox-failure\n")
			os.Exit(1)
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

// TestGate2SubcallAccountingSharedDeadlineAndRetryRSS verifies all parts of Issue #2:
// (a) secondary act.Invoke RSS spike exceeds limit -> MUST FAIL Gate 2;
// (b) scaling retry RSS spike exceeds limit -> MUST FAIL Gate 2;
// (c) primary + act.Invoke combined exceed shared case timeout -> MUST timeout;
// (d) ComputeScalingRatioWithInvocations subtracts InvocationCount * T_boot cleanly.
func TestGate2SubcallAccountingSharedDeadlineAndRetryRSS(t *testing.T) {
	baseCmd := helperRunCmd(t)
	cfg := &config.Config{
		Language:  config.LanguageConfig{Name: "TestHelper"},
		Lifecycle: config.LifecycleConfig{RunCmd: baseCmd},
		Env:       map[string]string{"WYPN_TEST_HELPER": "1"},
		BaseDir:   t.TempDir(),
	}
	r := NewRunner(cfg, RunOptions{SkipCalibrate: true, ReproDir: filepath.Join(t.TempDir(), ".repro")})
	zeroBase := Baseline{} // M_base=0 so alloc 48MB clearly exceeds 32 MiB

	t.Run("subcall_rss_blowup_fails_gate2", func(t *testing.T) {
		s := suites.ChallengeSuite{
			ID: 30, Slug: "subcall-rss", Stage: 3, HostTier: "L2", HarnessMode: "cli-stdio",
			Cases: func() []suites.TestCase {
				return []suites.TestCase{
					{Name: "smoke", Category: suites.CategorySmoke, Argv: []string{"noop"}, Oracle: oracle.ExactBytes{Expected: nil}},
					{
						Name:     "stress-compound-rss",
						Category: suites.CategoryStress,
						Argv:     []string{"noop"},
						Timeout:  15 * time.Second,
						Oracle: oracle.CustomFunc{
							Label: "InvokeAlloc48",
							Fn: func(act oracle.Actual) oracle.Result {
								sub, err := act.Invoke([]string{"alloc", "48"}, nil)
								if err != nil || sub.ExitCode != 0 {
									return oracle.Result{Passed: false, Message: fmt.Sprintf("subcall err=%v exit=%d", err, sub.ExitCode)}
								}
								return oracle.Result{Passed: true, Message: "ok"}
							},
						},
						Stress: &suites.StressSpec{
							MaxWorkingRSSBytes: 32 * 1024 * 1024,
						},
					},
				}
			},
		}
		cr := r.RunSuite(context.Background(), s, zeroBase)
		if cr.Status != StatusFailGate2 {
			t.Fatalf("expected FAIL_GATE2 when act.Invoke allocates 48MB under 32MB ceiling, got %s (%+v)", cr.Status, cr.Cases)
		}
		sc := cr.Cases[1]
		if !strings.Contains(sc.Message, "peak RSS exceeded ceiling") {
			t.Fatalf("expected RSS ceiling message, got %q", sc.Message)
		}
		if sc.InvocationCount != 2 {
			t.Fatalf("InvocationCount = %d, want 2", sc.InvocationCount)
		}
		if sc.PeakRSSBytes < 40*1024*1024 {
			t.Fatalf("PeakRSSBytes = %d, want >= 40 MiB from secondary act.Invoke", sc.PeakRSSBytes)
		}
	})

	t.Run("scaling_retry_rss_spike_fails_gate2", func(t *testing.T) {
		counterFile := filepath.Join(t.TempDir(), "retry.cnt")
		s := suites.ChallengeSuite{
			ID: 30, Slug: "retry-rss", Stage: 3, HostTier: "L2", HarnessMode: "cli-stdio",
			Cases: func() []suites.TestCase {
				return []suites.TestCase{
					{Name: "smoke", Category: suites.CategorySmoke, Argv: []string{"noop"}, Oracle: oracle.ExactBytes{Expected: nil}},
					{
						Name:     "stress-retry-rss",
						Category: suites.CategoryStress,
						Argv:     []string{"retry-spike-rss", counterFile, "48", "180"},
						Timeout:  15 * time.Second,
						Oracle:   oracle.ExactBytes{Expected: []byte("ok\n")},
						Stress: &suites.StressSpec{
							MaxWorkingRSSBytes: 32 * 1024 * 1024,
							Scaling: &suites.ScalingSpec{
								SmallArgv:       []string{"sleep", "20"},
								SmallOracle:     oracle.ExactBytes{Expected: []byte("slept\n")},
								MaxRatio:        3.0, // Attempt 1 (180ms/20ms=9 > 3) triggers retries; retries spike RSS to 48MB!
								MinBaseDuration: 10 * time.Millisecond,
							},
						},
					},
				}
			},
		}
		cr := r.RunSuite(context.Background(), s, zeroBase)
		if cr.Status != StatusFailGate2 {
			t.Fatalf("expected FAIL_GATE2 when scaling retry spikes RSS above 32 MiB, got %s (%+v)", cr.Status, cr.Cases)
		}
		if !strings.Contains(cr.Cases[1].Message, "peak RSS exceeded ceiling") {
			t.Fatalf("expected RSS ceiling failure after retry, got %q", cr.Cases[1].Message)
		}
	})

	t.Run("shared_deadline_across_primary_and_subcall", func(t *testing.T) {
		s := suites.ChallengeSuite{
			ID: 30, Slug: "shared-deadline", Stage: 3, HostTier: "L2", HarnessMode: "cli-stdio",
			Cases: func() []suites.TestCase {
				return []suites.TestCase{
					{
						Name:     "combined-timeout",
						Category: suites.CategorySmoke,
						Argv:     []string{"sleep", "500"},
						Timeout:  800 * time.Millisecond,
						Oracle: oracle.CustomFunc{
							Label: "SecondSleepExceedsRemaining",
							Fn: func(act oracle.Actual) oracle.Result {
								// Remaining budget is ~300ms; sleeping 1500ms MUST hit the shared deadline!
								_, err := act.Invoke([]string{"sleep", "1500"}, nil)
								if err != nil {
									return oracle.Result{Passed: false, Message: err.Error()}
								}
								return oracle.Result{Passed: true, Message: "unexpectedly succeeded"}
							},
						},
					},
				}
			},
		}
		start := time.Now()
		cr := r.RunSuite(context.Background(), s, zeroBase)
		elapsed := time.Since(start)
		if cr.Status != StatusFailGate1 || !cr.Cases[0].TimedOut {
			t.Fatalf("expected shared deadline timeout, got status=%s timedOut=%v msg=%q",
				cr.Status, cr.Cases[0].TimedOut, cr.Cases[0].Message)
		}
		if elapsed > 2*time.Second {
			t.Fatalf("shared deadline took too long: %s", elapsed)
		}
	})

	t.Run("scaling_ratio_with_invocations", func(t *testing.T) {
		// 2 invocations each, T_boot=10ms:
		// T(N)=40ms -> net=40-20=20ms; T(10N)=220ms -> net=220-20=200ms -> ratio=10.0
		got := ComputeScalingRatioWithInvocations(40*time.Millisecond, 2, 220*time.Millisecond, 2, 10*time.Millisecond, 10*time.Millisecond)
		if got < 9.99 || got > 10.01 {
			t.Fatalf("ComputeScalingRatioWithInvocations = %f, want 10.0", got)
		}
	})
}

// TestGate1EnforcesMaxWorkingRSSBytes verifies Issue #9:
// A Gate 1 case (e.g., adversarial decompression/length bomb) that returns the expected exit code
// and stdout MUST STILL FAIL Gate 1 if its PeakRSS exceeds M_base + MaxWorkingRSSBytes.
func TestGate1EnforcesMaxWorkingRSSBytes(t *testing.T) {
	baseCmd := helperRunCmd(t)
	reproDir := filepath.Join(t.TempDir(), ".wypn-repro")
	cfg := &config.Config{
		Language:  config.LanguageConfig{Name: "TestHelper"},
		Lifecycle: config.LifecycleConfig{RunCmd: baseCmd},
		Env:       map[string]string{"WYPN_TEST_HELPER": "1"},
		BaseDir:   t.TempDir(),
	}
	r := NewRunner(cfg, RunOptions{ReproDir: reproDir})
	base, err := r.Calibrate(context.Background())
	if err != nil {
		t.Fatalf("Calibrate: %v", err)
	}

	s := suites.ChallengeSuite{
		ID: 27, Slug: "bomb-rss", Stage: 3, HostTier: "L1", HarnessMode: "fs-sandbox",
		Cases: func() []suites.TestCase {
			return []suites.TestCase{
				{
					Name:               "adversarial_bomb_over_budget",
					Category:           suites.CategoryAdversarial,
					Argv:               []string{"alloc", "28"},
					MaxWorkingRSSBytes: 8 * 1024 * 1024,
					Oracle: oracle.CustomFunc{
						Label: "CorrectExitAndStdout",
						Fn: func(act oracle.Actual) oracle.Result {
							if act.ExitCode == 0 && strings.HasPrefix(string(act.Stdout), "allocated=28MB") {
								return oracle.Result{Passed: true, Message: "ok"}
							}
							return oracle.Result{Passed: false, Message: "unexpected output"}
						},
					},
				},
			}
		},
	}

	cr := r.RunSuite(context.Background(), s, base)
	if cr.Status != StatusFailGate1 || cr.Gate1Passed {
		t.Fatalf("expected Gate 1 FAIL on RSS ceiling breach, got status=%s gate1=%v (%+v)", cr.Status, cr.Gate1Passed, cr.Cases)
	}
	if !strings.Contains(cr.Cases[0].Message, "peak RSS exceeded ceiling") {
		t.Fatalf("expected peak RSS failure message, got %q", cr.Cases[0].Message)
	}
	if cr.Cases[0].ReproDir == "" {
		t.Fatalf("expected repro bundle to be written on Gate 1 RSS failure")
	}
}

// TestInterpreterWorkdirScriptInSandbox verifies Issue #10:
// An interpreter run_cmd using "{workdir}/scripts/{id}-{slug}.script" resolves the script from
// the project root while challenge relative fixture paths (bin.dat) still resolve inside fs-sandbox.
func TestInterpreterWorkdirScriptInSandbox(t *testing.T) {
	baseCmd := helperRunCmd(t)
	projectRoot := t.TempDir()
	scriptPath := filepath.Join(projectRoot, "scripts", "04-headtail.script")
	if err := os.MkdirAll(filepath.Dir(scriptPath), 0o755); err != nil {
		t.Fatalf("mkdir scripts: %v", err)
	}
	if err := os.WriteFile(scriptPath, []byte("headtail-vm-v1\n"), 0o644); err != nil {
		t.Fatalf("write script: %v", err)
	}

	cfg := &config.Config{
		Language: config.LanguageConfig{Name: "InterpPL"},
		Lifecycle: config.LifecycleConfig{
			RunCmd: append(append([]string(nil), baseCmd...), "interp-run", "{workdir}/scripts/{id}-{slug}.script"),
		},
		Env:     map[string]string{"WYPN_TEST_HELPER": "1"},
		BaseDir: projectRoot,
	}
	r := NewRunner(cfg, RunOptions{SkipCalibrate: true})
	s := suites.ChallengeSuite{
		ID: 4, Slug: "headtail", Stage: 1, HostTier: "L1", HarnessMode: "fs-sandbox",
		Cases: func() []suites.TestCase {
			return []suites.TestCase{
				{
					Name:     "sandbox_fixture_with_workdir_script",
					Category: suites.CategorySmoke,
					Argv:     []string{"bin.dat"},
					Fixtures: []suites.FixtureFile{
						{RelPath: "bin.dat", Content: []byte("sandbox-payload-42\n")},
					},
					Oracle: oracle.ExactBytes{
						Expected: []byte("script=headtail-vm-v1 data=sandbox-payload-42\n"),
					},
				},
			}
		},
	}

	cr := r.RunSuite(context.Background(), s, Baseline{})
	if cr.Status != StatusPass {
		t.Fatalf("expected interpreter {workdir} + fs-sandbox case to PASS, got %+v", cr)
	}
}

// TestReproBundleReplaySandboxStreamAndSubcalls verifies Issue #11:
// Failing fs-sandbox + StdinGen + act.Invoke cases save complete replayable repro bundles
// (sandbox/ input snapshot, stdin.bin or 64 KiB stdin_sample.bin + SHA-256, and subcall_* trace),
// and replaying from the repro bundle in a brand-new temp dir reproduces the exact failure.
func TestReproBundleReplaySandboxStreamAndSubcalls(t *testing.T) {
	baseCmd := helperRunCmd(t)
	reproRoot := filepath.Join(t.TempDir(), ".wypn-repro")
	cfg := &config.Config{
		Language:  config.LanguageConfig{Name: "TestHelper"},
		Lifecycle: config.LifecycleConfig{RunCmd: baseCmd},
		Env:       map[string]string{"WYPN_TEST_HELPER": "1"},
		BaseDir:   t.TempDir(),
	}
	r := NewRunner(cfg, RunOptions{SkipCalibrate: true, ReproDir: reproRoot})

	t.Run("replay_sandbox_stream_and_subcall_failure", func(t *testing.T) {
		streamedInput := []byte("streamed-stdin-payload\n")
		streamedSHA := sha256.Sum256(streamedInput)
		fixtureBytes := []byte("fixture-secret-77\n")

		s := suites.ChallengeSuite{
			ID: 14, Slug: "replay-case", Stage: 2, HostTier: "L1", HarnessMode: "fs-sandbox",
			Cases: func() []suites.TestCase {
				return []suites.TestCase{
					{
						Name:     "sandbox_subcall_fail",
						Category: suites.CategoryConformance,
						Argv:     []string{"sandbox-stdin-check"},
						Fixtures: []suites.FixtureFile{
							{RelPath: "input.dat", Content: fixtureBytes},
						},
						StdinGen: func(w io.Writer) error {
							_, err := w.Write(streamedInput)
							return err
						},
						Oracle: oracle.CustomFunc{
							Label: "PrimaryThenFailingSubcall",
							Fn: func(act oracle.Actual) oracle.Result {
								if act.ExitCode != 0 {
									return oracle.Result{Passed: false, Message: "primary failed"}
								}
								sub, err := act.Invoke([]string{"sandbox-stdin-check", "fail"}, []byte("subcall-in\n"))
								if err != nil {
									return oracle.Result{Passed: false, Message: err.Error()}
								}
								return (oracle.ExactBytes{Expected: []byte("expected-ok\n"), WantExit: 0}).Verify(sub)
							},
						},
					},
				}
			},
		}

		cr := r.RunSuite(context.Background(), s, Baseline{})
		if cr.Status != StatusFailGate1 {
			t.Fatalf("expected FAIL_GATE1, got %s", cr.Status)
		}
		bundleDir := cr.Cases[0].ReproDir
		if bundleDir == "" {
			t.Fatal("expected ReproDir to be set")
		}

		var meta ReproMeta
		metaBytes, err := os.ReadFile(filepath.Join(bundleDir, "meta.json"))
		if err != nil {
			t.Fatalf("read meta.json: %v", err)
		}
		if err := json.Unmarshal(metaBytes, &meta); err != nil {
			t.Fatalf("unmarshal meta.json: %v", err)
		}
		if !meta.StdinStreamed || meta.StdinTruncated || meta.StdinBytes != int64(len(streamedInput)) || meta.StdinSHA256 != hex.EncodeToString(streamedSHA[:]) {
			t.Fatalf("unexpected stdin metadata: %+v", meta)
		}
		if meta.SandboxDir != "sandbox" || len(meta.SandboxFiles) != 1 || meta.SandboxFiles[0] != "input.dat" {
			t.Fatalf("unexpected sandbox metadata: dir=%q files=%v", meta.SandboxDir, meta.SandboxFiles)
		}
		if meta.FailedInvocation != "subcall_1" || len(meta.Subcalls) != 1 {
			t.Fatalf("unexpected subcall metadata: failed=%q subcalls=%+v", meta.FailedInvocation, meta.Subcalls)
		}

		// Verify sandbox snapshot + streamed stdin.bin + subcall payload files exist with exact contents.
		gotSnap, err := os.ReadFile(filepath.Join(bundleDir, "sandbox", "input.dat"))
		if err != nil || !bytes.Equal(gotSnap, fixtureBytes) {
			t.Fatalf("sandbox/input.dat mismatch: err=%v got=%q", err, gotSnap)
		}
		gotStdin, err := os.ReadFile(filepath.Join(bundleDir, "stdin.bin"))
		if err != nil || !bytes.Equal(gotStdin, streamedInput) {
			t.Fatalf("stdin.bin mismatch: err=%v got=%q", err, gotStdin)
		}
		scMeta := meta.Subcalls[0]
		subStdin, err := os.ReadFile(filepath.Join(bundleDir, scMeta.StdinFile))
		if err != nil || string(subStdin) != "subcall-in\n" {
			t.Fatalf("subcall stdin mismatch: err=%v got=%q", err, subStdin)
		}

		// REPLAY TEST: populate a brand-new temp directory ONLY from the repro bundle's sandbox/,
		// run the failing subcall command recorded in meta.json with its recorded stdin, and verify
		// it reproduces the EXACT exit code, stdout, and stderr!
		replayDir := t.TempDir()
		for _, rel := range meta.SandboxFiles {
			srcBytes, err := os.ReadFile(filepath.Join(bundleDir, meta.SandboxDir, filepath.FromSlash(rel)))
			if err != nil {
				t.Fatalf("read repro sandbox file %s: %v", rel, err)
			}
			dst := filepath.Join(replayDir, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				t.Fatalf("mkdir replay dir: %v", err)
			}
			if err := os.WriteFile(dst, srcBytes, 0o644); err != nil {
				t.Fatalf("write replay file: %v", err)
			}
		}

		// Replay primary command using repro sandbox/ + stdin.bin
		primReplay := RunProcess(context.Background(), ProcessSpec{
			Argv:    meta.Command,
			WorkDir: replayDir,
			Env:     map[string]string{"WYPN_TEST_HELPER": "1"},
			Stdin:   gotStdin,
			Timeout: 10 * time.Second,
		})
		if primReplay.ExitCode != 0 || string(primReplay.Stdout) != "file=fixture-secret-77 stdin=streamed-stdin-payload\n" {
			t.Fatalf("primary replay mismatch: exit=%d stdout=%q stderr=%q", primReplay.ExitCode, primReplay.Stdout, primReplay.Stderr)
		}

		// Replay failing subcall_1 using repro sandbox/ + subcall_1_stdin.bin
		subReplay := RunProcess(context.Background(), ProcessSpec{
			Argv:    scMeta.Command,
			WorkDir: replayDir,
			Env:     map[string]string{"WYPN_TEST_HELPER": "1"},
			Stdin:   subStdin,
			Timeout: 10 * time.Second,
		})
		wantSubStdout, _ := os.ReadFile(filepath.Join(bundleDir, scMeta.StdoutFile))
		wantSubStderr, _ := os.ReadFile(filepath.Join(bundleDir, scMeta.StderrFile))
		if subReplay.ExitCode != scMeta.ExitCode || !bytes.Equal(subReplay.Stdout, wantSubStdout) || !bytes.Equal(subReplay.Stderr, wantSubStderr) {
			t.Fatalf("subcall replay mismatch: got(exit=%d out=%q err=%q) want(exit=%d out=%q err=%q)",
				subReplay.ExitCode, subReplay.Stdout, subReplay.Stderr, scMeta.ExitCode, wantSubStdout, wantSubStderr)
		}
	})

	t.Run("large_streamed_stdin_saves_64k_sample_and_sha256", func(t *testing.T) {
		const totalSize = 1536 * 1024 // 1.5 MiB (> 1 MiB cap)
		chunk := bytes.Repeat([]byte("Z"), 32*1024)
		h := sha256.New()
		for off := 0; off < totalSize; off += len(chunk) {
			_, _ = h.Write(chunk)
		}
		wantSHA := hex.EncodeToString(h.Sum(nil))

		s := suites.ChallengeSuite{
			ID: 21, Slug: "big-stream", Stage: 3, HostTier: "L1", HarnessMode: "cli-stdio",
			Cases: func() []suites.TestCase {
				return []suites.TestCase{
					{
						Name:     "large_stream_fail",
						Category: suites.CategoryConformance,
						Argv:     []string{"fail"},
						StdinGen: func(w io.Writer) error {
							for off := 0; off < totalSize; off += len(chunk) {
								if _, err := w.Write(chunk); err != nil {
									return err
								}
							}
							return nil
						},
						Oracle: oracle.ExactBytes{Expected: []byte("never\n")},
					},
				}
			},
		}

		cr := r.RunSuite(context.Background(), s, Baseline{})
		if cr.Status != StatusFailGate1 {
			t.Fatalf("expected FAIL_GATE1, got %s", cr.Status)
		}
		bundleDir := cr.Cases[0].ReproDir
		var meta ReproMeta
		metaBytes, _ := os.ReadFile(filepath.Join(bundleDir, "meta.json"))
		if err := json.Unmarshal(metaBytes, &meta); err != nil {
			t.Fatalf("unmarshal meta: %v", err)
		}
		if !meta.StdinStreamed || !meta.StdinTruncated || meta.StdinSampleFile != "stdin_sample.bin" {
			t.Fatalf("expected truncated stdin sample metadata, got %+v", meta)
		}
		if meta.StdinBytes != totalSize || meta.StdinSHA256 != wantSHA {
			t.Fatalf("stdin len/sha mismatch: got (%d, %s), want (%d, %s)", meta.StdinBytes, meta.StdinSHA256, totalSize, wantSHA)
		}
		sampleBytes, err := os.ReadFile(filepath.Join(bundleDir, "stdin_sample.bin"))
		if err != nil || len(sampleBytes) != maxReproStreamSampleBytes {
			t.Fatalf("stdin_sample.bin err=%v len=%d want=%d", err, len(sampleBytes), maxReproStreamSampleBytes)
		}
		if _, err := os.Stat(filepath.Join(bundleDir, "stdin.bin")); !os.IsNotExist(err) {
			t.Fatalf("expected no misleading stdin.bin when stdin_truncated=true")
		}
		if len(meta.Notes) == 0 {
			t.Fatalf("expected explicit note in meta.json explaining truncated stdin sample")
		}
	})
}
