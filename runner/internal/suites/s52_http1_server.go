package suites

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

func s52HTTP1Server() ChallengeSuite {
	return ChallengeSuite{
		ID:              52,
		Slug:            "http1-server",
		Title:           "HTTP/1.1 Server with Keep-Alive, Chunked Transfer & Static Sandbox",
		Stage:           6,
		HostTier:        "L4+L5",
		HarnessMode:     "net-protocol",
		DesignPressures: []string{"DP-07", "DP-08", "DP-09"},
		Reuses:          []int{7, 12, 20, 23, 27},
		Cases: func() []TestCase {
			return []TestCase{
				{
					Name:        "smoke_health_echo_and_static",
					Category:    "smoke",
					Description: "Serve /health, persistent /echo, and /static with ETag + Range + gzip",
					Timeout:     10 * time.Second,
					CustomRun:   s52RunSmoke,
				},
				{
					Name:        "conformance_keepalive_chunked_and_pipelining",
					Category:    "conformance",
					Description: "Enforce keep-alive pipelining order, chunked request decoding, HEAD, and Connection: close",
					Timeout:     10 * time.Second,
					CustomRun:   s52RunConformance,
				},
				{
					Name:        "adversarial_smuggling_and_traversal",
					Category:    "adversarial",
					Description: "Reject CL+TE smuggling, conflicting Content-Length, missing Host, and path traversal",
					Timeout:     10 * time.Second,
					CustomRun:   s52RunSmugglingAndTraversal,
				},
				{
					Name:        "adversarial_slowloris_and_oversized_headers",
					Category:    "adversarial",
					Description: "Enforce read-timeout against slowloris without blocking healthy clients and reject oversized headers with 431",
					Timeout:     10 * time.Second,
					CustomRun:   s52RunSlowlorisAndOversized,
				},
				{
					Name:               "stress_32_concurrent_clients_requests",
					Category:           "stress",
					Description:        "32 concurrent persistent HTTP/1.1 clients exchanging static files and chunked echoes",
					Timeout:            30 * time.Second,
					MaxWorkingRSSBytes: 40 * mib64,
					Stress: &StressSpec{
						MaxWorkingRSSBytes: 40 * mib64,
						Scaling: &ScalingSpec{
							MaxRatio:        25.0,
							SmallCustomRun:  s52RunStressScaled(4, 25),
							MinBaseDuration: 30 * time.Millisecond,
						},
					},
					CustomRun: s52RunStressScaled(32, 25),
				},
			}
		},
	}
}

func s52SetupStaticDir(workDir string, extraBig bool) (root string, cleanup func(), err error) {
	base := filepath.Join(workDir, fmt.Sprintf("s52-%d", time.Now().UnixNano()))
	root = filepath.Join(base, "public")
	if err = os.MkdirAll(root, 0o755); err != nil {
		return "", nil, err
	}
	if err = os.WriteFile(filepath.Join(root, "hello.txt"), []byte("hello-http1-world-0123456789"), 0o644); err != nil {
		return "", nil, err
	}
	if err = os.WriteFile(filepath.Join(base, "secret.txt"), []byte("TOP_SECRET_OUTSIDE_ROOT"), 0o644); err != nil {
		return "", nil, err
	}
	if extraBig {
		big := bytes.Repeat([]byte("ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789\n"), 2048) // ~74 KB compressible
		if err = os.WriteFile(filepath.Join(root, "big.bin"), big, 0o644); err != nil {
			return "", nil, err
		}
	}
	return root, func() { _ = os.RemoveAll(base) }, nil
}

type s52RawResp struct {
	Status  int
	Headers map[string]string
	Body    []byte
}

