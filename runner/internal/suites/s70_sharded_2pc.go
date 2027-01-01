package suites

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

func s70Sharded2PC() ChallengeSuite {
	return ChallengeSuite{
		ID:              70,
		Slug:            "sharded-2pc",
		Title:           "Sharded Transactional KV with Two-Phase Commit & Wound-Wait",
		Stage:           7,
		HostTier:        "L3+L4+L5",
		HarnessMode:     "multi-node-sim",
		DesignPressures: []string{"DP-10", "DP-11"},
		Reuses:          []int{11, 24, 47, 54, 68, 69},
		Cases: func() []TestCase {
			return []TestCase{
				{
					Name:        "atomic_cross_shard_commit_and_abort",
					Category:    "smoke",
					Description: "Execute cross-shard atomic bank transfer and explicit abort, verify conservation invariant and clean EOF exit",
					Timeout:     15 * time.Second,
					CustomRun:   s70RunSmokeAtomic,
				},
				{
					Name:        "coordinator_crash_windows_pre_and_post_commit_log",
					Category:    "conformance",
					Description: "Deterministically intercept PREPARE_OK via FaultProxy during pre_commit_log (recovers ABORT) and post_commit_log (recovers COMMIT)",
					Timeout:     22 * time.Second,
					CustomRun:   s70RunCoordinatorCrashWindows,
				},
				{
					Name:        "wound_wait_deadlock_resolution_and_si_isolation",
					Category:    "conformance",
					Description: "Wound-Wait deterministically wounds younger conflicting transaction without deadlock; SI prevents dirty/non-repeatable reads",
					Timeout:     18 * time.Second,
					CustomRun:   s70RunWoundWaitAndSI,
				},
				{
					Name:        "shard_abort_recovery_and_duplicate_commit_idempotency",
					Category:    "adversarial",
					Description: "Shard crash recovery, unknown tx_id 404, and duplicate commit rejection verified cleanly",
					Timeout:     18 * time.Second,
					CustomRun:   s70RunAdversarial,
				},
				{
					Name:               "stress_concurrent_transfers_conservation_invariant",
					Category:           "stress",
					Description:        "3 shards + coordinator N=50 vs 10N=500 concurrent cross-shard bank transfers preserving exact global sum invariant",
					Timeout:            60 * time.Second,
					MaxWorkingRSSBytes: 48 * mib64,
					Stress: &StressSpec{
						MaxWorkingRSSBytes: 48 * mib64,
						Scaling: &ScalingSpec{
							MaxRatio:        25.0,
							SmallCustomRun:  s70MakeStressRun(50),
							MinBaseDuration: 30 * time.Millisecond,
						},
					},
					CustomRun: s70MakeStressRun(500),
				},
			}
		},
	}
}

type s70Cluster struct {
	shards     map[string]*s69NodeHandle
	coordProc  ManagedProc
	coordAddr  string
	coordDir   string
	shardsSpec string
	peakRSS    uint64
	invCount   int
}

func s70HTTPJSON(cl *http.Client, method, url string, body any) (int, map[string]any, error) {
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, url, rdr)
	if err != nil {
		return 0, nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := cl.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if len(bytes.TrimSpace(raw)) == 0 {
		return resp.StatusCode, nil, nil
	}
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	return resp.StatusCode, m, nil
}

func s70StartCluster(ctx CustomRunContext, baseDir, faultPoint string) (*s70Cluster, error) {
	tc := &s70Cluster{
		shards:   make(map[string]*s69NodeHandle, 3),
		coordDir: filepath.Join(baseDir, "coord"),
	}
	var specs []string
	for _, sid := range []string{"s0", "s1", "s2"} {
		sdir := filepath.Join(baseDir, sid)
		argv := append(append([]string{}, ctx.BaseCmd...),
			"--role", "shard",
			"--shard-id", sid,
			"--listen", "127.0.0.1:0",
			"--data-dir", sdir,
		)
		proc, err := ctx.StartManaged(ManagedProcSpec{Argv: argv, WorkDir: ctx.WorkDir, Env: ctx.Env})
		if err != nil {
			tc.Close()
			return nil, err
		}
		addr, err := s7WaitReady(proc, 5*time.Second)
		if err != nil {
			_ = s7StopGracefully(proc, 2*time.Second)
			tc.Close()
			return nil, err
		}
		px, err := s7StartFaultProxy(s7FaultProxyConfig{TargetAddr: addr, Seed: 70})
		if err != nil {
			_ = s7StopGracefully(proc, 2*time.Second)
			tc.Close()
			return nil, err
		}
		tc.shards[sid] = &s69NodeHandle{id: sid, dir: sdir, proc: proc, addr: addr, proxy: px}
		tc.invCount++
		specs = append(specs, sid+"="+px.Addr())
	}
	tc.shardsSpec = strings.Join(specs, ",")
	if err := tc.StartCoord(ctx, faultPoint); err != nil {
		tc.Close()
		return nil, err
	}
	return tc, nil
}

