package cborx

import (
	"errors"
	"math"
	"strconv"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/binx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/clispec"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/numx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/sortx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/utf8x"
)

const MaxNestingDepth = 512

func init() {
	// Keep explicit DAG references to #09 numx and #12 clispec.
	_ = numx.FormatDecimal64(0, 0)
	_ = clispec.FlagSpec{}
}

// Big-endian binary reader/writer helpers (exported for #36, #47, etc.).
func ReadBE16(b []byte) uint16 {
	return (uint16(b[0]) << 8) | uint16(b[1])
}

func ReadBE32(b []byte) uint32 {
	return (uint32(b[0]) << 24) | (uint32(b[1]) << 16) | (uint32(b[2]) << 8) | uint32(b[3])
}

func ReadBE64(b []byte) uint64 {
	return (uint64(b[0]) << 56) | (uint64(b[1]) << 48) | (uint64(b[2]) << 40) | (uint64(b[3]) << 32) |
		(uint64(b[4]) << 24) | (uint64(b[5]) << 16) | (uint64(b[6]) << 8) | uint64(b[7])
}

func WriteBE16(b []byte, v uint16) {
	b[0] = byte(v >> 8)
	b[1] = byte(v)
}

func WriteBE32(b []byte, v uint32) {
	b[0] = byte(v >> 24)
	b[1] = byte(v >> 16)
	b[2] = byte(v >> 8)
	b[3] = byte(v)
}

func WriteBE64(b []byte, v uint64) {
	b[0] = byte(v >> 56)
	b[1] = byte(v >> 48)
	b[2] = byte(v >> 40)
	b[3] = byte(v >> 32)
	b[4] = byte(v >> 24)
	b[5] = byte(v >> 16)
	b[6] = byte(v >> 8)
	b[7] = byte(v)
}

func AppendBE16(dst []byte, v uint16) []byte {
	return append(dst, byte(v>>8), byte(v))
}

func AppendBE32(dst []byte, v uint32) []byte {
	return append(dst, byte(v>>24), byte(v>>16), byte(v>>8), byte(v))
}

func AppendBE64(dst []byte, v uint64) []byte {
	return append(dst,
		byte(v>>56), byte(v>>48), byte(v>>40), byte(v>>32),
		byte(v>>24), byte(v>>16), byte(v>>8), byte(v),
	)
}

// DecodeFloat16 decodes an IEEE-754 binary16 (half-precision) bit pattern into float64.
func DecodeFloat16(half uint16) float64 {
	sign := uint64((half >> 15) & 1)
	exp := int((half >> 10) & 0x1F)
	mant := uint64(half & 0x03FF)

	if exp == 0 {
		if mant == 0 {
			return math.Float64frombits(sign << 63)
		}
		// Subnormal: (-1)^sign * mant * 2^-24 (exact in float64).
		const pow2Neg24 = 1.0 / 16777216.0
		val := float64(mant) * pow2Neg24
		if sign == 1 {
			return -val
		}
		return val
	}
	if exp == 31 {
		if mant == 0 {
			return math.Float64frombits((sign << 63) | (uint64(0x7FF) << 52))
		}
		// Quiet NaN
		return math.Float64frombits(0x7FF8000000000000)
	}
	f64Exp := uint64(exp - 15 + 1023)
	f64Mant := mant << 42
	return math.Float64frombits((sign << 63) | (f64Exp << 52) | f64Mant)
}

// EncodeFloat16 checks whether f is exactly representable as IEEE-754 binary16
// (preserving sign of -0.0; any NaN maps canonically to quiet NaN 0x7E00).
func EncodeFloat16(f float64) (uint16, bool) {
	if math.IsNaN(f) {
		return 0x7E00, true
	}
	bits := math.Float64bits(f)
	sign := uint16(bits >> 63)
	exp64 := int((bits >> 52) & 0x7FF)
	mant64 := bits & ((uint64(1) << 52) - 1)

	if exp64 == 0 && mant64 == 0 {
		return sign << 15, true
	}
	if exp64 == 0x7FF {
		return (sign << 15) | 0x7C00, true
	}

	e := exp64 - 1023
	if e >= -14 && e <= 15 {
		if (mant64 & ((uint64(1) << 42) - 1)) != 0 {
			return 0, false
		}
		return (sign << 15) | (uint16(e+15) << 10) | uint16(mant64>>42), true
	}
	if e >= -24 && e <= -15 {
		sig := (uint64(1) << 52) | mant64
		shift := uint(-14 - e + 42) // 43..52
		mask := (uint64(1) << shift) - 1
		if (sig & mask) != 0 {
			return 0, false
		}
		mant16 := uint16(sig >> shift)
		return (sign << 15) | mant16, true
	}
	return 0, false
}

// Float64ToFloat16Round converts f to the nearest IEEE-754 binary16 value (round-to-nearest-even).
func Float64ToFloat16Round(f float64) uint16 {
	if h, exact := EncodeFloat16(f); exact {
		return h
	}
	bits := math.Float64bits(f)
	sign := uint16(bits >> 63)
	exp64 := int((bits >> 52) & 0x7FF)
	mant64 := bits & ((uint64(1) << 52) - 1)
	e := exp64 - 1023

	if e > 15 {
		return (sign << 15) | 0x7C00 // overflow to Inf
	}
	if e < -25 {
		return sign << 15 // underflow to signed 0
	}
	if e >= -14 {
		// Round 52-bit mantissa to 10 bits (round-to-nearest-even).
		mant16 := mant64 >> 42
		rem := mant64 & ((uint64(1) << 42) - 1)
		halfBit := uint64(1) << 41
		if rem > halfBit || (rem == halfBit && (mant16&1) != 0) {
			mant16++
			if mant16 == 0x400 {
				mant16 = 0
				e++
				if e > 15 {
					return (sign << 15) | 0x7C00
				}
			}
		}
		return (sign << 15) | (uint16(e+15) << 10) | uint16(mant16)
	}
	// Subnormal rounding (e in [-25..-15])
	sig := (uint64(1) << 52) | mant64
	shift := uint(-14 - e + 42) // 43..53
	mant16 := sig >> shift
	rem := sig & ((uint64(1) << shift) - 1)
	halfBit := uint64(1) << (shift - 1)
	if rem > halfBit || (rem == halfBit && (mant16&1) != 0) {
		mant16++
	}
	return (sign << 15) | uint16(mant16)
}

func encodeFloat32Exact(f float64) (uint32, bool) {
	f32 := float32(f)
	b32 := math.Float32bits(f32)
	back := float64(math.Float32frombits(b32))
	return b32, math.Float64bits(back) == math.Float64bits(f)
}

// Kind identifies a CBOR data item variant.
type Kind uint8

const (
	KindUint Kind = iota
	KindNint
	KindBytes
	KindText
	KindArray
	KindMap
	KindTag
	KindBool
	KindNull
	KindUndefined
	KindSimple
	KindFloat
)

// MapPair represents a single key-value entry in a CBOR map (keys may be any CBOR item).
type MapPair struct {
	Key *Value
	Val *Value
}

// Value represents any RFC 8949 CBOR data item.
type Value struct {
	Kind      Kind
	Uint      uint64 // KindUint (val = Uint), KindNint (val = -1 - Uint), KindTag (tag number)
	Bytes     []byte
	Text      string
	Array     []*Value
	Map       []MapPair
	TagItem   *Value
	Bool      bool
	Simple    uint8
	Float     float64
	FloatBits uint8 // 16, 32, or 64
}

// FormatNint formats a CBOR Major 1 negative integer (value = -1 - arg) as an exact decimal string.
func FormatNint(arg uint64) string {
	if arg == math.MaxUint64 {
		return "-18446744073709551616"
	}
	return "-" + coreio.FormatUintDecimal(arg+1)
}

// ParseNint parses a decimal string in [-2^64..-1] into CBOR Major 1 argument (-1 - val).
func ParseNint(s string) (uint64, error) {
	if len(s) < 2 || s[0] != '-' {
		return 0, errors.New("cbor: nint must be negative decimal integer")
	}
	if s == "-18446744073709551616" {
		return math.MaxUint64, nil
	}
	u, ok := coreio.ParseUint64(s[1:])
	if !ok || u == 0 {
		return 0, errors.New("cbor: invalid nint decimal value: " + s)
	}
	return u - 1, nil
}

type decoder struct {
	data []byte
	pos  int
}

func (d *decoder) remaining() int {
	return len(d.data) - d.pos
}

