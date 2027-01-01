package noisex

import (
	"bytes"
	"errors"
	"io"
	"math"
	"math/bits"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/aeadx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/bigintx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/binx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/cborx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/cryptox"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/http1x"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/logx"
)

const (
	ProtocolName   = "Noise_XX_25519_ChaChaPoly_SHA256"
	MaxNoiseMsgLen = 65535
	MaxPlainChunk  = 16384
)

func init() {
	_ = bigintx.Zero()
}

// ---------- RFC 7748 X25519 over GF(2^255 - 19) using 5x51-bit Limbs ----------

const mask51 uint64 = (1 << 51) - 1

type fe [5]uint64

var (
	feZero = fe{0, 0, 0, 0, 0}
	feOne  = fe{1, 0, 0, 0, 0}
)

func feCarry(h fe) fe {
	var c uint64
	c = h[0] >> 51
	h[0] &= mask51
	h[1] += c
	c = h[1] >> 51
	h[1] &= mask51
	h[2] += c
	c = h[2] >> 51
	h[2] &= mask51
	h[3] += c
	c = h[3] >> 51
	h[3] &= mask51
	h[4] += c
	c = h[4] >> 51
	h[4] &= mask51
	h[0] += c * 19
	c = h[0] >> 51
	h[0] &= mask51
	h[1] += c
	return h
}

func feAdd(a, b fe) fe {
	return feCarry(fe{
		a[0] + b[0],
		a[1] + b[1],
		a[2] + b[2],
		a[3] + b[3],
		a[4] + b[4],
	})
}

func feSub(a, b fe) fe {
	// Add 4*p so each limb remains non-negative before carry reduction.
	const p0 = uint64(4) * ((uint64(1) << 51) - 19)
	const pi = uint64(4) * ((uint64(1) << 51) - 1)
	return feCarry(fe{
		a[0] + p0 - b[0],
		a[1] + pi - b[1],
		a[2] + pi - b[2],
		a[3] + pi - b[3],
		a[4] + pi - b[4],
	})
}

func mulAdd128(lo, hi, a, b uint64) (uint64, uint64) {
	pHi, pLo := bits.Mul64(a, b)
	nLo, c := bits.Add64(lo, pLo, 0)
	nHi, _ := bits.Add64(hi, pHi, c)
	return nLo, nHi
}

func shr128(lo, hi uint64, shift uint) uint64 {
	return (lo >> shift) | (hi << (64 - shift))
}

func feMul(a, b fe) fe {
	a0, a1, a2, a3, a4 := a[0], a[1], a[2], a[3], a[4]
	b0, b1, b2, b3, b4 := b[0], b[1], b[2], b[3], b[4]
	b1_19 := b1 * 19
	b2_19 := b2 * 19
	b3_19 := b3 * 19
	b4_19 := b4 * 19

	var t0Lo, t0Hi uint64
	t0Lo, t0Hi = mulAdd128(t0Lo, t0Hi, a0, b0)
	t0Lo, t0Hi = mulAdd128(t0Lo, t0Hi, a1, b4_19)
	t0Lo, t0Hi = mulAdd128(t0Lo, t0Hi, a2, b3_19)
	t0Lo, t0Hi = mulAdd128(t0Lo, t0Hi, a3, b2_19)
	t0Lo, t0Hi = mulAdd128(t0Lo, t0Hi, a4, b1_19)

	var t1Lo, t1Hi uint64
	t1Lo, t1Hi = mulAdd128(t1Lo, t1Hi, a0, b1)
	t1Lo, t1Hi = mulAdd128(t1Lo, t1Hi, a1, b0)
	t1Lo, t1Hi = mulAdd128(t1Lo, t1Hi, a2, b4_19)
	t1Lo, t1Hi = mulAdd128(t1Lo, t1Hi, a3, b3_19)
	t1Lo, t1Hi = mulAdd128(t1Lo, t1Hi, a4, b2_19)

	var t2Lo, t2Hi uint64
	t2Lo, t2Hi = mulAdd128(t2Lo, t2Hi, a0, b2)
	t2Lo, t2Hi = mulAdd128(t2Lo, t2Hi, a1, b1)
	t2Lo, t2Hi = mulAdd128(t2Lo, t2Hi, a2, b0)
	t2Lo, t2Hi = mulAdd128(t2Lo, t2Hi, a3, b4_19)
	t2Lo, t2Hi = mulAdd128(t2Lo, t2Hi, a4, b3_19)

	var t3Lo, t3Hi uint64
	t3Lo, t3Hi = mulAdd128(t3Lo, t3Hi, a0, b3)
	t3Lo, t3Hi = mulAdd128(t3Lo, t3Hi, a1, b2)
	t3Lo, t3Hi = mulAdd128(t3Lo, t3Hi, a2, b1)
	t3Lo, t3Hi = mulAdd128(t3Lo, t3Hi, a3, b0)
	t3Lo, t3Hi = mulAdd128(t3Lo, t3Hi, a4, b4_19)

	var t4Lo, t4Hi uint64
	t4Lo, t4Hi = mulAdd128(t4Lo, t4Hi, a0, b4)
	t4Lo, t4Hi = mulAdd128(t4Lo, t4Hi, a1, b3)
	t4Lo, t4Hi = mulAdd128(t4Lo, t4Hi, a2, b2)
	t4Lo, t4Hi = mulAdd128(t4Lo, t4Hi, a3, b1)
	t4Lo, t4Hi = mulAdd128(t4Lo, t4Hi, a4, b0)

	var c uint64
	r0 := t0Lo & mask51
	c = shr128(t0Lo, t0Hi, 51)

	t1Lo, t1Hi = mulAdd128(t1Lo, t1Hi, c, 1)
	r1 := t1Lo & mask51
	c = shr128(t1Lo, t1Hi, 51)

	t2Lo, t2Hi = mulAdd128(t2Lo, t2Hi, c, 1)
	r2 := t2Lo & mask51
	c = shr128(t2Lo, t2Hi, 51)

	t3Lo, t3Hi = mulAdd128(t3Lo, t3Hi, c, 1)
	r3 := t3Lo & mask51
	c = shr128(t3Lo, t3Hi, 51)

	t4Lo, t4Hi = mulAdd128(t4Lo, t4Hi, c, 1)
	r4 := t4Lo & mask51
	c = shr128(t4Lo, t4Hi, 51)

	r0 += c * 19
	r1 += r0 >> 51
	r0 &= mask51
	return fe{r0, r1, r2, r3, r4}
}

