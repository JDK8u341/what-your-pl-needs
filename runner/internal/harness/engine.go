package harness

import (
	"context"
	"fmt"
	"io"
	"maps"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/runner/internal/config"
	"github.com/JDK8u341/what-your-pl-needs/runner/internal/oracle"
	"github.com/JDK8u341/what-your-pl-needs/runner/internal/suites"
)

const (
	DefaultGate1Timeout       = 15 * time.Second
	DefaultGate2Timeout       = 60 * time.Second
	DefaultScalingMinBase     = 10 * time.Millisecond
	DefaultCalibrationRuns    = 3
	DefaultCalibrationTimeout = 15 * time.Second
)

// ChallengeStatus classifies the overall result of a challenge evaluation.
type ChallengeStatus string

const (
	StatusPass         ChallengeStatus = "PASS"
	StatusPassNoStress ChallengeStatus = "PASS_NO_STRESS"
	StatusFailBuild    ChallengeStatus = "FAIL_BUILD"
	StatusFailGate1    ChallengeStatus = "FAIL_GATE1"
	StatusFailGate2    ChallengeStatus = "FAIL_GATE2"
)

// CalibrationSample records one probe execution during baseline calibration.
type CalibrationSample struct {
	DurationMS   float64 `json:"duration_ms"`
	PeakRSSBytes uint64  `json:"peak_rss_bytes"`
}

// Baseline holds the per-PL baseline resident memory (M_base) and cold-start overhead (T_boot).
type Baseline struct {
	Calibrated   bool                `json:"calibrated"`
	Command      []string            `json:"command,omitempty"`
	MBaseBytes   uint64              `json:"m_base_bytes"`
	TBootMS      float64             `json:"t_boot_ms"`
	TBoot        time.Duration       `json:"-"`
	Samples      []CalibrationSample `json:"samples,omitempty"`
	Warning      string              `json:"warning,omitempty"`
	BuiltID01    bool                `json:"-"`
	BuiltID01Res *BuildResult        `json:"-"`
}

// BuildResult records the outcome of the per-challenge build step.
type BuildResult struct {
	Skipped    bool          `json:"skipped"`
	OK         bool          `json:"ok"`
	Command    []string      `json:"command,omitempty"`
	ExitCode   int           `json:"exit_code"`
	DurationMS float64       `json:"duration_ms"`
	Duration   time.Duration `json:"-"`
	Stdout     string        `json:"stdout,omitempty"`
	Stderr     string        `json:"stderr,omitempty"`
	Error      string        `json:"error,omitempty"`
}

// CaseResult records the execution and oracle/stress outcome of a single test case.
type CaseResult struct {
	Name            string              `json:"name"`
	Category        suites.CaseCategory `json:"category"`
	Gate            int                 `json:"gate"`
	Passed          bool                `json:"passed"`
	Skipped         bool                `json:"skipped,omitempty"`
	Oracle          string              `json:"oracle,omitempty"`
	ExitCode        int                 `json:"exit_code"`
	TimedOut        bool                `json:"timed_out,omitempty"`
	DurationMS      float64             `json:"duration_ms"`
	Duration        time.Duration       `json:"-"`
	PeakRSSBytes    uint64              `json:"peak_rss_bytes"`
	WorkingRSSBytes uint64              `json:"working_rss_bytes"`
	ScalingRatio    float64             `json:"scaling_ratio,omitempty"`
	SmallDurationMS float64             `json:"small_duration_ms,omitempty"`
	Message         string              `json:"message,omitempty"`
	ReproDir        string              `json:"repro_dir,omitempty"`
}

