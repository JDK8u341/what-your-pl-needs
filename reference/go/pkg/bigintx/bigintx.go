package bigintx

import (
	"errors"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/binx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/clispec"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/numx"
)

const karatsubaThreshold = 32

func init() {
	// Keep explicit DAG references to #09 numx, #12 clispec, #21 binx.
	_ = numx.FormatDecimal64(0, 0)
	_ = clispec.FlagSpec{}
	_ = binx.AlgHexLower
}

// BigInt is a clean-room signed arbitrary-precision integer stored as little-endian base-2^32 limbs.
// Invariant: no trailing zero limbs; zero always has len(limbs)==0 and neg==false.
type BigInt struct {
	neg   bool
	limbs []uint32
}

func trimLimbs(l []uint32) []uint32 {
	n := len(l)
	for n > 0 && l[n-1] == 0 {
		n--
	}
	return l[:n]
}

func makeInt(neg bool, limbs []uint32) *BigInt {
	limbs = trimLimbs(limbs)
	if len(limbs) == 0 {
		return &BigInt{}
	}
	return &BigInt{neg: neg, limbs: limbs}
}

func Zero() *BigInt { return &BigInt{} }
func One() *BigInt  { return &BigInt{limbs: []uint32{1}} }

func FromUint64(u uint64) *BigInt {
	if u == 0 {
		return Zero()
	}
	lo := uint32(u)
	hi := uint32(u >> 32)
	if hi == 0 {
		return &BigInt{limbs: []uint32{lo}}
	}
	return &BigInt{limbs: []uint32{lo, hi}}
}

func FromInt64(n int64) *BigInt {
	if n == 0 {
		return Zero()
	}
	if n > 0 {
		return FromUint64(uint64(n))
	}
	// Handles math.MinInt64 without signed overflow.
	u := uint64(-(n + 1)) + 1
	b := FromUint64(u)
	b.neg = true
	return b
}

func (a *BigInt) Clone() *BigInt {
	if a == nil || len(a.limbs) == 0 {
		return Zero()
	}
	cp := make([]uint32, len(a.limbs))
	copy(cp, a.limbs)
	return &BigInt{neg: a.neg, limbs: cp}
}

func (a *BigInt) IsZero() bool { return a == nil || len(a.limbs) == 0 }

func (a *BigInt) Sign() int {
	if a.IsZero() {
		return 0
	}
	if a.neg {
		return -1
	}
	return 1
}

func (a *BigInt) Abs() *BigInt {
	cp := a.Clone()
	cp.neg = false
	return cp
}

func (a *BigInt) Neg() *BigInt {
	if a.IsZero() {
		return Zero()
	}
	cp := a.Clone()
	cp.neg = !cp.neg
	return cp
}

func leadingZeros32(x uint32) uint {
	if x == 0 {
		return 32
	}
	n := uint(0)
	if x <= 0x0000FFFF {
		n += 16
		x <<= 16
	}
	if x <= 0x00FFFFFF {
		n += 8
		x <<= 8
	}
	if x <= 0x0FFFFFFF {
		n += 4
		x <<= 4
	}
	if x <= 0x3FFFFFFF {
		n += 2
		x <<= 2
	}
	if x <= 0x7FFFFFFF {
		n++
	}
	return n
}

// BitLen returns the number of bits in |a| (0 for zero).
func (a *BigInt) BitLen() int {
	if a.IsZero() {
		return 0
	}
	top := a.limbs[len(a.limbs)-1]
	return (len(a.limbs)-1)*32 + int(32-leadingZeros32(top))
}

// Bit returns bit i (0-indexed from LSB) of |a|.
func (a *BigInt) Bit(i int) uint32 {
	if a.IsZero() || i < 0 {
		return 0
	}
	limbIdx := i >> 5
	if limbIdx >= len(a.limbs) {
		return 0
	}
	return (a.limbs[limbIdx] >> uint(i&31)) & 1
}