func feSq(a fe) fe {
	return feMul(a, a)
}

func feMul121665(a fe) fe {
	var out fe
	var c uint64
	for i := 0; i < 5; i++ {
		hi, lo := bits.Mul64(a[i], 121665)
		nLo, carry := bits.Add64(lo, c, 0)
		nHi, _ := bits.Add64(hi, 0, carry)
		out[i] = nLo & mask51
		c = shr128(nLo, nHi, 51)
	}
	out[0] += c * 19
	return feCarry(out)
}

func feCSwap(a, b *fe, swap uint64) {
	mask := uint64(0) - (swap & 1)
	for i := 0; i < 5; i++ {
		x := mask & (a[i] ^ b[i])
		a[i] ^= x
		b[i] ^= x
	}
}

func fePowPMinus2(z fe) fe {
	// Computes z^(2^255 - 21) via standard Curve25519 addition chain.
	z2 := feSq(z)
	z9 := feMul(feSq(feSq(z2)), z)
	z11 := feMul(z9, z2)
	t0 := feSq(z11)
	z2_5_0 := feMul(t0, z9) // 2^5 - 1

	t1 := feSq(z2_5_0)
	for i := 1; i < 5; i++ {
		t1 = feSq(t1)
	}
	z2_10_0 := feMul(t1, z2_5_0) // 2^10 - 1

	t2 := feSq(z2_10_0)
	for i := 1; i < 10; i++ {
		t2 = feSq(t2)
	}
	z2_20_0 := feMul(t2, z2_10_0) // 2^20 - 1

	t3 := feSq(z2_20_0)
	for i := 1; i < 20; i++ {
		t3 = feSq(t3)
	}
	t3 = feMul(t3, z2_20_0) // 2^40 - 1
	for i := 0; i < 10; i++ {
		t3 = feSq(t3)
	}
	z2_50_0 := feMul(t3, z2_10_0) // 2^50 - 1

	t4 := feSq(z2_50_0)
	for i := 1; i < 50; i++ {
		t4 = feSq(t4)
	}
	z2_100_0 := feMul(t4, z2_50_0) // 2^100 - 1

	t5 := feSq(z2_100_0)
	for i := 1; i < 100; i++ {
		t5 = feSq(t5)
	}
	t5 = feMul(t5, z2_100_0) // 2^200 - 1
	for i := 0; i < 50; i++ {
		t5 = feSq(t5)
	}
	z2_250_0 := feMul(t5, z2_50_0) // 2^250 - 1

	t6 := feSq(z2_250_0)
	for i := 1; i < 5; i++ {
		t6 = feSq(t6)
	}
	return feMul(t6, z11) // 2^255 - 21
}