func (tc *s70Cluster) StartCoord(ctx CustomRunContext, faultPoint string) error {
	argv := append(append([]string{}, ctx.BaseCmd...),
		"--role", "coordinator",
		"--listen", "127.0.0.1:0",
		"--data-dir", tc.coordDir,
		"--shards", tc.shardsSpec,
	)
	if faultPoint != "" {
		argv = append(argv, "--fault-point", faultPoint)
	}
	proc, err := ctx.StartManaged(ManagedProcSpec{Argv: argv, WorkDir: ctx.WorkDir, Env: ctx.Env})
	if err != nil {
		return err
	}
	addr, err := s7WaitReady(proc, 5*time.Second)
	if err != nil {
		_ = s7StopGracefully(proc, 2*time.Second)
		return err
	}
	tc.coordProc = proc
	tc.coordAddr = addr
	tc.invCount++
	return nil
}

func (tc *s70Cluster) Close() {
	if tc.coordProc != nil {
		out := s7StopGracefully(tc.coordProc, 2*time.Second)
		if out.PeakRSSBytes > tc.peakRSS {
			tc.peakRSS = out.PeakRSSBytes
		}
		tc.coordProc = nil
	}
	for _, sh := range tc.shards {
		if sh.proxy != nil {
			sh.proxy.Close()
		}
		if sh.proc != nil {
			out := s7StopGracefully(sh.proc, 2*time.Second)
			if out.PeakRSSBytes > tc.peakRSS {
				tc.peakRSS = out.PeakRSSBytes
			}
			sh.proc = nil
		}
	}
}

func s70Begin(cl *http.Client, base string) (uint64, error) {
	c, m, err := s70HTTPJSON(cl, "POST", base+"/tx/begin", map[string]any{})
	if err != nil || c != 200 {
		return 0, fmt.Errorf("begin code=%d err=%v", c, err)
	}
	id, _ := s7ToInt64(m["tx_id"])
	return uint64(id), nil
}