// FromBytesLE constructs a non-negative BigInt from little-endian unsigned bytes.
func FromBytesLE(b []byte) *BigInt {
	n := len(b)
	for n > 0 && b[n-1] == 0 {
		n--
	}
	if n == 0 {
		return Zero()
	}
	numLimbs := (n + 3) / 4
	limbs := make([]uint32, numLimbs)
	for i := 0; i < n; i++ {
		limbs[i>>2] |= uint32(b[i]) << uint((i&3)*8)
	}
	return makeInt(false, limbs)
}

// FromBytesBE constructs a non-negative BigInt from big-endian unsigned bytes.
func FromBytesBE(b []byte) *BigInt {
	start := 0
	for start < len(b) && b[start] == 0 {
		start++
	}
	b = b[start:]
	if len(b) == 0 {
		return Zero()
	}
	rev := make([]byte, len(b))
	for i := range b {
		rev[len(b)-1-i] = b[i]
	}
	return FromBytesLE(rev)
}

// ToBytesLE returns the minimal little-endian unsigned byte representation of |a|.
func (a *BigInt) ToBytesLE() []byte {
	if a.IsZero() {
		return nil
	}
	out := make([]byte, len(a.limbs)*4)
	for i, w := range a.limbs {
		out[4*i] = byte(w)
		out[4*i+1] = byte(w >> 8)
		out[4*i+2] = byte(w >> 16)
		out[4*i+3] = byte(w >> 24)
	}
	n := len(out)
	for n > 0 && out[n-1] == 0 {
		n--
	}
	return out[:n]
}

// ToBytesLEFixed returns the lowest n little-endian bytes of |a| (mod 2^(8*n)), zero-padded.
func (a *BigInt) ToBytesLEFixed(n int) []byte {
	out := make([]byte, n)
	if a.IsZero() {
		return out
	}
	for i := 0; i < n; i++ {
		limbIdx := i >> 2
		if limbIdx >= len(a.limbs) {
			break
		}
		out[i] = byte(a.limbs[limbIdx] >> uint((i&3)*8))
	}
	return out
}

// ToBytesBE returns the minimal big-endian unsigned byte representation of |a|.
func (a *BigInt) ToBytesBE() []byte {
	le := a.ToBytesLE()
	for i, j := 0, len(le)-1; i < j; i, j = i+1, j-1 {
		le[i], le[j] = le[j], le[i]
	}
	return le
}

// ---------- Unsigned Limb Operations ----------

func cmpAbs(a, b []uint32) int {
	if len(a) != len(b) {
		if len(a) < len(b) {
			return -1
		}
		return 1
	}
	for i := len(a) - 1; i >= 0; i-- {
		if a[i] != b[i] {
			if a[i] < b[i] {
				return -1
			}
			return 1
		}
	}
	return 0
}

func addAbs(a, b []uint32) []uint32 {
	if len(a) < len(b) {
		a, b = b, a
	}
	out := make([]uint32, len(a)+1)
	var carry uint64
	i := 0
	for ; i < len(b); i++ {
		sum := uint64(a[i]) + uint64(b[i]) + carry
		out[i] = uint32(sum)
		carry = sum >> 32
	}
	for ; i < len(a); i++ {
		sum := uint64(a[i]) + carry
		out[i] = uint32(sum)
		carry = sum >> 32
	}
	out[len(a)] = uint32(carry)
	return trimLimbs(out)
}

// subAbs computes a - b assuming a >= b.
func subAbs(a, b []uint32) []uint32 {
	out := make([]uint32, len(a))
	var borrow uint64
	i := 0
	for ; i < len(b); i++ {
		ai := uint64(a[i])
		need := uint64(b[i]) + borrow
		if ai >= need {
			out[i] = uint32(ai - need)
			borrow = 0
		} else {
			out[i] = uint32((ai + (uint64(1) << 32)) - need)
			borrow = 1
		}
	}
	for ; i < len(a); i++ {
		ai := uint64(a[i])
		if ai >= borrow {
			out[i] = uint32(ai - borrow)
			borrow = 0
		} else {
			out[i] = uint32((ai + (uint64(1) << 32)) - borrow)
			borrow = 1
		}
	}
	return trimLimbs(out)
}

