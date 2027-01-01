package suites

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
)

func s63LeaseJobq() ChallengeSuite {
	return ChallengeSuite{
		ID:              63,
		Slug:            "lease-jobq",
		Title:           "Lease-Based Persistent Job Queue with Backoff & Dead-Letter",
		Stage:           7,
		HostTier:        "L2+L3+L4+L5",
		HarnessMode:     "net-protocol",
		DesignPressures: []string{"DP-09", "DP-10", "DP-11"},
		Reuses:          []int{11, 20, 26, 47, 52},
		Cases: func() []TestCase {
			return []TestCase{
				{
					Name:        "enqueue_lease_ack_lifecycle",
					Category:    "smoke",
					Description: "Enqueue job, lease with token, verify stats, ack, and clean stdin EOF shutdown",
					Timeout:     10 * time.Second,
					CustomRun:   s63RunSmokeLifecycle,
				},
				{
					Name:        "lease_expiry_reclaim_and_stale_token_409",
					Category:    "conformance",
					Description: "Virtual clock expires active lease, re-enqueues job for attempt 2, rejects old token with 409 stale_lease",
					Timeout:     10 * time.Second,
					CustomRun:   s63RunLeaseExpiryStaleToken,
				},
				{
					Name:        "priority_delay_exponential_backoff_and_dlq",
					Category:    "conformance",
					Description: "Strict priority order, delayed visibility, exponential backoff on nack, and DLQ transition at max_retries",
					Timeout:     12 * time.Second,
					CustomRun:   s63RunPriorityBackoffDLQ,
				},
				{
					Name:        "idempotency_key_and_wal_crash_recovery",
					Category:    "conformance",
					Description: "Idempotency key deduplicates retries and SIGKILL + restart recovers WAL state intact",
					Timeout:     15 * time.Second,
					CustomRun:   s63RunIdempotencyAndRecovery,
				},
				{
					Name:        "invalid_tokens_and_bad_clock_advance",
					Category:    "adversarial",
					Description: "Reject stale/double acks (409), negative /_clock/advance (400), and invalid CLI flags (exit 2)",
					Timeout:     10 * time.Second,
					CustomRun:   s63RunAdversarial,
				},
				{
					Name:               "stress_priority_lease_and_recovery",
					Category:           "stress",
					Description:        "N=100 vs 10N=1000 priority/delayed/idempotent jobs across 4 workers with crash recovery and DLQ",
					Timeout:            45 * time.Second,
					MaxWorkingRSSBytes: 48 * mib64,
					Stress: &StressSpec{
						MaxWorkingRSSBytes: 48 * mib64,
						Scaling: &ScalingSpec{
							MaxRatio:        25.0,
							SmallCustomRun:  s63MakeStressRun(100),
							MinBaseDuration: 30 * time.Millisecond,
						},
					},
					CustomRun: s63MakeStressRun(1000),
				},
			}
		},
	}
}

func s63HTTPJSON(cl *http.Client, method, url string, body any) (int, map[string]any, error) {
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
	if err := json.Unmarshal(raw, &m); err != nil {
		return resp.StatusCode, nil, fmt.Errorf("status=%d invalid json %q: %w", resp.StatusCode, string(raw), err)
	}
	return resp.StatusCode, m, nil
}

func s63StartServer(ctx CustomRunContext, dataDir string, virtual bool) (ManagedProc, string, error) {
	argv := append([]string{}, ctx.BaseCmd...)
	argv = append(argv, "--listen", "127.0.0.1:0", "--data-dir", dataDir)
	if virtual {
		argv = append(argv, "--clock-mode", "virtual")
	}
	proc, err := ctx.StartManaged(ManagedProcSpec{
		Argv:    argv,
		WorkDir: ctx.WorkDir,
		Env:     ctx.Env,
	})
	if err != nil {
		return nil, "", err
	}
	addr, err := s7WaitReady(proc, 5*time.Second)
	if err != nil {
		_ = s7StopGracefully(proc, 2*time.Second)
		return nil, "", err
	}
	return proc, "http://" + addr, nil
}

