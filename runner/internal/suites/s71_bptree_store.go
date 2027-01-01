package suites

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

func s71BPTreeStore() ChallengeSuite {
	return ChallengeSuite{
		ID:              71,
		Slug:            "bptree-store",
		Title:           "Disk-Backed B+Tree Engine with LRU-K Buffer Pool",
		Stage:           8,
		HostTier:        "L1+L3",
		HarnessMode:     "fs-sandbox",
		DesignPressures: []string{"DP-04", "DP-08", "DP-11", "DP-12"},
		Reuses:          []int{6, 11, 12, 16, 47},
		Cases: func() []TestCase {
			return []TestCase{
				{
					Name:        "smoke_crud_scan_and_persist",
					Category:    "smoke",
					Description: "Put, get, range scan, delete, and reopen persistence on disk-backed B+Tree",
					Timeout:     15 * time.Second,
					CustomRun:   s71RunSmoke,
				},
				{
					Name:        "differential_oracle_pool16_freelist_reuse",
					Category:    "conformance",
					Description: "20,000-op differential oracle under 16-page buffer pool, height>=3 splits, --verify invariants, and 90% delete freelist reuse",
					Timeout:     30 * time.Second,
					CustomRun:   s71RunDifferential,
				},
				{
					Name:        "corrupt_page_crc_and_bad_flags",
					Category:    "adversarial",
					Description: "Corrupting a leaf page triggers CRC-32 failure; unknown flags/subcommands exit 2",
					Timeout:     15 * time.Second,
					CustomRun:   s71RunAdversarial,
				},
				{
					Name:               "stress_50k_ops_16_page_pool",
					Category:           "stress",
					Description:        "5,000 vs 50,000 mixed put/get/delete/scan ops under bounded 16-page LRU-K pool",
					Timeout:            45 * time.Second,
					MaxWorkingRSSBytes: 64 * mib64,
					Stress: &StressSpec{
						MaxWorkingRSSBytes: 64 * mib64,
						Scaling: &ScalingSpec{
							MaxRatio:        20.0,
							SmallCustomRun:  s71MakeStress(5000),
							MinBaseDuration: 20 * time.Millisecond,
						},
					},
					CustomRun: s71MakeStress(50000),
				},
			}
		},
	}
}

func s71RunSmoke(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dir, clean, err := s8MakeDir(ctx, "s71-smoke")
	if err != nil {
		return CustomRunResult{Message: err.Error()}
	}
	defer clean()
	dbPath := filepath.Join(dir, "test.bpt")

	inv := 0
	var peak uint64
	run := func(args ...string) SubprocessOutcome {
		inv++
		o := s8RunCLI(ctx, dir, nil, 10*time.Second, args...)
		peak = s7MaxU64(peak, o.PeakRSSBytes)
		return o
	}

	for _, kv := range [][2]string{{"k01", "v1"}, {"k02", "v2"}, {"k03", "v3"}, {"k04", "v4"}} {
		if o := run("put", "--db", dbPath, "--key", kv[0], "--val", kv[1]); o.ExitCode != 0 {
			return s8Fail("put failed", inv, peak, time.Since(start), o)
		}
	}
	if o := run("delete", "--db", dbPath, "--key", "k02"); o.ExitCode != 0 {
		return s8Fail("delete failed", inv, peak, time.Since(start), o)
	}
	og := run("get", "--db", dbPath, "--key", "k03")
	if og.ExitCode != 0 || strings.TrimSpace(string(og.Stdout)) != "v3" {
		return s8Fail(fmt.Sprintf("get k03 got %q", string(og.Stdout)), inv, peak, time.Since(start), og)
	}
	oscan := run("scan", "--db", dbPath, "--start", "k01", "--end", "k04")
	if oscan.ExitCode != 0 || !strings.Contains(string(oscan.Stdout), "k01\tv1") || strings.Contains(string(oscan.Stdout), "k02\t") {
		return s8Fail("scan output mismatch: "+string(oscan.Stdout), inv, peak, time.Since(start), oscan)
	}
	ov := run("verify", "--db", dbPath)
	if ov.ExitCode != 0 {
		return s8Fail("verify failed", inv, peak, time.Since(start), ov)
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: inv}
}