// ChallengeResult aggregates build, Gate 1, Gate 2, and author-reference resource metrics.
type ChallengeResult struct {
	ID                  int             `json:"id"`
	Slug                string          `json:"slug"`
	Title               string          `json:"title"`
	Stage               int             `json:"stage"`
	HostTier            string          `json:"host_tier"`
	HarnessMode         string          `json:"harness_mode"`
	DesignPressures     []string        `json:"design_pressures"`
	Status              ChallengeStatus `json:"status"`
	Gate1Passed         bool            `json:"gate1_passed"`
	Gate2Passed         bool            `json:"gate2_passed"`
	Gate2Skipped        bool            `json:"gate2_skipped"`
	Build               BuildResult     `json:"build"`
	Cases               []CaseResult    `json:"cases"`
	TotalDurationMS     float64         `json:"total_duration_ms"`
	MaxCaseDurationMS   float64         `json:"max_case_duration_ms"`
	PeakRSSBytes        uint64          `json:"peak_rss_bytes"`
	PeakWorkingRSSBytes uint64          `json:"peak_working_rss_bytes"`
	MaxScalingRatio     float64         `json:"max_scaling_ratio,omitempty"`
}

// RunOptions configures how the Runner executes suites.
type RunOptions struct {
	ReproDir      string
	SkipStress    bool
	Verbose       bool
	LogWriter     io.Writer
	SkipCalibrate bool
}

// RunResult is the complete output of executing a set of challenges.
type RunResult struct {
	Baseline   Baseline          `json:"baseline"`
	Challenges []ChallengeResult `json:"challenges"`
	StartedAt  time.Time         `json:"started_at"`
	FinishedAt time.Time         `json:"finished_at"`
}

// Runner executes black-box challenge suites against a target language configured by wypn.toml.
type Runner struct {
	Config  *config.Config
	Options RunOptions
}

// NewRunner constructs a Runner for the given configuration and options.
func NewRunner(cfg *config.Config, opts RunOptions) *Runner {
	return &Runner{
		Config:  cfg,
		Options: opts,
	}
}

// BuildChallenge executes lifecycle.build_cmd once for a challenge with its own build timeout.
func (r *Runner) BuildChallenge(ctx context.Context, id int, slug string) BuildResult {
	if len(r.Config.Lifecycle.BuildCmd) == 0 {
		return BuildResult{Skipped: true, OK: true}
	}

	buildDir := r.Config.ResolvedBuildDir()
	if err := os.MkdirAll(buildDir, 0o755); err != nil {
		return BuildResult{
			OK:    false,
			Error: fmt.Sprintf("create build_dir %q: %v", buildDir, err),
		}
	}

	vars := r.Config.VarsFor(id, slug)
	cmd := config.ExpandCommand(r.Config.Lifecycle.BuildCmd, vars)
	spec := ProcessSpec{
		Argv:           cmd,
		CommandBaseDir: r.Config.ResolvedWorkDir(),
		WorkDir:        r.Config.ResolvedWorkDir(),
		Env:            cloneMap(r.Config.Env),
		Timeout:        r.Config.BuildTimeout(),
	}
	res := RunProcess(ctx, spec)
	br := BuildResult{
		Skipped:    false,
		Command:    cmd,
		ExitCode:   res.ExitCode,
		Duration:   res.Duration,
		DurationMS: durationMS(res.Duration),
		Stdout:     string(res.Stdout),
		Stderr:     string(res.Stderr),
	}
	if res.StartErr != nil {
		br.OK = false
		br.Error = res.StartErr.Error()
		return br
	}
	if res.TimedOut {
		br.OK = false
		br.Error = fmt.Sprintf("build timed out after %s", spec.Timeout)
		return br
	}
	if res.ExitCode != 0 {
		br.OK = false
		br.Error = fmt.Sprintf("build exited with code %d", res.ExitCode)
		return br
	}
	br.OK = true
	return br
}

