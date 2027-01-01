package harness

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"hash"
	"io"
	"maps"
	"os"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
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
	DurationMS           float64 `json:"duration_ms"`
	PeakRSSBytes         uint64  `json:"peak_rss_bytes"`
	PeakRSSLowerBytes    *uint64 `json:"peak_rss_lower_bytes,omitempty"`
	PreExecRSSBoundBytes uint64  `json:"pre_exec_rss_bound_bytes,omitempty"`
}

// Baseline holds the per-PL baseline resident memory (M_base) and cold-start overhead (T_boot).
type Baseline struct {
	Calibrated      bool                `json:"calibrated"`
	Command         []string            `json:"command,omitempty"`
	MBaseBytes      uint64              `json:"m_base_bytes"`
	MBaseLowerBytes *uint64             `json:"m_base_lower_bytes,omitempty"`
	RSSMethod       string              `json:"rss_method,omitempty"`
	TBootMS         float64             `json:"t_boot_ms"`
	TBoot           time.Duration       `json:"-"`
	Samples         []CalibrationSample `json:"samples,omitempty"`
	Warning         string              `json:"warning,omitempty"`
	BuiltID01       bool                `json:"-"`
	BuiltID01Res    *BuildResult        `json:"-"`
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
	Name                 string              `json:"name"`
	Category             suites.CaseCategory `json:"category"`
	Gate                 int                 `json:"gate"`
	Passed               bool                `json:"passed"`
	Skipped              bool                `json:"skipped,omitempty"`
	Oracle               string              `json:"oracle,omitempty"`
	ExitCode             int                 `json:"exit_code"`
	TimedOut             bool                `json:"timed_out,omitempty"`
	DurationMS           float64             `json:"duration_ms"`
	Duration             time.Duration       `json:"-"`
	PeakRSSBytes         uint64              `json:"peak_rss_bytes"`
	WorkingRSSBytes      uint64              `json:"working_rss_bytes"`
	PeakRSSLowerBytes    *uint64             `json:"peak_rss_lower_bytes,omitempty"`
	WorkingRSSLowerBytes *uint64             `json:"working_rss_lower_bytes,omitempty"`
	RSSIndeterminate     bool                `json:"rss_indeterminate,omitempty"`
	InvocationCount      int                 `json:"invocation_count,omitempty"`
	ScalingRatio         float64             `json:"scaling_ratio,omitempty"`
	SmallDurationMS      float64             `json:"small_duration_ms,omitempty"`
	Message              string              `json:"message,omitempty"`
	ReproDir             string              `json:"repro_dir,omitempty"`
}

// ChallengeResult aggregates build, Gate 1, Gate 2, and author-reference resource metrics.
type ChallengeResult struct {
	ID                       int             `json:"id"`
	Slug                     string          `json:"slug"`
	Title                    string          `json:"title"`
	Stage                    int             `json:"stage"`
	HostTier                 string          `json:"host_tier"`
	HarnessMode              string          `json:"harness_mode"`
	DesignPressures          []string        `json:"design_pressures"`
	Status                   ChallengeStatus `json:"status"`
	Gate1Passed              bool            `json:"gate1_passed"`
	Gate2Passed              bool            `json:"gate2_passed"`
	Gate2Skipped             bool            `json:"gate2_skipped"`
	Build                    BuildResult     `json:"build"`
	Cases                    []CaseResult    `json:"cases"`
	TotalDurationMS          float64         `json:"total_duration_ms"`
	MaxCaseDurationMS        float64         `json:"max_case_duration_ms"`
	PeakRSSBytes             uint64          `json:"peak_rss_bytes"`
	PeakWorkingRSSBytes      uint64          `json:"peak_working_rss_bytes"`
	MaxScalingRatio          float64         `json:"max_scaling_ratio,omitempty"`
	PeakRSSLowerBytes        *uint64         `json:"peak_rss_lower_bytes,omitempty"`
	PeakWorkingRSSLowerBytes *uint64         `json:"peak_working_rss_lower_bytes,omitempty"`
}