func (d *decoder) readHead() (major uint8, ai uint8, arg uint64, err error) {
	if d.remaining() < 1 {
		return 0, 0, 0, errors.New("cbor: unexpected EOF reading head")
	}
	ib := d.data[d.pos]
	d.pos++
	major = ib >> 5
	ai = ib & 0x1F
	switch {
	case ai <= 23:
		return major, ai, uint64(ai), nil
	case ai == 24:
		if d.remaining() < 1 {
			return 0, 0, 0, errors.New("cbor: truncated 1-byte argument")
		}
		v := uint64(d.data[d.pos])
		d.pos++
		return major, ai, v, nil
	case ai == 25:
		if d.remaining() < 2 {
			return 0, 0, 0, errors.New("cbor: truncated 2-byte argument")
		}
		v := uint64(ReadBE16(d.data[d.pos:]))
		d.pos += 2
		return major, ai, v, nil
	case ai == 26:
		if d.remaining() < 4 {
			return 0, 0, 0, errors.New("cbor: truncated 4-byte argument")
		}
		v := uint64(ReadBE32(d.data[d.pos:]))
		d.pos += 4
		return major, ai, v, nil
	case ai == 27:
		if d.remaining() < 8 {
			return 0, 0, 0, errors.New("cbor: truncated 8-byte argument")
		}
		v := ReadBE64(d.data[d.pos:])
		d.pos += 8
		return major, ai, v, nil
	case ai == 31:
		return major, ai, 0, nil
	default:
		return 0, 0, 0, errors.New("cbor: reserved additional info 28..30")
	}
}

func (d *decoder) decodeItem(depth int) (*Value, error) {
	if depth > MaxNestingDepth {
		return nil, errors.New("cbor: container nesting depth exceeded 512")
	}
	major, ai, arg, err := d.readHead()
	if err != nil {
		return nil, err
	}

	switch major {
	case 0: // Unsigned integer
		if ai == 31 {
			return nil, errors.New("cbor: indefinite length invalid for major type 0")
		}
		return &Value{Kind: KindUint, Uint: arg}, nil

	case 1: // Negative integer
		if ai == 31 {
			return nil, errors.New("cbor: indefinite length invalid for major type 1")
		}
		return &Value{Kind: KindNint, Uint: arg}, nil

	case 2: // Byte string
		if ai == 31 {
			var joined []byte
			for {
				if d.remaining() < 1 {
					return nil, errors.New("cbor: unterminated indefinite byte string")
				}
				if d.data[d.pos] == 0xFF {
					d.pos++
					break
				}
				cm, cai, carg, cerr := d.readHead()
				if cerr != nil {
					return nil, cerr
				}
				if cm != 2 || cai == 31 {
					return nil, errors.New("cbor: indefinite byte string chunk must be definite byte string")
				}
				if carg > uint64(d.remaining()) {
					return nil, errors.New("cbor: byte string chunk length exceeds remaining input")
				}
				n := int(carg)
				joined = append(joined, d.data[d.pos:d.pos+n]...)
				d.pos += n
			}
			return &Value{Kind: KindBytes, Bytes: joined}, nil
		}
		if arg > uint64(d.remaining()) {
			return nil, errors.New("cbor: byte string length exceeds remaining input")
		}
		n := int(arg)
		out := make([]byte, n)
		copy(out, d.data[d.pos:d.pos+n])
		d.pos += n
		return &Value{Kind: KindBytes, Bytes: out}, nil

	case 3: // UTF-8 Text string
		if ai == 31 {
			var joined []byte
			for {
				if d.remaining() < 1 {
					return nil, errors.New("cbor: unterminated indefinite text string")
				}
				if d.data[d.pos] == 0xFF {
					d.pos++
					break
				}
				cm, cai, carg, cerr := d.readHead()
				if cerr != nil {
					return nil, cerr
				}
				if cm != 3 || cai == 31 {
					return nil, errors.New("cbor: indefinite text string chunk must be definite text string")
				}
				if carg > uint64(d.remaining()) {
					return nil, errors.New("cbor: text string chunk length exceeds remaining input")
				}
				n := int(carg)
				chunk := d.data[d.pos : d.pos+n]
				if !utf8x.Validate(chunk) {
					return nil, errors.New("cbor: invalid UTF-8 in indefinite text string chunk")
				}
				joined = append(joined, chunk...)
				d.pos += n
			}
			return &Value{Kind: KindText, Text: string(joined)}, nil
		}
		if arg > uint64(d.remaining()) {
			return nil, errors.New("cbor: text string length exceeds remaining input")
		}
		n := int(arg)
		chunk := d.data[d.pos : d.pos+n]
		if !utf8x.Validate(chunk) {
			return nil, errors.New("cbor: invalid UTF-8 in text string")
		}
		d.pos += n
		return &Value{Kind: KindText, Text: string(chunk)}, nil

	case 4: // Array
		if depth+1 > MaxNestingDepth {
			return nil, errors.New("cbor: array nesting depth exceeded 512")
		}
		if ai == 31 {
			var items []*Value
			for {
				if d.remaining() < 1 {
					return nil, errors.New("cbor: unterminated indefinite array")
				}
				if d.data[d.pos] == 0xFF {
					d.pos++
					break
				}
				elem, eerr := d.decodeItem(depth + 1)
				if eerr != nil {
					return nil, eerr
				}
				items = append(items, elem)
			}
			return &Value{Kind: KindArray, Array: items}, nil
		}
		if arg > uint64(d.remaining()) {
			return nil, errors.New("cbor: array length exceeds remaining input")
		}
		count := int(arg)
		initCap := count
		if initCap > 1024 {
			initCap = 1024
		}
		items := make([]*Value, 0, initCap)
		for i := 0; i < count; i++ {
			elem, eerr := d.decodeItem(depth + 1)
			if eerr != nil {
				return nil, eerr
			}
			items = append(items, elem)
		}
		return &Value{Kind: KindArray, Array: items}, nil

	case 5: // Map
		if depth+1 > MaxNestingDepth {
			return nil, errors.New("cbor: map nesting depth exceeded 512")
		}
		if ai == 31 {
			var pairs []MapPair
			for {
				if d.remaining() < 1 {
					return nil, errors.New("cbor: unterminated indefinite map")
				}
				if d.data[d.pos] == 0xFF {
					d.pos++
					break
				}
				k, kerr := d.decodeItem(depth + 1)
				if kerr != nil {
					return nil, kerr
				}
				if d.remaining() < 1 || d.data[d.pos] == 0xFF {
					return nil, errors.New("cbor: odd number of items in indefinite map")
				}
				v, verr := d.decodeItem(depth + 1)
				if verr != nil {
					return nil, verr
				}
				pairs = append(pairs, MapPair{Key: k, Val: v})
			}
			return &Value{Kind: KindMap, Map: pairs}, nil
		}
		if arg > uint64(d.remaining())/2 {
			return nil, errors.New("cbor: map length exceeds remaining input")
		}
		count := int(arg)
		initCap := count
		if initCap > 1024 {
			initCap = 1024
		}
		pairs := make([]MapPair, 0, initCap)
		for i := 0; i < count; i++ {
			k, kerr := d.decodeItem(depth + 1)
			if kerr != nil {
				return nil, kerr
			}
			v, verr := d.decodeItem(depth + 1)
			if verr != nil {
				return nil, verr
			}
			pairs = append(pairs, MapPair{Key: k, Val: v})
		}
		return &Value{Kind: KindMap, Map: pairs}, nil

	case 6: // Semantic tag
		if ai == 31 {
			return nil, errors.New("cbor: indefinite length invalid for major type 6")
		}
		if depth+1 > MaxNestingDepth {
			return nil, errors.New("cbor: tag nesting depth exceeded 512")
		}
		inner, ierr := d.decodeItem(depth + 1)
		if ierr != nil {
			return nil, ierr
		}
		return &Value{Kind: KindTag, Uint: arg, TagItem: inner}, nil

	case 7: // Simple values and floats
		switch ai {
		case 20:
			return &Value{Kind: KindBool, Bool: false}, nil
		case 21:
			return &Value{Kind: KindBool, Bool: true}, nil
		case 22:
			return &Value{Kind: KindNull}, nil
		case 23:
			return &Value{Kind: KindUndefined}, nil
		case 24:
			// RFC 8949 §3.3: simple values 0..31 MUST NOT use 2-byte encoding (0xF8 0x00..0x1F is ill-formed).
			if arg < 32 {
				return nil, errors.New("cbor: ill-formed 2-byte simple value < 32")
			}
			return &Value{Kind: KindSimple, Simple: uint8(arg)}, nil
		case 25:
			return &Value{Kind: KindFloat, Float: DecodeFloat16(uint16(arg)), FloatBits: 16}, nil
		case 26:
			return &Value{Kind: KindFloat, Float: float64(math.Float32frombits(uint32(arg))), FloatBits: 32}, nil
		case 27:
			return &Value{Kind: KindFloat, Float: math.Float64frombits(arg), FloatBits: 64}, nil
		case 31:
			return nil, errors.New("cbor: unexpected break code 0xFF outside indefinite container")
		default:
			// ai in 0..19
			return &Value{Kind: KindSimple, Simple: ai}, nil
		}

	default:
		return nil, errors.New("cbor: invalid major type")
	}
}

