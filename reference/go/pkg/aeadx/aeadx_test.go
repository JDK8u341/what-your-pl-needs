package aeadx

import (
	"bytes"
	"testing"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/bigintx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/binx"
)

func mustHex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := binx.HexDecode(s, true)
	if err != nil {
		t.Fatalf("bad hex %q: %v", s, err)
	}
	return b
}

func TestRFC8439AllOfficialVectors(t *testing.T) {
	// §2.3.2 ChaCha20 Block Function
	var k1 [KeySize]byte
	for i := 0; i < 32; i++ {
		k1[i] = byte(i)
	}
	var n1 [NonceSize]byte
	copy(n1[:], mustHex(t, "000000090000004a00000000"))
	blk := ChaCha20Block(k1, n1, 1)
	wantBlk := "10f1e7e4d13b5915500fdd1fa32071c4c7d1f4c733c068030422aa9ac3d46c4ed2826446079faa0914c2d705d98b02a2b5129cd1de164eb9cbd083e8a2503c4e"
	if got := binx.HexEncodeLower(blk[:]); got != wantBlk {
		t.Fatalf("RFC 8439 §2.3.2 mismatch:\ngot:  %s\nwant: %s", got, wantBlk)
	}

	// §2.4.2 Sunscreen ChaCha20 encryption
	sunscreen := []byte("Ladies and Gentlemen of the class of '99: If I could offer you only one tip for the future, sunscreen would be it.")
	var n2 [NonceSize]byte
	copy(n2[:], mustHex(t, "000000000000004a00000000"))
	ct2 := make([]byte, len(sunscreen))
	ChaCha20XOR(ct2, sunscreen, k1, n2, 1)
	want242 := "6e2e359a2568f98041ba0728dd0d6981e97e7aec1d4360c20a27afccfd9fae0bf91b65c5524733ab8f593dabcd62b3571639d624e65152ab8f530c359f0861d807ca0dbf500d6a6156a38e088a22b65e52bc514d16ccf806818ce91ab77937365af90bbf74a35be6b40b8eedf2785e42874d"
	if got := binx.HexEncodeLower(ct2); got != want242 {
		t.Fatalf("RFC 8439 §2.4.2 mismatch:\ngot:  %s\nwant: %s", got, want242)
	}

	// §2.5.2 Poly1305
	var pk [KeySize]byte
	copy(pk[:], mustHex(t, "85d6be7857556d337f4452fe42d506a80103808afb0db2fd4abff6af4149f51b"))
	tag := Poly1305MAC(pk, []byte("Cryptographic Forum Research Group"))
	if got := binx.HexEncodeLower(tag[:]); got != "a8061dc1305136c6c22b8baf0c0127a9" {
		t.Fatalf("RFC 8439 §2.5.2 mismatch: got %s", got)
	}

	// Cross-check 5x26-bit Poly1305 against bigintx mod (2^130-5)
	msg := []byte("Cross-check Poly1305 5x26-bit radix against arbitrary-precision bigintx!")
	gotFast := Poly1305MAC(pk, msg)
	rBytes := make([]byte, 16)
	copy(rBytes, pk[:16])
	rBytes[3] &= 15
	rBytes[7] &= 15
	rBytes[11] &= 15
	rBytes[15] &= 15
	rBytes[4] &= 252
	rBytes[8] &= 252
	rBytes[12] &= 252
	rBig := bigintx.FromBytesLE(rBytes)
	sBig := bigintx.FromBytesLE(pk[16:32])
	prime := Poly1305Prime()
	acc := bigintx.Zero()
	for off := 0; off < len(msg); off += 16 {
		end := off + 16
		if end > len(msg) {
			end = len(msg)
		}
		chunk := make([]byte, (end-off)+1)
		copy(chunk, msg[off:end])
		chunk[end-off] = 1
		nBig := bigintx.FromBytesLE(chunk)
		acc, _ = bigintx.Mod(bigintx.Mul(bigintx.Add(acc, nBig), rBig), prime)
	}
	wantBig := bigintx.Add(acc, sBig).ToBytesLEFixed(16)
	if !bytes.Equal(gotFast[:], wantBig) {
		t.Fatalf("Poly1305 radix vs bigintx mismatch: %x vs %x", gotFast, wantBig)
	}

	// §2.8.2 AEAD_CHACHA20_POLY1305
	var ak [KeySize]byte
	for i := 0; i < 32; i++ {
		ak[i] = byte(0x80 + i)
	}
	var an [NonceSize]byte
	copy(an[:], mustHex(t, "070000004041424344454647"))
	aad := mustHex(t, "50515253c0c1c2c3c4c5c6c7")
	sealed := Seal(ak, an, sunscreen, aad)
	wantCT := "d31a8d34648e60db7b86afbc53ef7ec2a4aded51296e08fea9e2b5a736ee62d63dbea45e8ca9671282fafb69da92728b1a71de0a9e060b2905d6a5b67ecd3b3692ddbd7f2d778b8c9803aee328091b58fab324e4fad675945585808b4831d7bc3ff4def08e4b7a9de576d26586cec64b6116"
	wantTag := "1ae10b594f09e26a7e902ecbd0600691"
	if got := binx.HexEncodeLower(sealed); got != wantCT+wantTag {
		t.Fatalf("RFC 8439 §2.8.2 mismatch:\ngot:  %s\nwant: %s", got, wantCT+wantTag)
	}
	opened, err := Open(ak, an, sealed, aad)
	if err != nil || !bytes.Equal(opened, sunscreen) {
		t.Fatalf("RFC 8439 §2.8.2 Open failed: err=%v", err)
	}

	// Fail-closed 1-bit tamper check
	tampered := append([]byte(nil), sealed...)
	tampered[0] ^= 0x01
	if pt, err := Open(ak, an, tampered, aad); err == nil || pt != nil {
		t.Fatalf("expected tamper rejection with nil plaintext")
	}

	// Live L2 CSPRNG BoxSeal / BoxOpen
	b1, err := BoxSeal("s3cr3t", sunscreen, []byte("hdr"), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	b2, err := BoxSeal("s3cr3t", sunscreen, []byte("hdr"), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(b1, b2) {
		t.Fatal("two live L2 CSPRNG BoxSeals produced identical envelopes")
	}
	pt1, err := BoxOpen("s3cr3t", b1, []byte("hdr"))
	if err != nil || !bytes.Equal(pt1, sunscreen) {
		t.Fatalf("BoxOpen failed: %v", err)
	}
	b1Bad := append([]byte(nil), b1...)
	b1Bad[5] ^= 0x80 // flip salt bit
	if pt, err := BoxOpen("s3cr3t", b1Bad, []byte("hdr")); err == nil || pt != nil {
		t.Fatal("expected salt-tamper rejection")
	}
}
