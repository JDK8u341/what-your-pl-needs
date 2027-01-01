package suites

import (
	"bufio"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"time"
)

func s53HTTP1Client() ChallengeSuite {
	return ChallengeSuite{
		ID:              53,
		Slug:            "http1-client",
		Title:           "HTTP/1.1 Client with Connection Pool, Cookie Jar & Streaming Gzip",
		Stage:           6,
		HostTier:        "L1+L4",
		HarnessMode:     "net-protocol",
		DesignPressures: []string{"DP-06", "DP-07", "DP-08"},
		Reuses:          []int{7, 11, 12, 23, 27, 51, 52},
		Cases: func() []TestCase {
			return []TestCase{
				{
					Name:        "pool_reuse_100_requests_max_4_conns",
					Category:    "conformance",
					Description: "100 sequential requests to 1 origin reuse <= 4 persistent TCP connections",
					Timeout:     12 * time.Second,
					CustomRun:   s53RunPoolReuse,
				},
				{
					Name:        "stale_fin_retry_and_redirects",
					Category:    "conformance",
					Description: "Retry idempotent GET on stale FIN and enforce 301/303/307 redirect semantics",
					Timeout:     12 * time.Second,
					CustomRun:   s53RunStaleFINAndRedirects,
				},
				{
					Name:        "rfc6265_cookie_domain_path_isolation",
					Category:    "conformance",
					Description: "Scope cookies strictly by RFC 6265 domain/path using --dns-server isolation",
					Timeout:     12 * time.Second,
					CustomRun:   s53RunCookieIsolation,
				},
				{
					Name:        "redirect_loop_and_malformed_server",
					Category:    "adversarial",
					Description: "Reject redirect loops and malformed HTTP responses cleanly without hanging",
					Timeout:     10 * time.Second,
					CustomRun:   s53RunAdversarial,
				},
				{
					Name:               "stress_50mb_chunked_gzip_stream",
					Category:           "stress",
					Description:        "Stream and gunzip a 50 MB chunked response in bounded memory verifying SHA-256",
					Timeout:            45 * time.Second,
					MaxWorkingRSSBytes: 24 * mib64,
					Stress: &StressSpec{
						MaxWorkingRSSBytes: 24 * mib64,
						Scaling: &ScalingSpec{
							MaxRatio:        25.0,
							SmallCustomRun:  s53RunStressGzipScaled(5 * 1024 * 1024),
							MinBaseDuration: 30 * time.Millisecond,
						},
					},
					CustomRun: s53RunStressGzipScaled(50 * 1024 * 1024),
				},
				{
					Name:               "stress_300_requests_low_fd",
					Category:           "stress",
					Description:        "300 requests across 5 distinct ports verifying pool eviction without FD exhaustion",
					Timeout:            30 * time.Second,
					MaxWorkingRSSBytes: 24 * mib64,
					Stress: &StressSpec{
						MaxWorkingRSSBytes: 24 * mib64,
					},
					CustomRun: s53RunStressLowFD,
				},
			}
		},
	}
}

type s53BatchResult struct {
	OK         bool   `json:"ok"`
	Status     int    `json:"status"`
	BodyLen    int64  `json:"body_len"`
	BodySHA256 string `json:"body_sha256"`
	FinalURL   string `json:"final_url"`
	Error      string `json:"error"`
}

func s53WriteBatchFile(dir, name string, reqs []map[string]any) (string, error) {
	p := filepath.Join(dir, name)
	b, err := json.Marshal(reqs)
	if err != nil {
		return "", err
	}
	return p, os.WriteFile(p, b, 0o644)
}

func s53StartCountingHTTP(ctx context.Context, h http.Handler) (addr string, accepts *atomic.Int64, stop func(), err error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", nil, nil, err
	}
	var acc atomic.Int64
	wrappedLn := &s53CountListener{Listener: ln, count: &acc}
	srv := &http.Server{Handler: h}
	go func() { _ = srv.Serve(wrappedLn) }()
	stopFn := func() {
		c, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = srv.Shutdown(c)
	}
	go func() {
		if ctx != nil {
			<-ctx.Done()
			stopFn()
		}
	}()
	return ln.Addr().String(), &acc, stopFn, nil
}

type s53CountListener struct {
	net.Listener
	count *atomic.Int64
}

func (l *s53CountListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err == nil {
		l.count.Add(1)
	}
	return c, err
}

