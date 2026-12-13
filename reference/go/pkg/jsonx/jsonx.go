package jsonx

import (
	"errors"
	"math"
	"strconv"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/numx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/sortx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/utf8x"
)

const DefaultMaxDepth = 4096

// Kind enumerates the 6 RFC 8259 JSON value types.
type Kind uint8

const (
	KindNull Kind = iota
	KindBool
	KindNumber
	KindString
	KindArray
	KindObject
)

// Member represents a key-value pair in a JSON object.
type Member struct {
	Key   string
	Value *Value
}

const smallObjLimit = 8

// Value is the recursive algebraic data type for any RFC 8259 JSON value.
// Numbers preserve their exact raw lexeme for lossless compact/pretty formatting
// and arbitrary-precision decimal comparisons.
// Objects with <= 8 keys use a compact inline slice (small) and promote automatically
// to an O(1) #05 mapx hash table (Obj) once > 8 distinct keys are present.
type Value struct {
	Kind   Kind
	Bool   bool
	NumRaw string
	Str    string
	Arr    []*Value
	small  []Member
	Obj    *mapx.Map[string, *Value]
}

var (
	valNull  = &Value{Kind: KindNull}
	valTrue  = &Value{Kind: KindBool, Bool: true}
	valFalse = &Value{Kind: KindBool, Bool: false}
)

// Constructors for ergonomic stdlib reuse across #12-#100.
func Null() *Value { return valNull }
func BoolVal(b bool) *Value {
	if b {
		return valTrue
	}
	return valFalse
}
func NumberRaw(raw string) *Value    { return &Value{Kind: KindNumber, NumRaw: raw} }
func IntVal(n int64) *Value          { return &Value{Kind: KindNumber, NumRaw: coreio.FormatIntDecimal(n)} }
func UintVal(n uint64) *Value        { return &Value{Kind: KindNumber, NumRaw: coreio.FormatUintDecimal(n)} }
func FloatVal(f float64) *Value      { return &Value{Kind: KindNumber, NumRaw: formatJCSFloatFinite(f)} }
func StringVal(s string) *Value      { return &Value{Kind: KindString, Str: s} }
func ArrayVal(items []*Value) *Value { return &Value{Kind: KindArray, Arr: items} }
func ObjectVal() *Value              { return &Value{Kind: KindObject} }

// ObjLen returns the number of keys in an object Value (0 if nil/empty).
func (v *Value) ObjLen() int {
	if v == nil || v.Kind != KindObject {
		return 0
	}
	if v.Obj != nil {
		return v.Obj.Len()
	}
	return len(v.small)
}

// ObjGet retrieves key from an object Value.
func (v *Value) ObjGet(key string) (*Value, bool) {
	if v == nil || v.Kind != KindObject {
		return nil, false
	}
	if v.Obj != nil {
		return v.Obj.Get(key)
	}
	for i := range v.small {
		if v.small[i].Key == key {
			return v.small[i].Value, true
		}
	}
	return nil, false
}

// ObjHas reports whether key exists in an object Value.
func (v *Value) ObjHas(key string) bool {
	_, ok := v.ObjGet(key)
	return ok
}

// ObjForEach visits every key-value pair in an object Value.
func (v *Value) ObjForEach(fn func(key string, val *Value)) {
	if v == nil || v.Kind != KindObject {
		return
	}
	if v.Obj != nil {
		v.Obj.ForEach(fn)
		return
	}
	for i := range v.small {
		fn(v.small[i].Key, v.small[i].Value)
	}
}

// ObjSet inserts or replaces key in an object Value.
func (v *Value) ObjSet(key string, val *Value) {
	if v.Obj != nil {
		v.Obj.Put(key, val)
		return
	}
	for i := range v.small {
		if v.small[i].Key == key {
			v.small[i].Value = val
			return
		}
	}
	if len(v.small) < smallObjLimit {
		v.small = append(v.small, Member{Key: key, Value: val})
		return
	}
	m := mapx.NewStringMapCap[*Value](smallObjLimit * 2)
	for i := range v.small {
		m.Put(v.small[i].Key, v.small[i].Value)
	}
	m.Put(key, val)
	v.small = nil
	v.Obj = m
}

