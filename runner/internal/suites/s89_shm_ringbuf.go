package suites

import (
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/runner/internal/fixtures"
)

func s89ShmRingbuf() ChallengeSuite {
	return ChallengeSuite{
		ID:              89,
		Slug:            "shm-ringbuf",
		Title:           "Shared-Memory / File-Backed Ring Buffer IPC",
		Stage:           9,
		HostTier:        "L1+L3+L6",
		HarnessMode:     "ffi-abi-fixture",
		DesignPressures: []string{"DP-05", "DP-06", "DP-08", "DP-15"},
		Reuses:          []int{12, 22, 24},
		Cases: func() []TestCase {
			return []TestCase{
				{
					Name:        "shm_dual_process_wraparound",
					Category:    "smoke",
					Description: "SUT Producer <-> SUT Consumer over 1 MiB ring file in both mmap-atomic and file-lock modes",
					Timeout:     25 * time.Second,
					CustomRun:   s89RunSmoke,
				},
				{
					Name:        "shm_c_helper_cross_interop",
					Category:    "conformance",
					Description: "C helper <-> SUT Producer/Consumer cross-interop in both mmap-atomic and file-lock modes",
					Timeout:     30 * time.Second,
					CustomRun:   s89RunCInterop,
				},
				{
					Name:        "shm_peer_kill_timeout_and_crc_corrupt",
					Category:    "adversarial",
					Description: "Peer timeout/stall detection, CRC-32 payload corruption detection, and invalid header magic exit 1",
					Timeout:     20 * time.Second,
					CustomRun:   s89RunAdversarial,
				},
				{
					Name:               "stress_50mb_over_1mb_ring",
					Category:           "stress",
					Description:        "Transfer N=5,000 vs 10N=50,000 frames (~50 MiB) over constant 1 MiB ring file within 16 MiB working RSS",
					Timeout:            60 * time.Second,
					MaxWorkingRSSBytes: 16 * mib64,
					Stress: &StressSpec{
						MaxWorkingRSSBytes: 16 * mib64,
						Scaling: &ScalingSpec{
							MaxRatio:        25.0,
							SmallCustomRun:  s89MakeStress(5000),
							MinBaseDuration: 30 * time.Millisecond,
						},
					},
					CustomRun: s89MakeStress(50000),
				},
			}
		},
	}
}

func s89RunPair(ctx CustomRunContext, prodArgv, consArgv []string, workDir string, timeout time.Duration) (SubprocessOutcome, SubprocessOutcome) {
	if ctx.Ctx != nil && ctx.Ctx.Err() != nil {
		errOut := SubprocessOutcome{ExitCode: -1, TimedOut: true, Stderr: []byte(ctx.Ctx.Err().Error())}
		return errOut, errOut
	}
	if ctx.RunProcess == nil {
		errOut := SubprocessOutcome{ExitCode: -1, Stderr: []byte("RunProcess callback is nil")}
		return errOut, errOut
	}
	var wg sync.WaitGroup
	var po, co SubprocessOutcome
	wg.Add(2)
	go func() {
		defer wg.Done()
		po = ctx.RunProcess(prodArgv, workDir, ctx.Env, nil, s9Remaining(ctx, timeout))
	}()
	go func() {
		defer wg.Done()
		co = ctx.RunProcess(consArgv, workDir, ctx.Env, nil, s9Remaining(ctx, timeout))
	}()
	wg.Wait()
	return po, co
}