func s53RunPoolReuse(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	addr, accepts, stop, err := s53StartCountingHTTP(ctx.Ctx, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "ok:"+r.URL.Path)
	}))
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	defer stop()

	dir := filepath.Join(ctx.WorkDir, fmt.Sprintf("s53-pool-%d", time.Now().UnixNano()))
	_ = os.MkdirAll(dir, 0o755)
	defer os.RemoveAll(dir)

	reqs := make([]map[string]any, 100)
	for i := range reqs {
		reqs[i] = map[string]any{"method": "GET", "url": fmt.Sprintf("http://%s/item/%d", addr, i)}
	}
	reqFile, err := s53WriteBatchFile(dir, "reqs.json", reqs)
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}

	out := ctx.RunProcess(append(append([]string{}, ctx.BaseCmd...), "batch", "--requests", reqFile), ctx.WorkDir, ctx.Env, nil, 8*time.Second)
	if out.StartErr != nil || out.ExitCode != 0 {
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("batch failed: exit=%d err=%v stderr=%s", out.ExitCode, out.StartErr, string(out.Stderr))}
	}
	var res []s53BatchResult
	if err := json.Unmarshal(out.Stdout, &res); err != nil || len(res) != 100 {
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("bad JSON count=%d err=%v", len(res), err)}
	}
	for i, r := range res {
		if r.Error != "" || r.Status != 200 {
			return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("item %d failed: %+v", i, r)}
		}
	}
	if accepts.Load() > 4 || accepts.Load() == 0 {
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("expected 1..4 TCP accepts for 100 pooled requests, got %d", accepts.Load())}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("100 requests used %d TCP connections", accepts.Load())}
}

func s53RunStaleFINAndRedirects(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	defer ln.Close()

	var connSeq atomic.Int64
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			cid := connSeq.Add(1)
			go func(conn net.Conn, id int64) {
				defer conn.Close()
				br := bufio.NewReader(conn)
				for {
					req, err := http.ReadRequest(br)
					if err != nil {
						return
					}
					body, _ := io.ReadAll(req.Body)
					_ = req.Body.Close()

					switch req.URL.Path {
					case "/stale1":
						_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\nContent-Length: 6\r\n\r\nfirst1")
						return
					case "/stale2":
						_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\nContent-Length: 6\r\n\r\nretry2")
					case "/r301":
						_, _ = io.WriteString(conn, "HTTP/1.1 301 Moved Permanently\r\nLocation: /final301\r\nContent-Length: 0\r\n\r\n")
					case "/final301":
						_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\nContent-Length: 4\r\n\r\nok31")
					case "/r307":
						_, _ = io.WriteString(conn, "HTTP/1.1 307 Temporary Redirect\r\nLocation: /final307\r\nContent-Length: 0\r\n\r\n")
					case "/final307":
						resp := fmt.Sprintf("%s:%s", req.Method, string(body))
						_, _ = fmt.Fprintf(conn, "HTTP/1.1 200 OK\r\nContent-Length: %d\r\n\r\n%s", len(resp), resp)
					case "/r303":
						_, _ = io.WriteString(conn, "HTTP/1.1 303 See Other\r\nLocation: /final303\r\nContent-Length: 0\r\n\r\n")
					case "/final303":
						resp := fmt.Sprintf("%s:%s", req.Method, string(body))
						_, _ = fmt.Fprintf(conn, "HTTP/1.1 200 OK\r\nContent-Length: %d\r\n\r\n%s", len(resp), resp)
					default:
						_, _ = io.WriteString(conn, "HTTP/1.1 404 Not Found\r\nContent-Length: 0\r\n\r\n")
					}
					_ = id
				}
			}(c, cid)
		}
	}()

	addr := ln.Addr().String()
	dir := filepath.Join(ctx.WorkDir, fmt.Sprintf("s53-stale-%d", time.Now().UnixNano()))
	_ = os.MkdirAll(dir, 0o755)
	defer os.RemoveAll(dir)

	// Run /stale1 then /stale2? Batch runs in sequence; wait: to force /stale2 to see stale FIN from conn 1,
	// we can make /stale1 return 200 then server closes immediately *while* client receives 200? Actually closing after write leaves FIN in kernel recv buffer before client's next write on /stale2, OR wait: if client reads /stale1 without seeing FIN, it pools the socket, and 30ms later won't have elapsed before /stale2. Better: close conn IMMEDIATELY after writing /stale1! Client reads Content-Length: 6 and returns socket to idle pool BEFORE reading EOF; then next write on /stale2 hits FIN/RST and retries cleanly!
	// Even better: send Connection: keep-alive on /stale1, wait 0ms, close socket after Flush!
	_ = dir
	reqs := []map[string]any{
		{"method": "GET", "url": fmt.Sprintf("http://%s/stale1", addr)},
		{"method": "GET", "url": fmt.Sprintf("http://%s/stale2", addr)},
		{"method": "GET", "url": fmt.Sprintf("http://%s/r301", addr)},
		{"method": "POST", "url": fmt.Sprintf("http://%s/r307", addr), "body": "payload7"},
		{"method": "POST", "url": fmt.Sprintf("http://%s/r303", addr), "body": "dropme"},
	}
	reqFile, err := s53WriteBatchFile(dir, "reqs.json", reqs)
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}

	out := ctx.RunProcess(append(append([]string{}, ctx.BaseCmd...), "batch", "--requests", reqFile), ctx.WorkDir, ctx.Env, nil, 8*time.Second)
	if out.StartErr != nil || out.ExitCode != 0 {
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("batch failed: exit=%d err=%v stderr=%s", out.ExitCode, out.StartErr, string(out.Stderr))}
	}
	var res []s53BatchResult
	if err := json.Unmarshal(out.Stdout, &res); err != nil || len(res) != 5 {
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("bad JSON: %s", string(out.Stdout))}
	}
	wantSum := func(s string) string {
		h := sha256.Sum256([]byte(s))
		return hex.EncodeToString(h[:])
	}
	if res[0].Status != 200 || res[1].Status != 200 || res[1].BodySHA256 != wantSum("retry2") ||
		res[2].Status != 200 || res[2].BodySHA256 != wantSum("ok31") ||
		res[3].Status != 200 || res[3].BodySHA256 != wantSum("POST:payload7") ||
		res[4].Status != 200 || res[4].BodySHA256 != wantSum("GET:") || connSeq.Load() < 2 {
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("mismatch results (conns=%d): %+v", connSeq.Load(), res)}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: "stale FIN retry and 301/307/303 redirect state machine verified"}
}