// Calibrate measures M_base (bytes) and T_boot (duration) by running calibrate_cmd
// (defaulting to #01 mininl with empty stdin) 3 times and taking the median.
// Whenever build_cmd is configured, challenge #01 is automatically built first so
// calibration works cleanly on a fresh/empty build_dir (and cached so #01 is not rebuilt twice).
func (r *Runner) Calibrate(ctx context.Context) (Baseline, error) {
	var b Baseline
	vars := r.Config.VarsFor(1, "mininl")

	var build01Err string
	if len(r.Config.Lifecycle.BuildCmd) > 0 {
		br := r.BuildChallenge(ctx, 1, "mininl")
		b.BuiltID01 = true
		b.BuiltID01Res = &br
		if !br.OK {
			build01Err = br.Error
			if len(r.Config.Lifecycle.CalibrateCmd) == 0 {
				b.Warning = fmt.Sprintf("calibration skipped: failed to build #01 (%s)", br.Error)
				return b, fmt.Errorf("%s", b.Warning)
			}
		}
	}

	var cmd []string
	if len(r.Config.Lifecycle.CalibrateCmd) > 0 {
		cmd = config.ExpandCommand(r.Config.Lifecycle.CalibrateCmd, vars)
	} else {
		cmd = config.ExpandCommand(r.Config.Lifecycle.RunCmd, vars)
	}

	b.Command = cmd
	stdinBytes := []byte(r.Config.Lifecycle.CalibrateStdin)
	rssSamples := make([]uint64, 0, DefaultCalibrationRuns)
	durSamples := make([]time.Duration, 0, DefaultCalibrationRuns)

	for i := 0; i < DefaultCalibrationRuns; i++ {
		res := RunProcess(ctx, ProcessSpec{
			Argv:           cmd,
			CommandBaseDir: r.Config.ResolvedWorkDir(),
			WorkDir:        r.Config.ResolvedWorkDir(),
			Env:            cloneMap(r.Config.Env),
			Stdin:          stdinBytes,
			Timeout:        DefaultCalibrationTimeout,
		})
		if res.StartErr != nil {
			if build01Err != "" {
				b.Warning = fmt.Sprintf("calibration skipped: failed to build #01 (%s) and calibrate_cmd start failed (%v)", build01Err, res.StartErr)
			} else {
				b.Warning = fmt.Sprintf("calibration run %d start failed: %v", i+1, res.StartErr)
			}
			return b, fmt.Errorf("%s", b.Warning)
		}
		if res.TimedOut {
			b.Warning = fmt.Sprintf("calibration run %d timed out", i+1)
			return b, fmt.Errorf("%s", b.Warning)
		}
		if res.ExitCode != 0 {
			b.Warning = fmt.Sprintf("calibration run %d exited with code %d (stderr: %s)", i+1, res.ExitCode, strings.TrimSpace(string(res.Stderr)))
			return b, fmt.Errorf("%s", b.Warning)
		}
		rssSamples = append(rssSamples, res.PeakRSSBytes)
		durSamples = append(durSamples, res.Duration)
		b.Samples = append(b.Samples, CalibrationSample{
			DurationMS:   durationMS(res.Duration),
			PeakRSSBytes: res.PeakRSSBytes,
		})
	}

	b.MBaseBytes = medianUint64(rssSamples)
	b.TBoot = medianDuration(durSamples)
	b.TBootMS = durationMS(b.TBoot)
	b.Calibrated = true
	return b, nil
}

// RunAll calibrates baseline metrics (unless skipped) and evaluates all given suites in order.
func (r *Runner) RunAll(ctx context.Context, list []suites.ChallengeSuite) RunResult {
	out := RunResult{
		StartedAt:  time.Now().UTC(),
		Challenges: make([]ChallengeResult, 0, len(list)),
	}

	if !r.Options.SkipCalibrate {
		base, err := r.Calibrate(ctx)
		if err != nil {
			r.logf("[calibrate] warning: %v (proceeding with M_base=0, T_boot=0)\n", err)
		} else {
			r.logf("[calibrate] M_base=%.2f MiB  T_boot=%.1f ms\n",
				float64(base.MBaseBytes)/(1024*1024), base.TBootMS)
		}
		out.Baseline = base
	}

	for _, s := range list {
		cr := r.RunSuite(ctx, s, out.Baseline)
		out.Challenges = append(out.Challenges, cr)
	}
	out.FinishedAt = time.Now().UTC()
	return out
}

