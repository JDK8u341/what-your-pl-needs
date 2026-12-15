package jpathx

import (
	"bytes"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/clispec"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/diagx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonpatch"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/regexx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/utf8x"
)

const (
	maxSafeInt   int64 = 9007199254740991 // 2^53 - 1
	minSafeInt   int64 = -9007199254740991
	maxExprDepth       = 128
)

// DiagError is a compile-time JSONPath syntax or RFC 9535 static type error with byte span.
type DiagError struct {
	Expr    string
	Start   int
	End     int
	Code    string
	Message string
}

func (e *DiagError) Error() string {
	return "jpathx: " + e.Message + " at byte " + coreio.FormatUintDecimal(uint64(e.Start))
}

// RenderDiag renders this error with #19 diagx plain source-span formatting.
func (e *DiagError) RenderDiag() string {
	if !utf8x.Validate([]byte(e.Expr)) {
		return e.Error() + "\n"
	}
	sf, err := diagx.NewSourceFile("<jsonpath>", []byte(e.Expr))
	if err != nil {
		return e.Error() + "\n"
	}
	st, en := e.Start, e.End
	if st < 0 {
		st = 0
	}
	if st > len(e.Expr) {
		st = len(e.Expr)
	}
	if en < st {
		en = st
	}
	if en > len(e.Expr) {
		en = len(e.Expr)
	}
	if en == st && st < len(e.Expr) {
		_, w, _ := utf8x.DecodeNext([]byte(e.Expr[st:]))
		if w > 0 && st+w <= len(e.Expr) {
			en = st + w
		}
	}
	code := e.Code
	if code == "" {
		code = "JP001"
	}
	bundle := &diagx.DiagnosticBundle{
		File: "<jsonpath>",
		Diagnostics: []diagx.Diagnostic{
			{
				Severity: "error",
				Code:     code,
				Message:  e.Message,
				Spans: []diagx.Span{
					{
						Start:   st,
						End:     en,
						Label:   e.Message,
						Primary: true,
					},
				},
			},
		},
	}
	var buf bytes.Buffer
	bw := coreio.NewBufWriter(&buf)
	if err := diagx.RenderText(sf, bundle, diagx.TextOptions{Color: false, TabWidth: 4}, bw); err != nil {
		return e.Error() + "\n"
	}
	return buf.String()
}

// --- AST ---

type selectorKind uint8

const (
	selName selectorKind = iota
	selWildcard
	selIndex
	selSlice
	selFilter
)

type selector struct {
	kind     selectorKind
	name     string
	index    int64
	hasStart bool
	start    int64
	hasEnd   bool
	end      int64
	hasStep  bool
	step     int64
	filter   *logExpr
}

type segment struct {
	descendant bool
	selectors  []selector
}

// Query is a compiled RFC 9535 JSONPath query (root '$' or relative '@').
type Query struct {
	relative bool
	segments []segment
	singular bool
}

type staticType uint8

const (
	typeValue staticType = iota
	typeLogical
	typeNodes
)

type logKind uint8

const (
	logOr logKind = iota
	logAnd
	logNot
	logCompare
	logTestQuery
	logTestFunc
)

type cmpOp uint8

const (
	cmpEq cmpOp = iota
	cmpNe
	cmpLt
	cmpLe
	cmpGt
	cmpGe
)

type logExpr struct {
	kind  logKind
	op    cmpOp
	left  *logExpr
	right *logExpr
	cLeft *valExpr
	cRght *valExpr
	query *Query
	fn    *funcCall
}

type valKind uint8

const (
	valLiteral valKind = iota
	valSingularQuery
	valFuncCall
)

type valExpr struct {
	kind  valKind
	start int
	end   int
	lit   *jsonx.Value
	query *Query
	fn    *funcCall
}

type funcArgKind uint8

const (
	argLiteral funcArgKind = iota
	argQuery
	argLogical
	argFunc
)

type funcArg struct {
	kind    funcArgKind
	start   int
	end     int
	lit     *jsonx.Value
	query   *Query
	logical *logExpr
	fn      *funcCall
}

type funcCall struct {
	name    string
	start   int
	end     int
	retType staticType
	args    []funcArg
}

// --- Parser ---

type parser struct {
	src   string
	pos   int
	depth int
}

func (p *parser) errAt(start, end int, code, msg string) *DiagError {
	return &DiagError{
		Expr:    p.src,
		Start:   start,
		End:     end,
		Code:    code,
		Message: msg,
	}
}

func isBlank(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r'
}

func (p *parser) skipSpace() {
	for p.pos < len(p.src) && isBlank(p.src[p.pos]) {
		p.pos++
	}
}