// RunOptions configures how the Runner executes suites.
type RunOptions struct {
	SoakSeconds   int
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
	if runtime.GOOS == "linux" {
		b.RSSMethod = "linux-bounded-launcher"
		if runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64" {
			b.RSSMethod = "linux-direct-wait4-uncertain"
		}
	}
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
	rssLowerSamples := make([]uint64, 0, DefaultCalibrationRuns)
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
		lower := rssLower(res.PeakRSSBytes, res.PreExecRSSBoundBytes)
		rssLowerSamples = append(rssLowerSamples, lower)
		durSamples = append(durSamples, res.Duration)
		b.Samples = append(b.Samples, CalibrationSample{
			DurationMS:           durationMS(res.Duration),
			PeakRSSBytes:         res.PeakRSSBytes,
			PeakRSSLowerBytes:    lowerIfUncertain(lower, res.PeakRSSBytes),
			PreExecRSSBoundBytes: res.PreExecRSSBoundBytes,
		})
	}

	b.MBaseBytes = medianUint64(rssSamples)
	b.MBaseLowerBytes = lowerIfUncertain(medianUint64(rssLowerSamples), b.MBaseBytes)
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

// stdinStreamCapturer tees a StdinGen stream in bounded memory so failing cases
// record either the full stream (<= 1 MiB) or a 64 KiB sample + exact length & SHA-256.
type stdinStreamCapturer struct {
	mu        sync.Mutex
	h         hash.Hash
	total     int64
	buf       bytes.Buffer
	truncated bool
}

func newStdinStreamCapturer() *stdinStreamCapturer {
	return &stdinStreamCapturer{h: sha256.New()}
}

func (c *stdinStreamCapturer) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, _ = c.h.Write(p)
	c.total += int64(len(p))
	if !c.truncated {
		if c.buf.Len()+len(p) <= maxReproStreamFullBytes {
			_, _ = c.buf.Write(p)
		} else {
			// Retain only the first 64 KiB head sample once total exceeds 1 MiB.
			rem := maxReproStreamSampleBytes - c.buf.Len()
			if rem > 0 {
				take := rem
				if take > len(p) {
					take = len(p)
				}
				_, _ = c.buf.Write(p[:take])
			} else if c.buf.Len() > maxReproStreamSampleBytes {
				head := append([]byte(nil), c.buf.Bytes()[:maxReproStreamSampleBytes]...)
				c.buf.Reset()
				_, _ = c.buf.Write(head)
			}
			c.truncated = true
		}
	}
	return len(p), nil
}

func (c *stdinStreamCapturer) snapshot() (data []byte, total int64, shaHex string, truncated bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	cp := append([]byte(nil), c.buf.Bytes()...)
	return cp, c.total, hex.EncodeToString(c.h.Sum(nil)), c.truncated
}

// caseRunArtifacts retains execution details for complete replayable repro bundle generation.
type caseRunArtifacts struct {
	tc               suites.TestCase
	argv             []string
	procRes          ProcessResult
	subcalls         []ReproSubcall
	stdinCap         *stdinStreamCapturer
	expectedText     string
	actualBytes      []byte
	failedInvocation string
	notes            []string
}