func s52ReadResp(br *bufio.Reader, isHEAD bool) (s52RawResp, error) {
	line, err := br.ReadString('\n')
	if err != nil {
		return s52RawResp{}, err
	}
	line = strings.TrimRight(line, "\r\n")
	parts := strings.SplitN(line, " ", 3)
	if len(parts) < 2 {
		return s52RawResp{}, fmt.Errorf("bad status line %q", line)
	}
	code, err := strconv.Atoi(parts[1])
	if err != nil {
		return s52RawResp{}, fmt.Errorf("bad status code %q", parts[1])
	}
	hdrs := make(map[string]string)
	for {
		hline, err := br.ReadString('\n')
		if err != nil {
			return s52RawResp{}, err
		}
		hline = strings.TrimRight(hline, "\r\n")
		if hline == "" {
			break
		}
		colon := strings.IndexByte(hline, ':')
		if colon > 0 {
			k := strings.ToLower(strings.TrimSpace(hline[:colon]))
			v := strings.TrimSpace(hline[colon+1:])
			hdrs[k] = v
		}
	}
	if isHEAD || code == 204 || code == 304 || (code >= 100 && code < 200) {
		return s52RawResp{Status: code, Headers: hdrs}, nil
	}
	if strings.Contains(strings.ToLower(hdrs["transfer-encoding"]), "chunked") {
		var body bytes.Buffer
		for {
			szLine, err := br.ReadString('\n')
			if err != nil {
				return s52RawResp{}, err
			}
			szLine = strings.TrimSpace(strings.SplitN(szLine, ";", 2)[0])
			sz, err := strconv.ParseInt(szLine, 16, 64)
			if err != nil {
				return s52RawResp{}, err
			}
			if sz == 0 {
				for {
					tr, err := br.ReadString('\n')
					if err != nil {
						return s52RawResp{}, err
					}
					if strings.TrimRight(tr, "\r\n") == "" {
						break
					}
				}
				break
			}
			chunk := make([]byte, sz)
			if _, err := io.ReadFull(br, chunk); err != nil {
				return s52RawResp{}, err
			}
			body.Write(chunk)
			var crlf [2]byte
			if _, err := io.ReadFull(br, crlf[:]); err != nil {
				return s52RawResp{}, err
			}
		}
		return s52RawResp{Status: code, Headers: hdrs, Body: body.Bytes()}, nil
	}
	if clStr, ok := hdrs["content-length"]; ok {
		cl, err := strconv.Atoi(clStr)
		if err != nil {
			return s52RawResp{}, err
		}
		b := make([]byte, cl)
		if _, err := io.ReadFull(br, b); err != nil {
			return s52RawResp{}, err
		}
		return s52RawResp{Status: code, Headers: hdrs, Body: b}, nil
	}
	rest, _ := io.ReadAll(br)
	return s52RawResp{Status: code, Headers: hdrs, Body: rest}, nil
}