// Decode decodes a single RFC 8949 CBOR data item, rejecting malformed inputs and trailing bytes.
func Decode(data []byte) (*Value, error) {
	if len(data) == 0 {
		return nil, errors.New("cbor: empty input")
	}
	d := decoder{data: data}
	v, err := d.decodeItem(0)
	if err != nil {
		return nil, err
	}
	if d.pos != len(data) {
		return nil, errors.New("cbor: trailing unconsumed bytes after root item")
	}
	return v, nil
}

func appendHead(dst []byte, major uint8, arg uint64) []byte {
	hi := major << 5
	switch {
	case arg <= 23:
		return append(dst, hi|byte(arg))
	case arg <= 0xFF:
		return append(dst, hi|24, byte(arg))
	case arg <= 0xFFFF:
		return AppendBE16(append(dst, hi|25), uint16(arg))
	case arg <= 0xFFFFFFFF:
		return AppendBE32(append(dst, hi|26), uint32(arg))
	default:
		return AppendBE64(append(dst, hi|27), arg)
	}
}

func appendValue(dst []byte, v *Value, canonical bool, depth int) ([]byte, error) {
	if depth > MaxNestingDepth {
		return nil, errors.New("cbor: encode nesting depth exceeded 512")
	}
	if v == nil {
		return append(dst, 0xF6), nil // null
	}

	switch v.Kind {
	case KindUint:
		return appendHead(dst, 0, v.Uint), nil
	case KindNint:
		return appendHead(dst, 1, v.Uint), nil
	case KindBytes:
		dst = appendHead(dst, 2, uint64(len(v.Bytes)))
		return append(dst, v.Bytes...), nil
	case KindText:
		if !utf8x.Validate([]byte(v.Text)) {
			return nil, errors.New("cbor: invalid UTF-8 in text string")
		}
		dst = appendHead(dst, 3, uint64(len(v.Text)))
		return append(dst, v.Text...), nil
	case KindArray:
		dst = appendHead(dst, 4, uint64(len(v.Array)))
		for _, elem := range v.Array {
			var err error
			dst, err = appendValue(dst, elem, canonical, depth+1)
			if err != nil {
				return nil, err
			}
		}
		return dst, nil
	case KindMap:
		dst = appendHead(dst, 5, uint64(len(v.Map)))
		if !canonical {
			for _, pair := range v.Map {
				var err error
				dst, err = appendValue(dst, pair.Key, false, depth+1)
				if err != nil {
					return nil, err
				}
				dst, err = appendValue(dst, pair.Val, false, depth+1)
				if err != nil {
					return nil, err
				}
			}
			return dst, nil
		}
		type encodedEntry struct {
			keyBytes []byte
			val      *Value
		}
		entries := make([]encodedEntry, len(v.Map))
		for i, pair := range v.Map {
			kb, err := appendValue(nil, pair.Key, true, depth+1)
			if err != nil {
				return nil, err
			}
			entries[i] = encodedEntry{keyBytes: kb, val: pair.Val}
		}
		sortx.SortStable(entries, func(a, b encodedEntry) int {
			return coreio.CompareBytes(a.keyBytes, b.keyBytes)
		})
		for i := 1; i < len(entries); i++ {
			if coreio.CompareBytes(entries[i-1].keyBytes, entries[i].keyBytes) == 0 {
				return nil, errors.New("cbor: duplicate map key in canonical encoding")
			}
		}
		for _, e := range entries {
			dst = append(dst, e.keyBytes...)
			var err error
			dst, err = appendValue(dst, e.val, true, depth+1)
			if err != nil {
				return nil, err
			}
		}
		return dst, nil

	case KindTag:
		dst = appendHead(dst, 6, v.Uint)
		return appendValue(dst, v.TagItem, canonical, depth+1)
	case KindBool:
		if v.Bool {
			return append(dst, 0xF5), nil
		}
		return append(dst, 0xF4), nil
	case KindNull:
		return append(dst, 0xF6), nil
	case KindUndefined:
		return append(dst, 0xF7), nil
	case KindSimple:
		if v.Simple <= 23 {
			return append(dst, 0xE0|v.Simple), nil
		}
		if v.Simple < 32 {
			return nil, errors.New("cbor: unassigned simple value 24..31")
		}
		return append(dst, 0xF8, v.Simple), nil
	case KindFloat:
		if canonical {
			if h, exact := EncodeFloat16(v.Float); exact {
				return AppendBE16(append(dst, 0xF9), h), nil
			}
			if b32, exact := encodeFloat32Exact(v.Float); exact {
				return AppendBE32(append(dst, 0xFA), b32), nil
			}
			return AppendBE64(append(dst, 0xFB), math.Float64bits(v.Float)), nil
		}
		switch v.FloatBits {
		case 16:
			return AppendBE16(append(dst, 0xF9), Float64ToFloat16Round(v.Float)), nil
		case 32:
			return AppendBE32(append(dst, 0xFA), math.Float32bits(float32(v.Float))), nil
		default:
			return AppendBE64(append(dst, 0xFB), math.Float64bits(v.Float)), nil
		}
	default:
		return nil, errors.New("cbor: unknown value kind")
	}
}

// Encode encodes v using shortest integer/length encodings while honoring explicit FloatBits.
func Encode(v *Value) ([]byte, error) {
	return appendValue(nil, v, false, 0)
}

// EncodeCanonical encodes v strictly per RFC 8949 §4.2 deterministic encoding.
func EncodeCanonical(v *Value) ([]byte, error) {
	return appendValue(nil, v, true, 0)
}

func formatFloatTagged(f float64) string {
	if math.IsNaN(f) {
		return "NaN"
	}
	if math.IsInf(f, 1) {
		return "Infinity"
	}
	if math.IsInf(f, -1) {
		return "-Infinity"
	}
	if f == 0 {
		if math.Signbit(f) {
			return "-0"
		}
		return "0"
	}
	raw := strconv.FormatFloat(f, 'g', -1, 64)
	if jcs, err := jsonx.FormatJCSNumber(raw); err == nil {
		return jcs
	}
	return raw
}

// ToTaggedJSON converts a CBOR Value into the lossless #24 tagged JSON schema.
func ToTaggedJSON(v *Value) *jsonx.Value {
	obj := jsonx.ObjectVal()
	if v == nil {
		obj.ObjSet("t", jsonx.StringVal("null"))
		return obj
	}
	switch v.Kind {
	case KindUint:
		obj.ObjSet("t", jsonx.StringVal("uint"))
		obj.ObjSet("v", jsonx.StringVal(coreio.FormatUintDecimal(v.Uint)))
	case KindNint:
		obj.ObjSet("t", jsonx.StringVal("nint"))
		obj.ObjSet("v", jsonx.StringVal(FormatNint(v.Uint)))
	case KindBytes:
		obj.ObjSet("t", jsonx.StringVal("bytes"))
		obj.ObjSet("v", jsonx.StringVal(binx.HexEncodeLower(v.Bytes)))
	case KindText:
		obj.ObjSet("t", jsonx.StringVal("text"))
		obj.ObjSet("v", jsonx.StringVal(v.Text))
	case KindArray:
		arr := make([]*jsonx.Value, len(v.Array))
		for i, elem := range v.Array {
			arr[i] = ToTaggedJSON(elem)
		}
		obj.ObjSet("t", jsonx.StringVal("array"))
		obj.ObjSet("v", jsonx.ArrayVal(arr))
	case KindMap:
		arr := make([]*jsonx.Value, len(v.Map))
		for i, pair := range v.Map {
			arr[i] = jsonx.ArrayVal([]*jsonx.Value{ToTaggedJSON(pair.Key), ToTaggedJSON(pair.Val)})
		}
		obj.ObjSet("t", jsonx.StringVal("map"))
		obj.ObjSet("v", jsonx.ArrayVal(arr))
	case KindTag:
		obj.ObjSet("t", jsonx.StringVal("tag"))
		obj.ObjSet("tag", jsonx.StringVal(coreio.FormatUintDecimal(v.Uint)))
		obj.ObjSet("v", ToTaggedJSON(v.TagItem))
	case KindBool:
		obj.ObjSet("t", jsonx.StringVal("bool"))
		obj.ObjSet("v", jsonx.BoolVal(v.Bool))
	case KindNull:
		obj.ObjSet("t", jsonx.StringVal("null"))
	case KindUndefined:
		obj.ObjSet("t", jsonx.StringVal("undefined"))
	case KindSimple:
		obj.ObjSet("t", jsonx.StringVal("simple"))
		obj.ObjSet("v", jsonx.UintVal(uint64(v.Simple)))
	case KindFloat:
		bits := v.FloatBits
		if bits == 0 {
			bits = 64
		}
		obj.ObjSet("t", jsonx.StringVal("float"))
		obj.ObjSet("bits", jsonx.UintVal(uint64(bits)))
		obj.ObjSet("v", jsonx.StringVal(formatFloatTagged(v.Float)))
	}
	return obj
}

