package suites

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
)

func s62ResilGateway() ChallengeSuite {
	return ChallengeSuite{
		ID:              62,
		Slug:            "resil-gateway",
		Title:           "Rate Limiter, Circuit Breaker & Bulkhead Resilience Gateway",
		Stage:           7,
		HostTier:        "L2+L4+L5",
		HarnessMode:     "net-protocol",
		DesignPressures: []string{"DP-09", "DP-10"},
		Reuses:          []int{13, 20, 56},
		Cases: func() []TestCase {
			return []TestCase{
				{
					Name:        "token_bucket_virtual_clock",
					Category:    "smoke",
					Description: "Enforce token bucket burst capacity and deterministic virtual clock refill",
					Timeout:     10 * time.Second,
					CustomRun:   s62RunTokenBucketVirtualClock,
				},
				{
					Name:        "circuit_breaker_half_open_single_probe",
					Category:    "conformance",
					Description: "Open CB after 3 503s, shed with 0 upstream hits, and admit exactly 1 probe under 50 concurrent Half-Open calls",
					Timeout:     12 * time.Second,
					CustomRun:   s62RunHalfOpenSingleProbe,
				},
				{
					Name:        "bulkhead_isolation_blackhole_route",
					Category:    "conformance",
					Description: "Blackholed /slow/ route saturating bulkhead must not starve /fast/ route",
					Timeout:     12 * time.Second,
					CustomRun:   s62RunBulkheadIsolation,
				},
				{
					Name:        "jittered_retry_and_eof_shutdown",
					Category:    "conformance",
					Description: "Idempotent GET retries 503 up to max_retries, non-idempotent POST does not retry, stdin EOF exits 0",
					Timeout:     10 * time.Second,
					CustomRun:   s62RunRetriesAndEOF,
				},
				{
					Name:        "invalid_config_and_bad_clock_advance",
					Category:    "adversarial",
					Description: "Reject bad TOML (exit 1), bad flags (exit 2), and negative /_clock/advance (400)",
					Timeout:     10 * time.Second,
					CustomRun:   s62RunAdversarial,
				},
				{
					Name:               "stress_concurrent_half_open_and_bulkhead",
					Category:           "stress",
					Description:        "N=100 vs 10N=1000 mixed requests with repeated Half-Open 50-way storms and bulkhead isolation",
					Timeout:            30 * time.Second,
					MaxWorkingRSSBytes: 48 * mib64,
					Stress: &StressSpec{
						MaxWorkingRSSBytes: 48 * mib64,
						Scaling: &ScalingSpec{
							MaxRatio:        25.0,
							SmallCustomRun:  s62RunStressScaled(100),
							MinBaseDuration: 30 * time.Millisecond,
						},
					},
					CustomRun: s62RunStressScaled(1000),
				},
			}
		},
	}
}

func s62HTTPDo(method, url string, body []byte) (int, []byte, error) {
	req, err := http.NewRequest(method, url, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	cl := &http.Client{Timeout: 4 * time.Second}
	resp, err := cl.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b, nil
}

func s62WriteTOML(ctx CustomRunContext, body string) (string, func()) {
	p := filepath.Join(ctx.WorkDir, fmt.Sprintf("s62-%d.toml", time.Now().UnixNano()))
	_ = os.WriteFile(p, []byte(body), 0o644)
	return p, func() { _ = os.Remove(p) }
}

func s62RunTokenBucketVirtualClock(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	upAddr, stopUp, err := s61StartMockHTTP(ctx, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "ok")
	}))
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	defer stopUp()

	cfgPath, rmCfg := s62WriteTOML(ctx, fmt.Sprintf(`[gateway]
default_timeout_ms = 2000
prng_seed = 42

[[routes]]
prefix = "/api/"
upstream = %q
rate_capacity = 5
rate_refill_per_sec = 2.0
bulkhead_max = 10
cb_failure_threshold = 5
cb_open_timeout_ms = 5000
max_retries = 0
`, upAddr))
	defer rmCfg()

	proc, err := ctx.StartManaged(ManagedProcSpec{
		Argv:    append(append([]string{}, ctx.BaseCmd...), "--listen", "127.0.0.1:0", "--config", cfgPath, "--clock-mode", "virtual"),
		WorkDir: ctx.WorkDir,
		Env:     ctx.Env,
	})
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	addr, err := s7WaitReady(proc, 5*time.Second)
	if err != nil {
		out := s7StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: err.Error()}
	}
	base := "http://" + addr

	for i := 0; i < 7; i++ {
		st, _, err := s62HTTPDo("GET", base+"/api/ping", nil)
		want := 200
		if i >= 5 {
			want = 429
		}
		if err != nil || st != want {
			out := s7StopGracefully(proc, 2*time.Second)
			return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("burst[%d] got %d want %d err=%v", i, st, want, err)}
		}
	}

	st, _, err := s62HTTPDo("POST", base+"/_clock/advance", []byte(`{"ms":1000}`))
	if err != nil || st != 200 {
		out := s7StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("clock advance failed: %d %v", st, err)}
	}

	for i := 0; i < 3; i++ {
		st, _, err := s62HTTPDo("GET", base+"/api/ping", nil)
		want := 200
		if i == 2 {
			want = 429
		}
		if err != nil || st != want {
			out := s7StopGracefully(proc, 2*time.Second)
			return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("refill[%d] got %d want %d err=%v", i, st, want, err)}
		}
	}

	out := s7StopGracefully(proc, 2*time.Second)
	return CustomRunResult{Passed: out.ExitCode == 0, Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: "token bucket burst + virtual clock refill verified"}
}