func le64(b []byte) uint64 {
	return uint64(b[0]) | (uint64(b[1]) << 8) | (uint64(b[2]) << 16) | (uint64(b[3]) << 24) |
		(uint64(b[4]) << 32) | (uint64(b[5]) << 40) | (uint64(b[6]) << 48) | (uint64(b[7]) << 56)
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

func feFromBytes(b [32]byte) fe {
	b[31] &= 127 // RFC 7748 §5: clear bit 255
	t0 := le64(b[0:8])
	t1 := le64(b[8:16])
	t2 := le64(b[16:24])
	t3 := le64(b[24:32])
	return fe{
		t0 & mask51,
		((t0 >> 51) | (t1 << 13)) & mask51,
		((t1 >> 38) | (t2 << 26)) & mask51,
		((t2 >> 25) | (t3 << 39)) & mask51,
		(t3 >> 12) & mask51,
	}
}

func feToBytes(h fe) [32]byte {
	h = feCarry(h)
	h = feCarry(h)

	// Constant-time conditional subtraction of p = 2^255 - 19
	var t fe
	var c uint64
	t[0] = h[0] + 19
	c = t[0] >> 51
	t[0] &= mask51
	t[1] = h[1] + c
	c = t[1] >> 51
	t[1] &= mask51
	t[2] = h[2] + c
	c = t[2] >> 51
	t[2] &= mask51
	t[3] = h[3] + c
	c = t[3] >> 51
	t[3] &= mask51
	t[4] = h[4] + c
	q := t[4] >> 51
	t[4] &= mask51

	feCSwap(&h, &t, q)

	// Pack 5x51 bits into 4x64-bit little-endian words
	w0 := h[0] | (h[1] << 51)
	w1 := (h[1] >> 13) | (h[2] << 38)
	w2 := (h[2] >> 26) | (h[3] << 25)
	w3 := (h[3] >> 39) | (h[4] << 12)

	var out [32]byte
	putLE64(out[0:8], w0)
	putLE64(out[8:16], w1)
	putLE64(out[16:24], w2)
	putLE64(out[24:32], w3)
	return out
}

// X25519Raw computes RFC 7748 X25519(scalar, u) without rejecting the all-zero output.
func X25519Raw(scalar, u [32]byte) [32]byte {
	k := scalar
	k[0] &= 248
	k[31] &= 127
	k[31] |= 64

	x1 := feFromBytes(u)
	x2 := feOne
	z2 := feZero
	x3 := x1
	z3 := feOne
	var swap uint64

	for t := 254; t >= 0; t-- {
		kt := uint64((k[t>>3] >> uint(t&7)) & 1)
		swap ^= kt
		feCSwap(&x2, &x3, swap)
		feCSwap(&z2, &z3, swap)
		swap = kt

		A := feAdd(x2, z2)
		AA := feSq(A)
		B := feSub(x2, z2)
		BB := feSq(B)
		E := feSub(AA, BB)
		C := feAdd(x3, z3)
		D := feSub(x3, z3)
		DA := feMul(D, A)
		CB := feMul(C, B)
		x3 = feSq(feAdd(DA, CB))
		z3 = feMul(x1, feSq(feSub(DA, CB)))
		x2 = feMul(AA, BB)
		z2 = feMul(E, feAdd(AA, feMul121665(E)))
	}
	feCSwap(&x2, &x3, swap)
	feCSwap(&z2, &z3, swap)

	res := feMul(x2, fePowPMinus2(z2))
	return feToBytes(res)
}

func isAllZero32(b [32]byte) bool {
	var acc byte
	for i := 0; i < 32; i++ {
		acc |= b[i]
	}
	return acc == 0
}

// X25519 computes RFC 7748 X25519(scalar, u) and rejects all-zero low-order shared secrets.
func X25519(scalar, u [32]byte) ([32]byte, error) {
	out := X25519Raw(scalar, u)
	if isAllZero32(out) {
		return out, errors.New("noisex: low-order X25519 point produced all-zero shared secret")
	}
	return out, nil
}

// Basepoint is the standard Curve25519 u=9 basepoint.
var Basepoint = [32]byte{9}

// GenerateKeypair generates a fresh clamped X25519 private/public keypair via L2 OS CSPRNG.
func GenerateKeypair() (priv, pub [32]byte, err error) {
	var ent logx.SystemEntropy
	if err := ent.ReadBytes(priv[:]); err != nil {
		return priv, pub, err
	}
	priv[0] &= 248
	priv[31] &= 127
	priv[31] |= 64
	pub, err = X25519(priv, Basepoint)
	return priv, pub, err
}

// ---------- Noise Protocol Rev 34: Noise_XX_25519_ChaChaPoly_SHA256 ----------

// CipherState manages AEAD ChaCha20-Poly1305 encryption/decryption and 64-bit nonces.
type CipherState struct {
	k      [32]byte
	hasKey bool
	n      uint64
}

// InitializeKey sets k and resets nonce counter n to 0.
func (c *CipherState) InitializeKey(k [32]byte) {
	c.k = k
	c.hasKey = true
	c.n = 0
}

func makeNoiseNonce(n uint64) [12]byte {
	var nonce [12]byte
	putLE64(nonce[4:12], n)
	return nonce
}

// Encrypt encrypts plaintext with ad and increments the nonce.
func (c *CipherState) Encrypt(plaintext, ad []byte) ([]byte, error) {
	if !c.hasKey {
		return append([]byte(nil), plaintext...), nil
	}
	if c.n == math.MaxUint64 {
		return nil, errors.New("noisex: nonce exhausted")
	}
	nonce := makeNoiseNonce(c.n)
	ct := aeadx.Seal(c.k, nonce, plaintext, ad)
	c.n++
	return ct, nil
}

// Decrypt authenticates and decrypts ciphertext with ad and increments the nonce (Fail-Closed).
func (c *CipherState) Decrypt(ciphertext, ad []byte) ([]byte, error) {
	if !c.hasKey {
		return append([]byte(nil), ciphertext...), nil
	}
	if c.n == math.MaxUint64 {
		return nil, errors.New("noisex: nonce exhausted")
	}
	nonce := makeNoiseNonce(c.n)
	pt, err := aeadx.Open(c.k, nonce, ciphertext, ad)
	if err != nil {
		return nil, err
	}
	c.n++
	return pt, nil
}

// Rekey implements Noise Rev 34 §4.2 Rekey().
func (c *CipherState) Rekey() {
	if !c.hasKey {
		return
	}
	var zeros [32]byte
	nonce := makeNoiseNonce(math.MaxUint64)
	ct := aeadx.Seal(c.k, nonce, zeros[:], nil)
	copy(c.k[:], ct[:32])
}

type symmetricState struct {
	cs CipherState
	ck [32]byte
	h  [32]byte
}

func newSymmetricState(protoName string) *symmetricState {
	var ss symmetricState
	if len(protoName) <= 32 {
		copy(ss.h[:], protoName)
	} else {
		ss.h = cryptox.SHA256Sum([]byte(protoName))
	}
	ss.ck = ss.h
	return &ss
}

func (s *symmetricState) mixHash(data []byte) {
	h := cryptox.NewSHA256()
	h.Update(s.h[:])
	h.Update(data)
	s.h = h.Final()
}

func (s *symmetricState) mixKey(ikm []byte) error {
	_, okm, err := cryptox.HKDFDerive(s.ck[:], ikm, nil, 64)
	if err != nil {
		return err
	}
	copy(s.ck[:], okm[0:32])
	var k [32]byte
	copy(k[:], okm[32:64])
	s.cs.InitializeKey(k)
	return nil
}

func (s *symmetricState) encryptAndHash(pt []byte) ([]byte, error) {
	ct, err := s.cs.Encrypt(pt, s.h[:])
	if err != nil {
		return nil, err
	}
	s.mixHash(ct)
	return ct, nil
}

func (s *symmetricState) decryptAndHash(ct []byte) ([]byte, error) {
	pt, err := s.cs.Decrypt(ct, s.h[:])
	if err != nil {
		return nil, err
	}
	s.mixHash(ct)
	return pt, nil
}

func (s *symmetricState) split() (*CipherState, *CipherState, error) {
	_, okm, err := cryptox.HKDFDerive(s.ck[:], nil, nil, 64)
	if err != nil {
		return nil, nil, err
	}
	c1 := &CipherState{}
	c2 := &CipherState{}
	var k1, k2 [32]byte
	copy(k1[:], okm[0:32])
	copy(k2[:], okm[32:64])
	c1.InitializeKey(k1)
	c2.InitializeKey(k2)
	return c1, c2, nil
}

// HandshakeState implements the 3-message Noise_XX_25519_ChaChaPoly_SHA256 handshake.
type HandshakeState struct {
	initiator bool
	ss        *symmetricState
	sPriv     [32]byte
	sPub      [32]byte
	ePriv     [32]byte
	ePub      [32]byte
	hasE      bool
	re        [32]byte
	hasRE     bool
	rs        [32]byte
	hasRS     bool
	msgIndex  int
	done      bool
}

// NewNoiseXX initializes a Noise_XX handshake state. If ePrivOpt is nil, ephemeral keys are generated via OS CSPRNG.
func NewNoiseXX(initiator bool, prologue []byte, sPriv [32]byte, ePrivOpt *[32]byte) (*HandshakeState, error) {
	sPriv[0] &= 248
	sPriv[31] &= 127
	sPriv[31] |= 64
	sPub, err := X25519(sPriv, Basepoint)
	if err != nil {
		return nil, err
	}

	hs := &HandshakeState{
		initiator: initiator,
		ss:        newSymmetricState(ProtocolName),
		sPriv:     sPriv,
		sPub:      sPub,
	}
	hs.ss.mixHash(prologue)
	if ePrivOpt != nil {
		ep := *ePrivOpt
		ep[0] &= 248
		ep[31] &= 127
		ep[31] |= 64
		epub, err := X25519(ep, Basepoint)
		if err != nil {
			return nil, err
		}
		hs.ePriv = ep
		hs.ePub = epub
		hs.hasE = true
	}
	return hs, nil
}

// Done reports whether the 3-message handshake is complete.
func (h *HandshakeState) Done() bool { return h.done }

// HandshakeHash returns the final handshake hash h.
func (h *HandshakeState) HandshakeHash() [32]byte { return h.ss.h }

// RemoteStatic returns the authenticated static public key of the remote peer.
func (h *HandshakeState) RemoteStatic() [32]byte { return h.rs }

// WriteMessage emits the next handshake message. When complete, returns non-nil (cSend, cRecv).
func (h *HandshakeState) WriteMessage(payload []byte) (msg []byte, cSend *CipherState, cRecv *CipherState, err error) {
	if h.done {
		return nil, nil, nil, errors.New("noisex: handshake already complete")
	}
	var out bytes.Buffer

	switch h.msgIndex {
	case 0:
		if !h.initiator {
			return nil, nil, nil, errors.New("noisex: responder cannot write msg 0")
		}
		if !h.hasE {
			ep, epub, gerr := GenerateKeypair()
			if gerr != nil {
				return nil, nil, nil, gerr
			}
			h.ePriv, h.ePub, h.hasE = ep, epub, true
		}
		out.Write(h.ePub[:])
		h.ss.mixHash(h.ePub[:])
		encP, eerr := h.ss.encryptAndHash(payload)
		if eerr != nil {
			return nil, nil, nil, eerr
		}
		out.Write(encP)
		h.msgIndex++
		return out.Bytes(), nil, nil, nil

	case 1:
		if h.initiator {
			return nil, nil, nil, errors.New("noisex: initiator cannot write msg 1")
		}
		if !h.hasE {
			ep, epub, gerr := GenerateKeypair()
			if gerr != nil {
				return nil, nil, nil, gerr
			}
			h.ePriv, h.ePub, h.hasE = ep, epub, true
		}
		// e
		out.Write(h.ePub[:])
		h.ss.mixHash(h.ePub[:])
		// ee
		ee, derr := X25519(h.ePriv, h.re)
		if derr != nil {
			return nil, nil, nil, derr
		}
		if merr := h.ss.mixKey(ee[:]); merr != nil {
			return nil, nil, nil, merr
		}
		// s
		encS, eerr := h.ss.encryptAndHash(h.sPub[:])
		if eerr != nil {
			return nil, nil, nil, eerr
		}
		out.Write(encS)
		// es (initiator e, responder s)
		es, derr := X25519(h.sPriv, h.re)
		if derr != nil {
			return nil, nil, nil, derr
		}
		if merr := h.ss.mixKey(es[:]); merr != nil {
			return nil, nil, nil, merr
		}
		encP, eerr := h.ss.encryptAndHash(payload)
		if eerr != nil {
			return nil, nil, nil, eerr
		}
		out.Write(encP)
		h.msgIndex++
		return out.Bytes(), nil, nil, nil

	case 2:
		if !h.initiator {
			return nil, nil, nil, errors.New("noisex: responder cannot write msg 2")
		}
		// s
		encS, eerr := h.ss.encryptAndHash(h.sPub[:])
		if eerr != nil {
			return nil, nil, nil, eerr
		}
		out.Write(encS)
		// se (initiator s, responder e)
		se, derr := X25519(h.sPriv, h.re)
		if derr != nil {
			return nil, nil, nil, derr
		}
		if merr := h.ss.mixKey(se[:]); merr != nil {
			return nil, nil, nil, merr
		}
		encP, eerr := h.ss.encryptAndHash(payload)
		if eerr != nil {
			return nil, nil, nil, eerr
		}
		out.Write(encP)
		h.msgIndex++
		h.done = true
		c1, c2, serr := h.ss.split()
		if serr != nil {
			return nil, nil, nil, serr
		}
		return out.Bytes(), c1, c2, nil

	default:
		return nil, nil, nil, errors.New("noisex: invalid handshake state")
	}
}

// ReadMessage processes an incoming handshake message. When complete, returns non-nil (cSend, cRecv).
func (h *HandshakeState) ReadMessage(msg []byte) (payload []byte, cSend *CipherState, cRecv *CipherState, err error) {
	if h.done {
		return nil, nil, nil, errors.New("noisex: handshake already complete")
	}

	switch h.msgIndex {
	case 0:
		if h.initiator {
			return nil, nil, nil, errors.New("noisex: initiator cannot read msg 0")
		}
		if len(msg) < 32 {
			return nil, nil, nil, errors.New("noisex: truncated msg 0")
		}
		copy(h.re[:], msg[:32])
		h.hasRE = true
		h.ss.mixHash(h.re[:])
		pt, derr := h.ss.decryptAndHash(msg[32:])
		if derr != nil {
			return nil, nil, nil, derr
		}
		h.msgIndex++
		return pt, nil, nil, nil

	case 1:
		if !h.initiator {
			return nil, nil, nil, errors.New("noisex: responder cannot read msg 1")
		}
		// e(32) + encrypted s(32+16=48) + encrypted payload(>=16)
		if len(msg) < 32+48+16 {
			return nil, nil, nil, errors.New("noisex: truncated msg 1")
		}
		copy(h.re[:], msg[:32])
		h.hasRE = true
		h.ss.mixHash(h.re[:])
		ee, derr := X25519(h.ePriv, h.re)
		if derr != nil {
			return nil, nil, nil, derr
		}
		if merr := h.ss.mixKey(ee[:]); merr != nil {
			return nil, nil, nil, merr
		}
		rsPlain, derr := h.ss.decryptAndHash(msg[32 : 32+48])
		if derr != nil {
			return nil, nil, nil, derr
		}
		if len(rsPlain) != 32 {
			return nil, nil, nil, errors.New("noisex: invalid remote static key length")
		}
		copy(h.rs[:], rsPlain)
		h.hasRS = true
		es, derr := X25519(h.ePriv, h.rs)
		if derr != nil {
			return nil, nil, nil, derr
		}
		if merr := h.ss.mixKey(es[:]); merr != nil {
			return nil, nil, nil, merr
		}
		pt, derr := h.ss.decryptAndHash(msg[80:])
		if derr != nil {
			return nil, nil, nil, derr
		}
		h.msgIndex++
		return pt, nil, nil, nil

	case 2:
		if h.initiator {
			return nil, nil, nil, errors.New("noisex: initiator cannot read msg 2")
		}
		if len(msg) < 48+16 {
			return nil, nil, nil, errors.New("noisex: truncated msg 2")
		}
		isPlain, derr := h.ss.decryptAndHash(msg[:48])
		if derr != nil {
			return nil, nil, nil, derr
		}
		if len(isPlain) != 32 {
			return nil, nil, nil, errors.New("noisex: invalid initiator static key length")
		}
		copy(h.rs[:], isPlain)
		h.hasRS = true
		se, derr := X25519(h.ePriv, h.rs)
		if derr != nil {
			return nil, nil, nil, derr
		}
		if merr := h.ss.mixKey(se[:]); merr != nil {
			return nil, nil, nil, merr
		}
		pt, derr := h.ss.decryptAndHash(msg[48:])
		if derr != nil {
			return nil, nil, nil, derr
		}
		h.msgIndex++
		h.done = true
		c1, c2, serr := h.ss.split()
		if serr != nil {
			return nil, nil, nil, serr
		}
		// Responder sends on c2, receives on c1
		return pt, c2, c1, nil

	default:
		return nil, nil, nil, errors.New("noisex: invalid handshake state")
	}
}

// ---------- Length-Prefixed TCP Frame Helpers & Tunnel Modes ----------

// WriteFrame writes a 2-byte big-endian length-prefixed frame to w.
func WriteFrame(w io.Writer, msg []byte) error {
	if len(msg) > MaxNoiseMsgLen {
		return errors.New("noisex: frame exceeds 65535 bytes")
	}
	var hdr [2]byte
	cborx.WriteBE16(hdr[:], uint16(len(msg)))
	for rem := hdr[:]; len(rem) > 0; {
		n, err := w.Write(rem)
		if err != nil {
			return err
		}
		rem = rem[n:]
	}
	for rem := msg; len(rem) > 0; {
		n, err := w.Write(rem)
		if err != nil {
			return err
		}
		rem = rem[n:]
	}
	return nil
}

// ReadFrame reads a 2-byte big-endian length-prefixed frame from r.
func ReadFrame(r io.Reader) ([]byte, error) {
	var hdr [2]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return nil, err
	}
	n := int(cborx.ReadBE16(hdr[:]))
	buf := make([]byte, n)
	if n > 0 {
		if _, err := io.ReadFull(r, buf); err != nil {
			return nil, err
		}
	}
	return buf, nil
}

