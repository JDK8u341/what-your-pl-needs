package noisex

import (
	"bytes"
	"net"
	"testing"
	"time"
)

type oneByteReader struct {
	data []byte
	pos  int
}

func (r *oneByteReader) Read(p []byte) (int, error) {
	if r.pos >= len(r.data) {
		return 0, bytes.ErrTooLarge // won't happen; return EOF
	}
	p[0] = r.data[r.pos]
	r.pos++
	return 1, nil
}

// Probe 8a: Canonical 2-byte u16_be frame length + 1-bit ciphertext/tag tamper rejection + low-order DH.
func TestChallengerFrameLengthTamperAndLowOrder(t *testing.T) {
	// 1. Canonical u16_be framing
	var wire bytes.Buffer
	msg := make([]byte, 300) // 0x012C
	for i := range msg {
		msg[i] = byte(i)
	}
	if err := WriteFrame(&wire, msg); err != nil {
		t.Fatal(err)
	}
	raw := wire.Bytes()
	if raw[0] != 0x01 || raw[1] != 0x2C || len(raw) != 302 {
		t.Fatalf("expected u16_be 0x01 0x2C + 300B, got [%02x %02x] len=%d", raw[0], raw[1], len(raw))
	}
	if err := WriteFrame(&wire, make([]byte, MaxNoiseMsgLen+1)); err == nil {
		t.Fatalf("expected oversized frame (>65535) error")
	}

	// ReadFrame across 1-byte reads via net.Pipe
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()
	go func() {
		for _, b := range raw {
			_, _ = c1.Write([]byte{b})
		}
	}()
	got, err := ReadFrame(c2)
	if err != nil || !bytes.Equal(got, msg) {
		t.Fatalf("ReadFrame fragmented mismatch: err=%v len=%d", err, len(got))
	}

	// 2. Low-order Curve25519 points (RFC 7748 §6.1) must all be rejected by X25519
	lowOrder := [][32]byte{
		{}, // 0
		{1}, // 1
		{0xe0, 0xeb, 0x7a, 0x7c, 0x3b, 0x41, 0xb8, 0xae, 0x16, 0x56, 0xe3, 0xfa, 0xf1, 0x9f, 0xc4, 0x6a, 0xda, 0x09, 0x8d, 0xeb, 0x9c, 0x32, 0xb1, 0xfd, 0x86, 0x62, 0x05, 0x16, 0x5f, 0x49, 0xb8, 0x00},
		{0xec, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0x7f},
	}
	priv, _, err := GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	for i, lo := range lowOrder {
		if _, err := X25519(priv, lo); err == nil {
			t.Fatalf("low-order point %d was NOT rejected", i)
		}
	}

	// 3. Exhaustive 1-bit tamper on every byte of transport ciphertext + 16B Poly1305 tag
	iPriv, _, _ := GenerateKeypair()
	rPriv, _, _ := GenerateKeypair()
	ihs, _ := NewNoiseXX(true, []byte("probe"), iPriv, nil)
	rhs, _ := NewNoiseXX(false, []byte("probe"), rPriv, nil)
	m1, _, _, _ := ihs.WriteMessage(nil)
	_, _, _, _ = rhs.ReadMessage(m1)
	m2, _, _, _ := rhs.WriteMessage(nil)
	_, _, _, _ = ihs.ReadMessage(m2)
	m3, iSend, _, _ := ihs.WriteMessage(nil)
	_, _, rRecv, _ := rhs.ReadMessage(m3)

	ct, err := iSend.Encrypt([]byte("secret-tunnel-payload"), []byte("ad"))
	if err != nil {
		t.Fatal(err)
	}
	for byteIdx := 0; byteIdx < len(ct); byteIdx++ {
		bad := append([]byte(nil), ct...)
		bad[byteIdx] ^= 0x01
		// Use a copy of rRecv so nonce doesn't drift on failure, and verify Decrypt fails AND does not advance nonce!
		if _, derr := rRecv.Decrypt(bad, []byte("ad")); derr == nil {
			t.Fatalf("1-bit tamper at byte %d succeeded!", byteIdx)
		}
	}
	// Original ct must still decrypt cleanly with untouched nonce=0!
	pt, err := rRecv.Decrypt(ct, []byte("ad"))
	if err != nil || string(pt) != "secret-tunnel-payload" {
		t.Fatalf("valid decrypt after failed tamper attempts failed: err=%v pt=%q", err, string(pt))
	}
}

// Probe 8b: Rekeying evolution + live TCP tunnel fail-closed tamper test.
func TestChallengerRekeyAndLiveTunnelTamper(t *testing.T) {
	iPriv, _, _ := GenerateKeypair()
	rPriv, _, _ := GenerateKeypair()
	ihs, _ := NewNoiseXX(true, nil, iPriv, nil)
	rhs, _ := NewNoiseXX(false, nil, rPriv, nil)
	m1, _, _, _ := ihs.WriteMessage(nil)
	_, _, _, _ = rhs.ReadMessage(m1)
	m2, _, _, _ := rhs.WriteMessage(nil)
	_, _, _, _ = ihs.ReadMessage(m2)
	m3, iSend, _, _ := ihs.WriteMessage(nil)
	_, _, rRecv, _ := rhs.ReadMessage(m3)

	// Rekey both sides -> decryption succeeds; desynced rekey -> fails closed.
	ct0, _ := iSend.Encrypt([]byte("before-rekey"), nil)
	pt0, err := rRecv.Decrypt(ct0, nil)
	if err != nil || string(pt0) != "before-rekey" {
		t.Fatalf("pre-rekey decrypt failed: %v", err)
	}
	iSend.Rekey()
	ct1, _ := iSend.Encrypt([]byte("after-rekey"), nil)
	if _, err := rRecv.Decrypt(ct1, nil); err == nil {
		t.Fatalf("expected failure when receiver has NOT rekeyed")
	}
	rRecv.Rekey()
	pt1, err := rRecv.Decrypt(ct1, nil)
	if err != nil || string(pt1) != "after-rekey" {
		t.Fatalf("post-rekey decrypt failed: err=%v pt=%q", err, string(pt1))
	}

	// Live handleTunnelConn tamper: flip 1 bit in transport frame over TCP -> server closes connection without echoing!
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		c, aerr := ln.Accept()
		if aerr == nil {
			handleTunnelConn(c, rPriv, true)
		}
	}()

	conn, err := net.DialTimeout("tcp", ln.Addr().String(), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))

	ihs2, _ := NewNoiseXX(true, nil, iPriv, nil)
	hm1, _, _, _ := ihs2.WriteMessage(nil)
	_ = WriteFrame(conn, hm1)
	hm2, _ := ReadFrame(conn)
	_, _, _, _ = ihs2.ReadMessage(hm2)
	hm3, cs, _, _ := ihs2.WriteMessage(nil)
	_ = WriteFrame(conn, hm3)

	tct, _ := cs.Encrypt([]byte("tamper-me"), nil)
	tct[len(tct)-1] ^= 0x80 // flip 1 bit in Poly1305 tag
	_ = WriteFrame(conn, tct)

	if _, rerr := ReadFrame(conn); rerr == nil {
		t.Fatalf("expected server to close connection fail-closed on tampered transport frame")
	}
}
