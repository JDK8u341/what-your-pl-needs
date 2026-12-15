package prettyx

import (
	"errors"
	"math"
	"strconv"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/sortx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/tomlx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/unicodex"
)

// Kind enumerates the algebraic Doc IR constructors.
type Kind uint8

const (
	KindNil Kind = iota
	KindText
	KindLine
	KindSoftLine
	KindHardLine
	KindNest
	KindGroup
	KindConcat
)

// Doc is an algebraic Wadler-Lindig pretty-printing document node.
type Doc struct {
	Kind        Kind
	TextStr     string
	visualWidth int
	Indent      int
	Child       *Doc
	Items       []*Doc
}

var (
	docNil      = &Doc{Kind: KindNil}
	docLine     = &Doc{Kind: KindLine}
	docSoftLine = &Doc{Kind: KindSoftLine}
	docHardLine = &Doc{Kind: KindHardLine}
)

func computeVisualWidth(s string) int {
	for i := 0; i < len(s); i++ {
		b := s[i]
		if b < 0x20 || b >= 0x7F {
			return unicodex.StringWidth(s)
		}
	}
	return len(s)
}

// Nil returns the empty Doc node.
func Nil() *Doc { return docNil }

// Text returns a literal Doc node whose display width is measured via #18 unicodex.
func Text(s string) *Doc {
	if len(s) == 0 {
		return docNil
	}
	return &Doc{
		Kind:        KindText,
		TextStr:     s,
		visualWidth: computeVisualWidth(s),
	}
}

// Line emits " " in Flat mode and "\n" + indent spaces in Break mode.
func Line() *Doc { return docLine }

// SoftLine emits "" in Flat mode and "\n" + indent spaces in Break mode.
func SoftLine() *Doc { return docSoftLine }

// HardLine always emits "\n" + indent spaces and forces enclosing Groups to break.
func HardLine() *Doc { return docHardLine }

// Nest increases indentation by n spaces for child doc.
func Nest(n int, doc *Doc) *Doc {
	if doc == nil {
		doc = docNil
	}
	return &Doc{Kind: KindNest, Indent: n, Child: doc}
}

// Group attempts to lay out doc in Flat mode if it fits on the current line.
func Group(doc *Doc) *Doc {
	if doc == nil {
		doc = docNil
	}
	return &Doc{Kind: KindGroup, Child: doc}
}

// Concat concatenates items sequentially left-to-right.
func Concat(items ...*Doc) *Doc {
	if len(items) == 0 {
		return docNil
	}
	if len(items) == 1 {
		if items[0] == nil {
			return docNil
		}
		return items[0]
	}
	return &Doc{Kind: KindConcat, Items: items}
}

// Join joins items with sep inserted between adjacent elements.
func Join(items []*Doc, sep *Doc) *Doc {
	if len(items) == 0 {
		return docNil
	}
	if len(items) == 1 {
		if items[0] == nil {
			return docNil
		}
		return items[0]
	}
	out := make([]*Doc, 0, len(items)*2-1)
	for i, it := range items {
		if i > 0 {
			out = append(out, sep)
		}
		if it == nil {
			out = append(out, docNil)
		} else {
			out = append(out, it)
		}
	}
	return &Doc{Kind: KindConcat, Items: out}
}

type layoutCmd struct {
	indent int
	flat   bool
	doc    *Doc
}

// fits performs zero-copy bounded-lookahead width checking using a reusable probe stack
// and a read-only cursor into mainStack.
func fits(remaining int, mainStack []layoutCmd, cursor int, first layoutCmd, probe []layoutCmd) (bool, []layoutCmd) {
	probe = append(probe[:0], first)
	for remaining >= 0 {
		var cmd layoutCmd
		if len(probe) > 0 {
			cmd = probe[len(probe)-1]
			probe = probe[:len(probe)-1]
		} else if cursor >= 0 {
			cmd = mainStack[cursor]
			cursor--
		} else {
			return true, probe
		}

		d := cmd.doc
		if d == nil {
			continue
		}
		switch d.Kind {
		case KindNil:
		case KindText:
			remaining -= d.visualWidth
		case KindLine:
			if !cmd.flat {
				return true, probe
			}
			remaining--
		case KindSoftLine:
			if !cmd.flat {
				return true, probe
			}
		case KindHardLine:
			if !cmd.flat {
				return true, probe
			}
			return false, probe
		case KindNest:
			probe = append(probe, layoutCmd{indent: cmd.indent + d.Indent, flat: cmd.flat, doc: d.Child})
		case KindGroup:
			probe = append(probe, layoutCmd{indent: cmd.indent, flat: true, doc: d.Child})
		case KindConcat:
			for j := len(d.Items) - 1; j >= 0; j-- {
				probe = append(probe, layoutCmd{indent: cmd.indent, flat: cmd.flat, doc: d.Items[j]})
			}
		}
	}
	return false, probe
}