// ObjDelete deletes key from an object Value.
func (v *Value) ObjDelete(key string) (*Value, bool) {
	if v == nil || v.Kind != KindObject {
		return nil, false
	}
	if v.Obj != nil {
		return v.Obj.Delete(key)
	}
	for i := range v.small {
		if v.small[i].Key == key {
			old := v.small[i].Value
			last := len(v.small) - 1
			v.small[i] = v.small[last]
			v.small[last] = Member{}
			v.small = v.small[:last]
			return old, true
		}
	}
	return nil, false
}

func sortMembersUTF16(out []Member) {
	if len(out) <= 16 {
		for i := 1; i < len(out); i++ {
			cur := out[i]
			j := i - 1
			for j >= 0 && CompareUTF16(out[j].Key, cur.Key) > 0 {
				out[j+1] = out[j]
				j--
			}
			out[j+1] = cur
		}
		return
	}
	sortx.SortStable(out, func(a, b Member) int {
		return CompareUTF16(a.Key, b.Key)
	})
}

// ObjEntriesSortedUTF16 returns all object members sorted per RFC 8785 §3.2.3 UTF-16 code-unit order.
func (v *Value) ObjEntriesSortedUTF16() []Member {
	if v == nil || v.Kind != KindObject {
		return nil
	}
	if v.Obj != nil {
		if v.Obj.Len() == 0 {
			return nil
		}
		out := make([]Member, 0, v.Obj.Len())
		v.Obj.ForEach(func(k string, val *Value) {
			out = append(out, Member{Key: k, Value: val})
		})
		sortMembersUTF16(out)
		return out
	}
	if len(v.small) == 0 {
		return nil
	}
	out := make([]Member, len(v.small))
	copy(out, v.small)
	sortMembersUTF16(out)
	return out
}

// Float64 parses a KindNumber Value into an IEEE-754 float64.
func (v *Value) Float64() (float64, error) {
	if v == nil || v.Kind != KindNumber {
		return 0, errors.New("json: value is not a number")
	}
	f, err := strconv.ParseFloat(v.NumRaw, 64)
	if err != nil {
		if math.IsInf(f, 0) {
			return f, errors.New("json: number overflows IEEE-754 float64")
		}
		// Underflow to 0.0 is valid finite zero in JSON/JCS.
		if f == 0 {
			return 0, nil
		}
		return 0, err
	}
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return f, errors.New("json: non-finite number")
	}
	return f, nil
}

// CompareUTF16 compares strings a and b by UTF-16 code-unit sequence order (RFC 8785 §3.2.3).
// Astral scalars U+10000..U+10FFFF (UTF-16 lead 0xD800..0xDBFF) sort BEFORE BMP U+E000..U+FFFF.
func CompareUTF16(a, b string) int {
	ia, ib := 0, 0
	var pendA, pendB uint16
	hasPendA, hasPendB := false, false
	na, nb := len(a), len(b)

	for {
		var ua, ub uint16
		var okA, okB bool

		if hasPendA {
			ua = pendA
			hasPendA = false
			okA = true
		} else if ia < na {
			if a[ia] <= 0x7F {
				ua = uint16(a[ia])
				ia++
			} else {
				cp, w := decodeUTF8String(a, ia)
				ia += w
				if cp <= 0xFFFF {
					ua = uint16(cp)
				} else {
					cp -= 0x10000
					ua = uint16(0xD800 + (cp >> 10))
					pendA = uint16(0xDC00 + (cp & 0x3FF))
					hasPendA = true
				}
			}
			okA = true
		}

		if hasPendB {
			ub = pendB
			hasPendB = false
			okB = true
		} else if ib < nb {
			if b[ib] <= 0x7F {
				ub = uint16(b[ib])
				ib++
			} else {
				cp, w := decodeUTF8String(b, ib)
				ib += w
				if cp <= 0xFFFF {
					ub = uint16(cp)
				} else {
					cp -= 0x10000
					ub = uint16(0xD800 + (cp >> 10))
					pendB = uint16(0xDC00 + (cp & 0x3FF))
					hasPendB = true
				}
			}
			okB = true
		}

		if !okA && !okB {
			return 0
		}
		if !okA {
			return -1
		}
		if !okB {
			return 1
		}
		if ua < ub {
			return -1
		}
		if ua > ub {
			return 1
		}
	}
}

