package tomlx

import (
	"errors"
	"math"
	"strconv"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/clispec"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/sortx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/utf8x"
)

// Kind enumerates TOML v1.0 value types.
type Kind uint8

const (
	KindTable Kind = iota
	KindArray
	KindArrayOfTables
	KindString
	KindInt
	KindFloat
	KindBool
	KindDatetime
	KindDatetimeLocal
	KindDateLocal
	KindTimeLocal
)

// TableOrigin tracks how a TOML table node was created to enforce v1.0 conflict invariants.
type TableOrigin uint8

const (
	OriginRoot TableOrigin = iota
	OriginExplicit
	OriginImplicit
	OriginDotted
	OriginInline
	OriginArrayElem
)

// TableNode stores a TOML table's origin and entries.
type TableNode struct {
	Origin  TableOrigin
	Entries *mapx.Map[string, *TomlVal]
}

// TomlVal represents any TOML v1.0 value with optional provenance tag for layered merges.
type TomlVal struct {
	Kind       Kind
	Table      *TableNode
	Arr        []*TomlVal
	TableArr   []*TableNode
	Str        string
	Int        int64
	Float      float64
	FloatRaw   string // "inf", "-inf", "nan", or formatted decimal
	Bool       bool
	TimeStr    string
	Provenance string
}

func NewTable(origin TableOrigin) *TableNode {
	return &TableNode{
		Origin:  origin,
		Entries: mapx.NewStringMap[*TomlVal](),
	}
}

func tableVal(t *TableNode) *TomlVal {
	return &TomlVal{Kind: KindTable, Table: t}
}

// Parse parses a strict TOML v1.0 document into a root TableNode.
func Parse(data []byte) (*TableNode, error) {
	if !utf8x.Validate(data) {
		return nil, errors.New("toml: input is not valid UTF-8")
	}
	// Reference #12 clispec cleanly in DAG.
	_ = clispec.FlagSpec{}

	p := &parser{data: data, n: len(data)}
	return p.parseDocument()
}

// ParseValueLiteral parses a single standalone TOML v1.0 value literal (for --set).
func ParseValueLiteral(raw string) (*TomlVal, error) {
	b := []byte(raw)
	if !utf8x.Validate(b) {
		return nil, errors.New("toml: value is not valid UTF-8")
	}
	p := &parser{data: b, n: len(b)}
	p.skipHorizontalWS()
	v, err := p.parseValue()
	if err != nil {
		return nil, err
	}
	p.skipHorizontalWS()
	if p.pos < p.n {
		return nil, errors.New("toml: trailing characters after value literal")
	}
	return v, nil
}

// ParseDottedKeyPath parses a TOML dotted key path like `a.b."c.d"`.
func ParseDottedKeyPath(raw string) ([]string, error) {
	b := []byte(raw)
	if !utf8x.Validate(b) {
		return nil, errors.New("toml: key path is not valid UTF-8")
	}
	p := &parser{data: b, n: len(b)}
	p.skipHorizontalWS()
	keys, err := p.parseDottedKey()
	if err != nil {
		return nil, err
	}
	p.skipHorizontalWS()
	if p.pos < p.n {
		return nil, errors.New("toml: trailing characters after key path")
	}
	return keys, nil
}