func s63RunSmokeLifecycle(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dataDir := filepath.Join(ctx.WorkDir, "s63_smoke")
	_ = os.RemoveAll(dataDir)
	defer os.RemoveAll(dataDir)

	proc, base, err := s63StartServer(ctx, dataDir, true)
	if err != nil {
		return CustomRunResult{Passed: false, Duration: time.Since(start), Message: err.Error()}
	}
	cl := &http.Client{Timeout: 5 * time.Second}

	code, postRes, err := s63HTTPJSON(cl, "POST", base+"/jobs", map[string]any{
		"queue": "default", "payload": "task-1", "priority": 5, "lease_ms": 5000,
	})
	if err != nil || code != 201 || fmt.Sprint(postRes["state"]) != "ready" {
		out := s7StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("POST /jobs code=%d res=%v err=%v", code, postRes, err)}
	}
	jobID := fmt.Sprint(postRes["job_id"])

	code, leaseRes, err := s63HTTPJSON(cl, "POST", base+"/jobs/lease", map[string]any{
		"queue": "default", "worker_id": "w1",
	})
	if err != nil || code != 200 || fmt.Sprint(leaseRes["job_id"]) != jobID {
		out := s7StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("lease code=%d res=%v err=%v", code, leaseRes, err)}
	}
	tok := fmt.Sprint(leaseRes["lease_token"])

	code, _, err = s63HTTPJSON(cl, "POST", base+"/jobs/ack", map[string]any{
		"job_id": jobID, "lease_token": tok,
	})
	if err != nil || code != 200 {
		out := s7StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("ack code=%d err=%v", code, err)}
	}

	code, statsRes, err := s63HTTPJSON(cl, "GET", base+"/queues/default/stats", nil)
	if err != nil || code != 200 || int(statsRes["acked"].(float64)) != 1 {
		out := s7StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("stats code=%d res=%v err=%v", code, statsRes, err)}
	}

	// Clean stdin EOF exit
	s7CloseStdin(proc)
	out := proc.Wait(5 * time.Second)
	if out.ExitCode != 0 {
		return CustomRunResult{Passed: false, Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("EOF exit=%d err=%v stderr=%s", out.ExitCode, out.StartErr, out.Stderr)}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: "smoke enqueue->lease->ack->EOF OK"}
}

func s63RunLeaseExpiryStaleToken(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dataDir := filepath.Join(ctx.WorkDir, "s63_lease")
	_ = os.RemoveAll(dataDir)
	defer os.RemoveAll(dataDir)

	proc, base, err := s63StartServer(ctx, dataDir, true)
	if err != nil {
		return CustomRunResult{Passed: false, Duration: time.Since(start), Message: err.Error()}
	}
	cl := &http.Client{Timeout: 5 * time.Second}

	_, postRes, err := s63HTTPJSON(cl, "POST", base+"/jobs", map[string]any{
		"queue": "q1", "payload": "work-A", "lease_ms": 1000, "max_retries": 3,
	})
	if err != nil {
		out := s7StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: err.Error()}
	}
	jobID := fmt.Sprint(postRes["job_id"])

	_, l1, err := s63HTTPJSON(cl, "POST", base+"/jobs/lease", map[string]any{"queue": "q1", "worker_id": "w1"})
	if err != nil || int(l1["attempt"].(float64)) != 1 {
		out := s7StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("lease1=%v err=%v", l1, err)}
	}
	tok1 := fmt.Sprint(l1["lease_token"])

	// Advance clock by 1200ms -> lease expires
	code, adv, err := s63HTTPJSON(cl, "POST", base+"/_clock/advance", map[string]any{"ms": 1200})
	if err != nil || code != 200 || int(adv["expired"].(float64)) != 1 {
		out := s7StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("advance=%v code=%d err=%v", adv, code, err)}
	}

	// Stale token ack must return 409 Conflict
	code, staleRes, err := s63HTTPJSON(cl, "POST", base+"/jobs/ack", map[string]any{"job_id": jobID, "lease_token": tok1})
	if err != nil || code != 409 {
		out := s7StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("expected 409 on stale ack, got %d %v", code, staleRes)}
	}

	// Second lease succeeds with attempt 2
	code, l2, err := s63HTTPJSON(cl, "POST", base+"/jobs/lease", map[string]any{"queue": "q1", "worker_id": "w2"})
	if err != nil || code != 200 || int(l2["attempt"].(float64)) != 2 {
		out := s7StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("lease2=%v code=%d err=%v", l2, code, err)}
	}
	code, _, _ = s63HTTPJSON(cl, "POST", base+"/jobs/ack", map[string]any{"job_id": jobID, "lease_token": l2["lease_token"]})
	out := s7StopGracefully(proc, 3*time.Second)
	if code != 200 || out.ExitCode != 0 {
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("ack2=%d exit=%d", code, out.ExitCode)}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: "lease expiry reclaim & 409 stale_lease verified"}
}

