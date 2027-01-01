package sqlx

import (
	"bytes"
	"errors"
	"math"
	"strconv"
	"strings"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
)

// ColType enumerates SQL column types.
type ColType uint8

const (
	TypeNull ColType = iota
	TypeInteger
	TypeReal
	TypeText
	TypeBoolean
)

func ParseColType(s string) (ColType, error) {
	switch strings.ToUpper(strings.TrimSpace(s)) {
	case "INT", "INTEGER", "BIGINT":
		return TypeInteger, nil
	case "REAL", "FLOAT", "DOUBLE":
		return TypeReal, nil
	case "TEXT", "VARCHAR", "STRING":
		return TypeText, nil
	case "BOOL", "BOOLEAN":
		return TypeBoolean, nil
	default:
		return TypeNull, errors.New("sqlx: unsupported column type: " + s)
	}
}

func (t ColType) String() string {
	switch t {
	case TypeInteger:
		return "INTEGER"
	case TypeReal:
		return "REAL"
	case TypeText:
		return "TEXT"
	case TypeBoolean:
		return "BOOLEAN"
	default:
		return "NULL"
	}
}

// Value represents a dynamically typed SQL runtime value (including NULL).
type Value struct {
	Kind ColType
	I64  int64
	F64  float64
	Str  string
	Bool bool
}

func NullVal() Value            { return Value{Kind: TypeNull} }
func IntVal(v int64) Value      { return Value{Kind: TypeInteger, I64: v} }
func RealVal(v float64) Value   { return Value{Kind: TypeReal, F64: v} }
func TextVal(v string) Value    { return Value{Kind: TypeText, Str: v} }
func BoolVal(v bool) Value      { return Value{Kind: TypeBoolean, Bool: v} }
func (v Value) IsNull() bool    { return v.Kind == TypeNull }

// Row is a slice of typed Values.
type Row []Value

// TriBool implements SQL 3-Valued Logic (TRUE / FALSE / UNKNOWN).
type TriBool uint8

const (
	TriFalse TriBool = iota
	TriTrue
	TriUnknown
)

func TriAnd(a, b TriBool) TriBool {
	if a == TriFalse || b == TriFalse {
		return TriFalse
	}
	if a == TriUnknown || b == TriUnknown {
		return TriUnknown
	}
	return TriTrue
}

func TriOr(a, b TriBool) TriBool {
	if a == TriTrue || b == TriTrue {
		return TriTrue
	}
	if a == TriUnknown || b == TriUnknown {
		return TriUnknown
	}
	return TriFalse
}

func TriNot(a TriBool) TriBool {
	switch a {
	case TriTrue:
		return TriFalse
	case TriFalse:
		return TriTrue
	default:
		return TriUnknown
	}
}

func (t TriBool) ToValue() Value {
	switch t {
	case TriTrue:
		return BoolVal(true)
	case TriFalse:
		return BoolVal(false)
	default:
		return NullVal()
	}
}

func ValueToTri(v Value) TriBool {
	if v.Kind == TypeNull {
		return TriUnknown
	}
	if v.Kind == TypeBoolean {
		if v.Bool {
			return TriTrue
		}
		return TriFalse
	}
	if v.Kind == TypeInteger {
		if v.I64 != 0 {
			return TriTrue
		}
		return TriFalse
	}
	if v.Kind == TypeReal {
		if v.F64 != 0 {
			return TriTrue
		}
		return TriFalse
	}
	if v.Str != "" {
		return TriTrue
	}
	return TriFalse
}

// CompareValues compares two non-NULL SQL values. Returns (-1/0/1, true) or (0, false) if either is NULL or incompatible.
func CompareValues(a, b Value) (int, bool) {
	if a.Kind == TypeNull || b.Kind == TypeNull {
		return 0, false
	}
	if (a.Kind == TypeInteger || a.Kind == TypeReal) && (b.Kind == TypeInteger || b.Kind == TypeReal) {
		if a.Kind == TypeInteger && b.Kind == TypeInteger {
			if a.I64 < b.I64 {
				return -1, true
			}
			if a.I64 > b.I64 {
				return 1, true
			}
			return 0, true
		}
		fa := a.AsFloat()
		fb := b.AsFloat()
		if fa < fb {
			return -1, true
		}
		if fa > fb {
			return 1, true
		}
		return 0, true
	}
	if a.Kind == TypeText && b.Kind == TypeText {
		return coreio.CompareStrings(a.Str, b.Str), true
	}
	if a.Kind == TypeBoolean && b.Kind == TypeBoolean {
		if a.Bool == b.Bool {
			return 0, true
		}
		if !a.Bool && b.Bool {
			return -1, true
		}
		return 1, true
	}
	return 0, false
}