// FromTaggedJSON parses the #24 tagged JSON schema into a CBOR Value.
func FromTaggedJSON(j *jsonx.Value) (*Value, error) {
	if j == nil || j.Kind != jsonx.KindObject {
		return nil, errors.New("cbor: tagged JSON item must be an object")
	}
	tVal, ok := j.ObjGet("t")
	if !ok || tVal.Kind != jsonx.KindString {
		return nil, errors.New("cbor: tagged JSON object missing string 't'")
	}
	switch tVal.Str {
	case "uint":
		vVal, ok := j.ObjGet("v")
		if !ok || vVal.Kind != jsonx.KindString {
			return nil, errors.New("cbor: uint requires string 'v'")
		}
		u, pok := coreio.ParseUint64(vVal.Str)
		if !pok {
			return nil, errors.New("cbor: invalid uint value: " + vVal.Str)
		}
		return &Value{Kind: KindUint, Uint: u}, nil

	case "nint":
		vVal, ok := j.ObjGet("v")
		if !ok || vVal.Kind != jsonx.KindString {
			return nil, errors.New("cbor: nint requires string 'v'")
		}
		arg, err := ParseNint(vVal.Str)
		if err != nil {
			return nil, err
		}
		return &Value{Kind: KindNint, Uint: arg}, nil

	case "bytes":
		vVal, ok := j.ObjGet("v")
		if !ok || vVal.Kind != jsonx.KindString {
			return nil, errors.New("cbor: bytes requires hex string 'v'")
		}
		raw, err := binx.HexDecode(vVal.Str, false)
		if err != nil {
			return nil, err
		}
		return &Value{Kind: KindBytes, Bytes: raw}, nil

	case "text":
		vVal, ok := j.ObjGet("v")
		if !ok || vVal.Kind != jsonx.KindString {
			return nil, errors.New("cbor: text requires string 'v'")
		}
		return &Value{Kind: KindText, Text: vVal.Str}, nil

	case "array":
		vVal, ok := j.ObjGet("v")
		if !ok || vVal.Kind != jsonx.KindArray {
			return nil, errors.New("cbor: array requires array 'v'")
		}
		items := make([]*Value, len(vVal.Arr))
		for i, elem := range vVal.Arr {
			cv, err := FromTaggedJSON(elem)
			if err != nil {
				return nil, err
			}
			items[i] = cv
		}
		return &Value{Kind: KindArray, Array: items}, nil

	case "map":
		vVal, ok := j.ObjGet("v")
		if !ok || vVal.Kind != jsonx.KindArray {
			return nil, errors.New("cbor: map requires array 'v'")
		}
		pairs := make([]MapPair, len(vVal.Arr))
		for i, entry := range vVal.Arr {
			if entry == nil || entry.Kind != jsonx.KindArray || len(entry.Arr) != 2 {
				return nil, errors.New("cbor: map entry must be [key, val] pair")
			}
			k, err := FromTaggedJSON(entry.Arr[0])
			if err != nil {
				return nil, err
			}
			v, err := FromTaggedJSON(entry.Arr[1])
			if err != nil {
				return nil, err
			}
			pairs[i] = MapPair{Key: k, Val: v}
		}
		return &Value{Kind: KindMap, Map: pairs}, nil

	case "tag":
		tagVal, ok := j.ObjGet("tag")
		if !ok || tagVal.Kind != jsonx.KindString {
			return nil, errors.New("cbor: tag requires string 'tag'")
		}
		tagNum, pok := coreio.ParseUint64(tagVal.Str)
		if !pok {
			return nil, errors.New("cbor: invalid tag number: " + tagVal.Str)
		}
		vVal, ok := j.ObjGet("v")
		if !ok {
			return nil, errors.New("cbor: tag requires 'v'")
		}
		inner, err := FromTaggedJSON(vVal)
		if err != nil {
			return nil, err
		}
		return &Value{Kind: KindTag, Uint: tagNum, TagItem: inner}, nil

	case "bool":
		vVal, ok := j.ObjGet("v")
		if !ok || vVal.Kind != jsonx.KindBool {
			return nil, errors.New("cbor: bool requires boolean 'v'")
		}
		return &Value{Kind: KindBool, Bool: vVal.Bool}, nil

	case "null":
		return &Value{Kind: KindNull}, nil

	case "undefined":
		return &Value{Kind: KindUndefined}, nil

	case "simple":
		vVal, ok := j.ObjGet("v")
		if !ok || vVal.Kind != jsonx.KindNumber {
			return nil, errors.New("cbor: simple requires numeric 'v'")
		}
		u, pok := coreio.ParseUint64(vVal.NumRaw)
		if !pok || u > 255 || (u >= 24 && u <= 31) {
			return nil, errors.New("cbor: invalid simple value")
		}
		return &Value{Kind: KindSimple, Simple: uint8(u)}, nil

	case "float":
		bits := uint8(64)
		if bVal, ok := j.ObjGet("bits"); ok {
			if bVal.Kind != jsonx.KindNumber {
				return nil, errors.New("cbor: float 'bits' must be number")
			}
			u, pok := coreio.ParseUint64(bVal.NumRaw)
			if !pok || (u != 16 && u != 32 && u != 64) {
				return nil, errors.New("cbor: float 'bits' must be 16, 32, or 64")
			}
			bits = uint8(u)
		}
		vVal, ok := j.ObjGet("v")
		if !ok || vVal.Kind != jsonx.KindString {
			return nil, errors.New("cbor: float requires string 'v'")
		}
		var f float64
		switch vVal.Str {
		case "NaN":
			f = math.NaN()
		case "Infinity":
			f = math.Inf(1)
		case "-Infinity":
			f = math.Inf(-1)
		case "-0", "-0.0":
			f = math.Float64frombits(uint64(1) << 63)
		default:
			pf, err := strconv.ParseFloat(vVal.Str, 64)
			if err != nil {
				return nil, errors.New("cbor: invalid float string: " + vVal.Str)
			}
			f = pf
		}
		return &Value{Kind: KindFloat, Float: f, FloatBits: bits}, nil

	default:
		return nil, errors.New("cbor: unknown tagged JSON type: " + tVal.Str)
	}
}

// EncodeTaggedJSONBytes parses the #24 tagged JSON schema directly into RFC 8949 CBOR bytes
// in a single pass without building intermediate JSON or CBOR ASTs.
func EncodeTaggedJSONBytes(raw []byte, canonical bool) ([]byte, error) {
	if len(raw) >= 3 && raw[0] == 0xEF && raw[1] == 0xBB && raw[2] == 0xBF {
		return nil, errors.New("cbor: UTF-8 BOM forbidden in JSON")
	}
	if !utf8x.Validate(raw) {
		return nil, errors.New("cbor: tagged JSON input is not valid UTF-8")
	}
	p := taggedJSONParser{
		data:      raw,
		n:         len(raw),
		canonical: canonical,
	}
	p.skipWS()
	out, err := p.parseItem(make([]byte, 0, len(raw)/3+64), 0)
	if err != nil {
		return nil, err
	}
	p.skipWS()
	if p.pos != p.n {
		return nil, errors.New("cbor: trailing bytes after tagged JSON root")
	}
	return out, nil
}

type taggedJSONParser struct {
	data      []byte
	pos       int
	n         int
	canonical bool
	strBuf    []byte
	keyArena  []byte
	valArena  []byte
}

func (p *taggedJSONParser) skipWS() {
	for p.pos < p.n {
		b := p.data[p.pos]
		if b == ' ' || b == '\t' || b == '\n' || b == '\r' {
			p.pos++
		} else {
			break
		}
	}
}

func (p *taggedJSONParser) expectByte(want byte) error {
	p.skipWS()
	if p.pos >= p.n || p.data[p.pos] != want {
		return errors.New("cbor: malformed tagged JSON syntax")
	}
	p.pos++
	return nil
}

func parseHex4Bytes(b []byte) (uint32, bool) {
	var v uint32
	for i := 0; i < 4; i++ {
		c := b[i]
		var d uint32
		switch {
		case c >= '0' && c <= '9':
			d = uint32(c - '0')
		case c >= 'a' && c <= 'f':
			d = uint32(c-'a') + 10
		case c >= 'A' && c <= 'F':
			d = uint32(c-'A') + 10
		default:
			return 0, false
		}
		v = (v << 4) | d
	}
	return v, true
}