func s70RunSmokeAtomic(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	baseDir := filepath.Join(ctx.WorkDir, "s70_smoke")
	_ = os.RemoveAll(baseDir)
	defer os.RemoveAll(baseDir)

	tc, err := s70StartCluster(ctx, baseDir, "")
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	cl := &http.Client{Timeout: 5 * time.Second}
	base := "http://" + tc.coordAddr

	// Seed accounts across likely distinct shards: acct-a=500, acct-b=500
	t0, _ := s70Begin(cl, base)
	_, _, _ = s70HTTPJSON(cl, "POST", base+"/tx/put", map[string]any{"tx_id": t0, "key": "acct-alpha", "value": 500})
	_, _, _ = s70HTTPJSON(cl, "POST", base+"/tx/put", map[string]any{"tx_id": t0, "key": "acct-zeta", "value": 500})
	cCom, _, err := s70HTTPJSON(cl, "POST", base+"/tx/commit", map[string]any{"tx_id": t0})
	if err != nil || cCom != 200 {
		tc.Close()
		return CustomRunResult{Passed: false, PeakRSSBytes: tc.peakRSS, InvocationCount: tc.invCount, Message: fmt.Sprintf("init commit=%d err=%v", cCom, err)}
	}

	// Atomic transfer of 150
	t1, _ := s70Begin(cl, base)
	_, _, _ = s70HTTPJSON(cl, "POST", base+"/tx/put", map[string]any{"tx_id": t1, "key": "acct-alpha", "value": 350})
	_, _, _ = s70HTTPJSON(cl, "POST", base+"/tx/put", map[string]any{"tx_id": t1, "key": "acct-zeta", "value": 650})
	_, _, _ = s70HTTPJSON(cl, "POST", base+"/tx/commit", map[string]any{"tx_id": t1})

	// Explicit abort must NOT alter committed balances
	t2, _ := s70Begin(cl, base)
	_, _, _ = s70HTTPJSON(cl, "POST", base+"/tx/put", map[string]any{"tx_id": t2, "key": "acct-alpha", "value": 0})
	_, _, _ = s70HTTPJSON(cl, "POST", base+"/tx/abort", map[string]any{"tx_id": t2})

	_, snap, _ := s70HTTPJSON(cl, "GET", base+"/snapshot/all", nil)
	kv, _ := snap["kv"].(map[string]any)
	a, _ := s7ToInt64(kv["acct-alpha"])
	z, _ := s7ToInt64(kv["acct-zeta"])

	// Clean EOF shutdown on coordinator
	s7CloseStdin(tc.coordProc)
	outC := tc.coordProc.Wait(3 * time.Second)
	tc.coordProc = nil
	tc.Close()
	if outC.PeakRSSBytes > tc.peakRSS {
		tc.peakRSS = outC.PeakRSSBytes
	}
	if a != 350 || z != 650 || outC.ExitCode != 0 {
		return CustomRunResult{Passed: false, Duration: time.Since(start), PeakRSSBytes: tc.peakRSS, InvocationCount: tc.invCount, Message: fmt.Sprintf("kv=%v exitC=%d", kv, outC.ExitCode)}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: tc.peakRSS, InvocationCount: tc.invCount, Message: "atomic cross-shard 2PC commit, abort, & EOF shutdown OK"}
}

