package suites

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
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

func s56L7Proxy() ChallengeSuite {
	return ChallengeSuite{
		ID:              56,
		Slug:            "l7-proxy",
		Title:           "L7 Reverse Proxy with Active Health Checks & Streaming Backpressure",
		Stage:           6,
		HostTier:        "L4+L5",
		HarnessMode:     "net-protocol",
		DesignPressures: []string{"DP-06", "DP-07", "DP-09"},
		Reuses:          []int{12, 13, 20, 52, 53},
		Cases: func() []TestCase { return []TestCase{
			{
				Name:        "host_longest_prefix_and_weighted_rr",
				Category:    "smoke",
				Description: "Route by Host + longest path_prefix and distribute smooth weighted-rr ~3:1",
				Timeout:     10 * time.Second,
				CustomRun:   s56RunRoutingAndWeightedRR,
			},
			{
				Name:        "active_health_failover_and_recovery",
				Category:    "conformance",
				Description: "Eject failing backend on /health 503, recover on 200, and return 502/503 when all unhealthy",
				Timeout:     10 * time.Second,
				CustomRun:   s56RunHealthFailover,
			},
			{
				Name:        "hop_by_hop_headers_and_least_conn",
				Category:    "conformance",
				Description: "Strip RFC 9110 hop-by-hop headers, append X-Forwarded-For/Via, and honor least-conn",
				Timeout:     10 * time.Second,
				CustomRun:   s56RunHopByHopAndLeastConn,
			},
			{
				Name:        "malformed_toml_and_downstream_abort",
				Category:    "adversarial",
				Description: "Exit non-zero on invalid TOML config and close upstream immediately on downstream RST",
				Timeout:     10 * time.Second,
				CustomRun:   s56RunAdversarial,
			},
			{
				Name:               "stress_slow_consumer_30mb_backpressure",
				Category:           "stress",
				Description:        "Stream 30 MB through proxy to throttled reader in bounded RSS without drops",
				Timeout:            30 * time.Second,
				MaxWorkingRSSBytes: 24 * mib64,
				Stress: &StressSpec{
					MaxWorkingRSSBytes: 24 * mib64,
					Scaling: &ScalingSpec{
						MaxRatio:        25.0,
						SmallCustomRun:  s56RunStressSlowScaled(3 * 1024 * 1024),
						MinBaseDuration: 30 * time.Millisecond,
					},
				},
				CustomRun: s56RunStressSlowScaled(30 * 1024 * 1024),
			},
		} },
	}
}

func s56StartBackend(ctx context.Context, h http.Handler) (string, func(), error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", nil, err
	}
	srv := &http.Server{Handler: h}
	go func() { _ = srv.Serve(ln) }()
	stop := func() {
		c, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = srv.Shutdown(c)
	}
	go func() {
		if ctx != nil {
			<-ctx.Done()
			stop()
		}
	}()
	return ln.Addr().String(), stop, nil
}