func s71BuildBatch(nOps int, seed uint64, poolPages int) (stdin []byte, oracle map[string]string, liveKeys []string) {
	rng := s7NewSplitMix64(seed)
	oracle = make(map[string]string)
	var keys []string
	var buf bytes.Buffer
	for i := 0; i < nOps; i++ {
		op := rng.next() % 100
		if op < 55 || len(keys) == 0 {
			k := fmt.Sprintf("key_%06d", rng.next()%uint64(nOps/2+100))
			v := fmt.Sprintf("val_%08x_%04d_%s", rng.next()&0xFFFFFFFF, i, strings.Repeat("x", 150))
			buf.WriteString("PUT " + k + " " + v + "\n")
			if _, ok := oracle[k]; !ok {
				keys = append(keys, k)
			}
			oracle[k] = v
		} else if op < 75 {
			k := keys[int(rng.next()%uint64(len(keys)))]
			buf.WriteString("DEL " + k + "\n")
			delete(oracle, k)
		} else {
			k := keys[int(rng.next()%uint64(len(keys)))]
			buf.WriteString("GET " + k + "\n")
		}
	}
	_ = poolPages
	for k := range oracle {
		liveKeys = append(liveKeys, k)
	}
	sort.Strings(liveKeys)
	return buf.Bytes(), oracle, liveKeys
}