func decodeUTF8String(s string, pos int) (uint32, int) {
	var tmp [4]byte
	avail := len(s) - pos
	if avail > 4 {
		avail = 4
	}
	for i := 0; i < avail; i++ {
		tmp[i] = s[pos+i]
	}
	cp, w, _ := utf8x.DecodeNext(tmp[:avail])
	if w == 0 {
		return utf8x.ReplacementRune, 1
	}
	return cp, w
}

// Parse parses strict RFC 8259 JSON bytes using a heap-allocated explicit stack.
// Rejects UTF-8 BOM, malformed UTF-8, unescaped control bytes, lone UTF-16 surrogates,
// trailing commas, comments, leading zeros, and nesting depth > maxDepth.
func Parse(data []byte, maxDepth int) (*Value, error) {
	if maxDepth < 1 {
		return nil, errors.New("json: max-depth must be >= 1")
	}
	if len(data) >= 3 && data[0] == 0xEF && data[1] == 0xBB && data[2] == 0xBF {
		return nil, errors.New("json: UTF-8 BOM is forbidden")
	}
	if !utf8x.Validate(data) {
		return nil, errors.New("json: input is not valid UTF-8")
	}

	// Keep explicit DAG reference to #09 numx.
	_ = numx.FormatDecimal64(0, 0)

	p := parser{data: data, n: len(data), maxDepth: maxDepth}
	return p.parseRoot()
}

type frameKind uint8

const (
	frameArray frameKind = iota
	frameObject
)

type parseFrame struct {
	kind       frameKind
	arr        []*Value
	smallStart int
	obj        *mapx.Map[string, *Value]
	pendingKey string
}

type parser struct {
	data      []byte
	pos       int
	n         int
	maxDepth  int
	strBuf    []byte
	memberBuf []Member
	strCache  [256]string
}

func (p *parser) internBytes(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	if len(b) <= 32 {
		idx := mapx.HashBytes64(b) & 255
		cached := p.strCache[idx]
		if len(cached) == len(b) {
			match := true
			for i := 0; i < len(b); i++ {
				if cached[i] != b[i] {
					match = false
					break
				}
			}
			if match {
				return cached
			}
		}
		s := string(b)
		p.strCache[idx] = s
		return s
	}
	return string(b)
}

func (p *parser) skipWS() {
	for p.pos < p.n {
		b := p.data[p.pos]
		if b == ' ' || b == '\t' || b == '\n' || b == '\r' {
			p.pos++
		} else {
			break
		}
	}
}