func (r *Runner) writeCaseRepro(s suites.ChallengeSuite, caseName string, cr CaseResult, art caseRunArtifacts) string {
	if r.Options.ReproDir == "" {
		return ""
	}
	meta := ReproMeta{
		ChallengeID:       s.ID,
		Slug:              s.Slug,
		CaseName:          caseName,
		Category:          string(art.tc.Category),
		Gate:              cr.Gate,
		Command:           art.argv,
		EnvOverrides:      art.tc.Env,
		UnsetEnv:          art.tc.UnsetEnv,
		ExitCode:          cr.ExitCode,
		DurationMS:        cr.DurationMS,
		PeakRSSBytes:      cr.PeakRSSBytes,
		PeakRSSLowerBytes: cr.PeakRSSLowerBytes,
		RSSIndeterminate:  cr.RSSIndeterminate,
		TimedOut:          cr.TimedOut,
		Oracle:            cr.Oracle,
		FailureReason:     cr.Message,
		InvocationCount:   cr.InvocationCount,
		FailedInvocation:  art.failedInvocation,
		StdinStreamed:     art.tc.StdinGen != nil,
	}

	bundle := ReproBundle{
		Meta:            meta,
		Expected:        art.expectedText,
		Actual:          art.actualBytes,
		Stderr:          art.procRes.Stderr,
		UsesSandbox:     art.tc.UsesSandbox(),
		SandboxFixtures: art.tc.Fixtures,
		SandboxSetupFS:  art.tc.SetupFS,
		Subcalls:        art.subcalls,
		Notes:           art.notes,
	}

	if art.stdinCap != nil {
		data, total, shaHex, truncated := art.stdinCap.snapshot()
		// If the child exited early (broken pipe) before draining StdinGen, regenerate the
		// full deterministic stream directly into a fresh bounded capturer so the repro bundle
		// still carries the complete input (or 64 KiB sample + exact full SHA-256).
		if art.tc.StdinGen != nil && (art.procRes.StdinWriteErr != nil || total == 0) {
			freshCap := newStdinStreamCapturer()
			if err := art.tc.StdinGen(freshCap); err == nil {
				fData, fTotal, fSHA, fTrunc := freshCap.snapshot()
				if fTotal > total {
					data, total, shaHex, truncated = fData, fTotal, fSHA, fTrunc
				}
			}
		}
		bundle.Meta.StdinBytes = total
		bundle.Meta.StdinSHA256 = shaHex
		bundle.Meta.StdinTruncated = truncated
		if truncated {
			bundle.StdinSample = data
		} else {
			bundle.Stdin = data
		}
	} else {
		bundle.Stdin = art.tc.Stdin
		bundle.Meta.StdinBytes = int64(len(art.tc.Stdin))
		if len(art.tc.Stdin) > 0 {
			sum := sha256.Sum256(art.tc.Stdin)
			bundle.Meta.StdinSHA256 = hex.EncodeToString(sum[:])
		}
	}

	reproDir, err := WriteReproBundle(r.Options.ReproDir, bundle)
	if err != nil {
		return ""
	}
	return reproDir
}

func (r *Runner) runSingleCase(
	ctx context.Context,
	s suites.ChallengeSuite,
	baseCmd []string,
	tc suites.TestCase,
	baseline Baseline,
) CaseResult {
	cr, _ := r.runSingleCaseInternal(ctx, s, baseCmd, tc, baseline, true)
	return cr
}