func appendSpaces(dst []byte, n int) []byte {
	for i := 0; i < n; i++ {
		dst = append(dst, ' ')
	}
	return dst
}

// Render lays out root at target column width using an explicit-stack (non-recursive)
// Wadler-Lindig engine with bounded-lookahead O(N*W) fits().
func Render(root *Doc, width int) string {
	if root == nil {
		return ""
	}
	var out []byte
	col := 0
	stack := make([]layoutCmd, 1, 64)
	stack[0] = layoutCmd{indent: 0, flat: false, doc: root}
	probe := make([]layoutCmd, 0, 64)

	for len(stack) > 0 {
		cmd := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		d := cmd.doc
		if d == nil {
			continue
		}
		switch d.Kind {
		case KindNil:
		case KindText:
			out = append(out, d.TextStr...)
			col += d.visualWidth
		case KindLine:
			if cmd.flat {
				out = append(out, ' ')
				col++
			} else {
				out = append(out, '\n')
				out = appendSpaces(out, cmd.indent)
				col = cmd.indent
			}
		case KindSoftLine:
			if !cmd.flat {
				out = append(out, '\n')
				out = appendSpaces(out, cmd.indent)
				col = cmd.indent
			}
		case KindHardLine:
			out = append(out, '\n')
			out = appendSpaces(out, cmd.indent)
			col = cmd.indent
		case KindNest:
			stack = append(stack, layoutCmd{indent: cmd.indent + d.Indent, flat: cmd.flat, doc: d.Child})
		case KindGroup:
			if cmd.flat {
				stack = append(stack, layoutCmd{indent: cmd.indent, flat: true, doc: d.Child})
			} else {
				cand := layoutCmd{indent: cmd.indent, flat: true, doc: d.Child}
				var ok bool
				ok, probe = fits(width-col, stack, len(stack)-1, cand, probe)
				if ok {
					stack = append(stack, cand)
				} else {
					stack = append(stack, layoutCmd{indent: cmd.indent, flat: false, doc: d.Child})
				}
			}
		case KindConcat:
			for j := len(d.Items) - 1; j >= 0; j-- {
				stack = append(stack, layoutCmd{indent: cmd.indent, flat: cmd.flat, doc: d.Items[j]})
			}
		}
	}
	return string(out)
}

// --- Iterative JSON Doc IR Decoder ---

type irTask struct {
	val    *jsonx.Value
	target **Doc
}

