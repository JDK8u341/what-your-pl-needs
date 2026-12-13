package jsonpatch

import (
	"errors"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/clispec"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
)

// ParsePointer parses an RFC 6901 JSON Pointer into unescaped reference tokens.
// "" -> []string{}; non-empty pointers must begin with '/'.
func ParsePointer(ptr string) ([]string, error) {
	if len(ptr) == 0 {
		return nil, nil
	}
	if ptr[0] != '/' {
		return nil, errors.New("jsonpointer: non-empty pointer must start with '/'")
	}
	var tokens []string
	pos := 1
	for pos <= len(ptr) {
		rel := coreio.IndexByteString(ptr[pos:], '/')
		var raw string
		var done bool
		if rel < 0 {
			raw = ptr[pos:]
			done = true
		} else {
			raw = ptr[pos : pos+rel]
			pos += rel + 1
		}
		tok, err := unescapeToken(raw)
		if err != nil {
			return nil, err
		}
		tokens = append(tokens, tok)
		if done {
			break
		}
	}
	return tokens, nil
}

func unescapeToken(raw string) (string, error) {
	if coreio.IndexByteString(raw, '~') < 0 {
		return raw, nil
	}
	buf := make([]byte, 0, len(raw))
	for i := 0; i < len(raw); i++ {
		if raw[i] == '~' {
			if i+1 >= len(raw) {
				return "", errors.New("jsonpointer: dangling '~' escape")
			}
			switch raw[i+1] {
			case '0':
				buf = append(buf, '~')
			case '1':
				buf = append(buf, '/')
			default:
				return "", errors.New("jsonpointer: invalid escape ~" + string(raw[i+1]))
			}
			i++
			continue
		}
		buf = append(buf, raw[i])
	}
	return string(buf), nil
}

// EscapeToken escapes '~' -> "~0" and '/' -> "~1" per RFC 6901 §3.
func EscapeToken(tok string) string {
	needs := false
	for i := 0; i < len(tok); i++ {
		if tok[i] == '~' || tok[i] == '/' {
			needs = true
			break
		}
	}
	if !needs {
		return tok
	}
	buf := make([]byte, 0, len(tok)+4)
	for i := 0; i < len(tok); i++ {
		switch tok[i] {
		case '~':
			buf = append(buf, '~', '0')
		case '/':
			buf = append(buf, '~', '1')
		default:
			buf = append(buf, tok[i])
		}
	}
	return string(buf)
}

// ParseArrayIndex validates an RFC 6901 array index token (`0|[1-9][0-9]*`).
func ParseArrayIndex(tok string) (int, bool) {
	if len(tok) == 0 {
		return 0, false
	}
	if tok == "0" {
		return 0, true
	}
	if tok[0] < '1' || tok[0] > '9' {
		return 0, false
	}
	v, ok := coreio.ParseUint64(tok)
	if !ok || v > 1<<30 {
		return 0, false
	}
	return int(v), true
}

// ResolvePointer evaluates RFC 6901 pointer ptr against doc.
func ResolvePointer(doc *jsonx.Value, ptr string) (*jsonx.Value, error) {
	tokens, err := ParsePointer(ptr)
	if err != nil {
		return nil, err
	}
	return resolveTokens(doc, tokens)
}

func resolveTokens(doc *jsonx.Value, tokens []string) (*jsonx.Value, error) {
	cur := doc
	for _, tok := range tokens {
		if cur == nil {
			return nil, errors.New("jsonpointer: cannot traverse null")
		}
		switch cur.Kind {
		case jsonx.KindObject:
			next, ok := cur.ObjGet(tok)
			if !ok {
				return nil, errors.New("jsonpointer: object key not found: " + tok)
			}
			cur = next
		case jsonx.KindArray:
			idx, ok := ParseArrayIndex(tok)
			if !ok || idx >= len(cur.Arr) {
				return nil, errors.New("jsonpointer: invalid or out-of-bounds array index: " + tok)
			}
			cur = cur.Arr[idx]
		default:
			return nil, errors.New("jsonpointer: cannot traverse primitive value at token " + tok)
		}
	}
	return cur, nil
}

// NormalizeDecimal normalizes any valid JSON number lexeme into canonical (neg, sigDigits, exp)
// so exact mathematical equality (1 == 1.0 == 1e0, -0 == 0) holds even beyond 53-bit float precision.
func NormalizeDecimal(raw string) (neg bool, sig string, exp int64) {
	pos := 0
	if pos < len(raw) && raw[pos] == '-' {
		neg = true
		pos++
	}
	var digits []byte
	fracLen := int64(0)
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
	var parsedExp int64
	if pos < len(raw) {
		parsedExp, _ = coreio.ParseInt64(raw[pos:])
	}
	exp = parsedExp - fracLen

	// Strip leading zeros.
	lo := 0
	for lo < len(digits) && digits[lo] == '0' {
		lo++
	}
	if lo == len(digits) {
		return false, "0", 0
	}
	digits = digits[lo:]

	// Strip trailing zeros and adjust exponent.
	hi := len(digits)
	for hi > 0 && digits[hi-1] == '0' {
		hi--
		exp++
	}
	return neg, string(digits[:hi]), exp
}