func s71RunDifferential(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dir, clean, err := s8MakeDir(ctx, "s71-diff")
	if err != nil {
		return CustomRunResult{Message: err.Error()}
	}
	defer clean()
	dbPath := filepath.Join(dir, "diff.bpt")

	batchIn, oracle, liveKeys := s71BuildBatch(20000, 71001, 16)
	inv := 0
	var peak uint64

	inv++
	o1 := s8RunCLI(ctx, dir, batchIn, 20*time.Second, "batch", "--db", dbPath, "--pool-pages", "16")
	peak = s7MaxU64(peak, o1.PeakRSSBytes)
	if o1.ExitCode != 0 {
		return s8Fail("batch failed", inv, peak, time.Since(start), o1)
	}

	inv++
	ov := s8RunCLI(ctx, dir, nil, 10*time.Second, "verify", "--db", dbPath, "--pool-pages", "16")
	peak = s7MaxU64(peak, ov.PeakRSSBytes)
	if ov.ExitCode != 0 {
		return s8Fail("verify after batch failed", inv, peak, time.Since(start), ov)
	}

	inv++
	ost1 := s8RunCLI(ctx, dir, nil, 10*time.Second, "stats", "--db", dbPath, "--pool-pages", "16")
	peak = s7MaxU64(peak, ost1.PeakRSSBytes)
	st1, err := s8ParseJSONObject(ost1.Stdout)
	if err != nil {
		return s8Fail(err.Error(), inv, peak, time.Since(start), ost1)
	}
	h1, _ := s7ToInt64(st1["height"])
	if h1 < 3 {
		return s8Fail(fmt.Sprintf("expected tree height >= 3, got %d (%s)", h1, string(ost1.Stdout)), inv, peak, time.Since(start), ost1)
	}

	// Verify ALL oracle live keys via batch GET
	var checkBuf bytes.Buffer
	limit := len(liveKeys)
	for i := 0; i < limit; i++ {
		checkBuf.WriteString("GET " + liveKeys[i] + "\n")
	}
	inv++
	og := s8RunCLI(ctx, dir, checkBuf.Bytes(), 10*time.Second, "batch", "--db", dbPath, "--pool-pages", "16")
	peak = s7MaxU64(peak, og.PeakRSSBytes)
	if og.ExitCode != 0 {
		return s8Fail("oracle verification batch failed", inv, peak, time.Since(start), og)
	}
	lines := strings.Split(strings.TrimRight(string(og.Stdout), "\r\n"), "\n")
	if len(lines) != limit {
		return s8Fail(fmt.Sprintf("expected %d GET lines, got %d", limit, len(lines)), inv, peak, time.Since(start), og)
	}
	for i := 0; i < limit; i++ {
		want := "VAL " + oracle[liveKeys[i]]
		if strings.TrimSpace(lines[i]) != want {
			return s8Fail(fmt.Sprintf("oracle mismatch for %s: got %q want %q", liveKeys[i], lines[i], want), inv, peak, time.Since(start), og)
		}
	}

	// Delete 90% of keys and verify freelist pages accumulate, then reinsert and verify reuse!
	var delBuf bytes.Buffer
	delN := (len(liveKeys) * 9) / 10
	for i := 0; i < delN; i++ {
		delBuf.WriteString("DEL " + liveKeys[i] + "\n")
	}
	inv++
	od := s8RunCLI(ctx, dir, delBuf.Bytes(), 15*time.Second, "batch", "--db", dbPath, "--pool-pages", "16")
	peak = s7MaxU64(peak, od.PeakRSSBytes)
	if od.ExitCode != 0 {
		return s8Fail("90% delete batch failed", inv, peak, time.Since(start), od)
	}
	inv++
	ost2 := s8RunCLI(ctx, dir, nil, 10*time.Second, "stats", "--db", dbPath)
	st2, err := s8ParseJSONObject(ost2.Stdout)
	if err != nil {
		return s8Fail(err.Error(), inv, peak, time.Since(start), ost2)
	}
	pagesBeforeReuse, _ := s7ToInt64(st2["page_count"])
	freeBeforeReuse, _ := s7ToInt64(st2["free_pages"])
	if freeBeforeReuse <= 0 {
		return s8Fail(fmt.Sprintf("expected free_pages > 0 after 90%% delete, got %s", string(ost2.Stdout)), inv, peak, time.Since(start), ost2)
	}

	// Reinsert 80% of deleted keys -> page_count should not grow significantly (freelist reuse!)
	var reBuf bytes.Buffer
	for i := 0; i < (delN*8)/10; i++ {
		reBuf.WriteString("PUT " + liveKeys[i] + " reused_" + fmt.Sprint(i) + "\n")
	}
	inv++
	or := s8RunCLI(ctx, dir, reBuf.Bytes(), 15*time.Second, "batch", "--db", dbPath, "--pool-pages", "16")
	peak = s7MaxU64(peak, or.PeakRSSBytes)
	if or.ExitCode != 0 {
		return s8Fail("reinsert batch failed", inv, peak, time.Since(start), or)
	}
	inv++
	ost3 := s8RunCLI(ctx, dir, nil, 10*time.Second, "stats", "--db", dbPath)
	st3, _ := s8ParseJSONObject(ost3.Stdout)
	pagesAfterReuse, _ := s7ToInt64(st3["page_count"])
	if pagesAfterReuse > pagesBeforeReuse+10 {
		return s8Fail(fmt.Sprintf("freelist not reused: page_count grew from %d to %d", pagesBeforeReuse, pagesAfterReuse), inv, peak, time.Since(start), ost3)
	}

	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: inv}
}

