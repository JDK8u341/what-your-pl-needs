package jsonx

import "github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"

// decInt represents an arbitrary-length signed base-10 integer without int64 overflow.
// Invariant: digits has no leading zeros; zero is always {neg: false, digits: "0"}.
type decInt struct {
	neg    bool
	digits string
}

func makeDecInt(neg bool, raw string) decInt {
	i := 0
	for i < len(raw) && raw[i] == '0' {
		i++
	}
	if i == len(raw) {
		return decInt{neg: false, digits: "0"}
	}
	return decInt{neg: neg, digits: raw[i:]}
}

func decIntFromInt64(n int64) decInt {
	if n == 0 {
		return decInt{neg: false, digits: "0"}
	}
	if n < 0 {
		u := uint64(-(n + 1)) + 1
		return decInt{neg: true, digits: coreio.FormatUintDecimal(u)}
	}
	return decInt{neg: false, digits: coreio.FormatUintDecimal(uint64(n))}
}

func decIntCmpAbs(a, b string) int {
	if len(a) != len(b) {
		if len(a) < len(b) {
			return -1
		}
		return 1
	}
	return coreio.CompareStrings(a, b)
}

func decIntAddAbs(a, b string) string {
	ia, ib := len(a)-1, len(b)-1
	maxLen := len(a)
	if len(b) > maxLen {
		maxLen = len(b)
	}
	out := make([]byte, maxLen+1)
	k := maxLen
	carry := byte(0)
	for ia >= 0 || ib >= 0 || carry > 0 {
		sum := carry
		if ia >= 0 {
			sum += a[ia] - '0'
			ia--
		}
		if ib >= 0 {
			sum += b[ib] - '0'
			ib--
		}
		if sum >= 10 {
			out[k] = '0' + (sum - 10)
			carry = 1
		} else {
			out[k] = '0' + sum
			carry = 0
		}
		k--
	}
	return string(out[k+1:])
}

// decIntSubAbs computes a - b assuming decIntCmpAbs(a, b) >= 0.
func decIntSubAbs(a, b string) string {
	ia, ib := len(a)-1, len(b)-1
	out := make([]byte, len(a))
	k := len(a) - 1
	borrow := int(0)
	for ia >= 0 {
		da := int(a[ia]-'0') - borrow
		ia--
		db := 0
		if ib >= 0 {
			db = int(b[ib] - '0')
			ib--
		}
		if da < db {
			da += 10
			borrow = 1
		} else {
			borrow = 0
		}
		out[k] = byte('0' + (da - db))
		k--
	}
	start := 0
	for start < len(out)-1 && out[start] == '0' {
		start++
	}
	return string(out[start:])
}

func decIntAdd(a, b decInt) decInt {
	if a.digits == "0" {
		return b
	}
	if b.digits == "0" {
		return a
	}
	if a.neg == b.neg {
		return makeDecInt(a.neg, decIntAddAbs(a.digits, b.digits))
	}
	c := decIntCmpAbs(a.digits, b.digits)
	if c == 0 {
		return decInt{neg: false, digits: "0"}
	}
	if c > 0 {
		return makeDecInt(a.neg, decIntSubAbs(a.digits, b.digits))
	}
	return makeDecInt(b.neg, decIntSubAbs(b.digits, a.digits))
}

func decIntSub(a, b decInt) decInt {
	if b.digits == "0" {
		return a
	}
	return decIntAdd(a, decInt{neg: !b.neg, digits: b.digits})
}

func decIntCmp(a, b decInt) int {
	if a.digits == "0" && b.digits == "0" {
		return 0
	}
	if a.neg != b.neg {
		if a.neg {
			return -1
		}
		return 1
	}
	c := decIntCmpAbs(a.digits, b.digits)
	if a.neg {
		return -c
	}
	return c
}

// ExactDecimal represents any valid RFC 8259 JSON number with exact arbitrary-precision
// mantissa digits and arbitrary-length signed base-10 exponent (zero float64/int64 overflow).
// Canonical form:
//   - Zero: Neg=false, Sig="0", Exp=0
//   - Non-zero: (-1)^Neg * Sig * 10^Exp with no leading or trailing '0' in Sig.
type ExactDecimal struct {
	Neg bool
	Sig string
	exp decInt
}