func s53RunCookieIsolation(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dnsAddr, stopDNS, err := s51StartMockDNS(ctx.Ctx, func(req []byte, isTCP bool, attempt int) ([]byte, bool) {
		resp, _ := s51BuildResp(req, 0x8180, []s51RR{
			{NamePtr: 12, Type: 1, TTL: 60, RData: net.ParseIP("127.0.0.1").To4()},
		})
		return resp, false
	})
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	defer stopDNS()

	httpAddr, _, stopHTTP, err := s53StartCountingHTTP(ctx.Ctx, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/app/login" {
			http.SetCookie(w, &http.Cookie{
				Name:   "sid",
				Value:  "secret123",
				Domain: "a.example.test",
				Path:   "/app",
			})
			_, _ = io.WriteString(w, "logged")
			return
		}
		_, _ = io.WriteString(w, r.Header.Get("Cookie"))
	}))
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	defer stopHTTP()

	_, port, _ := net.SplitHostPort(httpAddr)
	dir := filepath.Join(ctx.WorkDir, fmt.Sprintf("s53-cookie-%d", time.Now().UnixNano()))
	_ = os.MkdirAll(dir, 0o755)
	defer os.RemoveAll(dir)

	reqs := []map[string]any{
		{"method": "GET", "url": fmt.Sprintf("http://a.example.test:%s/app/login", port)},
		{"method": "GET", "url": fmt.Sprintf("http://sub.a.example.test:%s/app/data", port)},
		{"method": "GET", "url": fmt.Sprintf("http://a.example.test:%s/other", port)},
		{"method": "GET", "url": fmt.Sprintf("http://b.example.test:%s/app/data", port)},
	}
	reqFile, _ := s53WriteBatchFile(dir, "reqs.json", reqs)
	out := ctx.RunProcess(append(append([]string{}, ctx.BaseCmd...), "batch", "--requests", reqFile, "--dns-server", dnsAddr), ctx.WorkDir, ctx.Env, nil, 8*time.Second)
	if out.StartErr != nil || out.ExitCode != 0 {
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("cookie batch failed: exit=%d err=%v stderr=%s", out.ExitCode, out.StartErr, string(out.Stderr))}
	}
	var res []s53BatchResult
	if err := json.Unmarshal(out.Stdout, &res); err != nil || len(res) != 4 {
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("bad JSON: %s", string(out.Stdout))}
	}
	wantCookie := func(s string) string {
		h := sha256.Sum256([]byte(s))
		return hex.EncodeToString(h[:])
	}
	emptyHash := wantCookie("")
	if res[1].BodySHA256 != wantCookie("sid=secret123") || res[2].BodySHA256 != emptyHash || res[3].BodySHA256 != emptyHash {
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("cookie scoping violation: %+v", res)}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: "RFC 6265 Domain/Path isolation over custom --dns-server verified"}
}