func s52RunSmoke(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	root, cleanup, err := s52SetupStaticDir(ctx.WorkDir, true)
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	defer cleanup()

	proc, err := ctx.StartManaged(ManagedProcSpec{
		Argv:    append(append([]string{}, ctx.BaseCmd...), "--listen", "127.0.0.1:0", "--root", root),
		WorkDir: ctx.WorkDir,
		Env:     ctx.Env,
	})
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	addr, err := s6WaitReady(proc, 5*time.Second)
	if err != nil {
		out := s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("READY failed: %v stderr=%s", err, string(out.Stderr))}
	}

	conn, err := s6DialContext(ctx, "tcp", addr, 3*time.Second)
	if err != nil {
		out := s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: err.Error()}
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	br := bufio.NewReader(conn)

	// 1. /health
	_, _ = io.WriteString(conn, "GET /health HTTP/1.1\r\nHost: localhost\r\n\r\n")
	r1, err := s52ReadResp(br, false)
	if err != nil || r1.Status != 200 {
		out := s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("/health failed: %v status=%d", err, r1.Status)}
	}
	// 2. Keep-alive POST /echo on same socket
	_, _ = io.WriteString(conn, "POST /echo HTTP/1.1\r\nHost: localhost\r\nContent-Length: 9\r\n\r\nping-pong")
	r2, err := s52ReadResp(br, false)
	if err != nil || r2.Status != 200 || string(r2.Body) != "ping-pong" {
		out := s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("/echo failed: %v body=%q", err, string(r2.Body))}
	}
	// 3. Static ETag + 304 + Range + gzip
	_, _ = io.WriteString(conn, "GET /static/hello.txt HTTP/1.1\r\nHost: localhost\r\n\r\n")
	r3, err := s52ReadResp(br, false)
	if err != nil || r3.Status != 200 || string(r3.Body) != "hello-http1-world-0123456789" || r3.Headers["etag"] == "" {
		out := s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("/static/hello.txt failed: %v %+v", err, r3)}
	}
	_, _ = io.WriteString(conn, fmt.Sprintf("GET /static/hello.txt HTTP/1.1\r\nHost: localhost\r\nIf-None-Match: %s\r\n\r\n", r3.Headers["etag"]))
	r4, err := s52ReadResp(br, false)
	if err != nil || r4.Status != 304 {
		out := s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("expected 304, got %d err=%v", r4.Status, err)}
	}
	_, _ = io.WriteString(conn, "GET /static/hello.txt HTTP/1.1\r\nHost: localhost\r\nRange: bytes=0-4\r\n\r\n")
	r5, err := s52ReadResp(br, false)
	if err != nil || r5.Status != 206 || string(r5.Body) != "hello" {
		out := s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("expected 206 'hello', got %d %q err=%v", r5.Status, string(r5.Body), err)}
	}
	_, _ = io.WriteString(conn, "GET /static/big.bin HTTP/1.1\r\nHost: localhost\r\nAccept-Encoding: gzip\r\n\r\n")
	r6, err := s52ReadResp(br, false)
	if err != nil || r6.Status != 200 || r6.Headers["content-encoding"] != "gzip" {
		out := s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("gzip static failed: %v status=%d enc=%q", err, r6.Status, r6.Headers["content-encoding"])}
	}
	gr, gerr := gzip.NewReader(bytes.NewReader(r6.Body))
	if gerr != nil {
		out := s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: gerr.Error()}
	}
	gunzipped, _ := io.ReadAll(gr)
	_ = gr.Close()
	origBig, _ := os.ReadFile(filepath.Join(root, "big.bin"))
	if !bytes.Equal(gunzipped, origBig) {
		out := s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: "gzip body mismatch"}
	}

	_ = conn.Close()
	out := s6StopGracefully(proc, 3*time.Second)
	if out.ExitCode != 0 {
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("non-zero shutdown exit=%d stderr=%s", out.ExitCode, string(out.Stderr))}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: "/health, /echo, /static ETag/Range/gzip + graceful shutdown verified"}
}