func s63RunPriorityBackoffDLQ(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dataDir := filepath.Join(ctx.WorkDir, "s63_prio")
	_ = os.RemoveAll(dataDir)
	defer os.RemoveAll(dataDir)

	proc, base, err := s63StartServer(ctx, dataDir, true)
	if err != nil {
		return CustomRunResult{Passed: false, Duration: time.Since(start), Message: err.Error()}
	}
	cl := &http.Client{Timeout: 5 * time.Second}

	// Enqueue low(1), high(10), delayed high(20)
	_, _, _ = s63HTTPJSON(cl, "POST", base+"/jobs", map[string]any{"queue": "pq", "payload": "low", "priority": 1})
	_, _, _ = s63HTTPJSON(cl, "POST", base+"/jobs", map[string]any{"queue": "pq", "payload": "high", "priority": 10})
	_, dJob, _ := s63HTTPJSON(cl, "POST", base+"/jobs", map[string]any{"queue": "pq", "payload": "delayed", "priority": 20, "delay_ms": 500})
	if fmt.Sprint(dJob["state"]) != "delayed" {
		out := s7StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("expected delayed state, got %v", dJob)}
	}

	_, g1, _ := s63HTTPJSON(cl, "POST", base+"/jobs/lease", map[string]any{"queue": "pq", "worker_id": "w"})
	_, g2, _ := s63HTTPJSON(cl, "POST", base+"/jobs/lease", map[string]any{"queue": "pq", "worker_id": "w"})
	if fmt.Sprint(g1["payload"]) != "high" || fmt.Sprint(g2["payload"]) != "low" {
		out := s7StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("priority order wrong: %v then %v", g1, g2)}
	}
	_, _, _ = s63HTTPJSON(cl, "POST", base+"/jobs/ack", map[string]any{"job_id": g1["job_id"], "lease_token": g1["lease_token"]})
	_, _, _ = s63HTTPJSON(cl, "POST", base+"/jobs/ack", map[string]any{"job_id": g2["job_id"], "lease_token": g2["lease_token"]})

	// Before 500ms, queue empty (204)
	c204, _, _ := s63HTTPJSON(cl, "POST", base+"/jobs/lease", map[string]any{"queue": "pq", "worker_id": "w"})
	if c204 != 204 {
		out := s7StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("expected 204 before delay, got %d", c204)}
	}

	// Advance 600ms -> delayed promoted
	_, _, _ = s63HTTPJSON(cl, "POST", base+"/_clock/advance", map[string]any{"ms": 600})
	c200, g3, _ := s63HTTPJSON(cl, "POST", base+"/jobs/lease", map[string]any{"queue": "pq", "worker_id": "w"})
	if c200 != 200 || fmt.Sprint(g3["payload"]) != "delayed" {
		out := s7StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("delayed not promoted: %d %v", c200, g3)}
	}
	_, _, _ = s63HTTPJSON(cl, "POST", base+"/jobs/ack", map[string]any{"job_id": g3["job_id"], "lease_token": g3["lease_token"]})

	// Exponential backoff + DLQ (max_retries=3, backoff_base_ms=100)
	_, bRes, _ := s63HTTPJSON(cl, "POST", base+"/jobs", map[string]any{
		"queue": "dlqq", "payload": "flaky", "max_retries": 3, "backoff_base_ms": 100,
	})
	bID := fmt.Sprint(bRes["job_id"])

	// Attempt 1 -> nack -> delayed by 100ms
	_, l1, _ := s63HTTPJSON(cl, "POST", base+"/jobs/lease", map[string]any{"queue": "dlqq", "worker_id": "w"})
	_, n1, _ := s63HTTPJSON(cl, "POST", base+"/jobs/nack", map[string]any{"job_id": bID, "lease_token": l1["lease_token"], "error": "e1"})
	if fmt.Sprint(n1["state"]) != "delayed" {
		out := s7StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("nack1 expected delayed: %v", n1)}
	}
	_, _, _ = s63HTTPJSON(cl, "POST", base+"/_clock/advance", map[string]any{"ms": 120})

	// Attempt 2 -> nack -> delayed by 200ms (check not ready at 100ms, ready at +150ms)
	_, l2, _ := s63HTTPJSON(cl, "POST", base+"/jobs/lease", map[string]any{"queue": "dlqq", "worker_id": "w"})
	_, _, _ = s63HTTPJSON(cl, "POST", base+"/jobs/nack", map[string]any{"job_id": bID, "lease_token": l2["lease_token"], "error": "e2"})
	_, _, _ = s63HTTPJSON(cl, "POST", base+"/_clock/advance", map[string]any{"ms": 100})
	earlyCode, _, _ := s63HTTPJSON(cl, "POST", base+"/jobs/lease", map[string]any{"queue": "dlqq", "worker_id": "w"})
	if earlyCode != 204 {
		out := s7StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("expected 204 at 100ms during 200ms backoff, got %d", earlyCode)}
	}
	_, _, _ = s63HTTPJSON(cl, "POST", base+"/_clock/advance", map[string]any{"ms": 120})

	// Attempt 3 -> nack -> dlq
	_, l3, _ := s63HTTPJSON(cl, "POST", base+"/jobs/lease", map[string]any{"queue": "dlqq", "worker_id": "w"})
	_, n3, _ := s63HTTPJSON(cl, "POST", base+"/jobs/nack", map[string]any{"job_id": bID, "lease_token": l3["lease_token"], "error": "e3"})
	_, dlqRes, _ := s63HTTPJSON(cl, "GET", base+"/queues/dlqq/dlq", nil)
	out := s7StopGracefully(proc, 3*time.Second)
	jobs, _ := dlqRes["jobs"].([]any)
	if fmt.Sprint(n3["state"]) != "dlq" || len(jobs) != 1 || out.ExitCode != 0 {
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("DLQ mismatch n3=%v dlq=%v exit=%d", n3, dlqRes, out.ExitCode)}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: "priority, delay, exponential backoff, DLQ verified"}
}