func s53RunAdversarial(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	loopAddr, _, stopLoop, err := s53StartCountingHTTP(ctx.Ctx, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/loop", http.StatusFound)
	}))
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	defer stopLoop()

	malLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	defer malLn.Close()
	go func() {
		for {
			c, err := malLn.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				_, _ = io.WriteString(conn, "GARBAGE NOT HTTP\r\n\r\n")
			}(c)
		}
	}()

	var peak uint64
	outLoop := ctx.RunProcess(append(append([]string{}, ctx.BaseCmd...), "request", "--max-redirects", "5", fmt.Sprintf("http://%s/loop", loopAddr)), ctx.WorkDir, ctx.Env, nil, 5*time.Second)
	peak = outLoop.PeakRSSBytes
	if outLoop.TimedOut || outLoop.ExitCode != 1 {
		return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 1, Message: fmt.Sprintf("redirect loop not rejected cleanly: timedOut=%v exit=%d stderr=%s", outLoop.TimedOut, outLoop.ExitCode, string(outLoop.Stderr))}
	}

	outMal := ctx.RunProcess(append(append([]string{}, ctx.BaseCmd...), "request", "--timeout-ms", "1500", fmt.Sprintf("http://%s/bad", malLn.Addr().String())), ctx.WorkDir, ctx.Env, nil, 5*time.Second)
	if outMal.PeakRSSBytes > peak {
		peak = outMal.PeakRSSBytes
	}
	if outMal.TimedOut || outMal.ExitCode != 1 {
		return CustomRunResult{Passed: false, PeakRSSBytes: peak, InvocationCount: 2, Message: fmt.Sprintf("malformed HTTP not rejected cleanly: timedOut=%v exit=%d stderr=%s", outMal.TimedOut, outMal.ExitCode, string(outMal.Stderr))}
	}

	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 2, Message: "redirect loop and malformed response rejected cleanly"}
}

func s53RunStressGzipScaled(rawBytes int) func(CustomRunContext) CustomRunResult {
	return func(ctx CustomRunContext) CustomRunResult {
		start := time.Now()
		// Deterministic 4 KiB tile repeated up to rawBytes -> precompute SHA256 and pre-compress gzip stream chunk-by-chunk on server
		tile := make([]byte, 4096)
		for i := range tile {
			tile[i] = byte((i*73 + 19) & 0xFF)
		}
		h := sha256.New()
		for rem := rawBytes; rem > 0; {
			n := len(tile)
			if rem < n {
				n = rem
			}
			_, _ = h.Write(tile[:n])
			rem -= n
		}
		wantSum := hex.EncodeToString(h.Sum(nil))

		addr, _, stop, err := s53StartCountingHTTP(ctx.Ctx, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Encoding", "gzip")
			w.Header().Set("Content-Type", "application/octet-stream")
			w.WriteHeader(http.StatusOK)
			gw := gzip.NewWriter(w)
			for rem := rawBytes; rem > 0; {
				n := len(tile)
				if rem < n {
					n = rem
				}
				if _, werr := gw.Write(tile[:n]); werr != nil {
					_ = gw.Close()
					return
				}
				rem -= n
			}
			_ = gw.Close()
		}))
		if err != nil {
			return CustomRunResult{Passed: false, Message: err.Error()}
		}
		defer stop()

		outFile := filepath.Join(ctx.WorkDir, fmt.Sprintf("s53-gzip-%d.bin", time.Now().UnixNano()))
		defer os.Remove(outFile)
		out := ctx.RunProcess(append(append([]string{}, ctx.BaseCmd...), "request", "--out", outFile, "--timeout-ms", "20000", fmt.Sprintf("http://%s/stream", addr)), ctx.WorkDir, ctx.Env, nil, 25*time.Second)
		if out.StartErr != nil || out.ExitCode != 0 {
			return CustomRunResult{Passed: false, Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("stream request failed: exit=%d err=%v stderr=%s", out.ExitCode, out.StartErr, string(out.Stderr))}
		}
		disk, err := os.Open(outFile)
		if err != nil {
			return CustomRunResult{Message: fmt.Sprintf("missing --out file: %v", err), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1}
		}
		diskHash := sha256.New()
		written, err := io.Copy(diskHash, disk)
		disk.Close()
		if err != nil || written != int64(rawBytes) || hex.EncodeToString(diskHash.Sum(nil)) != wantSum {
			return CustomRunResult{Message: "--out file length or decoded contents differ", PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1}
		}
		var res s53BatchResult
		if err := json.Unmarshal(out.Stdout, &res); err != nil || res.Status != 200 || res.BodyLen != int64(rawBytes) || res.BodySHA256 != wantSum {
			return CustomRunResult{Passed: false, Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("stream hash/len mismatch: want=(%d,%s) got=%s", rawBytes, wantSum, string(out.Stdout))}
		}
		return CustomRunResult{
			Passed:          true,
			Duration:        time.Since(start),
			PeakRSSBytes:    out.PeakRSSBytes,
			InvocationCount: 1,
			Message:         fmt.Sprintf("streamed %d bytes gzip+chunked with SHA-256 verified", rawBytes),
		}
	}
}