func (v Value) AsFloat() float64 {
	switch v.Kind {
	case TypeInteger:
		return float64(v.I64)
	case TypeReal:
		return v.F64
	case TypeBoolean:
		if v.Bool {
			return 1
		}
		return 0
	default:
		return 0
	}
}

func (v Value) ToJSONValue() *jsonx.Value {
	switch v.Kind {
	case TypeNull:
		return jsonx.Null()
	case TypeInteger:
		return jsonx.IntVal(v.I64)
	case TypeReal:
		if math.IsNaN(v.F64) || math.IsInf(v.F64, 0) {
			return jsonx.Null()
		}
		return jsonx.FloatVal(v.F64)
	case TypeText:
		return jsonx.StringVal(v.Str)
	case TypeBoolean:
		return jsonx.BoolVal(v.Bool)
	default:
		return jsonx.Null()
	}
}

func (v Value) FormatSLT() string {
	switch v.Kind {
	case TypeNull:
		return "NULL"
	case TypeInteger:
		return coreio.FormatIntDecimal(v.I64)
	case TypeReal:
		if v.F64 == 0 {
			return "0"
		}
		return strconv.FormatFloat(v.F64, 'g', -1, 64)
	case TypeText:
		return v.Str
	case TypeBoolean:
		if v.Bool {
			return "true"
		}
		return "false"
	default:
		return "NULL"
	}
}

// EncodeSortableKey encodes a Value into a byte-comparable key preserving order (INTEGER/REAL/TEXT/BOOLEAN).
func EncodeSortableKey(v Value) []byte {
	switch v.Kind {
	case TypeNull:
		return []byte{0x00}
	case TypeBoolean:
		if v.Bool {
			return []byte{0x01, 0x01}
		}
		return []byte{0x01, 0x00}
	case TypeInteger:
		// Map INTEGER and REAL into the same numeric keyspace or integer space:
		var out [9]byte
		out[0] = 0x02
		u := uint64(v.I64) ^ (uint64(1) << 63)
		for i := 0; i < 8; i++ {
			out[1+i] = byte(u >> uint(56-8*i))
		}
		return out[:]
	case TypeReal:
		var out [9]byte
		out[0] = 0x03
		u := math.Float64bits(v.F64)
		if (u & (uint64(1) << 63)) != 0 {
			u = ^u
		} else {
			u ^= uint64(1) << 63
		}
		for i := 0; i < 8; i++ {
			out[1+i] = byte(u >> uint(56-8*i))
		}
		return out[:]
	case TypeText:
		out := make([]byte, 1+len(v.Str))
		out[0] = 0x04
		copy(out[1:], v.Str)
		return out
	default:
		return []byte{0x00}
	}
}

// EncodeHashKey produces a canonical string key for equi-join / GROUP BY hashing (unifying int 5 == float 5.0).
func EncodeHashKey(v Value) string {
	switch v.Kind {
	case TypeNull:
		return "N:"
	case TypeBoolean:
		if v.Bool {
			return "B:1"
		}
		return "B:0"
	case TypeInteger:
		return "I:" + coreio.FormatIntDecimal(v.I64)
	case TypeReal:
		if v.F64 == math.Trunc(v.F64) && v.F64 >= -9e18 && v.F64 <= 9e18 {
			return "I:" + coreio.FormatIntDecimal(int64(v.F64))
		}
		return "R:" + strconv.FormatUint(math.Float64bits(v.F64), 16)
	case TypeText:
		return "T:" + v.Str
	default:
		return "N:"
	}
}