func s89RunSmoke(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	if ctx.Ctx != nil && ctx.Ctx.Err() != nil {
		return CustomRunResult{Message: ctx.Ctx.Err().Error(), TimedOut: true}
	}
	dir, clean, err := s9MakeDir(ctx, "s89-smoke")
	if err != nil {
		return CustomRunResult{Message: err.Error()}
	}
	defer clean()

	var peak uint64
	inv := 0
	for _, mode := range []string{"mmap-atomic", "file-lock"} {
		ringFile := filepath.Join(dir, "ring_"+mode+".dat")
		pSha := filepath.Join(dir, "prod_"+mode+".sha")
		cSha := filepath.Join(dir, "cons_"+mode+".sha")
		pArgv := append(append([]string(nil), ctx.BaseCmd...), "--ring-file", ringFile, "--mode", "produce", "--sync-mode", mode, "--count", "2000", "--seed", "101", "--out-sha", pSha)
		cArgv := append(append([]string(nil), ctx.BaseCmd...), "--ring-file", ringFile, "--mode", "consume", "--sync-mode", mode, "--count", "2000", "--seed", "101", "--out-sha", cSha)
		po, co := s89RunPair(ctx, pArgv, cArgv, dir, 15*time.Second)
		inv += 2
		peak = s7MaxU64(peak, s7MaxU64(po.PeakRSSBytes, co.PeakRSSBytes))
		if po.ExitCode != 0 || co.ExitCode != 0 {
			return s9Fail(fmt.Sprintf("%s pair failed: prod=%d(%s) cons=%d(%s)", mode, po.ExitCode, string(po.Stderr), co.ExitCode, string(co.Stderr)), inv, peak, time.Since(start), co)
		}
		pb, _ := os.ReadFile(pSha)
		cb, _ := os.ReadFile(cSha)
		digest := strings.TrimSpace(string(pb))
		_, xerr := hex.DecodeString(digest)
		if digest != strings.TrimSpace(string(cb)) || len(digest) != 64 || strings.ToLower(digest) != digest || xerr != nil {
			return CustomRunResult{Message: fmt.Sprintf("%s SHA mismatch: prod=%q cons=%q", mode, string(pb), string(cb)), PeakRSSBytes: peak, Duration: time.Since(start), InvocationCount: inv}
		}
		st, err := os.Stat(ringFile)
		if err != nil {
			return CustomRunResult{Message: fmt.Sprintf("missing ring: %v", err), PeakRSSBytes: peak, Duration: time.Since(start), InvocationCount: inv}
		}
		if st.Size() != 1048576 {
			return CustomRunResult{Message: fmt.Sprintf("%s ring size=%d want 1048576", mode, st.Size()), PeakRSSBytes: peak, Duration: time.Since(start), InvocationCount: inv}
		}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: inv}
}

func s89RunCInterop(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	if ctx.Ctx != nil && ctx.Ctx.Err() != nil {
		return CustomRunResult{Message: ctx.Ctx.Err().Error(), TimedOut: true}
	}
	cHelper, err := ctx.BuildCFixtureExec("ringbuf_c_helper", map[string][]byte{
		"ringbuf_c_helper.c": fixtures.RingbufCHelperC,
	})
	if err != nil {
		return CustomRunResult{Message: "compile ringbuf_c_helper: " + err.Error(), Duration: time.Since(start)}
	}

	dir, clean, err := s9MakeDir(ctx, "s89-cinterop")
	if err != nil {
		return CustomRunResult{Message: err.Error()}
	}
	defer clean()

	var peak uint64
	inv := 0
	for _, mode := range []string{"mmap-atomic", "file-lock"} {
		// 1. C produces -> SUT consumes
		ring1 := filepath.Join(dir, "c2go_"+mode+".dat")
		pSha1 := filepath.Join(dir, "c2go_p_"+mode+".sha")
		cSha1 := filepath.Join(dir, "c2go_c_"+mode+".sha")
		po, co := s89RunPair(ctx,
			[]string{cHelper, "--ring-file", ring1, "--mode", "produce", "--sync-mode", mode, "--count", "5000", "--seed", "77", "--out-sha", pSha1},
			append(append([]string(nil), ctx.BaseCmd...), "--ring-file", ring1, "--mode", "consume", "--sync-mode", mode, "--count", "5000", "--seed", "77", "--out-sha", cSha1),
			dir, 20*time.Second)
		inv++ // Count SUT invocation
		peak = s7MaxU64(peak, co.PeakRSSBytes)
		if po.ExitCode != 0 || co.ExitCode != 0 {
			return s9Fail(fmt.Sprintf("C->SUT (%s) failed: c=%d(%s) sut=%d(%s)", mode, po.ExitCode, string(po.Stderr), co.ExitCode, string(co.Stderr)), inv, peak, time.Since(start), co)
		}
		pb, _ := os.ReadFile(pSha1)
		cb, _ := os.ReadFile(cSha1)
		if strings.TrimSpace(string(pb)) != strings.TrimSpace(string(cb)) {
			return CustomRunResult{Message: fmt.Sprintf("C->SUT (%s) SHA mismatch", mode), PeakRSSBytes: peak, Duration: time.Since(start), InvocationCount: inv}
		}

		// 2. SUT produces -> C consumes
		ring2 := filepath.Join(dir, "go2c_"+mode+".dat")
		pSha2 := filepath.Join(dir, "go2c_p_"+mode+".sha")
		cSha2 := filepath.Join(dir, "go2c_c_"+mode+".sha")
		po2, co2 := s89RunPair(ctx,
			append(append([]string(nil), ctx.BaseCmd...), "--ring-file", ring2, "--mode", "produce", "--sync-mode", mode, "--count", "5000", "--seed", "88", "--out-sha", pSha2),
			[]string{cHelper, "--ring-file", ring2, "--mode", "consume", "--sync-mode", mode, "--count", "5000", "--seed", "88", "--out-sha", cSha2},
			dir, 20*time.Second)
		inv++
		peak = s7MaxU64(peak, po2.PeakRSSBytes)
		if po2.ExitCode != 0 || co2.ExitCode != 0 {
			return s9Fail(fmt.Sprintf("SUT->C (%s) failed: sut=%d(%s) c=%d(%s)", mode, po2.ExitCode, string(po2.Stderr), co2.ExitCode, string(co2.Stderr)), inv, peak, time.Since(start), po2)
		}
		pb2, _ := os.ReadFile(pSha2)
		cb2, _ := os.ReadFile(cSha2)
		if strings.TrimSpace(string(pb2)) != strings.TrimSpace(string(cb2)) {
			return CustomRunResult{Message: fmt.Sprintf("SUT->C (%s) SHA mismatch", mode), PeakRSSBytes: peak, Duration: time.Since(start), InvocationCount: inv}
		}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: inv}
}