func parseHex32(s string) ([32]byte, error) {
	var out [32]byte
	b, err := binx.HexDecode(coreio.TrimASCIISpace(s), false)
	if err != nil || len(b) != 32 {
		return out, errors.New("expected 64-hex-char 32-byte key")
	}
	copy(out[:], b)
	return out, nil
}

func handleTunnelConn(c net.Conn, staticPriv [32]byte, echoMode bool) {
	defer c.Close()
	hs, err := NewNoiseXX(false, nil, staticPriv, nil)
	if err != nil {
		return
	}

	// Msg 1: read from initiator
	m1, err := ReadFrame(c)
	if err != nil {
		return
	}
	if _, _, _, err := hs.ReadMessage(m1); err != nil {
		return
	}

	// Msg 2: send to initiator
	m2, _, _, err := hs.WriteMessage(nil)
	if err != nil {
		return
	}
	if err := WriteFrame(c, m2); err != nil {
		return
	}

	// Msg 3: read from initiator
	m3, err := ReadFrame(c)
	if err != nil {
		return
	}
	_, cSend, cRecv, err := hs.ReadMessage(m3)
	if err != nil {
		return
	}

	// Transport loop (fail-closed on any AEAD error)
	for {
		ct, rerr := ReadFrame(c)
		if rerr != nil {
			return
		}
		pt, derr := cRecv.Decrypt(ct, nil)
		if derr != nil {
			return
		}
		if echoMode {
			respCT, eerr := cSend.Encrypt(pt, nil)
			if eerr != nil {
				return
			}
			if werr := WriteFrame(c, respCT); werr != nil {
				return
			}
		}
	}
}