// RunSuite executes a single ChallengeSuite with build isolation, 2-Gate evaluation,
// and automatic repro bundle generation on failure.
func (r *Runner) RunSuite(ctx context.Context, s suites.ChallengeSuite, baseline Baseline) (cr ChallengeResult) {
	cr = ChallengeResult{
		ID:              s.ID,
		Slug:            s.Slug,
		Title:           s.Title,
		Stage:           s.Stage,
		HostTier:        s.HostTier,
		HarnessMode:     s.HarnessMode,
		DesignPressures: append([]string(nil), s.DesignPressures...),
	}

	suiteStart := time.Now()
	defer func() {
		cr.TotalDurationMS = durationMS(time.Since(suiteStart))
	}()

	// Reuse #01 build result if calibration already built #01 cleanly.
	if s.ID == 1 && baseline.BuiltID01 && baseline.BuiltID01Res != nil {
		cr.Build = *baseline.BuiltID01Res
	} else {
		cr.Build = r.BuildChallenge(ctx, s.ID, s.Slug)
	}
	if !cr.Build.OK {
		cr.Status = StatusFailBuild
		r.logf("#%02d %-14s BUILD FAIL (%s)\n", s.ID, s.Slug, cr.Build.Error)
		return cr
	}

	var allCases []suites.TestCase
	if s.Cases != nil {
		allCases = s.Cases()
	}

	var gate1Cases, gate2Cases []suites.TestCase
	for _, tc := range allCases {
		if tc.Category.Gate() == 2 {
			gate2Cases = append(gate2Cases, tc)
		} else {
			gate1Cases = append(gate1Cases, tc)
		}
	}

	baseCmd := config.ExpandCommand(r.Config.Lifecycle.RunCmd, r.Config.VarsFor(s.ID, s.Slug))

	// Gate 1: Correctness (smoke, conformance, adversarial) — ALL must pass.
	cr.Gate1Passed = true
	for _, tc := range gate1Cases {
		res := r.runSingleCase(ctx, s, baseCmd, tc, baseline)
		cr.Cases = append(cr.Cases, res)
		updateChallengeMetrics(&cr, res)
		if !res.Passed {
			cr.Gate1Passed = false
		}
	}

	if !cr.Gate1Passed {
		cr.Status = StatusFailGate1
		r.logf("#%02d %-14s FAIL (Gate 1)\n", s.ID, s.Slug)
		return cr
	}

	// Gate 2: Design Pressure (stress).
	if len(gate2Cases) == 0 {
		cr.Gate2Passed = true
		cr.Status = StatusPass
		r.logf("#%02d %-14s PASS\n", s.ID, s.Slug)
		return cr
	}

	if r.Options.SkipStress {
		cr.Gate2Skipped = true
		cr.Status = StatusPassNoStress
		for _, tc := range gate2Cases {
			cr.Cases = append(cr.Cases, CaseResult{
				Name:     tc.Name,
				Category: tc.Category,
				Gate:     2,
				Skipped:  true,
				Message:  "skipped (--skip-stress)",
			})
		}
		r.logf("#%02d %-14s PASS (stress skipped)\n", s.ID, s.Slug)
		return cr
	}

	cr.Gate2Passed = true
	for _, tc := range gate2Cases {
		res := r.runStressCase(ctx, s, baseCmd, tc, baseline)
		cr.Cases = append(cr.Cases, res)
		updateChallengeMetrics(&cr, res)
		if !res.Passed {
			cr.Gate2Passed = false
		}
	}

	if !cr.Gate2Passed {
		cr.Status = StatusFailGate2
		r.logf("#%02d %-14s FAIL (Gate 2)\n", s.ID, s.Slug)
		return cr
	}

	cr.Status = StatusPass
	r.logf("#%02d %-14s PASS (working RSS %.2f MiB, max %.1f ms)\n",
		s.ID, s.Slug, float64(cr.PeakWorkingRSSBytes)/(1024*1024), cr.MaxCaseDurationMS)
	return cr
}