func (r *Runner) runSingleCaseInternal(
	ctx context.Context,
	s suites.ChallengeSuite,
	baseCmd []string,
	tc suites.TestCase,
	baseline Baseline,
	writeReproOnFail bool,
) (CaseResult, caseRunArtifacts) {
	cr := CaseResult{
		Name:            tc.Name,
		Category:        tc.Category,
		Gate:            tc.Category.Gate(),
		InvocationCount: 1,
	}
	if tc.Oracle != nil {
		cr.Oracle = tc.Oracle.Name()
	}

	argv := make([]string, 0, len(baseCmd)+len(tc.Argv))
	argv = append(argv, baseCmd...)
	argv = append(argv, tc.Argv...)

	art := caseRunArtifacts{
		tc:               tc,
		argv:             argv,
		failedInvocation: "primary",
	}

	workDir := r.Config.ResolvedWorkDir()
	if tc.UsesSandbox() {
		dir, cleanup, err := prepareSandbox(tc.Fixtures, tc.SetupFS)
		if err != nil {
			cr.Passed = false
			cr.Message = fmt.Sprintf("sandbox setup failed: %v", err)
			return cr, art
		}
		defer cleanup()
		workDir = dir
	}

	env := mergeEnv(r.Config.Env, tc.Env)
	timeout := tc.Timeout
	if timeout <= 0 {
		if tc.Category.Gate() == 2 {
			timeout = DefaultGate2Timeout
		} else {
			timeout = DefaultGate1Timeout
		}
	}

	// One shared case deadline covers primary execution AND every secondary act.Invoke / CustomRun sub-call.
	caseDeadline := time.Now().Add(timeout)

	var expectedText string
	var actualBytes []byte
	var subcalls []ReproSubcall

	if tc.CustomRun != nil {
		if cr.Oracle == "" {
			cr.Oracle = "CustomRun"
		}
		ctxCase, cancelCase := context.WithDeadline(ctx, caseDeadline)
		defer cancelCase()

		var managedMu sync.Mutex
		var managedProcs []suites.ManagedProc
		// Registered AFTER prepareSandbox's defer cleanup(), so LIFO order kills & waits
		// all still-open ManagedProcs BEFORE sandbox directory removal.
		defer func() {
			managedMu.Lock()
			procs := append([]suites.ManagedProc(nil), managedProcs...)
			managedMu.Unlock()
			for _, p := range procs {
				if p != nil {
					_ = p.Kill()
					_ = p.Wait(2 * time.Second)
				}
			}
		}()

		var maxBound atomic.Uint64
		var observedLaunch atomic.Bool
		observeBound := func(bound uint64) {
			observedLaunch.Store(true)
			for old := maxBound.Load(); bound > old; old = maxBound.Load() {
				if maxBound.CompareAndSwap(old, bound) {
					break
				}
			}
		}
		cctx := suites.CustomRunContext{
			SoakSeconds:    r.Options.SoakSeconds,
			Ctx:            ctxCase,
			BaseCmd:        append([]string(nil), baseCmd...),
			WorkDir:        workDir,
			CommandBaseDir: r.Config.ResolvedWorkDir(),
			Env:            cloneMap(env),
			UnsetEnv:       append([]string(nil), tc.UnsetEnv...),
			Timeout:        timeout,
			Deadline:       caseDeadline,
			MBaseBytes:     baseline.MBaseBytes,
			TBoot:          baseline.TBoot,
			RunProcess: func(subArgv []string, subWorkDir string, subEnv map[string]string, stdin []byte, subTimeout time.Duration) suites.SubprocessOutcome {
				if subWorkDir == "" {
					subWorkDir = workDir
				}
				rem := time.Until(caseDeadline)
				if rem <= 0 {
					return suites.SubprocessOutcome{ExitCode: -1, TimedOut: true}
				}
				effTimeout := subTimeout
				if effTimeout <= 0 || effTimeout > rem {
					effTimeout = rem
				}
				pRes := RunProcess(ctxCase, ProcessSpec{
					Argv:           subArgv,
					CommandBaseDir: r.Config.ResolvedWorkDir(),
					WorkDir:        subWorkDir,
					Env:            mergeEnv(env, subEnv),
					UnsetEnv:       tc.UnsetEnv,
					Stdin:          stdin,
					Timeout:        effTimeout,
				})
				if pRes.StartErr == nil {
					observeBound(pRes.PreExecRSSBoundBytes)
				}
				return suites.SubprocessOutcome{
					ExitCode:     pRes.ExitCode,
					Stdout:       pRes.Stdout,
					Stderr:       pRes.Stderr,
					Duration:     pRes.Duration,
					PeakRSSBytes: pRes.PeakRSSBytes,
					TimedOut:     pRes.TimedOut,
					StartErr:     pRes.StartErr,
				}
			},
			StartManaged: func(spec suites.ManagedProcSpec) (suites.ManagedProc, error) {
				resolved := spec
				if resolved.CommandBaseDir == "" {
					resolved.CommandBaseDir = r.Config.ResolvedWorkDir()
				}
				if resolved.WorkDir == "" {
					resolved.WorkDir = workDir
				}
				resolved.Env = mergeEnv(env, spec.Env)
				if resolved.UnsetEnv == nil {
					resolved.UnsetEnv = tc.UnsetEnv
				}
				mp, err := StartManagedProc(ctxCase, resolved)
				if err != nil {
					return nil, err
				}
				observeBound(backendRSSBound(mp.backend))
				managedMu.Lock()
				managedProcs = append(managedProcs, mp)
				managedMu.Unlock()
				return mp, nil
			},
			RunPTY: func(spec suites.PTYRunSpec) suites.PTYOutcome {
				resolved := spec
				if resolved.CommandBaseDir == "" {
					resolved.CommandBaseDir = r.Config.ResolvedWorkDir()
				}
				if resolved.WorkDir == "" {
					resolved.WorkDir = workDir
				}
				resolved.Env = mergeEnv(env, spec.Env)
				if resolved.UnsetEnv == nil {
					resolved.UnsetEnv = tc.UnsetEnv
				}
				rem := time.Until(caseDeadline)
				if rem <= 0 {
					return suites.PTYOutcome{ExitCode: -1, TimedOut: true}
				}
				if resolved.Timeout <= 0 || resolved.Timeout > rem {
					resolved.Timeout = rem
				}
				out := RunPTY(ctxCase, resolved)
				if out.StartErr == nil {
					observeBound(out.PreExecRSSBoundBytes)
				}
				return out
			},
			EnsureCCompiler:   EnsureCCompiler,
			BuildCFixtureExec: BuildCFixtureExec,
			BuildCFixtureLib:  BuildCFixtureLib,
		}

		cres := tc.CustomRun(cctx)
		cr.ExitCode = cres.ExitCode
		cr.TimedOut = cres.TimedOut || ctxCase.Err() == context.DeadlineExceeded
		cr.Duration = cres.Duration
		cr.DurationMS = durationMS(cres.Duration)
		bound := maxBound.Load()
		if !observedLaunch.Load() {
			bound = unixRSSBoundForCustom()
		}
		setCaseRSS(&cr, cres.PeakRSSBytes, rssLower(cres.PeakRSSBytes, bound), baseline)
		if cres.InvocationCount > 0 {
			cr.InvocationCount = cres.InvocationCount
		} else {
			cr.InvocationCount = 1
		}
		cr.Passed = cres.Passed
		cr.Message = cres.Message
		if cr.TimedOut && cr.Passed {
			cr.Passed = false
			if cr.Message == "" || cr.Message == "ok" {
				cr.Message = fmt.Sprintf("timed out after %s", timeout)
			}
		}

		art.procRes = ProcessResult{
			ExitCode:     cr.ExitCode,
			Duration:     cr.Duration,
			PeakRSSBytes: cr.PeakRSSBytes,
			TimedOut:     cr.TimedOut,
			Stderr:       cres.Stderr,
		}
		expectedText = cres.ExpectedText
		actualBytes = cres.ActualBytes
		art.notes = append([]string(nil), cres.Notes...)
		for i, sc := range cres.Subcalls {
			idx := sc.Index
			if idx <= 0 {
				idx = i + 1
			}
			subcalls = append(subcalls, ReproSubcall{
				Index:        idx,
				Command:      sc.Command,
				ExitCode:     sc.ExitCode,
				Duration:     sc.Duration,
				PeakRSSBytes: sc.PeakRSSBytes,
				TimedOut:     sc.TimedOut,
				StartErr:     sc.StartErr,
				Stdin:        sc.Stdin,
				Stdout:       sc.Stdout,
				Stderr:       sc.Stderr,
			})
		}
	} else {
		var stdinGen func(w io.Writer) error
		if tc.StdinGen != nil {
			capWriter := newStdinStreamCapturer()
			art.stdinCap = capWriter
			origGen := tc.StdinGen
			stdinGen = func(w io.Writer) error {
				return origGen(io.MultiWriter(w, capWriter))
			}
		}

		procRes := RunProcess(ctx, ProcessSpec{
			Argv:           argv,
			CommandBaseDir: r.Config.ResolvedWorkDir(),
			WorkDir:        workDir,
			Env:            env,
			UnsetEnv:       tc.UnsetEnv,
			Stdin:          tc.Stdin,
			StdinGen:       stdinGen,
			StdoutConsumer: tc.StdoutConsumer,
			Timeout:        timeout,
		})
		art.procRes = procRes

		cr.ExitCode = procRes.ExitCode
		cr.TimedOut = procRes.TimedOut
		cr.Duration = procRes.Duration
		cr.DurationMS = durationMS(procRes.Duration)
		maxLower := rssLower(procRes.PeakRSSBytes, procRes.PreExecRSSBoundBytes)
		setCaseRSS(&cr, procRes.PeakRSSBytes, maxLower, baseline)

		anySubTimedOut := false
		firstTimedOutSubIdx := 0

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

				subIdx := len(subcalls) + 1
				rem := time.Until(caseDeadline)
				if rem <= 0 {
					anySubTimedOut = true
					if firstTimedOutSubIdx == 0 {
						firstTimedOutSubIdx = subIdx
					}
					subcalls = append(subcalls, ReproSubcall{
						Index:    subIdx,
						Command:  fullArgv,
						ExitCode: -1,
						TimedOut: true,
						Stdin:    append([]byte(nil), subStdin...),
					})
					return oracle.Actual{}, fmt.Errorf("round-trip invocation #%d exceeded shared case timeout (%s)", subIdx, timeout)
				}

				subRes := RunProcess(ctx, ProcessSpec{
					Argv:           fullArgv,
					CommandBaseDir: r.Config.ResolvedWorkDir(),
					WorkDir:        workDir,
					Env:            env,
					UnsetEnv:       tc.UnsetEnv,
					Stdin:          subStdin,
					Timeout:        rem,
				})

				maxLower = max(maxLower, rssLower(subRes.PeakRSSBytes, subRes.PreExecRSSBoundBytes))
				rec := ReproSubcall{
					Index:        subIdx,
					Command:      fullArgv,
					ExitCode:     subRes.ExitCode,
					Duration:     subRes.Duration,
					PeakRSSBytes: subRes.PeakRSSBytes,
					TimedOut:     subRes.TimedOut,
					Stdin:        append([]byte(nil), subStdin...),
					Stdout:       subRes.Stdout,
					Stderr:       subRes.Stderr,
				}
				if subRes.StartErr != nil {
					rec.StartErr = subRes.StartErr.Error()
				}
				subcalls = append(subcalls, rec)

				if subRes.StartErr != nil {
					return oracle.Actual{}, subRes.StartErr
				}
				if subRes.TimedOut {
					anySubTimedOut = true
					if firstTimedOutSubIdx == 0 {
						firstTimedOutSubIdx = subIdx
					}
					return oracle.Actual{}, fmt.Errorf("round-trip invocation #%d timed out (shared case timeout %s)", subIdx, timeout)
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

		// Aggregate metrics across primary + all secondary act.Invoke sub-calls:
		//   PeakRSSBytes    = max(primary, all subcalls)
		//   Duration        = sum(primary, all subcalls)
		//   InvocationCount = 1 + len(subcalls)
		//   TimedOut        = primary.TimedOut || any(subcall.TimedOut)
		if len(subcalls) > 0 {
			totalDur := procRes.Duration
			maxPeak := procRes.PeakRSSBytes
			for _, sc := range subcalls {
				totalDur += sc.Duration
				if sc.PeakRSSBytes > maxPeak {
					maxPeak = sc.PeakRSSBytes
				}
			}
			cr.Duration = totalDur
			cr.DurationMS = durationMS(totalDur)
			setCaseRSS(&cr, maxPeak, maxLower, baseline)
			cr.InvocationCount = 1 + len(subcalls)
			if anySubTimedOut {
				cr.TimedOut = true
				cr.Passed = false
				if cr.Message == "" || cr.Message == "ok" {
					cr.Message = fmt.Sprintf("subcall_%d timed out (shared case timeout %s)", firstTimedOutSubIdx, timeout)
				}
				art.failedInvocation = fmt.Sprintf("subcall_%d", firstTimedOutSubIdx)
			} else if !cr.Passed {
				art.failedInvocation = fmt.Sprintf("subcall_%d", len(subcalls))
			}
		}
	}

	// Enforce spec-declared working RSS ceiling uniformly on Gate 1 cases (Gate 2 enforces after all scaling samples/retries).
	if tc.Category.Gate() == 1 {
		if limitWorking := tc.EffectiveMaxWorkingRSSBytes(); limitWorking > 0 {
			if rssMsg := checkRSS(&cr, baseline, limitWorking); rssMsg != "" {
				cr.Passed = false
				if cr.Message == "" || cr.Message == "ok" {
					cr.Message = rssMsg
				} else {
					cr.Message = cr.Message + "; " + rssMsg
				}
			}
		}
	}

	art.subcalls = subcalls
	art.expectedText = expectedText
	art.actualBytes = actualBytes

	if !cr.Passed && writeReproOnFail && r.Options.ReproDir != "" {
		cr.ReproDir = r.writeCaseRepro(s, tc.Name, cr, art)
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

	return cr, art
}

func formatRSSFailure(peak, working, limit, mBase, maxWorking uint64) string {
	return fmt.Sprintf(
		"peak RSS exceeded ceiling: got %.2f MiB (working %.2f MiB), limit %.2f MiB (M_base %.2f MiB + M_working %.2f MiB)",
		bytesToMiB(peak),
		bytesToMiB(working),
		bytesToMiB(limit),
		bytesToMiB(mBase),
		bytesToMiB(maxWorking),
	)
}

func (r *Runner) runStressCase(
	ctx context.Context,
	s suites.ChallengeSuite,
	baseCmd []string,
	tc suites.TestCase,
	baseline Baseline,
) CaseResult {
	var smallDur time.Duration
	smallInvCount := 1
	var maxPeakRSS, maxLowerRSS uint64
	var rssPeakArt *caseRunArtifacts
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
			CustomRun:      sc.SmallCustomRun,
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
		smallRes, smallArt := r.runSingleCaseInternal(ctx, s, baseCmd, smallTC, baseline, false)
		if !smallRes.Passed {
			smallRes.Name = tc.Name
			smallRes.Message = fmt.Sprintf("scaling baseline (N) failed: %s", smallRes.Message)
			smallRes.ReproDir = r.writeCaseRepro(s, tc.Name, smallRes, smallArt)
			return smallRes
		}
		smallDur = smallRes.Duration
		smallInvCount = smallRes.InvocationCount
		maxLowerRSS = max(maxLowerRSS, rssLowerValue(smallRes.PeakRSSLowerBytes, smallRes.PeakRSSBytes))
		if smallRes.PeakRSSBytes > maxPeakRSS {
			maxPeakRSS = smallRes.PeakRSSBytes
			cp := smallArt
			rssPeakArt = &cp
		}
	}

	// Run main (10N or primary stress) case and verify correctness + timeout first.
	res, mainArt := r.runSingleCaseInternal(ctx, s, baseCmd, tc, baseline, true)
	if !res.Passed {
		return res
	}
	maxLowerRSS = max(maxLowerRSS, rssLowerValue(res.PeakRSSLowerBytes, res.PeakRSSBytes))
	if res.PeakRSSBytes > maxPeakRSS {
		maxPeakRSS = res.PeakRSSBytes
		cp := mainArt
		rssPeakArt = &cp
	}

	limitWorking := tc.EffectiveMaxWorkingRSSBytes()
	if tc.Stress == nil && limitWorking == 0 {
		return res
	}

	var failures []string

	// Gate 2a: Asymptotic Scaling Ratio:
	//   (T(10N) - Inv(10N)*T_boot) / max(T(N) - Inv(N)*T_boot, minBase) <= rho_max.
	// Run all scaling samples & retries BEFORE enforcing the Peak RSS ceiling so any RSS spike
	// during retries is also caught!
	if hasScaling {
		sc := tc.Stress.Scaling
		minBase := sc.MinBaseDuration
		if minBase <= 0 {
			minBase = DefaultScalingMinBase
		}
		effSmall := smallDur
		effLarge := res.Duration
		largeInvCount := res.InvocationCount
		ratio := ComputeScalingRatioWithInvocations(effSmall, smallInvCount, effLarge, largeInvCount, baseline.TBoot, minBase)

		// De-flake against single-shot OS/scheduler jitter: if the first pair exceeds MaxRatio
		// and completed quickly (< 5s combined), sample 2 more (N, 10N) pairs and evaluate on medians.
		if sc.MaxRatio > 0 && ratio > sc.MaxRatio && (effSmall+effLarge) < 5*time.Second {
			smallSamples := []time.Duration{effSmall}
			largeSamples := []time.Duration{effLarge}
			retryFailed := false
			for attempt := 0; attempt < 2; attempt++ {
				sRes, sArt := r.runSingleCaseInternal(ctx, s, baseCmd, smallTC, baseline, false)
				if !sRes.Passed {
					sRes.Name = tc.Name
					sRes.Message = fmt.Sprintf("scaling baseline (N) failed on retry %d: %s", attempt+2, sRes.Message)
					sRes.ReproDir = r.writeCaseRepro(s, tc.Name, sRes, sArt)
					return sRes
				}
				maxLowerRSS = max(maxLowerRSS, rssLowerValue(sRes.PeakRSSLowerBytes, sRes.PeakRSSBytes))
				if sRes.PeakRSSBytes > maxPeakRSS {
					maxPeakRSS = sRes.PeakRSSBytes
					cp := sArt
					rssPeakArt = &cp
				}
				lRes, lArt := r.runSingleCaseInternal(ctx, s, baseCmd, tc, baseline, true)
				if !lRes.Passed {
					retryFailed = true
					res = lRes
					break
				}
				smallSamples = append(smallSamples, sRes.Duration)
				largeSamples = append(largeSamples, lRes.Duration)
				maxLowerRSS = max(maxLowerRSS, rssLowerValue(lRes.PeakRSSLowerBytes, lRes.PeakRSSBytes))
				if lRes.PeakRSSBytes > maxPeakRSS {
					maxPeakRSS = lRes.PeakRSSBytes
					cp := lArt
					rssPeakArt = &cp
				}
				mainArt = lArt
			}
			if retryFailed {
				return res
			}
			effSmall = medianDuration(smallSamples)
			effLarge = medianDuration(largeSamples)
			res.Duration = effLarge
			res.DurationMS = durationMS(effLarge)
			ratio = ComputeScalingRatioWithInvocations(effSmall, smallInvCount, effLarge, largeInvCount, baseline.TBoot, minBase)
		}

		smallDur = effSmall
		res.SmallDurationMS = durationMS(effSmall)
		res.ScalingRatio = ratio
		if sc.MaxRatio > 0 && ratio > sc.MaxRatio {
			failures = append(failures, fmt.Sprintf(
				"scaling ratio exceeded limit: ratio=%.2f > rho_max=%.2f (T(N)=%.1fms, T(10N)=%.1fms, T_boot=%.1fms, inv=%d/%d)",
				ratio, sc.MaxRatio, durationMS(effSmall), res.DurationMS, baseline.TBootMS, smallInvCount, largeInvCount,
			))
		}
	}

	// Update PeakRSS / WorkingRSS to the maximum seen across ALL primary, subcall, small, and retry runs.
	setCaseRSS(&res, maxPeakRSS, maxLowerRSS, baseline)

	// Gate 2b: Peak RSS ceiling: PeakRSS <= M_base + M_working (checked AFTER all sampling & retries!).
	rssExceeded := false
	if limitWorking > 0 {
		if rssMsg := checkRSS(&res, baseline, limitWorking); rssMsg != "" {
			rssExceeded = true
			failures = append(failures, rssMsg)
		}
	}

	// Gate 2c: Optional custom stress check.
	if tc.Stress != nil && tc.Stress.Check != nil {
		metrics := StressMetricsFromResult(res, smallDur, baseline)
		metrics.Stdout = mainArt.actualBytes
		metrics.Stderr = mainArt.procRes.Stderr
		if err := tc.Stress.Check(metrics); err != nil {
			failures = append(failures, err.Error())
		}
	}

	if len(failures) > 0 {
		res.Passed = false
		res.Message = strings.Join(failures, "; ")
		reproArt := mainArt
		if rssExceeded && rssPeakArt != nil {
			reproArt = *rssPeakArt
		}
		reproArt.expectedText = "Pass Gate 2 design-pressure thresholds"
		reproArt.actualBytes = []byte(res.Message + "\n")
		res.ReproDir = r.writeCaseRepro(s, tc.Name, res, reproArt)
	}

	return res
}

// ComputeScalingRatio computes (T(10N) - T_boot) / max(T(N) - T_boot, minBase).
func ComputeScalingRatio(tSmall, tLarge, tBoot, minBase time.Duration) float64 {
	return ComputeScalingRatioWithInvocations(tSmall, 1, tLarge, 1, tBoot, minBase)
}

// ComputeScalingRatioWithInvocations computes:
//
//	(T(10N) - invLarge*T_boot) / max(T(N) - invSmall*T_boot, minBase)
//
// so compound round-trip workloads (e.g., seal + open) subtract cold-start overhead cleanly per process launch.
func ComputeScalingRatioWithInvocations(tSmall time.Duration, invSmall int, tLarge time.Duration, invLarge int, tBoot, minBase time.Duration) float64 {
	if minBase <= 0 {
		minBase = DefaultScalingMinBase
	}
	if invSmall < 1 {
		invSmall = 1
	}
	if invLarge < 1 {
		invLarge = 1
	}
	num := tLarge - time.Duration(invLarge)*tBoot
	if num < 0 {
		num = 0
	}
	den := tSmall - time.Duration(invSmall)*tBoot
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
	peakLower := max(rssLowerValue(cr.PeakRSSLowerBytes, cr.PeakRSSBytes), rssLowerValue(res.PeakRSSLowerBytes, res.PeakRSSBytes))
	cr.PeakRSSBytes = max(cr.PeakRSSBytes, res.PeakRSSBytes)
	cr.PeakRSSLowerBytes = lowerIfUncertain(peakLower, cr.PeakRSSBytes)
	workLower := max(rssLowerValue(cr.PeakWorkingRSSLowerBytes, cr.PeakWorkingRSSBytes), rssLowerValue(res.WorkingRSSLowerBytes, res.WorkingRSSBytes))
	cr.PeakWorkingRSSBytes = max(cr.PeakWorkingRSSBytes, res.WorkingRSSBytes)
	cr.PeakWorkingRSSLowerBytes = lowerIfUncertain(workLower, cr.PeakWorkingRSSBytes)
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