func s62RunHalfOpenSingleProbe(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	var upHits atomic.Int64
	var failMode atomic.Bool
	failMode.Store(true)
	probeGate := make(chan struct{})

	upAddr, stopUp, err := s61StartMockHTTP(ctx, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upHits.Add(1)
		if r.URL.Path == "/api/probe" {
			<-probeGate
		}
		if failMode.Load() {
			w.WriteHeader(503)
			return
		}
		_, _ = io.WriteString(w, "ok")
	}))
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	defer stopUp()

	cfgPath, rmCfg := s62WriteTOML(ctx, fmt.Sprintf(`[gateway]
default_timeout_ms = 3000
prng_seed = 42

[[routes]]
prefix = "/api/"
upstream = %q
rate_capacity = 1000
rate_refill_per_sec = 1000.0
bulkhead_max = 100
cb_failure_threshold = 3
cb_open_timeout_ms = 5000
max_retries = 0
`, upAddr))
	defer rmCfg()

	proc, err := ctx.StartManaged(ManagedProcSpec{
		Argv:    append(append([]string{}, ctx.BaseCmd...), "--listen", "127.0.0.1:0", "--config", cfgPath, "--clock-mode", "virtual"),
		WorkDir: ctx.WorkDir,
		Env:     ctx.Env,
	})
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	addr, err := s7WaitReady(proc, 5*time.Second)
	if err != nil {
		out := s7StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: err.Error()}
	}
	base := "http://" + addr

	// 3 failures -> CB Open
	for i := 0; i < 3; i++ {
		st, _, _ := s62HTTPDo("GET", base+"/api/work", nil)
		if st != 503 {
			out := s7StopGracefully(proc, 2*time.Second)
			return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("trip req %d got %d", i, st)}
		}
	}
	// 10 open rejections with 0 upstream hits
	before := upHits.Load()
	for i := 0; i < 10; i++ {
		st, _, _ := s62HTTPDo("GET", base+"/api/work", nil)
		if st != 503 {
			out := s7StopGracefully(proc, 2*time.Second)
			return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("open req %d got %d", i, st)}
		}
	}
	if upHits.Load() != before {
		out := s7StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: "open CB hit upstream"}
	}

	// Advance past open timeout and fire 50 concurrent requests
	_, _, _ = s62HTTPDo("POST", base+"/_clock/advance", []byte(`{"ms":5000}`))
	failMode.Store(false)
	upHits.Store(0)

	var wg sync.WaitGroup
	var okCnt, rejCnt atomic.Int64
	tr := &http.Transport{MaxIdleConnsPerHost: 64}
	cl := &http.Client{Transport: tr, Timeout: 4 * time.Second}
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, err := cl.Get(base + "/api/probe")
			if err != nil {
				return
			}
			resp.Body.Close()
			if resp.StatusCode == 200 {
				okCnt.Add(1)
			} else if resp.StatusCode == 503 {
				rejCnt.Add(1)
			}
		}()
	}

	dl := time.Now().Add(3 * time.Second)
	for (rejCnt.Load() < 49 || upHits.Load() < 1) && time.Now().Before(dl) {
		time.Sleep(10 * time.Millisecond)
	}
	close(probeGate)
	wg.Wait()

	out := s7StopGracefully(proc, 2*time.Second)
	if upHits.Load() != 1 || okCnt.Load() != 1 || rejCnt.Load() != 49 || out.ExitCode != 0 {
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("single-probe failed: hits=%d ok=%d rej=%d exit=%d", upHits.Load(), okCnt.Load(), rejCnt.Load(), out.ExitCode)}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: "50-way Half-Open single-probe verified (1 probe, 49 shed)"}
}