// NumbersEqual compares two JSON numeric lexemes for exact mathematical equality.
func NumbersEqual(rawA, rawB string) bool {
	if rawA == rawB {
		return true
	}
	na, sa, ea := NormalizeDecimal(rawA)
	nb, sb, eb := NormalizeDecimal(rawB)
	return na == nb && ea == eb && sa == sb
}

// DeepEqual checks RFC 6902 §4.6 deep structural equality between two JSON values.
func DeepEqual(a, b *jsonx.Value) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil || a.Kind != b.Kind {
		return false
	}
	switch a.Kind {
	case jsonx.KindNull:
		return true
	case jsonx.KindBool:
		return a.Bool == b.Bool
	case jsonx.KindNumber:
		return NumbersEqual(a.NumRaw, b.NumRaw)
	case jsonx.KindString:
		return a.Str == b.Str
	case jsonx.KindArray:
		if len(a.Arr) != len(b.Arr) {
			return false
		}
		for i := range a.Arr {
			if !DeepEqual(a.Arr[i], b.Arr[i]) {
				return false
			}
		}
		return true
	case jsonx.KindObject:
		if a.ObjLen() != b.ObjLen() {
			return false
		}
		if a.ObjLen() == 0 {
			return true
		}
		equal := true
		a.ObjForEach(func(k string, va *jsonx.Value) {
			if !equal {
				return
			}
			vb, ok := b.ObjGet(k)
			if !ok || !DeepEqual(va, vb) {
				equal = false
			}
		})
		return equal
	default:
		return false
	}
}

// DeepClone creates a completely independent deep copy of v (prevents shallow-alias mutations).
func DeepClone(v *jsonx.Value) *jsonx.Value {
	if v == nil {
		return nil
	}
	switch v.Kind {
	case jsonx.KindNull:
		return jsonx.Null()
	case jsonx.KindBool:
		return jsonx.BoolVal(v.Bool)
	case jsonx.KindNumber:
		return jsonx.NumberRaw(v.NumRaw)
	case jsonx.KindString:
		return jsonx.StringVal(v.Str)
	case jsonx.KindArray:
		cp := make([]*jsonx.Value, len(v.Arr))
		for i, elem := range v.Arr {
			cp[i] = DeepClone(elem)
		}
		return jsonx.ArrayVal(cp)
	case jsonx.KindObject:
		if v.ObjLen() > 8 {
			nm := mapx.NewStringMapCap[*jsonx.Value](v.ObjLen())
			v.ObjForEach(func(k string, val *jsonx.Value) {
				nm.Put(k, DeepClone(val))
			})
			return &jsonx.Value{Kind: jsonx.KindObject, Obj: nm}
		}
		out := jsonx.ObjectVal()
		v.ObjForEach(func(k string, val *jsonx.Value) {
			out.ObjSet(k, DeepClone(val))
		})
		return out
	default:
		return jsonx.Null()
	}
}

func isProperPrefix(fromTokens, pathTokens []string) bool {
	if len(pathTokens) <= len(fromTokens) {
		return false
	}
	for i := 0; i < len(fromTokens); i++ {
		if fromTokens[i] != pathTokens[i] {
			return false
		}
	}
	return true
}

func opAdd(root *jsonx.Value, tokens []string, val *jsonx.Value) (*jsonx.Value, error) {
	if len(tokens) == 0 {
		return DeepClone(val), nil
	}
	parent, err := resolveTokens(root, tokens[:len(tokens)-1])
	if err != nil {
		return nil, err
	}
	last := tokens[len(tokens)-1]
	switch parent.Kind {
	case jsonx.KindObject:
		parent.ObjSet(last, DeepClone(val))
		return root, nil
	case jsonx.KindArray:
		if last == "-" {
			parent.Arr = append(parent.Arr, DeepClone(val))
			return root, nil
		}
		idx, ok := ParseArrayIndex(last)
		if !ok || idx > len(parent.Arr) {
			return nil, errors.New("add: invalid array index: " + last)
		}
		parent.Arr = append(parent.Arr, nil)
		copy(parent.Arr[idx+1:], parent.Arr[idx:])
		parent.Arr[idx] = DeepClone(val)
		return root, nil
	default:
		return nil, errors.New("add: parent is not an object or array")
	}
}