type parser struct {
	data     []byte
	pos      int
	n        int
	strCache [256]string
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

func isInvalidControl(b byte) bool {
	return (b <= 0x08) || b == 0x0B || b == 0x0C || (b >= 0x0E && b <= 0x1F) || b == 0x7F
}

func isBareKeyByte(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b == '_' || b == '-'
}

func (p *parser) skipHorizontalWS() {
	for p.pos < p.n && (p.data[p.pos] == ' ' || p.data[p.pos] == '\t') {
		p.pos++
	}
}

func (p *parser) skipComment() error {
	if p.pos >= p.n || p.data[p.pos] != '#' {
		return nil
	}
	p.pos++
	for p.pos < p.n {
		b := p.data[p.pos]
		if b == '\n' {
			return nil
		}
		if b == '\r' {
			if p.pos+1 < p.n && p.data[p.pos+1] == '\n' {
				return nil
			}
			return errors.New("toml: bare CR in comment")
		}
		if isInvalidControl(b) {
			return errors.New("toml: invalid control byte in comment")
		}
		p.pos++
	}
	return nil
}

func (p *parser) skipLineEndOrEOF() error {
	p.skipHorizontalWS()
	if p.pos < p.n && p.data[p.pos] == '#' {
		if err := p.skipComment(); err != nil {
			return err
		}
	}
	if p.pos >= p.n {
		return nil
	}
	if p.data[p.pos] == '\r' {
		if p.pos+1 < p.n && p.data[p.pos+1] == '\n' {
			p.pos += 2
			return nil
		}
		return errors.New("toml: bare CR without LF")
	}
	if p.data[p.pos] == '\n' {
		p.pos++
		return nil
	}
	return errors.New("toml: unexpected trailing token on line")
}

func (p *parser) skipWSNewlinesAndComments() error {
	for p.pos < p.n {
		b := p.data[p.pos]
		if b == ' ' || b == '\t' || b == '\n' {
			p.pos++
			continue
		}
		if b == '\r' {
			if p.pos+1 < p.n && p.data[p.pos+1] == '\n' {
				p.pos += 2
				continue
			}
			return errors.New("toml: bare CR without LF")
		}
		if b == '#' {
			if err := p.skipComment(); err != nil {
				return err
			}
			continue
		}
		break
	}
	return nil
}

func (p *parser) parseDocument() (*TableNode, error) {
	root := NewTable(OriginRoot)
	curTable := root

	for {
		if err := p.skipWSNewlinesAndComments(); err != nil {
			return nil, err
		}
		if p.pos >= p.n {
			break
		}

		if p.data[p.pos] == '[' {
			isArrayTable := false
			p.pos++
			if p.pos < p.n && p.data[p.pos] == '[' {
				isArrayTable = true
				p.pos++
			}
			p.skipHorizontalWS()
			path, err := p.parseDottedKey()
			if err != nil {
				return nil, err
			}
			p.skipHorizontalWS()
			if isArrayTable {
				if p.pos+1 >= p.n || p.data[p.pos] != ']' || p.data[p.pos+1] != ']' {
					return nil, errors.New("toml: expected ']]' closing array-of-tables header")
				}
				p.pos += 2
			} else {
				if p.pos >= p.n || p.data[p.pos] != ']' {
					return nil, errors.New("toml: expected ']' closing table header")
				}
				p.pos++
			}
			if err := p.skipLineEndOrEOF(); err != nil {
				return nil, err
			}
			nextTable, err := navigateForTableHeader(root, path, isArrayTable)
			if err != nil {
				return nil, err
			}
			curTable = nextTable
			continue
		}

		if err := p.parseKeyValueInto(curTable, false); err != nil {
			return nil, err
		}
		if err := p.skipLineEndOrEOF(); err != nil {
			return nil, err
		}
	}

	return root, nil
}

func navigateForTableHeader(root *TableNode, path []string, isArrayTable bool) (*TableNode, error) {
	cur := root
	for i := 0; i < len(path)-1; i++ {
		seg := path[i]
		existing, ok := cur.Entries.Get(seg)
		if !ok {
			child := NewTable(OriginImplicit)
			cur.Entries.Put(seg, tableVal(child))
			cur = child
			continue
		}
		switch existing.Kind {
		case KindTable:
			if existing.Table.Origin == OriginInline {
				return nil, errors.New("toml: cannot extend inline table via header: " + seg)
			}
			cur = existing.Table
		case KindArrayOfTables:
			cur = existing.TableArr[len(existing.TableArr)-1]
		default:
			return nil, errors.New("toml: key conflict, expected table at " + seg)
		}
	}

	lastSeg := path[len(path)-1]
	existing, exists := cur.Entries.Get(lastSeg)
	if isArrayTable {
		if !exists {
			elem := NewTable(OriginArrayElem)
			cur.Entries.Put(lastSeg, &TomlVal{
				Kind:     KindArrayOfTables,
				TableArr: []*TableNode{elem},
			})
			return elem, nil
		}
		if existing.Kind == KindArrayOfTables {
			elem := NewTable(OriginArrayElem)
			existing.TableArr = append(existing.TableArr, elem)
			return elem, nil
		}
		return nil, errors.New("toml: cannot define [[array-table]] over existing non-array-table key: " + lastSeg)
	}

	if !exists {
		t := NewTable(OriginExplicit)
		cur.Entries.Put(lastSeg, tableVal(t))
		return t, nil
	}
	if existing.Kind == KindTable && existing.Table.Origin == OriginImplicit {
		existing.Table.Origin = OriginExplicit
		return existing.Table, nil
	}
	return nil, errors.New("toml: cannot redefine table: " + lastSeg)
}

func (p *parser) parseKeyValueInto(target *TableNode, inInline bool) error {
	keys, err := p.parseDottedKey()
	if err != nil {
		return err
	}
	p.skipHorizontalWS()
	if p.pos >= p.n || p.data[p.pos] != '=' {
		return errors.New("toml: expected '=' after key")
	}
	p.pos++
	p.skipHorizontalWS()
	val, err := p.parseValue()
	if err != nil {
		return err
	}

	// Navigate dotted prefix inside target.
	cur := target
	for i := 0; i < len(keys)-1; i++ {
		seg := keys[i]
		existing, ok := cur.Entries.Get(seg)
		if !ok {
			origin := OriginDotted
			if inInline {
				origin = OriginInline
			}
			child := NewTable(origin)
			cur.Entries.Put(seg, tableVal(child))
			cur = child
			continue
		}
		if existing.Kind != KindTable {
			return errors.New("toml: dotted key conflict with non-table at " + seg)
		}
		if existing.Table.Origin == OriginInline && !inInline {
			return errors.New("toml: cannot extend inline table via dotted key: " + seg)
		}
		if existing.Table.Origin == OriginExplicit || existing.Table.Origin == OriginArrayElem {
			return errors.New("toml: cannot extend explicit table via dotted key: " + seg)
		}
		cur = existing.Table
	}

	leaf := keys[len(keys)-1]
	if cur.Entries.Has(leaf) {
		return errors.New("toml: duplicate key: " + leaf)
	}
	cur.Entries.Put(leaf, val)
	return nil
}

func (p *parser) parseDottedKey() ([]string, error) {
	var keys []string
	for {
		k, err := p.parseSimpleKey()
		if err != nil {
			return nil, err
		}
		keys = append(keys, k)
		p.skipHorizontalWS()
		if p.pos < p.n && p.data[p.pos] == '.' {
			p.pos++
			p.skipHorizontalWS()
			continue
		}
		break
	}
	return keys, nil
}

func (p *parser) parseSimpleKey() (string, error) {
	if p.pos >= p.n {
		return "", errors.New("toml: unexpected EOF expecting key")
	}
	b := p.data[p.pos]
	if b == '"' {
		if p.pos+2 < p.n && p.data[p.pos+1] == '"' && p.data[p.pos+2] == '"' {
			return "", errors.New("toml: multiline string is not allowed as key")
		}
		return p.parseBasicString()
	}
	if b == '\'' {
		if p.pos+2 < p.n && p.data[p.pos+1] == '\'' && p.data[p.pos+2] == '\'' {
			return "", errors.New("toml: multiline literal string is not allowed as key")
		}
		return p.parseLiteralString()
	}
	start := p.pos
	for p.pos < p.n && isBareKeyByte(p.data[p.pos]) {
		p.pos++
	}
	if p.pos == start {
		return "", errors.New("toml: empty or invalid bare key")
	}
	return p.internBytes(p.data[start:p.pos]), nil
}

func (p *parser) parseValue() (*TomlVal, error) {
	if p.pos >= p.n {
		return nil, errors.New("toml: unexpected EOF expecting value")
	}
	b := p.data[p.pos]
	switch b {
	case '"':
		if p.pos+2 < p.n && p.data[p.pos+1] == '"' && p.data[p.pos+2] == '"' {
			s, err := p.parseMultilineBasicString()
			if err != nil {
				return nil, err
			}
			return &TomlVal{Kind: KindString, Str: s}, nil
		}
		s, err := p.parseBasicString()
		if err != nil {
			return nil, err
		}
		return &TomlVal{Kind: KindString, Str: s}, nil

	case '\'':
		if p.pos+2 < p.n && p.data[p.pos+1] == '\'' && p.data[p.pos+2] == '\'' {
			s, err := p.parseMultilineLiteralString()
			if err != nil {
				return nil, err
			}
			return &TomlVal{Kind: KindString, Str: s}, nil
		}
		s, err := p.parseLiteralString()
		if err != nil {
			return nil, err
		}
		return &TomlVal{Kind: KindString, Str: s}, nil

	case '[':
		return p.parseArray()

	case '{':
		return p.parseInlineTable()

	default:
		return p.parseScalar()
	}
}

func hexVal(b byte) (uint32, bool) {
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

func (p *parser) parseUnicodeEscape(digits int) ([]byte, error) {
	if p.pos+digits > p.n {
		return nil, errors.New("toml: truncated unicode escape")
	}
	var cp uint32
	for i := 0; i < digits; i++ {
		d, ok := hexVal(p.data[p.pos+i])
		if !ok {
			return nil, errors.New("toml: invalid hex digit in unicode escape")
		}
		cp = (cp << 4) | d
	}
	p.pos += digits
	if !utf8x.ValidScalar(cp) {
		return nil, errors.New("toml: invalid unicode scalar value in escape")
	}
	var enc [4]byte
	w := utf8x.EncodeRune(cp, enc[:])
	return enc[:w], nil
}

func (p *parser) parseBasicString() (string, error) {
	p.pos++ // skip '"'
	var buf []byte
	for p.pos < p.n {
		b := p.data[p.pos]
		if b == '"' {
			p.pos++
			return string(buf), nil
		}
		if b == '\n' || b == '\r' || isInvalidControl(b) {
			return "", errors.New("toml: invalid newline or control byte in basic string")
		}
		if b == '\\' {
			p.pos++
			if p.pos >= p.n {
				return "", errors.New("toml: truncated escape in basic string")
			}
			esc := p.data[p.pos]
			p.pos++
			switch esc {
			case 'b':
				buf = append(buf, '\b')
			case 't':
				buf = append(buf, '\t')
			case 'n':
				buf = append(buf, '\n')
			case 'f':
				buf = append(buf, '\f')
			case 'r':
				buf = append(buf, '\r')
			case '"':
				buf = append(buf, '"')
			case '\\':
				buf = append(buf, '\\')
			case 'u':
				u, err := p.parseUnicodeEscape(4)
				if err != nil {
					return "", err
				}
				buf = append(buf, u...)
			case 'U':
				u, err := p.parseUnicodeEscape(8)
				if err != nil {
					return "", err
				}
				buf = append(buf, u...)
			default:
				return "", errors.New("toml: invalid escape sequence in basic string")
			}
			continue
		}
		buf = append(buf, b)
		p.pos++
	}
	return "", errors.New("toml: unterminated basic string")
}

func (p *parser) parseMultilineBasicString() (string, error) {
	p.pos += 3 // skip '"""'
	// Strip single immediate newline.
	if p.pos < p.n && p.data[p.pos] == '\r' && p.pos+1 < p.n && p.data[p.pos+1] == '\n' {
		p.pos += 2
	} else if p.pos < p.n && p.data[p.pos] == '\n' {
		p.pos++
	}

	var buf []byte
	for p.pos < p.n {
		b := p.data[p.pos]
		if b == '"' {
			q := 0
			for p.pos+q < p.n && p.data[p.pos+q] == '"' {
				q++
			}
			if q >= 6 {
				return "", errors.New("toml: too many consecutive quotes in multiline basic string")
			}
			if q >= 3 {
				// q-3 literal quotes belong to content; last 3 close string.
				for k := 0; k < q-3; k++ {
					buf = append(buf, '"')
				}
				p.pos += q
				return string(buf), nil
			}
			for k := 0; k < q; k++ {
				buf = append(buf, '"')
			}
			p.pos += q
			continue
		}
		if b == '\r' {
			if p.pos+1 < p.n && p.data[p.pos+1] == '\n' {
				buf = append(buf, '\r', '\n')
				p.pos += 2
				continue
			}
			return "", errors.New("toml: bare CR in multiline basic string")
		}
		if b != '\n' && isInvalidControl(b) {
			return "", errors.New("toml: invalid control byte in multiline basic string")
		}
		if b == '\\' {
			p.pos++
			if p.pos >= p.n {
				return "", errors.New("toml: truncated escape in multiline basic string")
			}
			esc := p.data[p.pos]
			// Line-ending backslash trims trailing spaces/tabs + newline(s) + following whitespace.
			if esc == ' ' || esc == '\t' || esc == '\n' || esc == '\r' {
				sawNL := false
				for p.pos < p.n {
					c := p.data[p.pos]
					if c == ' ' || c == '\t' {
						p.pos++
					} else if c == '\n' {
						sawNL = true
						p.pos++
					} else if c == '\r' && p.pos+1 < p.n && p.data[p.pos+1] == '\n' {
						sawNL = true
						p.pos += 2
					} else {
						break
					}
				}
				if !sawNL {
					return "", errors.New("toml: invalid whitespace after backslash in multiline string")
				}
				continue
			}
			p.pos++
			switch esc {
			case 'b':
				buf = append(buf, '\b')
			case 't':
				buf = append(buf, '\t')
			case 'n':
				buf = append(buf, '\n')
			case 'f':
				buf = append(buf, '\f')
			case 'r':
				buf = append(buf, '\r')
			case '"':
				buf = append(buf, '"')
			case '\\':
				buf = append(buf, '\\')
			case 'u':
				u, err := p.parseUnicodeEscape(4)
				if err != nil {
					return "", err
				}
				buf = append(buf, u...)
			case 'U':
				u, err := p.parseUnicodeEscape(8)
				if err != nil {
					return "", err
				}
				buf = append(buf, u...)
			default:
				return "", errors.New("toml: invalid escape in multiline basic string")
			}
			continue
		}
		buf = append(buf, b)
		p.pos++
	}
	return "", errors.New("toml: unterminated multiline basic string")
}

func (p *parser) parseLiteralString() (string, error) {
	p.pos++ // skip '\''
	start := p.pos
	for p.pos < p.n {
		b := p.data[p.pos]
		if b == '\'' {
			s := string(p.data[start:p.pos])
			p.pos++
			return s, nil
		}
		if b == '\n' || b == '\r' || isInvalidControl(b) {
			return "", errors.New("toml: invalid newline or control byte in literal string")
		}
		p.pos++
	}
	return "", errors.New("toml: unterminated literal string")
}

func (p *parser) parseMultilineLiteralString() (string, error) {
	p.pos += 3 // skip "'''"
	if p.pos < p.n && p.data[p.pos] == '\r' && p.pos+1 < p.n && p.data[p.pos+1] == '\n' {
		p.pos += 2
	} else if p.pos < p.n && p.data[p.pos] == '\n' {
		p.pos++
	}
	var buf []byte
	for p.pos < p.n {
		b := p.data[p.pos]
		if b == '\'' {
			q := 0
			for p.pos+q < p.n && p.data[p.pos+q] == '\'' {
				q++
			}
			if q >= 6 {
				return "", errors.New("toml: too many consecutive single quotes in multiline literal string")
			}
			if q >= 3 {
				for k := 0; k < q-3; k++ {
					buf = append(buf, '\'')
				}
				p.pos += q
				return string(buf), nil
			}
			for k := 0; k < q; k++ {
				buf = append(buf, '\'')
			}
			p.pos += q
			continue
		}
		if b == '\r' {
			if p.pos+1 < p.n && p.data[p.pos+1] == '\n' {
				buf = append(buf, '\r', '\n')
				p.pos += 2
				continue
			}
			return "", errors.New("toml: bare CR in multiline literal string")
		}
		if b != '\n' && isInvalidControl(b) {
			return "", errors.New("toml: invalid control byte in multiline literal string")
		}
		buf = append(buf, b)
		p.pos++
	}
	return "", errors.New("toml: unterminated multiline literal string")
}

func (p *parser) parseArray() (*TomlVal, error) {
	p.pos++ // skip '['
	var items []*TomlVal
	for {
		if err := p.skipWSNewlinesAndComments(); err != nil {
			return nil, err
		}
		if p.pos >= p.n {
			return nil, errors.New("toml: unterminated array")
		}
		if p.data[p.pos] == ']' {
			p.pos++
			return &TomlVal{Kind: KindArray, Arr: items}, nil
		}
		item, err := p.parseValue()
		if err != nil {
			return nil, err
		}
		items = append(items, item)
		if err := p.skipWSNewlinesAndComments(); err != nil {
			return nil, err
		}
		if p.pos >= p.n {
			return nil, errors.New("toml: unterminated array")
		}
		if p.data[p.pos] == ',' {
			p.pos++
			continue
		}
		if p.data[p.pos] == ']' {
			p.pos++
			return &TomlVal{Kind: KindArray, Arr: items}, nil
		}
		return nil, errors.New("toml: expected ',' or ']' in array")
	}
}

func (p *parser) parseInlineTable() (*TomlVal, error) {
	p.pos++ // skip '{'
	tbl := NewTable(OriginInline)
	p.skipHorizontalWS()
	if p.pos >= p.n {
		return nil, errors.New("toml: unterminated inline table")
	}
	if p.data[p.pos] == '}' {
		p.pos++
		return tableVal(tbl), nil
	}
	for {
		p.skipHorizontalWS()
		if p.pos >= p.n {
			return nil, errors.New("toml: unterminated inline table")
		}
		if p.data[p.pos] == '\n' || p.data[p.pos] == '\r' {
			return nil, errors.New("toml: newlines are forbidden inside inline tables")
		}
		if p.data[p.pos] == '}' {
			return nil, errors.New("toml: trailing comma is forbidden inside inline tables")
		}
		if err := p.parseKeyValueInto(tbl, true); err != nil {
			return nil, err
		}
		p.skipHorizontalWS()
		if p.pos >= p.n {
			return nil, errors.New("toml: unterminated inline table")
		}
		if p.data[p.pos] == '\n' || p.data[p.pos] == '\r' {
			return nil, errors.New("toml: newlines are forbidden inside inline tables")
		}
		if p.data[p.pos] == ',' {
			p.pos++
			continue
		}
		if p.data[p.pos] == '}' {
			p.pos++
			return tableVal(tbl), nil
		}
		return nil, errors.New("toml: expected ',' or '}' in inline table")
	}
}

func isScalarDelim(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == ',' || b == ']' || b == '}' || b == '#'
}

func isDigit(b byte) bool { return b >= '0' && b <= '9' }

func (p *parser) parseScalar() (*TomlVal, error) {
	start := p.pos
	for p.pos < p.n && !isScalarDelim(p.data[p.pos]) {
		p.pos++
	}
	raw := string(p.data[start:p.pos])
	if len(raw) == 0 {
		return nil, errors.New("toml: empty scalar value")
	}

	// Handle TOML space-separated datetime: YYYY-MM-DD HH:MM:SS...
	if len(raw) == 10 && isDatePattern(raw) && p.pos < p.n && p.data[p.pos] == ' ' {
		if p.pos+2 < p.n && isDigit(p.data[p.pos+1]) && isDigit(p.data[p.pos+2]) {
			p.pos++ // consume single space
			timeStart := p.pos
			for p.pos < p.n && !isScalarDelim(p.data[p.pos]) {
				p.pos++
			}
			raw = raw + "T" + string(p.data[timeStart:p.pos])
		}
	}

	// Booleans
	if raw == "true" {
		return &TomlVal{Kind: KindBool, Bool: true}, nil
	}
	if raw == "false" {
		return &TomlVal{Kind: KindBool, Bool: false}, nil
	}

	// Special floats (strictly lowercase in TOML 1.0)
	switch raw {
	case "inf", "+inf":
		return &TomlVal{Kind: KindFloat, Float: math.Inf(1), FloatRaw: "inf"}, nil
	case "-inf":
		return &TomlVal{Kind: KindFloat, Float: math.Inf(-1), FloatRaw: "-inf"}, nil
	case "nan", "+nan", "-nan":
		return &TomlVal{Kind: KindFloat, Float: math.NaN(), FloatRaw: "nan"}, nil
	}

	// Date / Time / Datetime literals
	if tv, matched, err := tryParseDateTime(raw); matched {
		if err != nil {
			return nil, err
		}
		return tv, nil
	}

	// Non-decimal integer bases (0x, 0o, 0b — no leading sign allowed!)
	if len(raw) >= 2 && raw[0] == '0' && (raw[1] == 'x' || raw[1] == 'o' || raw[1] == 'b') {
		v, err := parseBaseInt(raw)
		if err != nil {
			return nil, err
		}
		return &TomlVal{Kind: KindInt, Int: v}, nil
	}

	// Decimal float vs decimal integer
	isFloat := coreio.IndexByteString(raw, '.') >= 0 ||
		coreio.IndexByteString(raw, 'e') >= 0 ||
		coreio.IndexByteString(raw, 'E') >= 0
	if isFloat {
		f, err := parseDecimalFloat(raw)
		if err != nil {
			return nil, err
		}
		return &TomlVal{Kind: KindFloat, Float: f, FloatRaw: strconv.FormatFloat(f, 'g', -1, 64)}, nil
	}

	iv, err := parseDecimalInt(raw)
	if err != nil {
		return nil, err
	}
	return &TomlVal{Kind: KindInt, Int: iv}, nil
}

func isDatePattern(s string) bool {
	return len(s) >= 10 &&
		isDigit(s[0]) && isDigit(s[1]) && isDigit(s[2]) && isDigit(s[3]) &&
		s[4] == '-' && isDigit(s[5]) && isDigit(s[6]) &&
		s[7] == '-' && isDigit(s[8]) && isDigit(s[9])
}

func isTimePrefix(s string) bool {
	return len(s) >= 8 &&
		isDigit(s[0]) && isDigit(s[1]) && s[2] == ':' &&
		isDigit(s[3]) && isDigit(s[4]) && s[5] == ':' &&
		isDigit(s[6]) && isDigit(s[7])
}

func daysInMonth(year, month int) int {
	switch month {
	case 1, 3, 5, 7, 8, 10, 12:
		return 31
	case 4, 6, 9, 11:
		return 30
	case 2:
		if (year%4 == 0 && year%100 != 0) || (year%400 == 0) {
			return 29
		}
		return 28
	default:
		return 0
	}
}

func parseTwoDigits(s string) int {
	return int(s[0]-'0')*10 + int(s[1]-'0')
}

func parseFourDigits(s string) int {
	return int(s[0]-'0')*1000 + int(s[1]-'0')*100 + int(s[2]-'0')*10 + int(s[3]-'0')
}

func validateTimePart(s string) (endIdx int, err error) {
	if !isTimePrefix(s) {
		return 0, errors.New("toml: malformed time component")
	}
	hh := parseTwoDigits(s[0:2])
	mm := parseTwoDigits(s[3:5])
	ss := parseTwoDigits(s[6:8])
	if hh > 23 || mm > 59 || ss > 59 {
		return 0, errors.New("toml: time out of valid range: " + s)
	}
	pos := 8
	if pos < len(s) && s[pos] == '.' {
		pos++
		start := pos
		for pos < len(s) && isDigit(s[pos]) {
			pos++
		}
		if pos == start {
			return 0, errors.New("toml: expected digits after decimal point in time")
		}
	}
	return pos, nil
}

func tryParseDateTime(raw string) (*TomlVal, bool, error) {
	// Pure local time: HH:MM:SS[.frac]
	if isTimePrefix(raw) {
		end, err := validateTimePart(raw)
		if err != nil {
			return nil, true, err
		}
		if end != len(raw) {
			return nil, true, errors.New("toml: unexpected trailing characters in local time: " + raw)
		}
		return &TomlVal{Kind: KindTimeLocal, TimeStr: raw}, true, nil
	}

	if !isDatePattern(raw) {
		return nil, false, nil
	}
	year := parseFourDigits(raw[0:4])
	month := parseTwoDigits(raw[5:7])
	day := parseTwoDigits(raw[8:10])
	if month < 1 || month > 12 || day < 1 || day > daysInMonth(year, month) {
		return nil, true, errors.New("toml: invalid civil calendar date: " + raw)
	}
	if len(raw) == 10 {
		return &TomlVal{Kind: KindDateLocal, TimeStr: raw}, true, nil
	}

	sep := raw[10]
	if sep != 'T' && sep != 't' {
		return nil, true, errors.New("toml: invalid datetime separator: " + raw)
	}
	timeAndOff := raw[11:]
	tEnd, err := validateTimePart(timeAndOff)
	if err != nil {
		return nil, true, err
	}
	timePart := timeAndOff[:tEnd]
	offPart := timeAndOff[tEnd:]
	if len(offPart) == 0 {
		return &TomlVal{Kind: KindDatetimeLocal, TimeStr: raw[:10] + "T" + timePart}, true, nil
	}
	if offPart == "Z" || offPart == "z" {
		return &TomlVal{Kind: KindDatetime, TimeStr: raw[:10] + "T" + timePart + "Z"}, true, nil
	}
	if len(offPart) == 6 && (offPart[0] == '+' || offPart[0] == '-') &&
		isDigit(offPart[1]) && isDigit(offPart[2]) && offPart[3] == ':' &&
		isDigit(offPart[4]) && isDigit(offPart[5]) {
		oh := parseTwoDigits(offPart[1:3])
		om := parseTwoDigits(offPart[4:6])
		if oh > 23 || om > 59 {
			return nil, true, errors.New("toml: invalid timezone offset: " + raw)
		}
		return &TomlVal{Kind: KindDatetime, TimeStr: raw[:10] + "T" + timePart + offPart}, true, nil
	}
	return nil, true, errors.New("toml: invalid datetime offset: " + raw)
}

func parseBaseInt(raw string) (int64, error) {
	base := uint64(16)
	switch raw[1] {
	case 'x':
		base = 16
	case 'o':
		base = 8
	case 'b':
		base = 2
	}
	body := raw[2:]
	if len(body) == 0 || body[0] == '_' || body[len(body)-1] == '_' {
		return 0, errors.New("toml: invalid prefixed integer: " + raw)
	}
	const maxInt64 = uint64(1<<63 - 1)
	var u uint64
	prevUnderscore := false
	for i := 0; i < len(body); i++ {
		c := body[i]
		if c == '_' {
			if prevUnderscore {
				return 0, errors.New("toml: consecutive underscores in integer: " + raw)
			}
			prevUnderscore = true
			continue
		}
		prevUnderscore = false
		d, ok := hexVal(c)
		if !ok || uint64(d) >= base {
			return 0, errors.New("toml: invalid digit in prefixed integer: " + raw)
		}
		if u > maxInt64/base || u*base > maxInt64-uint64(d) {
			return 0, errors.New("toml: integer overflow: " + raw)
		}
		u = u*base + uint64(d)
	}
	return int64(u), nil
}

func stripUnderscoresChecked(s string, allowLeadingZero bool) (string, error) {
	if len(s) == 0 || s[0] == '_' || s[len(s)-1] == '_' {
		return "", errors.New("toml: invalid underscore placement in number")
	}
	var out []byte
	prevUnder := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '_' {
			if prevUnder {
				return "", errors.New("toml: consecutive underscores in number")
			}
			prevUnder = true
			continue
		}
		prevUnder = false
		if !isDigit(c) {
			return "", errors.New("toml: invalid digit in number")
		}
		out = append(out, c)
	}
	if len(out) == 0 {
		return "", errors.New("toml: missing digits in number")
	}
	if !allowLeadingZero && len(out) > 1 && out[0] == '0' {
		return "", errors.New("toml: leading zeros forbidden in decimal number")
	}
	return string(out), nil
}

func parseDecimalInt(raw string) (int64, error) {
	sign := ""
	rest := raw
	if len(rest) > 0 && (rest[0] == '+' || rest[0] == '-') {
		sign = rest[:1]
		rest = rest[1:]
	}
	cleaned, err := stripUnderscoresChecked(rest, false)
	if err != nil {
		return 0, err
	}
	v, ok := coreio.ParseInt64(sign + cleaned)
	if !ok {
		return 0, errors.New("toml: integer out of int64 range: " + raw)
	}
	return v, nil
}

func parseDecimalFloat(raw string) (float64, error) {
	sign := ""
	rest := raw
	if len(rest) > 0 && (rest[0] == '+' || rest[0] == '-') {
		sign = rest[:1]
		rest = rest[1:]
	}
	if len(rest) == 0 {
		return 0, errors.New("toml: empty float: " + raw)
	}

	// Split exponent part if present.
	eIdx := coreio.IndexByteString(rest, 'e')
	if eIdx < 0 {
		eIdx = coreio.IndexByteString(rest, 'E')
	}
	mantPart := rest
	expPart := ""
	hasExp := false
	if eIdx >= 0 {
		hasExp = true
		mantPart = rest[:eIdx]
		expPart = rest[eIdx+1:]
	}

	dotIdx := coreio.IndexByteString(mantPart, '.')
	var cleanMant string
	if dotIdx >= 0 {
		intStr, err := stripUnderscoresChecked(mantPart[:dotIdx], false)
		if err != nil {
			return 0, errors.New("toml: invalid float integer part: " + raw)
		}
		fracStr, err := stripUnderscoresChecked(mantPart[dotIdx+1:], true)
		if err != nil {
			return 0, errors.New("toml: invalid float fractional part: " + raw)
		}
		cleanMant = intStr + "." + fracStr
	} else {
		intStr, err := stripUnderscoresChecked(mantPart, false)
		if err != nil {
			return 0, errors.New("toml: invalid float mantissa: " + raw)
		}
		cleanMant = intStr
	}

	cleanNum := sign + cleanMant
	if hasExp {
		expSign := ""
		if len(expPart) > 0 && (expPart[0] == '+' || expPart[0] == '-') {
			expSign = expPart[:1]
			expPart = expPart[1:]
		}
		cleanExp, err := stripUnderscoresChecked(expPart, true)
		if err != nil {
			return 0, errors.New("toml: invalid float exponent: " + raw)
		}
		cleanNum += "e" + expSign + cleanExp
	}

	f, err := strconv.ParseFloat(cleanNum, 64)
	if err != nil && !math.IsInf(f, 0) && f != 0 {
		return 0, errors.New("toml: invalid float: " + raw)
	}
	return f, nil
}

// ToTaggedJSON converts a TOML value tree into toml-test v1.0 tagged JSON.
func ToTaggedJSON(v *TomlVal) *jsonx.Value {
	if v == nil {
		return jsonx.Null()
	}
	switch v.Kind {
	case KindTable:
		return TableToTaggedJSON(v.Table)
	case KindArray:
		arr := make([]*jsonx.Value, len(v.Arr))
		for i, elem := range v.Arr {
			arr[i] = ToTaggedJSON(elem)
		}
		return jsonx.ArrayVal(arr)
	case KindArrayOfTables:
		arr := make([]*jsonx.Value, len(v.TableArr))
		for i, t := range v.TableArr {
			arr[i] = TableToTaggedJSON(t)
		}
		return jsonx.ArrayVal(arr)
	case KindString:
		return makeTagged("string", v.Str)
	case KindInt:
		return makeTagged("integer", coreio.FormatIntDecimal(v.Int))
	case KindFloat:
		val := v.FloatRaw
		if val == "" {
			if math.IsNaN(v.Float) {
				val = "nan"
			} else if math.IsInf(v.Float, 1) {
				val = "inf"
			} else if math.IsInf(v.Float, -1) {
				val = "-inf"
			} else {
				val = strconv.FormatFloat(v.Float, 'g', -1, 64)
			}
		}
		return makeTagged("float", val)
	case KindBool:
		if v.Bool {
			return makeTagged("bool", "true")
		}
		return makeTagged("bool", "false")
	case KindDatetime:
		return makeTagged("datetime", v.TimeStr)
	case KindDatetimeLocal:
		return makeTagged("datetime-local", v.TimeStr)
	case KindDateLocal:
		return makeTagged("date-local", v.TimeStr)
	case KindTimeLocal:
		return makeTagged("time-local", v.TimeStr)
	default:
		return jsonx.Null()
	}
}

// TableToTaggedJSON converts a root or nested TableNode to toml-test v1.0 tagged JSON.
func TableToTaggedJSON(t *TableNode) *jsonx.Value {
	obj := jsonx.ObjectVal()
	if t == nil || t.Entries == nil {
		return obj
	}
	t.Entries.ForEach(func(k string, v *TomlVal) {
		obj.ObjSet(k, ToTaggedJSON(v))
	})
	return obj
}

// WriteTaggedJSON streams root directly as compact toml-test v1.0 tagged JSON into bw,
// avoiding any intermediate jsonx AST allocations.
func WriteTaggedJSON(bw *coreio.BufWriter, root *TableNode) error {
	w := taggedJSONWriter{
		bw:  bw,
		buf: make([]byte, 0, 32*1024),
	}
	if err := w.writeTable(root); err != nil {
		return err
	}
	if len(w.buf) > 0 {
		return bw.WriteBytes(w.buf)
	}
	return nil
}

type taggedJSONWriter struct {
	bw  *coreio.BufWriter
	buf []byte
}

func (w *taggedJSONWriter) maybeFlush() error {
	if len(w.buf) >= 32*1024 {
		if err := w.bw.WriteBytes(w.buf); err != nil {
			return err
		}
		w.buf = w.buf[:0]
	}
	return nil
}

func (w *taggedJSONWriter) writeTagged(typ, val string) {
	w.buf = append(w.buf, `{"type":"`...)
	w.buf = append(w.buf, typ...)
	w.buf = append(w.buf, `","value":`...)
	w.buf = jsonx.AppendEscapedString(w.buf, val)
	w.buf = append(w.buf, '}')
}

func (w *taggedJSONWriter) writeTable(t *TableNode) error {
	if t == nil || t.Entries == nil || t.Entries.Len() == 0 {
		w.buf = append(w.buf, '{', '}')
		return w.maybeFlush()
	}
	entries := sortedTableEntriesUTF16(t)
	w.buf = append(w.buf, '{')
	for i, e := range entries {
		if i > 0 {
			w.buf = append(w.buf, ',')
		}
		w.buf = jsonx.AppendEscapedString(w.buf, e.Key)
		w.buf = append(w.buf, ':')
		if err := w.writeVal(e.Value); err != nil {
			return err
		}
	}
	w.buf = append(w.buf, '}')
	return w.maybeFlush()
}

func (w *taggedJSONWriter) writeVal(v *TomlVal) error {
	if v == nil {
		w.buf = append(w.buf, "null"...)
		return w.maybeFlush()
	}
	switch v.Kind {
	case KindTable:
		return w.writeTable(v.Table)
	case KindArray:
		w.buf = append(w.buf, '[')
		for i, elem := range v.Arr {
			if i > 0 {
				w.buf = append(w.buf, ',')
			}
			if err := w.writeVal(elem); err != nil {
				return err
			}
		}
		w.buf = append(w.buf, ']')
		return w.maybeFlush()
	case KindArrayOfTables:
		w.buf = append(w.buf, '[')
		for i, elem := range v.TableArr {
			if i > 0 {
				w.buf = append(w.buf, ',')
			}
			if err := w.writeTable(elem); err != nil {
				return err
			}
		}
		w.buf = append(w.buf, ']')
		return w.maybeFlush()
	case KindString:
		w.writeTagged("string", v.Str)
	case KindInt:
		w.buf = append(w.buf, `{"type":"integer","value":"`...)
		w.buf = coreio.AppendIntDecimal(w.buf, v.Int)
		w.buf = append(w.buf, '"', '}')
	case KindFloat:
		val := v.FloatRaw
		if val == "" {
			if math.IsNaN(v.Float) {
				val = "nan"
			} else if math.IsInf(v.Float, 1) {
				val = "inf"
			} else if math.IsInf(v.Float, -1) {
				val = "-inf"
			} else {
				val = strconv.FormatFloat(v.Float, 'g', -1, 64)
			}
		}
		w.writeTagged("float", val)
	case KindBool:
		if v.Bool {
			w.buf = append(w.buf, `{"type":"bool","value":"true"}`...)
		} else {
			w.buf = append(w.buf, `{"type":"bool","value":"false"}`...)
		}
	case KindDatetime:
		w.writeTagged("datetime", v.TimeStr)
	case KindDatetimeLocal:
		w.writeTagged("datetime-local", v.TimeStr)
	case KindDateLocal:
		w.writeTagged("date-local", v.TimeStr)
	case KindTimeLocal:
		w.writeTagged("time-local", v.TimeStr)
	default:
		w.buf = append(w.buf, "null"...)
	}
	return w.maybeFlush()
}

func sortedTableEntriesUTF16(t *TableNode) []mapx.Entry[string, *TomlVal] {
	if t == nil || t.Entries == nil || t.Entries.Len() == 0 {
		return nil
	}
	entries := t.Entries.Entries()
	if len(entries) <= 16 {
		for i := 1; i < len(entries); i++ {
			cur := entries[i]
			j := i - 1
			for j >= 0 && jsonx.CompareUTF16(entries[j].Key, cur.Key) > 0 {
				entries[j+1] = entries[j]
				j--
			}
			entries[j+1] = cur
		}
		return entries
	}
	sortx.SortStable(entries, func(a, b mapx.Entry[string, *TomlVal]) int {
		return jsonx.CompareUTF16(a.Key, b.Key)
	})
	return entries
}

func makeTagged(typ, val string) *jsonx.Value {
	o := jsonx.ObjectVal()
	o.ObjSet("type", jsonx.StringVal(typ))
	o.ObjSet("value", jsonx.StringVal(val))
	return o
}

// FromTaggedJSON converts a toml-test v1.0 tagged JSON document back into a TableNode.
func FromTaggedJSON(v *jsonx.Value) (*TableNode, error) {
	if v == nil || v.Kind != jsonx.KindObject {
		return nil, errors.New("toml: tagged JSON root must be an object")
	}
	tv, err := fromTaggedValue(v)
	if err != nil {
		return nil, err
	}
	if tv.Kind != KindTable {
		return nil, errors.New("toml: tagged JSON root must represent a table")
	}
	return tv.Table, nil
}

func fromTaggedValue(v *jsonx.Value) (*TomlVal, error) {
	switch v.Kind {
	case jsonx.KindArray:
		arr := make([]*TomlVal, len(v.Arr))
		for i, elem := range v.Arr {
			tv, err := fromTaggedValue(elem)
			if err != nil {
				return nil, err
			}
			arr[i] = tv
		}
		return &TomlVal{Kind: KindArray, Arr: arr}, nil

	case jsonx.KindObject:
		if v.ObjLen() == 2 {
			tVal, hasT := v.ObjGet("type")
			vVal, hasV := v.ObjGet("value")
			if hasT && hasV && tVal.Kind == jsonx.KindString && vVal.Kind == jsonx.KindString {
				return parseTaggedLeaf(tVal.Str, vVal.Str)
			}
		}
		tbl := NewTable(OriginExplicit)
		entries := v.ObjEntriesSortedUTF16()
		for _, m := range entries {
			child, err := fromTaggedValue(m.Value)
			if err != nil {
				return nil, err
			}
			tbl.Entries.Put(m.Key, child)
		}
		return tableVal(tbl), nil

	default:
		return nil, errors.New("toml: unexpected untagged JSON scalar in toml-test JSON")
	}
}

func parseTaggedLeaf(typ, val string) (*TomlVal, error) {
	switch typ {
	case "string":
		return &TomlVal{Kind: KindString, Str: val}, nil
	case "integer":
		iv, ok := coreio.ParseInt64(val)
		if !ok {
			return nil, errors.New("toml: invalid integer in tagged JSON: " + val)
		}
		return &TomlVal{Kind: KindInt, Int: iv}, nil
	case "float":
		low := coreio.ToLowerASCII(val)
		switch low {
		case "inf", "+inf":
			return &TomlVal{Kind: KindFloat, Float: math.Inf(1), FloatRaw: "inf"}, nil
		case "-inf":
			return &TomlVal{Kind: KindFloat, Float: math.Inf(-1), FloatRaw: "-inf"}, nil
		case "nan", "+nan", "-nan":
			return &TomlVal{Kind: KindFloat, Float: math.NaN(), FloatRaw: "nan"}, nil
		}
		f, err := strconv.ParseFloat(val, 64)
		if err != nil {
			return nil, errors.New("toml: invalid float in tagged JSON: " + val)
		}
		return &TomlVal{Kind: KindFloat, Float: f, FloatRaw: strconv.FormatFloat(f, 'g', -1, 64)}, nil
	case "bool":
		if val == "true" {
			return &TomlVal{Kind: KindBool, Bool: true}, nil
		}
		if val == "false" {
			return &TomlVal{Kind: KindBool, Bool: false}, nil
		}
		return nil, errors.New("toml: invalid bool in tagged JSON: " + val)
	case "datetime":
		tv, matched, err := tryParseDateTime(val)
		if !matched || err != nil || tv.Kind != KindDatetime {
			return nil, errors.New("toml: invalid datetime in tagged JSON: " + val)
		}
		return tv, nil
	case "datetime-local":
		tv, matched, err := tryParseDateTime(val)
		if !matched || err != nil || tv.Kind != KindDatetimeLocal {
			return nil, errors.New("toml: invalid datetime-local in tagged JSON: " + val)
		}
		return tv, nil
	case "date-local":
		tv, matched, err := tryParseDateTime(val)
		if !matched || err != nil || tv.Kind != KindDateLocal {
			return nil, errors.New("toml: invalid date-local in tagged JSON: " + val)
		}
		return tv, nil
	case "time-local":
		tv, matched, err := tryParseDateTime(val)
		if !matched || err != nil || tv.Kind != KindTimeLocal {
			return nil, errors.New("toml: invalid time-local in tagged JSON: " + val)
		}
		return tv, nil
	default:
		return nil, errors.New("toml: unknown tagged type: " + typ)
	}
}

// FormatKey formats a single TOML key segment, quoting it if non-bare or empty.
func FormatKey(k string) string {
	if len(k) > 0 {
		bare := true
		for i := 0; i < len(k); i++ {
			if !isBareKeyByte(k[i]) {
				bare = false
				break
			}
		}
		if bare {
			return k
		}
	}
	return string(appendTOMLString(nil, k))
}

var hexUpper = [16]byte{'0', '1', '2', '3', '4', '5', '6', '7', '8', '9', 'A', 'B', 'C', 'D', 'E', 'F'}

func appendTOMLString(dst []byte, s string) []byte {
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

func formatFloatTOML(v *TomlVal) string {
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

func appendInlineVal(dst []byte, v *TomlVal) []byte {
	switch v.Kind {
	case KindString:
		return appendTOMLString(dst, v.Str)
	case KindInt:
		return coreio.AppendIntDecimal(dst, v.Int)
	case KindFloat:
		return append(dst, formatFloatTOML(v)...)
	case KindBool:
		if v.Bool {
			return append(dst, "true"...)
		}
		return append(dst, "false"...)
	case KindDatetime, KindDatetimeLocal, KindDateLocal, KindTimeLocal:
		return append(dst, v.TimeStr...)
	case KindArray:
		dst = append(dst, '[')
		for i, elem := range v.Arr {
			if i > 0 {
				dst = append(dst, ',', ' ')
			}
			dst = appendInlineVal(dst, elem)
		}
		dst = append(dst, ']')
		return dst
	case KindArrayOfTables:
		dst = append(dst, '[')
		for i, t := range v.TableArr {
			if i > 0 {
				dst = append(dst, ',', ' ')
			}
			dst = appendInlineVal(dst, tableVal(t))
		}
		dst = append(dst, ']')
		return dst
	case KindTable:
		entries := sortedTableEntries(v.Table)
		if len(entries) == 0 {
			return append(dst, '{', '}')
		}
		dst = append(dst, '{', ' ')
		for i, e := range entries {
			if i > 0 {
				dst = append(dst, ',', ' ')
			}
			dst = append(dst, FormatKey(e.Key)...)
			dst = append(dst, ' ', '=', ' ')
			dst = appendInlineVal(dst, e.Value)
		}
		dst = append(dst, ' ', '}')
		return dst
	default:
		return dst
	}
}

func sortedTableEntries(t *TableNode) []mapx.Entry[string, *TomlVal] {
	if t == nil || t.Entries == nil || t.Entries.Len() == 0 {
		return nil
	}
	entries := t.Entries.Entries()
	if len(entries) <= 16 {
		for i := 1; i < len(entries); i++ {
			cur := entries[i]
			j := i - 1
			for j >= 0 && coreio.CompareStrings(entries[j].Key, cur.Key) > 0 {
				entries[j+1] = entries[j]
				j--
			}
			entries[j+1] = cur
		}
		return entries
	}
	sortx.SortStable(entries, func(a, b mapx.Entry[string, *TomlVal]) int {
		return coreio.CompareStrings(a.Key, b.Key)
	})
	return entries
}

// Encode serializes a TableNode into deterministic, valid TOML v1.0 bytes.
func Encode(root *TableNode) []byte {
	var out []byte
	encodeTable(&out, root, nil, false)
	return out
}

func encodeTable(out *[]byte, t *TableNode, path []string, emitHeader bool) {
	entries := sortedTableEntries(t)
	var scalars []mapx.Entry[string, *TomlVal]
	var subTables []mapx.Entry[string, *TomlVal]

	for _, e := range entries {
		if e.Value.Kind == KindTable {
			subTables = append(subTables, e)
		} else {
			scalars = append(scalars, e)
		}
	}

	if emitHeader && (len(scalars) > 0 || len(subTables) == 0) {
		if len(*out) > 0 {
			*out = append(*out, '\n')
		}
		*out = append(*out, '[')
		for i, seg := range path {
			if i > 0 {
				*out = append(*out, '.')
			}
			*out = append(*out, FormatKey(seg)...)
		}
		*out = append(*out, ']', '\n')
	}

	for _, e := range scalars {
		*out = append(*out, FormatKey(e.Key)...)
		*out = append(*out, ' ', '=', ' ')
		*out = appendInlineVal(*out, e.Value)
		*out = append(*out, '\n')
	}

	for _, e := range subTables {
		childPath := make([]string, len(path)+1)
		copy(childPath, path)
		childPath[len(path)] = e.Key
		encodeTable(out, e.Value.Table, childPath, true)
	}
}

// Layer represents one named TOML configuration layer for MergeLayers.
type Layer struct {
	Name  string
	Table *TableNode
}

// SetOverride represents one CLI `--set PATH=TOML_VAL` overlay.
type SetOverride struct {
	Path  []string
	Value *TomlVal
}

func tagProvenance(v *TomlVal, source string) *TomlVal {
	if v == nil {
		return nil
	}
	v.Provenance = source
	if v.Kind == KindTable && v.Table != nil && v.Table.Entries != nil {
		v.Table.Entries.ForEach(func(_ string, child *TomlVal) {
			tagProvenance(child, source)
		})
	}
	return v
}

func mergeTableInto(dst, src *TableNode, source string) {
	if src == nil || src.Entries == nil {
		return
	}
	entries := sortedTableEntries(src)
	for _, e := range entries {
		existing, ok := dst.Entries.Get(e.Key)
		if ok && existing.Kind == KindTable && e.Value.Kind == KindTable {
			mergeTableInto(existing.Table, e.Value.Table, source)
		} else {
			dst.Entries.Put(e.Key, tagProvenance(cloneVal(e.Value), source))
		}
	}
}

func cloneVal(v *TomlVal) *TomlVal {
	if v == nil {
		return nil
	}
	cp := *v
	switch v.Kind {
	case KindTable:
		nt := NewTable(v.Table.Origin)
		if v.Table.Entries != nil {
			v.Table.Entries.ForEach(func(k string, child *TomlVal) {
				nt.Entries.Put(k, cloneVal(child))
			})
		}
		cp.Table = nt
	case KindArray:
		cp.Arr = make([]*TomlVal, len(v.Arr))
		for i, elem := range v.Arr {
			cp.Arr[i] = cloneVal(elem)
		}
	case KindArrayOfTables:
		cp.TableArr = make([]*TableNode, len(v.TableArr))
		for i, elem := range v.TableArr {
			cp.TableArr[i] = cloneVal(tableVal(elem)).Table
		}
	}
	return &cp
}

func setPathOverlay(root *TableNode, path []string, val *TomlVal, source string) {
	cur := root
	for i := 0; i < len(path)-1; i++ {
		seg := path[i]
		existing, ok := cur.Entries.Get(seg)
		if ok && existing.Kind == KindTable {
			cur = existing.Table
		} else {
			nt := NewTable(OriginExplicit)
			cur.Entries.Put(seg, tableVal(nt))
			cur = nt
		}
	}
	cur.Entries.Put(path[len(path)-1], tagProvenance(cloneVal(val), source))
}

func parseEnvTypedValue(raw string) *TomlVal {
	if raw == "true" {
		return &TomlVal{Kind: KindBool, Bool: true}
	}
	if raw == "false" {
		return &TomlVal{Kind: KindBool, Bool: false}
	}
	if len(raw) > 0 && (raw[0] == '"' || raw[0] == '\'') {
		if v, err := ParseValueLiteral(raw); err == nil && v.Kind == KindString {
			return v
		}
		return &TomlVal{Kind: KindString, Str: raw}
	}
	if v, err := ParseValueLiteral(raw); err == nil {
		if v.Kind == KindInt || v.Kind == KindFloat || v.Kind == KindBool {
			return v
		}
	}
	return &TomlVal{Kind: KindString, Str: raw}
}

func splitDoubleUnderscore(s string) []string {
	var parts []string
	pos := 0
	for pos <= len(s) {
		idx := -1
		for i := pos; i+1 < len(s); i++ {
			if s[i] == '_' && s[i+1] == '_' {
				idx = i
				break
			}
		}
		if idx < 0 {
			parts = append(parts, coreio.ToLowerASCII(s[pos:]))
			break
		}
		parts = append(parts, coreio.ToLowerASCII(s[pos:idx]))
		pos = idx + 2
	}
	return parts
}

func hasPrefix(s, p string) bool {
	if len(s) < len(p) {
		return false
	}
	for i := 0; i < len(p); i++ {
		if s[i] != p[i] {
			return false
		}
	}
	return true
}

// MergeLayers deep-merges TOML layers, optional env-prefix variables, and CLI overrides,
// returning the merged table and leaf-level provenance map.
func MergeLayers(layers []Layer, envPrefix string, envPairs []string, overrides []SetOverride) (*TableNode, *mapx.Map[string, string]) {
	merged := NewTable(OriginRoot)

	for _, layer := range layers {
		mergeTableInto(merged, layer.Table, layer.Name)
	}

	if len(envPrefix) > 0 {
		type kv struct {
			name string
			val  string
		}
		var matched []kv
		for _, entry := range envPairs {
			eq := coreio.IndexByteString(entry, '=')
			if eq <= 0 {
				continue
			}
			k := entry[:eq]
			if hasPrefix(k, envPrefix) && len(k) > len(envPrefix) {
				matched = append(matched, kv{name: k, val: entry[eq+1:]})
			}
		}
		sortx.SortStable(matched, func(a, b kv) int {
			return coreio.CompareStrings(a.name, b.name)
		})
		for _, item := range matched {
			rem := item.name[len(envPrefix):]
			segs := splitDoubleUnderscore(rem)
			valid := true
			for _, seg := range segs {
				if len(seg) == 0 {
					valid = false
					break
				}
			}
			if !valid {
				continue
			}
			val := parseEnvTypedValue(item.val)
			setPathOverlay(merged, segs, val, "env:"+item.name)
		}
	}

	for _, ov := range overrides {
		setPathOverlay(merged, ov.Path, ov.Value, "cli")
	}

	prov := mapx.NewStringMap[string]()
	collectProvenance(merged, "", prov)
	return merged, prov
}

func collectProvenance(t *TableNode, prefix string, prov *mapx.Map[string, string]) {
	entries := sortedTableEntries(t)
	for _, e := range entries {
		seg := FormatKey(e.Key)
		full := seg
		if len(prefix) > 0 {
			full = prefix + "." + seg
		}
		if e.Value.Kind == KindTable {
			collectProvenance(e.Value.Table, full, prov)
		} else {
			prov.Put(full, e.Value.Provenance)
		}
	}
}