func s56SendHostReq(ctx CustomRunContext, proxyAddr, host, path string, extraHeaders map[string]string) (int, http.Header, []byte, error) {
	c, err := s6DialContext(ctx, "tcp", proxyAddr, 3*time.Second)
	if err != nil {
		return 0, nil, nil, err
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	req, err := http.NewRequest("GET", "http://"+host+path, nil)
	if err != nil {
		return 0, nil, nil, err
	}
	req.Host = host
	for k, v := range extraHeaders {
		req.Header.Set(k, v)
	}
	if err := req.Write(c); err != nil {
		return 0, nil, nil, err
	}
	resp, err := http.ReadResponse(bufio.NewReader(c), req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, body, err
}

func s56RunRoutingAndWeightedRR(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	bV1, stopV1, err := s56StartBackend(ctx.Ctx, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "v1")
	}))
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	defer stopV1()
	bV2A, stopV2A, _ := s56StartBackend(ctx.Ctx, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "v2A")
	}))
	defer stopV2A()
	bV2B, stopV2B, _ := s56StartBackend(ctx.Ctx, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "v2B")
	}))
	defer stopV2B()
	bOther, stopOther, _ := s56StartBackend(ctx.Ctx, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "other")
	}))
	defer stopOther()

	tomlCfg := fmt.Sprintf(`[health]
interval_ms = 50
timeout_ms = 200
fail_threshold = 2
pass_threshold = 1
path = "/health"

[[routes]]
host = "api.test"
path_prefix = "/"
strategy = "weighted-rr"
[[routes.backends]]
addr = %q
weight = 1

[[routes]]
host = "api.test"
path_prefix = "/v2"
strategy = "weighted-rr"
[[routes.backends]]
addr = %q
weight = 3
[[routes.backends]]
addr = %q
weight = 1

[[routes]]
host = "other.test"
path_prefix = "/"
strategy = "weighted-rr"
[[routes.backends]]
addr = %q
weight = 1
`, bV1, bV2A, bV2B, bOther)

	cfgPath := filepath.Join(ctx.WorkDir, fmt.Sprintf("s56-rr-%d.toml", time.Now().UnixNano()))
	_ = os.WriteFile(cfgPath, []byte(tomlCfg), 0o644)
	defer os.Remove(cfgPath)

	proc, err := ctx.StartManaged(ManagedProcSpec{
		Argv:    append(append([]string{}, ctx.BaseCmd...), "--listen", "127.0.0.1:0", "--config", cfgPath),
		WorkDir: ctx.WorkDir,
		Env:     ctx.Env,
	})
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	addr, err := s6WaitReady(proc, 5*time.Second)
	if err != nil {
		out := s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: err.Error()}
	}

	_, _, body1, err := s56SendHostReq(ctx, addr, "api.test", "/users", nil)
	_, _, body2, err2 := s56SendHostReq(ctx, addr, "other.test", "/v2/info", nil)
	if err != nil || err2 != nil || string(body1) != "v1" || string(body2) != "other" {
		out := s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("host/prefix mismatch: %q %q (%v %v)", body1, body2, err, err2)}
	}

	countA, countB := 0, 0
	for i := 0; i < 40; i++ {
		st, _, b, err := s56SendHostReq(ctx, addr, "api.test", "/v2/ping", nil)
		if err != nil || st != 200 {
			out := s6StopGracefully(proc, 2*time.Second)
			return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("v2 req failed: st=%d err=%v", st, err)}
		}
		if string(b) == "v2A" {
			countA++
		} else if string(b) == "v2B" {
			countB++
		}
	}
	out := s6StopGracefully(proc, 3*time.Second)
	if countA != 30 || countB != 10 {
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("expected 30:10 smooth weighted-rr split, got %d:%d", countA, countB)}
	}
	return CustomRunResult{Passed: out.ExitCode == 0, Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: "host + longest prefix + exact 30:10 weighted-rr verified"}
}

func s56RunHealthFailover(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	var healthyA, healthyB atomic.Bool
	healthyA.Store(true)
	healthyB.Store(true)

	bA, stopA, err := s56StartBackend(ctx.Ctx, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" && !healthyA.Load() {
			w.WriteHeader(503)
			return
		}
		_, _ = io.WriteString(w, "A")
	}))
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	defer stopA()
	bB, stopB, _ := s56StartBackend(ctx.Ctx, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" && !healthyB.Load() {
			w.WriteHeader(503)
			return
		}
		_, _ = io.WriteString(w, "B")
	}))
	defer stopB()

	tomlCfg := fmt.Sprintf(`[health]
interval_ms = 50
timeout_ms = 200
fail_threshold = 2
pass_threshold = 1
path = "/health"

[[routes]]
host = ""
path_prefix = "/"
strategy = "weighted-rr"
[[routes.backends]]
addr = %q
weight = 1
[[routes.backends]]
addr = %q
weight = 1
`, bA, bB)

	cfgPath := filepath.Join(ctx.WorkDir, fmt.Sprintf("s56-hc-%d.toml", time.Now().UnixNano()))
	_ = os.WriteFile(cfgPath, []byte(tomlCfg), 0o644)
	defer os.Remove(cfgPath)

	proc, err := ctx.StartManaged(ManagedProcSpec{
		Argv:    append(append([]string{}, ctx.BaseCmd...), "--listen", "127.0.0.1:0", "--config", cfgPath),
		WorkDir: ctx.WorkDir,
		Env:     ctx.Env,
	})
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	addr, err := s6WaitReady(proc, 5*time.Second)
	if err != nil {
		out := s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: err.Error()}
	}

	// Mark B unhealthy -> after ~150ms, all traffic must go to A
	healthyB.Store(false)
	time.Sleep(220 * time.Millisecond)
	for i := 0; i < 8; i++ {
		st, _, body, err := s56SendHostReq(ctx, addr, "any.test", "/work", nil)
		if err != nil || st != 200 || string(body) != "A" {
			out := s6StopGracefully(proc, 2*time.Second)
			return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("failover to A failed: st=%d body=%q err=%v", st, body, err)}
		}
	}

	// Mark A unhealthy too -> 502/503
	healthyA.Store(false)
	time.Sleep(220 * time.Millisecond)
	stDown, _, _, _ := s56SendHostReq(ctx, addr, "any.test", "/work", nil)
	if stDown != 502 && stDown != 503 {
		out := s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("expected 502/503 when all unhealthy, got %d", stDown)}
	}

	// Recover B -> traffic succeeds again
	healthyB.Store(true)
	time.Sleep(200 * time.Millisecond)
	stRec, _, bodyRec, err := s56SendHostReq(ctx, addr, "any.test", "/work", nil)
	out := s6StopGracefully(proc, 3*time.Second)
	if err != nil || stRec != 200 || string(bodyRec) != "B" || out.ExitCode != 0 {
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("recovery failed: st=%d body=%q err=%v", stRec, bodyRec, err)}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: "active health check ejection, 502/503 all-down, and recovery verified"}
}