func schoolbookMul(a, b []uint32) []uint32 {
	if len(a) == 0 || len(b) == 0 {
		return nil
	}
	out := make([]uint32, len(a)+len(b))
	for i := 0; i < len(a); i++ {
		ai := uint64(a[i])
		var carry uint64
		for j := 0; j < len(b); j++ {
			prod := ai*uint64(b[j]) + uint64(out[i+j]) + carry
			out[i+j] = uint32(prod)
			carry = prod >> 32
		}
		out[i+len(b)] = uint32(carry)
	}
	return trimLimbs(out)
}

func splitLimbs(a []uint32, m int) (lo, hi []uint32) {
	if len(a) <= m {
		return trimLimbs(a), nil
	}
	return trimLimbs(a[:m]), trimLimbs(a[m:])
}

func shiftLimbs(a []uint32, k int) []uint32 {
	if len(a) == 0 || k == 0 {
		return a
	}
	out := make([]uint32, len(a)+k)
	copy(out[k:], a)
	return out
}

func mulAbs(a, b []uint32) []uint32 {
	a = trimLimbs(a)
	b = trimLimbs(b)
	if len(a) == 0 || len(b) == 0 {
		return nil
	}
	if len(a) < karatsubaThreshold || len(b) < karatsubaThreshold {
		return schoolbookMul(a, b)
	}
	maxLen := len(a)
	if len(b) > maxLen {
		maxLen = len(b)
	}
	m := maxLen / 2
	a0, a1 := splitLimbs(a, m)
	b0, b1 := splitLimbs(b, m)

	z0 := mulAbs(a0, b0)
	z2 := mulAbs(a1, b1)
	z1 := mulAbs(addAbs(a0, a1), addAbs(b0, b1))
	z1 = subAbs(subAbs(z1, z2), z0)

	res := addAbs(z0, shiftLimbs(z1, m))
	res = addAbs(res, shiftLimbs(z2, 2*m))
	return res
}

func mulAddSmall(a []uint32, mul uint32, add uint32) []uint32 {
	out := make([]uint32, len(a)+1)
	carry := uint64(add)
	m := uint64(mul)
	for i := 0; i < len(a); i++ {
		prod := uint64(a[i])*m + carry
		out[i] = uint32(prod)
		carry = prod >> 32
	}
	out[len(a)] = uint32(carry)
	return trimLimbs(out)
}

func divModSingle(u []uint32, v uint32) (q []uint32, r uint32) {
	q = make([]uint32, len(u))
	var rem uint64
	d := uint64(v)
	for i := len(u) - 1; i >= 0; i-- {
		cur := (rem << 32) | uint64(u[i])
		q[i] = uint32(cur / d)
		rem = cur % d
	}
	return trimLimbs(q), uint32(rem)
}

func shlBits(a []uint32, shift uint) []uint32 {
	if len(a) == 0 {
		return nil
	}
	if shift == 0 {
		cp := make([]uint32, len(a))
		copy(cp, a)
		return cp
	}
	out := make([]uint32, len(a)+1)
	var carry uint32
	rshift := 32 - shift
	for i := 0; i < len(a); i++ {
		out[i] = (a[i] << shift) | carry
		carry = a[i] >> rshift
	}
	out[len(a)] = carry
	return trimLimbs(out)
}

func shrBits(a []uint32, shift uint) []uint32 {
	if len(a) == 0 || shift == 0 {
		return trimLimbs(a)
	}
	out := make([]uint32, len(a))
	var carry uint32
	lshift := 32 - shift
	for i := len(a) - 1; i >= 0; i-- {
		out[i] = (a[i] >> shift) | carry
		carry = a[i] << lshift
	}
	return trimLimbs(out)
}