func s70RunCoordinatorCrashWindows(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	baseDir := filepath.Join(ctx.WorkDir, "s70_crash")
	_ = os.RemoveAll(baseDir)
	defer os.RemoveAll(baseDir)

	tc, err := s70StartCluster(ctx, baseDir, "")
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	defer tc.Close()
	cl := &http.Client{Timeout: 5 * time.Second}

	// Seed a=500, b=500
	t0, _ := s70Begin(cl, "http://"+tc.coordAddr)
	_, _, _ = s70HTTPJSON(cl, "POST", "http://"+tc.coordAddr+"/tx/put", map[string]any{"tx_id": t0, "key": "k0", "value": 500})
	_, _, _ = s70HTTPJSON(cl, "POST", "http://"+tc.coordAddr+"/tx/put", map[string]any{"tx_id": t0, "key": "k1", "value": 500})
	_, _, _ = s70HTTPJSON(cl, "POST", "http://"+tc.coordAddr+"/tx/commit", map[string]any{"tx_id": t0})

	// 1) Crash at pre_commit_log after PREPARE_OK intercepted by FaultProxy
	outC := s7StopGracefully(tc.coordProc, 2*time.Second)
	if outC.PeakRSSBytes > tc.peakRSS {
		tc.peakRSS = outC.PeakRSSBytes
	}
	tc.coordProc = nil
	if err := tc.StartCoord(ctx, "pre_commit_log"); err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}

	var prepareSeen atomic.Bool
	for _, sh := range tc.shards {
		sh.proxy.AddRule(s7InterceptRule{
			Direction:  "s2c",
			MatchBytes: []byte("PREPARE_OK"),
			Once:       true,
			OnMatch:    func(string, []byte) { prepareSeen.Store(true) },
		})
	}
	t1, _ := s70Begin(cl, "http://"+tc.coordAddr)
	_, _, _ = s70HTTPJSON(cl, "POST", "http://"+tc.coordAddr+"/tx/put", map[string]any{"tx_id": t1, "key": "k0", "value": 100})
	_, _, _ = s70HTTPJSON(cl, "POST", "http://"+tc.coordAddr+"/tx/put", map[string]any{"tx_id": t1, "key": "k1", "value": 900})
	_, _, _ = s70HTTPJSON(cl, "POST", "http://"+tc.coordAddr+"/tx/commit", map[string]any{"tx_id": t1})
	// Coordinator exits(1) at pre_commit_log
	outCrash1 := tc.coordProc.Wait(3 * time.Second)
	if outCrash1.PeakRSSBytes > tc.peakRSS {
		tc.peakRSS = outCrash1.PeakRSSBytes
	}
	tc.coordProc = nil

	// Restart coordinator clean -> must recover pre_commit_log TX to ABORT (k0=500, k1=500)
	if err := tc.StartCoord(ctx, "none"); err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	_, snap1, _ := s70HTTPJSON(cl, "GET", "http://"+tc.coordAddr+"/snapshot/all", nil)
	kv1, _ := snap1["kv"].(map[string]any)
	a1, _ := s7ToInt64(kv1["k0"])
	b1, _ := s7ToInt64(kv1["k1"])
	if outCrash1.StartErr != nil || outCrash1.TimedOut || outCrash1.ExitCode == 0 || !prepareSeen.Load() || a1 != 500 || b1 != 500 {
		return CustomRunResult{Passed: false, PeakRSSBytes: tc.peakRSS, InvocationCount: tc.invCount, Message: fmt.Sprintf("pre_commit_log recovery prepareSeen=%v kv1=%v", prepareSeen.Load(), kv1)}
	}

	// 2) Crash at post_commit_log after commit decision WAL written -> restart must COMMIT (k0=200, k1=800)
	outC2 := s7StopGracefully(tc.coordProc, 2*time.Second)
	if outC2.PeakRSSBytes > tc.peakRSS {
		tc.peakRSS = outC2.PeakRSSBytes
	}
	tc.coordProc = nil
	if err := tc.StartCoord(ctx, "post_commit_log"); err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	prepareSeen.Store(false)
	for _, sh := range tc.shards {
		sh.proxy.AddRule(s7InterceptRule{
			Direction:  "s2c",
			MatchBytes: []byte("PREPARE_OK"),
			Once:       true,
			OnMatch:    func(string, []byte) { prepareSeen.Store(true) },
		})
	}
	t2, _ := s70Begin(cl, "http://"+tc.coordAddr)
	_, _, _ = s70HTTPJSON(cl, "POST", "http://"+tc.coordAddr+"/tx/put", map[string]any{"tx_id": t2, "key": "k0", "value": 200})
	_, _, _ = s70HTTPJSON(cl, "POST", "http://"+tc.coordAddr+"/tx/put", map[string]any{"tx_id": t2, "key": "k1", "value": 800})
	_, _, _ = s70HTTPJSON(cl, "POST", "http://"+tc.coordAddr+"/tx/commit", map[string]any{"tx_id": t2})
	outCrash2 := tc.coordProc.Wait(3 * time.Second)
	if outCrash2.PeakRSSBytes > tc.peakRSS {
		tc.peakRSS = outCrash2.PeakRSSBytes
	}
	tc.coordProc = nil

	if err := tc.StartCoord(ctx, "none"); err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	_, snap2, _ := s70HTTPJSON(cl, "GET", "http://"+tc.coordAddr+"/snapshot/all", nil)
	tc.Close()
	kv2, _ := snap2["kv"].(map[string]any)
	a2, _ := s7ToInt64(kv2["k0"])
	b2, _ := s7ToInt64(kv2["k1"])
	if outCrash2.StartErr != nil || outCrash2.TimedOut || outCrash2.ExitCode == 0 || !prepareSeen.Load() || a2 != 200 || b2 != 800 {
		return CustomRunResult{Passed: false, Duration: time.Since(start), PeakRSSBytes: tc.peakRSS, InvocationCount: tc.invCount, Message: fmt.Sprintf("post_commit_log recovery prepareSeen=%v kv2=%v", prepareSeen.Load(), kv2)}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: tc.peakRSS, InvocationCount: tc.invCount, Message: "pre_commit_log ABORT & post_commit_log COMMIT crash recovery verified"}
}

