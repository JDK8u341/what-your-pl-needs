package httpclientx

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/http1x"
)

func TestClientPoolStaleFINRedirectsAndCookies(t *testing.T) {
	var accepts atomic.Int32
	var reqNum atomic.Int32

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
			accepts.Add(1)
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
						req.Body = b
					}
					n := reqNum.Add(1)
					if req.Path == "/login" {
						_ = http1x.WriteResponseHead(conn, 200, "OK", []http1x.Header{
							{Name: "Set-Cookie", Value: "sid=abc; Path=/app"},
						}, 2, false)
						_, _ = conn.Write([]byte("ok"))
						// Simulate stale idle FIN after 2nd request? Wait: close immediately on 2nd request!
						continue
					}
					if req.Path == "/drop-first" && n == 2 {
						// Close without responding -> triggers stale-FIN retry!
						return
					}
					if req.Path == "/redir" {
						_ = http1x.WriteResponseHead(conn, 302, "Found", []http1x.Header{
							{Name: "Location", Value: "/app/dest"},
						}, 0, false)
						continue
					}
					ck, _ := req.GetHeader("Cookie")
					body := []byte(req.Method + "|" + req.Path + "|" + ck)
					_ = http1x.WriteResponseHead(conn, 200, "OK", nil, int64(len(body)), false)
					_, _ = conn.Write(body)
				}
			}(c)
		}
	}()

	c := NewClient(ClientOpts{Timeout: 2 * time.Second, MaxRedirects: 5})
	defer c.CloseIdleConnections()

	base := "http://" + ln.Addr().String()
	// 1. Set cookie on /app
	if _, err := c.DoStream(&Request{Method: "GET", URL: base + "/login"}, io.Discard); err != nil {
		t.Fatal(err)
	}
	// 2. Stale-FIN retry on /drop-first
	var buf bytes.Buffer
	meta, err := c.DoStream(&Request{Method: "GET", URL: base + "/drop-first"}, &buf)
	if err != nil || meta.StatusCode != 200 || buf.String() != "GET|/drop-first|" {
		t.Fatalf("stale-FIN retry failed: err=%v meta=%+v body=%q", err, meta, buf.String())
	}
	// 3. Redirect 302 POST->GET + cookie sent on /app/dest
	buf.Reset()
	meta, err = c.DoStream(&Request{Method: "POST", URL: base + "/redir", Body: []byte("data")}, &buf)
	if err != nil || buf.String() != "GET|/app/dest|sid=abc" {
		t.Fatalf("redirect+cookie mismatch: err=%v body=%q", err, buf.String())
	}
	// 4. Cookie NOT sent to /apple
	buf.Reset()
	meta, err = c.DoStream(&Request{Method: "GET", URL: base + "/apple"}, &buf)
	if err != nil || buf.String() != "GET|/apple|" {
		t.Fatalf("/apple leaked cookie: err=%v body=%q", err, buf.String())
	}
	wantSum := sha256.Sum256([]byte("GET|/apple|"))
	if meta.BodySHA256 != hex.EncodeToString(wantSum[:]) {
		t.Fatalf("sha mismatch: %s", meta.BodySHA256)
	}

	// 5. Calling resp.Body.Close() twice on Do() must be idempotent and never deadlock
	resp, err := c.Do(&Request{Method: "GET", URL: base + "/apple"})
	if err != nil {
		t.Fatalf("Do failed: %v", err)
	}
	_, _ = io.ReadAll(resp.Body)
	if err := resp.Body.Close(); err != nil {
		t.Fatalf("first Close failed: %v", err)
	}
	if err := resp.Body.Close(); err != nil {
		t.Fatalf("second Close failed: %v", err)
	}
}