func opRemove(root *jsonx.Value, tokens []string) (*jsonx.Value, *jsonx.Value, error) {
	if len(tokens) == 0 {
		return nil, nil, errors.New("remove: cannot remove root document")
	}
	parent, err := resolveTokens(root, tokens[:len(tokens)-1])
	if err != nil {
		return nil, nil, err
	}
	last := tokens[len(tokens)-1]
	switch parent.Kind {
	case jsonx.KindObject:
		removed, ok := parent.ObjDelete(last)
		if !ok {
			return nil, nil, errors.New("remove: object key not found: " + last)
		}
		return root, removed, nil
	case jsonx.KindArray:
		idx, ok := ParseArrayIndex(last)
		if !ok || idx >= len(parent.Arr) {
			return nil, nil, errors.New("remove: invalid or out-of-bounds array index: " + last)
		}
		removed := parent.Arr[idx]
		copy(parent.Arr[idx:], parent.Arr[idx+1:])
		parent.Arr[len(parent.Arr)-1] = nil
		parent.Arr = parent.Arr[:len(parent.Arr)-1]
		return root, removed, nil
	default:
		return nil, nil, errors.New("remove: parent is not an object or array")
	}
}

func opReplace(root *jsonx.Value, tokens []string, val *jsonx.Value) (*jsonx.Value, error) {
	if len(tokens) == 0 {
		return DeepClone(val), nil
	}
	parent, err := resolveTokens(root, tokens[:len(tokens)-1])
	if err != nil {
		return nil, err
	}
	last := tokens[len(tokens)-1]
	switch parent.Kind {
	case jsonx.KindObject:
		if !parent.ObjHas(last) {
			return nil, errors.New("replace: object key not found: " + last)
		}
		parent.ObjSet(last, DeepClone(val))
		return root, nil
	case jsonx.KindArray:
		idx, ok := ParseArrayIndex(last)
		if !ok || idx >= len(parent.Arr) {
			return nil, errors.New("replace: invalid or out-of-bounds array index: " + last)
		}
		parent.Arr[idx] = DeepClone(val)
		return root, nil
	default:
		return nil, errors.New("replace: parent is not an object or array")
	}
}

// ApplyAtomic applies an RFC 6902 patch array atomically to doc without mutating doc.
// If any operation fails, returns an error naming the 0-based op index.
func ApplyAtomic(doc *jsonx.Value, patchArr *jsonx.Value) (*jsonx.Value, error) {
	// Keep explicit DAG reference to #12 clispec.
	_ = clispec.PositionalSpec{}

	if patchArr == nil || patchArr.Kind != jsonx.KindArray {
		return nil, errors.New("jsonpatch: patch document must be a JSON array")
	}

	working := DeepClone(doc)

	for idx, opVal := range patchArr.Arr {
		prefix := "op " + coreio.FormatUintDecimal(uint64(idx))
		if opVal == nil || opVal.Kind != jsonx.KindObject {
			return nil, errors.New(prefix + ": operation must be a JSON object")
		}
		opNameVal, ok := opVal.ObjGet("op")
		if !ok || opNameVal.Kind != jsonx.KindString {
			return nil, errors.New(prefix + ": missing string 'op' field")
		}
		pathVal, ok := opVal.ObjGet("path")
		if !ok || pathVal.Kind != jsonx.KindString {
			return nil, errors.New(prefix + " (" + opNameVal.Str + "): missing string 'path' field")
		}
		pathTokens, err := ParsePointer(pathVal.Str)
		if err != nil {
			return nil, errors.New(prefix + " (" + opNameVal.Str + "): " + err.Error())
		}

		switch opNameVal.Str {
		case "add":
			val, hasVal := opVal.ObjGet("value")
			if !hasVal {
				return nil, errors.New(prefix + " (add): missing 'value' field")
			}
			next, err := opAdd(working, pathTokens, val)
			if err != nil {
				return nil, errors.New(prefix + " (add): " + err.Error())
			}
			working = next

		case "remove":
			next, _, err := opRemove(working, pathTokens)
			if err != nil {
				return nil, errors.New(prefix + " (remove): " + err.Error())
			}
			working = next

		case "replace":
			val, hasVal := opVal.ObjGet("value")
			if !hasVal {
				return nil, errors.New(prefix + " (replace): missing 'value' field")
			}
			next, err := opReplace(working, pathTokens, val)
			if err != nil {
				return nil, errors.New(prefix + " (replace): " + err.Error())
			}
			working = next

		case "move":
			fromVal, ok := opVal.ObjGet("from")
			if !ok || fromVal.Kind != jsonx.KindString {
				return nil, errors.New(prefix + " (move): missing string 'from' field")
			}
			fromTokens, err := ParsePointer(fromVal.Str)
			if err != nil {
				return nil, errors.New(prefix + " (move): " + err.Error())
			}
			if isProperPrefix(fromTokens, pathTokens) {
				return nil, errors.New(prefix + " (move): cannot move value into its own descendant")
			}
			if fromVal.Str == pathVal.Str {
				if _, err := resolveTokens(working, fromTokens); err != nil {
					return nil, errors.New(prefix + " (move): " + err.Error())
				}
				continue
			}
			afterRem, removed, err := opRemove(working, fromTokens)
			if err != nil {
				return nil, errors.New(prefix + " (move): " + err.Error())
			}
			next, err := opAdd(afterRem, pathTokens, removed)
			if err != nil {
				return nil, errors.New(prefix + " (move): " + err.Error())
			}
			working = next

		case "copy":
			fromVal, ok := opVal.ObjGet("from")
			if !ok || fromVal.Kind != jsonx.KindString {
				return nil, errors.New(prefix + " (copy): missing string 'from' field")
			}
			fromTokens, err := ParsePointer(fromVal.Str)
			if err != nil {
				return nil, errors.New(prefix + " (copy): " + err.Error())
			}
			src, err := resolveTokens(working, fromTokens)
			if err != nil {
				return nil, errors.New(prefix + " (copy): " + err.Error())
			}
			next, err := opAdd(working, pathTokens, DeepClone(src))
			if err != nil {
				return nil, errors.New(prefix + " (copy): " + err.Error())
			}
			working = next

		case "test":
			val, hasVal := opVal.ObjGet("value")
			if !hasVal {
				return nil, errors.New(prefix + " (test): missing 'value' field")
			}
			target, err := resolveTokens(working, pathTokens)
			if err != nil {
				return nil, errors.New(prefix + " (test): " + err.Error())
			}
			if !DeepEqual(target, val) {
				return nil, errors.New(prefix + " (test): value mismatch at " + pathVal.Str)
			}

		default:
			return nil, errors.New(prefix + ": unsupported op: " + opNameVal.Str)
		}
	}

	return working, nil
}