func s62RunBulkheadIsolation(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	slowHold := make(chan struct{})
	upAddr, stopUp, err := s61StartMockHTTP(ctx, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow/work" {
			<-slowHold
		}
		_, _ = io.WriteString(w, "ok")
	}))
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	defer func() {
		select {
		case <-slowHold:
		default:
			close(slowHold)
		}
		stopUp()
	}()

	cfgPath, rmCfg := s62WriteTOML(ctx, fmt.Sprintf(`[gateway]
default_timeout_ms = 3000
prng_seed = 42

[[routes]]
prefix = "/slow/"
upstream = %q
rate_capacity = 1000
rate_refill_per_sec = 1000.0
bulkhead_max = 2
cb_failure_threshold = 10
cb_open_timeout_ms = 5000
max_retries = 0

[[routes]]
prefix = "/fast/"
upstream = %q
rate_capacity = 1000
rate_refill_per_sec = 1000.0
bulkhead_max = 50
cb_failure_threshold = 10
cb_open_timeout_ms = 5000
max_retries = 0
`, upAddr, upAddr))
	defer rmCfg()

	proc, err := ctx.StartManaged(ManagedProcSpec{
		Argv:    append(append([]string{}, ctx.BaseCmd...), "--listen", "127.0.0.1:0", "--config", cfgPath),
		WorkDir: ctx.WorkDir,
		Env:     ctx.Env,
	})
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	addr, err := s7WaitReady(proc, 5*time.Second)
	if err != nil {
		out := s7StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: err.Error()}
	}
	base := "http://" + addr

	// Saturate /slow/ bulkhead (max=2)
	var slowWG sync.WaitGroup
	for i := 0; i < 2; i++ {
		slowWG.Add(1)
		go func() {
			defer slowWG.Done()
			_, _, _ = s62HTTPDo("GET", base+"/slow/work", nil)
		}()
	}
	// Wait until /_resil/status shows bulkhead_active == 2 on /slow/
	dl := time.Now().Add(2 * time.Second)
	for time.Now().Before(dl) {
		st, b, err := s62HTTPDo("GET", base+"/_resil/status", nil)
		if err == nil && st == 200 && bytes.Contains(b, []byte(`"bulkhead_active":2`)) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	// 3rd /slow/ must be rejected with 503
	stSlow3, _, _ := s62HTTPDo("GET", base+"/slow/work", nil)
	if stSlow3 != 503 {
		close(slowHold)
		slowWG.Wait()
		out := s7StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("expected 3rd /slow/ 503, got %d", stSlow3)}
	}

	// 50 concurrent /fast/ requests must ALL succeed
	var fastOK atomic.Int64
	var fastWG sync.WaitGroup
	tr := &http.Transport{MaxIdleConnsPerHost: 64}
	cl := &http.Client{Transport: tr, Timeout: 3 * time.Second}
	for i := 0; i < 50; i++ {
		fastWG.Add(1)
		go func() {
			defer fastWG.Done()
			r, err := cl.Get(base + "/fast/ok")
			if err == nil {
				r.Body.Close()
				if r.StatusCode == 200 {
					fastOK.Add(1)
				}
			}
		}()
	}
	fastWG.Wait()
	close(slowHold)
	slowWG.Wait()
	out := s7StopGracefully(proc, 2*time.Second)
	if fastOK.Load() != 50 || out.ExitCode != 0 {
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("fastOK=%d/50 exit=%d", fastOK.Load(), out.ExitCode)}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: "bulkhead isolation across /slow/ and /fast/ verified"}
}