// ParseExactDecimal parses a valid RFC 8259 JSON numeric lexeme into canonical ExactDecimal form.
func ParseExactDecimal(raw string) ExactDecimal {
	pos := 0
	neg := false
	if pos < len(raw) && raw[pos] == '-' {
		neg = true
		pos++
	}

	digits := make([]byte, 0, len(raw))
	var fracLen int64
	inFrac := false
	for pos < len(raw) {
		c := raw[pos]
		if c == '.' {
			inFrac = true
			pos++
			continue
		}
		if c == 'e' || c == 'E' {
			pos++
			break
		}
		digits = append(digits, c)
		if inFrac {
			fracLen++
		}
		pos++
	}

	// Strip leading zeros first; any representation of zero (even 0e9223372036854775808 or -0.0)
	// normalizes immediately to canonical zero.
	lo := 0
	for lo < len(digits) && digits[lo] == '0' {
		lo++
	}
	if lo == len(digits) {
		return ExactDecimal{Neg: false, Sig: "0", exp: decInt{neg: false, digits: "0"}}
	}
	digits = digits[lo:]

	// Strip trailing zeros and count exponent shift.
	hi := len(digits)
	var trailingZeros int64
	for hi > 0 && digits[hi-1] == '0' {
		hi--
		trailingZeros++
	}
	sig := string(digits[:hi])

	expVal := decInt{neg: false, digits: "0"}
	if pos < len(raw) {
		expNeg := false
		if raw[pos] == '+' {
			pos++
		} else if raw[pos] == '-' {
			expNeg = true
			pos++
		}
		expVal = makeDecInt(expNeg, raw[pos:])
	}

	delta := trailingZeros - fracLen
	if delta != 0 {
		expVal = decIntAdd(expVal, decIntFromInt64(delta))
	}
	return ExactDecimal{Neg: neg, Sig: sig, exp: expVal}
}

func (d ExactDecimal) IsZero() bool { return d.Sig == "0" }

func (d ExactDecimal) Sign() int {
	if d.IsZero() {
		return 0
	}
	if d.Neg {
		return -1
	}
	return 1
}

// IsInteger reports whether d is mathematically an exact integer (even beyond 2^53 or 2^64).
func (d ExactDecimal) IsInteger() bool {
	if d.IsZero() {
		return true
	}
	return !d.exp.neg
}

// CanonicalString returns a unique canonical string representation of d so that
// two JSON numbers have the same CanonicalString iff they are mathematically equal.
func (d ExactDecimal) CanonicalString() string {
	if d.IsZero() {
		return "0"
	}
	out := make([]byte, 0, len(d.Sig)+len(d.exp.digits)+3)
	if d.Neg {
		out = append(out, '-')
	}
	out = append(out, d.Sig...)
	if d.exp.digits != "0" {
		out = append(out, 'e')
		if d.exp.neg {
			out = append(out, '-')
		}
		out = append(out, d.exp.digits...)
	}
	return string(out)
}

// order returns exact floor(log10(|d|)) = d.exp + (len(d.Sig) - 1) for non-zero d.
func (d ExactDecimal) order() decInt {
	if len(d.Sig) <= 1 {
		return d.exp
	}
	return decIntAdd(d.exp, decIntFromInt64(int64(len(d.Sig)-1)))
}

// CompareExactDecimal compares two canonical ExactDecimals with exact mathematical ordering.
func CompareExactDecimal(a, b ExactDecimal) int {
	sa, sb := a.Sign(), b.Sign()
	if sa != sb {
		if sa < sb {
			return -1
		}
		return 1
	}
	if sa == 0 {
		return 0
	}
	// Same non-zero sign: compare magnitudes via order of magnitude, then lexicographic Sig.
	c := decIntCmp(a.order(), b.order())
	if c == 0 {
		c = coreio.CompareStrings(a.Sig, b.Sig)
	}
	if a.Neg {
		return -c
	}
	return c
}

// CompareDecimal compares two RFC 8259 JSON numeric lexemes with exact arbitrary precision.
func CompareDecimal(rawA, rawB string) int {
	if rawA == rawB {
		return 0
	}
	return CompareExactDecimal(ParseExactDecimal(rawA), ParseExactDecimal(rawB))
}

// EqualDecimal reports whether two RFC 8259 JSON numeric lexemes represent the exact same real number.
func EqualDecimal(rawA, rawB string) bool {
	if rawA == rawB {
		return true
	}
	a := ParseExactDecimal(rawA)
	b := ParseExactDecimal(rawB)
	return a.Neg == b.Neg && a.Sig == b.Sig && a.exp.neg == b.exp.neg && a.exp.digits == b.exp.digits
}

// mulModU64 computes (a * b) % m without uint64 overflow for any m > 0.
func mulModU64(a, b, m uint64) uint64 {
	a %= m
	b %= m
	var res uint64
	for b > 0 {
		if (b & 1) != 0 {
			if res >= m-a {
				res -= m - a
			} else {
				res += a
			}
		}
		if a >= m-a {
			a -= m - a
		} else {
			a += a
		}
		b >>= 1
	}
	return res
}