// ParseDocJSON iteratively validates and converts a JSON Doc IR tree into a *Doc.
func ParseDocJSON(root *jsonx.Value) (*Doc, error) {
	var out *Doc
	stack := make([]irTask, 1, 64)
	stack[0] = irTask{val: root, target: &out}

	for len(stack) > 0 {
		t := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		v := t.val
		if v == nil || v.Kind != jsonx.KindObject {
			return nil, errors.New("prettyx: doc IR node must be a JSON object")
		}
		opVal, ok := v.ObjGet("op")
		if !ok || opVal == nil || opVal.Kind != jsonx.KindString {
			return nil, errors.New("prettyx: doc IR node missing string 'op'")
		}
		switch opVal.Str {
		case "nil":
			*t.target = docNil
		case "text":
			sv, ok := v.ObjGet("s")
			if !ok || sv == nil || sv.Kind != jsonx.KindString {
				return nil, errors.New("prettyx: 'text' node requires string 's'")
			}
			for i := 0; i < len(sv.Str); i++ {
				if sv.Str[i] == '\n' || sv.Str[i] == '\r' {
					return nil, errors.New("prettyx: 'text.s' must not contain newline or carriage return")
				}
			}
			*t.target = Text(sv.Str)
		case "line":
			*t.target = docLine
		case "softline":
			*t.target = docSoftLine
		case "hardline":
			*t.target = docHardLine
		case "nest":
			nv, ok := v.ObjGet("n")
			if !ok || nv == nil || nv.Kind != jsonx.KindNumber {
				return nil, errors.New("prettyx: 'nest' node requires non-negative integer 'n'")
			}
			n64, pok := coreio.ParseInt64(nv.NumRaw)
			if !pok || n64 < 0 || n64 > 1000000 {
				return nil, errors.New("prettyx: 'nest.n' must be an integer >= 0")
			}
			dv, ok := v.ObjGet("doc")
			if !ok || dv == nil {
				return nil, errors.New("prettyx: 'nest' node missing 'doc'")
			}
			node := &Doc{Kind: KindNest, Indent: int(n64)}
			*t.target = node
			stack = append(stack, irTask{val: dv, target: &node.Child})
		case "group":
			dv, ok := v.ObjGet("doc")
			if !ok || dv == nil {
				return nil, errors.New("prettyx: 'group' node missing 'doc'")
			}
			node := &Doc{Kind: KindGroup}
			*t.target = node
			stack = append(stack, irTask{val: dv, target: &node.Child})
		case "concat":
			iv, ok := v.ObjGet("items")
			if !ok || iv == nil || iv.Kind != jsonx.KindArray {
				return nil, errors.New("prettyx: 'concat' node requires array 'items'")
			}
			if len(iv.Arr) == 0 {
				*t.target = docNil
				continue
			}
			items := make([]*Doc, len(iv.Arr))
			node := &Doc{Kind: KindConcat, Items: items}
			*t.target = node
			for j := len(iv.Arr) - 1; j >= 0; j-- {
				stack = append(stack, irTask{val: iv.Arr[j], target: &items[j]})
			}
		default:
			return nil, errors.New("prettyx: unknown doc IR op: " + opVal.Str)
		}
	}
	return out, nil
}

// --- Deterministic JSON Lowerer ---

var (
	tokLBracket  = Text("[")
	tokRBracket  = Text("]")
	tokLBrace    = Text("{")
	tokRBrace    = Text("}")
	tokEmptyArr  = Text("[]")
	tokEmptyObj  = Text("{}")
	tokComma     = Text(",")
	tokColonSp   = Text(": ")
	tokNull      = Text("null")
	tokTrue      = Text("true")
	tokFalse     = Text("false")
	tokCommaLine = Concat(tokComma, docLine)
)

func sortedJSONMembersUTF8(v *jsonx.Value) []jsonx.Member {
	n := v.ObjLen()
	if n == 0 {
		return nil
	}
	out := make([]jsonx.Member, 0, n)
	v.ObjForEach(func(k string, val *jsonx.Value) {
		out = append(out, jsonx.Member{Key: k, Value: val})
	})
	if len(out) <= 16 {
		for i := 1; i < len(out); i++ {
			cur := out[i]
			j := i - 1
			for j >= 0 && coreio.CompareStrings(out[j].Key, cur.Key) > 0 {
				out[j+1] = out[j]
				j--
			}
			out[j+1] = cur
		}
		return out
	}
	sortx.SortStable(out, func(a, b jsonx.Member) int {
		return coreio.CompareStrings(a.Key, b.Key)
	})
	return out
}

type jsonLowerTask struct {
	val    *jsonx.Value
	target **Doc
}