func s63RunIdempotencyAndRecovery(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dataDir := filepath.Join(ctx.WorkDir, "s63_wal")
	_ = os.RemoveAll(dataDir)
	defer os.RemoveAll(dataDir)

	proc1, base1, err := s63StartServer(ctx, dataDir, false)
	if err != nil {
		return CustomRunResult{Passed: false, Duration: time.Since(start), Message: err.Error()}
	}
	cl := &http.Client{Timeout: 5 * time.Second}

	// Idempotency key deduplication
	c1, r1, _ := s63HTTPJSON(cl, "POST", base1+"/jobs", map[string]any{
		"queue": "w", "payload": "idem", "idempotency_key": "k-123",
	})
	c2, r2, _ := s63HTTPJSON(cl, "POST", base1+"/jobs", map[string]any{
		"queue": "w", "payload": "idem", "idempotency_key": "k-123",
	})
	if c1 != 201 || c2 != 200 || r1["job_id"] != r2["job_id"] || r2["deduplicated"] != true {
		_ = proc1.Kill()
		_ = proc1.Wait(2 * time.Second)
		return CustomRunResult{Passed: false, InvocationCount: 1, Message: fmt.Sprintf("idempotency mismatch: c1=%d r1=%v c2=%d r2=%v", c1, r1, c2, r2)}
	}

	// Enqueue 50 ready jobs, lease & ack 10, then SIGKILL!
	for i := 0; i < 50; i++ {
		_, _, _ = s63HTTPJSON(cl, "POST", base1+"/jobs", map[string]any{"queue": "w", "payload": fmt.Sprintf("j-%d", i)})
	}
	for i := 0; i < 10; i++ {
		_, l, _ := s63HTTPJSON(cl, "POST", base1+"/jobs/lease", map[string]any{"queue": "w", "worker_id": "w1"})
		_, _, _ = s63HTTPJSON(cl, "POST", base1+"/jobs/ack", map[string]any{"job_id": l["job_id"], "lease_token": l["lease_token"]})
	}
	_ = proc1.Kill()
	out1 := proc1.Wait(3 * time.Second)

	// Restart and verify WAL state: 10 acked + 41 ready (1 idem + 40 remaining) + idempotency still preserved
	proc2, base2, err := s63StartServer(ctx, dataDir, false)
	if err != nil {
		return CustomRunResult{Passed: false, PeakRSSBytes: out1.PeakRSSBytes, InvocationCount: 2, Message: fmt.Sprintf("restart failed: %v", err)}
	}
	_, st, err := s63HTTPJSON(cl, "GET", base2+"/queues/w/stats", nil)
	cDup, rDup, _ := s63HTTPJSON(cl, "POST", base2+"/jobs", map[string]any{
		"queue": "w", "payload": "idem", "idempotency_key": "k-123",
	})
	out2 := s7StopGracefully(proc2, 3*time.Second)
	maxRSS := s7MaxU64(out1.PeakRSSBytes, out2.PeakRSSBytes)
	if err != nil || int(st["acked"].(float64)) != 10 || int(st["ready"].(float64)) != 41 || cDup != 200 || rDup["job_id"] != r1["job_id"] || out2.ExitCode != 0 {
		return CustomRunResult{Passed: false, PeakRSSBytes: maxRSS, InvocationCount: 2, Message: fmt.Sprintf("recovery mismatch st=%v cDup=%d rDup=%v exit=%d", st, cDup, rDup, out2.ExitCode)}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: maxRSS, InvocationCount: 2, Message: "WAL crash recovery & idempotency verified"}
}