func isNameFirst(r uint32) bool {
	return (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || r == '_' || (r >= 0x80 && utf8x.ValidScalar(r))
}

func isNameChar(r uint32) bool {
	return isNameFirst(r) || (r >= '0' && r <= '9')
}

func isQuerySingular(segs []segment) bool {
	for _, s := range segs {
		if s.descendant || len(s.selectors) != 1 {
			return false
		}
		k := s.selectors[0].kind
		if k != selName && k != selIndex {
			return false
		}
	}
	return true
}

// Compile parses and statically type-checks an RFC 9535 JSONPath query string.
func Compile(expr string) (*Query, error) {
	// Keep explicit DAG link to #12 clispec.
	_ = clispec.FlagSpec{}

	if !utf8x.Validate([]byte(expr)) {
		return nil, &DiagError{Expr: expr, Start: 0, End: len(expr), Code: "JP001", Message: "JSONPath expression is not valid UTF-8"}
	}
	p := &parser{src: expr}
	if p.pos >= len(p.src) || p.src[p.pos] != '$' {
		return nil, p.errAt(0, 1, "JP001", "JSONPath query must start with '$'")
	}
	p.pos++
	segs, err := p.parseSegments(false)
	if err != nil {
		return nil, err
	}
	if p.pos < len(p.src) {
		return nil, p.errAt(p.pos, len(p.src), "JP001", "unexpected trailing token in JSONPath query")
	}
	return &Query{
		relative: false,
		segments: segs,
		singular: isQuerySingular(segs),
	}, nil
}

func (p *parser) parseSegments(inFilter bool) ([]segment, error) {
	var segs []segment
	for {
		saved := p.pos
		if inFilter {
			p.skipSpace()
		}
		if p.pos >= len(p.src) {
			p.pos = saved
			break
		}
		c := p.src[p.pos]
		if c == '[' {
			sels, err := p.parseBracketSelectors()
			if err != nil {
				return nil, err
			}
			segs = append(segs, segment{descendant: false, selectors: sels})
			continue
		}
		if c == '.' {
			if p.pos+1 < len(p.src) && p.src[p.pos+1] == '.' {
				// Descendant segment
				dotPos := p.pos
				p.pos += 2
				if p.pos >= len(p.src) {
					return nil, p.errAt(dotPos, p.pos, "JP002", "expected selector after '..'")
				}
				switch p.src[p.pos] {
				case '[':
					sels, err := p.parseBracketSelectors()
					if err != nil {
						return nil, err
					}
					segs = append(segs, segment{descendant: true, selectors: sels})
				case '*':
					p.pos++
					segs = append(segs, segment{descendant: true, selectors: []selector{{kind: selWildcard}}})
				default:
					name, err := p.parseMemberNameShorthand()
					if err != nil {
						return nil, err
					}
					segs = append(segs, segment{descendant: true, selectors: []selector{{kind: selName, name: name}}})
				}
				continue
			}
			// Child dot segment
			dotPos := p.pos
			p.pos++
			if p.pos >= len(p.src) {
				return nil, p.errAt(dotPos, p.pos, "JP002", "expected member name or '*' after '.'")
			}
			if p.src[p.pos] == '*' {
				p.pos++
				segs = append(segs, segment{descendant: false, selectors: []selector{{kind: selWildcard}}})
			} else {
				name, err := p.parseMemberNameShorthand()
				if err != nil {
					return nil, err
				}
				segs = append(segs, segment{descendant: false, selectors: []selector{{kind: selName, name: name}}})
			}
			continue
		}
		if !inFilter && isBlank(c) {
			// RFC 9535 §2.5.1.1 allows S before segment in query
			p.skipSpace()
			if p.pos < len(p.src) && (p.src[p.pos] == '.' || p.src[p.pos] == '[') {
				continue
			}
			p.pos = saved
			break
		}
		p.pos = saved
		break
	}
	return segs, nil
}

func (p *parser) parseMemberNameShorthand() (string, error) {
	start := p.pos
	if p.pos >= len(p.src) {
		return "", p.errAt(start, start, "JP002", "expected member name")
	}
	r, w, ok := utf8x.DecodeNext([]byte(p.src[p.pos:]))
	if !ok || !isNameFirst(r) {
		return "", p.errAt(start, start+w, "JP002", "invalid member name shorthand")
	}
	p.pos += w
	for p.pos < len(p.src) {
		r2, w2, ok2 := utf8x.DecodeNext([]byte(p.src[p.pos:]))
		if !ok2 || !isNameChar(r2) {
			break
		}
		p.pos += w2
	}
	return p.src[start:p.pos], nil
}

func (p *parser) parseBracketSelectors() ([]selector, error) {
	openPos := p.pos
	p.pos++ // skip '['
	p.skipSpace()
	if p.pos >= len(p.src) || p.src[p.pos] == ']' {
		return nil, p.errAt(openPos, p.pos+1, "JP002", "bracketed segment requires at least one selector")
	}
	var sels []selector
	for {
		p.skipSpace()
		sel, err := p.parseSelector()
		if err != nil {
			return nil, err
		}
		sels = append(sels, sel)
		p.skipSpace()
		if p.pos >= len(p.src) {
			return nil, p.errAt(openPos, p.pos, "JP002", "unclosed '[' segment")
		}
		if p.src[p.pos] == ',' {
			p.pos++
			continue
		}
		if p.src[p.pos] == ']' {
			p.pos++
			return sels, nil
		}
		return nil, p.errAt(p.pos, p.pos+1, "JP002", "expected ',' or ']' in selector list")
	}
}

func (p *parser) parseSelector() (selector, error) {
	if p.pos >= len(p.src) {
		return selector{}, p.errAt(p.pos, p.pos, "JP002", "expected selector")
	}
	c := p.src[p.pos]
	switch {
	case c == '\'' || c == '"':
		s, err := p.parseStringLiteral()
		if err != nil {
			return selector{}, err
		}
		return selector{kind: selName, name: s}, nil
	case c == '*':
		p.pos++
		return selector{kind: selWildcard}, nil
	case c == '?':
		p.pos++
		p.skipSpace()
		expr, err := p.parseLogicalExpr(0)
		if err != nil {
			return selector{}, err
		}
		return selector{kind: selFilter, filter: expr}, nil
	case c == ':' || c == '-' || (c >= '0' && c <= '9'):
		return p.parseIndexOrSlice()
	default:
		return selector{}, p.errAt(p.pos, p.pos+1, "JP002", "invalid selector")
	}
}

func (p *parser) parseStrictInt() (int64, error) {
	start := p.pos
	if p.pos >= len(p.src) {
		return 0, p.errAt(start, start, "JP003", "expected integer")
	}
	neg := false
	if p.src[p.pos] == '-' {
		neg = true
		p.pos++
	}
	if p.pos >= len(p.src) || p.src[p.pos] < '0' || p.src[p.pos] > '9' {
		return 0, p.errAt(start, p.pos, "JP003", "invalid integer literal")
	}
	digStart := p.pos
	if p.src[p.pos] == '0' {
		p.pos++
		if neg {
			return 0, p.errAt(start, p.pos, "JP003", "RFC 9535 forbids '-0' integer selector")
		}
		if p.pos < len(p.src) && p.src[p.pos] >= '0' && p.src[p.pos] <= '9' {
			for p.pos < len(p.src) && p.src[p.pos] >= '0' && p.src[p.pos] <= '9' {
				p.pos++
			}
			return 0, p.errAt(start, p.pos, "JP003", "RFC 9535 forbids leading zeros in integer selector")
		}
		return 0, nil
	}
	for p.pos < len(p.src) && p.src[p.pos] >= '0' && p.src[p.pos] <= '9' {
		p.pos++
	}
	u, ok := coreio.ParseUint64(p.src[digStart:p.pos])
	if !ok || u > uint64(maxSafeInt) {
		return 0, p.errAt(start, p.pos, "JP003", "integer selector outside I-JSON safe range")
	}
	val := int64(u)
	if neg {
		val = -val
	}
	return val, nil
}

func (p *parser) parseIndexOrSlice() (selector, error) {
	var sel selector
	if p.src[p.pos] != ':' {
		v, err := p.parseStrictInt()
		if err != nil {
			return selector{}, err
		}
		p.skipSpace()
		if p.pos >= len(p.src) || p.src[p.pos] != ':' {
			return selector{kind: selIndex, index: v}, nil
		}
		sel.hasStart = true
		sel.start = v
	}
	sel.kind = selSlice
	p.pos++ // skip first ':'
	p.skipSpace()
	if p.pos < len(p.src) && (p.src[p.pos] == '-' || (p.src[p.pos] >= '0' && p.src[p.pos] <= '9')) {
		v, err := p.parseStrictInt()
		if err != nil {
			return selector{}, err
		}
		sel.hasEnd = true
		sel.end = v
		p.skipSpace()
	}
	if p.pos < len(p.src) && p.src[p.pos] == ':' {
		p.pos++ // skip second ':'
		p.skipSpace()
		if p.pos < len(p.src) && (p.src[p.pos] == '-' || (p.src[p.pos] >= '0' && p.src[p.pos] <= '9')) {
			v, err := p.parseStrictInt()
			if err != nil {
				return selector{}, err
			}
			sel.hasStep = true
			sel.step = v
		}
	}
	return sel, nil
}

func hexDigit(b byte) (uint32, bool) {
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

func (p *parser) parseHex4(escPos int) (uint32, error) {
	if p.pos+4 > len(p.src) {
		return 0, p.errAt(escPos, len(p.src), "JP004", "truncated \\uXXXX escape")
	}
	var cp uint32
	for i := 0; i < 4; i++ {
		d, ok := hexDigit(p.src[p.pos+i])
		if !ok {
			return 0, p.errAt(escPos, p.pos+4, "JP004", "invalid hex digit in \\uXXXX escape")
		}
		cp = (cp << 4) | d
	}
	p.pos += 4
	return cp, nil
}

func (p *parser) parseStringLiteral() (string, error) {
	quotePos := p.pos
	quote := p.src[p.pos]
	p.pos++
	var out []byte
	var encBuf [4]byte

	for p.pos < len(p.src) {
		c := p.src[p.pos]
		if c == quote {
			p.pos++
			return string(out), nil
		}
		if c < 0x20 {
			return "", p.errAt(p.pos, p.pos+1, "JP004", "unescaped control character in string literal")
		}
		if c == '\\' {
			escPos := p.pos
			p.pos++
			if p.pos >= len(p.src) {
				return "", p.errAt(escPos, p.pos, "JP004", "unterminated escape sequence in string literal")
			}
			ec := p.src[p.pos]
			p.pos++
			switch ec {
			case '\'':
				if quote != '\'' {
					return "", p.errAt(escPos, p.pos, "JP004", "RFC 9535 forbids \\' inside double-quoted string")
				}
				out = append(out, '\'')
			case '"':
				if quote != '"' {
					return "", p.errAt(escPos, p.pos, "JP004", "RFC 9535 forbids \\\" inside single-quoted string")
				}
				out = append(out, '"')
			case '\\':
				out = append(out, '\\')
			case '/':
				out = append(out, '/')
			case 'b':
				out = append(out, '\b')
			case 'f':
				out = append(out, '\f')
			case 'n':
				out = append(out, '\n')
			case 'r':
				out = append(out, '\r')
			case 't':
				out = append(out, '\t')
			case 'u':
				cp, err := p.parseHex4(escPos)
				if err != nil {
					return "", err
				}
				if cp >= 0xD800 && cp <= 0xDBFF {
					if p.pos+2 > len(p.src) || p.src[p.pos] != '\\' || p.src[p.pos+1] != 'u' {
						return "", p.errAt(escPos, p.pos, "JP004", "unpaired high surrogate in string literal")
					}
					p.pos += 2
					low, err := p.parseHex4(escPos)
					if err != nil {
						return "", err
					}
					if low < 0xDC00 || low > 0xDFFF {
						return "", p.errAt(escPos, p.pos, "JP004", "invalid low surrogate in string literal")
					}
					cp = 0x10000 + ((cp - 0xD800) << 10) + (low - 0xDC00)
				} else if cp >= 0xDC00 && cp <= 0xDFFF {
					return "", p.errAt(escPos, p.pos, "JP004", "unpaired low surrogate in string literal")
				}
				n := utf8x.EncodeRune(cp, encBuf[:])
				out = append(out, encBuf[:n]...)
			default:
				return "", p.errAt(escPos, p.pos, "JP004", "invalid escape sequence in string literal")
			}
			continue
		}
		_, w, _ := utf8x.DecodeNext([]byte(p.src[p.pos:]))
		out = append(out, p.src[p.pos:p.pos+w]...)
		p.pos += w
	}
	return "", p.errAt(quotePos, len(p.src), "JP004", "unterminated string literal")
}

// --- Pratt Filter Expression Parser & RFC 9535 Static Type Checker ---

const (
	precNone = 0
	precOr   = 1
	precAnd  = 2
)

func (p *parser) peekLogicalOp() (int, logKind) {
	if p.pos+1 < len(p.src) {
		if p.src[p.pos] == '|' && p.src[p.pos+1] == '|' {
			return precOr, logOr
		}
		if p.src[p.pos] == '&' && p.src[p.pos+1] == '&' {
			return precAnd, logAnd
		}
	}
	return precNone, 0
}

func (p *parser) peekCmpOp() (cmpOp, int, bool) {
	if p.pos >= len(p.src) {
		return 0, 0, false
	}
	if p.pos+1 < len(p.src) {
		s2 := p.src[p.pos : p.pos+2]
		switch s2 {
		case "==":
			return cmpEq, 2, true
		case "!=":
			return cmpNe, 2, true
		case "<=":
			return cmpLe, 2, true
		case ">=":
			return cmpGe, 2, true
		}
	}
	switch p.src[p.pos] {
	case '<':
		return cmpLt, 1, true
	case '>':
		return cmpGt, 1, true
	}
	return 0, 0, false
}

func (p *parser) parseLogicalExpr(minPrec int) (*logExpr, error) {
	p.depth++
	if p.depth > maxExprDepth {
		return nil, p.errAt(p.pos, p.pos+1, "JP005", "filter expression nesting exceeds maximum depth")
	}
	defer func() { p.depth-- }()

	lhs, err := p.parseLogicalBasic()
	if err != nil {
		return nil, err
	}
	for {
		p.skipSpace()
		prec, kind := p.peekLogicalOp()
		if prec <= minPrec {
			break
		}
		p.pos += 2
		p.skipSpace()
		rhs, err := p.parseLogicalExpr(prec)
		if err != nil {
			return nil, err
		}
		lhs = &logExpr{kind: kind, left: lhs, right: rhs}
	}
	return lhs, nil
}

func (p *parser) parseLogicalBasic() (*logExpr, error) {
	p.skipSpace()
	if p.pos >= len(p.src) {
		return nil, p.errAt(p.pos, p.pos, "JP005", "expected filter expression")
	}

	// Prefix '!' attaches ONLY to paren-expr or test-expr (per RFC 9535 §2.3.5.1).
	if p.src[p.pos] == '!' {
		bangPos := p.pos
		p.pos++
		p.skipSpace()
		if p.pos >= len(p.src) {
			return nil, p.errAt(bangPos, p.pos, "JP005", "expected expression after '!'")
		}
		if p.src[p.pos] == '(' {
			inner, err := p.parseParenLogical()
			if err != nil {
				return nil, err
			}
			return &logExpr{kind: logNot, left: inner}, nil
		}
		if p.src[p.pos] == '!' {
			return nil, p.errAt(p.pos, p.pos+1, "JP005", "RFC 9535 requires parentheses around nested '!'")
		}
		// Must be a valid test-expr (query or LogicalType/NodesType function)
		item, err := p.parsePrimaryItem()
		if err != nil {
			return nil, err
		}
		p.skipSpace()
		if _, _, isCmp := p.peekCmpOp(); isCmp {
			return nil, p.errAt(bangPos, p.pos, "JP006", "use parentheses to negate a comparison expression: !(a == b)")
		}
		testNode, err := p.itemToTestExpr(item)
		if err != nil {
			return nil, err
		}
		return &logExpr{kind: logNot, left: testNode}, nil
	}

	if p.src[p.pos] == '(' {
		return p.parseParenLogical()
	}

	left, err := p.parsePrimaryItem()
	if err != nil {
		return nil, err
	}
	p.skipSpace()
	if op, opLen, isCmp := p.peekCmpOp(); isCmp {
		cLeft, err := p.itemToComparable(left)
		if err != nil {
			return nil, err
		}
		p.pos += opLen
		p.skipSpace()
		right, err := p.parsePrimaryItem()
		if err != nil {
			return nil, err
		}
		cRight, err := p.itemToComparable(right)
		if err != nil {
			return nil, err
		}
		p.skipSpace()
		if _, _, chained := p.peekCmpOp(); chained {
			return nil, p.errAt(p.pos, p.pos+1, "JP005", "comparison operators are non-associative")
		}
		return &logExpr{kind: logCompare, op: op, cLeft: cLeft, cRght: cRight}, nil
	}

	return p.itemToTestExpr(left)
}

func (p *parser) parseParenLogical() (*logExpr, error) {
	openPos := p.pos
	p.pos++ // skip '('
	p.skipSpace()
	inner, err := p.parseLogicalExpr(precNone)
	if err != nil {
		return nil, err
	}
	p.skipSpace()
	if p.pos >= len(p.src) || p.src[p.pos] != ')' {
		return nil, p.errAt(openPos, p.pos, "JP005", "unclosed '(' in filter expression")
	}
	p.pos++
	return inner, nil
}

type primaryItem struct {
	kind  funcArgKind
	start int
	end   int
	lit   *jsonx.Value
	query *Query
	fn    *funcCall
}

func (p *parser) itemToComparable(it primaryItem) (*valExpr, error) {
	switch it.kind {
	case argLiteral:
		return &valExpr{kind: valLiteral, start: it.start, end: it.end, lit: it.lit}, nil
	case argQuery:
		if !it.query.singular {
			return nil, p.errAt(it.start, it.end, "JP006", "non-singular query cannot be used as comparison operand")
		}
		return &valExpr{kind: valSingularQuery, start: it.start, end: it.end, query: it.query}, nil
	case argFunc:
		if it.fn.retType != typeValue {
			return nil, p.errAt(it.start, it.end, "JP006", "function '"+it.fn.name+"' returns LogicalType, not ValueType; cannot compare")
		}
		return &valExpr{kind: valFuncCall, start: it.start, end: it.end, fn: it.fn}, nil
	default:
		return nil, p.errAt(it.start, it.end, "JP006", "expected comparable ValueType expression")
	}
}

func (p *parser) itemToTestExpr(it primaryItem) (*logExpr, error) {
	switch it.kind {
	case argQuery:
		return &logExpr{kind: logTestQuery, query: it.query}, nil
	case argFunc:
		if it.fn.retType == typeValue {
			return nil, p.errAt(it.start, it.end, "JP006", "function '"+it.fn.name+"' returns ValueType; cannot be used directly as LogicalType test")
		}
		return &logExpr{kind: logTestFunc, fn: it.fn}, nil
	case argLiteral:
		return nil, p.errAt(it.start, it.end, "JP006", "bare literal has ValueType; cannot be used directly as LogicalType test")
	default:
		return nil, p.errAt(it.start, it.end, "JP006", "expected LogicalType or test expression")
	}
}

func (p *parser) parsePrimaryItem() (primaryItem, error) {
	p.skipSpace()
	start := p.pos
	if p.pos >= len(p.src) {
		return primaryItem{}, p.errAt(start, start, "JP005", "expected expression")
	}
	c := p.src[p.pos]

	// Filter query: $... or @...
	if c == '$' || c == '@' {
		rel := c == '@'
		p.pos++
		segs, err := p.parseSegments(true)
		if err != nil {
			return primaryItem{}, err
		}
		return primaryItem{
			kind:  argQuery,
			start: start,
			end:   p.pos,
			query: &Query{
				relative: rel,
				segments: segs,
				singular: isQuerySingular(segs),
			},
		}, nil
	}

	// String literal
	if c == '\'' || c == '"' {
		s, err := p.parseStringLiteral()
		if err != nil {
			return primaryItem{}, err
		}
		return primaryItem{
			kind:  argLiteral,
			start: start,
			end:   p.pos,
			lit:   jsonx.StringVal(s),
		}, nil
	}

	// JSON number literal
	if c == '-' || (c >= '0' && c <= '9') {
		num, err := p.parseNumberLiteral()
		if err != nil {
			return primaryItem{}, err
		}
		return primaryItem{
			kind:  argLiteral,
			start: start,
			end:   p.pos,
			lit:   num,
		}, nil
	}

	// Keyword literal (true, false, null) or RFC 9535 function call name(...)
	if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_' {
		idStart := p.pos
		for p.pos < len(p.src) {
			ch := p.src[p.pos]
			if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '_' {
				p.pos++
			} else {
				break
			}
		}
		ident := p.src[idStart:p.pos]
		if p.pos < len(p.src) && p.src[p.pos] == '(' {
			fn, err := p.parseFuncCall(ident, idStart)
			if err != nil {
				return primaryItem{}, err
			}
			return primaryItem{
				kind:  argFunc,
				start: idStart,
				end:   p.pos,
				fn:    fn,
			}, nil
		}
		switch ident {
		case "true":
			return primaryItem{kind: argLiteral, start: idStart, end: p.pos, lit: jsonx.BoolVal(true)}, nil
		case "false":
			return primaryItem{kind: argLiteral, start: idStart, end: p.pos, lit: jsonx.BoolVal(false)}, nil
		case "null":
			return primaryItem{kind: argLiteral, start: idStart, end: p.pos, lit: &jsonx.Value{Kind: jsonx.KindNull}}, nil
		default:
			return primaryItem{}, p.errAt(idStart, p.pos, "JP005", "unexpected identifier '"+ident+"'")
		}
	}

	return primaryItem{}, p.errAt(start, start+1, "JP005", "unexpected token in filter expression")
}

func (p *parser) parseNumberLiteral() (*jsonx.Value, error) {
	start := p.pos
	if p.src[p.pos] == '-' {
		p.pos++
	}
	if p.pos >= len(p.src) || p.src[p.pos] < '0' || p.src[p.pos] > '9' {
		return nil, p.errAt(start, p.pos, "JP003", "invalid number literal")
	}
	if p.src[p.pos] == '0' {
		p.pos++
		if p.pos < len(p.src) && p.src[p.pos] >= '0' && p.src[p.pos] <= '9' {
			return nil, p.errAt(start, p.pos+1, "JP003", "leading zero in number literal")
		}
	} else {
		for p.pos < len(p.src) && p.src[p.pos] >= '0' && p.src[p.pos] <= '9' {
			p.pos++
		}
	}
	if p.pos < len(p.src) && p.src[p.pos] == '.' {
		p.pos++
		if p.pos >= len(p.src) || p.src[p.pos] < '0' || p.src[p.pos] > '9' {
			return nil, p.errAt(start, p.pos, "JP003", "expected digits after decimal point")
		}
		for p.pos < len(p.src) && p.src[p.pos] >= '0' && p.src[p.pos] <= '9' {
			p.pos++
		}
	}
	if p.pos < len(p.src) && (p.src[p.pos] == 'e' || p.src[p.pos] == 'E') {
		p.pos++
		if p.pos < len(p.src) && (p.src[p.pos] == '+' || p.src[p.pos] == '-') {
			p.pos++
		}
		if p.pos >= len(p.src) || p.src[p.pos] < '0' || p.src[p.pos] > '9' {
			return nil, p.errAt(start, p.pos, "JP003", "expected digits in number exponent")
		}
		for p.pos < len(p.src) && p.src[p.pos] >= '0' && p.src[p.pos] <= '9' {
			p.pos++
		}
	}
	return &jsonx.Value{Kind: jsonx.KindNumber, NumRaw: p.src[start:p.pos]}, nil
}

type funcSig struct {
	params  []staticType
	retType staticType
}

func lookupFuncSig(name string) (funcSig, bool) {
	switch name {
	case "length":
		return funcSig{params: []staticType{typeValue}, retType: typeValue}, true
	case "count":
		return funcSig{params: []staticType{typeNodes}, retType: typeValue}, true
	case "match":
		return funcSig{params: []staticType{typeValue, typeValue}, retType: typeLogical}, true
	case "search":
		return funcSig{params: []staticType{typeValue, typeValue}, retType: typeLogical}, true
	case "value":
		return funcSig{params: []staticType{typeNodes}, retType: typeValue}, true
	default:
		return funcSig{}, false
	}
}

func (p *parser) parseFuncCall(name string, nameStart int) (*funcCall, error) {
	sig, ok := lookupFuncSig(name)
	if !ok {
		return nil, p.errAt(nameStart, p.pos, "JP006", "unknown RFC 9535 function extension '"+name+"'")
	}
	p.pos++ // skip '('
	p.skipSpace()

	var args []funcArg
	if p.pos < len(p.src) && p.src[p.pos] != ')' {
		for {
			p.skipSpace()
			arg, err := p.parseFuncArg()
			if err != nil {
				return nil, err
			}
			args = append(args, arg)
			p.skipSpace()
			if p.pos >= len(p.src) {
				return nil, p.errAt(nameStart, p.pos, "JP005", "unclosed function call '"+name+"('")
			}
			if p.src[p.pos] == ',' {
				p.pos++
				continue
			}
			if p.src[p.pos] == ')' {
				break
			}
			return nil, p.errAt(p.pos, p.pos+1, "JP005", "expected ',' or ')' in function arguments")
		}
	}
	if p.pos >= len(p.src) || p.src[p.pos] != ')' {
		return nil, p.errAt(nameStart, p.pos, "JP005", "unclosed function call '"+name+"('")
	}
	p.pos++ // skip ')'

	if len(args) != len(sig.params) {
		return nil, p.errAt(nameStart, p.pos, "JP006", "function '"+name+"' expects "+
			coreio.FormatUintDecimal(uint64(len(sig.params)))+" argument(s), got "+
			coreio.FormatUintDecimal(uint64(len(args))))
	}

	for i, want := range sig.params {
		if err := p.checkFuncArgType(name, i, args[i], want); err != nil {
			return nil, err
		}
	}

	return &funcCall{
		name:    name,
		start:   nameStart,
		end:     p.pos,
		retType: sig.retType,
		args:    args,
	}, nil
}

func (p *parser) parseFuncArg() (funcArg, error) {
	p.skipSpace()
	start := p.pos
	if p.pos >= len(p.src) {
		return funcArg{}, p.errAt(start, start, "JP005", "expected function argument")
	}
	// If starts with '!' or '(', it MUST be a LogicalExpr.
	if p.src[p.pos] == '!' || p.src[p.pos] == '(' {
		le, err := p.parseLogicalExpr(precNone)
		if err != nil {
			return funcArg{}, err
		}
		return funcArg{kind: argLogical, start: start, end: p.pos, logical: le}, nil
	}

	it, err := p.parsePrimaryItem()
	if err != nil {
		return funcArg{}, err
	}
	p.skipSpace()

	// Check if this primary item continues into a comparison or logical binary expression!
	if _, _, isCmp := p.peekCmpOp(); isCmp {
		// Rewind and parse full LogicalExpr!
		p.pos = start
		le, err := p.parseLogicalExpr(precNone)
		if err != nil {
			return funcArg{}, err
		}
		return funcArg{kind: argLogical, start: start, end: p.pos, logical: le}, nil
	}
	if prec, _ := p.peekLogicalOp(); prec != precNone {
		p.pos = start
		le, err := p.parseLogicalExpr(precNone)
		if err != nil {
			return funcArg{}, err
		}
		return funcArg{kind: argLogical, start: start, end: p.pos, logical: le}, nil
	}

	return funcArg{
		kind:  it.kind,
		start: it.start,
		end:   it.end,
		lit:   it.lit,
		query: it.query,
		fn:    it.fn,
	}, nil
}

func (p *parser) checkFuncArgType(fnName string, idx int, arg funcArg, want staticType) error {
	switch want {
	case typeValue:
		switch arg.kind {
		case argLiteral:
			return nil
		case argQuery:
			if !arg.query.singular {
				return p.errAt(arg.start, arg.end, "JP006", "function '"+fnName+"' parameter requires ValueType (singular query), got non-singular NodesType")
			}
			return nil
		case argFunc:
			if arg.fn.retType != typeValue {
				return p.errAt(arg.start, arg.end, "JP006", "function '"+fnName+"' parameter requires ValueType")
			}
			return nil
		default:
			return p.errAt(arg.start, arg.end, "JP006", "function '"+fnName+"' parameter requires ValueType, got LogicalType")
		}
	case typeNodes:
		switch arg.kind {
		case argQuery:
			return nil
		case argFunc:
			if arg.fn.retType == typeNodes {
				return nil
			}
			return p.errAt(arg.start, arg.end, "JP006", "function '"+fnName+"' parameter requires NodesType")
		default:
			return p.errAt(arg.start, arg.end, "JP006", "function '"+fnName+"' parameter requires NodesType")
		}
	case typeLogical:
		switch arg.kind {
		case argLogical, argQuery:
			return nil
		case argFunc:
			if arg.fn.retType == typeLogical || arg.fn.retType == typeNodes {
				return nil
			}
			return p.errAt(arg.start, arg.end, "JP006", "function '"+fnName+"' parameter requires LogicalType")
		default:
			return p.errAt(arg.start, arg.end, "JP006", "function '"+fnName+"' parameter requires LogicalType, got ValueType")
		}
	}
	return nil
}

// --- Evaluator & RFC 9535 §2.7 Normalized Path Formatting ---

// NodeMatch pairs a matched JSON value with its RFC 9535 §2.7 Normalized Path.
type NodeMatch struct {
	NormalizedPath string
	Value          *jsonx.Value
}

func escapeNormalizedName(name string) string {
	const hexChars = "0123456789abcdef"
	var out []byte
	out = make([]byte, 0, len(name)+4)
	for i := 0; i < len(name); i++ {
		c := name[i]
		switch c {
		case '\'':
			out = append(out, '\\', '\'')
		case '\\':
			out = append(out, '\\', '\\')
		case '\b':
			out = append(out, '\\', 'b')
		case '\f':
			out = append(out, '\\', 'f')
		case '\n':
			out = append(out, '\\', 'n')
		case '\r':
			out = append(out, '\\', 'r')
		case '\t':
			out = append(out, '\\', 't')
		default:
			if c < 0x20 {
				out = append(out, '\\', 'u', '0', '0', hexChars[c>>4], hexChars[c&0x0F])
			} else {
				out = append(out, c)
			}
		}
	}
	return string(out)
}

func appendMemberPath(base, name string) string {
	return base + "['" + escapeNormalizedName(name) + "']"
}

func appendIndexPath(base string, idx int) string {
	return base + "[" + coreio.FormatUintDecimal(uint64(idx)) + "]"
}

type evalCtx struct {
	root       *jsonx.Value
	regexCache *mapx.Map[string, *regexx.Regex]
}

func (c *evalCtx) getRegex(pat string, fullMatch bool) *regexx.Regex {
	key := "S:" + pat
	if fullMatch {
		key = "M:" + pat
	}
	if cached, ok := c.regexCache.Get(key); ok {
		return cached
	}
	compilePat := pat
	if fullMatch {
		compilePat = "^(?:" + pat + ")$"
	}
	re, err := regexx.Compile(compilePat, false)
	if err != nil {
		c.regexCache.Put(key, nil)
		return nil
	}
	c.regexCache.Put(key, re)
	return re
}

// Eval evaluates the compiled JSONPath query against doc and returns all matched nodes
// in deterministic RFC 9535 / RFC 8785 UTF-16 member order.
func (q *Query) Eval(doc *jsonx.Value) []NodeMatch {
	ctx := &evalCtx{
		root:       doc,
		regexCache: mapx.NewStringMap[*regexx.Regex](),
	}
	return ctx.evalQuery(q, NodeMatch{NormalizedPath: "$", Value: doc}, true)
}

func (c *evalCtx) evalQuery(q *Query, cur NodeMatch, trackPaths bool) []NodeMatch {
	var start NodeMatch
	if q.relative {
		start = cur
	} else {
		start = NodeMatch{NormalizedPath: "$", Value: c.root}
	}
	nodes := []NodeMatch{start}
	for i := range q.segments {
		seg := &q.segments[i]
		var next []NodeMatch
		if seg.descendant {
			for _, n := range nodes {
				c.evalDescendant(n, seg.selectors, trackPaths, &next)
			}
		} else {
			for _, n := range nodes {
				c.applySelectors(n, seg.selectors, trackPaths, &next)
			}
		}
		nodes = next
		if len(nodes) == 0 {
			break
		}
	}
	return nodes
}

func (c *evalCtx) evalDescendant(root NodeMatch, sels []selector, trackPaths bool, out *[]NodeMatch) {
	// Strictly iterative pre-order traversal (DP-03 safe on 500+ deep trees!).
	stack := []NodeMatch{root}
	for len(stack) > 0 {
		cur := stack[len(stack)-1]
		stack = stack[:len(stack)-1]

		c.applySelectors(cur, sels, trackPaths, out)

		if cur.Value == nil {
			continue
		}
		switch cur.Value.Kind {
		case jsonx.KindArray:
			arr := cur.Value.Arr
			for i := len(arr) - 1; i >= 0; i-- {
				p := ""
				if trackPaths {
					p = appendIndexPath(cur.NormalizedPath, i)
				}
				stack = append(stack, NodeMatch{NormalizedPath: p, Value: arr[i]})
			}
		case jsonx.KindObject:
			entries := cur.Value.ObjEntriesSortedUTF16()
			for i := len(entries) - 1; i >= 0; i-- {
				p := ""
				if trackPaths {
					p = appendMemberPath(cur.NormalizedPath, entries[i].Key)
				}
				stack = append(stack, NodeMatch{NormalizedPath: p, Value: entries[i].Value})
			}
		}
	}
}

func clampInt64(v, lo, hi int64) int64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func (c *evalCtx) applySelectors(node NodeMatch, sels []selector, trackPaths bool, out *[]NodeMatch) {
	v := node.Value
	if v == nil {
		return
	}
	for i := range sels {
		sel := &sels[i]
		switch sel.kind {
		case selName:
			if v.Kind == jsonx.KindObject {
				if child, ok := v.ObjGet(sel.name); ok {
					p := ""
					if trackPaths {
						p = appendMemberPath(node.NormalizedPath, sel.name)
					}
					*out = append(*out, NodeMatch{NormalizedPath: p, Value: child})
				}
			}
		case selWildcard:
			switch v.Kind {
			case jsonx.KindArray:
				for idx, elem := range v.Arr {
					p := ""
					if trackPaths {
						p = appendIndexPath(node.NormalizedPath, idx)
					}
					*out = append(*out, NodeMatch{NormalizedPath: p, Value: elem})
				}
			case jsonx.KindObject:
				entries := v.ObjEntriesSortedUTF16()
				for _, m := range entries {
					p := ""
					if trackPaths {
						p = appendMemberPath(node.NormalizedPath, m.Key)
					}
					*out = append(*out, NodeMatch{NormalizedPath: p, Value: m.Value})
				}
			}
		case selIndex:
			if v.Kind == jsonx.KindArray {
				n := int64(len(v.Arr))
				idx := sel.index
				if idx < 0 {
					idx += n
				}
				if idx >= 0 && idx < n {
					p := ""
					if trackPaths {
						p = appendIndexPath(node.NormalizedPath, int(idx))
					}
					*out = append(*out, NodeMatch{NormalizedPath: p, Value: v.Arr[idx]})
				}
			}
		case selSlice:
			if v.Kind == jsonx.KindArray {
				step := int64(1)
				if sel.hasStep {
					step = sel.step
				}
				if step == 0 {
					continue
				}
				n := int64(len(v.Arr))
				var start, end int64
				if step > 0 {
					start = 0
					end = n
				} else {
					start = n - 1
					end = -n - 1
				}
				if sel.hasStart {
					start = sel.start
				}
				if sel.hasEnd {
					end = sel.end
				}
				nStart := start
				if nStart < 0 {
					nStart += n
				}
				nEnd := end
				if nEnd < 0 {
					nEnd += n
				}
				if step > 0 {
					lower := clampInt64(nStart, 0, n)
					upper := clampInt64(nEnd, 0, n)
					for idx := lower; idx < upper; idx += step {
						p := ""
						if trackPaths {
							p = appendIndexPath(node.NormalizedPath, int(idx))
						}
						*out = append(*out, NodeMatch{NormalizedPath: p, Value: v.Arr[idx]})
					}
				} else {
					upper := clampInt64(nStart, -1, n-1)
					lower := clampInt64(nEnd, -1, n-1)
					for idx := upper; idx > lower; idx += step {
						p := ""
						if trackPaths {
							p = appendIndexPath(node.NormalizedPath, int(idx))
						}
						*out = append(*out, NodeMatch{NormalizedPath: p, Value: v.Arr[idx]})
					}
				}
			}
		case selFilter:
			switch v.Kind {
			case jsonx.KindArray:
				for idx, elem := range v.Arr {
					if c.evalLogical(sel.filter, NodeMatch{Value: elem}) {
						p := ""
						if trackPaths {
							p = appendIndexPath(node.NormalizedPath, idx)
						}
						*out = append(*out, NodeMatch{NormalizedPath: p, Value: elem})
					}
				}
			case jsonx.KindObject:
				entries := v.ObjEntriesSortedUTF16()
				for _, m := range entries {
					if c.evalLogical(sel.filter, NodeMatch{Value: m.Value}) {
						p := ""
						if trackPaths {
							p = appendMemberPath(node.NormalizedPath, m.Key)
						}
						*out = append(*out, NodeMatch{NormalizedPath: p, Value: m.Value})
					}
				}
			}
		}
	}
}

func (c *evalCtx) evalLogical(e *logExpr, cur NodeMatch) bool {
	switch e.kind {
	case logOr:
		return c.evalLogical(e.left, cur) || c.evalLogical(e.right, cur)
	case logAnd:
		return c.evalLogical(e.left, cur) && c.evalLogical(e.right, cur)
	case logNot:
		return !c.evalLogical(e.left, cur)
	case logTestQuery:
		return len(c.evalQuery(e.query, cur, false)) > 0
	case logTestFunc:
		return c.evalLogicalFunc(e.fn, cur)
	case logCompare:
		a := c.evalValue(e.cLeft, cur)
		b := c.evalValue(e.cRght, cur)
		return evalCompare(e.op, a, b)
	default:
		return false
	}
}

func (c *evalCtx) evalValue(e *valExpr, cur NodeMatch) *jsonx.Value {
	switch e.kind {
	case valLiteral:
		return e.lit
	case valSingularQuery:
		nodes := c.evalQuery(e.query, cur, false)
		if len(nodes) == 1 {
			return nodes[0].Value
		}
		return nil // Nothing
	case valFuncCall:
		return c.evalValueFunc(e.fn, cur)
	default:
		return nil
	}
}

func (c *evalCtx) evalArgAsValue(arg funcArg, cur NodeMatch) *jsonx.Value {
	switch arg.kind {
	case argLiteral:
		return arg.lit
	case argQuery:
		nodes := c.evalQuery(arg.query, cur, false)
		if len(nodes) == 1 {
			return nodes[0].Value
		}
		return nil
	case argFunc:
		return c.evalValueFunc(arg.fn, cur)
	default:
		return nil
	}
}

func (c *evalCtx) evalArgAsNodes(arg funcArg, cur NodeMatch) []NodeMatch {
	if arg.kind == argQuery {
		return c.evalQuery(arg.query, cur, false)
	}
	return nil
}

func (c *evalCtx) evalValueFunc(fn *funcCall, cur NodeMatch) *jsonx.Value {
	switch fn.name {
	case "length":
		v := c.evalArgAsValue(fn.args[0], cur)
		if v == nil {
			return nil
		}
		switch v.Kind {
		case jsonx.KindString:
			return jsonx.IntVal(int64(utf8x.RuneCount([]byte(v.Str))))
		case jsonx.KindArray:
			return jsonx.IntVal(int64(len(v.Arr)))
		case jsonx.KindObject:
			return jsonx.IntVal(int64(v.ObjLen()))
		default:
			return nil // Nothing
		}
	case "count":
		nodes := c.evalArgAsNodes(fn.args[0], cur)
		return jsonx.IntVal(int64(len(nodes)))
	case "value":
		nodes := c.evalArgAsNodes(fn.args[0], cur)
		if len(nodes) == 1 {
			return nodes[0].Value
		}
		return nil // Nothing
	default:
		return nil
	}
}

func (c *evalCtx) evalLogicalFunc(fn *funcCall, cur NodeMatch) bool {
	switch fn.name {
	case "match", "search":
		vStr := c.evalArgAsValue(fn.args[0], cur)
		vPat := c.evalArgAsValue(fn.args[1], cur)
		if vStr == nil || vPat == nil || vStr.Kind != jsonx.KindString || vPat.Kind != jsonx.KindString {
			return false
		}
		fullMatch := fn.name == "match"
		re := c.getRegex(vPat.Str, fullMatch)
		if re == nil {
			return false
		}
		if fullMatch {
			return re.MatchFull([]byte(vStr.Str))
		}
		return re.Match([]byte(vStr.Str))
	default:
		return false
	}
}

func valuesEqual(a, b *jsonx.Value) bool {
	if a == nil && b == nil {
		return true // RFC 9535: Nothing == Nothing is true!
	}
	if a == nil || b == nil {
		return false
	}
	return jsonpatch.DeepEqual(a, b)
}

func valuesLess(a, b *jsonx.Value) bool {
	if a == nil || b == nil {
		return false
	}
	if a.Kind == jsonx.KindNumber && b.Kind == jsonx.KindNumber {
		return jsonx.CompareDecimal(a.NumRaw, b.NumRaw) < 0
	}
	if a.Kind == jsonx.KindString && b.Kind == jsonx.KindString {
		return coreio.CompareStrings(a.Str, b.Str) < 0
	}
	return false
}

func evalCompare(op cmpOp, a, b *jsonx.Value) bool {
	switch op {
	case cmpEq:
		return valuesEqual(a, b)
	case cmpNe:
		return !valuesEqual(a, b)
	case cmpLt:
		return valuesLess(a, b)
	case cmpLe:
		return valuesLess(a, b) || valuesEqual(a, b)
	case cmpGt:
		return valuesLess(b, a)
	case cmpGe:
		return valuesLess(b, a) || valuesEqual(a, b)
	default:
		return false
	}
}