func (p *taggedJSONParser) parseString() (string, error) {
	p.skipWS()
	if p.pos >= p.n || p.data[p.pos] != '"' {
		return "", errors.New("cbor: expected JSON string")
	}
	p.pos++
	start := p.pos
	for p.pos < p.n {
		b := p.data[p.pos]
		if b == '"' {
			s := string(p.data[start:p.pos])
			p.pos++
			return s, nil
		}
		if b == '\\' {
			break
		}
		if b < 0x20 {
			return "", errors.New("cbor: unescaped control byte in JSON string")
		}
		p.pos++
	}
	if p.pos >= p.n {
		return "", errors.New("cbor: unterminated JSON string")
	}
	buf := append(p.strBuf[:0], p.data[start:p.pos]...)
	var enc [4]byte
	for p.pos < p.n {
		b := p.data[p.pos]
		if b == '"' {
			p.pos++
			p.strBuf = buf[:0]
			return string(buf), nil
		}
		if b < 0x20 {
			p.strBuf = buf[:0]
			return "", errors.New("cbor: unescaped control byte in JSON string")
		}
		if b != '\\' {
			buf = append(buf, b)
			p.pos++
			continue
		}
		p.pos++
		if p.pos >= p.n {
			p.strBuf = buf[:0]
			return "", errors.New("cbor: truncated escape in JSON string")
		}
		esc := p.data[p.pos]
		p.pos++
		switch esc {
		case '"':
			buf = append(buf, '"')
		case '\\':
			buf = append(buf, '\\')
		case '/':
			buf = append(buf, '/')
		case 'b':
			buf = append(buf, '\b')
		case 'f':
			buf = append(buf, '\f')
		case 'n':
			buf = append(buf, '\n')
		case 'r':
			buf = append(buf, '\r')
		case 't':
			buf = append(buf, '\t')
		case 'u':
			if p.pos+4 > p.n {
				p.strBuf = buf[:0]
				return "", errors.New("cbor: truncated \\uXXXX escape")
			}
			u1, ok := parseHex4Bytes(p.data[p.pos : p.pos+4])
			if !ok {
				p.strBuf = buf[:0]
				return "", errors.New("cbor: invalid hex in \\uXXXX escape")
			}
			p.pos += 4
			if u1 >= 0xDC00 && u1 <= 0xDFFF {
				p.strBuf = buf[:0]
				return "", errors.New("cbor: lone low surrogate in JSON string")
			}
			cp := u1
			if u1 >= 0xD800 && u1 <= 0xDBFF {
				if p.pos+6 > p.n || p.data[p.pos] != '\\' || p.data[p.pos+1] != 'u' {
					p.strBuf = buf[:0]
					return "", errors.New("cbor: lone high surrogate in JSON string")
				}
				p.pos += 2
				u2, ok2 := parseHex4Bytes(p.data[p.pos : p.pos+4])
				if !ok2 || u2 < 0xDC00 || u2 > 0xDFFF {
					p.strBuf = buf[:0]
					return "", errors.New("cbor: invalid low surrogate in JSON string")
				}
				p.pos += 4
				cp = 0x10000 + ((u1 - 0xD800) << 10) + (u2 - 0xDC00)
			}
			w := utf8x.EncodeRune(cp, enc[:])
			buf = append(buf, enc[:w]...)
		default:
			p.strBuf = buf[:0]
			return "", errors.New("cbor: invalid JSON escape")
		}
	}
	p.strBuf = buf[:0]
	return "", errors.New("cbor: unterminated JSON string")
}

func (p *taggedJSONParser) parseUintToken() (uint64, error) {
	p.skipWS()
	start := p.pos
	for p.pos < p.n && p.data[p.pos] >= '0' && p.data[p.pos] <= '9' {
		p.pos++
	}
	if p.pos == start {
		return 0, errors.New("cbor: expected unsigned JSON integer")
	}
	u, ok := coreio.ParseUint64(string(p.data[start:p.pos]))
	if !ok {
		return 0, errors.New("cbor: invalid unsigned JSON integer")
	}
	return u, nil
}

func (p *taggedJSONParser) parseBoolToken() (bool, error) {
	p.skipWS()
	if p.pos+4 <= p.n && string(p.data[p.pos:p.pos+4]) == "true" {
		p.pos += 4
		return true, nil
	}
	if p.pos+5 <= p.n && string(p.data[p.pos:p.pos+5]) == "false" {
		p.pos += 5
		return false, nil
	}
	return false, errors.New("cbor: expected JSON boolean")
}

// parseItem parses a tagged JSON object `{"t": ..., ...}` and appends its CBOR bytes to dst.
func (p *taggedJSONParser) parseItem(dst []byte, depth int) ([]byte, error) {
	if depth > MaxNestingDepth {
		return nil, errors.New("cbor: encode nesting depth exceeded 512")
	}
	if err := p.expectByte('{'); err != nil {
		return nil, err
	}

	var tagType string
	var hasType bool
	var strVal string
	var hasStrVal bool
	var boolVal bool
	var hasBoolVal bool
	var numVal uint64
	var hasNumVal bool
	var bitsVal uint64
	var hasBits bool
	var tagNumStr string
	var hasTagNum bool

	// Container/nested-value payload encoded directly into a slice (only populated for array/map/tag).
	var nestedCBOR []byte
	var hasNested bool

	p.skipWS()
	if p.pos < p.n && p.data[p.pos] == '}' {
		return nil, errors.New("cbor: empty tagged JSON object")
	}

	for {
		key, err := p.parseString()
		if err != nil {
			return nil, err
		}
		if err := p.expectByte(':'); err != nil {
			return nil, err
		}
		p.skipWS()

		switch key {
		case "t":
			s, err := p.parseString()
			if err != nil {
				return nil, err
			}
			tagType = s
			hasType = true
		case "bits":
			u, err := p.parseUintToken()
			if err != nil {
				return nil, err
			}
			bitsVal = u
			hasBits = true
		case "tag":
			s, err := p.parseString()
			if err != nil {
				return nil, err
			}
			tagNumStr = s
			hasTagNum = true
		case "v":
			if p.pos >= p.n {
				return nil, errors.New("cbor: unexpected EOF reading 'v'")
			}
			switch p.data[p.pos] {
			case '"':
				s, err := p.parseString()
				if err != nil {
					return nil, err
				}
				strVal = s
				hasStrVal = true
			case 't', 'f':
				b, err := p.parseBoolToken()
				if err != nil {
					return nil, err
				}
				boolVal = b
				hasBoolVal = true
			case '[':
				// Array or Map: wait until we know whether `t` is "array" or "map"!
				// Peek first non-WS char inside `[`: if `[` -> map pairs; if `{` -> array items; if `]` -> empty!
				// Even better: if `hasType` is already known (99.9% of inputs have "t" first!), dispatch directly!
				if hasType && tagType == "array" {
					cb, err := p.parseArrayBody(depth + 1)
					if err != nil {
						return nil, err
					}
					nestedCBOR = cb
					hasNested = true
				} else if hasType && tagType == "map" {
					cb, err := p.parseMapBody(depth + 1)
					if err != nil {
						return nil, err
					}
					nestedCBOR = cb
					hasNested = true
				} else {
					// Fallback when "v" precedes "t" in JSON object: parse via jsonx on this sub-slice.
					return p.fallbackItemFromHere(dst, depth)
				}
			case '{':
				if hasType && tagType == "tag" {
					cb, err := p.parseItem(nil, depth+1)
					if err != nil {
						return nil, err
					}
					nestedCBOR = cb
					hasNested = true
				} else {
					return p.fallbackItemFromHere(dst, depth)
				}
			default:
				if p.data[p.pos] >= '0' && p.data[p.pos] <= '9' {
					u, err := p.parseUintToken()
					if err != nil {
						return nil, err
					}
					numVal = u
					hasNumVal = true
				} else {
					return nil, errors.New("cbor: unexpected JSON value for 'v'")
				}
			}
		default:
			return nil, errors.New("cbor: unexpected field in tagged JSON object: " + key)
		}

		p.skipWS()
		if p.pos >= p.n {
			return nil, errors.New("cbor: unterminated tagged JSON object")
		}
		if p.data[p.pos] == ',' {
			p.pos++
			continue
		}
		if p.data[p.pos] == '}' {
			p.pos++
			break
		}
		return nil, errors.New("cbor: expected ',' or '}' in tagged JSON object")
	}

	if !hasType {
		return nil, errors.New("cbor: tagged JSON object missing 't'")
	}

	switch tagType {
	case "uint":
		if !hasStrVal {
			return nil, errors.New("cbor: uint requires string 'v'")
		}
		u, ok := coreio.ParseUint64(strVal)
		if !ok {
			return nil, errors.New("cbor: invalid uint value: " + strVal)
		}
		return appendHead(dst, 0, u), nil

	case "nint":
		if !hasStrVal {
			return nil, errors.New("cbor: nint requires string 'v'")
		}
		arg, err := ParseNint(strVal)
		if err != nil {
			return nil, err
		}
		return appendHead(dst, 1, arg), nil

	case "bytes":
		if !hasStrVal {
			return nil, errors.New("cbor: bytes requires hex string 'v'")
		}
		raw, err := binx.HexDecode(strVal, false)
		if err != nil {
			return nil, err
		}
		dst = appendHead(dst, 2, uint64(len(raw)))
		return append(dst, raw...), nil

	case "text":
		if !hasStrVal {
			return nil, errors.New("cbor: text requires string 'v'")
		}
		dst = appendHead(dst, 3, uint64(len(strVal)))
		return append(dst, strVal...), nil

	case "array", "map":
		if !hasNested {
			return nil, errors.New("cbor: container requires array 'v'")
		}
		return append(dst, nestedCBOR...), nil

	case "tag":
		if !hasTagNum || !hasNested {
			return nil, errors.New("cbor: tag requires 'tag' and 'v'")
		}
		tn, ok := coreio.ParseUint64(tagNumStr)
		if !ok {
			return nil, errors.New("cbor: invalid tag number: " + tagNumStr)
		}
		dst = appendHead(dst, 6, tn)
		return append(dst, nestedCBOR...), nil

	case "bool":
		if !hasBoolVal {
			return nil, errors.New("cbor: bool requires boolean 'v'")
		}
		if boolVal {
			return append(dst, 0xF5), nil
		}
		return append(dst, 0xF4), nil

	case "null":
		return append(dst, 0xF6), nil

	case "undefined":
		return append(dst, 0xF7), nil

	case "simple":
		if !hasNumVal || numVal > 255 || (numVal >= 24 && numVal <= 31) {
			return nil, errors.New("cbor: invalid simple value")
		}
		if numVal <= 23 {
			return append(dst, 0xE0|byte(numVal)), nil
		}
		return append(dst, 0xF8, byte(numVal)), nil

	case "float":
		bits := uint8(64)
		if hasBits {
			if bitsVal != 16 && bitsVal != 32 && bitsVal != 64 {
				return nil, errors.New("cbor: float 'bits' must be 16, 32, or 64")
			}
			bits = uint8(bitsVal)
		}
		if !hasStrVal {
			return nil, errors.New("cbor: float requires string 'v'")
		}
		var f float64
		switch strVal {
		case "NaN":
			f = math.NaN()
		case "Infinity":
			f = math.Inf(1)
		case "-Infinity":
			f = math.Inf(-1)
		case "-0", "-0.0":
			f = math.Float64frombits(uint64(1) << 63)
		default:
			pf, err := strconv.ParseFloat(strVal, 64)
			if err != nil {
				return nil, errors.New("cbor: invalid float string: " + strVal)
			}
			f = pf
		}
		if p.canonical {
			if h, exact := EncodeFloat16(f); exact {
				return AppendBE16(append(dst, 0xF9), h), nil
			}
			if b32, exact := encodeFloat32Exact(f); exact {
				return AppendBE32(append(dst, 0xFA), b32), nil
			}
			return AppendBE64(append(dst, 0xFB), math.Float64bits(f)), nil
		}
		switch bits {
		case 16:
			return AppendBE16(append(dst, 0xF9), Float64ToFloat16Round(f)), nil
		case 32:
			return AppendBE32(append(dst, 0xFA), math.Float32bits(float32(f))), nil
		default:
			return AppendBE64(append(dst, 0xFB), math.Float64bits(f)), nil
		}

	default:
		return nil, errors.New("cbor: unknown tagged JSON type: " + tagType)
	}
}

