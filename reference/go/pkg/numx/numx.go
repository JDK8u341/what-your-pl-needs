package numx

import (
	"errors"
	"math"
	"strconv"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/sortx"
)

// OnlineStats computes numerically stable shifted-origin Welford online mean/variance
// and Neumaier-improved Kahan compensated summation in a single pass.
type OnlineStats struct {
	N           uint64
	sum         float64
	comp        float64
	origin      float64
	shiftedMean float64
	meanComp    float64
	M2          float64
	m2Comp      float64
	Mean        float64
	Min         float64
	Max         float64
}

// NewOnlineStats creates a fresh OnlineStats accumulator.
func NewOnlineStats() *OnlineStats {
	return &OnlineStats{
		Min: math.Inf(1),
		Max: math.Inf(-1),
	}
}

func neumaierAdd(sum, comp, x float64) (float64, float64) {
	t := sum + x
	if math.Abs(sum) >= math.Abs(x) {
		comp += (sum - t) + x
	} else {
		comp += (x - t) + sum
	}
	return t, comp
}

// Update incorporates a finite float64 observation x.
func (s *OnlineStats) Update(x float64) {
	s.N++

	// Neumaier compensated summation (accurate for both large+small and small+large streams).
	s.sum, s.comp = neumaierAdd(s.sum, s.comp, x)

	// Translation-invariant shifted Welford online variance (eliminates catastrophic
	// cancellation AND high-offset mean-rounding drift at 1e9+ offsets).
	if s.N == 1 {
		s.origin = x
		s.shiftedMean = 0
		s.meanComp = 0
		s.M2 = 0
		s.m2Comp = 0
	} else {
		u := x - s.origin
		if math.IsInf(u, 0) {
			// Fallback only for extreme >1e308 spans where x - origin overflows float64.
			delta := x - s.Mean
			meanStep := delta / float64(s.N)
			s.Mean += meanStep
			delta2 := x - s.Mean
			s.M2, s.m2Comp = neumaierAdd(s.M2, s.m2Comp, delta*delta2)
		} else {
			curShifted := s.shiftedMean + s.meanComp
			delta := u - curShifted
			s.shiftedMean, s.meanComp = neumaierAdd(s.shiftedMean, s.meanComp, delta/float64(s.N))
			delta2 := u - (s.shiftedMean + s.meanComp)
			s.M2, s.m2Comp = neumaierAdd(s.M2, s.m2Comp, delta*delta2)
		}
	}

	s.Mean = s.Sum() / float64(s.N)

	if x < s.Min {
		s.Min = x
	}
	if x > s.Max {
		s.Max = x
	}
}

// Sum returns the compensated total sum.
func (s *OnlineStats) Sum() float64 {
	return s.sum + s.comp
}

// Variance returns the unbiased sample variance M2 / (n - 1), or 0 when n <= 1.
func (s *OnlineStats) Variance() float64 {
	if s.N <= 1 {
		return 0
	}
	v := (s.M2 + s.m2Comp) / float64(s.N-1)
	if v < 0 {
		return 0
	}
	return v
}

// StdDev returns sqrt(Variance()).
func (s *OnlineStats) StdDev() float64 {
	return math.Sqrt(s.Variance())
}

// SortFloats sorts vals ascending using clean-room stable merge sort (pkg/sortx).
func SortFloats(vals []float64) {
	sortx.SortStable(vals, sortx.CompareFloatGeneral)
}

// QuantileSorted computes the linear-interpolated quantile p in [0, 1] over an already sorted slice.
func QuantileSorted(sorted []float64, p float64) float64 {
	n := len(sorted)
	if n == 0 {
		return 0
	}
	if n == 1 {
		return sorted[0]
	}
	idx := p * float64(n-1)
	lo := int(math.Floor(idx))
	hi := int(math.Ceil(idx))
	if lo < 0 {
		lo = 0
	}
	if hi >= n {
		hi = n - 1
	}
	if lo == hi {
		return sorted[lo]
	}
	frac := idx - float64(lo)
	return sorted[lo] + frac*(sorted[hi]-sorted[lo])
}