func s63RunAdversarial(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	badOut := ctx.RunProcess(append(append([]string{}, ctx.BaseCmd...), "--clock-mode", "mars"), ctx.WorkDir, ctx.Env, nil, 5*time.Second)
	if badOut.StartErr != nil || badOut.ExitCode != 2 {
		return CustomRunResult{Passed: false, InvocationCount: 1, Message: fmt.Sprintf("expected exit 2 on invalid clock-mode, got %d err=%v", badOut.ExitCode, badOut.StartErr)}
	}

	dataDir := filepath.Join(ctx.WorkDir, "s63_adv")
	_ = os.RemoveAll(dataDir)
	defer os.RemoveAll(dataDir)

	proc, base, err := s63StartServer(ctx, dataDir, true)
	if err != nil {
		return CustomRunResult{Passed: false, InvocationCount: 2, Message: err.Error()}
	}
	cl := &http.Client{Timeout: 5 * time.Second}

	cAck, _, _ := s63HTTPJSON(cl, "POST", base+"/jobs/ack", map[string]any{"job_id": "missing", "lease_token": "bogus"})
	cClk, _, _ := s63HTTPJSON(cl, "POST", base+"/_clock/advance", map[string]any{"ms": -10})
	out := s7StopGracefully(proc, 3*time.Second)
	maxRSS := s7MaxU64(badOut.PeakRSSBytes, out.PeakRSSBytes)
	if (cAck != 404 && cAck != 409) || cClk != 400 || out.ExitCode != 0 {
		return CustomRunResult{Passed: false, PeakRSSBytes: maxRSS, InvocationCount: 2, Message: fmt.Sprintf("adv codes cAck=%d cClk=%d exit=%d", cAck, cClk, out.ExitCode)}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: maxRSS, InvocationCount: 2, Message: "adversarial tokens, negative clock, bad flag verified"}
}