func s62RunRetriesAndEOF(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	var getCalls, postCalls atomic.Int64
	upAddr, stopUp, err := s61StartMockHTTP(ctx, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			n := getCalls.Add(1)
			if n <= 2 {
				w.WriteHeader(503)
				return
			}
			_, _ = io.WriteString(w, "recovered")
			return
		}
		postCalls.Add(1)
		w.WriteHeader(503)
	}))
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	defer stopUp()

	cfgPath, rmCfg := s62WriteTOML(ctx, fmt.Sprintf(`[gateway]
default_timeout_ms = 2000
prng_seed = 42

[[routes]]
prefix = "/api/"
upstream = %q
rate_capacity = 100
rate_refill_per_sec = 100.0
bulkhead_max = 10
cb_failure_threshold = 10
cb_open_timeout_ms = 5000
max_retries = 2
retry_base_ms = 10
retry_max_ms = 50
`, upAddr))
	defer rmCfg()

	proc, err := ctx.StartManaged(ManagedProcSpec{
		Argv:    append(append([]string{}, ctx.BaseCmd...), "--listen", "127.0.0.1:0", "--config", cfgPath),
		WorkDir: ctx.WorkDir,
		Env:     ctx.Env,
	})
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	addr, err := s7WaitReady(proc, 5*time.Second)
	if err != nil {
		out := s7StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: err.Error()}
	}
	base := "http://" + addr

	stG, bodyG, err := s62HTTPDo("GET", base+"/api/retry", nil)
	stP, _, err2 := s62HTTPDo("POST", base+"/api/noretry", []byte("x"))
	out := s7StopGracefully(proc, 2*time.Second)
	if err != nil || err2 != nil || stG != 200 || string(bodyG) != "recovered" || getCalls.Load() != 3 || stP != 503 || postCalls.Load() != 1 || out.ExitCode != 0 {
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("stG=%d getCalls=%d stP=%d postCalls=%d exit=%d", stG, getCalls.Load(), stP, postCalls.Load(), out.ExitCode)}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: "idempotent GET retry + non-idempotent POST no-retry + EOF exit 0 verified"}
}

func s62RunAdversarial(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	outFlags := ctx.RunProcess(append(append([]string{}, ctx.BaseCmd...), "--listen", "127.0.0.1:0"), ctx.WorkDir, ctx.Env, nil, 3*time.Second)
	peak := outFlags.PeakRSSBytes
	if outFlags.ExitCode != 2 || len(bytes.TrimSpace(outFlags.Stderr)) == 0 {
		return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 1, Message: fmt.Sprintf("missing flags exit=%d", outFlags.ExitCode)}
	}

	badCfg, rmBad := s62WriteTOML(ctx, "not = [valid toml")
	defer rmBad()
	outToml := ctx.RunProcess(append(append([]string{}, ctx.BaseCmd...), "--listen", "127.0.0.1:0", "--config", badCfg), ctx.WorkDir, ctx.Env, nil, 3*time.Second)
	if outToml.PeakRSSBytes > peak {
		peak = outToml.PeakRSSBytes
	}
	if outToml.ExitCode != 1 {
		return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 2, Message: fmt.Sprintf("bad toml exit=%d", outToml.ExitCode)}
	}

	cfgPath, rmCfg := s62WriteTOML(ctx, `[gateway]
default_timeout_ms = 500
prng_seed = 1
[[routes]]
prefix = "/api/"
upstream = "127.0.0.1:1"
rate_capacity = 5
rate_refill_per_sec = 1.0
bulkhead_max = 2
cb_failure_threshold = 3
cb_open_timeout_ms = 1000
`)
	defer rmCfg()
	proc, err := ctx.StartManaged(ManagedProcSpec{
		Argv:    append(append([]string{}, ctx.BaseCmd...), "--listen", "127.0.0.1:0", "--config", cfgPath, "--clock-mode", "virtual"),
		WorkDir: ctx.WorkDir,
		Env:     ctx.Env,
	})
	if err != nil {
		return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 2, Message: err.Error()}
	}
	addr, err := s7WaitReady(proc, 5*time.Second)
	if err != nil {
		so := s7StopGracefully(proc, 2*time.Second)
		if so.PeakRSSBytes > peak {
			peak = so.PeakRSSBytes
		}
		return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 3, Message: err.Error()}
	}
	stNeg, _, _ := s62HTTPDo("POST", "http://"+addr+"/_clock/advance", []byte(`{"ms":-5}`))
	so := s7StopGracefully(proc, 2*time.Second)
	if so.PeakRSSBytes > peak {
		peak = so.PeakRSSBytes
	}
	if stNeg != 400 || so.ExitCode != 0 {
		return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 3, Message: fmt.Sprintf("negative clock advance status=%d exit=%d", stNeg, so.ExitCode)}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 3, Message: "invalid flags/TOML and negative clock advance verified"}
}

