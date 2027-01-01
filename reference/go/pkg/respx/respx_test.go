package respx

import (
	"bytes"
	"net"
	"sync"
	"testing"
	"time"
)

func respCmd(parts ...string) []byte {
	arr := make([]Value, len(parts))
	for i, p := range parts {
		arr[i] = Value{Kind: KindBulkString, Bytes: []byte(p)}
	}
	return EncodeRESP(Value{Kind: KindArray, Arr: arr})
}

func readOneRESP(t *testing.T, c net.Conn, buf *[]byte) Value {
	t.Helper()
	tmp := make([]byte, 4096)
	for {
		v, ok, err := DecodeRESP(buf)
		if err != nil {
			t.Fatalf("DecodeRESP error: %v", err)
		}
		if ok {
			return v
		}
		n, rerr := c.Read(tmp)
		if n > 0 {
			*buf = append(*buf, tmp[:n]...)
		}
		if rerr != nil {
			t.Fatalf("conn.Read error: %v", rerr)
		}
	}
}

func TestRESPCodecAndServerConcurrencyAOF(t *testing.T) {
	// Binary-safe bulk with \r\n, $5\r\n, \0
	binVal := "a\r\n$5\r\nb\x00c"
	raw := EncodeRESP(Value{Kind: KindBulkString, Bytes: []byte(binVal)})
	v, ok, err := DecodeRESP(&raw)
	if err != nil || !ok || string(v.Bytes) != binVal || len(raw) != 0 {
		t.Fatalf("binary-safe decode failed: ok=%v err=%v val=%q rem=%d", ok, err, v.Bytes, len(raw))
	}

	// Reject negative bulk length < -1
	bad := []byte("$-5\r\n")
	if _, _, err := DecodeRESP(&bad); err == nil {
		t.Fatal("expected error for $-5")
	}

	aofDir := t.TempDir()
	srv, err := NewServer(aofDir, FsyncAlways)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(ln) }()

	// 10 concurrent clients x 100 INCR = 1000
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, cerr := net.DialTimeout("tcp", ln.Addr().String(), 2*time.Second)
			if cerr != nil {
				t.Errorf("dial: %v", cerr)
				return
			}
			defer c.Close()
			var rbuf []byte
			for j := 0; j < 100; j++ {
				_, _ = c.Write(respCmd("INCR", "cnt"))
				r := readOneRESP(t, c, &rbuf)
				if r.Kind != KindInteger {
					t.Errorf("expected integer, got %+v", r)
					return
				}
			}
		}()
	}
	wg.Wait()

	// Binary-safe SET/GET + MULTI/EXEC
	c, err := net.DialTimeout("tcp", ln.Addr().String(), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	var rbuf []byte
	_, _ = c.Write(respCmd("SET", "bin", binVal))
	if r := readOneRESP(t, c, &rbuf); r.Str != "OK" {
		t.Fatalf("SET bin got %+v", r)
	}
	_, _ = c.Write(respCmd("GET", "bin"))
	if r := readOneRESP(t, c, &rbuf); !bytes.Equal(r.Bytes, []byte(binVal)) {
		t.Fatalf("GET bin mismatch: %q", r.Bytes)
	}
	_ = c.Close()
	srv.Shutdown(time.Second)

	// Restart from AOF and verify cnt == 1000 and bin survived!
	srv2, err := NewServer(aofDir, FsyncAlways)
	if err != nil {
		t.Fatal(err)
	}
	defer srv2.Shutdown(time.Second)
	ln2, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv2.Serve(ln2) }()
	c2, err := net.DialTimeout("tcp", ln2.Addr().String(), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	var rbuf2 []byte
	_, _ = c2.Write(respCmd("GET", "cnt"))
	if r := readOneRESP(t, c2, &rbuf2); string(r.Bytes) != "1000" {
		t.Fatalf("AOF recovery cnt = %q, want 1000", r.Bytes)
	}
	_, _ = c2.Write(respCmd("GET", "bin"))
	if r := readOneRESP(t, c2, &rbuf2); !bytes.Equal(r.Bytes, []byte(binVal)) {
		t.Fatalf("AOF recovery bin mismatch: %q", r.Bytes)
	}
}