// Diff computes a valid RFC 6902 JSON Patch array transforming from into to.
func Diff(from, to *jsonx.Value) *jsonx.Value {
	var ops []*jsonx.Value
	diffRec(from, to, "", &ops)
	return jsonx.ArrayVal(ops)
}

func makeOp(op, path string, val *jsonx.Value) *jsonx.Value {
	o := jsonx.ObjectVal()
	o.ObjSet("op", jsonx.StringVal(op))
	o.ObjSet("path", jsonx.StringVal(path))
	if val != nil {
		o.ObjSet("value", DeepClone(val))
	}
	return o
}

func diffRec(from, to *jsonx.Value, ptr string, ops *[]*jsonx.Value) {
	if DeepEqual(from, to) {
		return
	}
	if from != nil && to != nil && from.Kind == jsonx.KindObject && to.Kind == jsonx.KindObject {
		fromEntries := from.ObjEntriesSortedUTF16()
		toEntries := to.ObjEntriesSortedUTF16()

		for _, m := range fromEntries {
			childPtr := ptr + "/" + EscapeToken(m.Key)
			toVal, exists := to.ObjGet(m.Key)
			if !exists {
				*ops = append(*ops, makeOp("remove", childPtr, nil))
			} else {
				diffRec(m.Value, toVal, childPtr, ops)
			}
		}
		for _, m := range toEntries {
			if !from.ObjHas(m.Key) {
				childPtr := ptr + "/" + EscapeToken(m.Key)
				*ops = append(*ops, makeOp("add", childPtr, m.Value))
			}
		}
		return
	}

	if from != nil && to != nil && from.Kind == jsonx.KindArray && to.Kind == jsonx.KindArray {
		minLen := len(from.Arr)
		if len(to.Arr) < minLen {
			minLen = len(to.Arr)
		}
		for i := 0; i < minLen; i++ {
			childPtr := ptr + "/" + coreio.FormatUintDecimal(uint64(i))
			diffRec(from.Arr[i], to.Arr[i], childPtr, ops)
		}
		if len(to.Arr) > len(from.Arr) {
			for i := len(from.Arr); i < len(to.Arr); i++ {
				*ops = append(*ops, makeOp("add", ptr+"/-", to.Arr[i]))
			}
		} else if len(from.Arr) > len(to.Arr) {
			for i := len(from.Arr) - 1; i >= len(to.Arr); i-- {
				childPtr := ptr + "/" + coreio.FormatUintDecimal(uint64(i))
				*ops = append(*ops, makeOp("remove", childPtr, nil))
			}
		}
		return
	}

	*ops = append(*ops, makeOp("replace", ptr, to))
}