// divModAbs implements Knuth TAOCP Vol. 2 §4.3.1 Algorithm D over base-2^32 limbs.
func divModAbs(u, v []uint32) (q, r []uint32) {
	u = trimLimbs(u)
	v = trimLimbs(v)
	if cmpAbs(u, v) < 0 {
		cp := make([]uint32, len(u))
		copy(cp, u)
		return nil, cp
	}
	if len(v) == 1 {
		qq, rr := divModSingle(u, v[0])
		if rr == 0 {
			return qq, nil
		}
		return qq, []uint32{rr}
	}

	n := len(v)
	m := len(u) - n

	// D1: Normalize so MSB of vn[n-1] is set.
	shift := leadingZeros32(v[n-1])
	vn := shlBits(v, shift)
	unRaw := shlBits(u, shift)
	un := make([]uint32, m+n+1)
	copy(un, unRaw)
	q = make([]uint32, m+1)

	vn1 := uint64(vn[n-1])
	vn2 := uint64(vn[n-2])

	// D2..D7: Loop over quotient limbs j = m .. 0.
	for j := m; j >= 0; j-- {
		num := (uint64(un[j+n]) << 32) | uint64(un[j+n-1])
		qhat := num / vn1
		rhat := num % vn1
		for qhat >= (uint64(1)<<32) || qhat*vn2 > (rhat<<32)|uint64(un[j+n-2]) {
			qhat--
			rhat += vn1
			if rhat >= (uint64(1) << 32) {
				break
			}
		}

		// D4: Multiply and subtract un[j..j+n] -= qhat * vn[0..n-1].
		var mulCarry uint64
		var subBorrow uint64
		for i := 0; i < n; i++ {
			prod := qhat*uint64(vn[i]) + mulCarry
			lo := prod & 0xFFFFFFFF
			mulCarry = prod >> 32
			cur := uint64(un[j+i])
			need := lo + subBorrow
			if cur >= need {
				un[j+i] = uint32(cur - need)
				subBorrow = 0
			} else {
				un[j+i] = uint32((cur + (uint64(1) << 32)) - need)
				subBorrow = 1
			}
		}
		curTop := uint64(un[j+n])
		needTop := mulCarry + subBorrow
		negative := false
		if curTop >= needTop {
			un[j+n] = uint32(curTop - needTop)
		} else {
			un[j+n] = uint32((curTop + (uint64(1) << 32)) - needTop)
			negative = true
		}

		// D6: Rare add-back if qhat was 1 too large.
		if negative {
			qhat--
			var addCarry uint64
			for i := 0; i < n; i++ {
				sum := uint64(un[j+i]) + uint64(vn[i]) + addCarry
				un[j+i] = uint32(sum)
				addCarry = sum >> 32
			}
			un[j+n] = uint32(uint64(un[j+n]) + addCarry)
		}
		q[j] = uint32(qhat)
	}

	return trimLimbs(q), shrBits(trimLimbs(un[:n]), shift)
}

// ---------- Signed BigInt API ----------

func Cmp(a, b *BigInt) int {
	if a.IsZero() && b.IsZero() {
		return 0
	}
	if a.neg != b.neg {
		if a.neg {
			return -1
		}
		return 1
	}
	c := cmpAbs(a.limbs, b.limbs)
	if a.neg {
		return -c
	}
	return c
}

func Add(a, b *BigInt) *BigInt {
	if a.IsZero() {
		return b.Clone()
	}
	if b.IsZero() {
		return a.Clone()
	}
	if a.neg == b.neg {
		return makeInt(a.neg, addAbs(a.limbs, b.limbs))
	}
	c := cmpAbs(a.limbs, b.limbs)
	if c == 0 {
		return Zero()
	}
	if c > 0 {
		return makeInt(a.neg, subAbs(a.limbs, b.limbs))
	}
	return makeInt(b.neg, subAbs(b.limbs, a.limbs))
}