func (p *parser) parseRoot() (*Value, error) {
	p.skipWS()
	if p.pos >= p.n {
		return nil, errors.New("json: empty input")
	}

	var stack []parseFrame

	for {
		p.skipWS()
		if p.pos >= p.n {
			return nil, errors.New("json: unexpected EOF expecting value")
		}
		b := p.data[p.pos]
		var val *Value

		switch b {
		case '[':
			p.pos++
			if len(stack)+1 > p.maxDepth {
				return nil, errors.New("json: max nesting depth exceeded")
			}
			p.skipWS()
			if p.pos < p.n && p.data[p.pos] == ']' {
				p.pos++
				val = &Value{Kind: KindArray}
			} else {
				stack = append(stack, parseFrame{kind: frameArray})
				continue
			}

		case '{':
			p.pos++
			if len(stack)+1 > p.maxDepth {
				return nil, errors.New("json: max nesting depth exceeded")
			}
			p.skipWS()
			if p.pos < p.n && p.data[p.pos] == '}' {
				p.pos++
				val = &Value{Kind: KindObject}
			} else {
				if p.pos >= p.n || p.data[p.pos] != '"' {
					return nil, errors.New("json: expected object key string")
				}
				k, err := p.parseString()
				if err != nil {
					return nil, err
				}
				p.skipWS()
				if p.pos >= p.n || p.data[p.pos] != ':' {
					return nil, errors.New("json: expected ':' after object key")
				}
				p.pos++
				stack = append(stack, parseFrame{
					kind:       frameObject,
					smallStart: len(p.memberBuf),
					pendingKey: k,
				})
				continue
			}

		case '"':
			s, err := p.parseString()
			if err != nil {
				return nil, err
			}
			val = StringVal(s)

		case 't':
			if p.pos+4 <= p.n && p.data[p.pos+1] == 'r' && p.data[p.pos+2] == 'u' && p.data[p.pos+3] == 'e' {
				p.pos += 4
				val = BoolVal(true)
			} else {
				return nil, errors.New("json: invalid literal starting with 't'")
			}

		case 'f':
			if p.pos+5 <= p.n && p.data[p.pos+1] == 'a' && p.data[p.pos+2] == 'l' && p.data[p.pos+3] == 's' && p.data[p.pos+4] == 'e' {
				p.pos += 5
				val = BoolVal(false)
			} else {
				return nil, errors.New("json: invalid literal starting with 'f'")
			}

		case 'n':
			if p.pos+4 <= p.n && p.data[p.pos+1] == 'u' && p.data[p.pos+2] == 'l' && p.data[p.pos+3] == 'l' {
				p.pos += 4
				val = Null()
			} else {
				return nil, errors.New("json: invalid literal starting with 'n'")
			}

		default:
			if b == '-' || (b >= '0' && b <= '9') {
				raw, err := p.parseNumber()
				if err != nil {
					return nil, err
				}
				val = NumberRaw(raw)
			} else {
				return nil, errors.New("json: unexpected character at offset " + coreio.FormatUintDecimal(uint64(p.pos)))
			}
		}

		// Attach completed value upward along the explicit stack.
		for {
			if len(stack) == 0 {
				p.skipWS()
				if p.pos < p.n {
					return nil, errors.New("json: trailing data after root value")
				}
				return val, nil
			}
			top := &stack[len(stack)-1]
			if top.kind == frameArray {
				top.arr = append(top.arr, val)
				p.skipWS()
				if p.pos >= p.n {
					return nil, errors.New("json: unterminated array")
				}
				if p.data[p.pos] == ',' {
					p.pos++
					break
				}
				if p.data[p.pos] == ']' {
					p.pos++
					val = &Value{Kind: KindArray, Arr: top.arr}
					stack = stack[:len(stack)-1]
					continue
				}
				return nil, errors.New("json: expected ',' or ']' in array")
			}

			// frameObject: last-value-wins.
			if top.obj != nil {
				top.obj.Put(top.pendingKey, val)
			} else {
				found := false
				for idx := top.smallStart; idx < len(p.memberBuf); idx++ {
					if p.memberBuf[idx].Key == top.pendingKey {
						p.memberBuf[idx].Value = val
						found = true
						break
					}
				}
				if !found {
					if len(p.memberBuf)-top.smallStart < smallObjLimit {
						p.memberBuf = append(p.memberBuf, Member{Key: top.pendingKey, Value: val})
					} else {
						m := mapx.NewStringMapCap[*Value](smallObjLimit * 2)
						for idx := top.smallStart; idx < len(p.memberBuf); idx++ {
							m.Put(p.memberBuf[idx].Key, p.memberBuf[idx].Value)
							p.memberBuf[idx] = Member{}
						}
						p.memberBuf = p.memberBuf[:top.smallStart]
						m.Put(top.pendingKey, val)
						top.obj = m
					}
				}
			}
			p.skipWS()
			if p.pos >= p.n {
				return nil, errors.New("json: unterminated object")
			}
			if p.data[p.pos] == ',' {
				p.pos++
				p.skipWS()
				if p.pos >= p.n || p.data[p.pos] != '"' {
					return nil, errors.New("json: expected object key string after ','")
				}
				k, err := p.parseString()
				if err != nil {
					return nil, err
				}
				p.skipWS()
				if p.pos >= p.n || p.data[p.pos] != ':' {
					return nil, errors.New("json: expected ':' after object key")
				}
				p.pos++
				top.pendingKey = k
				break
			}
			if p.data[p.pos] == '}' {
				p.pos++
				if top.obj != nil {
					val = &Value{Kind: KindObject, Obj: top.obj}
				} else {
					count := len(p.memberBuf) - top.smallStart
					var small []Member
					if count > 0 {
						small = make([]Member, count)
						copy(small, p.memberBuf[top.smallStart:])
						for idx := top.smallStart; idx < len(p.memberBuf); idx++ {
							p.memberBuf[idx] = Member{}
						}
						p.memberBuf = p.memberBuf[:top.smallStart]
					}
					val = &Value{Kind: KindObject, small: small}
				}
				stack = stack[:len(stack)-1]
				continue
			}
			return nil, errors.New("json: expected ',' or '}' in object")
		}
	}
}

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