func s70RunWoundWaitAndSI(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	baseDir := filepath.Join(ctx.WorkDir, "s70_ww")
	_ = os.RemoveAll(baseDir)
	defer os.RemoveAll(baseDir)

	tc, err := s70StartCluster(ctx, baseDir, "")
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	defer tc.Close()
	cl := &http.Client{Timeout: 5 * time.Second}
	base := "http://" + tc.coordAddr

	// Initialize x=10, y=10
	t0, _ := s70Begin(cl, base)
	_, _, _ = s70HTTPJSON(cl, "POST", base+"/tx/put", map[string]any{"tx_id": t0, "key": "x", "value": 10})
	_, _, _ = s70HTTPJSON(cl, "POST", base+"/tx/put", map[string]any{"tx_id": t0, "key": "y", "value": 10})
	_, _, _ = s70HTTPJSON(cl, "POST", base+"/tx/commit", map[string]any{"tx_id": t0})

	// Older T1 locks x, younger T2 locks y; start SI reader T_si before T1 writes/commits
	t1, _ := s70Begin(cl, base)
	t2, _ := s70Begin(cl, base)
	tSI, _ := s70Begin(cl, base)

	_, _, _ = s70HTTPJSON(cl, "POST", base+"/tx/put", map[string]any{"tx_id": t1, "key": "x", "value": 111})
	_, _, _ = s70HTTPJSON(cl, "POST", base+"/tx/put", map[string]any{"tx_id": t2, "key": "y", "value": 222})

	// T1 now touches y (held by younger T2 -> wounds T2!), T2 touches x -> T2 aborts 409, T1 succeeds & commits!
	c1y, _, _ := s70HTTPJSON(cl, "POST", base+"/tx/put", map[string]any{"tx_id": t1, "key": "y", "value": 112})
	c2x, _, _ := s70HTTPJSON(cl, "POST", base+"/tx/put", map[string]any{"tx_id": t2, "key": "x", "value": 221})
	c1Com, _, _ := s70HTTPJSON(cl, "POST", base+"/tx/commit", map[string]any{"tx_id": t1})

	// T_si must still observe snapshot x=10, y=10 (never dirty 111 or post-commit)
	_, gX, _ := s70HTTPJSON(cl, "POST", base+"/tx/get", map[string]any{"tx_id": tSI, "key": "x"})
	_, gY, _ := s70HTTPJSON(cl, "POST", base+"/tx/get", map[string]any{"tx_id": tSI, "key": "y"})
	tc.Close()

	siX, _ := s7ToInt64(gX["value"])
	siY, _ := s7ToInt64(gY["value"])
	if c1y != 200 || c2x != 409 || c1Com != 200 || siX != 10 || siY != 10 {
		return CustomRunResult{Passed: false, Duration: time.Since(start), PeakRSSBytes: tc.peakRSS, InvocationCount: tc.invCount, Message: fmt.Sprintf("c1y=%d c2x=%d c1Com=%d siX=%d siY=%d", c1y, c2x, c1Com, siX, siY)}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: tc.peakRSS, InvocationCount: tc.invCount, Message: "Wound-Wait deadlock resolution & Snapshot Isolation verified"}
}

func s70RunAdversarial(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	baseDir := filepath.Join(ctx.WorkDir, "s70_adv")
	_ = os.RemoveAll(baseDir)
	defer os.RemoveAll(baseDir)

	tc, err := s70StartCluster(ctx, baseDir, "")
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	defer tc.Close()
	cl := &http.Client{Timeout: 5 * time.Second}
	base := "http://" + tc.coordAddr

	cUnk, _, _ := s70HTTPJSON(cl, "POST", base+"/tx/commit", map[string]any{"tx_id": 999999})
	t0, _ := s70Begin(cl, base)
	_, _, _ = s70HTTPJSON(cl, "POST", base+"/tx/put", map[string]any{"tx_id": t0, "key": "a", "value": 77})
	c1, _, _ := s70HTTPJSON(cl, "POST", base+"/tx/commit", map[string]any{"tx_id": t0})
	// Duplicate commit after tx already committed
	cDup, _, _ := s70HTTPJSON(cl, "POST", base+"/tx/commit", map[string]any{"tx_id": t0})
	tc.Close()
	if cUnk != 404 || c1 != 200 || (cDup != 200 && cDup != 409) {
		return CustomRunResult{Passed: false, Duration: time.Since(start), PeakRSSBytes: tc.peakRSS, InvocationCount: tc.invCount, Message: fmt.Sprintf("cUnk=%d c1=%d cDup=%d", cUnk, c1, cDup)}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: tc.peakRSS, InvocationCount: tc.invCount, Message: "adversarial unknown tx & commit idempotency verified"}
}

