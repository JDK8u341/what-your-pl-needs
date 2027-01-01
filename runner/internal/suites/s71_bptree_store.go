package suites

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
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
		DesignPressures: []string{"DP-05", "DP-07", "DP-11", "DP-12"},
		Reuses:          []int{12, 22, 24, 47},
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
					Description:        "5,000 vs 50,000 mixed put/get/delete/scan ops; verify every reply, five reopen checkpoints and the complete ordered state under a 16-page pool",
					Timeout:            60 * time.Second,
					MaxWorkingRSSBytes: 32 * mib64,
					Stress: &StressSpec{
						MaxWorkingRSSBytes: 32 * mib64,
						Scaling: &ScalingSpec{
							MaxRatio:        25.0,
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
	if oscan.ExitCode != 0 || s71MatchOutput(oscan.Stdout, []byte("k01\tv1\nk03\tv3\nk04\tv4\n")) != nil {
		return s8Fail("scan output mismatch: "+string(oscan.Stdout), inv, peak, time.Since(start), oscan)
	}
	ov := run("verify", "--db", dbPath)
	if ov.ExitCode != 0 {
		return s8Fail("verify failed", inv, peak, time.Since(start), ov)
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: inv}
}

type s71Checkpoint struct {
	stdin, want []byte
	live        int
}

type s71Workload struct {
	batches   []s71Checkpoint
	finalScan []byte
	keys      []string
}

// Finite, padded ASCII keys make numeric and lexical order identical. Looking
// up a bounded SCAN range in the oracle is O(range width), independent of the
// tested tree's representation. Every point-in-time response is recorded.
func s71BuildWorkload(nOps, chunk int, seed uint64) s71Workload {
	rng := s7NewSplitMix64(seed)
	values := make(map[string]string)
	names := make([]string, nOps/2+100)
	for i := range names {
		names[i] = fmt.Sprintf("key_%06d", i)
	}
	suffix := strings.Repeat("x", 150)
	var input, replies bytes.Buffer
	var work s71Workload
	for i := 0; i < nOps; i++ {
		op := rng.next() % 100
		idx := int(rng.next() % uint64(len(names)))
		key := names[idx]
		switch {
		case op < 55:
			value := fmt.Sprintf("val_%08x_%04d_%s", rng.next()&0xFFFFFFFF, i, suffix)
			fmt.Fprintf(&input, "PUT %s %s\n", key, value)
			values[key] = value
			replies.WriteString("OK\n")
		case op < 75:
			fmt.Fprintf(&input, "DEL %s\n", key)
			if _, present := values[key]; present {
				delete(values, key)
				replies.WriteString("OK\n")
			} else {
				replies.WriteString("MISS\n")
			}
		case op < 94:
			fmt.Fprintf(&input, "GET %s\n", key)
			if v, present := values[key]; present {
				fmt.Fprintf(&replies, "VAL %s\n", v)
			} else {
				replies.WriteString("MISS\n")
			}
		default:
			end := min(len(names)-1, idx+int(rng.next()%9))
			fmt.Fprintf(&input, "SCAN %s %s\n", key, names[end])
			var hits []string
			for _, k := range names[idx : end+1] {
				if _, ok := values[k]; ok {
					hits = append(hits, k)
				}
			}
			fmt.Fprintf(&replies, "COUNT %d\n", len(hits))
			for _, k := range hits {
				fmt.Fprintf(&replies, "%s\t%s\n", k, values[k])
			}
		}
		if (i+1)%chunk == 0 || i+1 == nOps {
			work.batches = append(work.batches, s71Checkpoint{input.Bytes(), replies.Bytes(), len(values)})
			input, replies = bytes.Buffer{}, bytes.Buffer{}
		}
	}
	var all bytes.Buffer
	for _, k := range names {
		if v, ok := values[k]; ok {
			work.keys = append(work.keys, k)
			fmt.Fprintf(&all, "%s\t%s\n", k, v)
		}
	}
	work.finalScan = all.Bytes()
	return work
}

func s71MatchOutput(got, want []byte) error {
	// Permit the same logical text on Windows. The generated tokens never
	// contain CR, LF, or TAB, so normalizing line endings cannot hide a value.
	if bytes.Equal(got, want) {
		return nil
	}
	if bytes.Contains(got, []byte("\r\n")) {
		got = bytes.ReplaceAll(got, []byte("\r\n"), []byte("\n"))
		if bytes.Equal(got, want) {
			return nil
		}
	}
	n := min(len(got), len(want))
	offset := 0
	for offset < n && got[offset] == want[offset] {
		offset++
	}
	return fmt.Errorf("first difference at byte %d (got %d bytes, want %d)", offset, len(got), len(want))
}

func s71CheckWorkload(ctx CustomRunContext, dir, dbPath string, w s71Workload, requireTall bool) CustomRunResult {
	start := time.Now()
	var peak uint64
	inv := 0
	run := func(input []byte, args ...string) SubprocessOutcome {
		inv++
		o := s8RunCLI(ctx, dir, input, 20*time.Second, args...)
		peak = s7MaxU64(peak, o.PeakRSSBytes)
		return o
	}
	for i, b := range w.batches {
		out := run(b.stdin, "batch", "--db", dbPath, "--pool-pages", "16")
		if out.ExitCode != 0 {
			return s8Fail(fmt.Sprintf("batch %d failed", i+1), inv, peak, time.Since(start), out)
		}
		if err := s71MatchOutput(out.Stdout, b.want); err != nil {
			return s8Fail(fmt.Sprintf("batch %d replies: %v", i+1, err), inv, peak, time.Since(start), out)
		}
		verify := run(nil, "verify", "--db", dbPath, "--pool-pages", "16")
		rep, err := s8ParseJSONObject(verify.Stdout)
		keys, hasKeys := s7ToInt64(rep["keys"])
		height, hasHeight := s7ToInt64(rep["height"])
		if verify.ExitCode != 0 || err != nil || rep["ok"] != true || !hasKeys || keys != int64(b.live) || !hasHeight || (requireTall && i == len(w.batches)-1 && height < 3) {
			return s8Fail(fmt.Sprintf("checkpoint %d verify mismatch, expected %d keys: %q", i+1, b.live, verify.Stdout), inv, peak, time.Since(start), verify)
		}
	}
	// A table-wide ordered scan after reopening covers every surviving value
	// (including values not selected by any GET) and catches stale deletions.
	all := run(nil, "scan", "--db", dbPath, "--pool-pages", "16", "--start", "key_", "--end", "key_~")
	if err := s71MatchOutput(all.Stdout, w.finalScan); all.ExitCode != 0 || err != nil {
		return s8Fail(fmt.Sprintf("final range scan: exit %d / %v", all.ExitCode, err), inv, peak, time.Since(start), all)
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: inv}
}

func s71RunDifferential(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dir, clean, err := s8MakeDir(ctx, "s71-diff")
	if err != nil {
		return CustomRunResult{Message: err.Error()}
	}
	defer clean()
	dbPath := filepath.Join(dir, "diff.bpt")

	// Preserve the existing 20k mixed workload and verify each 2k-op checkpoint.
	work := s71BuildWorkload(20000, 2000, 71001)
	checked := s71CheckWorkload(ctx, dir, dbPath, work, true)
	if !checked.Passed {
		return checked
	}
	inv, peak := checked.InvocationCount, checked.PeakRSSBytes
	liveKeys := work.keys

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
	if ost2.ExitCode != 0 || err != nil {
		return s8Fail("invalid stats before reuse", inv, peak, time.Since(start), ost2)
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
	st3, err := s8ParseJSONObject(ost3.Stdout)
	pagesAfterReuse, hasPages := s7ToInt64(st3["page_count"])
	if ost3.ExitCode != 0 || err != nil || !hasPages || pagesAfterReuse < 1 {
		return s8Fail("invalid stats after reuse", inv, peak, time.Since(start), ost3)
	}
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
		dir, clean, err := s8MakeDir(ctx, "s71-stress")
		if err != nil {
			return CustomRunResult{Message: err.Error()}
		}
		defer clean()
		dbPath := filepath.Join(dir, "stress.bpt")
		return s71CheckWorkload(ctx, dir, dbPath, s71BuildWorkload(nOps, nOps/5, 71999), nOps == 50000)
	}
}
