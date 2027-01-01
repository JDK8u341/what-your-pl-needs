package suites

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func s77StreamWindow() ChallengeSuite {
	return ChallengeSuite{
		ID:              77,
		Slug:            "stream-window",
		Title:           "Streaming Event-Time Windows, Watermarks & Checkpointed Recovery",
		Stage:           8,
		HostTier:        "L1+L3",
		HarnessMode:     "fs-sandbox",
		DesignPressures: []string{"DP-06", "DP-10", "DP-11"},
		Reuses:          []int{11, 20, 36, 47, 64},
		Cases: func() []TestCase {
			return []TestCase{
				{
					Name:        "smoke_tumbling_and_sliding_windows",
					Category:    "smoke",
					Description: "Tumbling and sliding event-time windows with watermark emission",
					Timeout:     15 * time.Second,
					CustomRun:   s77RunSmoke,
				},
				{
					Name:        "session_merge_late_side_output_and_kill_resume",
					Category:    "conformance",
					Description: "Session window bridge merging, late-event side output, and real Kill() + --resume exact output equivalence",
					Timeout:     25 * time.Second,
					CustomRun:   s77RunConformance,
				},
				{
					Name:        "malformed_event_and_bad_flags",
					Category:    "adversarial",
					Description: "Malformed JSONL event exits 1; missing window parameters exit 2",
					Timeout:     15 * time.Second,
					CustomRun:   s77RunAdversarial,
				},
				{
					Name:               "stress_100k_ooo_stream_checkpoint",
					Category:           "stress",
					Description:        "10,000 vs 100,000 out-of-order events unbroken vs SIGKILL checkpoint --resume byte-identical match within 64 MiB RSS",
					Timeout:            45 * time.Second,
					MaxWorkingRSSBytes: 32 * mib64,
					Stress: &StressSpec{
						MaxWorkingRSSBytes: 32 * mib64,
						Scaling: &ScalingSpec{
							MaxRatio:        25.0,
							SmallCustomRun:  s77MakeStress(10000),
							MinBaseDuration: 20 * time.Millisecond,
						},
					},
					CustomRun: s77MakeStress(100000),
				},
			}
		},
	}
}

func s77RunSmoke(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dir, clean, err := s8MakeDir(ctx, "s77-smoke")
	if err != nil {
		return CustomRunResult{Message: err.Error()}
	}
	defer clean()

	inPath := filepath.Join(dir, "events.jsonl")
	outPath := filepath.Join(dir, "out.jsonl")
	_ = s8WriteFile(inPath, []byte(
		`{"key":"k1","ts":1000,"val":10}`+"\n"+
			`{"key":"k1","ts":4000,"val":20}`+"\n"+
			`{"key":"k1","ts":12000,"val":5}`+"\n",
	))

	o := s8RunCLI(ctx, dir, nil, 10*time.Second, "run", "--input", inPath, "--window", "tumbling", "--size-ms", "10000", "--max-ooo-ms", "1000", "--out", outPath)
	if o.ExitCode != 0 {
		return s8Fail("tumbling run failed", 1, o.PeakRSSBytes, time.Since(start), o)
	}
	outBytes, _ := os.ReadFile(outPath)
	if !strings.Contains(string(outBytes), `"sum":30`) || !strings.Contains(string(outBytes), `"count":2`) {
		return s8Fail("unexpected tumbling output: "+string(outBytes), 1, o.PeakRSSBytes, time.Since(start), o)
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: o.PeakRSSBytes, InvocationCount: 1}
}

func s77BuildOOOEvents(nEvents int) []byte {
	rng := s7NewSplitMix64(77005)
	var buf bytes.Buffer
	for i := 0; i < nEvents; i++ {
		baseTs := int64(i) * 50
		jitter := int64(rng.next()%4000) - 2000
		ts := baseTs + jitter
		if ts < 0 {
			ts = 0
		}
		key := fmt.Sprintf("k%d", i%10)
		buf.WriteString(fmt.Sprintf(`{"key":"%s","ts":%d,"val":%d}`+"\n", key, ts, (i%7)+1))
	}
	return buf.Bytes()
}