func s56RunHopByHopAndLeastConn(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	var sawHeadersMu sync.Mutex
	var sawBadHop bool
	var sawXFF, sawVia bool
	holdCh := make(chan struct{})

	bSlow, stopSlow, err := s56StartBackend(ctx.Ctx, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			w.WriteHeader(200)
			return
		}
		if r.URL.Path == "/hold" {
			<-holdCh
			_, _ = io.WriteString(w, "slow")
			return
		}
		sawHeadersMu.Lock()
		if r.Header.Get("Proxy-Connection") != "" || r.Header.Get("Keep-Alive") != "" || r.Header.Get("X-Secret-Hop") != "" {
			sawBadHop = true
		}
		if r.Header.Get("X-Forwarded-For") != "" {
			sawXFF = true
		}
		if r.Header.Get("Via") != "" {
			sawVia = true
		}
		sawHeadersMu.Unlock()
		_, _ = io.WriteString(w, "B_SLOW")
	}))
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	defer func() {
		select {
		case <-holdCh:
		default:
			close(holdCh)
		}
		stopSlow()
	}()

	bFast, stopFast, _ := s56StartBackend(ctx.Ctx, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			w.WriteHeader(200)
			return
		}
		sawHeadersMu.Lock()
		if r.Header.Get("Proxy-Connection") != "" || r.Header.Get("Keep-Alive") != "" || r.Header.Get("X-Secret-Hop") != "" {
			sawBadHop = true
		}
		if r.Header.Get("X-Forwarded-For") != "" {
			sawXFF = true
		}
		if r.Header.Get("Via") != "" {
			sawVia = true
		}
		sawHeadersMu.Unlock()
		_, _ = io.WriteString(w, "B_FAST")
	}))
	defer stopFast()

	tomlCfg := fmt.Sprintf(`[health]
interval_ms = 100
timeout_ms = 200
fail_threshold = 2
pass_threshold = 1
path = "/health"

[[routes]]
host = ""
path_prefix = "/"
strategy = "least-conn"
[[routes.backends]]
addr = %q
weight = 1
[[routes.backends]]
addr = %q
weight = 1
`, bSlow, bFast)

	cfgPath := filepath.Join(ctx.WorkDir, fmt.Sprintf("s56-lc-%d.toml", time.Now().UnixNano()))
	_ = os.WriteFile(cfgPath, []byte(tomlCfg), 0o644)
	defer os.Remove(cfgPath)

	proc, err := ctx.StartManaged(ManagedProcSpec{
		Argv:    append(append([]string{}, ctx.BaseCmd...), "--listen", "127.0.0.1:0", "--config", cfgPath),
		WorkDir: ctx.WorkDir,
		Env:     ctx.Env,
	})
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	addr, err := s6WaitReady(proc, 5*time.Second)
	if err != nil {
		out := s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: err.Error()}
	}

	// Pin 1 slow connection on bSlow
	var holdWG sync.WaitGroup
	holdWG.Add(1)
	go func() {
		defer holdWG.Done()
		_, _, _, _ = s56SendHostReq(ctx, addr, "any.test", "/hold", nil)
	}()
	time.Sleep(80 * time.Millisecond)

	// Next fast request with hop-by-hop headers MUST go to bFast (least-conn = 0 vs 1 on bSlow)
	hdrs := map[string]string{
		"Connection":       "keep-alive, X-Secret-Hop",
		"Keep-Alive":       "timeout=5",
		"Proxy-Connection": "keep-alive",
		"X-Secret-Hop":     "leak",
	}
	st, _, body, err := s56SendHostReq(ctx, addr, "any.test", "/fast", hdrs)
	close(holdCh)
	holdWG.Wait()
	out := s6StopGracefully(proc, 3*time.Second)

	sawHeadersMu.Lock()
	bad, xff, via := sawBadHop, sawXFF, sawVia
	sawHeadersMu.Unlock()
	if err != nil || st != 200 || string(body) != "B_FAST" || bad || !xff || !via || out.ExitCode != 0 {
		return CustomRunResult{
			Passed:          false,
			Duration:        time.Since(start),
			PeakRSSBytes:    out.PeakRSSBytes,
			InvocationCount: 1,
			Message:           fmt.Sprintf("st=%d body=%q badHop=%v xff=%v via=%v err=%v", st, body, bad, xff, via, err),
		}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: "RFC 9110 hop-by-hop stripping, XFF/Via, and least-conn verified"}
}