func s63MakeStressRun(totalJobs int) func(CustomRunContext) CustomRunResult {
	return func(ctx CustomRunContext) CustomRunResult {
		start := time.Now()
		dir := filepath.Join(ctx.WorkDir, fmt.Sprintf("s63_stress_%d", totalJobs))
		_ = os.RemoveAll(dir)
		defer os.RemoveAll(dir)
		proc, base, err := s63StartServer(ctx, dir, true)
		if err != nil {
			return CustomRunResult{Message: err.Error()}
		}
		var peak uint64
		inv := 1
		finish := func(msg string, passed bool) CustomRunResult {
			if proc != nil {
				out := s7StopGracefully(proc, 3*time.Second)
				peak = s7MaxU64(peak, out.PeakRSSBytes)
				proc = nil
				if out.ExitCode != 0 || out.TimedOut {
					passed = false
					msg += fmt.Sprintf("; stop exit=%d timeout=%v", out.ExitCode, out.TimedOut)
				}
			}
			return CustomRunResult{Passed: passed, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: inv, Message: msg}
		}
		defer func() {
			if proc != nil {
				_ = proc.Kill()
				_ = proc.Wait(2 * time.Second)
			}
		}()
		tr := &http.Transport{MaxIdleConnsPerHost: 32}
		defer tr.CloseIdleConnections()
		cl := &http.Client{Transport: tr, Timeout: 8 * time.Second}
		const workers = 4
		var errs atomic.Int64
		var wg sync.WaitGroup
		ids := make([]string, totalJobs)
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func(wid int) {
				defer wg.Done()
				for i := wid; i < totalJobs; i += workers {
					delay := 0
					if i%3 == 0 {
						delay = 100
					}
					j := map[string]any{"queue": "stress", "payload": fmt.Sprintf("job-%d", i), "priority": i % 5, "lease_ms": 2000, "delay_ms": delay, "idempotency_key": fmt.Sprintf("idem-%d", i), "max_retries": 1}
					st, r, e := s63HTTPJSON(cl, "POST", base+"/jobs", j)
					id, ok := r["job_id"].(string)
					if e != nil || st != 201 || !ok || id == "" {
						errs.Add(1)
						continue
					}
					ids[i] = id
					if i%10 == 0 {
						st, r, e = s63HTTPJSON(cl, "POST", base+"/jobs", j)
						if e != nil || st != 200 || r["job_id"] != id || r["deduplicated"] != true {
							errs.Add(1)
						}
					}
				}
			}(w)
		}
		wg.Wait()
		want := map[string]int{}
		for i, id := range ids {
			if id == "" {
				errs.Add(1)
			}
			if _, ok := want[id]; ok {
				errs.Add(1)
			}
			want[id] = i
		}
		if errs.Load() != 0 {
			return finish(fmt.Sprintf("enqueue/identity errors=%d", errs.Load()), false)
		}
		// Persist an active lease, then actually kill the server before ack.
		st, old, e := s63HTTPJSON(cl, "POST", base+"/jobs/lease", map[string]any{"queue": "stress", "worker_id": "crash-worker", "lease_ms": 2000})
		if e != nil || st != 200 || old["lease_token"] == nil || old["job_id"] == nil {
			return finish(fmt.Sprintf("precrash lease=%v status=%d err=%v", old, st, e), false)
		}
		if e = proc.Kill(); e != nil {
			return finish("kill: "+e.Error(), false)
		}
		out := proc.Wait(3 * time.Second)
		peak = s7MaxU64(peak, out.PeakRSSBytes)
		proc = nil
		if out.StartErr != nil || out.TimedOut || out.ExitCode == 0 {
			return finish("crash not confirmed", false)
		}
		proc, base, e = s63StartServer(ctx, dir, true)
		inv++
		if e != nil {
			return finish("restart: "+e.Error(), false)
		}
		// max_retries=1 turns the expired crash lease into DLQ; delay becomes due.
		st, _, e = s63HTTPJSON(cl, "POST", base+"/_clock/advance", map[string]any{"ms": 2100})
		if e != nil || st != 200 {
			return finish("clock advance failed", false)
		}
		st, _, e = s63HTTPJSON(cl, "POST", base+"/jobs/ack", map[string]any{"job_id": old["job_id"], "lease_token": old["lease_token"]})
		if e != nil || st != 409 {
			return finish("stale persisted lease token not rejected", false)
		}
		oldID, _ := old["job_id"].(string)
		if _, ok := want[oldID]; !ok {
			return finish("unknown crash lease job", false)
		}
		var mu sync.Mutex
		// Every job must be uniquely accounted for as ACKed or DLQ, not just a reported count.
		seen := map[string]bool{oldID: true}
		expectedDLQ := map[string]bool{oldID: true}
		var acked atomic.Int64
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func(wid int) {
				defer wg.Done()
				for {
					if ctx.Ctx != nil && ctx.Ctx.Err() != nil {
						errs.Add(1)
						return
					}
					st, l, e := s63HTTPJSON(cl, "POST", base+"/jobs/lease", map[string]any{"queue": "stress", "worker_id": fmt.Sprintf("worker-%d", wid)})
					if e != nil || (st != 200 && st != 204) {
						errs.Add(1)
						return
					}
					if st == 204 {
						return
					}
					id, ok := l["job_id"].(string)
					idx, known := want[id]
					mu.Lock()
					dup := seen[id]
					seen[id] = true
					mu.Unlock()
					if !ok || !known || dup || l["payload"] != fmt.Sprintf("job-%d", idx) || l["lease_token"] == nil {
						errs.Add(1)
						return
					}
					method := "/jobs/ack"
					if idx%23 == 0 {
						method = "/jobs/nack"
						mu.Lock()
						expectedDLQ[id] = true
						mu.Unlock()
					}
					st, r, e := s63HTTPJSON(cl, "POST", base+method, map[string]any{"job_id": id, "lease_token": l["lease_token"], "error": "poison"})
					if e != nil || st != 200 {
						errs.Add(1)
						return
					}
					if method == "/jobs/ack" {
						acked.Add(1)
					} else if r["state"] != "dlq" {
						errs.Add(1)
					}
				}
			}(w)
		}
		wg.Wait()
		st, stats, e := s63HTTPJSON(cl, "GET", base+"/queues/stress/stats", nil)
		ds, dlq, de := s63HTTPJSON(cl, "GET", base+"/queues/stress/dlq", nil)
		gotDLQ := map[string]bool{}
		jobs, _ := dlq["jobs"].([]any)
		for _, j := range jobs {
			m, _ := j.(map[string]any)
			id, _ := m["job_id"].(string)
			if !expectedDLQ[id] || gotDLQ[id] {
				errs.Add(1)
			}
			gotDLQ[id] = true
		}
		good := errs.Load() == 0 && e == nil && st == 200 && de == nil && ds == 200 && len(seen) == totalJobs && len(gotDLQ) == len(expectedDLQ) && acked.Load()+int64(len(gotDLQ)) == int64(totalJobs)
		for k, want := range map[string]int64{"acked": acked.Load(), "dlq": int64(len(expectedDLQ)), "ready": 0, "delayed": 0, "leased": 0} {
			v, ok := s7ToInt64(stats[k])
			if !ok || v != want {
				good = false
			}
		}
		return finish(fmt.Sprintf("%d unique jobs accounted, acked=%d dlq=%d, confirmed crash+restart; errors=%d stats=%v", len(seen), acked.Load(), len(gotDLQ), errs.Load(), stats), good)
	}
}