func (r *Runner) runSingleCase(
	ctx context.Context,
	s suites.ChallengeSuite,
	baseCmd []string,
	tc suites.TestCase,
	baseline Baseline,
) CaseResult {
	cr := CaseResult{
		Name:     tc.Name,
		Category: tc.Category,
		Gate:     tc.Category.Gate(),
	}
	if tc.Oracle != nil {
		cr.Oracle = tc.Oracle.Name()
	}

	workDir := r.Config.ResolvedWorkDir()
	if tc.UsesSandbox() {
		dir, cleanup, err := prepareSandbox(tc.Fixtures, tc.SetupFS)
		if err != nil {
			cr.Passed = false
			cr.Message = fmt.Sprintf("sandbox setup failed: %v", err)
			return cr
		}
		defer cleanup()
		workDir = dir
	}

	argv := make([]string, 0, len(baseCmd)+len(tc.Argv))
	argv = append(argv, baseCmd...)
	argv = append(argv, tc.Argv...)

	env := mergeEnv(r.Config.Env, tc.Env)
	timeout := tc.Timeout
	if timeout <= 0 {
		if tc.Category.Gate() == 2 {
			timeout = DefaultGate2Timeout
		} else {
			timeout = DefaultGate1Timeout
		}
	}

	procRes := RunProcess(ctx, ProcessSpec{
		Argv:           argv,
		CommandBaseDir: r.Config.ResolvedWorkDir(),
		WorkDir:        workDir,
		Env:            env,
		UnsetEnv:       tc.UnsetEnv,
		Stdin:          tc.Stdin,
		StdinGen:       tc.StdinGen,
		StdoutConsumer: tc.StdoutConsumer,
		Timeout:        timeout,
	})

	cr.ExitCode = procRes.ExitCode
	cr.TimedOut = procRes.TimedOut
	cr.Duration = procRes.Duration
	cr.DurationMS = durationMS(procRes.Duration)
	cr.PeakRSSBytes = procRes.PeakRSSBytes
	cr.WorkingRSSBytes = workingRSS(procRes.PeakRSSBytes, baseline.MBaseBytes)

	var expectedText string
	var actualBytes []byte

	switch {
	case procRes.StartErr != nil:
		cr.Passed = false
		cr.Message = fmt.Sprintf("failed to start process: %v", procRes.StartErr)
		actualBytes = procRes.Stdout
	case procRes.TimedOut:
		cr.Passed = false
		cr.Message = fmt.Sprintf("timed out after %s", timeout)
		actualBytes = procRes.Stdout
	case procRes.StdoutErr != nil:
		cr.Passed = false
		cr.Message = fmt.Sprintf("stdout stream verification failed: %v", procRes.StdoutErr)
		actualBytes = procRes.Stdout
	case tc.Oracle != nil:
		invokeFn := func(subArgv []string, subStdin []byte) (oracle.Actual, error) {
			fullArgv := make([]string, 0, len(baseCmd)+len(subArgv))
			fullArgv = append(fullArgv, baseCmd...)
			fullArgv = append(fullArgv, subArgv...)
			subRes := RunProcess(ctx, ProcessSpec{
				Argv:           fullArgv,
				CommandBaseDir: r.Config.ResolvedWorkDir(),
				WorkDir:        workDir,
				Env:            env,
				UnsetEnv:       tc.UnsetEnv,
				Stdin:          subStdin,
				Timeout:        timeout,
			})
			if subRes.StartErr != nil {
				return oracle.Actual{}, subRes.StartErr
			}
			if subRes.TimedOut {
				return oracle.Actual{}, fmt.Errorf("round-trip invocation timed out after %s", timeout)
			}
			return oracle.Actual{
				Stdout:   subRes.Stdout,
				Stderr:   subRes.Stderr,
				ExitCode: subRes.ExitCode,
				WorkDir:  workDir,
			}, nil
		}
		oRes := tc.Oracle.Verify(oracle.Actual{
			Stdout:   procRes.Stdout,
			Stderr:   procRes.Stderr,
			ExitCode: procRes.ExitCode,
			WorkDir:  workDir,
			Invoke:   invokeFn,
		})
		cr.Passed = oRes.Passed
		cr.Message = oRes.Message
		expectedText = oRes.Expected
		if oRes.Actual != "" {
			actualBytes = []byte(oRes.Actual)
		} else {
			actualBytes = procRes.Stdout
		}
	default:
		// If no Oracle is supplied (e.g., streaming consumer case), require exit code 0.
		if procRes.ExitCode != 0 {
			cr.Passed = false
			cr.Message = fmt.Sprintf("expected exit code 0, got %d", procRes.ExitCode)
			expectedText = "exit=0"
			actualBytes = procRes.Stdout
		} else {
			cr.Passed = true
			cr.Message = "ok"
		}
	}

	if !cr.Passed && r.Options.ReproDir != "" {
		reproDir, err := WriteReproBundle(r.Options.ReproDir, ReproBundle{
			Meta: ReproMeta{
				ChallengeID:   s.ID,
				Slug:          s.Slug,
				CaseName:      tc.Name,
				Category:      string(tc.Category),
				Gate:          cr.Gate,
				Command:       argv,
				EnvOverrides:  tc.Env,
				UnsetEnv:      tc.UnsetEnv,
				ExitCode:      procRes.ExitCode,
				DurationMS:    cr.DurationMS,
				PeakRSSBytes:  procRes.PeakRSSBytes,
				TimedOut:      procRes.TimedOut,
				Oracle:        cr.Oracle,
				FailureReason: cr.Message,
				StdinStreamed: tc.StdinGen != nil,
			},
			Stdin:    tc.Stdin,
			Expected: expectedText,
			Actual:   actualBytes,
			Stderr:   procRes.Stderr,
		})
		if err == nil {
			cr.ReproDir = reproDir
		}
	}

	if r.Options.Verbose {
		status := "PASS"
		if !cr.Passed {
			status = "FAIL"
		}
		r.logf("  [G%d %s] #%02d/%s: %s (%.1fms, rss=%.2fMiB) %s\n",
			cr.Gate, tc.Category, s.ID, tc.Name, status, cr.DurationMS,
			float64(cr.PeakRSSBytes)/(1024*1024), cr.Message)
	}

	return cr
}