// ParseFloatStrict parses a finite or special IEEE-754 float64 string.
// Rejects Go underscore literals and hex floats.
func ParseFloatStrict(raw string) (val float64, isNaN bool, isInf bool, err error) {
	s := coreio.TrimASCIIWhitespace(raw)
	if len(s) == 0 {
		return 0, false, false, errors.New("empty numeric value")
	}
	lower := coreio.ToLowerASCII(s)
	switch lower {
	case "nan", "+nan", "-nan":
		return math.NaN(), true, false, nil
	case "inf", "+inf", "infinity", "+infinity":
		return math.Inf(1), false, true, nil
	case "-inf", "-infinity":
		return math.Inf(-1), false, true, nil
	}
	for i := 0; i < len(lower); i++ {
		if lower[i] == '_' || lower[i] == 'x' {
			return 0, false, false, errors.New("invalid float syntax: " + s)
		}
	}
	v, perr := strconv.ParseFloat(s, 64)
	if perr != nil {
		if math.IsInf(v, 0) {
			return v, false, true, nil
		}
		return 0, false, false, errors.New("invalid float: " + s)
	}
	if math.IsNaN(v) {
		return v, true, false, nil
	}
	if math.IsInf(v, 0) {
		return v, false, true, nil
	}
	return v, false, false, nil
}

// FormatStatFloat formats a float with 15 significant digits and normalizes -0.0 to 0.
func FormatStatFloat(v float64) string {
	if v == 0 {
		v = 0
	}
	return strconv.FormatFloat(v, 'g', 15, 64)
}

// Decimal64 represents an exact base-10 scaled 64-bit signed integer value (value = Scaled / 10^Scale).
type Decimal64 struct {
	Scaled int64
	Scale  int
}

var pow10Table = [7]uint64{1, 10, 100, 1000, 10000, 100000, 1000000}

// ParseDecimal64 strictly parses a fixed-scale decimal with 0 <= scale <= 6.
// Rejects scientific notation, excess fractional digits, missing integer digits, and int64 overflow.
func ParseDecimal64(raw string, scale int) (Decimal64, error) {
	if scale < 0 || scale > 6 {
		return Decimal64{}, errors.New("decimal scale out of range [0..6]")
	}
	s := coreio.TrimASCIIWhitespace(raw)
	if len(s) == 0 {
		return Decimal64{}, errors.New("empty decimal string")
	}

	neg := false
	pos := 0
	if s[0] == '-' {
		neg = true
		pos = 1
	} else if s[0] == '+' {
		pos = 1
	}
	if pos >= len(s) {
		return Decimal64{}, errors.New("invalid decimal: " + s)
	}

	const maxInt64 = uint64(1<<63 - 1)
	const minInt64Abs = uint64(1 << 63)
	limit := maxInt64
	if neg {
		limit = minInt64Abs
	}

	intDigits := 0
	var intVal uint64
	for pos < len(s) && s[pos] >= '0' && s[pos] <= '9' {
		d := uint64(s[pos] - '0')
		if intVal > limit/10 || intVal*10 > limit-d {
			return Decimal64{}, errors.New("decimal integer overflow: " + s)
		}
		intVal = intVal*10 + d
		intDigits++
		pos++
	}
	if intDigits == 0 {
		return Decimal64{}, errors.New("missing integer digits in decimal: " + s)
	}

	var fracVal uint64
	fracDigits := 0
	if pos < len(s) {
		if s[pos] != '.' {
			return Decimal64{}, errors.New("unexpected character in decimal: " + s)
		}
		pos++
		for pos < len(s) {
			c := s[pos]
			if c < '0' || c > '9' {
				return Decimal64{}, errors.New("invalid fractional character in decimal: " + s)
			}
			fracDigits++
			if fracDigits > scale {
				return Decimal64{}, errors.New("too many fractional digits for scale: " + s)
			}
			fracVal = fracVal*10 + uint64(c-'0')
			pos++
		}
	}

	// Pad remaining fractional digits with trailing zeros.
	for fracDigits < scale {
		fracVal *= 10
		fracDigits++
	}

	mult := pow10Table[scale]
	if intVal > limit/mult {
		return Decimal64{}, errors.New("decimal scaled overflow: " + s)
	}
	scaledU := intVal * mult
	if scaledU > limit-fracVal {
		return Decimal64{}, errors.New("decimal scaled overflow: " + s)
	}
	scaledU += fracVal

	var scaled int64
	if neg {
		if scaledU == minInt64Abs {
			scaled = -1 << 63
		} else {
			scaled = -int64(scaledU)
		}
	} else {
		scaled = int64(scaledU)
	}
	return Decimal64{Scaled: scaled, Scale: scale}, nil
}