// LowerJSON iteratively lowers a #11 jsonx.Value into a deterministic prettyx.Doc tree
// with object keys sorted lexicographically by UTF-8 byte order.
func LowerJSON(v *jsonx.Value, indent int) *Doc {
	var root *Doc
	stack := make([]jsonLowerTask, 1, 64)
	stack[0] = jsonLowerTask{val: v, target: &root}
	var strBuf []byte

	for len(stack) > 0 {
		t := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		cur := t.val
		if cur == nil || cur.Kind == jsonx.KindNull {
			*t.target = tokNull
			continue
		}
		switch cur.Kind {
		case jsonx.KindBool:
			if cur.Bool {
				*t.target = tokTrue
			} else {
				*t.target = tokFalse
			}
		case jsonx.KindNumber:
			numStr, err := jsonx.FormatJCSNumber(cur.NumRaw)
			if err != nil {
				numStr = cur.NumRaw
			}
			*t.target = Text(numStr)
		case jsonx.KindString:
			strBuf = jsonx.AppendEscapedString(strBuf[:0], cur.Str)
			*t.target = Text(string(strBuf))
		case jsonx.KindArray:
			if len(cur.Arr) == 0 {
				*t.target = tokEmptyArr
				continue
			}
			// Group(Concat(Text("["), Nest(indent, Concat(SoftLine, e0, ",", Line, e1, ...)), SoftLine, Text("]")))
			innerItems := make([]*Doc, 1+len(cur.Arr)*2-1)
			innerItems[0] = docSoftLine
			for i := 0; i < len(cur.Arr); i++ {
				slotIdx := 1 + i*2
				if i > 0 {
					innerItems[slotIdx-1] = tokCommaLine
				}
				stack = append(stack, jsonLowerTask{val: cur.Arr[i], target: &innerItems[slotIdx]})
			}
			innerDoc := &Doc{Kind: KindConcat, Items: innerItems}
			*t.target = Group(Concat(tokLBracket, Nest(indent, innerDoc), docSoftLine, tokRBracket))
		case jsonx.KindObject:
			members := sortedJSONMembersUTF8(cur)
			if len(members) == 0 {
				*t.target = tokEmptyObj
				continue
			}
			innerItems := make([]*Doc, 1+len(members)*2-1)
			innerItems[0] = docSoftLine
			for i := 0; i < len(members); i++ {
				slotIdx := 1 + i*2
				if i > 0 {
					innerItems[slotIdx-1] = tokCommaLine
				}
				strBuf = jsonx.AppendEscapedString(strBuf[:0], members[i].Key)
				pairItems := make([]*Doc, 3)
				pairItems[0] = Text(string(strBuf))
				pairItems[1] = tokColonSp
				innerItems[slotIdx] = &Doc{Kind: KindConcat, Items: pairItems}
				stack = append(stack, jsonLowerTask{val: members[i].Value, target: &pairItems[2]})
			}
			innerDoc := &Doc{Kind: KindConcat, Items: innerItems}
			*t.target = Group(Concat(tokLBrace, Nest(indent, innerDoc), docSoftLine, tokRBrace))
		default:
			*t.target = tokNull
		}
	}
	return root
}

// FormatJSON formats a #11 jsonx.Value at width and indent with a single trailing '\n'.
func FormatJSON(val *jsonx.Value, width, indent int) string {
	return Render(LowerJSON(val, indent), width) + "\n"
}

// --- Deterministic TOML Lowerer ---

var hexUpper = [16]byte{'0', '1', '2', '3', '4', '5', '6', '7', '8', '9', 'A', 'B', 'C', 'D', 'E', 'F'}

func appendTOMLBasicString(dst []byte, s string) []byte {
	dst = append(dst, '"')
	for i := 0; i < len(s); i++ {
		b := s[i]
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
			if b < 0x20 || b == 0x7F {
				dst = append(dst, '\\', 'u', '0', '0', hexUpper[b>>4], hexUpper[b&0x0F])
			} else {
				dst = append(dst, b)
			}
		}
	}
	dst = append(dst, '"')
	return dst
}

func formatTOMLFloat(v *tomlx.TomlVal) string {
	if math.IsNaN(v.Float) {
		return "nan"
	}
	if math.IsInf(v.Float, 1) {
		return "inf"
	}
	if math.IsInf(v.Float, -1) {
		return "-inf"
	}
	s := strconv.FormatFloat(v.Float, 'g', -1, 64)
	if coreio.IndexByteString(s, '.') < 0 && coreio.IndexByteString(s, 'e') < 0 && coreio.IndexByteString(s, 'E') < 0 {
		s += ".0"
	}
	return s
}

func sortedTOMLEntriesUTF8(t *tomlx.TableNode) []mapxEntry {
	if t == nil || t.Entries == nil || t.Entries.Len() == 0 {
		return nil
	}
	raw := t.Entries.Entries()
	out := make([]mapxEntry, len(raw))
	for i, e := range raw {
		out[i] = mapxEntry{key: e.Key, val: e.Value}
	}
	if len(out) <= 16 {
		for i := 1; i < len(out); i++ {
			cur := out[i]
			j := i - 1
			for j >= 0 && coreio.CompareStrings(out[j].key, cur.key) > 0 {
				out[j+1] = out[j]
				j--
			}
			out[j+1] = cur
		}
		return out
	}
	sortx.SortStable(out, func(a, b mapxEntry) int {
		return coreio.CompareStrings(a.key, b.key)
	})
	return out
}