func runNoiseTestVector(vecPath string, stdout, stderr io.Writer) int {
	raw, err := os.ReadFile(vecPath)
	if err != nil {
		_, _ = io.WriteString(stderr, "noise-tunnel: read vector: "+err.Error()+"\n")
		return 1
	}
	v, err := jsonx.Parse(raw, 64)
	if err != nil || v.Kind != jsonx.KindObject {
		_, _ = io.WriteString(stderr, "noise-tunnel: invalid JSON vector\n")
		return 1
	}

	getHexBytes := func(key string) ([]byte, bool) {
		val, ok := v.ObjGet(key)
		if !ok || val.Kind != jsonx.KindString {
			return nil, false
		}
		b, berr := binx.HexDecode(val.Str, false)
		if berr != nil {
			return nil, false
		}
		return b, true
	}

	prologue, _ := getHexBytes("init_prologue")
	iStatBytes, ok1 := getHexBytes("init_static")
	iEphBytes, ok2 := getHexBytes("init_ephemeral")
	rStatBytes, ok3 := getHexBytes("resp_static")
	rEphBytes, ok4 := getHexBytes("resp_ephemeral")
	if !ok1 || !ok2 || !ok3 || !ok4 || len(iStatBytes) != 32 || len(iEphBytes) != 32 || len(rStatBytes) != 32 || len(rEphBytes) != 32 {
		_, _ = io.WriteString(stderr, "noise-tunnel: missing or invalid 32-byte vector keys\n")
		return 1
	}
	var iS, iE, rS, rE [32]byte
	copy(iS[:], iStatBytes)
	copy(iE[:], iEphBytes)
	copy(rS[:], rStatBytes)
	copy(rE[:], rEphBytes)

	initHS, err := NewNoiseXX(true, prologue, iS, &iE)
	if err != nil {
		_, _ = io.WriteString(stderr, "noise-tunnel: "+err.Error()+"\n")
		return 1
	}
	respHS, err := NewNoiseXX(false, prologue, rS, &rE)
	if err != nil {
		_, _ = io.WriteString(stderr, "noise-tunnel: "+err.Error()+"\n")
		return 1
	}

	msgsVal, ok := v.ObjGet("messages")
	if !ok || msgsVal.Kind != jsonx.KindArray || len(msgsVal.Arr) < 3 {
		_, _ = io.WriteString(stderr, "noise-tunnel: vector must have >= 3 messages\n")
		return 1
	}

	var cts []*jsonx.Value
	var pts []*jsonx.Value
	var iSend, iRecv, rSend, rRecv *CipherState

	for idx, mv := range msgsVal.Arr {
		if mv.Kind != jsonx.KindObject {
			_, _ = io.WriteString(stderr, "noise-tunnel: message item must be object\n")
			return 1
		}
		pv, _ := mv.ObjGet("payload")
		var payload []byte
		if pv != nil && pv.Kind == jsonx.KindString {
			payload, err = binx.HexDecode(pv.Str, false)
			if err != nil {
				_, _ = io.WriteString(stderr, "noise-tunnel: invalid hex payload\n")
				return 1
			}
		}
		rekey := false
		if rv, ok := mv.ObjGet("rekey"); ok && rv.Kind == jsonx.KindBool {
			rekey = rv.Bool
		}

		var ct, pt []byte
		if idx < 3 {
			if idx%2 == 0 {
				var cs, cr *CipherState
				ct, cs, cr, err = initHS.WriteMessage(payload)
				if err != nil {
					_, _ = io.WriteString(stderr, "noise-tunnel: write handshake: "+err.Error()+"\n")
					return 1
				}
				pt, rSend, rRecv, err = respHS.ReadMessage(ct)
				if err != nil {
					_, _ = io.WriteString(stderr, "noise-tunnel: read handshake: "+err.Error()+"\n")
					return 1
				}
				if cs != nil {
					iSend, iRecv = cs, cr
				}
			} else {
				ct, _, _, err = respHS.WriteMessage(payload)
				if err != nil {
					_, _ = io.WriteString(stderr, "noise-tunnel: write handshake: "+err.Error()+"\n")
					return 1
				}
				pt, _, _, err = initHS.ReadMessage(ct)
				if err != nil {
					_, _ = io.WriteString(stderr, "noise-tunnel: read handshake: "+err.Error()+"\n")
					return 1
				}
			}
		} else {
			var sc, rc *CipherState
			if idx%2 == 0 {
				sc, rc = iSend, rRecv
			} else {
				sc, rc = rSend, iRecv
			}
			if rekey {
				sc.Rekey()
				rc.Rekey()
			}
			ct, err = sc.Encrypt(payload, nil)
			if err != nil {
				_, _ = io.WriteString(stderr, "noise-tunnel: encrypt: "+err.Error()+"\n")
				return 1
			}
			pt, err = rc.Decrypt(ct, nil)
			if err != nil {
				_, _ = io.WriteString(stderr, "noise-tunnel: decrypt: "+err.Error()+"\n")
				return 1
			}
		}
		cts = append(cts, jsonx.StringVal(binx.HexEncodeLower(ct)))
		pts = append(pts, jsonx.StringVal(binx.HexEncodeLower(pt)))
	}

	hh := initHS.HandshakeHash()
	out := jsonx.ObjectVal()
	out.ObjSet("handshake_hash", jsonx.StringVal(binx.HexEncodeLower(hh[:])))
	out.ObjSet("ciphertexts", jsonx.ArrayVal(cts))
	out.ObjSet("plaintexts", jsonx.ArrayVal(pts))
	enc, _ := jsonx.EncodeCompact(out)
	enc = append(enc, '\n')
	_, _ = stdout.Write(enc)
	return 0
}