func Sub(a, b *BigInt) *BigInt {
	return Add(a, b.Neg())
}

func Mul(a, b *BigInt) *BigInt {
	if a.IsZero() || b.IsZero() {
		return Zero()
	}
	return makeInt(a.neg != b.neg, mulAbs(a.limbs, b.limbs))
}

// TDivMod computes truncated-toward-zero division (A = q*B + r, sign of r matches A).
func TDivMod(a, b *BigInt) (*BigInt, *BigInt, error) {
	if b.IsZero() {
		return nil, nil, errors.New("bigintx: division by zero")
	}
	if a.IsZero() {
		return Zero(), Zero(), nil
	}
	ql, rl := divModAbs(a.limbs, b.limbs)
	q := makeInt(a.neg != b.neg, ql)
	r := makeInt(a.neg, rl)
	return q, r, nil
}

// DivMod computes Euclidean division (A = q*B + r with 0 <= r < |B|).
func DivMod(a, b *BigInt) (*BigInt, *BigInt, error) {
	q, r, err := TDivMod(a, b)
	if err != nil {
		return nil, nil, err
	}
	if r.neg {
		if b.neg {
			q = Add(q, One())
			r = Sub(r, b)
		} else {
			q = Sub(q, One())
			r = Add(r, b)
		}
	}
	return q, r, nil
}

// Mod returns the Euclidean non-negative remainder a mod m (0 <= r < |m|).
func Mod(a, m *BigInt) (*BigInt, error) {
	_, r, err := DivMod(a, m)
	return r, err
}

// Shl shifts a left by n bits.
func Shl(a *BigInt, n int) *BigInt {
	if a.IsZero() || n <= 0 {
		return a.Clone()
	}
	limbShift := n / 32
	bitShift := uint(n % 32)
	shifted := shlBits(a.limbs, bitShift)
	return makeInt(a.neg, shiftLimbs(shifted, limbShift))
}

// GCD returns non-negative gcd(|a|, |b|).
func GCD(a, b *BigInt) *BigInt {
	x := a.Abs()
	y := b.Abs()
	for !y.IsZero() {
		_, rem := divModAbs(x.limbs, y.limbs)
		x = y
		y = makeInt(false, rem)
	}
	return x
}

// ExtGCD computes (g, x, y) with g = gcd(|a|, |b|) >= 0 and a*x + b*y = g.
func ExtGCD(a, b *BigInt) (g, x, y *BigInt) {
	if a.IsZero() && b.IsZero() {
		return Zero(), Zero(), Zero()
	}
	oldR, r := a.Abs(), b.Abs()
	oldS, s := One(), Zero()
	oldT, t := Zero(), One()
	for !r.IsZero() {
		ql, rl := divModAbs(oldR.limbs, r.limbs)
		q := makeInt(false, ql)
		oldR, r = r, makeInt(false, rl)
		oldS, s = s, Sub(oldS, Mul(q, s))
		oldT, t = t, Sub(oldT, Mul(q, t))
	}
	if a.neg {
		oldS = oldS.Neg()
	}
	if b.neg {
		oldT = oldT.Neg()
	}
	return oldR, oldS, oldT
}

// ModInv computes unique x in [0, m-1] such that (a * x) mod m == 1.
func ModInv(a, m *BigInt) (*BigInt, error) {
	if m.Sign() <= 0 {
		return nil, errors.New("bigintx: modulus must be positive")
	}
	if Cmp(m, One()) == 0 {
		return Zero(), nil
	}
	g, x, _ := ExtGCD(a, m)
	if Cmp(g, One()) != 0 {
		return nil, errors.New("bigintx: modular inverse does not exist (not coprime)")
	}
	return Mod(x, m)
}