type mapxEntry struct {
	key string
	val *tomlx.TomlVal
}

func formatDottedPath(path []string) string {
	var buf []byte
	for i, seg := range path {
		if i > 0 {
			buf = append(buf, '.')
		}
		buf = append(buf, tomlx.FormatKey(seg)...)
	}
	return string(buf)
}

func asArrayOfTables(v *tomlx.TomlVal) ([]*tomlx.TableNode, bool) {
	if v == nil {
		return nil, false
	}
	if v.Kind == tomlx.KindArrayOfTables {
		if len(v.TableArr) == 0 {
			return nil, false
		}
		return v.TableArr, true
	}
	if v.Kind == tomlx.KindArray && len(v.Arr) > 0 {
		for _, elem := range v.Arr {
			if elem == nil || elem.Kind != tomlx.KindTable {
				return nil, false
			}
		}
		out := make([]*tomlx.TableNode, len(v.Arr))
		for i, elem := range v.Arr {
			out[i] = elem.Table
		}
		return out, true
	}
	return nil, false
}

// appendTOMLInline formats a TOML value strictly on a single line (required inside inline tables).
func appendTOMLInline(dst []byte, v *tomlx.TomlVal) []byte {
	if v == nil {
		return dst
	}
	switch v.Kind {
	case tomlx.KindString:
		return appendTOMLBasicString(dst, v.Str)
	case tomlx.KindInt:
		return coreio.AppendIntDecimal(dst, v.Int)
	case tomlx.KindFloat:
		return append(dst, formatTOMLFloat(v)...)
	case tomlx.KindBool:
		if v.Bool {
			return append(dst, "true"...)
		}
		return append(dst, "false"...)
	case tomlx.KindDatetime, tomlx.KindDatetimeLocal, tomlx.KindDateLocal, tomlx.KindTimeLocal:
		return append(dst, v.TimeStr...)
	case tomlx.KindArray:
		dst = append(dst, '[')
		for i, elem := range v.Arr {
			if i > 0 {
				dst = append(dst, ',', ' ')
			}
			dst = appendTOMLInline(dst, elem)
		}
		dst = append(dst, ']')
		return dst
	case tomlx.KindArrayOfTables:
		dst = append(dst, '[')
		for i, tbl := range v.TableArr {
			if i > 0 {
				dst = append(dst, ',', ' ')
			}
			dst = appendTOMLInlineTable(dst, tbl)
		}
		dst = append(dst, ']')
		return dst
	case tomlx.KindTable:
		return appendTOMLInlineTable(dst, v.Table)
	default:
		return dst
	}
}

func appendTOMLInlineTable(dst []byte, tbl *tomlx.TableNode) []byte {
	entries := sortedTOMLEntriesUTF8(tbl)
	if len(entries) == 0 {
		return append(dst, '{', '}')
	}
	dst = append(dst, '{', ' ')
	for i, e := range entries {
		if i > 0 {
			dst = append(dst, ',', ' ')
		}
		dst = append(dst, tomlx.FormatKey(e.key)...)
		dst = append(dst, ' ', '=', ' ')
		dst = appendTOMLInline(dst, e.val)
	}
	dst = append(dst, ' ', '}')
	return dst
}