func (r *Runner) runStressCase(
	ctx context.Context,
	s suites.ChallengeSuite,
	baseCmd []string,
	tc suites.TestCase,
	baseline Baseline,
) CaseResult {
	var smallDur time.Duration
	hasScaling := tc.Stress != nil && tc.Stress.Scaling != nil

	var smallTC suites.TestCase
	if hasScaling {
		sc := tc.Stress.Scaling
		smallTC = suites.TestCase{
			Name:           tc.Name + "-scale-N",
			Category:       suites.CategoryStress,
			Argv:           sc.SmallArgv,
			Env:            sc.SmallEnv,
			UnsetEnv:       sc.SmallUnsetEnv,
			Stdin:          sc.SmallStdin,
			StdinGen:       sc.SmallStdinGen,
			StdoutConsumer: sc.SmallStdoutConsumer,
			Fixtures:       sc.SmallFixtures,
			SetupFS:        sc.SmallSetupFS,
			Sandbox:        tc.Sandbox,
			Timeout:        sc.SmallTimeout,
			Oracle:         sc.SmallOracle,
		}
		if smallTC.Argv == nil {
			smallTC.Argv = tc.Argv
		}
		if smallTC.Env == nil {
			smallTC.Env = tc.Env
		}
		if smallTC.UnsetEnv == nil {
			smallTC.UnsetEnv = tc.UnsetEnv
		}
		smallRes := r.runSingleCase(ctx, s, baseCmd, smallTC, baseline)
		if !smallRes.Passed {
			smallRes.Name = tc.Name
			smallRes.Message = fmt.Sprintf("scaling baseline (N) failed: %s", smallRes.Message)
			return smallRes
		}
		smallDur = smallRes.Duration
	}

	// Run main (10N or primary stress) case and verify correctness + timeout first.
	res := r.runSingleCase(ctx, s, baseCmd, tc, baseline)
	if !res.Passed {
		return res
	}

	if tc.Stress == nil {
		return res
	}

	var failures []string

	// Gate 2a: Peak RSS ceiling: PeakRSS <= M_base + M_working.
	if tc.Stress.MaxWorkingRSSBytes > 0 {
		limit := baseline.MBaseBytes + tc.Stress.MaxWorkingRSSBytes
		if res.PeakRSSBytes > limit {
			failures = append(failures, fmt.Sprintf(
				"peak RSS exceeded ceiling: got %.2f MiB (working %.2f MiB), limit %.2f MiB (M_base %.2f MiB + M_working %.2f MiB)",
				bytesToMiB(res.PeakRSSBytes),
				bytesToMiB(res.WorkingRSSBytes),
				bytesToMiB(limit),
				bytesToMiB(baseline.MBaseBytes),
				bytesToMiB(tc.Stress.MaxWorkingRSSBytes),
			))
		}
	}

	// Gate 2b: Asymptotic Scaling Ratio: (T(10N) - T_boot) / max(T(N) - T_boot, minBase) <= rho_max.
	if hasScaling {
		sc := tc.Stress.Scaling
		minBase := sc.MinBaseDuration
		if minBase <= 0 {
			minBase = DefaultScalingMinBase
		}
		effSmall := smallDur
		effLarge := res.Duration
		ratio := ComputeScalingRatio(effSmall, effLarge, baseline.TBoot, minBase)

		// De-flake against single-shot OS/scheduler jitter: if the first pair exceeds MaxRatio
		// and completed quickly (< 5s combined), sample 2 more (N, 10N) pairs and evaluate on medians.
		if sc.MaxRatio > 0 && ratio > sc.MaxRatio && (effSmall+effLarge) < 5*time.Second {
			smallSamples := []time.Duration{effSmall}
			largeSamples := []time.Duration{effLarge}
			retryFailed := false
			for attempt := 0; attempt < 2; attempt++ {
				sRes := r.runSingleCase(ctx, s, baseCmd, smallTC, baseline)
				if !sRes.Passed {
					sRes.Name = tc.Name
					sRes.Message = fmt.Sprintf("scaling baseline (N) failed on retry %d: %s", attempt+2, sRes.Message)
					return sRes
				}
				lRes := r.runSingleCase(ctx, s, baseCmd, tc, baseline)
				if !lRes.Passed {
					retryFailed = true
					res = lRes
					break
				}
				smallSamples = append(smallSamples, sRes.Duration)
				largeSamples = append(largeSamples, lRes.Duration)
				if lRes.PeakRSSBytes > res.PeakRSSBytes {
					res.PeakRSSBytes = lRes.PeakRSSBytes
					res.WorkingRSSBytes = lRes.WorkingRSSBytes
				}
			}
			if retryFailed {
				return res
			}
			effSmall = medianDuration(smallSamples)
			effLarge = medianDuration(largeSamples)
			res.Duration = effLarge
			res.DurationMS = durationMS(effLarge)
			ratio = ComputeScalingRatio(effSmall, effLarge, baseline.TBoot, minBase)
		}

		smallDur = effSmall
		res.SmallDurationMS = durationMS(effSmall)
		res.ScalingRatio = ratio
		if sc.MaxRatio > 0 && ratio > sc.MaxRatio {
			failures = append(failures, fmt.Sprintf(
				"scaling ratio exceeded limit: ratio=%.2f > rho_max=%.2f (T(N)=%.1fms, T(10N)=%.1fms, T_boot=%.1fms)",
				ratio, sc.MaxRatio, durationMS(effSmall), res.DurationMS, baseline.TBootMS,
			))
		}
	}

	// Gate 2c: Optional custom stress check.
	if tc.Stress.Check != nil {
		metrics := StressMetricsFromResult(res, smallDur, baseline)
		if err := tc.Stress.Check(metrics); err != nil {
			failures = append(failures, err.Error())
		}
	}

	if len(failures) > 0 {
		res.Passed = false
		res.Message = strings.Join(failures, "; ")
		if r.Options.ReproDir != "" {
			argv := append(append([]string(nil), baseCmd...), tc.Argv...)
			reproDir, err := WriteReproBundle(r.Options.ReproDir, ReproBundle{
				Meta: ReproMeta{
					ChallengeID:   s.ID,
					Slug:          s.Slug,
					CaseName:      tc.Name,
					Category:      string(tc.Category),
					Gate:          2,
					Command:       argv,
					EnvOverrides:  tc.Env,
					UnsetEnv:      tc.UnsetEnv,
					ExitCode:      res.ExitCode,
					DurationMS:    res.DurationMS,
					PeakRSSBytes:  res.PeakRSSBytes,
					TimedOut:      res.TimedOut,
					Oracle:        res.Oracle,
					FailureReason: res.Message,
					StdinStreamed: tc.StdinGen != nil,
				},
				Stdin:    tc.Stdin,
				Expected: "Pass Gate 2 design-pressure thresholds",
				Actual:   []byte(res.Message + "\n"),
			})
			if err == nil {
				res.ReproDir = reproDir
			}
		}
	}

	return res
}

