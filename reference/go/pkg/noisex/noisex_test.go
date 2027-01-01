package noisex

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

func mustHex32(t *testing.T, s string) [32]byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != 32 {
		t.Fatalf("bad hex32 %q", s)
	}
	var out [32]byte
	copy(out[:], b)
	return out
}

func TestRFC7748X25519Vectors(t *testing.T) {
	// RFC 7748 §5.2 Alice/Bob test vector
	s := mustHex32(t, "a546e36bf0527c9d3b16154b82465edd62144c0ac1fc5a18506a2244ba449ac4")
	u := mustHex32(t, "e6db6867583030db3594c1a424b15f7c726624ec26b3353b10a903a6d0ab1c4c")
	want := mustHex32(t, "c3da55379de9c6908e94ea4df28d084f32eccf03491c71f754b4075577a28552")
	got, err := X25519(s, u)
	if err != nil || got != want {
		t.Fatalf("RFC 7748 §5.2 vector 1 got=%x err=%v want=%x", got, err, want)
	}

	// RFC 7748 §5.2 iterative 1 and 1000 steps from u=9
	k := Basepoint
	curU := Basepoint
	r1 := X25519Raw(k, curU)
	if hex.EncodeToString(r1[:]) != "422c8e7a6227d7bca1350b3e2bb7279f7897b87bb6854b783c60e80311ae3079" {
		t.Fatalf("1-iter mismatch: %x", r1)
	}
	curU = k
	k = r1
	for i := 1; i < 1000; i++ {
		r := X25519Raw(k, curU)
		curU = k
		k = r
	}
	if hex.EncodeToString(k[:]) != "684cf59ba83309552800ef566f2f4d3c1c3887c49360e3875f2eb94d99532c51" {
		t.Fatalf("1000-iter mismatch: %x", k)
	}

	// Low-order all-zero point check
	var zero [32]byte
	if _, err := X25519(s, zero); err == nil {
		t.Fatal("expected error for low-order zero point")
	}
}

func TestNoiseXXHandshakeAndTamper(t *testing.T) {
	iS, _, _ := GenerateKeypair()
	rS, rPub, _ := GenerateKeypair()

	initHS, err := NewNoiseXX(true, []byte("wypn"), iS, nil)
	if err != nil {
		t.Fatal(err)
	}
	respHS, err := NewNoiseXX(false, []byte("wypn"), rS, nil)
	if err != nil {
		t.Fatal(err)
	}

	m1, _, _, err := initHS.WriteMessage([]byte("hi1"))
	if err != nil {
		t.Fatal(err)
	}
	p1, _, _, err := respHS.ReadMessage(m1)
	if err != nil || string(p1) != "hi1" {
		t.Fatalf("m1 failed: err=%v p1=%q", err, p1)
	}

	m2, _, _, err := respHS.WriteMessage([]byte("hi2"))
	if err != nil {
		t.Fatal(err)
	}
	p2, _, _, err := initHS.ReadMessage(m2)
	if err != nil || string(p2) != "hi2" || initHS.RemoteStatic() != rPub {
		t.Fatalf("m2 failed: err=%v p2=%q", err, p2)
	}

	m3, iSend, iRecv, err := initHS.WriteMessage([]byte("hi3"))
	if err != nil {
		t.Fatal(err)
	}
	p3, rSend, rRecv, err := respHS.ReadMessage(m3)
	if err != nil || string(p3) != "hi3" {
		t.Fatalf("m3 failed: err=%v p3=%q", err, p3)
	}

	ct, err := iSend.Encrypt([]byte("secret-payload"), nil)
	if err != nil {
		t.Fatal(err)
	}
	pt, err := rRecv.Decrypt(ct, nil)
	if err != nil || !bytes.Equal(pt, []byte("secret-payload")) {
		t.Fatalf("transport decrypt failed: err=%v", err)
	}
	// 1-bit tamper must fail closed
	badCT := append([]byte(nil), ct...)
	badCT[0] ^= 0x01
	if _, err := rRecv.Decrypt(badCT, nil); err == nil {
		t.Fatal("expected AEAD failure on 1-bit tamper")
	}

	// Rekey roundtrip
	rSend.Rekey()
	iRecv.Rekey()
	ct2, _ := rSend.Encrypt([]byte("after-rekey"), nil)
	pt2, err := iRecv.Decrypt(ct2, nil)
	if err != nil || string(pt2) != "after-rekey" {
		t.Fatalf("rekey decrypt failed: err=%v pt=%q", err, pt2)
	}
}

func TestDialEchoTamperedFrameRejection(t *testing.T) {
	initPrivHex := "e61ef9919cde45dd5f82166404bd08e38bceb5dfdfded0a34c8df7ed542214d1"
	respPrivHex := "4a3acbfdb163dec651dfa3194dece676d437029c62a408b4c5ea9114246e4893"
	respPriv := mustHex32(t, respPrivHex)

	srvLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer srvLn.Close()

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		c, aerr := srvLn.Accept()
		if aerr != nil {
			return
		}
		handleTunnelConn(c, respPriv, true)
	}()

	mitmLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer mitmLn.Close()

	wg.Add(1)
	go func() {
		defer wg.Done()
		c, aerr := mitmLn.Accept()
		if aerr != nil {
			return
		}
		defer c.Close()

		up, derr := net.DialTimeout("tcp", srvLn.Addr().String(), 2*time.Second)
		if derr != nil {
			return
		}
		defer up.Close()

		var proxyWG sync.WaitGroup
		proxyWG.Add(2)
		go func() {
			defer proxyWG.Done()
			_, _ = io.Copy(c, up)
		}()
		go func() {
			defer proxyWG.Done()
			frameIdx := 0
			for {
				var hdr [2]byte
				if _, rerr := io.ReadFull(c, hdr[:]); rerr != nil {
					return
				}
				n := binary.BigEndian.Uint16(hdr[:])
				body := make([]byte, n)
				if _, rerr := io.ReadFull(c, body); rerr != nil {
					return
				}
				frameIdx++
				if frameIdx == 3 && len(body) > 0 {
					body[len(body)-1] ^= 0x01 // Flip 1 bit in first transport frame
				}
				if _, werr := up.Write(append(hdr[:], body...)); werr != nil {
					return
				}
			}
		}()
		proxyWG.Wait()
	}()

	var stdout, stderr bytes.Buffer
	code := CLI([]string{
		"dial",
		"--server", mitmLn.Addr().String(),
		"--static-priv", initPrivHex,
		"--echo",
	}, strings.NewReader("tamper-me"), &stdout, &stderr)

	_ = mitmLn.Close()
	_ = srvLn.Close()
	wg.Wait()

	if code != 1 {
		t.Fatalf("expected exit code 1 on MitM tampered transport frame, got %d (stdout=%q stderr=%q)", code, stdout.String(), stderr.String())
	}
	if stdout.Len() != 0 {
		t.Fatalf("expected empty stdout on tampered frame, got %q", stdout.String())
	}
	if !strings.Contains(stderr.String(), "tunnel closed prematurely before echo completed") {
		t.Fatalf("expected premature close diagnostic on stderr, got %q", stderr.String())
	}
}