func (p *taggedJSONParser) fallbackItemFromHere(dst []byte, depth int) ([]byte, error) {
	// Rare path where "v" precedes "t": re-parse whole root via jsonx.
	jv, err := jsonx.Parse(p.data, jsonx.DefaultMaxDepth)
	if err != nil {
		return nil, err
	}
	p.pos = p.n
	enc, err := EncodeFromTaggedJSON(jv, p.canonical)
	if err != nil {
		return nil, err
	}
	return enc, nil
}

func (p *taggedJSONParser) parseArrayBody(depth int) ([]byte, error) {
	if err := p.expectByte('['); err != nil {
		return nil, err
	}
	p.skipWS()
	if p.pos < p.n && p.data[p.pos] == ']' {
		p.pos++
		return []byte{0x80}, nil
	}
	var body []byte
	var count uint64
	for {
		var err error
		body, err = p.parseItem(body, depth)
		if err != nil {
			return nil, err
		}
		count++
		p.skipWS()
		if p.pos >= p.n {
			return nil, errors.New("cbor: unterminated tagged JSON array")
		}
		if p.data[p.pos] == ',' {
			p.pos++
			continue
		}
		if p.data[p.pos] == ']' {
			p.pos++
			break
		}
		return nil, errors.New("cbor: expected ',' or ']' in tagged JSON array")
	}
	out := make([]byte, 0, len(body)+9)
	out = appendHead(out, 4, count)
	out = append(out, body...)
	return out, nil
}

type rawPairSpan struct {
	kStart, kEnd int
	vStart, vEnd int
}

func (p *taggedJSONParser) parseMapBody(depth int) ([]byte, error) {
	if err := p.expectByte('['); err != nil {
		return nil, err
	}
	p.skipWS()
	if p.pos < p.n && p.data[p.pos] == ']' {
		p.pos++
		return []byte{0xA0}, nil
	}

	kBase := len(p.keyArena)
	vBase := len(p.valArena)
	var stackPairs [16]rawPairSpan
	pairs := stackPairs[:0]

	for {
		if err := p.expectByte('['); err != nil {
			p.keyArena = p.keyArena[:kBase]
			p.valArena = p.valArena[:vBase]
			return nil, err
		}
		ks := len(p.keyArena)
		var err error
		p.keyArena, err = p.parseItem(p.keyArena, depth)
		if err != nil {
			p.keyArena = p.keyArena[:kBase]
			p.valArena = p.valArena[:vBase]
			return nil, err
		}
		ke := len(p.keyArena)
		if err := p.expectByte(','); err != nil {
			p.keyArena = p.keyArena[:kBase]
			p.valArena = p.valArena[:vBase]
			return nil, err
		}
		vs := len(p.valArena)
		p.valArena, err = p.parseItem(p.valArena, depth)
		if err != nil {
			p.keyArena = p.keyArena[:kBase]
			p.valArena = p.valArena[:vBase]
			return nil, err
		}
		ve := len(p.valArena)
		if err := p.expectByte(']'); err != nil {
			p.keyArena = p.keyArena[:kBase]
			p.valArena = p.valArena[:vBase]
			return nil, err
		}
		pairs = append(pairs, rawPairSpan{kStart: ks, kEnd: ke, vStart: vs, vEnd: ve})

		p.skipWS()
		if p.pos >= p.n {
			p.keyArena = p.keyArena[:kBase]
			p.valArena = p.valArena[:vBase]
			return nil, errors.New("cbor: unterminated tagged JSON map")
		}
		if p.data[p.pos] == ',' {
			p.pos++
			continue
		}
		if p.data[p.pos] == ']' {
			p.pos++
			break
		}
		p.keyArena = p.keyArena[:kBase]
		p.valArena = p.valArena[:vBase]
		return nil, errors.New("cbor: expected ',' or ']' in tagged JSON map")
	}

	if p.canonical {
		if len(pairs) <= 16 {
			for i := 1; i < len(pairs); i++ {
				cur := pairs[i]
				curK := p.keyArena[cur.kStart:cur.kEnd]
				j := i - 1
				for j >= 0 && coreio.CompareBytes(p.keyArena[pairs[j].kStart:pairs[j].kEnd], curK) > 0 {
					pairs[j+1] = pairs[j]
					j--
				}
				pairs[j+1] = cur
			}
		} else {
			sortx.SortStable(pairs, func(a, b rawPairSpan) int {
				return coreio.CompareBytes(p.keyArena[a.kStart:a.kEnd], p.keyArena[b.kStart:b.kEnd])
			})
		}
		for i := 1; i < len(pairs); i++ {
			if coreio.CompareBytes(p.keyArena[pairs[i-1].kStart:pairs[i-1].kEnd], p.keyArena[pairs[i].kStart:pairs[i].kEnd]) == 0 {
				p.keyArena = p.keyArena[:kBase]
				p.valArena = p.valArena[:vBase]
				return nil, errors.New("cbor: duplicate map key in canonical encoding")
			}
		}
	}

	totalBytes := 9 + (len(p.keyArena) - kBase) + (len(p.valArena) - vBase)
	out := make([]byte, 0, totalBytes)
	out = appendHead(out, 5, uint64(len(pairs)))
	for i := range pairs {
		out = append(out, p.keyArena[pairs[i].kStart:pairs[i].kEnd]...)
		out = append(out, p.valArena[pairs[i].vStart:pairs[i].vEnd]...)
	}
	p.keyArena = p.keyArena[:kBase]
	p.valArena = p.valArena[:vBase]
	return out, nil
}

func isPlainIntegerLexeme(raw string) bool {
	if len(raw) == 0 || raw == "-0" {
		return false
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] == '.' || raw[i] == 'e' || raw[i] == 'E' {
			return false
		}
	}
	return true
}

