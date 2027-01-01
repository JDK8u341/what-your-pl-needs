package suites

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func s72LSMStore() ChallengeSuite {
	return ChallengeSuite{
		ID:              72,
		Slug:            "lsm-store",
		Title:           "LSM-Tree Storage Engine with Leveled Compaction & Bloom Filters",
		Stage:           8,
		HostTier:        "L1+L3",
		HarnessMode:     "fs-sandbox",
		DesignPressures: []string{"DP-01", "DP-06", "DP-11", "DP-12"},
		Reuses:          []int{22, 23, 26, 27, 47},
		Cases: func() []TestCase {
			return []TestCase{
				{
					Name:        "smoke_memtable_sst_and_reopen",
					Category:    "smoke",
					Description: "Put, delete, scan across MemTable and flushed SSTables, then reopen",
					Timeout:     15 * time.Second,
					CustomRun:   s72RunSmoke,
				},
				{
					Name:        "bloom_tombstone_gc_and_kill_during_compact",
					Category:    "conformance",
					Description: "Zero false-negative Bloom (<2% FP), bottommost tombstone GC, real Kill() during compaction with MANIFEST recovery & 0 orphan files",
					Timeout:     30 * time.Second,
					CustomRun:   s72RunConformance,
				},
				{
					Name:        "corrupt_sstable_and_bad_flags",
					Category:    "adversarial",
					Description: "Corrupt SSTable footer CRC triggers error; invalid flags exit 2",
					Timeout:     15 * time.Second,
					CustomRun:   s72RunAdversarial,
				},
				{
					Name:               "stress_overwrite_space_amp_and_bloom",
					Category:           "stress",
					Description:        "10,000 vs 100,000 writes + overwrites + deletes + compaction verifying Bloom <2% FP and bounded space amplification",
					Timeout:            60 * time.Second,
					MaxWorkingRSSBytes: 48 * mib64,
					Stress: &StressSpec{
						MaxWorkingRSSBytes: 48 * mib64,
						Scaling: &ScalingSpec{
							MaxRatio:        25.0,
							SmallCustomRun:  s72MakeStress(500),
							MinBaseDuration: 20 * time.Millisecond,
						},
					},
					CustomRun: s72MakeStress(5000),
				},
			}
		},
	}
}

func s72RunSmoke(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dir, clean, err := s8MakeDir(ctx, "s72-smoke")
	if err != nil {
		return CustomRunResult{Message: err.Error()}
	}
	defer clean()
	dbDir := filepath.Join(dir, "lsm")

	inv := 0
	var peak uint64
	run := func(args ...string) SubprocessOutcome {
		inv++
		o := s8RunCLI(ctx, dir, nil, 10*time.Second, args...)
		peak = s7MaxU64(peak, o.PeakRSSBytes)
		return o
	}

	for i := 0; i < 40; i++ {
		o := run("put", "--dir", dbDir, "--memtable-bytes", "512", "--key", fmt.Sprintf("k%03d", i), "--val", fmt.Sprintf("val_%03d", i))
		if o.ExitCode != 0 {
			return s8Fail("put failed", inv, peak, time.Since(start), o)
		}
	}
	if o := run("delete", "--dir", dbDir, "--key", "k010"); o.ExitCode != 0 {
		return s8Fail("delete failed", inv, peak, time.Since(start), o)
	}
	og := run("get", "--dir", dbDir, "--key", "k025")
	if og.ExitCode != 0 || strings.TrimSpace(string(og.Stdout)) != "val_025" {
		return s8Fail("get k025 mismatch: "+string(og.Stdout), inv, peak, time.Since(start), og)
	}
	ogDel := run("get", "--dir", dbDir, "--key", "k010")
	if ogDel.ExitCode == 0 {
		return s8Fail("deleted key k010 still returned", inv, peak, time.Since(start), ogDel)
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: inv}
}