func s71RunAdversarial(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dir, clean, err := s8MakeDir(ctx, "s71-adv")
	if err != nil {
		return CustomRunResult{Message: err.Error()}
	}
	defer clean()
	dbPath := filepath.Join(dir, "adv.bpt")

	var buf bytes.Buffer
	for i := 0; i < 200; i++ {
		buf.WriteString(fmt.Sprintf("PUT k%04d val_%04d\n", i, i))
	}
	o := s8RunCLI(ctx, dir, buf.Bytes(), 10*time.Second, "batch", "--db", dbPath)
	if o.ExitCode != 0 {
		return s8Fail("seed batch failed", 1, o.PeakRSSBytes, time.Since(start), o)
	}

	// Corrupt byte inside page 1 (offset 4096 + 500)
	raw, err := os.ReadFile(dbPath)
	if err != nil || len(raw) < 8192 {
		return s8Fail("unexpected bpt file size", 1, o.PeakRSSBytes, time.Since(start), o)
	}
	raw[4096+500] ^= 0xFF
	_ = os.WriteFile(dbPath, raw, 0o644)

	ov := s8RunCLI(ctx, dir, nil, 10*time.Second, "verify", "--db", dbPath)
	if ov.ExitCode == 0 || len(bytes.TrimSpace(ov.Stderr)) == 0 {
		return s8Fail("expected verify to reject corrupt page", 2, s7MaxU64(o.PeakRSSBytes, ov.PeakRSSBytes), time.Since(start), ov)
	}

	ob := s8RunCLI(ctx, dir, nil, 5*time.Second, "bad-subcmd", "--db", dbPath)
	if ob.ExitCode != 2 {
		return s8Fail(fmt.Sprintf("expected exit 2 on unknown subcmd, got %d", ob.ExitCode), 3, ov.PeakRSSBytes, time.Since(start), ob)
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: s7MaxU64(o.PeakRSSBytes, ov.PeakRSSBytes), InvocationCount: 3}
}

func s71MakeStress(nOps int) func(CustomRunContext) CustomRunResult {
	return func(ctx CustomRunContext) CustomRunResult {
		start := time.Now()
		dir, clean, err := s8MakeDir(ctx, "s71-stress")
		if err != nil {
			return CustomRunResult{Message: err.Error()}
		}
		defer clean()
		dbPath := filepath.Join(dir, "stress.bpt")
		batchIn, oracle, liveKeys := s71BuildBatch(nOps, 71999, 16)
		o := s8RunCLI(ctx, dir, batchIn, 40*time.Second, "batch", "--db", dbPath, "--pool-pages", "16")
		if o.ExitCode != 0 {
			return s8Fail("stress batch failed", 1, o.PeakRSSBytes, time.Since(start), o)
		}
		var getBuf bytes.Buffer
		checkN := len(liveKeys)
		if checkN > 1000 {
			checkN = 1000
		}
		for i := 0; i < checkN; i++ {
			getBuf.WriteString("GET " + liveKeys[i] + "\n")
		}
		og := s8RunCLI(ctx, dir, getBuf.Bytes(), 20*time.Second, "batch", "--db", dbPath, "--pool-pages", "16")
		peak := s7MaxU64(o.PeakRSSBytes, og.PeakRSSBytes)
		if og.ExitCode != 0 {
			return s8Fail("stress GET verification failed", 2, peak, time.Since(start), og)
		}
		lines := strings.Split(strings.TrimRight(string(og.Stdout), "\r\n"), "\n")
		if len(lines) != checkN {
			return s8Fail(fmt.Sprintf("stress GET line count=%d want=%d", len(lines), checkN), 2, peak, time.Since(start), og)
		}
		for i := 0; i < checkN; i++ {
			if strings.TrimSpace(lines[i]) != "VAL "+oracle[liveKeys[i]] {
				return s8Fail(fmt.Sprintf("stress GET mismatch at %s", liveKeys[i]), 2, peak, time.Since(start), og)
			}
		}
		ov := s8RunCLI(ctx, dir, nil, 15*time.Second, "verify", "--db", dbPath, "--pool-pages", "16")
		peak = s7MaxU64(peak, ov.PeakRSSBytes)
		if ov.ExitCode != 0 {
			return s8Fail("stress verify failed", 3, peak, time.Since(start), ov)
		}
		return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 3}
	}
}