// A failed /tx/get is not a successful read of a zero balance. Every
// account in the stress workload was seeded with an integer value.
func s70Balance(m map[string]any) (int64, bool) {
	if m["found"] != true {
		return 0, false
	}
	return s70IntBalance(m["value"])
}

func s70IntBalance(value any) (int64, bool) {
	n, ok := s7ToInt64(value)
	if f, isFloat := value.(float64); isFloat && float64(n) != f {
		return 0, false
	}
	return n, ok
}

func s70TransferStress(totalTx int) func(CustomRunContext) CustomRunResult {
	return func(ctx CustomRunContext) CustomRunResult {
		baseDir := filepath.Join(ctx.WorkDir, fmt.Sprintf("s70_stress_%d", totalTx))
		_ = os.RemoveAll(baseDir)
		defer os.RemoveAll(baseDir)

		tc, err := s70StartCluster(ctx, baseDir, "")
		if err != nil {
			return CustomRunResult{Passed: false, Message: err.Error()}
		}
		defer tc.Close()
		tr := &http.Transport{MaxIdleConnsPerHost: 64}
		cl := &http.Client{Transport: tr, Timeout: 6 * time.Second}
		base := "http://" + tc.coordAddr

		// 30 accounts initialized to 1000 each -> exact total invariant = 30000
		const numAccts = 30
		tInit, err := s70Begin(cl, base)
		if err != nil {
			return CustomRunResult{Passed: false, Message: err.Error()}
		}
		for i := 0; i < numAccts; i++ {
			if c, _, err := s70HTTPJSON(cl, "POST", base+"/tx/put", map[string]any{"tx_id": tInit, "key": fmt.Sprintf("acct-%02d", i), "value": 1000}); err != nil || c != 200 {
				return CustomRunResult{Message: fmt.Sprintf("seed account %d status=%d err=%v", i, c, err)}
			}
		}
		if c, _, err := s70HTTPJSON(cl, "POST", base+"/tx/commit", map[string]any{"tx_id": tInit}); err != nil || c != 200 {
			return CustomRunResult{Passed: false, Message: fmt.Sprintf("seed commit=%d err=%v", c, err)}
		}

		// Protect read-modify-write balance transfers cleanly under retries on Wound-Wait aborts!
		workStart := time.Now()
		var committed atomic.Int64
		var wg sync.WaitGroup
		var errorOnce sync.Once
		var readError string
		workers := 20
		// Use a separate snapshot reader while transfers are in progress.
		// Every successful snapshot must contain all accounts and conserve funds.
		var checked atomic.Int64
		done := make(chan struct{})
		snapshotDone := make(chan struct{})
		go func() {
			defer close(snapshotDone)
			for {
				status, snap, err := s70HTTPJSON(cl, "GET", base+"/snapshot/all", nil)
				if e := s70CheckSnapshot(status, snap, err, numAccts); e != nil {
					errorOnce.Do(func() { readError = e.Error() })
					return
				}
				checked.Add(1)
				select {
				case <-done:
					return
				case <-time.After(5 * time.Millisecond):
				}
			}
		}()
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func(wid int) {
				defer wg.Done()
				rng := s7NewSplitMix64(uint64(7000 + wid))
				for i := wid; i < totalTx; i += workers {
					if ctx.Ctx != nil && ctx.Ctx.Err() != nil {
						return
					}
					srcIdx := int(rng.next() % numAccts)
					dstIdx := (srcIdx + 1 + int(rng.next()%(numAccts-1))) % numAccts
					kSrc := fmt.Sprintf("acct-%02d", srcIdx)
					kDst := fmt.Sprintf("acct-%02d", dstIdx)
					for attempt := 0; attempt < 6; attempt++ {
						tid, err := s70Begin(cl, base)
						if err != nil {
							continue
						}
						cS, gS, errS := s70HTTPJSON(cl, "POST", base+"/tx/get", map[string]any{"tx_id": tid, "key": kSrc})
						cD, gD, errD := s70HTTPJSON(cl, "POST", base+"/tx/get", map[string]any{"tx_id": tid, "key": kDst})
						if errS != nil || errD != nil || cS != 200 || cD != 200 {
							_, _, _ = s70HTTPJSON(cl, "POST", base+"/tx/abort", map[string]any{"tx_id": tid})
							continue
						}
						vS, validS := s70Balance(gS)
						vD, validD := s70Balance(gD)
						if !validS || !validD {
							errorOnce.Do(func() {
								readError = fmt.Sprintf("tx %d read invalid account balance: %s=%v %s=%v", tid, kSrc, gS, kDst, gD)
							})
							_, _, _ = s70HTTPJSON(cl, "POST", base+"/tx/abort", map[string]any{"tx_id": tid})
							return
						}
						c1, _, _ := s70HTTPJSON(cl, "POST", base+"/tx/put", map[string]any{"tx_id": tid, "key": kSrc, "value": vS - 10})
						if c1 != 200 {
							_, _, _ = s70HTTPJSON(cl, "POST", base+"/tx/abort", map[string]any{"tx_id": tid})
							continue
						}
						c2, _, _ := s70HTTPJSON(cl, "POST", base+"/tx/put", map[string]any{"tx_id": tid, "key": kDst, "value": vD + 10})
						if c2 != 200 {
							_, _, _ = s70HTTPJSON(cl, "POST", base+"/tx/abort", map[string]any{"tx_id": tid})
							continue
						}
						cCom, _, _ := s70HTTPJSON(cl, "POST", base+"/tx/commit", map[string]any{"tx_id": tid})
						if cCom == 200 {
							committed.Add(1)
							break
						}
					}
				}
			}(w)
		}
		wg.Wait()
		close(done)
		<-snapshotDone
		workDur := time.Since(workStart)

		snapStatus, snap, err := s70HTTPJSON(cl, "GET", base+"/snapshot/all", nil)
		tc.Close()
		if readError != "" {
			return CustomRunResult{Passed: false, Duration: workDur, PeakRSSBytes: tc.peakRSS, InvocationCount: tc.invCount, Message: readError}
		}
		if err := s70CheckSnapshot(snapStatus, snap, err, numAccts); err != nil || committed.Load() == 0 || checked.Load() == 0 {
			return CustomRunResult{Duration: workDur, PeakRSSBytes: tc.peakRSS, InvocationCount: tc.invCount, Message: fmt.Sprintf("snapshot=%v committed=%d intermediate snapshots=%d", err, committed.Load(), checked.Load())}
		}
		return CustomRunResult{Passed: true, Duration: workDur, PeakRSSBytes: tc.peakRSS, InvocationCount: tc.invCount, Message: fmt.Sprintf("3-shard 2PC %d/%d transfers committed; %d intermediate snapshots plus final preserve sum=%d", committed.Load(), totalTx, checked.Load(), numAccts*1000)}
	}
}

