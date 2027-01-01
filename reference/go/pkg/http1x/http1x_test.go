package http1x

import (
	"bytes"
	"compress/gzip"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestHTTP1ParserSmugglingAndChunked(t *testing.T) {
	badHeads := [][]byte{
		[]byte("GET / HTTP/1.1\r\nHost: a\r\nContent-Length: 5\r\nTransfer-Encoding: chunked\r\n\r\n"),
		[]byte("GET / HTTP/1.1\r\nHost: a\r\nContent-Length: 5\r\nContent-Length: 6\r\n\r\n"),
		[]byte("GET / HTTP/1.1\r\nHost: a\r\nContent-Length: -1\r\n\r\n"),
		[]byte("GET / HTTP/1.1\r\n\r\n"), // missing Host
		[]byte("GET / HTTP/2.0\r\nHost: a\r\n\r\n"),
		[]byte("GET / HTTP/1.1\r\nBad Header: x\r\nHost: a\r\n\r\n"),
	}
	for i, bh := range badHeads {
		if _, err := ParseRequestHead(bh); err == nil {
			t.Fatalf("expected ParseRequestHead to reject vector %d", i)
		}
	}

	// Chunked body with trailers
	rawChunked := "5\r\nhello\r\n6\r\n world\r\n0\r\nX-Trailer: ok\r\n\r\n"
	body, trailers, err := ReadChunkedBody(strings.NewReader(rawChunked), 1024)
	if err != nil {
		t.Fatalf("ReadChunkedBody: %v", err)
	}
	if string(body) != "hello world" {
		t.Fatalf("chunked body = %q", body)
	}
	if len(trailers) != 1 || trailers[0].Name != "X-Trailer" || trailers[0].Value != "ok" {
		t.Fatalf("trailers = %+v", trailers)
	}
}

func TestHTTP1ServerPipelineStaticRangeGzip(t *testing.T) {
	dir := t.TempDir()
	content := bytes.Repeat([]byte("ABCD1234"), 1024) // 8192 bytes
	if err := os.WriteFile(filepath.Join(dir, "big.txt"), content, 0o644); err != nil {
		t.Fatal(err)
	}

	h, err := NewDefaultHandler(dir)
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(h, ServerConfig{
		MaxHeaderBytes: 16384,
		MaxBodyBytes:   1 << 20,
		ReadTimeout:    2 * time.Second,
	})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Shutdown(time.Second)

	conn, err := net.DialTimeout("tcp", ln.Addr().String(), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	// Send 2 pipelined requests coalesced in one Write
	pipeReq := "GET /health HTTP/1.1\r\nHost: localhost\r\n\r\n" +
		"GET /static/big.txt HTTP/1.1\r\nHost: localhost\r\nRange: bytes=10-19\r\nConnection: close\r\n\r\n"
	if _, err := conn.Write([]byte(pipeReq)); err != nil {
		t.Fatal(err)
	}
	rawResp, err := io.ReadAll(conn)
	if err != nil {
		t.Fatal(err)
	}
	sResp := string(rawResp)
	if !strings.Contains(sResp, `{"ok":true}`) {
		t.Fatalf("missing /health body in pipelined response: %q", sResp)
	}
	if !strings.Contains(sResp, "206 Partial Content") || !strings.Contains(sResp, "CD1234ABCD") {
		t.Fatalf("missing 206 range response: %q", sResp)
	}

	// Test gzip response
	conn2, err := net.DialTimeout("tcp", ln.Addr().String(), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn2.Close()
	_, _ = conn2.Write([]byte("GET /static/big.txt HTTP/1.1\r\nHost: localhost\r\nAccept-Encoding: gzip\r\nConnection: close\r\n\r\n"))
	cb := NewConnBuffer(conn2)
	head, _, _, _, err := cb.ReadHead(16384, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	rh, err := ParseResponseHead(head)
	if err != nil || rh.StatusCode != 200 {
		t.Fatalf("ParseResponseHead: %v rh=%+v", err, rh)
	}
	compBody := make([]byte, rh.ContentLength)
	if _, err := io.ReadFull(cb, compBody); err != nil {
		t.Fatal(err)
	}
	gr, err := gzip.NewReader(bytes.NewReader(compBody))
	if err != nil {
		t.Fatal(err)
	}
	plain, err := io.ReadAll(gr)
	_ = gr.Close()
	if err != nil || !bytes.Equal(plain, content) {
		t.Fatalf("gzip roundtrip mismatch: err=%v len=%d", err, len(plain))
	}
}