// ComputeScalingRatio computes (T(10N) - T_boot) / max(T(N) - T_boot, minBase).
func ComputeScalingRatio(tSmall, tLarge, tBoot, minBase time.Duration) float64 {
	if minBase <= 0 {
		minBase = DefaultScalingMinBase
	}
	num := tLarge - tBoot
	if num < 0 {
		num = 0
	}
	den := tSmall - tBoot
	if den < minBase {
		den = minBase
	}
	return float64(num) / float64(den)
}

func StressMetricsFromResult(res CaseResult, smallDur time.Duration, baseline Baseline) suites.StressMetrics {
	return suites.StressMetrics{
		PeakRSSBytes:    res.PeakRSSBytes,
		WorkingRSSBytes: res.WorkingRSSBytes,
		MBaseBytes:      baseline.MBaseBytes,
		Duration:        res.Duration,
		SmallDuration:   smallDur,
		TBoot:           baseline.TBoot,
		ScalingRatio:    res.ScalingRatio,
		ExitCode:        res.ExitCode,
	}
}

func updateChallengeMetrics(cr *ChallengeResult, res CaseResult) {
	if res.DurationMS > cr.MaxCaseDurationMS {
		cr.MaxCaseDurationMS = res.DurationMS
	}
	if res.PeakRSSBytes > cr.PeakRSSBytes {
		cr.PeakRSSBytes = res.PeakRSSBytes
	}
	if res.WorkingRSSBytes > cr.PeakWorkingRSSBytes {
		cr.PeakWorkingRSSBytes = res.WorkingRSSBytes
	}
	if res.ScalingRatio > cr.MaxScalingRatio {
		cr.MaxScalingRatio = res.ScalingRatio
	}
}