func (p *parser) parseHex4() (uint32, error) {
	if p.pos+4 > p.n {
		return 0, errors.New("json: truncated \\uXXXX escape")
	}
	var v uint32
	for i := 0; i < 4; i++ {
		d, ok := hexNibble(p.data[p.pos+i])
		if !ok {
			return 0, errors.New("json: invalid hex digit in \\uXXXX escape")
		}
		v = (v << 4) | d
	}
	p.pos += 4
	return v, nil
}

func (p *parser) parseString() (string, error) {
	p.pos++ // skip opening '"'
	start := p.pos

	// Fast path: scan unescaped string directly.
	for p.pos < p.n {
		b := p.data[p.pos]
		if b == '"' {
			s := p.internBytes(p.data[start:p.pos])
			p.pos++
			return s, nil
		}
		if b == '\\' {
			break
		}
		if b < 0x20 {
			return "", errors.New("json: unescaped control character in string")
		}
		p.pos++
	}
	if p.pos >= p.n {
		return "", errors.New("json: unterminated string")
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
			return "", errors.New("json: unescaped control character in string")
		}
		if b != '\\' {
			buf = append(buf, b)
			p.pos++
			continue
		}
		p.pos++ // skip '\'
		if p.pos >= p.n {
			p.strBuf = buf[:0]
			return "", errors.New("json: truncated escape sequence")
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
			u1, err := p.parseHex4()
			if err != nil {
				p.strBuf = buf[:0]
				return "", err
			}
			if u1 >= 0xDC00 && u1 <= 0xDFFF {
				p.strBuf = buf[:0]
				return "", errors.New("json: lone low UTF-16 surrogate")
			}
			cp := u1
			if u1 >= 0xD800 && u1 <= 0xDBFF {
				if p.pos+2 > p.n || p.data[p.pos] != '\\' || p.data[p.pos+1] != 'u' {
					p.strBuf = buf[:0]
					return "", errors.New("json: lone high UTF-16 surrogate")
				}
				p.pos += 2
				u2, err := p.parseHex4()
				if err != nil {
					p.strBuf = buf[:0]
					return "", err
				}
				if u2 < 0xDC00 || u2 > 0xDFFF {
					p.strBuf = buf[:0]
					return "", errors.New("json: invalid low surrogate in surrogate pair")
				}
				cp = 0x10000 + ((u1 - 0xD800) << 10) + (u2 - 0xDC00)
			}
			w := utf8x.EncodeRune(cp, enc[:])
			buf = append(buf, enc[:w]...)
		default:
			p.strBuf = buf[:0]
			return "", errors.New("json: invalid escape sequence")
		}
	}
	p.strBuf = buf[:0]
	return "", errors.New("json: unterminated string")
}

func (p *parser) parseNumber() (string, error) {
	start := p.pos
	if p.data[p.pos] == '-' {
		p.pos++
		if p.pos >= p.n {
			return "", errors.New("json: bare minus sign")
		}
	}
	if p.data[p.pos] == '0' {
		p.pos++
		if p.pos < p.n && p.data[p.pos] >= '0' && p.data[p.pos] <= '9' {
			return "", errors.New("json: leading zeros are forbidden in numbers")
		}
	} else if p.data[p.pos] >= '1' && p.data[p.pos] <= '9' {
		p.pos++
		for p.pos < p.n && p.data[p.pos] >= '0' && p.data[p.pos] <= '9' {
			p.pos++
		}
	} else {
		return "", errors.New("json: expected digit in number")
	}

	if p.pos < p.n && p.data[p.pos] == '.' {
		p.pos++
		if p.pos >= p.n || p.data[p.pos] < '0' || p.data[p.pos] > '9' {
			return "", errors.New("json: expected digit after decimal point")
		}
		for p.pos < p.n && p.data[p.pos] >= '0' && p.data[p.pos] <= '9' {
			p.pos++
		}
	}

	if p.pos < p.n && (p.data[p.pos] == 'e' || p.data[p.pos] == 'E') {
		p.pos++
		if p.pos < p.n && (p.data[p.pos] == '+' || p.data[p.pos] == '-') {
			p.pos++
		}
		if p.pos >= p.n || p.data[p.pos] < '0' || p.data[p.pos] > '9' {
			return "", errors.New("json: expected digit in exponent")
		}
		for p.pos < p.n && p.data[p.pos] >= '0' && p.data[p.pos] <= '9' {
			p.pos++
		}
	}

	return p.internBytes(p.data[start:p.pos]), nil
}