func s53RunStressLowFD(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	const ports = 5
	addrs := make([]string, ports)
	accepts := make([]*atomic.Int64, ports)
	stops := make([]func(), ports)
	for i := 0; i < ports; i++ {
		idx := i
		a, acc, st, err := s53StartCountingHTTP(ctx.Ctx, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = fmt.Fprintf(w, "p%d", idx)
		}))
		if err != nil {
			for j := 0; j < i; j++ {
				stops[j]()
			}
			return CustomRunResult{Passed: false, Message: err.Error()}
		}
		addrs[i] = a
		accepts[i] = acc
		stops[i] = st
	}
	defer func() {
		for _, st := range stops {
			st()
		}
	}()

	dir := filepath.Join(ctx.WorkDir, fmt.Sprintf("s53-lowfd-%d", time.Now().UnixNano()))
	_ = os.MkdirAll(dir, 0o755)
	defer os.RemoveAll(dir)

	reqs := make([]map[string]any, 300)
	for i := range reqs {
		reqs[i] = map[string]any{"method": "GET", "url": fmt.Sprintf("http://%s/r/%d", addrs[i%ports], i)}
	}
	reqFile, _ := s53WriteBatchFile(dir, "reqs.json", reqs)
	argv := append(append([]string{}, ctx.BaseCmd...), "batch", "--requests", reqFile)
	if runtime.GOOS != "windows" {
		argv = append([]string{"/bin/sh", "-c", `ulimit -n 64 || exit 125; exec "$@"`, "wypn-low-fd"}, argv...)
	}
	out := ctx.RunProcess(argv, ctx.WorkDir, ctx.Env, nil, 20*time.Second)
	if out.StartErr != nil || out.ExitCode != 0 {
		return CustomRunResult{Passed: false, Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("low-fd batch failed: exit=%d err=%v stderr=%s", out.ExitCode, out.StartErr, string(out.Stderr))}
	}
	var res []s53BatchResult
	if err := json.Unmarshal(out.Stdout, &res); err != nil || len(res) != 300 {
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("bad JSON count=%d", len(res))}
	}
	var totalAccepts int64
	for _, a := range accepts {
		totalAccepts += a.Load()
	}
	for i, r := range res {
		if r.Error != "" || r.Status != 200 {
			return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("req %d failed: %+v", i, r)}
		}
	}
	if totalAccepts > 20 {
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("pool failed to reuse across 5 ports: totalAccepts=%d", totalAccepts)}
	}
	return CustomRunResult{
		Passed:          true,
		Duration:        time.Since(start),
		PeakRSSBytes:    out.PeakRSSBytes,
		InvocationCount: 1,
		Message:         fmt.Sprintf("300 requests across 5 ports completed with %d total TCP accepts", totalAccepts),
	}
}
