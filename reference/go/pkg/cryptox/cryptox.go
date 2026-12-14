package cryptox

import (
	"errors"
	"io"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/binx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/clispec"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
)

const (
	SHA256Size      = 32
	SHA256BlockSize = 64
	HKDFMaxLen      = 255 * SHA256Size // 8160 bytes per RFC 5869 §2.3
)

var sha256IV = [8]uint32{
	0x6a09e667, 0xbb67ae85, 0x3c6ef372, 0xa54ff53a,
	0x510e527f, 0x9b05688c, 0x1f83d9ab, 0x5be0cd19,
}

var sha256K = [64]uint32{
	0x428a2f98, 0x71374491, 0xb5c0fbcf, 0xe9b5dba5,
	0x3956c25b, 0x59f111f1, 0x923f82a4, 0xab1c5ed5,
	0xd807aa98, 0x12835b01, 0x243185be, 0x550c7dc3,
	0x72be5d74, 0x80deb1fe, 0x9bdc06a7, 0xc19bf174,
	0xe49b69c1, 0xefbe4786, 0x0fc19dc6, 0x240ca1cc,
	0x2de92c6f, 0x4a7484aa, 0x5cb0a9dc, 0x76f988da,
	0x983e5152, 0xa831c66d, 0xb00327c8, 0xbf597fc7,
	0xc6e00bf3, 0xd5a79147, 0x06ca6351, 0x14292967,
	0x27b70a85, 0x2e1b2138, 0x4d2c6dfc, 0x53380d13,
	0x650a7354, 0x766a0abb, 0x81c2c92e, 0x92722c85,
	0xa2bfe8a1, 0xa81a664b, 0xc24b8b70, 0xc76c51a3,
	0xd192e819, 0xd6990624, 0xf40e3585, 0x106aa070,
	0x19a4c116, 0x1e376c08, 0x2748774c, 0x34b0bcb5,
	0x391c0cb3, 0x4ed8aa4a, 0x5b9cca4f, 0x682e6ff3,
	0x748f82ee, 0x78a5636f, 0x84c87814, 0x8cc70208,
	0x90befffa, 0xa4506ceb, 0xbef9a3f7, 0xc67178f2,
}

func init() {
	// Keep explicit DAG reference to #12 clispec and #21 binx.
	_ = clispec.FlagSpec{}
	_ = binx.AlgHexLower
}

func rotr32(x uint32, n uint) uint32 {
	return (x >> n) | (x << (32 - n))
}

// SHA256 implements streaming NIST FIPS 180-4 SHA-256.
type SHA256 struct {
	h     [8]uint32
	buf   [SHA256BlockSize]byte
	blen  int
	total uint64
}

// NewSHA256 returns an initialized streaming SHA-256 hasher.
func NewSHA256() *SHA256 {
	s := &SHA256{}
	s.Init()
	return s
}

func (s *SHA256) Init() {
	s.h = sha256IV
	s.blen = 0
	s.total = 0
}

func (s *SHA256) compress(block []byte) {
	var w [64]uint32
	for i := 0; i < 16; i++ {
		j := i * 4
		w[i] = (uint32(block[j]) << 24) |
			(uint32(block[j+1]) << 16) |
			(uint32(block[j+2]) << 8) |
			uint32(block[j+3])
	}
	for i := 16; i < 64; i++ {
		x0 := w[i-15]
		s0 := rotr32(x0, 7) ^ rotr32(x0, 18) ^ (x0 >> 3)
		x1 := w[i-2]
		s1 := rotr32(x1, 17) ^ rotr32(x1, 19) ^ (x1 >> 10)
		w[i] = w[i-16] + s0 + w[i-7] + s1
	}

	a, b, c, d, e, f, g, hh := s.h[0], s.h[1], s.h[2], s.h[3], s.h[4], s.h[5], s.h[6], s.h[7]
	for i := 0; i < 64; i++ {
		S1 := rotr32(e, 6) ^ rotr32(e, 11) ^ rotr32(e, 25)
		ch := (e & f) ^ (^e & g)
		tmp1 := hh + S1 + ch + sha256K[i] + w[i]
		S0 := rotr32(a, 2) ^ rotr32(a, 13) ^ rotr32(a, 22)
		maj := (a & b) ^ (a & c) ^ (b & c)
		tmp2 := S0 + maj

		hh = g
		g = f
		f = e
		e = d + tmp1
		d = c
		c = b
		b = a
		a = tmp1 + tmp2
	}

	s.h[0] += a
	s.h[1] += b
	s.h[2] += c
	s.h[3] += d
	s.h[4] += e
	s.h[5] += f
	s.h[6] += g
	s.h[7] += hh
}

// Update feeds arbitrary bytes into the SHA-256 state.
func (s *SHA256) Update(p []byte) {
	s.total += uint64(len(p))
	if s.blen > 0 {
		n := copy(s.buf[s.blen:], p)
		s.blen += n
		p = p[n:]
		if s.blen == SHA256BlockSize {
			s.compress(s.buf[:])
			s.blen = 0
		}
	}
	for len(p) >= SHA256BlockSize {
		s.compress(p[:SHA256BlockSize])
		p = p[SHA256BlockSize:]
	}
	if len(p) > 0 {
		s.blen = copy(s.buf[:], p)
	}
}

