package http1x

import (
	"bytes"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

// Probe 5a: 1-byte drip chunked POST request + trailers + 6 smuggling vectors.
func TestChallengerOneByteDripChunkedAndSmugglingVectors(t *testing.T) {
	dir := t.TempDir()
	h, err := NewDefaultHandler(dir)
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(h, ServerConfig{
		MaxHeaderBytes: 4096,
		ReadTimeout:    2 * time.Second,
	})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Shutdown(500 * time.Millisecond)
	go func() { _ = srv.Serve(ln) }()

	// 1. 1-byte drip chunked POST /echo with trailer
	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	rawReq := "POST /echo HTTP/1.1\r\nHost: localhost\r\nTransfer-Encoding: chunked\r\nTrailer: X-Checksum\r\nConnection: close\r\n\r\n" +
		"5\r\nhello\r\n6\r\n world\r\n0\r\nX-Checksum: abc\r\n\r\n"
	for i := 0; i < len(rawReq); i++ {
		if _, werr := conn.Write([]byte{rawReq[i]}); werr != nil {
			t.Fatalf("drip write failed at %d: %v", i, werr)
		}
	}
	respBytes, err := io.ReadAll(conn)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(respBytes), "HTTP/1.1 200 OK\r\n") || !strings.HasSuffix(string(respBytes), "hello world") {
		t.Fatalf("1-byte drip chunked response mismatch: %q", string(respBytes))
	}

	// 2. Smuggling and protocol violation vectors (all must yield 400 and close connection)
	vectors := []struct {
		name string
		raw  string
	}{
		{"cl_and_te", "POST /echo HTTP/1.1\r\nHost: a\r\nContent-Length: 5\r\nTransfer-Encoding: chunked\r\n\r\n0\r\n\r\n"},
		{"te_and_cl", "POST /echo HTTP/1.1\r\nHost: a\r\nTransfer-Encoding: chunked\r\nContent-Length: 0\r\n\r\n0\r\n\r\n"},
		{"conflicting_cl", "POST /echo HTTP/1.1\r\nHost: a\r\nContent-Length: 5\r\nContent-Length: 10\r\n\r\nhello"},
		{"negative_cl", "POST /echo HTTP/1.1\r\nHost: a\r\nContent-Length: -1\r\n\r\n"},
		{"space_before_colon", "GET /health HTTP/1.1\r\nHost: a\r\nContent-Length : 0\r\n\r\n"},
		{"missing_host_http11", "GET /health HTTP/1.1\r\n\r\n"},
		{"duplicate_host_http11", "GET /health HTTP/1.1\r\nHost: a\r\nHost: b\r\n\r\n"},
		{"obs_fold", "GET /health HTTP/1.1\r\nHost: a\r\nX-Fold: val\r\n continued\r\n\r\n"},
		{"unsupported_te_gzip", "POST /echo HTTP/1.1\r\nHost: a\r\nTransfer-Encoding: gzip\r\n\r\n"},
		{"oversized_headers", "GET /health HTTP/1.1\r\nHost: a\r\nX-Pad: " + strings.Repeat("A", 5000) + "\r\n\r\n"},
	}

	for _, vec := range vectors {
		t.Run(vec.name, func(t *testing.T) {
			c, err := net.DialTimeout("tcp", ln.Addr().String(), 2*time.Second)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			_ = c.SetDeadline(time.Now().Add(2 * time.Second))
			_, _ = io.WriteString(c, vec.raw)
			b, _ := io.ReadAll(c)
			if !strings.HasPrefix(string(b), "HTTP/1.1 400 ") {
				t.Fatalf("%s: expected 400 Bad Request + close, got %q", vec.name, string(b))
			}
		})
	}
}

// Probe 5b: Concurrent Keep-Alive clients (race-tested) + Slowloris non-blocking fairness.
func TestChallengerConcurrentKeepAliveWithSlowloris(t *testing.T) {
	dir := t.TempDir()
	h, err := NewDefaultHandler(dir)
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(h, ServerConfig{
		MaxHeaderBytes: 8192,
		ReadTimeout:    250 * time.Millisecond,
	})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Shutdown(500 * time.Millisecond)
	go func() { _ = srv.Serve(ln) }()

	// Launch Slowloris connection sending incomplete header
	slowConn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer slowConn.Close()
	_, _ = io.WriteString(slowConn, "GET /health HTTP/1.1\r\nHost: slow")

	const clients = 16
	const reqsPerClient = 15
	var wg sync.WaitGroup
	errCh := make(chan error, clients)

	for c := 0; c < clients; c++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			conn, derr := net.DialTimeout("tcp", ln.Addr().String(), 2*time.Second)
			if derr != nil {
				errCh <- derr
				return
			}
			defer conn.Close()
			cb := NewConnBuffer(conn)
			for r := 0; r < reqsPerClient; r++ {
				payload := []byte("client=" + string(rune('A'+id)))
				if werr := WriteRequestHead(conn, "POST", "/echo", "localhost", nil, int64(len(payload)), false); werr != nil {
					errCh <- werr
					return
				}
				if _, werr := conn.Write(payload); werr != nil {
					errCh <- werr
					return
				}
				head, _, _, _, herr := cb.ReadHead(8192, 2*time.Second)
				if herr != nil {
					errCh <- herr
					return
				}
				rh, perr := ParseResponseHead(head)
				if perr != nil || rh.StatusCode != 200 || rh.ContentLength != int64(len(payload)) {
					errCh <- perr
					return
				}
				got := make([]byte, rh.ContentLength)
				if _, rerr := io.ReadFull(cb, got); rerr != nil {
					errCh <- rerr
					return
				}
				if !bytes.Equal(got, payload) {
					errCh <- io.ErrUnexpectedEOF
					return
				}
			}
		}(c)
	}
	wg.Wait()
	close(errCh)
	for e := range errCh {
		if e != nil {
			t.Fatalf("concurrent keep-alive error: %v", e)
		}
	}

	// Verify Slowloris got 408 and closed
	_ = slowConn.SetReadDeadline(time.Now().Add(2 * time.Second))
	slowResp, _ := io.ReadAll(slowConn)
	if !strings.HasPrefix(string(slowResp), "HTTP/1.1 408 ") {
		t.Fatalf("expected Slowloris 408 timeout, got %q", string(slowResp))
	}
}