func EncodeRow(r Row) []byte {
	var buf []byte
	buf = append(buf, byte(len(r)), byte(len(r)>>8))
	for _, v := range r {
		buf = append(buf, byte(v.Kind))
		switch v.Kind {
		case TypeNull:
		case TypeBoolean:
			if v.Bool {
				buf = append(buf, 1)
			} else {
				buf = append(buf, 0)
			}
		case TypeInteger:
			var b8 [8]byte
			u := uint64(v.I64)
			for i := 0; i < 8; i++ {
				b8[i] = byte(u >> uint(8*i))
			}
			buf = append(buf, b8[:]...)
		case TypeReal:
			var b8 [8]byte
			u := math.Float64bits(v.F64)
			for i := 0; i < 8; i++ {
				b8[i] = byte(u >> uint(8*i))
			}
			buf = append(buf, b8[:]...)
		case TypeText:
			var b4 [4]byte
			l := uint32(len(v.Str))
			b4[0], b4[1], b4[2], b4[3] = byte(l), byte(l>>8), byte(l>>16), byte(l>>24)
			buf = append(buf, b4[:]...)
			buf = append(buf, v.Str...)
		}
	}
	return buf
}

func DecodeRow(data []byte) (Row, error) {
	if len(data) < 2 {
		return nil, errors.New("sqlx: corrupt row header")
	}
	n := int(data[0]) | (int(data[1]) << 8)
	pos := 2
	r := make(Row, n)
	for i := 0; i < n; i++ {
		if pos >= len(data) {
			return nil, errors.New("sqlx: truncated row")
		}
		k := ColType(data[pos])
		pos++
		switch k {
		case TypeNull:
			r[i] = NullVal()
		case TypeBoolean:
			if pos >= len(data) {
				return nil, errors.New("sqlx: truncated bool")
			}
			r[i] = BoolVal(data[pos] != 0)
			pos++
		case TypeInteger:
			if pos+8 > len(data) {
				return nil, errors.New("sqlx: truncated i64")
			}
			var u uint64
			for b := 0; b < 8; b++ {
				u |= uint64(data[pos+b]) << uint(8*b)
			}
			pos += 8
			r[i] = IntVal(int64(u))
		case TypeReal:
			if pos+8 > len(data) {
				return nil, errors.New("sqlx: truncated f64")
			}
			var u uint64
			for b := 0; b < 8; b++ {
				u |= uint64(data[pos+b]) << uint(8*b)
			}
			pos += 8
			r[i] = RealVal(math.Float64frombits(u))
		case TypeText:
			if pos+4 > len(data) {
				return nil, errors.New("sqlx: truncated text len")
			}
			l := int(uint32(data[pos]) | (uint32(data[pos+1]) << 8) | (uint32(data[pos+2]) << 16) | (uint32(data[pos+3]) << 24))
			pos += 4
			if pos+l > len(data) {
				return nil, errors.New("sqlx: truncated text body")
			}
			r[i] = TextVal(string(data[pos : pos+l]))
			pos += l
		default:
			return nil, errors.New("sqlx: invalid column type tag")
		}
	}
	return r, nil
}

func CoerceToColType(v Value, target ColType) (Value, error) {
	if v.Kind == TypeNull {
		return NullVal(), nil
	}
	if v.Kind == target {
		return v, nil
	}
	switch target {
	case TypeReal:
		if v.Kind == TypeInteger {
			return RealVal(float64(v.I64)), nil
		}
	case TypeInteger:
		if v.Kind == TypeBoolean {
			if v.Bool {
				return IntVal(1), nil
			}
			return IntVal(0), nil
		}
	}
	return Value{}, errors.New("sqlx: type mismatch: cannot assign " + v.Kind.String() + " to " + target.String())
}

// LikeMatch evaluates SQL LIKE pattern (% and _).
func LikeMatch(s, pat string) bool {
	// Iterative DP / two-pointer match
	si, pi := 0, 0
	starIdx, matchIdx := -1, 0
	for si < len(s) {
		if pi < len(pat) && (pat[pi] == '_' || pat[pi] == s[si]) {
			si++
			pi++
		} else if pi < len(pat) && pat[pi] == '%' {
			starIdx = pi
			matchIdx = si
			pi++
		} else if starIdx >= 0 {
			pi = starIdx + 1
			matchIdx++
			si = matchIdx
		} else {
			return false
		}
	}
	for pi < len(pat) && pat[pi] == '%' {
		pi++
	}
	return pi == len(pat)
}

func u64KeyBytes(id uint64) []byte {
	var b [8]byte
	for i := 0; i < 8; i++ {
		b[i] = byte(id >> uint(56-8*i))
	}
	return b[:]
}

func bytesU64(b []byte) uint64 {
	var u uint64
	for i := 0; i < 8 && i < len(b); i++ {
		u = (u << 8) | uint64(b[i])
	}
	return u
}

func initMapxStub() {
	_ = mapx.HashString64("")
	_ = bytes.Equal(nil, nil)
}