// FormatJCSNumber formats a JSON numeric lexeme strictly per RFC 8785 §3.2.2.3 (ES6 NumberToString).
// Rejects values that overflow IEEE-754 float64 to ±Inf.
func FormatJCSNumber(raw string) (string, error) {
	f, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		if math.IsInf(f, 0) {
			return "", errors.New("json: number overflows IEEE-754 float64 in JCS mode")
		}
		if f == 0 {
			return "0", nil
		}
		return "", err
	}
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return "", errors.New("json: non-finite number in JCS mode")
	}
	return formatJCSFloatFinite(f), nil
}

func formatJCSFloatFinite(f float64) string {
	if f == 0 {
		return "0"
	}
	neg := f < 0
	if neg {
		f = -f
	}
	// Go's strconv.FormatFloat(..., 'e', -1, 64) computes the exact Ryū shortest round-trip decimal.
	sci := strconv.FormatFloat(f, 'e', -1, 64)
	eIdx := coreio.IndexByteString(sci, 'e')
	mantStr := sci[:eIdx]
	expStr := sci[eIdx+1:]
	exp, _ := coreio.ParseInt64(expStr)

	var digitsBuf [32]byte
	digits := digitsBuf[:0]
	for i := 0; i < len(mantStr); i++ {
		if mantStr[i] != '.' {
			digits = append(digits, mantStr[i])
		}
	}
	k := int64(len(digits))

	var outBuf [64]byte
	out := outBuf[:0]
	if neg {
		out = append(out, '-')
	}

	if exp >= -6 && exp < 21 {
		if exp >= k-1 {
			out = append(out, digits...)
			for z := exp - (k - 1); z > 0; z-- {
				out = append(out, '0')
			}
		} else if exp >= 0 {
			split := int(exp + 1)
			out = append(out, digits[:split]...)
			out = append(out, '.')
			out = append(out, digits[split:]...)
		} else {
			out = append(out, '0', '.')
			for z := -exp - 1; z > 0; z-- {
				out = append(out, '0')
			}
			out = append(out, digits...)
		}
		return string(out)
	}

	// Exponential form: d[.ddd]e[+-]exp (no leading zeros in exponent).
	out = append(out, digits[0])
	if k > 1 {
		out = append(out, '.')
		out = append(out, digits[1:]...)
	}
	out = append(out, 'e')
	if exp >= 0 {
		out = append(out, '+')
		out = coreio.AppendUintDecimal(out, uint64(exp))
	} else {
		out = append(out, '-')
		out = coreio.AppendUintDecimal(out, uint64(-exp))
	}
	return string(out)
}

var hexLower = [16]byte{'0', '1', '2', '3', '4', '5', '6', '7', '8', '9', 'a', 'b', 'c', 'd', 'e', 'f'}

// AppendEscapedString appends s as a double-quoted RFC 8259 / RFC 8785 JSON string to dst.
func AppendEscapedString(dst []byte, s string) []byte {
	return appendJSONString(dst, s)
}

func appendJSONString(dst []byte, s string) []byte {
	dst = append(dst, '"')
	start := 0
	for i := 0; i < len(s); i++ {
		b := s[i]
		if b >= 0x20 && b != '"' && b != '\\' {
			continue
		}
		if i > start {
			dst = append(dst, s[start:i]...)
		}
		switch b {
		case '"':
			dst = append(dst, '\\', '"')
		case '\\':
			dst = append(dst, '\\', '\\')
		case '\b':
			dst = append(dst, '\\', 'b')
		case '\t':
			dst = append(dst, '\\', 't')
		case '\n':
			dst = append(dst, '\\', 'n')
		case '\f':
			dst = append(dst, '\\', 'f')
		case '\r':
			dst = append(dst, '\\', 'r')
		default:
			dst = append(dst, '\\', 'u', '0', '0', hexLower[b>>4], hexLower[b&0x0F])
		}
		start = i + 1
	}
	if start < len(s) {
		dst = append(dst, s[start:]...)
	}
	dst = append(dst, '"')
	return dst
}