// CLI runs the noise-tunnel command entrypoint.
func CLI(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		_, _ = io.WriteString(stderr, "usage: noise-tunnel <x25519|noise-test|listen|dial> ...\n")
		return 2
	}
	sub := args[0]
	rest := args[1:]

	switch sub {
	case "x25519":
		scalarHex, uHex := "", ""
		iters := int64(1)
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case "--scalar":
				if i+1 >= len(rest) {
					return 2
				}
				i++
				scalarHex = rest[i]
			case "--u":
				if i+1 >= len(rest) {
					return 2
				}
				i++
				uHex = rest[i]
			case "--iters":
				if i+1 >= len(rest) {
					return 2
				}
				i++
				v, ok := coreio.ParseInt64(rest[i])
				if !ok || v <= 0 {
					_, _ = io.WriteString(stderr, "noise-tunnel: invalid --iters\n")
					return 2
				}
				iters = v
			default:
				_, _ = io.WriteString(stderr, "noise-tunnel: unknown flag: "+rest[i]+"\n")
				return 2
			}
		}
		k, err := parseHex32(scalarHex)
		if err != nil {
			_, _ = io.WriteString(stderr, "noise-tunnel: invalid --scalar: "+err.Error()+"\n")
			return 2
		}
		u, err := parseHex32(uHex)
		if err != nil {
			_, _ = io.WriteString(stderr, "noise-tunnel: invalid --u: "+err.Error()+"\n")
			return 2
		}
		var shared [32]byte
		if iters == 1 {
			shared = X25519Raw(k, u)
		} else {
			curK := k
			curU := u
			for i := int64(0); i < iters; i++ {
				r := X25519Raw(curK, curU)
				curU = curK
				curK = r
			}
			shared = curK
		}
		obj := jsonx.ObjectVal()
		obj.ObjSet("shared", jsonx.StringVal(binx.HexEncodeLower(shared[:])))
		obj.ObjSet("all_zero", jsonx.BoolVal(isAllZero32(shared)))
		enc, _ := jsonx.EncodeCompact(obj)
		enc = append(enc, '\n')
		_, _ = stdout.Write(enc)
		return 0

	case "noise-test":
		if len(rest) != 1 {
			_, _ = io.WriteString(stderr, "usage: noise-tunnel noise-test <VECTOR_JSON>\n")
			return 2
		}
		return runNoiseTestVector(rest[0], stdout, stderr)

	case "listen":
		listenAddr := ""
		staticHex := ""
		echoMode := false
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case "--listen":
				if i+1 >= len(rest) {
					return 2
				}
				i++
				listenAddr = rest[i]
			case "--static-priv":
				if i+1 >= len(rest) {
					return 2
				}
				i++
				staticHex = rest[i]
			case "--echo":
				echoMode = true
			default:
				_, _ = io.WriteString(stderr, "noise-tunnel: unknown flag: "+rest[i]+"\n")
				return 2
			}
		}
		if listenAddr == "" || staticHex == "" {
			_, _ = io.WriteString(stderr, "noise-tunnel: --listen and --static-priv required\n")
			return 2
		}
		staticPriv, err := parseHex32(staticHex)
		if err != nil {
			_, _ = io.WriteString(stderr, "noise-tunnel: invalid --static-priv: "+err.Error()+"\n")
			return 2
		}
		ln, err := net.Listen("tcp", listenAddr)
		if err != nil {
			_, _ = io.WriteString(stderr, "noise-tunnel: listen failed: "+err.Error()+"\n")
			return 1
		}
		_, _ = io.WriteString(stdout, "READY "+ln.Addr().String()+"\n")
		if f, ok := stdout.(*os.File); ok {
			_ = f.Sync()
		}

		var closing bool
		var mu sync.Mutex
		var active []net.Conn
		var wg sync.WaitGroup

		go func() {
			for {
				c, aerr := ln.Accept()
				if aerr != nil {
					return
				}
				if tc, ok := c.(*net.TCPConn); ok {
					_ = tc.SetNoDelay(true)
				}
				mu.Lock()
				if closing {
					mu.Unlock()
					_ = c.Close()
					return
				}
				active = append(active, c)
				mu.Unlock()
				wg.Add(1)
				go func(conn net.Conn) {
					defer wg.Done()
					handleTunnelConn(conn, staticPriv, echoMode)
				}(c)
			}
		}()

		http1x.WaitGracefulShutdown(stdin, func() {
			mu.Lock()
			closing = true
			conns := append([]net.Conn(nil), active...)
			mu.Unlock()
			_ = ln.Close()
			for _, c := range conns {
				_ = c.Close()
			}
		})
		wg.Wait()
		return 0

	case "dial":
		serverAddr := ""
		staticHex := ""
		peerStaticHex := ""
		echoMode := false
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case "--server":
				if i+1 >= len(rest) {
					return 2
				}
				i++
				serverAddr = rest[i]
			case "--static-priv":
				if i+1 >= len(rest) {
					return 2
				}
				i++
				staticHex = rest[i]
			case "--peer-static":
				if i+1 >= len(rest) {
					return 2
				}
				i++
				peerStaticHex = rest[i]
			case "--echo":
				echoMode = true
			default:
				_, _ = io.WriteString(stderr, "noise-tunnel: unknown flag: "+rest[i]+"\n")
				return 2
			}
		}
		if serverAddr == "" || staticHex == "" {
			_, _ = io.WriteString(stderr, "noise-tunnel: --server and --static-priv required\n")
			return 2
		}
		staticPriv, err := parseHex32(staticHex)
		if err != nil {
			_, _ = io.WriteString(stderr, "noise-tunnel: invalid --static-priv: "+err.Error()+"\n")
			return 2
		}
		var expectedPeer [32]byte
		hasExpectedPeer := false
		if peerStaticHex != "" {
			expectedPeer, err = parseHex32(peerStaticHex)
			if err != nil {
				_, _ = io.WriteString(stderr, "noise-tunnel: invalid --peer-static: "+err.Error()+"\n")
				return 2
			}
			hasExpectedPeer = true
		}

		conn, err := net.DialTimeout("tcp", serverAddr, 5*time.Second)
		if err != nil {
			_, _ = io.WriteString(stderr, "noise-tunnel: dial failed: "+err.Error()+"\n")
			return 1
		}
		defer conn.Close()

		hs, err := NewNoiseXX(true, nil, staticPriv, nil)
		if err != nil {
			_, _ = io.WriteString(stderr, "noise-tunnel: "+err.Error()+"\n")
			return 1
		}
		m1, _, _, err := hs.WriteMessage(nil)
		if err != nil || WriteFrame(conn, m1) != nil {
			_, _ = io.WriteString(stderr, "noise-tunnel: handshake msg1 failed\n")
			return 1
		}
		m2, err := ReadFrame(conn)
		if err != nil {
			_, _ = io.WriteString(stderr, "noise-tunnel: handshake msg2 read failed\n")
			return 1
		}
		if _, _, _, err := hs.ReadMessage(m2); err != nil {
			_, _ = io.WriteString(stderr, "noise-tunnel: handshake msg2 auth failed: "+err.Error()+"\n")
			return 1
		}
		if hasExpectedPeer {
			rs := hs.RemoteStatic()
			if !cryptox.ConstantTimeEqual(rs[:], expectedPeer[:]) {
				_, _ = io.WriteString(stderr, "noise-tunnel: remote static key mismatch\n")
				return 1
			}
		}
		m3, cSend, cRecv, err := hs.WriteMessage(nil)
		if err != nil || WriteFrame(conn, m3) != nil {
			_, _ = io.WriteString(stderr, "noise-tunnel: handshake msg3 failed\n")
			return 1
		}

		// Read echoed frames concurrently while streaming stdin
		var sentBytes, recvBytes atomic.Int64
		readErrCh := make(chan error, 1)
		go func() {
			for {
				ct, rerr := ReadFrame(conn)
				if rerr == io.EOF {
					readErrCh <- nil
					return
				}
				if rerr != nil {
					readErrCh <- rerr
					return
				}
				pt, derr := cRecv.Decrypt(ct, nil)
				if derr != nil {
					readErrCh <- derr
					return
				}
				if len(pt) > 0 {
					recvBytes.Add(int64(len(pt)))
					if _, werr := stdout.Write(pt); werr != nil {
						readErrCh <- werr
						return
					}
				}
			}
		}()

		buf := make([]byte, MaxPlainChunk)
		for {
			n, rerr := stdin.Read(buf)
			if n > 0 {
				ct, eerr := cSend.Encrypt(buf[:n], nil)
				if eerr != nil {
					_, _ = io.WriteString(stderr, "noise-tunnel: encrypt failed: "+eerr.Error()+"\n")
					return 1
				}
				sentBytes.Add(int64(n))
				if werr := WriteFrame(conn, ct); werr != nil {
					_, _ = io.WriteString(stderr, "noise-tunnel: write failed: "+werr.Error()+"\n")
					return 1
				}
			}
			if rerr == io.EOF {
				break
			}
			if rerr != nil {
				_, _ = io.WriteString(stderr, "noise-tunnel: stdin read failed: "+rerr.Error()+"\n")
				return 1
			}
		}
		if tc, ok := conn.(*net.TCPConn); ok {
			_ = tc.CloseWrite()
		}

		if rerr := <-readErrCh; rerr != nil {
			_, _ = io.WriteString(stderr, "noise-tunnel: "+rerr.Error()+"\n")
			return 1
		}
		if echoMode && recvBytes.Load() < sentBytes.Load() {
			_, _ = io.WriteString(stderr, "noise-tunnel: tunnel closed prematurely before echo completed\n")
			return 1
		}
		return 0

	default:
		_, _ = io.WriteString(stderr, "noise-tunnel: unknown subcommand: "+sub+"\n")
		return 2
	}
}