// CheckedAdd performs overflow-checked signed 64-bit integer addition.
func CheckedAdd(a, b int64) (int64, error) {
	if b > 0 && a > math.MaxInt64-b {
		return 0, errors.New("signed 64-bit integer overflow on addition")
	}
	if b < 0 && a < math.MinInt64-b {
		return 0, errors.New("signed 64-bit integer underflow on addition")
	}
	return a + b, nil
}

func absToU64(v int64) uint64 {
	if v >= 0 {
		return uint64(v)
	}
	return uint64(-(v+1)) + 1
}

func signedFromU64(neg bool, u uint64) (int64, error) {
	const maxInt64 = uint64(1<<63 - 1)
	const minInt64Abs = uint64(1 << 63)
	if neg {
		if u > minInt64Abs {
			return 0, errors.New("signed 64-bit integer underflow")
		}
		if u == minInt64Abs {
			return math.MinInt64, nil
		}
		return -int64(u), nil
	}
	if u > maxInt64 {
		return 0, errors.New("signed 64-bit integer overflow")
	}
	return int64(u), nil
}

// MulDivHalfEven computes round_half_even(total * bps / denom) in exact integer arithmetic
// without intermediate overflow on total * bps.
func MulDivHalfEven(total int64, bps int64, denom int64) (int64, error) {
	if denom <= 0 || bps < 0 {
		return 0, errors.New("invalid MulDivHalfEven parameters")
	}
	if total == 0 || bps == 0 {
		return 0, nil
	}

	neg := total < 0
	absT := absToU64(total)
	ubps := uint64(bps)
	uden := uint64(denom)

	q0 := absT / uden
	r0 := absT % uden

	// Compute r0 * ubps safely (r0 < uden; for denom=10000 and bps<=100000 this is < 10^9).
	if ubps > 0 && r0 > ^uint64(0)/ubps {
		return 0, errors.New("unsigned 64-bit overflow in remainder multiplication")
	}
	prodR := r0 * ubps
	qAdd := prodR / uden
	rem := prodR % uden

	if ubps > 0 && q0 > ^uint64(0)/ubps {
		return 0, errors.New("unsigned 64-bit overflow in quotient multiplication")
	}
	qMul := q0 * ubps
	if qMul > ^uint64(0)-qAdd {
		return 0, errors.New("unsigned 64-bit overflow in quotient addition")
	}
	qU64 := qMul + qAdd

	twiceRem := rem * 2
	if twiceRem > uden || (twiceRem == uden && (qU64&1) == 1) {
		if qU64 == ^uint64(0) {
			return 0, errors.New("unsigned 64-bit overflow on HALF_EVEN rounding")
		}
		qU64++
	}

	return signedFromU64(neg, qU64)
}

// Format formats Decimal64 with exact Scale fractional digits (no decimal point when Scale == 0).
func (d Decimal64) Format() string {
	return FormatDecimal64(d.Scaled, d.Scale)
}

// FormatDecimal64 formats a scaled int64 value with exact scale fractional digits.
func FormatDecimal64(scaled int64, scale int) string {
	if scale == 0 {
		return coreio.FormatIntDecimal(scaled)
	}
	neg := scaled < 0
	absU := absToU64(scaled)
	mult := pow10Table[scale]
	intPart := absU / mult
	fracPart := absU % mult

	buf := make([]byte, 0, 28)
	if neg {
		buf = append(buf, '-')
	}
	buf = coreio.AppendUintDecimal(buf, intPart)
	buf = append(buf, '.')

	var fracDigits [8]byte
	for i := scale - 1; i >= 0; i-- {
		fracDigits[i] = byte('0' + fracPart%10)
		fracPart /= 10
	}
	buf = append(buf, fracDigits[:scale]...)
	return string(buf)
}