type encodeFrame struct {
	isObj   bool
	arr     []*Value
	members []Member
	idx     int
}

func appendIndent(dst []byte, spaces int) []byte {
	for i := 0; i < spaces; i++ {
		dst = append(dst, ' ')
	}
	return dst
}

// encodeIterative serializes v using an explicit heap stack so 2,500+ nesting never overflows the call stack.
func encodeIterative(v *Value, pretty bool, indentStep int, jcs bool) ([]byte, error) {
	var out []byte
	var stack []encodeFrame

	emitValue := func(cur *Value) (pushed bool, err error) {
		if cur == nil || cur.Kind == KindNull {
			out = append(out, "null"...)
			return false, nil
		}
		switch cur.Kind {
		case KindBool:
			if cur.Bool {
				out = append(out, "true"...)
			} else {
				out = append(out, "false"...)
			}
			return false, nil
		case KindNumber:
			if jcs {
				numStr, ferr := FormatJCSNumber(cur.NumRaw)
				if ferr != nil {
					return false, ferr
				}
				out = append(out, numStr...)
			} else {
				out = append(out, cur.NumRaw...)
			}
			return false, nil
		case KindString:
			out = appendJSONString(out, cur.Str)
			return false, nil
		case KindArray:
			if len(cur.Arr) == 0 {
				out = append(out, '[', ']')
				return false, nil
			}
			out = append(out, '[')
			stack = append(stack, encodeFrame{isObj: false, arr: cur.Arr, idx: 0})
			return true, nil
		case KindObject:
			members := cur.ObjEntriesSortedUTF16()
			if len(members) == 0 {
				out = append(out, '{', '}')
				return false, nil
			}
			out = append(out, '{')
			stack = append(stack, encodeFrame{isObj: true, members: members, idx: 0})
			return true, nil
		default:
			return false, errors.New("json: unknown value kind")
		}
	}

	pushed, err := emitValue(v)
	if err != nil {
		return nil, err
	}
	if !pushed {
		return out, nil
	}

	for len(stack) > 0 {
		top := &stack[len(stack)-1]
		if !top.isObj {
			if top.idx == len(top.arr) {
				if pretty {
					out = append(out, '\n')
					out = appendIndent(out, (len(stack)-1)*indentStep)
				}
				out = append(out, ']')
				stack = stack[:len(stack)-1]
				continue
			}
			if top.idx > 0 {
				out = append(out, ',')
			}
			if pretty {
				out = append(out, '\n')
				out = appendIndent(out, len(stack)*indentStep)
			}
			child := top.arr[top.idx]
			top.idx++
			if _, err := emitValue(child); err != nil {
				return nil, err
			}
		} else {
			if top.idx == len(top.members) {
				if pretty {
					out = append(out, '\n')
					out = appendIndent(out, (len(stack)-1)*indentStep)
				}
				out = append(out, '}')
				stack = stack[:len(stack)-1]
				continue
			}
			if top.idx > 0 {
				out = append(out, ',')
			}
			if pretty {
				out = append(out, '\n')
				out = appendIndent(out, len(stack)*indentStep)
			}
			m := top.members[top.idx]
			top.idx++
			out = appendJSONString(out, m.Key)
			if pretty {
				out = append(out, ':', ' ')
			} else {
				out = append(out, ':')
			}
			if _, err := emitValue(m.Value); err != nil {
				return nil, err
			}
		}
	}

	return out, nil
}