func s77RunConformance(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dir, clean, err := s8MakeDir(ctx, "s77-conf")
	if err != nil {
		return CustomRunResult{Message: err.Error()}
	}
	defer clean()

	// 1. Session window merging + late side output
	sessIn := filepath.Join(dir, "sess.jsonl")
	sessOut := filepath.Join(dir, "sess_out.jsonl")
	lateOut := filepath.Join(dir, "late_out.jsonl")
	_ = s8WriteFile(sessIn, []byte(
		`{"key":"u1","ts":1000,"val":1}`+"\n"+
			`{"key":"u1","ts":6000,"val":2}`+"\n"+
			`{"key":"u1","ts":3500,"val":3}`+"\n"+ // bridges [1000..4000] & [6000..9000] (gap=3000)!
			`{"key":"u1","ts":20000,"val":4}`+"\n"+
			`{"key":"u1","ts":500,"val":99}`+"\n", // late past watermark!
	))
	o1 := s8RunCLI(ctx, dir, nil, 10*time.Second, "run",
		"--input", sessIn, "--window", "session", "--gap-ms", "3000",
		"--max-ooo-ms", "8000", "--allowed-lateness-ms", "0",
		"--out", sessOut, "--late-out", lateOut)
	if o1.ExitCode != 0 {
		return s8Fail("session run failed", 1, o1.PeakRSSBytes, time.Since(start), o1)
	}
	so, _ := os.ReadFile(sessOut)
	lo, _ := os.ReadFile(lateOut)
	if !strings.Contains(string(so), `"sum":6`) || !strings.Contains(string(lo), `"val":99`) {
		return s8Fail(fmt.Sprintf("session/late mismatch: out=%s late=%s", string(so), string(lo)), 1, o1.PeakRSSBytes, time.Since(start), o1)
	}

	// 2. Real Kill() + --resume exact equivalence against unbroken run
	evPath := filepath.Join(dir, "ooo.jsonl")
	_ = s8WriteFile(evPath, s77BuildOOOEvents(25000))
	unbrokenOut := filepath.Join(dir, "unbroken.jsonl")
	unbrokenLate := filepath.Join(dir, "unbroken_late.jsonl")
	resOut := filepath.Join(dir, "resumed.jsonl")
	resLate := filepath.Join(dir, "resumed_late.jsonl")
	ckptDir := filepath.Join(dir, "ckpt")

	oU := s8RunCLI(ctx, dir, nil, 15*time.Second, "run",
		"--input", evPath, "--window", "tumbling", "--size-ms", "5000", "--max-ooo-ms", "1500",
		"--out", unbrokenOut, "--late-out", unbrokenLate)
	peak := s7MaxU64(o1.PeakRSSBytes, oU.PeakRSSBytes)
	if oU.ExitCode != 0 {
		return s8Fail("unbroken run failed", 2, peak, time.Since(start), oU)
	}

	proc, err := s8StartProc(ctx, dir, 15*time.Second, "run",
		"--input", evPath, "--window", "tumbling", "--size-ms", "5000", "--max-ooo-ms", "1500",
		"--checkpoint-dir", ckptDir, "--checkpoint-every", "500",
		"--out", resOut, "--late-out", resLate)
	if err != nil {
		return s8Fail("start crashable run failed: "+err.Error(), 2, peak, time.Since(start), oU)
	}
	ckptFile := filepath.Join(ckptDir, "ckpt.bin")
	for wait := 0; wait < 400; wait++ {
		if _, serr := os.Stat(ckptFile); serr == nil {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	_ = proc.Kill()
	ko := proc.Wait(3 * time.Second)
	peak = s7MaxU64(peak, ko.PeakRSSBytes)

	oR := s8RunCLI(ctx, dir, nil, 15*time.Second, "run",
		"--input", evPath, "--window", "tumbling", "--size-ms", "5000", "--max-ooo-ms", "1500",
		"--checkpoint-dir", ckptDir, "--checkpoint-every", "500", "--resume",
		"--out", resOut, "--late-out", resLate)
	peak = s7MaxU64(peak, oR.PeakRSSBytes)
	if oR.ExitCode != 0 {
		return s8Fail("resume run failed", 4, peak, time.Since(start), oR)
	}
	b1, _ := os.ReadFile(unbrokenOut)
	b2, _ := os.ReadFile(resOut)
	if !bytes.Equal(b1, b2) {
		return s8Fail(fmt.Sprintf("Kill+resume output differs from unbroken: len1=%d len2=%d", len(b1), len(b2)), 4, peak, time.Since(start), oR)
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 4}
}

func s77RunAdversarial(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dir, clean, err := s8MakeDir(ctx, "s77-adv")
	if err != nil {
		return CustomRunResult{Message: err.Error()}
	}
	defer clean()

	badIn := filepath.Join(dir, "bad.jsonl")
	_ = s8WriteFile(badIn, []byte("{broken json\n"))
	o1 := s8RunCLI(ctx, dir, nil, 5*time.Second, "run", "--input", badIn, "--window", "tumbling", "--size-ms", "1000")
	if o1.ExitCode == 0 || len(bytes.TrimSpace(o1.Stderr)) == 0 {
		return s8Fail("expected malformed event failure", 1, o1.PeakRSSBytes, time.Since(start), o1)
	}
	o2 := s8RunCLI(ctx, dir, nil, 5*time.Second, "run", "--input", badIn, "--window", "tumbling")
	if o2.ExitCode != 2 {
		return s8Fail(fmt.Sprintf("expected exit 2, got %d", o2.ExitCode), 2, o1.PeakRSSBytes, time.Since(start), o2)
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: s7MaxU64(o1.PeakRSSBytes, o2.PeakRSSBytes), InvocationCount: 2}
}

func s77MakeStress(nEvents int) func(CustomRunContext) CustomRunResult {
	return func(ctx CustomRunContext) CustomRunResult {
		start := time.Now()
		dir, clean, err := s8MakeDir(ctx, "s77-stress")
		if err != nil {
			return CustomRunResult{Message: err.Error()}
		}
		defer clean()

		evPath := filepath.Join(dir, "events.jsonl")
		_ = s8WriteFile(evPath, s77BuildOOOEvents(nEvents))
		unbrokenOut := filepath.Join(dir, "unbroken.jsonl")
		resOut := filepath.Join(dir, "resumed.jsonl")
		late1 := filepath.Join(dir, "late-unbroken.jsonl")
		late2 := filepath.Join(dir, "late-resumed.jsonl")
		ckptDir := filepath.Join(dir, "ckpt")

		o1 := s8RunCLI(ctx, dir, nil, 30*time.Second, "run",
			"--input", evPath, "--window", "tumbling", "--size-ms", "10000", "--max-ooo-ms", "1500",
			"--out", unbrokenOut, "--late-out", late1)
		if o1.ExitCode != 0 {
			return s8Fail("unbroken stress failed", 1, o1.PeakRSSBytes, time.Since(start), o1)
		}

		// Crash at --stop-after N/2 (clean checkpoint trigger) or Kill & resume
		proc, err := s8StartProc(ctx, dir, 30*time.Second, "run",
			"--input", evPath, "--window", "tumbling", "--size-ms", "10000", "--max-ooo-ms", "1500",
			"--checkpoint-dir", ckptDir, "--checkpoint-every", "1000",
			"--out", resOut, "--late-out", late2)
		peak := o1.PeakRSSBytes
		if err != nil {
			return s8Fail("start stress kill run failed: "+err.Error(), 1, peak, time.Since(start), o1)
		}
		ckptFile := filepath.Join(ckptDir, "ckpt.bin")
		for wait := 0; wait < 400; wait++ {
			if _, serr := os.Stat(ckptFile); serr == nil {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		_ = proc.Kill()
		ko := proc.Wait(4 * time.Second)
		peak = s7MaxU64(peak, ko.PeakRSSBytes)

		o3 := s8RunCLI(ctx, dir, nil, 30*time.Second, "run",
			"--input", evPath, "--window", "tumbling", "--size-ms", "10000", "--max-ooo-ms", "1500",
			"--checkpoint-dir", ckptDir, "--checkpoint-every", "1000", "--resume",
			"--out", resOut, "--late-out", late2)
		peak = s7MaxU64(peak, o3.PeakRSSBytes)
		if o3.ExitCode != 0 {
			return s8Fail("stress resume failed", 3, peak, time.Since(start), o3)
		}
		for _, pair := range [][2]string{{unbrokenOut, resOut}, {late1, late2}} {
			a, e1 := os.ReadFile(pair[0])
			b, e2 := os.ReadFile(pair[1])
			if e1 != nil || e2 != nil || len(a) == 0 || !bytes.Equal(a, b) {
				return s8Fail(fmt.Sprintf("nonempty output mismatch: %s vs %s", filepath.Base(pair[0]), filepath.Base(pair[1])), 3, peak, time.Since(start), o3)
			}
		}
		return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 3}
	}
}
