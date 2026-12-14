package aeadx

import (
	"errors"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/bigintx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/binx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/clispec"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/cryptox"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/logx"
)

const (
	KeySize   = 32
	NonceSize = 12
	TagSize   = 16
	SaltSize  = 16
	BoxHeader = 4 + SaltSize + NonceSize // 32 bytes ("BOX1" || salt[16] || nonce[12])
)

var (
	boxMagic = [4]byte{'B', 'O', 'X', '1'}
	boxInfo  = []byte("wypn-aead-box-v1")
)

func init() {
	// Keep explicit DAG references to #12 clispec and #21 binx.
	_ = clispec.FlagSpec{}
	_ = binx.AlgHexLower
}

// Poly1305Prime returns the prime modulus 2^130 - 5 using #29 bigintx.
func Poly1305Prime() *bigintx.BigInt {
	return bigintx.Sub(bigintx.Shl(bigintx.One(), 130), bigintx.FromInt64(5))
}

func le32(b []byte) uint32 {
	return uint32(b[0]) | (uint32(b[1]) << 8) | (uint32(b[2]) << 16) | (uint32(b[3]) << 24)
}

func putLE32(b []byte, v uint32) {
	b[0] = byte(v)
	b[1] = byte(v >> 8)
	b[2] = byte(v >> 16)
	b[3] = byte(v >> 24)
}

func putLE64(b []byte, v uint64) {
	b[0] = byte(v)
	b[1] = byte(v >> 8)
	b[2] = byte(v >> 16)
	b[3] = byte(v >> 24)
	b[4] = byte(v >> 32)
	b[5] = byte(v >> 40)
	b[6] = byte(v >> 48)
	b[7] = byte(v >> 56)
}

func rotl32(v uint32, n uint) uint32 {
	return (v << n) | (v >> (32 - n))
}

func quarterRound(s *[16]uint32, a, b, c, d int) {
	s[a] += s[b]
	s[d] = rotl32(s[d]^s[a], 16)
	s[c] += s[d]
	s[b] = rotl32(s[b]^s[c], 12)
	s[a] += s[b]
	s[d] = rotl32(s[d]^s[a], 8)
	s[c] += s[d]
	s[b] = rotl32(s[b]^s[c], 7)
}

// ChaCha20Block computes a single 64-byte RFC 8439 §2.3 ChaCha20 keystream block.
func ChaCha20Block(key [KeySize]byte, nonce [NonceSize]byte, counter uint32) [64]byte {
	var initState [16]uint32
	initState[0] = 0x61707865
	initState[1] = 0x3320646e
	initState[2] = 0x79622d32
	initState[3] = 0x6b206574
	for i := 0; i < 8; i++ {
		initState[4+i] = le32(key[4*i:])
	}
	initState[12] = counter
	initState[13] = le32(nonce[0:4])
	initState[14] = le32(nonce[4:8])
	initState[15] = le32(nonce[8:12])

	w := initState
	for i := 0; i < 10; i++ {
		quarterRound(&w, 0, 4, 8, 12)
		quarterRound(&w, 1, 5, 9, 13)
		quarterRound(&w, 2, 6, 10, 14)
		quarterRound(&w, 3, 7, 11, 15)
		quarterRound(&w, 0, 5, 10, 15)
		quarterRound(&w, 1, 6, 11, 12)
		quarterRound(&w, 2, 7, 8, 13)
		quarterRound(&w, 3, 4, 9, 14)
	}

	var out [64]byte
	for i := 0; i < 16; i++ {
		putLE32(out[4*i:], w[i]+initState[i])
	}
	return out
}

// ChaCha20XOR XORs src with the RFC 8439 §2.4 ChaCha20 keystream starting at counter into dst.
func ChaCha20XOR(dst, src []byte, key [KeySize]byte, nonce [NonceSize]byte, counter uint32) {
	pos := 0
	n := len(src)
	for pos < n {
		blk := ChaCha20Block(key, nonce, counter)
		counter++
		end := pos + 64
		if end > n {
			end = n
		}
		for i := pos; i < end; i++ {
			dst[i] = src[i] ^ blk[i-pos]
		}
		pos = end
	}
}

// ---------- RFC 8439 §2.5 Poly1305 (Streaming 5×26-bit Radix mod 2^130-5) ----------