// FromJSON converts a plain RFC 8259 JSON Value into a CBOR Value ready for §4.2 canonical encoding.
func FromJSON(j *jsonx.Value) (*Value, error) {
	if j == nil || j.Kind == jsonx.KindNull {
		return &Value{Kind: KindNull}, nil
	}
	switch j.Kind {
	case jsonx.KindBool:
		return &Value{Kind: KindBool, Bool: j.Bool}, nil
	case jsonx.KindString:
		return &Value{Kind: KindText, Text: j.Str}, nil
	case jsonx.KindNumber:
		if isPlainIntegerLexeme(j.NumRaw) {
			if j.NumRaw[0] == '-' {
				if arg, err := ParseNint(j.NumRaw); err == nil {
					return &Value{Kind: KindNint, Uint: arg}, nil
				}
			} else if u, ok := coreio.ParseUint64(j.NumRaw); ok {
				return &Value{Kind: KindUint, Uint: u}, nil
			}
		}
		f, err := j.Float64()
		if err != nil {
			return nil, err
		}
		return &Value{Kind: KindFloat, Float: f, FloatBits: 64}, nil
	case jsonx.KindArray:
		items := make([]*Value, len(j.Arr))
		for i, elem := range j.Arr {
			cv, err := FromJSON(elem)
			if err != nil {
				return nil, err
			}
			items[i] = cv
		}
		return &Value{Kind: KindArray, Array: items}, nil
	case jsonx.KindObject:
		members := j.ObjEntriesSortedUTF16()
		pairs := make([]MapPair, len(members))
		for i, m := range members {
			cv, err := FromJSON(m.Value)
			if err != nil {
				return nil, err
			}
			pairs[i] = MapPair{
				Key: &Value{Kind: KindText, Text: m.Key},
				Val: cv,
			}
		}
		return &Value{Kind: KindMap, Map: pairs}, nil
	default:
		return nil, errors.New("cbor: unsupported JSON kind")
	}
}

// ToJSON converts a JSON-compatible CBOR Value into a plain RFC 8259 jsonx.Value,
// rejecting bytes, undefined, tags, other simple values, non-finite floats, and non-string map keys.
func ToJSON(v *Value) (*jsonx.Value, error) {
	if v == nil || v.Kind == KindNull {
		return jsonx.Null(), nil
	}
	switch v.Kind {
	case KindUint:
		return jsonx.UintVal(v.Uint), nil
	case KindNint:
		return jsonx.NumberRaw(FormatNint(v.Uint)), nil
	case KindFloat:
		if math.IsNaN(v.Float) || math.IsInf(v.Float, 0) {
			return nil, errors.New("cbor: non-finite float cannot be represented in RFC 8259 JSON")
		}
		return jsonx.FloatVal(v.Float), nil
	case KindText:
		return jsonx.StringVal(v.Text), nil
	case KindBool:
		return jsonx.BoolVal(v.Bool), nil
	case KindArray:
		arr := make([]*jsonx.Value, len(v.Array))
		for i, elem := range v.Array {
			jv, err := ToJSON(elem)
			if err != nil {
				return nil, err
			}
			arr[i] = jv
		}
		return jsonx.ArrayVal(arr), nil
	case KindMap:
		obj := jsonx.ObjectVal()
		for _, pair := range v.Map {
			if pair.Key == nil || pair.Key.Kind != KindText {
				return nil, errors.New("cbor: non-string map key cannot be converted to JSON")
			}
			jv, err := ToJSON(pair.Val)
			if err != nil {
				return nil, err
			}
			obj.ObjSet(pair.Key.Text, jv)
		}
		return obj, nil
	default:
		return nil, errors.New("cbor: non-JSON CBOR item (bytes/undefined/tag/simple)")
	}
}

// WriteTaggedJSON streams a CBOR Value directly as lossless #24 tagged JSON into bw,
// avoiding intermediate jsonx AST allocations.
func WriteTaggedJSON(bw *coreio.BufWriter, v *Value) error {
	w := taggedCBORWriter{
		bw:  bw,
		buf: make([]byte, 0, 32*1024),
	}
	if err := w.writeVal(v); err != nil {
		return err
	}
	if len(w.buf) > 0 {
		return bw.WriteBytes(w.buf)
	}
	return nil
}

type taggedCBORWriter struct {
	bw  *coreio.BufWriter
	buf []byte
}

func (w *taggedCBORWriter) maybeFlush() error {
	if len(w.buf) >= 32*1024 {
		if err := w.bw.WriteBytes(w.buf); err != nil {
			return err
		}
		w.buf = w.buf[:0]
	}
	return nil
}

func (w *taggedCBORWriter) writeVal(v *Value) error {
	if v == nil || v.Kind == KindNull {
		w.buf = append(w.buf, `{"t":"null"}`...)
		return w.maybeFlush()
	}
	switch v.Kind {
	case KindUint:
		w.buf = append(w.buf, `{"t":"uint","v":"`...)
		w.buf = coreio.AppendUintDecimal(w.buf, v.Uint)
		w.buf = append(w.buf, '"', '}')
	case KindNint:
		w.buf = append(w.buf, `{"t":"nint","v":"`...)
		w.buf = append(w.buf, FormatNint(v.Uint)...)
		w.buf = append(w.buf, '"', '}')
	case KindBytes:
		w.buf = append(w.buf, `{"t":"bytes","v":"`...)
		w.buf = binx.AppendHexLower(w.buf, v.Bytes)
		w.buf = append(w.buf, '"', '}')
	case KindText:
		w.buf = append(w.buf, `{"t":"text","v":`...)
		w.buf = jsonx.AppendEscapedString(w.buf, v.Text)
		w.buf = append(w.buf, '}')
	case KindArray:
		w.buf = append(w.buf, `{"t":"array","v":[`...)
		for i, elem := range v.Array {
			if i > 0 {
				w.buf = append(w.buf, ',')
			}
			if err := w.writeVal(elem); err != nil {
				return err
			}
		}
		w.buf = append(w.buf, ']', '}')
	case KindMap:
		w.buf = append(w.buf, `{"t":"map","v":[`...)
		for i, pair := range v.Map {
			if i > 0 {
				w.buf = append(w.buf, ',')
			}
			w.buf = append(w.buf, '[')
			if err := w.writeVal(pair.Key); err != nil {
				return err
			}
			w.buf = append(w.buf, ',')
			if err := w.writeVal(pair.Val); err != nil {
				return err
			}
			w.buf = append(w.buf, ']')
		}
		w.buf = append(w.buf, ']', '}')
	case KindTag:
		w.buf = append(w.buf, `{"t":"tag","tag":"`...)
		w.buf = coreio.AppendUintDecimal(w.buf, v.Uint)
		w.buf = append(w.buf, `","v":`...)
		if err := w.writeVal(v.TagItem); err != nil {
			return err
		}
		w.buf = append(w.buf, '}')
	case KindBool:
		if v.Bool {
			w.buf = append(w.buf, `{"t":"bool","v":true}`...)
		} else {
			w.buf = append(w.buf, `{"t":"bool","v":false}`...)
		}
	case KindUndefined:
		w.buf = append(w.buf, `{"t":"undefined"}`...)
	case KindSimple:
		w.buf = append(w.buf, `{"t":"simple","v":`...)
		w.buf = coreio.AppendUintDecimal(w.buf, uint64(v.Simple))
		w.buf = append(w.buf, '}')
	case KindFloat:
		bits := v.FloatBits
		if bits == 0 {
			bits = 64
		}
		w.buf = append(w.buf, `{"bits":`...)
		w.buf = coreio.AppendUintDecimal(w.buf, uint64(bits))
		w.buf = append(w.buf, `,"t":"float","v":"`...)
		w.buf = append(w.buf, formatFloatTagged(v.Float)...)
		w.buf = append(w.buf, '"', '}')
	}
	return w.maybeFlush()
}

type directEncoder struct {
	canonical bool
	keyArena  []byte
}

type keySpan struct {
	start int
	end   int
	val   *jsonx.Value
}

func sortKeySpans(arena []byte, spans []keySpan) {
	if len(spans) <= 16 {
		for i := 1; i < len(spans); i++ {
			cur := spans[i]
			curB := arena[cur.start:cur.end]
			j := i - 1
			for j >= 0 && coreio.CompareBytes(arena[spans[j].start:spans[j].end], curB) > 0 {
				spans[j+1] = spans[j]
				j--
			}
			spans[j+1] = cur
		}
		return
	}
	sortx.SortStable(spans, func(a, b keySpan) int {
		return coreio.CompareBytes(arena[a.start:a.end], arena[b.start:b.end])
	})
}

