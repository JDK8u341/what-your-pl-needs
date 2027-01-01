package authgwx

import (
	"errors"
	"math/bits"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/bigintx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/noisex"
)

var _ = noisex.ProtocolName

// GF(2^255 - 19) using 5x51-bit limbs (mirroring #58 noisex).
const mask51 uint64 = (1 << 51) - 1

type fe [5]uint64

var (
	feZero   = fe{0, 0, 0, 0, 0}
	feOne    = fe{1, 0, 0, 0, 0}
	feTwo    = fe{2, 0, 0, 0, 0}
	feSqrtM1 fe
	feD      fe
	feTwoD   fe
	edBase   edPoint
	edIdent  = edPoint{X: feZero, Y: feOne, Z: feOne, T: feZero}
	edOrderL *bigintx.BigInt
	edFieldP *bigintx.BigInt
)

func init() {
	// L = 2^252 + 27742317777372353535851937790883648493
	edOrderL, _ = bigintx.Parse("7237005577332262213973186563042994240857116359379907606001950938285454250989")
	// p = 2^255 - 19
	edFieldP = bigintx.Sub(bigintx.Shl(bigintx.One(), 255), bigintx.FromUint64(19))

	// d = -121665 / 121666 mod p
	num := feSub(feZero, fe{121665, 0, 0, 0, 0})
	den := fe{121666, 0, 0, 0, 0}
	feD = feMul(num, feInv(den))
	feTwoD = feAdd(feD, feD)

	// sqrt(-1) = 2^((p-1)/4) mod p = 2^(2^253 - 5)
	// Actually compute via fePowPMinus5Over8 or direct 2^((p-1)/4) using bigintx in init!
	pMinus1Div4, _, _ := bigintx.DivMod(bigintx.Sub(edFieldP, bigintx.One()), bigintx.FromUint64(4))
	sm1, _ := bigintx.PowMod(bigintx.FromUint64(2), pMinus1Div4, edFieldP)
	feSqrtM1 = feFromBigInt(sm1)

	// RFC 8032 Basepoint B: y = 4/5 mod p, x > 0 (even)
	by := feMul(fe{4, 0, 0, 0, 0}, feInv(fe{5, 0, 0, 0, 0}))
	bx, ok := recoverX(by, 0)
	if !ok {
		panic("authgwx: failed to initialize Ed25519 basepoint")
	}
	edBase = edPoint{X: bx, Y: by, Z: feOne, T: feMul(bx, by)}
}

func feFromBigInt(bi *bigintx.BigInt) fe {
	var b32 [32]byte
	raw := bi.ToBytesBE()
	if len(raw) > 32 {
		raw = raw[len(raw)-32:]
	}
	for i := 0; i < len(raw); i++ {
		b32[i] = raw[len(raw)-1-i]
	}
	f, _ := feFromBytesLE(b32)
	return f
}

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
	return feCarry(fe{a[0] + b[0], a[1] + b[1], a[2] + b[2], a[3] + b[3], a[4] + b[4]})
}