// Final pads and returns the 32-byte SHA-256 digest without mutating further calls cleanly.
func (s *SHA256) Final() [SHA256Size]byte {
	cp := *s
	totalBits := cp.total * 8

	var pad [SHA256BlockSize + 8]byte
	pad[0] = 0x80
	padLen := 56 - cp.blen
	if padLen <= 0 {
		padLen += 64
	}
	// Total padding bytes including 0x80 and 8-byte bit length:
	// cp.blen + 1 + zeros = 56 (mod 64) -> 1 + zeros = padLen.
	pad[padLen] = byte(totalBits >> 56)
	pad[padLen+1] = byte(totalBits >> 48)
	pad[padLen+2] = byte(totalBits >> 40)
	pad[padLen+3] = byte(totalBits >> 32)
	pad[padLen+4] = byte(totalBits >> 24)
	pad[padLen+5] = byte(totalBits >> 16)
	pad[padLen+6] = byte(totalBits >> 8)
	pad[padLen+7] = byte(totalBits)
	cp.Update(pad[:padLen+8])

	var out [SHA256Size]byte
	for i := 0; i < 8; i++ {
		v := cp.h[i]
		out[4*i] = byte(v >> 24)
		out[4*i+1] = byte(v >> 16)
		out[4*i+2] = byte(v >> 8)
		out[4*i+3] = byte(v)
	}
	return out
}

// SHA256Sum computes one-shot FIPS 180-4 SHA-256 digest of data.
func SHA256Sum(data []byte) [SHA256Size]byte {
	s := NewSHA256()
	s.Update(data)
	return s.Final()
}

// SHA256Stream streams all bytes from br into SHA-256 in bounded 32 KiB chunks.
func SHA256Stream(br *coreio.BufReader) ([SHA256Size]byte, error) {
	s := NewSHA256()
	buf := make([]byte, 32*1024)
	for {
		n, err := br.ReadChunk(buf)
		if n > 0 {
			s.Update(buf[:n])
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return [SHA256Size]byte{}, err
		}
	}
	return s.Final(), nil
}

func hmacKeyPads(key []byte) (ipad, opad [SHA256BlockSize]byte) {
	var k [SHA256BlockSize]byte
	if len(key) > SHA256BlockSize {
		sum := SHA256Sum(key)
		copy(k[:], sum[:])
	} else {
		copy(k[:], key)
	}
	for i := 0; i < SHA256BlockSize; i++ {
		ipad[i] = k[i] ^ 0x36
		opad[i] = k[i] ^ 0x5C
	}
	return ipad, opad
}

// HMACSHA256 computes RFC 2104 / RFC 4231 HMAC-SHA256 over msg with key.
func HMACSHA256(key, msg []byte) [SHA256Size]byte {
	ipad, opad := hmacKeyPads(key)
	inner := NewSHA256()
	inner.Update(ipad[:])
	inner.Update(msg)
	inSum := inner.Final()

	outer := NewSHA256()
	outer.Update(opad[:])
	outer.Update(inSum[:])
	return outer.Final()
}

// HMACSHA256Stream computes streaming RFC 2104 / RFC 4231 HMAC-SHA256 from br.
func HMACSHA256Stream(key []byte, br *coreio.BufReader) ([SHA256Size]byte, error) {
	ipad, opad := hmacKeyPads(key)
	inner := NewSHA256()
	inner.Update(ipad[:])
	buf := make([]byte, 32*1024)
	for {
		n, err := br.ReadChunk(buf)
		if n > 0 {
			inner.Update(buf[:n])
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return [SHA256Size]byte{}, err
		}
	}
	inSum := inner.Final()

	outer := NewSHA256()
	outer.Update(opad[:])
	outer.Update(inSum[:])
	return outer.Final(), nil
}

// HKDFExtract implements RFC 5869 §2.2 HKDF-Extract(salt, IKM) with SHA-256.
// When salt is empty, a 32-byte zero salt is used per RFC 5869 §2.2.
func HKDFExtract(salt, ikm []byte) [SHA256Size]byte {
	if len(salt) == 0 {
		var zeros [SHA256Size]byte
		return HMACSHA256(zeros[:], ikm)
	}
	return HMACSHA256(salt, ikm)
}

// HKDFExpand implements RFC 5869 §2.3 HKDF-Expand(PRK, info, L) with SHA-256.
func HKDFExpand(prk, info []byte, length int) ([]byte, error) {
	if length < 1 || length > HKDFMaxLen {
		return nil, errors.New("cryptox: HKDF length must be in [1..8160]")
	}
	n := (length + SHA256Size - 1) / SHA256Size
	okm := make([]byte, 0, n*SHA256Size)
	var prev []byte
	msg := make([]byte, 0, SHA256Size+len(info)+1)

	for counter := 1; counter <= n; counter++ {
		msg = msg[:0]
		msg = append(msg, prev...)
		msg = append(msg, info...)
		msg = append(msg, byte(counter))
		t := HMACSHA256(prk, msg)
		okm = append(okm, t[:]...)
		prev = okm[len(okm)-SHA256Size:]
	}
	return okm[:length], nil
}

// HKDFDerive runs RFC 5869 HKDF-Extract followed by HKDF-Expand and returns both PRK and OKM.
func HKDFDerive(salt, ikm, info []byte, length int) ([SHA256Size]byte, []byte, error) {
	prk := HKDFExtract(salt, ikm)
	okm, err := HKDFExpand(prk[:], info, length)
	if err != nil {
		return [SHA256Size]byte{}, nil, err
	}
	return prk, okm, nil
}

// ConstantTimeEqual compares two byte slices without data-dependent early exit.
func ConstantTimeEqual(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	var diff byte
	for i := 0; i < len(a); i++ {
		diff |= a[i] ^ b[i]
	}
	return diff == 0
}