func s52RunConformance(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	root, cleanup, err := s52SetupStaticDir(ctx.WorkDir, false)
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	defer cleanup()

	proc, err := ctx.StartManaged(ManagedProcSpec{
		Argv:    append(append([]string{}, ctx.BaseCmd...), "--listen", "127.0.0.1:0", "--root", root),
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

	conn, err := s6DialContext(ctx, "tcp", addr, 3*time.Second)
	if err != nil {
		out := s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: err.Error()}
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	br := bufio.NewReader(conn)

	// Pipelined 2 GET requests in single Write
	pipelined := "GET /health HTTP/1.1\r\nHost: localhost\r\n\r\nGET /static/hello.txt HTTP/1.1\r\nHost: localhost\r\n\r\n"
	_, _ = io.WriteString(conn, pipelined)
	p1, err := s52ReadResp(br, false)
	p2, err2 := s52ReadResp(br, false)
	if err != nil || err2 != nil || p1.Status != 200 || p2.Status != 200 || string(p2.Body) != "hello-http1-world-0123456789" {
		out := s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("pipelining mismatch: %v %v", err, err2)}
	}

	// Chunked request + trailers
	chunkReq := "POST /echo HTTP/1.1\r\nHost: localhost\r\nTransfer-Encoding: chunked\r\n\r\n5\r\nhello\r\n6\r\n-chunk\r\n0\r\nX-Trailer: ignore\r\n\r\n"
	_, _ = io.WriteString(conn, chunkReq)
	cr, err := s52ReadResp(br, false)
	if err != nil || cr.Status != 200 || string(cr.Body) != "hello-chunk" {
		out := s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("chunked echo failed: %v %q", err, string(cr.Body))}
	}

	// 1-byte dripped partial-read request over keep-alive (DP-08)
	if derr := s6DripWrite(ctx.Ctx, conn, []byte("GET /health HTTP/1.1\r\nHost: localhost\r\n\r\n"), 1, 2*time.Millisecond); derr != nil {
		out := s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: derr.Error()}
	}
	dr, err := s52ReadResp(br, false)
	if err != nil || dr.Status != 200 {
		out := s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("1-byte drip failed: %v %+v", err, dr)}
	}

	// HEAD + Connection: close
	_, _ = io.WriteString(conn, "HEAD /static/hello.txt HTTP/1.1\r\nHost: localhost\r\nConnection: close\r\n\r\n")
	hr, err := s52ReadResp(br, true)
	if err != nil || hr.Status != 200 || hr.Headers["content-length"] != "28" {
		out := s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("HEAD failed: %v %+v", err, hr)}
	}
	var one [1]byte
	if _, eofErr := br.Read(one[:]); eofErr == nil {
		out := s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: "expected server close after Connection: close"}
	}

	out := s6StopGracefully(proc, 3*time.Second)
	return CustomRunResult{Passed: out.ExitCode == 0, Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: "pipelining, chunked POST+trailer, HEAD, and Connection: close verified"}
}

func s52RunSmugglingAndTraversal(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	root, cleanup, err := s52SetupStaticDir(ctx.WorkDir, false)
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	defer cleanup()

	proc, err := ctx.StartManaged(ManagedProcSpec{
		Argv:    append(append([]string{}, ctx.BaseCmd...), "--listen", "127.0.0.1:0", "--root", root),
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

	badReqs := []struct {
		name string
		raw  string
		want []int
	}{
		{"cl_plus_te", "POST /echo HTTP/1.1\r\nHost: x\r\nContent-Length: 5\r\nTransfer-Encoding: chunked\r\n\r\n0\r\n\r\n", []int{400}},
		{"conflicting_cl", "POST /echo HTTP/1.1\r\nHost: x\r\nContent-Length: 5\r\nContent-Length: 10\r\n\r\nhello", []int{400}},
		{"missing_host", "GET /health HTTP/1.1\r\nUser-Agent: test\r\n\r\n", []int{400}},
		{"dotdot_traversal", "GET /static/../secret.txt HTTP/1.1\r\nHost: x\r\n\r\n", []int{400, 403, 404}},
		{"encoded_traversal", "GET /static/%2e%2e/secret.txt HTTP/1.1\r\nHost: x\r\n\r\n", []int{400, 403, 404}},
	}
	for _, tc := range badReqs {
		c, derr := s6DialContext(ctx, "tcp", addr, 2*time.Second)
		if derr != nil {
			out := s6StopGracefully(proc, 2*time.Second)
			return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: derr.Error()}
		}
		_ = c.SetDeadline(time.Now().Add(3 * time.Second))
		_, _ = io.WriteString(c, tc.raw)
		resp, rerr := s52ReadResp(bufio.NewReader(c), false)
		_ = c.Close()
		if rerr != nil {
			out := s6StopGracefully(proc, 2*time.Second)
			return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("%s read error: %v", tc.name, rerr)}
		}
		okCode := false
		for _, w := range tc.want {
			if resp.Status == w {
				okCode = true
				break
			}
		}
		if !okCode || bytes.Contains(resp.Body, []byte("TOP_SECRET")) {
			out := s6StopGracefully(proc, 2*time.Second)
			return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("%s unexpected status=%d body=%q", tc.name, resp.Status, string(resp.Body))}
		}
	}

	out := s6StopGracefully(proc, 3*time.Second)
	return CustomRunResult{Passed: out.ExitCode == 0, Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: "all smuggling + traversal vectors rejected safely"}
}