// PowMod computes Euclidean residue base^exp mod mod in [0, mod-1].
func PowMod(base, exp, mod *BigInt) (*BigInt, error) {
	if exp.neg {
		return nil, errors.New("bigintx: negative exponent in powmod")
	}
	if mod.Sign() <= 0 {
		return nil, errors.New("bigintx: non-positive modulus in powmod")
	}
	if Cmp(mod, One()) == 0 {
		return Zero(), nil
	}
	result := One()
	b, err := Mod(base, mod)
	if err != nil {
		return nil, err
	}
	blen := exp.BitLen()
	for i := 0; i < blen; i++ {
		if exp.Bit(i) == 1 {
			_, rem := divModAbs(mulAbs(result.limbs, b.limbs), mod.limbs)
			result = makeInt(false, rem)
		}
		_, rem := divModAbs(mulAbs(b.limbs, b.limbs), mod.limbs)
		b = makeInt(false, rem)
	}
	return result, nil
}

// ---------- Parse & Format (Base 10 & Base 16) ----------

func hexNibble(b byte) (uint32, bool) {
	switch {
	case b >= '0' && b <= '9':
		return uint32(b - '0'), true
	case b >= 'a' && b <= 'f':
		return uint32(b-'a') + 10, true
	case b >= 'A' && b <= 'F':
		return uint32(b-'A') + 10, true
	default:
		return 0, false
	}
}

// Parse parses optional '-' followed by decimal [0-9]+ or hex 0x/0X[0-9a-fA-F]+.
func Parse(s string) (*BigInt, error) {
	if len(s) == 0 {
		return nil, errors.New("bigintx: empty integer string")
	}
	neg := false
	pos := 0
	if s[0] == '-' {
		neg = true
		pos = 1
	}
	if pos >= len(s) {
		return nil, errors.New("bigintx: bare minus sign")
	}
	if pos+2 <= len(s) && s[pos] == '0' && (s[pos+1] == 'x' || s[pos+1] == 'X') {
		pos += 2
		if pos >= len(s) {
			return nil, errors.New("bigintx: empty hex integer")
		}
		// Skip leading zeros
		for pos < len(s) && s[pos] == '0' {
			pos++
		}
		if pos == len(s) {
			return Zero(), nil
		}
		digits := s[pos:]
		numLimbs := (len(digits) + 7) / 8
		limbs := make([]uint32, numLimbs)
		for i := 0; i < len(digits); i++ {
			d, ok := hexNibble(digits[len(digits)-1-i])
			if !ok {
				return nil, errors.New("bigintx: invalid hex digit in " + s)
			}
			limbs[i>>3] |= d << uint((i&7)*4)
		}
		return makeInt(neg, limbs), nil
	}

	// Base 10 chunked parsing (9 decimal digits per multiply by 10^9).
	var limbs []uint32
	for pos < len(s) {
		end := pos + 9
		if end > len(s) {
			end = len(s)
		}
		var chunk uint32
		mul := uint32(1)
		for i := pos; i < end; i++ {
			b := s[i]
			if b < '0' || b > '9' {
				return nil, errors.New("bigintx: invalid decimal digit in " + s)
			}
			chunk = chunk*10 + uint32(b-'0')
			mul *= 10
		}
		if len(limbs) == 0 {
			if chunk != 0 {
				limbs = []uint32{chunk}
			}
		} else {
			limbs = mulAddSmall(limbs, mul, chunk)
		}
		pos = end
	}
	return makeInt(neg, limbs), nil
}

// String formats a in canonical base-10 (never "-0").
func (a *BigInt) String() string {
	if a.IsZero() {
		return "0"
	}
	cur := make([]uint32, len(a.limbs))
	copy(cur, a.limbs)
	var chunks []uint32
	for len(cur) > 0 {
		var rem uint32
		cur, rem = divModSingle(cur, 1_000_000_000)
		chunks = append(chunks, rem)
	}
	out := make([]byte, 0, len(chunks)*9+1)
	if a.neg {
		out = append(out, '-')
	}
	// Highest chunk without leading zeros
	out = coreio.AppendUintDecimal(out, uint64(chunks[len(chunks)-1]))
	var pad [9]byte
	for i := len(chunks) - 2; i >= 0; i-- {
		v := chunks[i]
		for d := 8; d >= 0; d-- {
			pad[d] = byte('0' + v%10)
			v /= 10
		}
		out = append(out, pad[:]...)
	}
	return string(out)
}

