package wsx

import (
	"bufio"
	"crypto/sha1"
	"encoding/binary"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

func makeClientWSFrame(fin bool, opcode byte, masked bool, payload []byte) []byte {
	var out []byte
	b0 := opcode & 0x0F
	if fin {
		b0 |= 0x80
	}
	out = append(out, b0)
	b1 := byte(len(payload))
	if len(payload) >= 126 {
		b1 = 126
	}
	if masked {
		b1 |= 0x80
	}
	out = append(out, b1)
	if len(payload) >= 126 {
		var ext [2]byte
		binary.BigEndian.PutUint16(ext[:], uint16(len(payload)))
		out = append(out, ext[:]...)
	}
	mask := [4]byte{0x12, 0x34, 0x56, 0x78}
	if masked {
		out = append(out, mask[:]...)
	}
	for i, b := range payload {
		if masked {
			out = append(out, b^mask[i&3])
		} else {
			out = append(out, b)
		}
	}
	return out
}

func readServerWSFrame(r io.Reader) (fin bool, opcode byte, payload []byte, err error) {
	var hdr [2]byte
	if _, err = io.ReadFull(r, hdr[:]); err != nil {
		return
	}
	fin = (hdr[0] & 0x80) != 0
	opcode = hdr[0] & 0x0F
	plen := int(hdr[1] & 0x7F)
	if plen == 126 {
		var ext [2]byte
		if _, err = io.ReadFull(r, ext[:]); err != nil {
			return
		}
		plen = int(binary.BigEndian.Uint16(ext[:]))
	}
	payload = make([]byte, plen)
	if plen > 0 {
		_, err = io.ReadFull(r, payload)
	}
	return
}

func TestSHA1AndWebSocketInterleavedSplitUTF8(t *testing.T) {
	// RFC 6455 §1.3 test vector
	if got := ComputeAccept("dGhlIHNhbXBsZSBub25jZQ=="); got != "s3pPLMBiTxaQ9kYGzzhZRbK+xOo=" {
		t.Fatalf("ComputeAccept = %q, want s3pPLMBiTxaQ9kYGzzhZRbK+xOo=", got)
	}
	for _, sample := range []string{"", "abc", strings.Repeat("x", 1025)} {
		got := SHA1Sum([]byte(sample))
		want := sha1.Sum([]byte(sample))
		if got != want {
			t.Fatalf("SHA1Sum(%d bytes) mismatch", len(sample))
		}
	}

	srv := NewServer(DefaultMaxFrameBytes, DefaultMaxMsgBytes)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Shutdown(time.Second)

	c, err := net.DialTimeout("tcp", ln.Addr().String(), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	req := "GET /echo HTTP/1.1\r\nHost: localhost\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n\r\n"
	_, _ = c.Write([]byte(req))
	br := bufio.NewReader(c)
	for {
		line, rerr := br.ReadString('\n')
		if rerr != nil {
			t.Fatal(rerr)
		}
		if line == "\r\n" {
			break
		}
	}

	// Send 4-byte emoji split across 4 fragments with Ping interleaved!
	emoji := []byte("🚀")
	_, _ = c.Write(makeClientWSFrame(false, OpText, true, emoji[0:1]))
	_, _ = c.Write(makeClientWSFrame(false, OpCont, true, emoji[1:2]))
	_, _ = c.Write(makeClientWSFrame(true, OpPing, true, []byte("hi")))
	_, op, p, err := readServerWSFrame(br)
	if err != nil || op != OpPong || string(p) != "hi" {
		t.Fatalf("expected interleaved Pong(hi), got op=%d p=%q err=%v", op, p, err)
	}
	_, _ = c.Write(makeClientWSFrame(false, OpCont, true, emoji[2:3]))
	_, _ = c.Write(makeClientWSFrame(true, OpCont, true, emoji[3:4]))
	_, op, p, err = readServerWSFrame(br)
	if err != nil || op != OpText || string(p) != "🚀" {
		t.Fatalf("expected echoed emoji, got op=%d p=%q err=%v", op, p, err)
	}

	// Test immediate 1007 on invalid UTF-8 fragment before FIN
	c2, err := net.DialTimeout("tcp", ln.Addr().String(), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	_, _ = c2.Write([]byte(req))
	br2 := bufio.NewReader(c2)
	for {
		line, _ := br2.ReadString('\n')
		if line == "\r\n" {
			break
		}
	}
	_, _ = c2.Write(makeClientWSFrame(false, OpText, true, []byte{0xFF}))
	_, op, p, err = readServerWSFrame(br2)
	if err != nil || op != OpClose || len(p) < 2 || binary.BigEndian.Uint16(p[:2]) != 1007 {
		t.Fatalf("expected immediate Close(1007), got op=%d p=%v err=%v", op, p, err)
	}
}