// Poly1305 implements streaming RFC 8439 §2.5 one-time authentication.
type Poly1305 struct {
	r0, r1, r2, r3, r4 uint64
	s1, s2, s3, s4     uint64
	h0, h1, h2, h3, h4 uint64
	pad                [4]uint32
	buf                [16]byte
	blen               int
}

func NewPoly1305(key [KeySize]byte) *Poly1305 {
	t0 := le32(key[0:4])
	t1 := le32(key[4:8])
	t2 := le32(key[8:12])
	t3 := le32(key[12:16])

	p := &Poly1305{
		r0: uint64(t0 & 0x03ffffff),
		r1: uint64(((t0 >> 26) | (t1 << 6)) & 0x03ffff03),
		r2: uint64(((t1 >> 20) | (t2 << 12)) & 0x03ffc0ff),
		r3: uint64(((t2 >> 14) | (t3 << 18)) & 0x03f03fff),
		r4: uint64((t3 >> 8) & 0x000fffff),
	}
	p.s1 = p.r1 * 5
	p.s2 = p.r2 * 5
	p.s3 = p.r3 * 5
	p.s4 = p.r4 * 5
	p.pad[0] = le32(key[16:20])
	p.pad[1] = le32(key[20:24])
	p.pad[2] = le32(key[24:28])
	p.pad[3] = le32(key[28:32])
	return p
}

func (p *Poly1305) processBlock(blk []byte) {
	var b [17]byte
	copy(b[:], blk)
	b[len(blk)] = 1

	h0 := p.h0 + uint64(le32(b[0:4])&0x3ffffff)
	h1 := p.h1 + uint64((le32(b[3:7])>>2)&0x3ffffff)
	h2 := p.h2 + uint64((le32(b[6:10])>>4)&0x3ffffff)
	h3 := p.h3 + uint64((le32(b[9:13])>>6)&0x3ffffff)
	h4 := p.h4 + (uint64(le32(b[12:16])>>8) | (uint64(b[16]) << 24))

	d0 := h0*p.r0 + h1*p.s4 + h2*p.s3 + h3*p.s2 + h4*p.s1
	d1 := h0*p.r1 + h1*p.r0 + h2*p.s4 + h3*p.s3 + h4*p.s2
	d2 := h0*p.r2 + h1*p.r1 + h2*p.r0 + h3*p.s4 + h4*p.s3
	d3 := h0*p.r3 + h1*p.r2 + h2*p.r1 + h3*p.r0 + h4*p.s4
	d4 := h0*p.r4 + h1*p.r3 + h2*p.r2 + h3*p.r1 + h4*p.r0

	var c uint64
	c = d0 >> 26
	h0 = d0 & 0x3ffffff
	d1 += c
	c = d1 >> 26
	h1 = d1 & 0x3ffffff
	d2 += c
	c = d2 >> 26
	h2 = d2 & 0x3ffffff
	d3 += c
	c = d3 >> 26
	h3 = d3 & 0x3ffffff
	d4 += c
	c = d4 >> 26
	h4 = d4 & 0x3ffffff
	h0 += c * 5
	c = h0 >> 26
	h0 &= 0x3ffffff
	h1 += c

	p.h0, p.h1, p.h2, p.h3, p.h4 = h0, h1, h2, h3, h4
}

func (p *Poly1305) Update(msg []byte) {
	if p.blen > 0 {
		n := copy(p.buf[p.blen:], msg)
		p.blen += n
		msg = msg[n:]
		if p.blen == 16 {
			p.processBlock(p.buf[:])
			p.blen = 0
		}
	}
	for len(msg) >= 16 {
		p.processBlock(msg[:16])
		msg = msg[16:]
	}
	if len(msg) > 0 {
		p.blen = copy(p.buf[:], msg)
	}
}

