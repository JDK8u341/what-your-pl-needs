package httpclientx

import (
	"bytes"
	"io"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/http1x"
)

// Probe 6a: Double resp.Body.Close() on streamed body (probing deadlock on doneCh)
// + early Close() without draining full body + non-idempotent POST NOT retried on stale FIN.
func TestChallengerDoubleBodyCloseAndStaleFIN(t *testing.T) {
	var reqCount atomic.Int32
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				cb := http1x.NewConnBuffer(conn)
				for {
					head, _, _, _, herr := cb.ReadHead(16384, 2*time.Second)
					if herr != nil {
						return
					}
					req, perr := http1x.ParseRequestHead(head)
					if perr != nil {
						return
					}
					if req.ContentLength > 0 {
						b := make([]byte, req.ContentLength)
						_, _ = io.ReadFull(cb, b)
					}
					n := reqCount.Add(1)
					if req.Path == "/stale-post" && n == 2 {
						// Drop connection before responding on pooled socket
						return
					}
					body := []byte("hello streamed body")
					_ = http1x.WriteResponseHead(conn, 200, "OK", nil, int64(len(body)), false)
					_, _ = conn.Write(body)
				}
			}(c)
		}
	}()

	c := NewClient(ClientOpts{Timeout: 2 * time.Second, MaxRedirects: 5})
	defer c.CloseIdleConnections()
	base := "http://" + ln.Addr().String()

	// 1. Streamed Do() + read to EOF + double Close() MUST NOT deadlock!
	resp, err := c.Do(&Request{Method: "GET", URL: base + "/ok"})
	if err != nil {
		t.Fatalf("Do GET failed: %v", err)
	}
	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil || string(bodyBytes) != "hello streamed body" {
		t.Fatalf("unexpected body: %q err=%v", string(bodyBytes), err)
	}

	done := make(chan error, 1)
	go func() {
		if err1 := resp.Body.Close(); err1 != nil {
			done <- err1
			return
		}
		done <- resp.Body.Close()
	}()
	select {
	case cerr := <-done:
		if cerr != nil {
			t.Fatalf("second resp.Body.Close() returned error: %v", cerr)
		}
	case <-time.After(1 * time.Second):
		t.Fatalf("DEADLOCK: double resp.Body.Close() blocked on doneCh")
	}

	// 2. Non-idempotent POST on stale pooled connection MUST NOT silently retry.
	if _, err := c.DoStream(&Request{Method: "POST", URL: base + "/stale-post", Body: []byte("charge")}, io.Discard); err == nil {
		t.Fatalf("expected non-idempotent POST NOT to retry on stale FIN")
	}
}

// Probe 6b: Redirect loop detection + 307/308 method/body preservation + 301/302/303 POST->GET switch.
func TestChallengerRedirectLoopAndMethodRules(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				cb := http1x.NewConnBuffer(conn)
				for {
					head, _, _, _, herr := cb.ReadHead(16384, 2*time.Second)
					if herr != nil {
						return
					}
					req, perr := http1x.ParseRequestHead(head)
					if perr != nil {
						return
					}
					var body []byte
					if req.ContentLength > 0 {
						body = make([]byte, req.ContentLength)
						_, _ = io.ReadFull(cb, body)
					}
					switch req.Path {
					case "/loop-a":
						_ = http1x.WriteResponseHead(conn, 302, "Found", []http1x.Header{{Name: "Location", Value: "/loop-b"}}, 0, false)
					case "/loop-b":
						_ = http1x.WriteResponseHead(conn, 302, "Found", []http1x.Header{{Name: "Location", Value: "/loop-a"}}, 0, false)
					case "/redir-307":
						_ = http1x.WriteResponseHead(conn, 307, "Temporary Redirect", []http1x.Header{{Name: "Location", Value: "/echo-method"}}, 0, false)
					case "/redir-303":
						_ = http1x.WriteResponseHead(conn, 303, "See Other", []http1x.Header{{Name: "Location", Value: "/echo-method"}}, 0, false)
					case "/echo-method":
						out := append([]byte(req.Method+":"), body...)
						_ = http1x.WriteResponseHead(conn, 200, "OK", nil, int64(len(out)), false)
						_, _ = conn.Write(out)
					default:
						_ = http1x.WriteResponseHead(conn, 404, "Not Found", nil, 0, false)
					}
				}
			}(c)
		}
	}()

	c := NewClient(ClientOpts{Timeout: 2 * time.Second, MaxRedirects: 4})
	defer c.CloseIdleConnections()
	base := "http://" + ln.Addr().String()

	if _, err := c.DoStream(&Request{Method: "GET", URL: base + "/loop-a"}, io.Discard); err == nil || err.Error() != "too_many_redirects" {
		t.Fatalf("expected too_many_redirects, got %v", err)
	}

	var buf bytes.Buffer
	meta, err := c.DoStream(&Request{Method: "POST", URL: base + "/redir-307", Body: []byte("payload")}, &buf)
	if err != nil || meta.StatusCode != 200 || buf.String() != "POST:payload" {
		t.Fatalf("307 should preserve POST+body, got err=%v body=%q", err, buf.String())
	}

	buf.Reset()
	meta, err = c.DoStream(&Request{Method: "POST", URL: base + "/redir-303", Body: []byte("payload")}, &buf)
	if err != nil || meta.StatusCode != 200 || buf.String() != "GET:" {
		t.Fatalf("303 should switch POST->GET and drop body, got err=%v body=%q", err, buf.String())
	}
}