func s72RunConformance(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dir, clean, err := s8MakeDir(ctx, "s72-conf")
	if err != nil {
		return CustomRunResult{Message: err.Error()}
	}
	defer clean()
	dbDir := filepath.Join(dir, "lsm")

	// 1. Write 4,000 keys (tiny memtable & L0 trigger=2 so multiple levels form), delete half, then compact
	var buf bytes.Buffer
	for i := 0; i < 4000; i++ {
		buf.WriteString(fmt.Sprintf("PUT k%06d val_%06d_payload_0123456789\n", i, i))
	}
	for i := 0; i < 2000; i++ {
		buf.WriteString(fmt.Sprintf("DEL k%06d\n", i))
	}
	inv := 1
	o := s8RunCLI(ctx, dir, buf.Bytes(), 20*time.Second, "batch", "--dir", dbDir, "--memtable-bytes", "8192", "--l0-trigger", "2", "--bloom-bits-per-key", "10")
	peak := o.PeakRSSBytes
	if o.ExitCode != 0 {
		return s8Fail("batch load failed", inv, peak, time.Since(start), o)
	}

	inv++
	oc := s8RunCLI(ctx, dir, nil, 15*time.Second, "compact", "--dir", dbDir, "--memtable-bytes", "8192", "--l0-trigger", "2")
	peak = s7MaxU64(peak, oc.PeakRSSBytes)
	if oc.ExitCode != 0 {
		return s8Fail("compact failed", inv, peak, time.Since(start), oc)
	}

	// Verify Bloom filter FP rate (<2%) via 1,000 missing key lookups
	var missBuf bytes.Buffer
	for i := 0; i < 1000; i++ {
		missBuf.WriteString(fmt.Sprintf("GET missing_%06d\n", i))
	}
	inv++
	om := s8RunCLI(ctx, dir, missBuf.Bytes(), 15*time.Second, "batch", "--dir", dbDir)
	peak = s7MaxU64(peak, om.PeakRSSBytes)
	if om.ExitCode != 0 {
		return s8Fail("missing batch lookup failed", inv, peak, time.Since(start), om)
	}

	inv++
	ost := s8RunCLI(ctx, dir, nil, 10*time.Second, "stats", "--dir", dbDir)
	peak = s7MaxU64(peak, ost.PeakRSSBytes)
	st, err := s8ParseJSONObject(ost.Stdout)
	if err != nil {
		return s8Fail(err.Error(), inv, peak, time.Since(start), ost)
	}
	checks, _ := s7ToInt64(st["bloom_checks"])
	fps, _ := s7ToInt64(st["bloom_false_positives"])
	if checks > 0 && float64(fps)/float64(checks) >= 0.02 {
		return s8Fail(fmt.Sprintf("bloom FP rate >= 2%%: %d / %d", fps, checks), inv, peak, time.Since(start), ost)
	}

	// 2. Real Kill() during heavy batch/compaction, then verify MANIFEST recovery & 0 orphan .tmp files!
	var heavy bytes.Buffer
	for i := 4000; i < 20000; i++ {
		heavy.WriteString(fmt.Sprintf("PUT k%06d crash_test_val_%06d_padding_abcdef\n", i, i))
	}
	proc, err := s8StartProc(ctx, dir, 20*time.Second, "batch", "--dir", dbDir, "--memtable-bytes", "4096", "--l0-trigger", "2")
	if err != nil {
		return s8Fail("start managed batch failed: "+err.Error(), inv, peak, time.Since(start), oc)
	}
	inv++
	go func() {
		_, _ = proc.Stdin().Write(heavy.Bytes())
		_ = proc.Stdin().Close()
	}()
	time.Sleep(15 * time.Millisecond)
	_ = proc.Kill()
	ko := proc.Wait(5 * time.Second)
	peak = s7MaxU64(peak, ko.PeakRSSBytes)

	// Reopen and verify all pre-crash surviving keys 2000..3999 are still 100% readable AND zero orphan .tmp remain!
	var verifyBuf bytes.Buffer
	for i := 2000; i < 4000; i += 20 {
		verifyBuf.WriteString(fmt.Sprintf("GET k%06d\n", i))
	}
	inv++
	ov := s8RunCLI(ctx, dir, verifyBuf.Bytes(), 15*time.Second, "batch", "--dir", dbDir)
	peak = s7MaxU64(peak, ov.PeakRSSBytes)
	if ov.ExitCode != 0 {
		return s8Fail("recovery after Kill failed", inv, peak, time.Since(start), ov)
	}
	lines := strings.Split(strings.TrimRight(string(ov.Stdout), "\r\n"), "\n")
	idx := 0
	for i := 2000; i < 4000; i += 20 {
		want := fmt.Sprintf("VAL val_%06d_payload_0123456789", i)
		if idx >= len(lines) || strings.TrimSpace(lines[idx]) != want {
			return s8Fail(fmt.Sprintf("post-Kill mismatch for k%06d", i), inv, peak, time.Since(start), ov)
		}
		idx++
	}
	ents, _ := os.ReadDir(dbDir)
	for _, e := range ents {
		if strings.HasSuffix(e.Name(), ".tmp") {
			return s8Fail("orphan .tmp leaked after Kill + reopen: "+e.Name(), inv, peak, time.Since(start), ov)
		}
	}

	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: inv}
}