func s52RunSlowlorisAndOversized(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	root, cleanup, err := s52SetupStaticDir(ctx.WorkDir, false)
	if err != nil {
		return CustomRunResult{Passed: false, Message: err.Error()}
	}
	defer cleanup()

	proc, err := ctx.StartManaged(ManagedProcSpec{
		Argv:    append(append([]string{}, ctx.BaseCmd...), "--listen", "127.0.0.1:0", "--root", root, "--read-timeout-ms", "400", "--max-header-bytes", "2048"),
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

	// Oversized header -> 431
	bigHdr := "GET /health HTTP/1.1\r\nHost: localhost\r\nX-Big: " + strings.Repeat("A", 3000) + "\r\n\r\n"
	c1, err := s6DialContext(ctx, "tcp", addr, 2*time.Second)
	if err != nil {
		out := s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: err.Error()}
	}
	_ = c1.SetDeadline(time.Now().Add(3 * time.Second))
	_, _ = io.WriteString(c1, bigHdr)
	r1, rerr := s52ReadResp(bufio.NewReader(c1), false)
	_ = c1.Close()
	if rerr != nil || (r1.Status != 431 && r1.Status != 400) {
		out := s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("oversized header expected 431, got %d err=%v", r1.Status, rerr)}
	}

	// Slowloris drip client must be dropped quickly without starving healthy clients
	slowConn, err := s6DialContext(ctx, "tcp", addr, 2*time.Second)
	if err != nil {
		out := s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: err.Error()}
	}
	defer slowConn.Close()
	_, _ = io.WriteString(slowConn, "GET /health HTTP/1.1\r\nHost: localhost\r\nX-Slow: ")

	// Healthy client must succeed immediately while slowloris is open
	hc, err := s6DialContext(ctx, "tcp", addr, 2*time.Second)
	if err != nil {
		out := s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: err.Error()}
	}
	_ = hc.SetDeadline(time.Now().Add(2 * time.Second))
	_, _ = io.WriteString(hc, "GET /health HTTP/1.1\r\nHost: localhost\r\n\r\n")
	hr, herr := s52ReadResp(bufio.NewReader(hc), false)
	_ = hc.Close()
	if herr != nil || hr.Status != 200 {
		out := s6StopGracefully(proc, 2*time.Second)
		return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: fmt.Sprintf("healthy client blocked during slowloris: %v %d", herr, hr.Status)}
	}

	// Slowloris connection must be terminated within read-timeout (~400ms, allow up to 1.8s)
	_ = slowConn.SetReadDeadline(time.Now().Add(1800 * time.Millisecond))
	var sink [64]byte
	for {
		_, serr := slowConn.Read(sink[:])
		if serr != nil {
			if ne, ok := serr.(net.Error); ok && ne.Timeout() {
				out := s6StopGracefully(proc, 2*time.Second)
				return CustomRunResult{Passed: false, PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: "slowloris connection was not dropped by server read-timeout"}
			}
			break
		}
	}

	out := s6StopGracefully(proc, 3*time.Second)
	return CustomRunResult{Passed: out.ExitCode == 0, Duration: time.Since(start), PeakRSSBytes: out.PeakRSSBytes, InvocationCount: 1, Message: "slowloris read-timeout + 431 oversized header verified"}
}