func s89RunAdversarial(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dir, clean, err := s9MakeDir(ctx, "s89-adv")
	if err != nil {
		return CustomRunResult{Message: err.Error()}
	}
	defer clean()

	// (a) Peer stall timeout: produce 1 frame, consumer expects 2 -> times out within 250ms & exits 1
	ringStall := filepath.Join(dir, "stall.dat")
	o1 := s9RunCLI(ctx, dir, nil, 5*time.Second, "--ring-file", ringStall, "--mode", "produce", "--sync-mode", "mmap-atomic", "--count", "1", "--seed", "1")
	if o1.ExitCode != 0 {
		return s9Fail("produce 1 failed", 1, o1.PeakRSSBytes, time.Since(start), o1)
	}
	o2 := s9RunCLI(ctx, dir, nil, 5*time.Second, "--ring-file", ringStall, "--mode", "consume", "--sync-mode", "mmap-atomic", "--count", "2", "--peer-timeout-ms", "200")
	peak := s7MaxU64(o1.PeakRSSBytes, o2.PeakRSSBytes)
	if o2.ExitCode != 1 || len(strings.TrimSpace(string(o2.Stderr))) == 0 {
		return s9Fail(fmt.Sprintf("expected exit 1 on peer stall timeout, got %d", o2.ExitCode), 2, peak, time.Since(start), o2)
	}

	// (b) Corrupt 1 byte inside ring payload -> CRC-32 mismatch -> exit 1
	ringCRC := filepath.Join(dir, "crc.dat")
	o3 := s9RunCLI(ctx, dir, nil, 5*time.Second, "--ring-file", ringCRC, "--mode", "produce", "--sync-mode", "mmap-atomic", "--count", "1", "--seed", "5")
	peak = s7MaxU64(peak, o3.PeakRSSBytes)
	if o3.ExitCode != 0 {
		return s9Fail("produce crc failed", 3, peak, time.Since(start), o3)
	}
	raw, err := os.ReadFile(ringCRC)
	if err != nil || len(raw) <= 74 {
		return s9Fail("missing or short test ring", 3, peak, time.Since(start), o3)
	}
	raw[64+10] ^= 0xFF
	_ = os.WriteFile(ringCRC, raw, 0o644)
	o4 := s9RunCLI(ctx, dir, nil, 5*time.Second, "--ring-file", ringCRC, "--mode", "consume", "--sync-mode", "mmap-atomic", "--count", "1", "--peer-timeout-ms", "300")
	peak = s7MaxU64(peak, o4.PeakRSSBytes)
	if o4.ExitCode != 1 || len(strings.TrimSpace(string(o4.Stderr))) == 0 {
		return s9Fail(fmt.Sprintf("expected exit 1 on CRC corruption, got %d", o4.ExitCode), 4, peak, time.Since(start), o4)
	}

	// (c) Invalid header magic -> exit 1
	badMagic := filepath.Join(dir, "badmagic.dat")
	bad := make([]byte, 1048576)
	copy(bad[:8], "BADMAGIC")
	_ = s9WriteFile(badMagic, bad)
	o5 := s9RunCLI(ctx, dir, nil, 5*time.Second, "--ring-file", badMagic, "--mode", "consume", "--sync-mode", "mmap-atomic", "--count", "1", "--peer-timeout-ms", "300")
	peak = s7MaxU64(peak, o5.PeakRSSBytes)
	if o5.ExitCode != 1 || len(strings.TrimSpace(string(o5.Stderr))) == 0 {
		return s9Fail(fmt.Sprintf("expected exit 1 on bad header magic, got %d", o5.ExitCode), 5, peak, time.Since(start), o5)
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 5}
}

