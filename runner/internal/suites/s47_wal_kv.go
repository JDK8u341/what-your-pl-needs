package suites

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

func suite47WalKV() ChallengeSuite {
	return ChallengeSuite{
		ID:              47,
		Slug:            "wal-kv",
		Title:           "Crash-Safe Append-Only Bitcask WAL KV Store",
		Stage:           5,
		HostTier:        "L3",
		HarnessMode:     "fs-sandbox",
		DesignPressures: []string{"DP-07", "DP-11", "DP-12"},
		Reuses:          []int{5, 12, 20, 22, 24, 41},
		Cases:           buildCases47WalKV,
	}
}

func buildCases47WalKV() []TestCase {
	return []TestCase{
		{
			Name:     "put_get_del_restart_roundtrip",
			Category: CategorySmoke,
			Sandbox:  true,
			Timeout:  15 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				db := filepath.Join(ctx.WorkDir, "db1")
				r1 := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "--dir", db, "put", "app:b", "two"), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
				r2 := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "--dir", db, "put", "app:a", "one"), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
				r3 := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "--dir", db, "put", "app:a", "one-updated"), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
				r4 := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "--dir", db, "put", "other:x", "ignored"), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
				r5 := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "--dir", db, "del", "app:b"), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
				if r1.ExitCode != 0 || r2.ExitCode != 0 || r3.ExitCode != 0 || r4.ExitCode != 0 || r5.ExitCode != 0 {
					return CustomRunResult{Passed: false, Message: "initial put/del failed"}
				}

				rg1 := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "--dir", db, "get", "app:a"), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
				if rg1.ExitCode != 0 || string(rg1.Stdout) != "one-updated\n" {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("get app:a got=%q code=%d", rg1.Stdout, rg1.ExitCode)}
				}
				rgDel := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "--dir", db, "get", "app:b"), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
				if rgDel.ExitCode != 1 || len(bytes.TrimSpace(rgDel.Stderr)) == 0 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("get deleted expected exit 1, got %d", rgDel.ExitCode)}
				}
				_ = ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "--dir", db, "put", "app:z", "zeta"), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
				rs := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "--dir", db, "scan-prefix", "app:"), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
				wantScan := "app:a\tone-updated\napp:z\tzeta\n"
				if rs.ExitCode != 0 || string(rs.Stdout) != wantScan {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("scan-prefix got=%q want=%q", rs.Stdout, wantScan)}
				}
				return CustomRunResult{Passed: true, Duration: r1.Duration + rg1.Duration + rs.Duration}
			},
		},
		{
			Name:     "compact_reclaim_and_hint_reload",
			Category: CategoryConformance,
			Sandbox:  true,
			Timeout:  25 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				db := filepath.Join(ctx.WorkDir, "db_compact")
				var batch bytes.Buffer
				expected := make(map[string]string)
				for i := 0; i < 2000; i++ {
					k := fmt.Sprintf("k%04d", i%400)
					v := fmt.Sprintf("val-%04d-%s", i, strings.Repeat("Z", 48))
					fmt.Fprintf(&batch, "PUT %s %s\n", k, v)
					expected[k] = v
				}
				for i := 0; i < 200; i++ {
					k := fmt.Sprintf("k%04d", i)
					fmt.Fprintf(&batch, "DEL %s\n", k)
					delete(expected, k)
				}
				rb := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "--dir", db, "--max-seg-bytes", "32768", "batch", "--sync-every", "200"), ctx.WorkDir, ctx.Env, batch.Bytes(), ctx.Timeout)
				if rb.ExitCode != 0 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("batch exit=%d stderr=%s", rb.ExitCode, rb.Stderr)}
				}

				rc := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "--dir", db, "--max-seg-bytes", "32768", "compact"), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
				if rc.ExitCode != 0 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("compact exit=%d stderr=%s", rc.ExitCode, rc.Stderr)}
				}
				if !validCompaction(rc.Stdout, len(expected), 0.40) {
					return CustomRunResult{Message: "incorrect live_keys or compaction shrinkage"}
				}
				hints, _ := filepath.Glob(filepath.Join(db, "*.hint"))
				if len(hints) == 0 {
					return CustomRunResult{Passed: false, Message: "expected .hint files after compact"}
				}

				rs := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "--dir", db, "scan-prefix", "k"), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
				if rs.ExitCode != 0 {
					return CustomRunResult{Passed: false, Message: "scan-prefix after compact failed"}
				}
				keys := make([]string, 0, len(expected))
				for k := range expected {
					keys = append(keys, k)
				}
				sort.Strings(keys)
				var want bytes.Buffer
				for _, k := range keys {
					fmt.Fprintf(&want, "%s\t%s\n", k, expected[k])
				}
				if !bytes.Equal(rs.Stdout, want.Bytes()) {
					return CustomRunResult{Message: "wrong sorted live key/value pairs after compact and reload"}
				}
				return CustomRunResult{Passed: true, Duration: rb.Duration + rc.Duration + rs.Duration, PeakRSSBytes: maxU64(rb.PeakRSSBytes, rc.PeakRSSBytes)}
			},
		},
		{
			Name:     "torn_write_and_bitflip_tail_recovery",
			Category: CategoryAdversarial,
			Sandbox:  true,
			Timeout:  15 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				db := filepath.Join(ctx.WorkDir, "db_torn")
				for i := 1; i <= 5; i++ {
					r := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "--dir", db, "put", fmt.Sprintf("k%d", i), fmt.Sprintf("val%d", i)), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
					if r.ExitCode != 0 {
						return CustomRunResult{Passed: false, Message: "seed put failed"}
					}
				}
				wals, _ := filepath.Glob(filepath.Join(db, "*.wal"))
				sort.Strings(wals)
				active := wals[len(wals)-1]

				// 1. Append 7-byte torn frame -> all 5 keys survive & tail truncated
				f, _ := os.OpenFile(active, os.O_WRONLY|os.O_APPEND, 0o644)
				_, _ = f.Write([]byte{0xDE, 0xAD, 0xBE, 0xEF, 0x01, 0x02, 0x03})
				_ = f.Close()

				r5 := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "--dir", db, "get", "k5"), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
				if r5.ExitCode != 0 || string(r5.Stdout) != "val5\n" {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("k5 missing after 7B torn tail: code=%d", r5.ExitCode)}
				}

				// 2. Flip 1 bit in last byte of active WAL (corrupts k5's record CRC) -> k1..k4 survive, k5 cleanly truncated!
				raw, _ := os.ReadFile(active)
				raw[len(raw)-1] ^= 0x01
				_ = os.WriteFile(active, raw, 0o644)

				r4 := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "--dir", db, "get", "k4"), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
				if r4.ExitCode != 0 || string(r4.Stdout) != "val4\n" {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("k4 lost on bitflip of k5: code=%d", r4.ExitCode)}
				}
				r5gone := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "--dir", db, "get", "k5"), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
				if r5gone.ExitCode != 1 {
					return CustomRunResult{Passed: false, Message: "corrupted k5 should have been truncated"}
				}
				return CustomRunResult{Passed: true, Duration: r5.Duration + r4.Duration}
			},
		},
		{
			Name:     "sigkill_mid_batch_durability",
			Category: CategoryAdversarial,
			Sandbox:  true,
			Timeout:  15 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				db := filepath.Join(ctx.WorkDir, "db_kill")
				mp, err := ctx.StartManaged(ManagedProcSpec{
					Argv:           append(append([]string(nil), ctx.BaseCmd...), "--dir", db, "batch", "--sync-every", "1"),
					CommandBaseDir: ctx.CommandBaseDir,
					WorkDir:        ctx.WorkDir,
					Env:            ctx.Env,
					Timeout:        ctx.Timeout,
				})
				if err != nil {
					return CustomRunResult{Passed: false, Message: err.Error()}
				}

				// Send 25 synced PUTs, wait for ACK 25, then hard Kill() mid-stream!
				const targetAcks = 25
				for i := 1; i <= targetAcks; i++ {
					_, _ = fmt.Fprintf(mp.Stdin(), "PUT ack_%03d payload_%03d\n", i, i)
				}
				deadline := time.Now().Add(5 * time.Second)
				acked := 0
				for time.Now().Before(deadline) {
					out := string(mp.StdoutBytes())
					if strings.Contains(out, fmt.Sprintf("ACK %d\n", targetAcks)) {
						acked = targetAcks
						break
					}
					time.Sleep(10 * time.Millisecond)
				}
				if acked < targetAcks {
					_ = mp.Kill()
					_ = mp.Wait(time.Second)
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("did not receive ACK %d before kill, out=%q", targetAcks, mp.StdoutBytes())}
				}
				// Write an un-ACKed/in-flight batch then hard-kill immediately!
				_, _ = fmt.Fprintf(mp.Stdin(), "PUT inflight_key maybe\n")
				_ = mp.Kill()
				outWait := mp.Wait(5 * time.Second)

				// Verify every ACKed key survived hard kill and LOCK was released by kernel!
				rs := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "--dir", db, "scan-prefix", "ack_"), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
				if rs.ExitCode != 0 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("restart scan failed after SIGKILL: code=%d err=%s", rs.ExitCode, rs.Stderr)}
				}
				for i := 1; i <= targetAcks; i++ {
					want := fmt.Sprintf("ack_%03d\tpayload_%03d", i, i)
					if !strings.Contains(string(rs.Stdout), want) {
						return CustomRunResult{Passed: false, Message: fmt.Sprintf("missing durable ACKed key %s", want)}
					}
				}
				return CustomRunResult{Passed: true, Duration: outWait.Duration + rs.Duration, PeakRSSBytes: rs.PeakRSSBytes}
			},
		},
		{
			Name:     "single_writer_lock_contention",
			Category: CategoryAdversarial,
			Sandbox:  true,
			Timeout:  10 * time.Second,
			CustomRun: func(ctx CustomRunContext) CustomRunResult {
				db := filepath.Join(ctx.WorkDir, "db_lock")
				mp, err := ctx.StartManaged(ManagedProcSpec{
					Argv:           append(append([]string(nil), ctx.BaseCmd...), "--dir", db, "batch"),
					CommandBaseDir: ctx.CommandBaseDir,
					WorkDir:        ctx.WorkDir,
					Env:            ctx.Env,
					Timeout:        ctx.Timeout,
				})
				if err != nil {
					return CustomRunResult{Passed: false, Message: err.Error()}
				}
				_, _ = fmt.Fprintf(mp.Stdin(), "PUT holder 1\nSYNC\n")
				if _, werr := mp.WaitReadyLine("ACK", 3*time.Second); werr != nil {
					_ = mp.Kill()
					_ = mp.Wait(time.Second)
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("holder batch failed: %v", werr)}
				}

				r2 := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "--dir", db, "put", "intruder", "2"), ctx.WorkDir, ctx.Env, nil, 3*time.Second)
				_ = mp.Stdin().Close()
				_ = mp.Wait(3 * time.Second)
				if r2.ExitCode != 1 || len(bytes.TrimSpace(r2.Stderr)) == 0 {
					return CustomRunResult{Passed: false, Message: fmt.Sprintf("lock contention expected exit 1, got %d stderr=%q", r2.ExitCode, r2.Stderr)}
				}
				return CustomRunResult{Passed: true, Duration: r2.Duration}
			},
		},
		{
			Name:     "stress_10k_writes_compact_and_reads",
			Category: CategoryStress,
			Sandbox:  true,
			Timeout:  45 * time.Second,
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 48 << 20,
				Scaling: &ScalingSpec{
					MaxRatio:       25.0,
					SmallCustomRun: makeWALStressRun(1000),
				},
			},
			CustomRun: makeWALStressRun(10000),
		},
	}
}