// EncodeFromTaggedJSON encodes a #24 tagged JSON value directly to CBOR bytes
// without allocating an intermediate cborx.Value AST.
func EncodeFromTaggedJSON(j *jsonx.Value, canonical bool) ([]byte, error) {
	enc := directEncoder{canonical: canonical}
	return enc.appendTagged(make([]byte, 0, 4096), j, 0)
}

func (e *directEncoder) appendTagged(dst []byte, j *jsonx.Value, depth int) ([]byte, error) {
	if depth > MaxNestingDepth {
		return nil, errors.New("cbor: encode nesting depth exceeded 512")
	}
	if j == nil || j.Kind != jsonx.KindObject {
		return nil, errors.New("cbor: tagged JSON item must be an object")
	}
	tVal, ok := j.ObjGet("t")
	if !ok || tVal.Kind != jsonx.KindString {
		return nil, errors.New("cbor: tagged JSON object missing string 't'")
	}

	switch tVal.Str {
	case "uint":
		vVal, ok := j.ObjGet("v")
		if !ok || vVal.Kind != jsonx.KindString {
			return nil, errors.New("cbor: uint requires string 'v'")
		}
		u, pok := coreio.ParseUint64(vVal.Str)
		if !pok {
			return nil, errors.New("cbor: invalid uint value: " + vVal.Str)
		}
		return appendHead(dst, 0, u), nil

	case "nint":
		vVal, ok := j.ObjGet("v")
		if !ok || vVal.Kind != jsonx.KindString {
			return nil, errors.New("cbor: nint requires string 'v'")
		}
		arg, err := ParseNint(vVal.Str)
		if err != nil {
			return nil, err
		}
		return appendHead(dst, 1, arg), nil

	case "bytes":
		vVal, ok := j.ObjGet("v")
		if !ok || vVal.Kind != jsonx.KindString {
			return nil, errors.New("cbor: bytes requires hex string 'v'")
		}
		raw, err := binx.HexDecode(vVal.Str, false)
		if err != nil {
			return nil, err
		}
		dst = appendHead(dst, 2, uint64(len(raw)))
		return append(dst, raw...), nil

	case "text":
		vVal, ok := j.ObjGet("v")
		if !ok || vVal.Kind != jsonx.KindString {
			return nil, errors.New("cbor: text requires string 'v'")
		}
		if !utf8x.Validate([]byte(vVal.Str)) {
			return nil, errors.New("cbor: invalid UTF-8 in text string")
		}
		dst = appendHead(dst, 3, uint64(len(vVal.Str)))
		return append(dst, vVal.Str...), nil

	case "array":
		vVal, ok := j.ObjGet("v")
		if !ok || vVal.Kind != jsonx.KindArray {
			return nil, errors.New("cbor: array requires array 'v'")
		}
		dst = appendHead(dst, 4, uint64(len(vVal.Arr)))
		for _, elem := range vVal.Arr {
			var err error
			dst, err = e.appendTagged(dst, elem, depth+1)
			if err != nil {
				return nil, err
			}
		}
		return dst, nil

	case "map":
		vVal, ok := j.ObjGet("v")
		if !ok || vVal.Kind != jsonx.KindArray {
			return nil, errors.New("cbor: map requires array 'v'")
		}
		dst = appendHead(dst, 5, uint64(len(vVal.Arr)))
		if !e.canonical {
			for _, entry := range vVal.Arr {
				if entry == nil || entry.Kind != jsonx.KindArray || len(entry.Arr) != 2 {
					return nil, errors.New("cbor: map entry must be [key, val] pair")
				}
				var err error
				dst, err = e.appendTagged(dst, entry.Arr[0], depth+1)
				if err != nil {
					return nil, err
				}
				dst, err = e.appendTagged(dst, entry.Arr[1], depth+1)
				if err != nil {
					return nil, err
				}
			}
			return dst, nil
		}
		base := len(e.keyArena)
		var stackSpans [16]keySpan
		var spans []keySpan
		if len(vVal.Arr) <= len(stackSpans) {
			spans = stackSpans[:len(vVal.Arr)]
		} else {
			spans = make([]keySpan, len(vVal.Arr))
		}
		for i, entry := range vVal.Arr {
			if entry == nil || entry.Kind != jsonx.KindArray || len(entry.Arr) != 2 {
				e.keyArena = e.keyArena[:base]
				return nil, errors.New("cbor: map entry must be [key, val] pair")
			}
			ks := len(e.keyArena)
			var err error
			e.keyArena, err = e.appendTagged(e.keyArena, entry.Arr[0], depth+1)
			if err != nil {
				e.keyArena = e.keyArena[:base]
				return nil, err
			}
			spans[i] = keySpan{start: ks, end: len(e.keyArena), val: entry.Arr[1]}
		}
		sortKeySpans(e.keyArena, spans)
		for i := 1; i < len(spans); i++ {
			if coreio.CompareBytes(e.keyArena[spans[i-1].start:spans[i-1].end], e.keyArena[spans[i].start:spans[i].end]) == 0 {
				e.keyArena = e.keyArena[:base]
				return nil, errors.New("cbor: duplicate map key in canonical encoding")
			}
		}
		for i := range spans {
			dst = append(dst, e.keyArena[spans[i].start:spans[i].end]...)
			var err error
			dst, err = e.appendTagged(dst, spans[i].val, depth+1)
			if err != nil {
				e.keyArena = e.keyArena[:base]
				return nil, err
			}
		}
		e.keyArena = e.keyArena[:base]
		return dst, nil

	case "tag":
		tagVal, ok := j.ObjGet("tag")
		if !ok || tagVal.Kind != jsonx.KindString {
			return nil, errors.New("cbor: tag requires string 'tag'")
		}
		tagNum, pok := coreio.ParseUint64(tagVal.Str)
		if !pok {
			return nil, errors.New("cbor: invalid tag number: " + tagVal.Str)
		}
		vVal, ok := j.ObjGet("v")
		if !ok {
			return nil, errors.New("cbor: tag requires 'v'")
		}
		dst = appendHead(dst, 6, tagNum)
		return e.appendTagged(dst, vVal, depth+1)

	case "bool":
		vVal, ok := j.ObjGet("v")
		if !ok || vVal.Kind != jsonx.KindBool {
			return nil, errors.New("cbor: bool requires boolean 'v'")
		}
		if vVal.Bool {
			return append(dst, 0xF5), nil
		}
		return append(dst, 0xF4), nil

	case "null":
		return append(dst, 0xF6), nil

	case "undefined":
		return append(dst, 0xF7), nil

	case "simple":
		vVal, ok := j.ObjGet("v")
		if !ok || vVal.Kind != jsonx.KindNumber {
			return nil, errors.New("cbor: simple requires numeric 'v'")
		}
		u, pok := coreio.ParseUint64(vVal.NumRaw)
		if !pok || u > 255 || (u >= 24 && u <= 31) {
			return nil, errors.New("cbor: invalid simple value")
		}
		if u <= 23 {
			return append(dst, 0xE0|byte(u)), nil
		}
		return append(dst, 0xF8, byte(u)), nil

	case "float":
		bits := uint8(64)
		if bVal, ok := j.ObjGet("bits"); ok {
			if bVal.Kind != jsonx.KindNumber {
				return nil, errors.New("cbor: float 'bits' must be number")
			}
			u, pok := coreio.ParseUint64(bVal.NumRaw)
			if !pok || (u != 16 && u != 32 && u != 64) {
				return nil, errors.New("cbor: float 'bits' must be 16, 32, or 64")
			}
			bits = uint8(u)
		}
		vVal, ok := j.ObjGet("v")
		if !ok || vVal.Kind != jsonx.KindString {
			return nil, errors.New("cbor: float requires string 'v'")
		}
		var f float64
		switch vVal.Str {
		case "NaN":
			f = math.NaN()
		case "Infinity":
			f = math.Inf(1)
		case "-Infinity":
			f = math.Inf(-1)
		case "-0", "-0.0":
			f = math.Float64frombits(uint64(1) << 63)
		default:
			pf, err := strconv.ParseFloat(vVal.Str, 64)
			if err != nil {
				return nil, errors.New("cbor: invalid float string: " + vVal.Str)
			}
			f = pf
		}
		if e.canonical {
			if h, exact := EncodeFloat16(f); exact {
				return AppendBE16(append(dst, 0xF9), h), nil
			}
			if b32, exact := encodeFloat32Exact(f); exact {
				return AppendBE32(append(dst, 0xFA), b32), nil
			}
			return AppendBE64(append(dst, 0xFB), math.Float64bits(f)), nil
		}
		switch bits {
		case 16:
			return AppendBE16(append(dst, 0xF9), Float64ToFloat16Round(f)), nil
		case 32:
			return AppendBE32(append(dst, 0xFA), math.Float32bits(float32(f))), nil
		default:
			return AppendBE64(append(dst, 0xFB), math.Float64bits(f)), nil
		}

	default:
		return nil, errors.New("cbor: unknown tagged JSON type: " + tVal.Str)
	}
}