func powModU64(base, exp, m uint64) uint64 {
	res := uint64(1) % m
	b := base % m
	for exp > 0 {
		if (exp & 1) != 0 {
			res = mulModU64(res, b, m)
		}
		b = mulModU64(b, b, m)
		exp >>= 1
	}
	return res
}

// decStrModU64 computes base-10 integer s modulo m (requires 0 < m < 10^18).
func decStrModU64(s string, m uint64) uint64 {
	var r uint64
	for i := 0; i < len(s); i++ {
		r = (r*10 + uint64(s[i]-'0')) % m
	}
	return r
}

// pow10ModDecExp computes 10^expDigits mod m for arbitrary-length non-negative decimal exponent.
func pow10ModDecExp(expDigits string, m uint64) uint64 {
	if m == 1 {
		return 0
	}
	res := uint64(1)
	base := uint64(10) % m
	for i := 0; i < len(expDigits); i++ {
		d := uint64(expDigits[i] - '0')
		res = powModU64(res, 10, m)
		if d > 0 {
			res = mulModU64(res, powModU64(base, d, m), m)
		}
	}
	return res
}

func decIntAddMod(a, b, m string) string {
	s := decIntAddAbs(a, b)
	if decIntCmpAbs(s, m) >= 0 {
		s = decIntSubAbs(s, m)
	}
	return s
}

func decIntModAbs(a, m string) string {
	if a == "0" || decIntCmpAbs(a, m) < 0 {
		return a
	}
	rem := "0"
	for i := 0; i < len(a); i++ {
		c := a[i]
		if rem == "0" {
			if c != '0' {
				rem = string(c)
			}
		} else {
			rem += string(c)
		}
		for decIntCmpAbs(rem, m) >= 0 {
			rem = decIntSubAbs(rem, m)
		}
	}
	return rem
}

func decIntMulMod(a, b, m string) string {
	if a == "0" || b == "0" {
		return "0"
	}
	var mults [10]string
	mults[0] = "0"
	for k := 1; k <= 9; k++ {
		mults[k] = decIntAddMod(mults[k-1], a, m)
	}
	res := "0"
	for i := 0; i < len(b); i++ {
		if res != "0" {
			res = decIntModAbs(res+"0", m)
		}
		d := b[i] - '0'
		if d != 0 {
			res = decIntAddMod(res, mults[d], m)
		}
	}
	return res
}

func decIntPow10Mod(expDigits, m string) string {
	if m == "1" {
		return "0"
	}
	ten := decIntModAbs("10", m)
	var pow10d [10]string
	pow10d[0] = "1"
	for k := 1; k <= 9; k++ {
		pow10d[k] = decIntMulMod(pow10d[k-1], ten, m)
	}
	res := "1"
	for i := 0; i < len(expDigits); i++ {
		r2 := decIntMulMod(res, res, m)
		r4 := decIntMulMod(r2, r2, m)
		r8 := decIntMulMod(r4, r4, m)
		res = decIntMulMod(r8, r2, m)
		d := expDigits[i] - '0'
		if d != 0 {
			res = decIntMulMod(res, pow10d[d], m)
		}
	}
	return res
}

// IsMultipleOfDecimal reports whether instRaw is an exact integer multiple of multRaw (multRaw > 0).
// Handles arbitrary precision and huge exponents (e.g. 1e400, 1e9223372036854775808) cleanly.
func IsMultipleOfDecimal(instRaw, multRaw string) bool {
	a := ParseExactDecimal(instRaw)
	b := ParseExactDecimal(multRaw)
	if b.Sign() <= 0 {
		return false
	}
	if a.IsZero() {
		return true
	}
	diff := decIntSub(a.exp, b.exp)
	// Because trailing zeros are stripped from a.Sig and b.Sig, a.Sig is not divisible by 10.
	// Hence if a.exp < b.exp, (a.Sig / b.Sig) * 10^(a.exp - b.exp) can never be an integer.
	if diff.neg {
		return false
	}
	// Fast exact modular test when divisor mantissa fits in < 10^18.
	if len(b.Sig) <= 18 {
		vb, ok := coreio.ParseUint64(b.Sig)
		if ok && vb > 0 {
			remA := decStrModU64(a.Sig, vb)
			if remA == 0 {
				return true
			}
			p10 := pow10ModDecExp(diff.digits, vb)
			return mulModU64(remA, p10, vb) == 0
		}
	}
	// Exact arbitrary-precision fallback for divisor mantissas > 18 digits.
	remA := decIntModAbs(a.Sig, b.Sig)
	if remA == "0" {
		return true
	}
	p10 := decIntPow10Mod(diff.digits, b.Sig)
	return decIntMulMod(remA, p10, b.Sig) == "0"
}