func makeWALStressRun(n int) func(CustomRunContext) CustomRunResult {
	return func(ctx CustomRunContext) CustomRunResult {
		db := filepath.Join(ctx.WorkDir, fmt.Sprintf("wal_scale_%d", n))
		_ = os.RemoveAll(db)
		distinct := (n * 3) / 10
		if distinct < 1 {
			distinct = 1
		}
		var batch bytes.Buffer
		for i := 0; i < n; i++ {
			k := fmt.Sprintf("k%05d", i%distinct)
			fmt.Fprintf(&batch, "PUT %s v_%06d_payload_0123456789abcdef\n", k, i)
		}
		syncEvery := 500
		if n < 500 {
			syncEvery = 100
		}
		rb := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "--dir", db, "--max-seg-bytes", "131072", "batch", "--sync-every", strconv.Itoa(syncEvery)), ctx.WorkDir, ctx.Env, batch.Bytes(), ctx.Timeout)
		if rb.ExitCode != 0 {
			return CustomRunResult{Passed: false, Message: fmt.Sprintf("wal batch %d exit=%d stderr=%s", n, rb.ExitCode, rb.Stderr), ExitCode: rb.ExitCode, Duration: rb.Duration, PeakRSSBytes: rb.PeakRSSBytes}
		}

		before, err := walSegmentBytes(db)
		if err != nil {
			return CustomRunResult{Message: err.Error()}
		}
		rc := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "--dir", db, "--max-seg-bytes", "131072", "compact"), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
		if rc.ExitCode != 0 {
			return CustomRunResult{Passed: false, Message: fmt.Sprintf("wal compact %d failed: %s", n, rc.Stderr)}
		}
		after, err := walSegmentBytes(db)
		if err != nil {
			return CustomRunResult{Message: err.Error()}
		}
		var stats struct {
			Before int64 `json:"before_bytes"`
			After  int64 `json:"after_bytes"`
		}
		if json.Unmarshal(rc.Stdout, &stats) != nil || stats.Before != before || stats.After != after {
			return CustomRunResult{Message: "reported compaction byte counts differ from on-disk WAL segments"}
		}
		if !validCompaction(rc.Stdout, distinct, 0.45) {
			return CustomRunResult{Message: "incorrect live_keys or compaction shrinkage"}
		}
		var getBatch, wantReads bytes.Buffer
		reads := 1000
		if n < 1000 {
			reads = 100
		}
		for i := 0; i < reads; i++ {
			latest := n - 1 - (n-1-i%distinct)%distinct
			fmt.Fprintf(&wantReads, "VAL v_%06d_payload_0123456789abcdef\n", latest)
			fmt.Fprintf(&getBatch, "GET k%05d\n", i%distinct)
		}
		rg := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "--dir", db, "batch"), ctx.WorkDir, ctx.Env, getBatch.Bytes(), ctx.Timeout)
		if rg.ExitCode != 0 {
			return CustomRunResult{Passed: false, Message: "read batch failed"}
		}
		if !bytes.Equal(rg.Stdout, wantReads.Bytes()) {
			return CustomRunResult{Message: "reads after compaction returned incorrect values"}
		}
		scan := ctx.RunProcess(append(append([]string(nil), ctx.BaseCmd...), "--dir", db, "scan-prefix", "k"), ctx.WorkDir, ctx.Env, nil, ctx.Timeout)
		var full bytes.Buffer
		for i := 0; i < distinct; i++ {
			latest := n - 1 - (n-1-i)%distinct
			fmt.Fprintf(&full, "k%05d\tv_%06d_payload_0123456789abcdef\n", i, latest)
		}
		if scan.ExitCode != 0 || !bytes.Equal(scan.Stdout, full.Bytes()) {
			return CustomRunResult{Message: "full post-compact live state differs"}
		}
		return CustomRunResult{Passed: true, InvocationCount: 4, Duration: rb.Duration + rc.Duration + rg.Duration + scan.Duration, PeakRSSBytes: maxU64(maxU64(rb.PeakRSSBytes, rc.PeakRSSBytes), maxU64(rg.PeakRSSBytes, scan.PeakRSSBytes))}
	}
}

func validCompaction(data []byte, keys int, ratio float64) bool {
	var report struct {
		Before int64 `json:"before_bytes"`
		After  int64 `json:"after_bytes"`
		Live   int   `json:"live_keys"`
	}
	return json.Unmarshal(data, &report) == nil && report.Live == keys && report.Before > 0 && report.After > 0 && float64(report.After) <= float64(report.Before)*ratio
}

func walSegmentBytes(dir string) (int64, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*.wal"))
	if err != nil {
		return 0, err
	}
	var n int64
	for _, p := range files {
		st, err := os.Stat(p)
		if err != nil {
			return 0, err
		}
		n += st.Size()
	}
	return n, nil
}