var hexLowerDigits = [16]byte{'0', '1', '2', '3', '4', '5', '6', '7', '8', '9', 'a', 'b', 'c', 'd', 'e', 'f'}

// HexString formats a as canonical lowercase 0x... (0x0 for zero, -0x... for negative).
func (a *BigInt) HexString() string {
	if a.IsZero() {
		return "0x0"
	}
	out := make([]byte, 0, len(a.limbs)*8+3)
	if a.neg {
		out = append(out, '-')
	}
	out = append(out, '0', 'x')
	top := a.limbs[len(a.limbs)-1]
	started := false
	for shift := 28; shift >= 0; shift -= 4 {
		nib := (top >> uint(shift)) & 0xF
		if nib != 0 || started {
			out = append(out, hexLowerDigits[nib])
			started = true
		}
	}
	for i := len(a.limbs) - 2; i >= 0; i-- {
		w := a.limbs[i]
		for shift := 28; shift >= 0; shift -= 4 {
			out = append(out, hexLowerDigits[(w>>uint(shift))&0xF])
		}
	}
	return string(out)
}

// ---------- Exact Reduced Rational (Rat) ----------

type Rat struct {
	Num *BigInt
	Den *BigInt
}

func NewRat(num, den *BigInt) (*Rat, error) {
	if den.IsZero() {
		return nil, errors.New("bigintx: rational zero denominator")
	}
	if num.IsZero() {
		return &Rat{Num: Zero(), Den: One()}, nil
	}
	n := num.Clone()
	d := den.Clone()
	if d.neg {
		n = n.Neg()
		d = d.Neg()
	}
	g := GCD(n, d)
	if Cmp(g, One()) > 0 {
		nq, _ := divModAbs(n.limbs, g.limbs)
		dq, _ := divModAbs(d.limbs, g.limbs)
		n = makeInt(n.neg, nq)
		d = makeInt(false, dq)
	}
	return &Rat{Num: n, Den: d}, nil
}

func ParseRat(s string) (*Rat, error) {
	slash := coreio.IndexByteString(s, '/')
	if slash < 0 {
		n, err := Parse(s)
		if err != nil {
			return nil, err
		}
		return NewRat(n, One())
	}
	if coreio.IndexByteString(s[slash+1:], '/') >= 0 {
		return nil, errors.New("bigintx: malformed rational (multiple '/')")
	}
	n, err := Parse(s[:slash])
	if err != nil {
		return nil, err
	}
	d, err := Parse(s[slash+1:])
	if err != nil {
		return nil, err
	}
	return NewRat(n, d)
}

func RatAdd(a, b *Rat) (*Rat, error) {
	return NewRat(Add(Mul(a.Num, b.Den), Mul(b.Num, a.Den)), Mul(a.Den, b.Den))
}

func RatSub(a, b *Rat) (*Rat, error) {
	return NewRat(Sub(Mul(a.Num, b.Den), Mul(b.Num, a.Den)), Mul(a.Den, b.Den))
}

func RatMul(a, b *Rat) (*Rat, error) {
	return NewRat(Mul(a.Num, b.Num), Mul(a.Den, b.Den))
}

func RatDiv(a, b *Rat) (*Rat, error) {
	if b.Num.IsZero() {
		return nil, errors.New("bigintx: rational division by zero")
	}
	return NewRat(Mul(a.Num, b.Den), Mul(a.Den, b.Num))
}

func (r *Rat) Format(hex bool) string {
	if hex {
		return r.Num.HexString() + "/" + r.Den.HexString()
	}
	return r.Num.String() + "/" + r.Den.String()
}