func s89MakeStress(count int) func(CustomRunContext) CustomRunResult {
	return func(ctx CustomRunContext) CustomRunResult {
		if ctx.Ctx != nil && ctx.Ctx.Err() != nil {
			return CustomRunResult{Message: ctx.Ctx.Err().Error(), TimedOut: true}
		}
		dir, clean, err := s9MakeDir(ctx, fmt.Sprintf("s89-stress-%d", count))
		if err != nil {
			return CustomRunResult{Message: err.Error()}
		}
		defer clean()

		ringFile := filepath.Join(dir, "ring.dat")
		pSha := filepath.Join(dir, "prod.sha")
		cSha := filepath.Join(dir, "cons.sha")
		cStr := fmt.Sprintf("%d", count)
		pArgv := append(append([]string(nil), ctx.BaseCmd...), "--ring-file", ringFile, "--mode", "produce", "--sync-mode", "mmap-atomic", "--count", cStr, "--seed", "2026", "--out-sha", pSha, "--peer-timeout-ms", "15000")
		cArgv := append(append([]string(nil), ctx.BaseCmd...), "--ring-file", ringFile, "--mode", "consume", "--sync-mode", "mmap-atomic", "--count", cStr, "--seed", "2026", "--out-sha", cSha, "--peer-timeout-ms", "15000")

		t0 := time.Now()
		po, co := s89RunPair(ctx, pArgv, cArgv, dir, 50*time.Second)
		dur := time.Since(t0)
		peak := s7MaxU64(po.PeakRSSBytes, co.PeakRSSBytes)
		if po.ExitCode != 0 || co.ExitCode != 0 {
			return s9Fail(fmt.Sprintf("stress ringbuf failed: prod=%d(%s) cons=%d(%s)", po.ExitCode, string(po.Stderr), co.ExitCode, string(co.Stderr)), 2, peak, dur, co)
		}
		pb, _ := os.ReadFile(pSha)
		cb, _ := os.ReadFile(cSha)
		digest := strings.TrimSpace(string(pb))
		_, xerr := hex.DecodeString(digest)
		if digest != strings.TrimSpace(string(cb)) || len(digest) != 64 || strings.ToLower(digest) != digest || xerr != nil {
			return CustomRunResult{Message: "stress SHA mismatch", PeakRSSBytes: peak, Duration: dur, InvocationCount: 2}
		}
		st, err := os.Stat(ringFile)
		if err != nil {
			return CustomRunResult{Message: err.Error(), PeakRSSBytes: peak, Duration: dur, InvocationCount: 2}
		}
		if st.Size() != 1048576 {
			return CustomRunResult{Message: fmt.Sprintf("ring size changed to %d", st.Size()), PeakRSSBytes: peak, Duration: dur, InvocationCount: 2}
		}
		if cnt := s8CountDirFiles(dir); cnt != 3 {
			return CustomRunResult{Message: fmt.Sprintf("unexpected temp files in %s (count=%d want 3)", dir, cnt), PeakRSSBytes: peak, Duration: dur, InvocationCount: 2}
		}
		return CustomRunResult{Passed: true, Duration: dur, PeakRSSBytes: peak, InvocationCount: 2}
	}
}