func s52RunStressScaled(clients, reqsPerClient int) func(CustomRunContext) CustomRunResult {
	return func(ctx CustomRunContext) CustomRunResult {
		start := time.Now()
		root, cleanup, err := s52SetupStaticDir(ctx.WorkDir, true)
		if err != nil {
			return CustomRunResult{Passed: false, Message: err.Error()}
		}
		defer cleanup()
		origBig, _ := os.ReadFile(filepath.Join(root, "big.bin"))
		wantBigSum := sha256.Sum256(origBig)

		proc, err := ctx.StartManaged(ManagedProcSpec{
			Argv:    append(append([]string{}, ctx.BaseCmd...), "--listen", "127.0.0.1:0", "--root", root),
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

		// Keep one ordinary idle client connected while the active clients exchange requests.
		idle, err := s6DialContext(ctx, "tcp", addr, 2*time.Second)
		if err != nil {
			_ = s6StopGracefully(proc, 2*time.Second)
			return CustomRunResult{Message: err.Error()}
		}
		defer idle.Close()
		var failed atomic.Int64
		var errMsgMu sync.Mutex
		var firstErr string
		setErr := func(s string) {
			failed.Add(1)
			errMsgMu.Lock()
			if firstErr == "" {
				firstErr = s
			}
			errMsgMu.Unlock()
		}

		var wg sync.WaitGroup
		wg.Add(clients)
		for cid := 0; cid < clients; cid++ {
			go func(id int) {
				defer wg.Done()
				c, derr := s6DialContext(ctx, "tcp", addr, 3*time.Second)
				if derr != nil {
					setErr(derr.Error())
					return
				}
				defer c.Close()
				_ = c.SetDeadline(time.Now().Add(s6CtxRemaining(ctx, 20*time.Second)))
				br := bufio.NewReaderSize(c, 32*1024)
				for r := 0; r < reqsPerClient; r++ {
					if ctx.Ctx != nil && ctx.Ctx.Err() != nil {
						return
					}
					switch r % 3 {
					case 0:
						_, _ = io.WriteString(c, "GET /health HTTP/1.1\r\nHost: localhost\r\n\r\n")
						resp, err := s52ReadResp(br, false)
						if err != nil || resp.Status != 200 {
							setErr(fmt.Sprintf("health err=%v status=%d", err, resp.Status))
							return
						}
					case 1:
						msg := fmt.Sprintf("client-%d-req-%d", id, r)
						chunkReq := fmt.Sprintf("POST /echo HTTP/1.1\r\nHost: localhost\r\nTransfer-Encoding: chunked\r\n\r\n%x\r\n%s\r\n0\r\n\r\n", len(msg), msg)
						_, _ = io.WriteString(c, chunkReq)
						resp, err := s52ReadResp(br, false)
						if err != nil || resp.Status != 200 || string(resp.Body) != msg {
							setErr(fmt.Sprintf("echo mismatch err=%v status=%d", err, resp.Status))
							return
						}
					default:
						_, _ = io.WriteString(c, "GET /static/big.bin HTTP/1.1\r\nHost: localhost\r\n\r\n")
						resp, err := s52ReadResp(br, false)
						if err != nil || resp.Status != 200 || sha256.Sum256(resp.Body) != wantBigSum {
							setErr(fmt.Sprintf("static mismatch err=%v status=%d len=%d", err, resp.Status, len(resp.Body)))
							return
						}
					}
				}
			}(cid)
		}
		wg.Wait()
		out := s6StopGracefully(proc, 4*time.Second)

		if failed.Load() > 0 || out.ExitCode != 0 {
			return CustomRunResult{
				Passed:          false,
				Duration:        time.Since(start),
				PeakRSSBytes:    out.PeakRSSBytes,
				InvocationCount: 1,
				Message:         fmt.Sprintf("failed=%d exit=%d firstErr=%s", failed.Load(), out.ExitCode, firstErr),
			}
		}
		return CustomRunResult{
			Passed:          true,
			Duration:        time.Since(start),
			PeakRSSBytes:    out.PeakRSSBytes,
			InvocationCount: 1,
			Message:         fmt.Sprintf("%d clients x %d reqs (%d total) passed", clients, reqsPerClient, clients*reqsPerClient),
		}
	}
}