func s56RunAdversarial(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	badToml := filepath.Join(ctx.WorkDir, fmt.Sprintf("s56-bad-%d.toml", time.Now().UnixNano()))
	_ = os.WriteFile(badToml, []byte("this is not valid toml = ["), 0o644)
	defer os.Remove(badToml)

	outBad := ctx.RunProcess(append(append([]string{}, ctx.BaseCmd...), "--listen", "127.0.0.1:0", "--config", badToml), ctx.WorkDir, ctx.Env, nil, 4*time.Second)
	peak := outBad.PeakRSSBytes
	if outBad.ExitCode == 0 {
		return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 1, Message: "malformed TOML exited 0"}
	}

	// Upstream close propagation when downstream aborts mid-stream
	upstreamClosed := make(chan struct{})
	upLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 1, Message: err.Error()}
	}
	defer upLn.Close()
	go func() {
		for {
			c, err := upLn.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				req, err := http.ReadRequest(bufio.NewReader(conn))
				if err != nil {
					return
				}
				if req.URL.Path == "/health" {
					_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok")
					return
				}
				_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\nContent-Length: 10485760\r\n\r\n")
				chunk := bytes.Repeat([]byte("Z"), 16*1024)
				for {
					_ = conn.SetWriteDeadline(time.Now().Add(500 * time.Millisecond))
					if _, werr := conn.Write(chunk); werr != nil {
						select {
						case <-upstreamClosed:
						default:
							close(upstreamClosed)
						}
						return
					}
					time.Sleep(15 * time.Millisecond)
				}
			}(c)
		}
	}()

	tomlCfg := fmt.Sprintf("[[routes]]\nhost = \"\"\npath_prefix = \"/\"\nstrategy = \"weighted-rr\"\n[[routes.backends]]\naddr = %q\nweight = 1\n", upLn.Addr().String())
	cfgPath := filepath.Join(ctx.WorkDir, fmt.Sprintf("s56-abort-%d.toml", time.Now().UnixNano()))
	_ = os.WriteFile(cfgPath, []byte(tomlCfg), 0o644)
	defer os.Remove(cfgPath)

	proc, err := ctx.StartManaged(ManagedProcSpec{
		Argv:    append(append([]string{}, ctx.BaseCmd...), "--listen", "127.0.0.1:0", "--config", cfgPath),
		WorkDir: ctx.WorkDir,
		Env:     ctx.Env,
	})
	if err != nil {
		return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 1, Message: err.Error()}
	}
	addr, err := s6WaitReady(proc, 5*time.Second)
	if err != nil {
		out := s6StopGracefully(proc, 2*time.Second)
		if out.PeakRSSBytes > peak {
			peak = out.PeakRSSBytes
		}
		return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 2, Message: err.Error()}
	}

	c, err := s6DialContext(ctx, "tcp", addr, 2*time.Second)
	if err != nil {
		_ = s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 2, Message: err.Error()}
	}
	_, _ = io.WriteString(c, "GET /stream HTTP/1.1\r\nHost: x\r\n\r\n")
	var firstBuf [512]byte
	_, _ = c.Read(firstBuf[:])
	if tc, ok := c.(*net.TCPConn); ok {
		_ = tc.SetLinger(0) // force RST on close!
	}
	_ = c.Close()

	aborted := false
	select {
	case <-upstreamClosed:
		aborted = true
	case <-time.After(2 * time.Second):
	}
	out2 := s6StopGracefully(proc, 3*time.Second)
	if out2.PeakRSSBytes > peak {
		peak = out2.PeakRSSBytes
	}
	if !aborted || out2.ExitCode != 0 {
		return CustomRunResult{Passed: false, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 2, Message: fmt.Sprintf("upstream close not propagated on downstream RST (aborted=%v exit=%d)", aborted, out2.ExitCode)}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 2, Message: "malformed TOML rejection + downstream RST upstream cancellation verified"}
}