func lowerTOMLVal(v *tomlx.TomlVal, indent int) *Doc {
	if v == nil {
		return docNil
	}
	switch v.Kind {
	case tomlx.KindString:
		return Text(string(appendTOMLBasicString(nil, v.Str)))
	case tomlx.KindInt:
		return Text(coreio.FormatIntDecimal(v.Int))
	case tomlx.KindFloat:
		return Text(formatTOMLFloat(v))
	case tomlx.KindBool:
		if v.Bool {
			return tokTrue
		}
		return tokFalse
	case tomlx.KindDatetime, tomlx.KindDatetimeLocal, tomlx.KindDateLocal, tomlx.KindTimeLocal:
		return Text(v.TimeStr)
	case tomlx.KindTable:
		return Text(string(appendTOMLInlineTable(nil, v.Table)))
	case tomlx.KindArray:
		if len(v.Arr) == 0 {
			return tokEmptyArr
		}
		inner := make([]*Doc, 1+len(v.Arr)*2-1)
		inner[0] = docSoftLine
		for i, elem := range v.Arr {
			idx := 1 + i*2
			if i > 0 {
				inner[idx-1] = tokCommaLine
			}
			inner[idx] = lowerTOMLVal(elem, indent)
		}
		return Group(Concat(tokLBracket, Nest(indent, &Doc{Kind: KindConcat, Items: inner}), docSoftLine, tokRBracket))
	case tomlx.KindArrayOfTables:
		if len(v.TableArr) == 0 {
			return tokEmptyArr
		}
		inner := make([]*Doc, 1+len(v.TableArr)*2-1)
		inner[0] = docSoftLine
		for i, tbl := range v.TableArr {
			idx := 1 + i*2
			if i > 0 {
				inner[idx-1] = tokCommaLine
			}
			inner[idx] = Text(string(appendTOMLInlineTable(nil, tbl)))
		}
		return Group(Concat(tokLBracket, Nest(indent, &Doc{Kind: KindConcat, Items: inner}), docSoftLine, tokRBracket))
	default:
		return docNil
	}
}

func collectTOMLSections(sections *[]*Doc, tbl *tomlx.TableNode, path []string, isArrayElem bool, indent int) {
	entries := sortedTOMLEntriesUTF8(tbl)

	var direct []mapxEntry
	type aotEntry struct {
		key    string
		tables []*tomlx.TableNode
	}
	var aots []aotEntry
	var subtables []mapxEntry

	for _, e := range entries {
		if e.val.Kind == tomlx.KindTable {
			subtables = append(subtables, e)
		} else if tbls, ok := asArrayOfTables(e.val); ok {
			aots = append(aots, aotEntry{key: e.key, tables: tbls})
		} else {
			direct = append(direct, e)
		}
	}

	// Build section lines for this table if applicable.
	var lines []*Doc
	if len(path) == 0 {
		for _, e := range direct {
			lines = append(lines, Concat(Text(tomlx.FormatKey(e.key)+" = "), lowerTOMLVal(e.val, indent)))
		}
	} else if isArrayElem {
		lines = append(lines, Text("[["+formatDottedPath(path)+"]]"))
		for _, e := range direct {
			lines = append(lines, Concat(Text(tomlx.FormatKey(e.key)+" = "), lowerTOMLVal(e.val, indent)))
		}
	} else if len(direct) > 0 || (len(aots) == 0 && len(subtables) == 0) {
		lines = append(lines, Text("["+formatDottedPath(path)+"]"))
		for _, e := range direct {
			lines = append(lines, Concat(Text(tomlx.FormatKey(e.key)+" = "), lowerTOMLVal(e.val, indent)))
		}
	}

	if len(lines) > 0 {
		*sections = append(*sections, Join(lines, docHardLine))
	}

	for _, a := range aots {
		childPath := make([]string, len(path)+1)
		copy(childPath, path)
		childPath[len(path)] = a.key
		for _, elemTbl := range a.tables {
			collectTOMLSections(sections, elemTbl, childPath, true, indent)
		}
	}

	for _, sub := range subtables {
		childPath := make([]string, len(path)+1)
		copy(childPath, path)
		childPath[len(path)] = sub.key
		collectTOMLSections(sections, sub.val.Table, childPath, false, indent)
	}
}

// LowerTOML lowers a #13 tomlx.TableNode into a deterministic prettyx.Doc tree.
func LowerTOML(root *tomlx.TableNode, indent int) *Doc {
	if root == nil || root.Entries == nil || root.Entries.Len() == 0 {
		return docNil
	}
	var sections []*Doc
	collectTOMLSections(&sections, root, nil, false, indent)
	if len(sections) == 0 {
		return docNil
	}
	return Join(sections, Concat(docHardLine, docHardLine))
}

// FormatTOML formats a #13 tomlx.TableNode deterministically at width and indent.
// An empty root table returns "".
func FormatTOML(root *tomlx.TableNode, width, indent int) string {
	if root == nil || root.Entries == nil || root.Entries.Len() == 0 {
		return ""
	}
	doc := LowerTOML(root, indent)
	rendered := Render(doc, width)
	if len(rendered) == 0 {
		return ""
	}
	return rendered + "\n"
}