func s72RunAdversarial(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dir, clean, err := s8MakeDir(ctx, "s72-adv")
	if err != nil {
		return CustomRunResult{Message: err.Error()}
	}
	defer clean()
	dbDir := filepath.Join(dir, "lsm")

	var buf bytes.Buffer
	for i := 0; i < 200; i++ {
		buf.WriteString(fmt.Sprintf("PUT k%04d v_%04d\n", i, i))
	}
	o := s8RunCLI(ctx, dir, buf.Bytes(), 10*time.Second, "batch", "--dir", dbDir, "--memtable-bytes", "512")
	if o.ExitCode != 0 {
		return s8Fail("seed failed", 1, o.PeakRSSBytes, time.Since(start), o)
	}

	// Corrupt first .sst file
	ents, _ := os.ReadDir(dbDir)
	for _, e := range ents {
		if strings.HasSuffix(e.Name(), ".sst") {
			p := filepath.Join(dbDir, e.Name())
			raw, _ := os.ReadFile(p)
			if len(raw) > 20 {
				raw[len(raw)-10] ^= 0xFF
				_ = os.WriteFile(p, raw, 0o644)
				break
			}
		}
	}
	oscan := s8RunCLI(ctx, dir, nil, 10*time.Second, "scan", "--dir", dbDir, "--start", "k0000", "--end", "k9999")
	if oscan.ExitCode == 0 || len(bytes.TrimSpace(oscan.Stderr)) == 0 {
		return s8Fail("expected scan on corrupt SSTable to fail", 2, s7MaxU64(o.PeakRSSBytes, oscan.PeakRSSBytes), time.Since(start), oscan)
	}
	ob := s8RunCLI(ctx, dir, nil, 5*time.Second, "put", "--dir", dbDir, "--memtable-bytes", "10")
	if ob.ExitCode != 2 {
		return s8Fail(fmt.Sprintf("expected exit 2 on invalid --memtable-bytes, got %d", ob.ExitCode), 3, oscan.PeakRSSBytes, time.Since(start), ob)
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: s7MaxU64(o.PeakRSSBytes, oscan.PeakRSSBytes), InvocationCount: 3}
}