func s56RunStressSlowScaled(totalBytes int) func(CustomRunContext) CustomRunResult {
	return func(ctx CustomRunContext) CustomRunResult {
		start := time.Now()
		tile := make([]byte, 4096)
		for i := range tile {
			tile[i] = byte((i*97 + 11) & 0xFF)
		}
		h := sha256.New()
		for rem := totalBytes; rem > 0; {
			n := len(tile)
			if rem < n {
				n = rem
			}
			_, _ = h.Write(tile[:n])
			rem -= n
		}
		wantSum := hex.EncodeToString(h.Sum(nil))

		bAddr, stopB, err := s56StartBackend(ctx.Ctx, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/health" {
				w.WriteHeader(200)
				return
			}
			w.Header().Set("Content-Length", fmt.Sprintf("%d", totalBytes))
			w.WriteHeader(200)
			for rem := totalBytes; rem > 0; {
				n := len(tile)
				if rem < n {
					n = rem
				}
				if _, werr := w.Write(tile[:n]); werr != nil {
					return
				}
				rem -= n
			}
		}))
		if err != nil {
			return CustomRunResult{Passed: false, Message: err.Error()}
		}
		defer stopB()

		tomlCfg := fmt.Sprintf("[[routes]]\nhost = \"\"\npath_prefix = \"/\"\nstrategy = \"weighted-rr\"\n[[routes.backends]]\naddr = %q\nweight = 1\n", bAddr)
		cfgPath := filepath.Join(ctx.WorkDir, fmt.Sprintf("s56-slow-%d.toml", time.Now().UnixNano()))
		_ = os.WriteFile(cfgPath, []byte(tomlCfg), 0o644)
		defer os.Remove(cfgPath)

		proc, err := ctx.StartManaged(ManagedProcSpec{
			Argv:    append(append([]string{}, ctx.BaseCmd...), "--listen", "127.0.0.1:0", "--config", cfgPath),
			WorkDir: ctx.WorkDir,
			Env:     ctx.Env,
		})
		if err != nil {
			return CustomRunResult{Passed: false, Message: err.Error()}
		}
		addr, err := s6WaitReady(proc, 5*time.Second)
		if err != nil {
			out := s6StopGracefully(proc, 2*time.Second)
			return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: err.Error()}
		}

		c, err := s6DialContext(ctx, "tcp", addr, 3*time.Second)
		if err != nil {
			out := s6StopGracefully(proc, 2*time.Second)
			return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: err.Error()}
		}
		defer c.Close()
		_ = c.SetDeadline(time.Now().Add(s6CtxRemaining(ctx, 25*time.Second)))
		_, _ = io.WriteString(c, "GET /big HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n")
		resp, err := http.ReadResponse(bufio.NewReaderSize(c, 32*1024), &http.Request{Method: "GET"})
		if err != nil {
			out := s6StopGracefully(proc, 2*time.Second)
			return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: err.Error()}
		}
		gotH := sha256.New()
		buf := make([]byte, 128*1024)
		var readTotal int64
		for {
			n, rerr := resp.Body.Read(buf)
			if n > 0 {
				_, _ = gotH.Write(buf[:n])
				readTotal += int64(n)
				// Throttle consumer slightly every 512 KB to exercise TCP backpressure without exceeding 25s
				if (readTotal%(512*1024)) < int64(n) {
					time.Sleep(5 * time.Millisecond)
				}
			}
			if rerr == io.EOF {
				break
			}
			if rerr != nil {
				_ = resp.Body.Close()
				out := s6StopGracefully(proc, 2*time.Second)
				return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: rerr.Error()}
			}
		}
		_ = resp.Body.Close()
		out := s6StopGracefully(proc, 4*time.Second)
		gotSum := hex.EncodeToString(gotH.Sum(nil))
		if readTotal != int64(totalBytes) || gotSum != wantSum || out.ExitCode != 0 {
			return CustomRunResult{Passed: false, Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("stream mismatch bytes=%d/%d sum=%s/%s exit=%d", readTotal, totalBytes, gotSum, wantSum, out.ExitCode)}
		}
		return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("proxied %d bytes under backpressure with exact SHA-256", totalBytes)}
	}
}