func s62RunStressScaled(totalReqs int) func(CustomRunContext) CustomRunResult {
	return func(ctx CustomRunContext) CustomRunResult {
		start := time.Now()
		var failHalf atomic.Bool
		var halfProbeHits atomic.Int64
		var gateMu sync.Mutex
		var probeGate, blackholeGate chan struct{}
		var blockedHits, limitedHits atomic.Int64
		upAddr, stopUp, err := s61StartMockHTTP(ctx, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/blackhole/work" {
				blockedHits.Add(1)
				gateMu.Lock()
				gate := blackholeGate
				gateMu.Unlock()
				if gate != nil {
					select {
					case <-gate:
					case <-r.Context().Done():
						return
					}
				}
			}
			if r.URL.Path == "/limited/work" {
				limitedHits.Add(1)
			}
			if r.URL.Path == "/cb/probe" {
				halfProbeHits.Add(1)
				gateMu.Lock()
				gate := probeGate
				gateMu.Unlock()
				if gate != nil {
					select {
					case <-gate:
					case <-r.Context().Done():
						return
					}
				}
			}
			if r.URL.Path == "/cb/fail" || (r.URL.Path == "/cb/probe" && failHalf.Load()) {
				w.WriteHeader(503)
				return
			}
			_, _ = io.WriteString(w, "ok")
		}))
		if err != nil {
			return CustomRunResult{Passed: false, Message: err.Error()}
		}
		defer stopUp()

		cfgPath, rmCfg := s62WriteTOML(ctx, fmt.Sprintf(`[gateway]
default_timeout_ms = 2000
prng_seed = 42

[[routes]]
prefix = "/healthy/"
upstream = %q
rate_capacity = 10000
rate_refill_per_sec = 10000.0
bulkhead_max = 64
cb_failure_threshold = 50
cb_open_timeout_ms = 1000
max_retries = 0

[[routes]]
prefix = "/cb/"
upstream = %q
rate_capacity = 10000
rate_refill_per_sec = 10000.0
bulkhead_max = 64
cb_failure_threshold = 3
cb_open_timeout_ms = 1000
max_retries = 0

[[routes]]
prefix = "/limited/"
upstream = %q
rate_capacity = 1
rate_refill_per_sec = 1.0
bulkhead_max = 8
cb_failure_threshold = 10
cb_open_timeout_ms = 1000
max_retries = 0

[[routes]]
prefix = "/blackhole/"
upstream = %q
rate_capacity = 1000
rate_refill_per_sec = 1000.0
bulkhead_max = 1
cb_failure_threshold = 100
cb_open_timeout_ms = 1000
max_retries = 0
`, upAddr, upAddr, upAddr, upAddr))
		defer rmCfg()

		proc, err := ctx.StartManaged(ManagedProcSpec{
			Argv:    append(append([]string{}, ctx.BaseCmd...), "--listen", "127.0.0.1:0", "--config", cfgPath, "--clock-mode", "virtual"),
			WorkDir: ctx.WorkDir,
			Env:     ctx.Env,
		})
		if err != nil {
			return CustomRunResult{Passed: false, Message: err.Error()}
		}
		addr, err := s7WaitReady(proc, 5*time.Second)
		if err != nil {
			out := s7StopGracefully(proc, 2*time.Second)
			return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: err.Error()}
		}
		base := "http://" + addr

		tr := &http.Transport{MaxIdleConnsPerHost: 64}
		defer tr.CloseIdleConnections()
		cl := &http.Client{Transport: tr, Timeout: 5 * time.Second}
		var healthyFail atomic.Int64
		cycles := totalReqs / 50
		if cycles < 2 {
			cycles = 2
		}
		cycleErr := ""
		for cycle := 0; cycle < cycles && cycleErr == ""; cycle++ {
			failHalf.Store(false)
			for i := 0; i < 3; i++ {
				st, _, e := s62HTTPDo("GET", base+"/cb/fail", nil)
				if e != nil || st != 503 {
					cycleErr = fmt.Sprintf("trip %d: status=%d err=%v", i, st, e)
				}
			}
			if cycleErr != "" {
				break
			}
			st, _, e := s62HTTPDo("POST", base+"/_clock/advance", []byte(`{"ms":1000}`))
			if e != nil || st != 200 {
				cycleErr = "clock advance failed"
				break
			}
			halfProbeHits.Store(0)
			gate := make(chan struct{})
			gateMu.Lock()
			probeGate = gate
			bhGate := make(chan struct{})
			blackholeGate = bhGate
			gateMu.Unlock()
			blockedHits.Store(0)
			limitedHits.Store(0)
			bhResult := make(chan int, 1)
			go func() {
				r, e := cl.Get(base + "/blackhole/work")
				if e != nil {
					bhResult <- 0
					return
				}
				r.Body.Close()
				bhResult <- r.StatusCode
			}()
			until := time.Now().Add(500 * time.Millisecond)
			for blockedHits.Load() != 1 && time.Now().Before(until) {
				time.Sleep(time.Millisecond)
			}
			if blockedHits.Load() != 1 {
				cycleErr = "blackhole upstream never received first request"
			}
			st1, _, e1 := s62HTTPDo("GET", base+"/limited/work", nil)
			st2, _, e2 := s62HTTPDo("GET", base+"/limited/work", nil)
			st3, _, e3 := s62HTTPDo("GET", base+"/blackhole/work", nil)
			if e1 != nil || e2 != nil || e3 != nil || st1 != 200 || st2 != 429 || limitedHits.Load() != 1 || st3 != 503 || blockedHits.Load() != 1 {
				cycleErr = fmt.Sprintf("rate/bulkhead mismatch: %d/%d/%d hits=%d/%d errors=%v/%v/%v", st1, st2, st3, limitedHits.Load(), blockedHits.Load(), e1, e2, e3)
			}

			var probes sync.WaitGroup
			var okCnt, rejCnt atomic.Int64
			for i := 0; i < 50; i++ {
				probes.Add(1)
				go func() {
					defer probes.Done()
					r, e := cl.Get(base + "/cb/probe")
					if e != nil {
						return
					}
					defer r.Body.Close()
					if r.StatusCode == 200 {
						okCnt.Add(1)
					} else if r.StatusCode == 503 {
						rejCnt.Add(1)
					}
				}()
			}
			// Concurrent healthy path requests must succeed while the probe is deliberately held open.
			var healthy sync.WaitGroup
			for i := cycle; i < totalReqs; i += cycles {
				healthy.Add(1)
				go func() {
					defer healthy.Done()
					r, e := cl.Get(base + "/healthy/ok")
					if e != nil || r.StatusCode != 200 {
						healthyFail.Add(1)
					}
					if r != nil {
						buf, e := io.ReadAll(r.Body)
						if e != nil || string(buf) != "ok" {
							healthyFail.Add(1)
						}
						r.Body.Close()
					}
				}()
			}
			healthy.Wait()
			close(bhGate)
			if st := <-bhResult; st != 200 {
				cycleErr = fmt.Sprintf("held blackhole request returned %d after release", st)
			}
			dl := time.Now().Add(2 * time.Second)
			for (rejCnt.Load() < 49 || halfProbeHits.Load() < 1) && time.Now().Before(dl) {
				time.Sleep(5 * time.Millisecond)
			}
			close(gate)
			probes.Wait()
			gateMu.Lock()
			probeGate = nil
			blackholeGate = nil
			gateMu.Unlock()
			if halfProbeHits.Load() != 1 || okCnt.Load() != 1 || rejCnt.Load() != 49 {
				cycleErr = fmt.Sprintf("cycle %d: probe hits=%d ok=%d rejects=%d", cycle, halfProbeHits.Load(), okCnt.Load(), rejCnt.Load())
			}
		}
		out := s7StopGracefully(proc, 3*time.Second)
		if healthyFail.Load() != 0 || cycleErr != "" || out.ExitCode != 0 {
			return CustomRunResult{Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("healthy failures=%d; %s; exit=%d", healthyFail.Load(), cycleErr, out.ExitCode)}
		}
		_ = json.Valid(nil)
		_ = net.IPv4len
		return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("%d healthy requests concurrent with %d 50-way Half-Open storms and rate-limit/blocked bulkhead checks; exactly one upstream probe each", totalReqs, cycles)}
	}
}