func (p *Poly1305) Final() [TagSize]byte {
	cp := *p
	if cp.blen > 0 {
		cp.processBlock(cp.buf[:cp.blen])
		cp.blen = 0
	}

	h0, h1, h2, h3, h4 := cp.h0, cp.h1, cp.h2, cp.h3, cp.h4
	var c uint64
	c = h1 >> 26
	h1 &= 0x3ffffff
	h2 += c
	c = h2 >> 26
	h2 &= 0x3ffffff
	h3 += c
	c = h3 >> 26
	h3 &= 0x3ffffff
	h4 += c
	c = h4 >> 26
	h4 &= 0x3ffffff
	h0 += c * 5
	c = h0 >> 26
	h0 &= 0x3ffffff
	h1 += c

	// Compute h + 5 - 2^130 and constant-time select.
	g0 := h0 + 5
	c = g0 >> 26
	g0 &= 0x3ffffff
	g1 := h1 + c
	c = g1 >> 26
	g1 &= 0x3ffffff
	g2 := h2 + c
	c = g2 >> 26
	g2 &= 0x3ffffff
	g3 := h3 + c
	c = g3 >> 26
	g3 &= 0x3ffffff
	g4 := h4 + c - (1 << 26)

	mask := (g4 >> 63) - 1
	g0 &= mask
	g1 &= mask
	g2 &= mask
	g3 &= mask
	g4 &= mask
	mask = ^mask
	h0 = (h0 & mask) | g0
	h1 = (h1 & mask) | g1
	h2 = (h2 & mask) | g2
	h3 = (h3 & mask) | g3
	h4 = (h4 & mask) | g4

	// Pack into 4x32-bit words and add s mod 2^128.
	f0 := ((h0 | (h1 << 26)) & 0xffffffff) + uint64(cp.pad[0])
	f1 := (((h1 >> 6) | (h2 << 20)) & 0xffffffff) + uint64(cp.pad[1]) + (f0 >> 32)
	f2 := (((h2 >> 12) | (h3 << 14)) & 0xffffffff) + uint64(cp.pad[2]) + (f1 >> 32)
	f3 := (((h3 >> 18) | (h4 << 8)) & 0xffffffff) + uint64(cp.pad[3]) + (f2 >> 32)

	var tag [TagSize]byte
	putLE32(tag[0:4], uint32(f0))
	putLE32(tag[4:8], uint32(f1))
	putLE32(tag[8:12], uint32(f2))
	putLE32(tag[12:16], uint32(f3))
	return tag
}

// Poly1305MAC computes one-shot RFC 8439 §2.5 Poly1305 MAC over msg.
func Poly1305MAC(key [KeySize]byte, msg []byte) [TagSize]byte {
	p := NewPoly1305(key)
	p.Update(msg)
	return p.Final()
}

// ---------- RFC 8439 §2.8 AEAD_CHACHA20_POLY1305 ----------

func computeAEADTag(key [KeySize]byte, nonce [NonceSize]byte, aad, ciphertext []byte) [TagSize]byte {
	blk0 := ChaCha20Block(key, nonce, 0)
	var otk [KeySize]byte
	copy(otk[:], blk0[:32])

	p := NewPoly1305(otk)
	var zeros [16]byte

	p.Update(aad)
	if pad := (16 - (len(aad) % 16)) % 16; pad > 0 {
		p.Update(zeros[:pad])
	}
	p.Update(ciphertext)
	if pad := (16 - (len(ciphertext) % 16)) % 16; pad > 0 {
		p.Update(zeros[:pad])
	}
	var lens [16]byte
	putLE64(lens[0:8], uint64(len(aad)))
	putLE64(lens[8:16], uint64(len(ciphertext)))
	p.Update(lens[:])
	return p.Final()
}

// Seal encrypts plaintext and authenticates (aad, ciphertext), returning ciphertext || tag(16B).
func Seal(key [KeySize]byte, nonce [NonceSize]byte, plaintext, aad []byte) []byte {
	out := make([]byte, len(plaintext)+TagSize)
	ChaCha20XOR(out[:len(plaintext)], plaintext, key, nonce, 1)
	tag := computeAEADTag(key, nonce, aad, out[:len(plaintext)])
	copy(out[len(plaintext):], tag[:])
	return out
}