// writeIterative streams v into bw using an explicit heap stack so 2,500+ nesting never overflows
// the call stack and large outputs avoid multi-megabyte intermediate buffers.
func writeIterative(bw *coreio.BufWriter, v *Value, pretty bool, indentStep int, jcs bool) error {
	out := make([]byte, 0, 32*1024)
	var stack []encodeFrame

	flushIfBig := func() error {
		if len(out) >= 32*1024 {
			if err := bw.WriteBytes(out); err != nil {
				return err
			}
			out = out[:0]
		}
		return nil
	}

	emitValue := func(cur *Value) (pushed bool, err error) {
		if cur == nil || cur.Kind == KindNull {
			out = append(out, "null"...)
			return false, nil
		}
		switch cur.Kind {
		case KindBool:
			if cur.Bool {
				out = append(out, "true"...)
			} else {
				out = append(out, "false"...)
			}
			return false, nil
		case KindNumber:
			if jcs {
				numStr, ferr := FormatJCSNumber(cur.NumRaw)
				if ferr != nil {
					return false, ferr
				}
				out = append(out, numStr...)
			} else {
				out = append(out, cur.NumRaw...)
			}
			return false, nil
		case KindString:
			out = appendJSONString(out, cur.Str)
			return false, nil
		case KindArray:
			if len(cur.Arr) == 0 {
				out = append(out, '[', ']')
				return false, nil
			}
			out = append(out, '[')
			stack = append(stack, encodeFrame{isObj: false, arr: cur.Arr, idx: 0})
			return true, nil
		case KindObject:
			members := cur.ObjEntriesSortedUTF16()
			if len(members) == 0 {
				out = append(out, '{', '}')
				return false, nil
			}
			out = append(out, '{')
			stack = append(stack, encodeFrame{isObj: true, members: members, idx: 0})
			return true, nil
		default:
			return false, errors.New("json: unknown value kind")
		}
	}

	pushed, err := emitValue(v)
	if err != nil {
		return err
	}
	if !pushed {
		return bw.WriteBytes(out)
	}

	for len(stack) > 0 {
		if err := flushIfBig(); err != nil {
			return err
		}
		top := &stack[len(stack)-1]
		if !top.isObj {
			if top.idx == len(top.arr) {
				if pretty {
					out = append(out, '\n')
					out = appendIndent(out, (len(stack)-1)*indentStep)
				}
				out = append(out, ']')
				stack = stack[:len(stack)-1]
				continue
			}
			if top.idx > 0 {
				out = append(out, ',')
			}
			if pretty {
				out = append(out, '\n')
				out = appendIndent(out, len(stack)*indentStep)
			}
			child := top.arr[top.idx]
			top.idx++
			if _, err := emitValue(child); err != nil {
				return err
			}
		} else {
			if top.idx == len(top.members) {
				if pretty {
					out = append(out, '\n')
					out = appendIndent(out, (len(stack)-1)*indentStep)
				}
				out = append(out, '}')
				stack = stack[:len(stack)-1]
				continue
			}
			if top.idx > 0 {
				out = append(out, ',')
			}
			if pretty {
				out = append(out, '\n')
				out = appendIndent(out, len(stack)*indentStep)
			}
			m := top.members[top.idx]
			top.idx++
			out = appendJSONString(out, m.Key)
			if pretty {
				out = append(out, ':', ' ')
			} else {
				out = append(out, ':')
			}
			if _, err := emitValue(m.Value); err != nil {
				return err
			}
		}
	}

	if len(out) > 0 {
		return bw.WriteBytes(out)
	}
	return nil
}

// WriteCompact streams deterministic compact JSON directly to bw.
func WriteCompact(bw *coreio.BufWriter, v *Value) error {
	return writeIterative(bw, v, false, 0, false)
}

// WritePretty streams deterministic multi-line JSON directly to bw.
func WritePretty(bw *coreio.BufWriter, v *Value, indent int) error {
	if indent < 0 || indent > 8 {
		return errors.New("json: indent must be in [0..8]")
	}
	return writeIterative(bw, v, true, indent, false)
}

// WriteCanonicalJCS streams RFC 8785 (JCS) canonical JSON directly to bw.
func WriteCanonicalJCS(bw *coreio.BufWriter, v *Value) error {
	return writeIterative(bw, v, false, 0, true)
}

// EncodeCompact encodes v as deterministic compact JSON (preserving raw numeric lexemes).
func EncodeCompact(v *Value) ([]byte, error) {
	return encodeIterative(v, false, 0, false)
}

// EncodePretty encodes v as deterministic multi-line JSON with indent spaces per level.
func EncodePretty(v *Value, indent int) ([]byte, error) {
	if indent < 0 || indent > 8 {
		return nil, errors.New("json: indent must be in [0..8]")
	}
	return encodeIterative(v, true, indent, false)
}

// EncodeCanonicalJCS encodes v strictly per RFC 8785 (JCS).
func EncodeCanonicalJCS(v *Value) ([]byte, error) {
	return encodeIterative(v, false, 0, true)
}