func feSub(a, b fe) fe {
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

func feNeg(a fe) fe {
	return feSub(feZero, a)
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
	b1_19, b2_19, b3_19, b4_19 := b1*19, b2*19, b3*19, b4*19

	var t0Lo, t0Hi, t1Lo, t1Hi, t2Lo, t2Hi, t3Lo, t3Hi, t4Lo, t4Hi uint64
	t0Lo, t0Hi = mulAdd128(t0Lo, t0Hi, a0, b0)
	t0Lo, t0Hi = mulAdd128(t0Lo, t0Hi, a1, b4_19)
	t0Lo, t0Hi = mulAdd128(t0Lo, t0Hi, a2, b3_19)
	t0Lo, t0Hi = mulAdd128(t0Lo, t0Hi, a3, b2_19)
	t0Lo, t0Hi = mulAdd128(t0Lo, t0Hi, a4, b1_19)

	t1Lo, t1Hi = mulAdd128(t1Lo, t1Hi, a0, b1)
	t1Lo, t1Hi = mulAdd128(t1Lo, t1Hi, a1, b0)
	t1Lo, t1Hi = mulAdd128(t1Lo, t1Hi, a2, b4_19)
	t1Lo, t1Hi = mulAdd128(t1Lo, t1Hi, a3, b3_19)
	t1Lo, t1Hi = mulAdd128(t1Lo, t1Hi, a4, b2_19)

	t2Lo, t2Hi = mulAdd128(t2Lo, t2Hi, a0, b2)
	t2Lo, t2Hi = mulAdd128(t2Lo, t2Hi, a1, b1)
	t2Lo, t2Hi = mulAdd128(t2Lo, t2Hi, a2, b0)
	t2Lo, t2Hi = mulAdd128(t2Lo, t2Hi, a3, b4_19)
	t2Lo, t2Hi = mulAdd128(t2Lo, t2Hi, a4, b3_19)

	t3Lo, t3Hi = mulAdd128(t3Lo, t3Hi, a0, b3)
	t3Lo, t3Hi = mulAdd128(t3Lo, t3Hi, a1, b2)
	t3Lo, t3Hi = mulAdd128(t3Lo, t3Hi, a2, b1)
	t3Lo, t3Hi = mulAdd128(t3Lo, t3Hi, a3, b0)
	t3Lo, t3Hi = mulAdd128(t3Lo, t3Hi, a4, b4_19)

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

func feSq(a fe) fe { return feMul(a, a) }

// fePowPMinus2 computes a^(p-2) mod p (modular inverse).
func feInv(z fe) fe {
	z2 := feSq(z)
	z9 := feMul(feSq(feSq(z2)), z)
	z11 := feMul(z9, z2)
	t0 := feSq(z11)
	z2_5_0 := feMul(t0, z9)

	t1 := feSq(z2_5_0)
	for i := 1; i < 5; i++ {
		t1 = feSq(t1)
	}
	z2_10_0 := feMul(t1, z2_5_0)

	t2 := feSq(z2_10_0)
	for i := 1; i < 10; i++ {
		t2 = feSq(t2)
	}
	z2_20_0 := feMul(t2, z2_10_0)

	t3 := feSq(z2_20_0)
	for i := 1; i < 20; i++ {
		t3 = feSq(t3)
	}
	t3 = feMul(t3, z2_20_0)
	for i := 0; i < 10; i++ {
		t3 = feSq(t3)
	}
	z2_50_0 := feMul(t3, z2_10_0)

	t4 := feSq(z2_50_0)
	for i := 1; i < 50; i++ {
		t4 = feSq(t4)
	}
	z2_100_0 := feMul(t4, z2_50_0)

	t5 := feSq(z2_100_0)
	for i := 1; i < 100; i++ {
		t5 = feSq(t5)
	}
	t5 = feMul(t5, z2_100_0)
	for i := 0; i < 50; i++ {
		t5 = feSq(t5)
	}
	z2_250_0 := feMul(t5, z2_50_0)

	t6 := feSq(z2_250_0)
	for i := 1; i < 5; i++ {
		t6 = feSq(t6)
	}
	return feMul(t6, z11)
}

// fePow22523 computes z^((p-5)/8) = z^(2^252 - 3).
func fePow22523(z fe) fe {
	t0 := feSq(z)
	t1 := feSq(feSq(t0))
	t2 := feMul(z, t1)
	t0 = feMul(t0, t2)
	t0 = feSq(t0)
	t0 = feMul(t2, t0) // 2^5 - 1

	t1 = feSq(t0)
	for i := 1; i < 5; i++ {
		t1 = feSq(t1)
	}
	t0 = feMul(t1, t0) // 2^10 - 1

	t1 = feSq(t0)
	for i := 1; i < 10; i++ {
		t1 = feSq(t1)
	}
	t1 = feMul(t1, t0) // 2^20 - 1
	for i := 0; i < 20; i++ {
		t1 = feSq(t1)
	}
	t0 = feMul(t1, t0) // Wait: exact chain for 2^252 - 3!
	// Let's write exact clear addition chain for 2^252 - 3:
	// (2^250 - 1)*4 + 1 = 2^252 - 3!
	_ = t0
	z2 := feSq(z)
	z9 := feMul(feSq(feSq(z2)), z)
	z11 := feMul(z9, z2)
	z2_5_0 := feMul(feSq(z11), z9)
	a := feSq(z2_5_0)
	for i := 1; i < 5; i++ {
		a = feSq(a)
	}
	z2_10_0 := feMul(a, z2_5_0)
	a = feSq(z2_10_0)
	for i := 1; i < 10; i++ {
		a = feSq(a)
	}
	z2_20_0 := feMul(a, z2_10_0)
	a = feSq(z2_20_0)
	for i := 1; i < 20; i++ {
		a = feSq(a)
	}
	a = feMul(a, z2_20_0)
	for i := 0; i < 10; i++ {
		a = feSq(a)
	}
	z2_50_0 := feMul(a, z2_10_0)
	a = feSq(z2_50_0)
	for i := 1; i < 50; i++ {
		a = feSq(a)
	}
	z2_100_0 := feMul(a, z2_50_0)
	a = feSq(z2_100_0)
	for i := 1; i < 100; i++ {
		a = feSq(a)
	}
	a = feMul(a, z2_100_0)
	for i := 0; i < 50; i++ {
		a = feSq(a)
	}
	z2_250_0 := feMul(a, z2_50_0)
	return feMul(feSq(feSq(z2_250_0)), z)
}

func feReduce(h fe) fe {
	h = feCarry(h)
	// Subtract p if h >= p
	t := fe{h[0] + 19, h[1], h[2], h[3], h[4]}
	t[1] += t[0] >> 51
	t[0] &= mask51
	t[2] += t[1] >> 51
	t[1] &= mask51
	t[3] += t[2] >> 51
	t[2] &= mask51
	t[4] += t[3] >> 51
	t[3] &= mask51
	if (t[4] >> 51) != 0 {
		t[4] &= mask51
		return t
	}
	return h
}

func feEqual(a, b fe) bool {
	return feToBytesLE(a) == feToBytesLE(b)
}

func feIsZero(a fe) bool {
	return feToBytesLE(a) == [32]byte{}
}

func feToBytesLE(h fe) [32]byte {
	h = feReduce(h)
	var out [32]byte
	// Pack 5x51-bit limbs into 256-bit LE
	var limbs [4]uint64
	limbs[0] = h[0] | (h[1] << 51)
	limbs[1] = (h[1] >> 13) | (h[2] << 38)
	limbs[2] = (h[2] >> 26) | (h[3] << 25)
	limbs[3] = (h[3] >> 39) | (h[4] << 12)
	for i := 0; i < 4; i++ {
		for j := 0; j < 8; j++ {
			out[i*8+j] = byte(limbs[i] >> uint(8*j))
		}
	}
	return out
}

func feFromBytesLE(b [32]byte) (fe, bool) {
	// Check canonical < p (2^255 - 19): bit 255 must be 0 and value < 2^255 - 19
	var limbs [4]uint64
	for i := 0; i < 4; i++ {
		for j := 0; j < 8; j++ {
			limbs[i] |= uint64(b[i*8+j]) << uint(8*j)
		}
	}
	f := fe{
		limbs[0] & mask51,
		((limbs[0] >> 51) | (limbs[1] << 13)) & mask51,
		((limbs[1] >> 38) | (limbs[2] << 26)) & mask51,
		((limbs[2] >> 25) | (limbs[3] << 39)) & mask51,
		(limbs[3] >> 12) & mask51,
	}
	// Check canonical: MSB of b[31] == 0 and not >= p
	if b[31]&0x80 != 0 {
		return f, false
	}
	if f[4] == mask51 && f[3] == mask51 && f[2] == mask51 && f[1] == mask51 && f[0] >= ((uint64(1)<<51)-19) {
		return f, false
	}
	return f, true
}

func recoverX(y fe, xSign uint8) (fe, bool) {
	y2 := feSq(y)
	u := feSub(y2, feOne)
	v := feAdd(feMul(feD, y2), feOne)
	v3 := feMul(feSq(v), v)
	v7 := feMul(feSq(v3), v)
	uv7 := feMul(u, v7)
	x := feMul(feMul(u, v3), fePow22523(uv7))

	vx2 := feMul(v, feSq(x))
	if !feEqual(vx2, u) {
		if feEqual(vx2, feNeg(u)) {
			x = feMul(x, feSqrtM1)
		} else {
			return feZero, false
		}
	}
	if feIsZero(x) && xSign == 1 {
		return feZero, false
	}
	xb := feToBytesLE(x)
	if (xb[0] & 1) != xSign {
		x = feNeg(x)
	}
	return x, true
}

type edPoint struct {
	X, Y, Z, T fe
}

func pointAdd(p, q edPoint) edPoint {
	a := feMul(feSub(p.Y, p.X), feSub(q.Y, q.X))
	b := feMul(feAdd(p.Y, p.X), feAdd(q.Y, q.X))
	c := feMul(feMul(feTwoD, p.T), q.T)
	d := feMul(feMul(feTwo, p.Z), q.Z)
	e := feSub(b, a)
	f := feSub(d, c)
	g := feAdd(d, c)
	h := feAdd(b, a)
	return edPoint{
		X: feMul(e, f),
		Y: feMul(g, h),
		Z: feMul(f, g),
		T: feMul(e, h),
	}
}

func pointScalarMul(p edPoint, sBytes [32]byte) edPoint {
	acc := edIdent
	cur := p
	for i := 0; i < 32; i++ {
		sb := sBytes[i]
		for bit := 0; bit < 8; bit++ {
			if (sb & (1 << uint(bit))) != 0 {
				acc = pointAdd(acc, cur)
			}
			cur = pointAdd(cur, cur)
		}
	}
	return acc
}

func pointEncode(p edPoint) [32]byte {
	zInv := feInv(p.Z)
	x := feMul(p.X, zInv)
	y := feMul(p.Y, zInv)
	out := feToBytesLE(y)
	xb := feToBytesLE(x)
	out[31] |= (xb[0] & 1) << 7
	return out
}

func pointDecode(b [32]byte) (edPoint, bool) {
	xSign := (b[31] >> 7) & 1
	var yb [32]byte
	copy(yb[:], b[:])
	yb[31] &= 0x7F
	y, ok := feFromBytesLE(yb)
	if !ok {
		return edPoint{}, false
	}
	x, ok := recoverX(y, xSign)
	if !ok {
		return edPoint{}, false
	}
	return edPoint{X: x, Y: y, Z: feOne, T: feMul(x, y)}, true
}

func pointEqual(p, q edPoint) bool {
	// X1*Z2 == X2*Z1 && Y1*Z2 == Y2*Z1
	return feEqual(feMul(p.X, q.Z), feMul(q.X, p.Z)) && feEqual(feMul(p.Y, q.Z), feMul(q.Y, p.Z))
}

func bigIntToBytesLE32(bi *bigintx.BigInt) [32]byte {
	var out [32]byte
	be := bi.ToBytesBE()
	for i := 0; i < len(be) && i < 32; i++ {
		out[i] = be[len(be)-1-i]
	}
	return out
}

func sha512ModL(data ...[]byte) [32]byte {
	var buf []byte
	for _, d := range data {
		buf = append(buf, d...)
	}
	h := SHA512Sum(buf)
	bi := bigintx.FromBytesLE(h[:])
	r, _ := bigintx.Mod(bi, edOrderL)
	return bigIntToBytesLE32(r)
}

// Ed25519Keypair holds a 32-byte seed and derived 32-byte public key.
type Ed25519Keypair struct {
	Seed   [32]byte
	PubKey [32]byte
}

// DeriveEd25519Keypair derives an RFC 8032 Ed25519 keypair from a 32-byte seed.
func DeriveEd25519Keypair(seed [32]byte) Ed25519Keypair {
	h := SHA512Sum(seed[:])
	var a [32]byte
	copy(a[:], h[:32])
	a[0] &= 248
	a[31] &= 127
	a[31] |= 64
	A := pointScalarMul(edBase, a)
	return Ed25519Keypair{Seed: seed, PubKey: pointEncode(A)}
}

// Ed25519Sign signs msg using the 32-byte private seed per RFC 8032.
func Ed25519Sign(seed [32]byte, msg []byte) [64]byte {
	h := SHA512Sum(seed[:])
	var a [32]byte
	copy(a[:], h[:32])
	a[0] &= 248
	a[31] &= 127
	a[31] |= 64
	prefix := h[32:64]

	aEnc := pointEncode(pointScalarMul(edBase, a))
	rBytes := sha512ModL(prefix, msg)
	rEnc := pointEncode(pointScalarMul(edBase, rBytes))
	kBytes := sha512ModL(rEnc[:], aEnc[:], msg)

	rBig := bigintx.FromBytesLE(rBytes[:])
	kBig := bigintx.FromBytesLE(kBytes[:])
	aBig := bigintx.FromBytesLE(a[:])
	sBig, _ := bigintx.Mod(bigintx.Add(rBig, bigintx.Mul(kBig, aBig)), edOrderL)
	sBytes := bigIntToBytesLE32(sBig)

	var sig [64]byte
	copy(sig[:32], rEnc[:])
	copy(sig[32:], sBytes[:])
	return sig
}

// Ed25519Verify verifies an RFC 8032 Ed25519 signature.
func Ed25519Verify(pub [32]byte, msg []byte, sig [64]byte) bool {
	A, ok := pointDecode(pub)
	if !ok {
		return false
	}
	var rBytes, sBytes [32]byte
	copy(rBytes[:], sig[:32])
	copy(sBytes[:], sig[32:])
	R, ok := pointDecode(rBytes)
	if !ok {
		return false
	}
	sBig := bigintx.FromBytesLE(sBytes[:])
	if bigintx.Cmp(sBig, edOrderL) >= 0 {
		return false
	}
	kBytes := sha512ModL(rBytes[:], pub[:], msg)
	lhs := pointScalarMul(edBase, sBytes)
	rhs := pointAdd(R, pointScalarMul(A, kBytes))
	return pointEqual(lhs, rhs)
}

var _ = errors.New