func s70CheckSnapshot(status int, snap map[string]any, err error, numAccts int) error {
	if err != nil || status != 200 {
		return fmt.Errorf("snapshot status=%d err=%v", status, err)
	}
	kv, _ := snap["kv"].(map[string]any)
	var sum int64
	for i := 0; i < numAccts; i++ {
		key := fmt.Sprintf("acct-%02d", i)
		v, valid := s70IntBalance(kv[key])
		if !valid {
			return fmt.Errorf("missing/invalid snapshot balance %s", key)
		}
		sum += v
	}
	if sum != int64(numAccts)*1000 {
		return fmt.Errorf("torn snapshot sum=%d want=%d", sum, numAccts*1000)
	}
	return nil
}

func s70MakeStressRun(totalTx int) func(CustomRunContext) CustomRunResult {
	return func(ctx CustomRunContext) CustomRunResult {
		start := time.Now()
		transfer := s70TransferStress(totalTx)(ctx)
		if !transfer.Passed {
			return transfer
		}
		for _, phase := range []func(CustomRunContext) CustomRunResult{s70RunWoundWaitAndSI, s70RunCoordinatorCrashWindows} {
			r := phase(ctx)
			transfer.PeakRSSBytes = s7MaxU64(transfer.PeakRSSBytes, r.PeakRSSBytes)
			transfer.InvocationCount += r.InvocationCount
			transfer.Message += "; " + r.Message
			if !r.Passed {
				transfer.Passed = false
				break
			}
		}
		transfer.Duration = time.Since(start)
		return transfer
	}
}