func workingRSS(peak, mBase uint64) uint64 {
	if peak <= mBase {
		return 0
	}
	return peak - mBase
}

func medianUint64(vals []uint64) uint64 {
	if len(vals) == 0 {
		return 0
	}
	cp := append([]uint64(nil), vals...)
	sort.Slice(cp, func(i, j int) bool { return cp[i] < cp[j] })
	return cp[len(cp)/2]
}

func medianDuration(vals []time.Duration) time.Duration {
	if len(vals) == 0 {
		return 0
	}
	cp := append([]time.Duration(nil), vals...)
	sort.Slice(cp, func(i, j int) bool { return cp[i] < cp[j] })
	return cp[len(cp)/2]
}

func durationMS(d time.Duration) float64 {
	return float64(d) / float64(time.Millisecond)
}

func bytesToMiB(b uint64) float64 {
	return float64(b) / (1024 * 1024)
}

func cloneMap(m map[string]string) map[string]string {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]string, len(m))
	maps.Copy(out, m)
	return out
}

func mergeEnv(base, override map[string]string) map[string]string {
	if len(base) == 0 && len(override) == 0 {
		return nil
	}
	out := make(map[string]string, len(base)+len(override))
	maps.Copy(out, base)
	maps.Copy(out, override)
	return out
}

func (r *Runner) logf(format string, args ...any) {
	if r.Options.LogWriter != nil {
		_, _ = fmt.Fprintf(r.Options.LogWriter, format, args...)
	}
}