// Open verifies the trailing 16-byte Poly1305 tag in constant time BEFORE decrypting.
// Returns (nil, err) on any tamper or truncation (strict Fail-Closed).
func Open(key [KeySize]byte, nonce [NonceSize]byte, ciphertextAndTag, aad []byte) ([]byte, error) {
	if len(ciphertextAndTag) < TagSize {
		return nil, errors.New("aeadx: ciphertext shorter than 16-byte authentication tag")
	}
	ctLen := len(ciphertextAndTag) - TagSize
	ct := ciphertextAndTag[:ctLen]
	givenTag := ciphertextAndTag[ctLen:]

	expectedTag := computeAEADTag(key, nonce, aad, ct)
	if !cryptox.ConstantTimeEqual(expectedTag[:], givenTag) {
		return nil, errors.New("aeadx: AEAD authentication failed")
	}

	plaintext := make([]byte, ctLen)
	ChaCha20XOR(plaintext, ct, key, nonce, 1)
	return plaintext, nil
}

// ---------- BOX1 Authenticated Binary Envelope ----------

func deriveBoxKey(secret string, salt []byte) ([KeySize]byte, error) {
	_, okm, err := cryptox.HKDFDerive(salt, []byte(secret), boxInfo, KeySize)
	if err != nil {
		return [KeySize]byte{}, err
	}
	var key [KeySize]byte
	copy(key[:], okm)
	return key, nil
}

func buildBoxAAD(header32, userAAD []byte) []byte {
	out := make([]byte, 0, len(header32)+len(userAAD))
	out = append(out, header32...)
	out = append(out, userAAD...)
	return out
}

// BoxSeal encrypts plaintext into a BOX1 authenticated envelope (`BOX1 || salt[16] || nonce[12] || ct || tag`).
// If salt or nonce is nil, draws fresh random bytes from L2 OS CSPRNG (#20 logx.SystemEntropy).
func BoxSeal(secret string, plaintext, userAAD, saltOpt, nonceOpt []byte) ([]byte, error) {
	var salt [SaltSize]byte
	var nonce [NonceSize]byte
	var ent logx.SystemEntropy

	if len(saltOpt) == 0 {
		if err := ent.ReadBytes(salt[:]); err != nil {
			return nil, errors.New("aeadx: OS CSPRNG salt failure: " + err.Error())
		}
	} else if len(saltOpt) != SaltSize {
		return nil, errors.New("aeadx: salt must be exactly 16 bytes")
	} else {
		copy(salt[:], saltOpt)
	}

	if len(nonceOpt) == 0 {
		if err := ent.ReadBytes(nonce[:]); err != nil {
			return nil, errors.New("aeadx: OS CSPRNG nonce failure: " + err.Error())
		}
	} else if len(nonceOpt) != NonceSize {
		return nil, errors.New("aeadx: nonce must be exactly 12 bytes")
	} else {
		copy(nonce[:], nonceOpt)
	}

	subkey, err := deriveBoxKey(secret, salt[:])
	if err != nil {
		return nil, err
	}

	var hdr [BoxHeader]byte
	copy(hdr[0:4], boxMagic[:])
	copy(hdr[4:20], salt[:])
	copy(hdr[20:32], nonce[:])

	effAAD := buildBoxAAD(hdr[:], userAAD)
	sealed := Seal(subkey, nonce, plaintext, effAAD)

	out := make([]byte, BoxHeader+len(sealed))
	copy(out[:BoxHeader], hdr[:])
	copy(out[BoxHeader:], sealed)
	return out, nil
}

// BoxOpen validates magic, derives HKDF subkey, authenticates header+AAD+ciphertext in constant time,
// and returns plaintext only on full verification (Fail-Closed).
func BoxOpen(secret string, boxBytes, userAAD []byte) ([]byte, error) {
	if len(boxBytes) < BoxHeader+TagSize {
		return nil, errors.New("aeadx: truncated BOX1 envelope")
	}
	if boxBytes[0] != 'B' || boxBytes[1] != 'O' || boxBytes[2] != 'X' || boxBytes[3] != '1' {
		return nil, errors.New("aeadx: invalid BOX1 magic bytes")
	}
	salt := boxBytes[4:20]
	var nonce [NonceSize]byte
	copy(nonce[:], boxBytes[20:32])

	subkey, err := deriveBoxKey(secret, salt)
	if err != nil {
		return nil, err
	}
	effAAD := buildBoxAAD(boxBytes[:BoxHeader], userAAD)
	return Open(subkey, nonce, boxBytes[BoxHeader:], effAAD)
}