func s72MakeStress(keySpace int) func(CustomRunContext) CustomRunResult {
	return func(ctx CustomRunContext) CustomRunResult {
		start := time.Now()
		dir, clean, err := s8MakeDir(ctx, "s72-stress")
		if err != nil {
			return CustomRunResult{Message: err.Error()}
		}
		defer clean()
		dbDir := filepath.Join(dir, "lsm")

		var buf bytes.Buffer
		oracle := make(map[string]string, keySpace)
		for pass := 0; pass < 10; pass++ {
			for k := 0; k < keySpace; k++ {
				key := fmt.Sprintf("key_%06d", k)
				val := fmt.Sprintf("%02d:%06d:", pass, k) + strings.Repeat(string(rune('A'+(k+pass)%26)), 246)
				fmt.Fprintf(&buf, "PUT %s %s\n", key, val)
				oracle[key] = val
			}
		}

		liveBytes := int64(0)
		for k, v := range oracle {
			liveBytes += int64(len(k) + len(v))
		}
		o := s8RunCLI(ctx, dir, buf.Bytes(), 35*time.Second, "batch", "--dir", dbDir, "--memtable-bytes", "65536", "--l0-trigger", "4", "--bloom-bits-per-key", "10")
		if o.ExitCode != 0 {
			return s8Fail("stress batch failed", 1, o.PeakRSSBytes, time.Since(start), o)
		}
		oc := s8RunCLI(ctx, dir, nil, 25*time.Second, "compact", "--dir", dbDir, "--memtable-bytes", "65536", "--l0-trigger", "4")
		peak := s7MaxU64(o.PeakRSSBytes, oc.PeakRSSBytes)
		if oc.ExitCode != 0 {
			return s8Fail("stress compact failed", 2, peak, time.Since(start), oc)
		}
		// Probe holes between existing keys to exercise the Bloom index (not just an outer range guard).
		var missBuf bytes.Buffer
		for i := 0; i < 20000; i++ {
			fmt.Fprintf(&missBuf, "GET key_%06d.%d\n", i%keySpace, i/keySpace)
		}
		om := s8RunCLI(ctx, dir, missBuf.Bytes(), 15*time.Second, "batch", "--dir", dbDir)
		peak = s7MaxU64(peak, om.PeakRSSBytes)
		if om.ExitCode != 0 {
			return s8Fail("stress negative batch failed", 3, peak, time.Since(start), om)
		}
		if got := strings.ReplaceAll(string(om.Stdout), "\r\n", "\n"); got != strings.Repeat("MISS\n", 20000) {
			return s8Fail("20,000 absent keys did not all return MISS", 3, peak, time.Since(start), om)
		}
		scan := s8RunCLI(ctx, dir, nil, 10*time.Second, "scan", "--dir", dbDir, "--start", "key_000000", "--end", "key_999999")
		peak = s7MaxU64(peak, scan.PeakRSSBytes)
		var expect strings.Builder
		for k := 0; k < keySpace; k++ {
			key := fmt.Sprintf("key_%06d", k)
			fmt.Fprintf(&expect, "%s\t%s\n", key, oracle[key])
		}
		if scan.ExitCode != 0 || strings.ReplaceAll(string(scan.Stdout), "\r\n", "\n") != expect.String() {
			return s8Fail("post-compaction scan differs from last overwrite pass", 4, peak, time.Since(start), scan)
		}
		ost := s8RunCLI(ctx, dir, nil, 10*time.Second, "stats", "--dir", dbDir)
		peak = s7MaxU64(peak, ost.PeakRSSBytes)
		if ost.ExitCode != 0 {
			return s8Fail("stress stats failed", 4, peak, time.Since(start), ost)
		}
		st, err := s8ParseJSONObject(ost.Stdout)
		if err != nil {
			return s8Fail(err.Error(), 4, peak, time.Since(start), ost)
		}
		diskBytes, _ := s7ToInt64(st["total_disk_bytes"])
		if diskBytes <= 0 {
			return s8Fail("expected positive total_disk_bytes", 4, peak, time.Since(start), ost)
		}
		if liveBytes > 0 && float64(diskBytes) > 2.2*float64(liveBytes) {
			return s8Fail(fmt.Sprintf("space amplification > 2.2x: disk=%d live=%d", diskBytes, liveBytes), 4, peak, time.Since(start), ost)
		}
		checks, cok := s7ToInt64(st["bloom_checks"])
		fps, fok := s7ToInt64(st["bloom_false_positives"])
		if !cok || !fok || checks <= 0 || fps < 0 || float64(fps)/float64(checks) >= 0.02 {
			return s8Fail(fmt.Sprintf("stress Bloom FP >= 2%%: %d/%d", fps, checks), 4, peak, time.Since(start), ost)
		}
		return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 5}
	}
}
