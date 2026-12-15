package pegx

import (
	"bytes"
	"errors"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/clispec"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/diagx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/graphx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/sortx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/utf8x"
)

// ExprKind enumerates Bryan Ford PEG expression node kinds.
type ExprKind uint8

const (
	ExprLiteral ExprKind = iota
	ExprAny
	ExprCharClass
	ExprRuleRef
	ExprSeq
	ExprChoice
	ExprOpt
	ExprStar
	ExprPlus
	ExprAnd
	ExprNot
)

// RuneRange is an inclusive Unicode scalar value range [Lo, Hi].
type RuneRange struct {
	Lo uint32
	Hi uint32
}

// Expr is an AST node inside a compiled PEG rule body.
type Expr struct {
	Kind     ExprKind
	Literal  string
	Label    string
	Ranges   []RuneRange
	Negated  bool
	RuleName string
	RuleID   int
	Child    *Expr
	Sub      []*Expr
}

// Rule is a single compiled PEG non-terminal rule.
type Rule struct {
	Name     string
	ID       int
	Body     *Expr
	Nullable bool
}

// Grammar is a statically validated PEG grammar (well-formed, zero left recursion).
type Grammar struct {
	Rules         []*Rule
	ByName        *mapx.Map[string, int]
	StartRule     string
	SortedNames   []string
	NullableNames []string
}

// ASTNode is a parsed non-terminal syntax tree node.
type ASTNode struct {
	Rule     string
	Start    int
	End      int
	Text     string
	Children []*ASTNode
}

// ParseError represents a farthest-failure PEG parse diagnostic.
type ParseError struct {
	SourceName string
	Input      []byte
	Offset     int
	Line       int
	Col        int
	Expected   []string
}

func joinStrings(parts []string, sep string) string {
	if len(parts) == 0 {
		return ""
	}
	total := len(sep) * (len(parts) - 1)
	for _, s := range parts {
		total += len(s)
	}
	buf := make([]byte, 0, total)
	for i, s := range parts {
		if i > 0 {
			buf = append(buf, sep...)
		}
		buf = append(buf, s...)
	}
	return string(buf)
}

func (e *ParseError) Error() string {
	msg := "parse error"
	if len(e.Expected) > 0 {
		msg += ": expected " + joinStrings(e.Expected, ", ")
	}
	return msg + " at " + coreio.FormatIntDecimal(int64(e.Line)) + ":" + coreio.FormatIntDecimal(int64(e.Col))
}

// ToJSON converts ParseError to the canonical `--diag-format json` error object.
func (e *ParseError) ToJSON() *jsonx.Value {
	obj := jsonx.ObjectVal()
	obj.ObjSet("error", jsonx.StringVal("parse_error"))
	obj.ObjSet("offset", jsonx.IntVal(int64(e.Offset)))
	obj.ObjSet("line", jsonx.IntVal(int64(e.Line)))
	obj.ObjSet("col", jsonx.IntVal(int64(e.Col)))
	exp := make([]*jsonx.Value, len(e.Expected))
	for i, s := range e.Expected {
		exp[i] = jsonx.StringVal(s)
	}
	obj.ObjSet("expected", jsonx.ArrayVal(exp))
	return obj
}

// RenderDiagText renders ParseError via #19 diagx plain source-span formatting (`--color never`).
func (e *ParseError) RenderDiagText() string {
	srcName := e.SourceName
	if len(srcName) == 0 {
		srcName = "<input>"
	}
	msg := "parse error: expected " + joinStrings(e.Expected, ", ")
	label := "expected " + joinStrings(e.Expected, ", ")
	if len(e.Expected) == 0 {
		msg = "parse error: unexpected input"
		label = "unexpected input"
	}

	sf, err := diagx.NewSourceFile(srcName, e.Input)
	if err != nil {
		return msg + "\n"
	}

	st := e.Offset
	if st < 0 {
		st = 0
	}
	if st > len(e.Input) {
		st = len(e.Input)
	}
	en := st
	if st < len(e.Input) && e.Input[st] != '\n' && e.Input[st] != '\r' {
		_, w, ok := utf8x.DecodeNext(e.Input[st:])
		if ok && w > 0 && st+w <= len(e.Input) {
			en = st + w
		}
	}

	bundle := &diagx.DiagnosticBundle{
		File: srcName,
		Diagnostics: []diagx.Diagnostic{
			{
				Severity: "error",
				Message:  msg,
				Spans: []diagx.Span{
					{
						Start:   st,
						End:     en,
						Label:   label,
						Primary: true,
					},
				},
			},
		},
	}

	var buf bytes.Buffer
	bw := coreio.NewBufWriter(&buf)
	if err := diagx.RenderText(sf, bundle, diagx.TextOptions{Color: false, TabWidth: 4}, bw); err != nil {
		return msg + "\n"
	}
	return buf.String()
}

// CheckJSON builds the canonical JSON metadata object for `peg-parse check`.
func (g *Grammar) CheckJSON() *jsonx.Value {
	obj := jsonx.ObjectVal()
	obj.ObjSet("valid", jsonx.BoolVal(true))
	obj.ObjSet("start", jsonx.StringVal(g.StartRule))

	rulesArr := make([]*jsonx.Value, len(g.SortedNames))
	for i, name := range g.SortedNames {
		rulesArr[i] = jsonx.StringVal(name)
	}
	obj.ObjSet("rules", jsonx.ArrayVal(rulesArr))

	nullArr := make([]*jsonx.Value, len(g.NullableNames))
	for i, name := range g.NullableNames {
		nullArr[i] = jsonx.StringVal(name)
	}
	obj.ObjSet("nullable", jsonx.ArrayVal(nullArr))
	return obj
}

// ToJSON converts an ASTNode tree into a jsonx.Value iteratively (no recursion overflow).
func (n *ASTNode) ToJSON() *jsonx.Value {
	if n == nil {
		return jsonx.Null()
	}
	type frame struct {
		node     *ASTNode
		obj      *jsonx.Value
		children []*jsonx.Value
		idx      int
	}
	makeObj := func(nd *ASTNode) *jsonx.Value {
		o := jsonx.ObjectVal()
		o.ObjSet("rule", jsonx.StringVal(nd.Rule))
		o.ObjSet("start", jsonx.IntVal(int64(nd.Start)))
		o.ObjSet("end", jsonx.IntVal(int64(nd.End)))
		o.ObjSet("text", jsonx.StringVal(nd.Text))
		return o
	}

	rootObj := makeObj(n)
	if len(n.Children) == 0 {
		rootObj.ObjSet("children", jsonx.ArrayVal(nil))
		return rootObj
	}

	stack := []frame{{
		node:     n,
		obj:      rootObj,
		children: make([]*jsonx.Value, len(n.Children)),
		idx:      0,
	}}

	for len(stack) > 0 {
		top := &stack[len(stack)-1]
		if top.idx == len(top.node.Children) {
			top.obj.ObjSet("children", jsonx.ArrayVal(top.children))
			finished := top.obj
			stack = stack[:len(stack)-1]
			if len(stack) == 0 {
				return finished
			}
			parent := &stack[len(stack)-1]
			parent.children[parent.idx-1] = finished
			continue
		}
		ch := top.node.Children[top.idx]
		top.idx++
		chObj := makeObj(ch)
		if len(ch.Children) == 0 {
			chObj.ObjSet("children", jsonx.ArrayVal(nil))
			top.children[top.idx-1] = chObj
		} else {
			stack = append(stack, frame{
				node:     ch,
				obj:      chObj,
				children: make([]*jsonx.Value, len(ch.Children)),
				idx:      0,
			})
		}
	}
	return rootObj
}

// ---------- PEG Grammar Meta-Parser ----------

type grammarParser struct {
	src []byte
	pos int
}

func isIdentStart(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || b == '_'
}

func isIdentCont(b byte) bool {
	return isIdentStart(b) || (b >= '0' && b <= '9')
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

func (p *grammarParser) errAt(pos int, msg string) error {
	return errors.New("pegx: grammar syntax error at byte " + coreio.FormatUintDecimal(uint64(pos)) + ": " + msg)
}

func (p *grammarParser) skipWSAndComments() {
	n := len(p.src)
	for p.pos < n {
		b := p.src[p.pos]
		if b == ' ' || b == '\t' || b == '\r' || b == '\n' {
			p.pos++
			continue
		}
		if b == '#' {
			p.pos++
			for p.pos < n && p.src[p.pos] != '\n' {
				p.pos++
			}
			continue
		}
		break
	}
}

// isRuleStart reports whether p.pos starts with `Ident <ws/comments> '<-'`.
func (p *grammarParser) isRuleStart() bool {
	n := len(p.src)
	i := p.pos
	if i >= n || !isIdentStart(p.src[i]) {
		return false
	}
	i++
	for i < n && isIdentCont(p.src[i]) {
		i++
	}
	for i < n {
		b := p.src[i]
		if b == ' ' || b == '\t' || b == '\r' || b == '\n' {
			i++
			continue
		}
		if b == '#' {
			i++
			for i < n && p.src[i] != '\n' {
				i++
			}
			continue
		}
		break
	}
	return i+1 < n && p.src[i] == '<' && p.src[i+1] == '-'
}

func (p *grammarParser) parseIdent() (string, error) {
	start := p.pos
	if p.pos >= len(p.src) || !isIdentStart(p.src[p.pos]) {
		return "", p.errAt(p.pos, "expected identifier")
	}
	p.pos++
	for p.pos < len(p.src) && isIdentCont(p.src[p.pos]) {
		p.pos++
	}
	return string(p.src[start:p.pos]), nil
}

func (p *grammarParser) parseHex4() (uint32, error) {
	if p.pos+4 > len(p.src) {
		return 0, p.errAt(p.pos, "truncated \\uXXXX escape")
	}
	var v uint32
	for i := 0; i < 4; i++ {
		d, ok := hexDigit(p.src[p.pos+i])
		if !ok {
			return 0, p.errAt(p.pos+i, "invalid hex digit in \\uXXXX escape")
		}
		v = (v << 4) | d
	}
	p.pos += 4
	return v, nil
}

func (p *grammarParser) parseEscape(inClass bool) (uint32, error) {
	escPos := p.pos - 1
	if p.pos >= len(p.src) {
		return 0, p.errAt(escPos, "unterminated escape sequence")
	}
	c := p.src[p.pos]
	p.pos++
	switch c {
	case 'n':
		return '\n', nil
	case 'r':
		return '\r', nil
	case 't':
		return '\t', nil
	case '\\':
		return '\\', nil
	case '\'':
		return '\'', nil
	case '"':
		return '"', nil
	case '[', ']', '-', '^':
		if inClass {
			return uint32(c), nil
		}
		return 0, p.errAt(escPos, "invalid escape sequence '\\"+string(c)+"'")
	case 'u':
		u1, err := p.parseHex4()
		if err != nil {
			return 0, err
		}
		if u1 >= 0xDC00 && u1 <= 0xDFFF {
			return 0, p.errAt(escPos, "lone low UTF-16 surrogate in \\uXXXX escape")
		}
		if u1 >= 0xD800 && u1 <= 0xDBFF {
			if p.pos+2 > len(p.src) || p.src[p.pos] != '\\' || p.src[p.pos+1] != 'u' {
				return 0, p.errAt(escPos, "lone high UTF-16 surrogate in \\uXXXX escape")
			}
			p.pos += 2
			u2, err := p.parseHex4()
			if err != nil {
				return 0, err
			}
			if u2 < 0xDC00 || u2 > 0xDFFF {
				return 0, p.errAt(escPos, "invalid low surrogate in surrogate pair")
			}
			return 0x10000 + ((u1 - 0xD800) << 10) + (u2 - 0xDC00), nil
		}
		return u1, nil
	default:
		return 0, p.errAt(escPos, "invalid escape sequence '\\"+string(c)+"'")
	}
}

func formatLiteralLabel(lit string) string {
	buf := make([]byte, 0, len(lit)+2)
	buf = append(buf, '\'')
	for i := 0; i < len(lit); i++ {
		switch lit[i] {
		case '\n':
			buf = append(buf, '\\', 'n')
		case '\r':
			buf = append(buf, '\\', 'r')
		case '\t':
			buf = append(buf, '\\', 't')
		case '\\':
			buf = append(buf, '\\', '\\')
		case '\'':
			buf = append(buf, '\\', '\'')
		default:
			buf = append(buf, lit[i])
		}
	}
	buf = append(buf, '\'')
	return string(buf)
}

func (p *grammarParser) parseLiteral() (*Expr, error) {
	startPos := p.pos
	quote := p.src[p.pos]
	p.pos++
	var buf []byte
	var enc [4]byte

	for p.pos < len(p.src) {
		b := p.src[p.pos]
		if b == quote {
			p.pos++
			lit := string(buf)
			return &Expr{
				Kind:    ExprLiteral,
				Literal: lit,
				Label:   formatLiteralLabel(lit),
			}, nil
		}
		if b == '\n' || b == '\r' {
			return nil, p.errAt(startPos, "unterminated string literal before newline")
		}
		if b == '\\' {
			p.pos++
			cp, err := p.parseEscape(false)
			if err != nil {
				return nil, err
			}
			w := utf8x.EncodeRune(cp, enc[:])
			buf = append(buf, enc[:w]...)
			continue
		}
		cp, w, ok := utf8x.DecodeNext(p.src[p.pos:])
		if !ok || w == 0 {
			return nil, p.errAt(p.pos, "invalid UTF-8 in string literal")
		}
		_ = cp
		buf = append(buf, p.src[p.pos:p.pos+w]...)
		p.pos += w
	}
	return nil, p.errAt(startPos, "unterminated string literal")
}

func (p *grammarParser) parseClassAtom() (uint32, error) {
	if p.pos >= len(p.src) {
		return 0, p.errAt(p.pos, "unclosed character class")
	}
	if p.src[p.pos] == '\\' {
		p.pos++
		return p.parseEscape(true)
	}
	cp, w, ok := utf8x.DecodeNext(p.src[p.pos:])
	if !ok || w == 0 {
		return 0, p.errAt(p.pos, "invalid UTF-8 in character class")
	}
	p.pos += w
	return cp, nil
}

func (p *grammarParser) parseCharClass() (*Expr, error) {
	startPos := p.pos
	p.pos++ // skip '['
	if p.pos >= len(p.src) {
		return nil, p.errAt(startPos, "unclosed character class")
	}
	negated := false
	if p.src[p.pos] == '^' {
		negated = true
		p.pos++
	}
	if p.pos >= len(p.src) {
		return nil, p.errAt(startPos, "unclosed character class")
	}
	if p.src[p.pos] == ']' {
		return nil, p.errAt(startPos, "empty character class")
	}

	var ranges []RuneRange
	for p.pos < len(p.src) && p.src[p.pos] != ']' {
		c1, err := p.parseClassAtom()
		if err != nil {
			return nil, err
		}
		if p.pos < len(p.src) && p.src[p.pos] == '-' && p.pos+1 < len(p.src) && p.src[p.pos+1] != ']' {
			dashPos := p.pos
			p.pos++ // skip '-'
			c2, err := p.parseClassAtom()
			if err != nil {
				return nil, err
			}
			if c1 > c2 {
				return nil, p.errAt(dashPos, "reversed range in character class")
			}
			ranges = append(ranges, RuneRange{Lo: c1, Hi: c2})
		} else {
			ranges = append(ranges, RuneRange{Lo: c1, Hi: c1})
		}
	}

	if p.pos >= len(p.src) || p.src[p.pos] != ']' {
		return nil, p.errAt(startPos, "unclosed character class")
	}
	p.pos++ // skip ']'
	if len(ranges) == 0 {
		return nil, p.errAt(startPos, "empty character class")
	}

	return &Expr{
		Kind:    ExprCharClass,
		Ranges:  ranges,
		Negated: negated,
		Label:   string(p.src[startPos:p.pos]),
	}, nil
}

func (p *grammarParser) parsePrimary() (*Expr, error) {
	p.skipWSAndComments()
	if p.pos >= len(p.src) {
		return nil, p.errAt(p.pos, "unexpected EOF expecting primary expression")
	}
	b := p.src[p.pos]
	switch {
	case b == '(':
		openPos := p.pos
		p.pos++
		inner, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		p.skipWSAndComments()
		if p.pos >= len(p.src) || p.src[p.pos] != ')' {
			return nil, p.errAt(openPos, "expected matching ')'")
		}
		p.pos++
		return inner, nil

	case b == '\'' || b == '"':
		return p.parseLiteral()

	case b == '[':
		return p.parseCharClass()

	case b == '.':
		p.pos++
		return &Expr{Kind: ExprAny, Label: "<any>"}, nil

	case isIdentStart(b):
		if p.isRuleStart() {
			return nil, p.errAt(p.pos, "unexpected rule definition inside expression")
		}
		name, err := p.parseIdent()
		if err != nil {
			return nil, err
		}
		return &Expr{Kind: ExprRuleRef, RuleName: name, RuleID: -1}, nil

	default:
		return nil, p.errAt(p.pos, "unexpected character '"+string(b)+"'")
	}
}

func (p *grammarParser) parseSuffix() (*Expr, error) {
	prim, err := p.parsePrimary()
	if err != nil {
		return nil, err
	}
	p.skipWSAndComments()
	if p.pos < len(p.src) {
		switch p.src[p.pos] {
		case '*':
			p.pos++
			return &Expr{Kind: ExprStar, Child: prim}, nil
		case '+':
			p.pos++
			return &Expr{Kind: ExprPlus, Child: prim}, nil
		case '?':
			p.pos++
			return &Expr{Kind: ExprOpt, Child: prim}, nil
		}
	}
	return prim, nil
}

func (p *grammarParser) parsePrefix() (*Expr, error) {
	p.skipWSAndComments()
	if p.pos >= len(p.src) {
		return nil, p.errAt(p.pos, "unexpected EOF expecting expression")
	}
	if p.src[p.pos] == '&' {
		p.pos++
		sub, err := p.parseSuffix()
		if err != nil {
			return nil, err
		}
		return &Expr{Kind: ExprAnd, Child: sub}, nil
	}
	if p.src[p.pos] == '!' {
		p.pos++
		sub, err := p.parseSuffix()
		if err != nil {
			return nil, err
		}
		return &Expr{Kind: ExprNot, Child: sub}, nil
	}
	return p.parseSuffix()
}

func (p *grammarParser) canStartPrefix() bool {
	p.skipWSAndComments()
	if p.pos >= len(p.src) {
		return false
	}
	b := p.src[p.pos]
	switch b {
	case '&', '!', '(', '\'', '"', '[', '.':
		return true
	default:
		if isIdentStart(b) {
			return !p.isRuleStart()
		}
		return false
	}
}

func (p *grammarParser) parseSeq() (*Expr, error) {
	var items []*Expr
	for p.canStartPrefix() {
		item, err := p.parsePrefix()
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	if len(items) == 0 {
		return nil, p.errAt(p.pos, "expected expression in sequence")
	}
	if len(items) == 1 {
		return items[0], nil
	}
	return &Expr{Kind: ExprSeq, Sub: items}, nil
}

func (p *grammarParser) parseExpr() (*Expr, error) {
	first, err := p.parseSeq()
	if err != nil {
		return nil, err
	}
	alts := []*Expr{first}
	for {
		p.skipWSAndComments()
		if p.pos < len(p.src) && p.src[p.pos] == '/' {
			p.pos++
			next, err := p.parseSeq()
			if err != nil {
				return nil, err
			}
			alts = append(alts, next)
		} else {
			break
		}
	}
	if len(alts) == 1 {
		return alts[0], nil
	}
	return &Expr{Kind: ExprChoice, Sub: alts}, nil
}

func (p *grammarParser) parseGrammar() ([]*Rule, error) {
	var rules []*Rule
	for {
		p.skipWSAndComments()
		if p.pos >= len(p.src) {
			break
		}
		name, err := p.parseIdent()
		if err != nil {
			return nil, err
		}
		p.skipWSAndComments()
		if p.pos+1 >= len(p.src) || p.src[p.pos] != '<' || p.src[p.pos+1] != '-' {
			return nil, p.errAt(p.pos, "expected '<-' after rule name '"+name+"'")
		}
		p.pos += 2
		body, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		p.skipWSAndComments()
		if p.pos < len(p.src) && p.src[p.pos] == ';' {
			p.pos++
		}
		rules = append(rules, &Rule{
			Name: name,
			ID:   len(rules),
			Body: body,
		})
	}
	if len(rules) == 0 {
		return nil, errors.New("pegx: empty grammar (at least one rule is required)")
	}
	return rules, nil
}

// ---------- Static Validation: Rule Resolution, Nullability, Left-Recursion ----------

func resolveRuleRefs(e *Expr, byName *mapx.Map[string, int]) error {
	switch e.Kind {
	case ExprRuleRef:
		id, ok := byName.Get(e.RuleName)
		if !ok {
			return errors.New("pegx: reference to undefined rule '" + e.RuleName + "'")
		}
		e.RuleID = id
		return nil
	case ExprSeq, ExprChoice:
		for _, sub := range e.Sub {
			if err := resolveRuleRefs(sub, byName); err != nil {
				return err
			}
		}
		return nil
	case ExprOpt, ExprStar, ExprPlus, ExprAnd, ExprNot:
		return resolveRuleRefs(e.Child, byName)
	default:
		return nil
	}
}

// exprNullable evaluates Bryan Ford's zero-width / nullable predicate under current fixpoint state.
func exprNullable(e *Expr, nullable []bool) bool {
	switch e.Kind {
	case ExprLiteral:
		return len(e.Literal) == 0
	case ExprAny, ExprCharClass:
		return false
	case ExprRuleRef:
		return nullable[e.RuleID]
	case ExprSeq:
		for _, sub := range e.Sub {
			if !exprNullable(sub, nullable) {
				return false
			}
		}
		return true
	case ExprChoice:
		for _, sub := range e.Sub {
			if exprNullable(sub, nullable) {
				return true
			}
		}
		return false
	case ExprOpt, ExprStar, ExprAnd, ExprNot:
		return true
	case ExprPlus:
		return exprNullable(e.Child, nullable)
	default:
		return false
	}
}

// collectLeftCorner collects all RuleIDs reachable at byte offset 0 of e.
func collectLeftCorner(e *Expr, nullable []bool, seen []bool, out *[]int) {
	switch e.Kind {
	case ExprRuleRef:
		if !seen[e.RuleID] {
			seen[e.RuleID] = true
			*out = append(*out, e.RuleID)
		}
	case ExprChoice:
		for _, sub := range e.Sub {
			collectLeftCorner(sub, nullable, seen, out)
		}
	case ExprSeq:
		for _, sub := range e.Sub {
			collectLeftCorner(sub, nullable, seen, out)
			if !exprNullable(sub, nullable) {
				break
			}
		}
	case ExprOpt, ExprStar, ExprPlus, ExprAnd, ExprNot:
		collectLeftCorner(e.Child, nullable, seen, out)
	}
}

// CompileGrammar compiles and statically validates a PEG grammar from a UTF-8 string.
// Enforces non-empty grammar, unique rule names, defined references, valid char classes/escapes,
// least-fixpoint nullability, and static direct/indirect left-recursion rejection via #38 graphx.TarjanSCC.
func CompileGrammar(src string) (*Grammar, error) {
	return CompileGrammarBytes([]byte(src))
}

// CompileGrammarBytes compiles and statically validates a PEG grammar from raw UTF-8 bytes.
func CompileGrammarBytes(src []byte) (*Grammar, error) {
	if !utf8x.Validate(src) {
		return nil, errors.New("pegx: grammar source is not valid UTF-8")
	}

	gp := &grammarParser{src: src, pos: 0}
	rules, err := gp.parseGrammar()
	if err != nil {
		return nil, err
	}

	byName := mapx.NewStringMapCap[int](len(rules))
	names := make([]string, len(rules))
	for i, r := range rules {
		if byName.Has(r.Name) {
			return nil, errors.New("pegx: duplicate rule definition '" + r.Name + "'")
		}
		byName.Put(r.Name, i)
		names[i] = r.Name
	}

	for _, r := range rules {
		if err := resolveRuleRefs(r.Body, byName); err != nil {
			return nil, err
		}
	}

	// 1. Least-fixpoint nullability computation.
	nullable := make([]bool, len(rules))
	for {
		changed := false
		for i, r := range rules {
			if !nullable[i] && exprNullable(r.Body, nullable) {
				nullable[i] = true
				changed = true
			}
		}
		if !changed {
			break
		}
	}
	for i, r := range rules {
		r.Nullable = nullable[i]
	}

	// 2. Left-corner dependency graph + #38 graphx.TarjanSCC left-recursion rejection.
	depGraph, err := graphx.NewGraph(names)
	if err != nil {
		return nil, err
	}
	seen := make([]bool, len(rules))
	var targets []int
	for _, r := range rules {
		targets = targets[:0]
		collectLeftCorner(r.Body, nullable, seen, &targets)
		for _, q := range targets {
			seen[q] = false
			if err := depGraph.AddEdge(r.Name, rules[q].Name); err != nil {
				return nil, err
			}
		}
	}

	sccs := graphx.TarjanSCC(depGraph)
	for _, comp := range sccs {
		if len(comp) > 1 || (len(comp) == 1 && depGraph.HasSelfLoop(comp[0])) {
			cyc := graphx.FindShortestCycle(depGraph)
			if cyc.HasCycle && len(cyc.Cycle) > 0 {
				return nil, errors.New("pegx: left recursion detected: " + joinStrings(cyc.Cycle, " -> "))
			}
			return nil, errors.New("pegx: left recursion detected: " + joinStrings(comp, " -> "))
		}
	}

	sortedNames := make([]string, len(rules))
	copy(sortedNames, names)
	sortx.SortStable(sortedNames, coreio.CompareStrings)

	var nullableNames []string
	for _, name := range sortedNames {
		id, _ := byName.Get(name)
		if nullable[id] {
			nullableNames = append(nullableNames, name)
		}
	}

	return &Grammar{
		Rules:         rules,
		ByName:        byName,
		StartRule:     rules[0].Name,
		SortedNames:   sortedNames,
		NullableNames: nullableNames,
	}, nil
}

// ---------- Packrat Memoized Parser Engine ----------

type memoEntry struct {
	ok             bool
	fromSuppressed bool
	endPos         int
	node           *ASTNode
}

func hashUint64(x uint64) uint64 {
	x ^= x >> 30
	x *= 0xbf58476d1ce4e5b9
	x ^= x >> 27
	x *= 0x94d049bb133111eb
	x ^= x >> 31
	return x
}

func equalUint64(a, b uint64) bool {
	return a == b
}

func makeMemoKey(ruleID, pos int) uint64 {
	return (uint64(uint32(ruleID)) << 32) | uint64(uint32(pos))
}

type packratState struct {
	g             *Grammar
	inputBytes    []byte
	inputStr      string
	memo          *mapx.Map[uint64, memoEntry]
	maxFailPos    int
	expectedList  []string
	expectedSet   *mapx.Map[string, bool]
	suppressDepth int
}

func (s *packratState) recordFailure(pos int, label string) {
	if s.suppressDepth > 0 {
		return
	}
	if pos > s.maxFailPos {
		s.maxFailPos = pos
		s.expectedList = append(s.expectedList[:0], label)
		s.expectedSet = mapx.NewStringMap[bool]()
		s.expectedSet.Put(label, true)
	} else if pos == s.maxFailPos {
		if !s.expectedSet.Has(label) {
			s.expectedSet.Put(label, true)
			s.expectedList = append(s.expectedList, label)
		}
	}
}

func (s *packratState) evalRule(ruleID, pos int) (bool, int, *ASTNode) {
	key := makeMemoKey(ruleID, pos)
	if entry, found := s.memo.Get(key); found {
		// If previously memoized under `!e` suppression and now evaluated unsuppressed,
		// re-evaluate at most once so genuine expected tokens at this position are recorded.
		if s.suppressDepth > 0 || !entry.fromSuppressed {
			return entry.ok, entry.endPos, entry.node
		}
	}

	rule := s.g.Rules[ruleID]
	var children []*ASTNode
	ok, endPos := s.evalExpr(rule.Body, pos, &children)
	suppressed := s.suppressDepth > 0
	if ok {
		node := &ASTNode{
			Rule:     rule.Name,
			Start:    pos,
			End:      endPos,
			Text:     s.inputStr[pos:endPos],
			Children: children,
		}
		s.memo.Put(key, memoEntry{
			ok:             true,
			fromSuppressed: suppressed,
			endPos:         endPos,
			node:           node,
		})
		return true, endPos, node
	}

	s.memo.Put(key, memoEntry{
		ok:             false,
		fromSuppressed: suppressed,
		endPos:         pos,
		node:           nil,
	})
	return false, pos, nil
}

func matchCharClass(e *Expr, cp uint32) bool {
	inRange := false
	for _, rr := range e.Ranges {
		if cp >= rr.Lo && cp <= rr.Hi {
			inRange = true
			break
		}
	}
	if e.Negated {
		return !inRange
	}
	return inRange
}

func truncateChildren(out *[]*ASTNode, saved int) {
	s := *out
	for i := saved; i < len(s); i++ {
		s[i] = nil
	}
	*out = s[:saved]
}

func (s *packratState) evalExpr(e *Expr, pos int, out *[]*ASTNode) (bool, int) {
	switch e.Kind {
	case ExprLiteral:
		lit := e.Literal
		n := len(lit)
		if pos+n <= len(s.inputStr) && s.inputStr[pos:pos+n] == lit {
			return true, pos + n
		}
		s.recordFailure(pos, e.Label)
		return false, pos

	case ExprAny:
		if pos < len(s.inputBytes) {
			_, w, ok := utf8x.DecodeNext(s.inputBytes[pos:])
			if ok && w > 0 {
				return true, pos + w
			}
		}
		s.recordFailure(pos, e.Label)
		return false, pos

	case ExprCharClass:
		if pos < len(s.inputBytes) {
			cp, w, ok := utf8x.DecodeNext(s.inputBytes[pos:])
			if ok && w > 0 && matchCharClass(e, cp) {
				return true, pos + w
			}
		}
		s.recordFailure(pos, e.Label)
		return false, pos

	case ExprRuleRef:
		ok, endPos, node := s.evalRule(e.RuleID, pos)
		if ok {
			*out = append(*out, node)
			return true, endPos
		}
		return false, pos

	case ExprSeq:
		saved := len(*out)
		cur := pos
		for _, sub := range e.Sub {
			ok, nxt := s.evalExpr(sub, cur, out)
			if !ok {
				truncateChildren(out, saved)
				return false, pos
			}
			cur = nxt
		}
		return true, cur

	case ExprChoice:
		for _, sub := range e.Sub {
			saved := len(*out)
			ok, nxt := s.evalExpr(sub, pos, out)
			if ok {
				return true, nxt
			}
			truncateChildren(out, saved)
		}
		return false, pos

	case ExprOpt:
		saved := len(*out)
		ok, nxt := s.evalExpr(e.Child, pos, out)
		if ok {
			return true, nxt
		}
		truncateChildren(out, saved)
		return true, pos

	case ExprStar:
		cur := pos
		for {
			saved := len(*out)
			ok, nxt := s.evalExpr(e.Child, cur, out)
			if !ok {
				truncateChildren(out, saved)
				break
			}
			if nxt == cur {
				// Zero-width repetition guard.
				break
			}
			cur = nxt
		}
		return true, cur

	case ExprPlus:
		saved := len(*out)
		ok, cur := s.evalExpr(e.Child, pos, out)
		if !ok {
			truncateChildren(out, saved)
			return false, pos
		}
		if cur == pos {
			// Zero-width repetition guard on first match.
			return true, cur
		}
		for {
			iterSaved := len(*out)
			ok, nxt := s.evalExpr(e.Child, cur, out)
			if !ok {
				truncateChildren(out, iterSaved)
				break
			}
			if nxt == cur {
				break
			}
			cur = nxt
		}
		return true, cur

	case ExprAnd:
		saved := len(*out)
		ok, _ := s.evalExpr(e.Child, pos, out)
		truncateChildren(out, saved)
		return ok, pos

	case ExprNot:
		saved := len(*out)
		s.suppressDepth++
		ok, _ := s.evalExpr(e.Child, pos, out)
		s.suppressDepth--
		truncateChildren(out, saved)
		if ok {
			return false, pos
		}
		return true, pos

	default:
		return false, pos
	}
}

// Parse runs the Packrat memoized PEG parser on UTF-8 input starting at startRule
// (or g.StartRule if startRule == ""). On parse failure it returns *ParseError.
func Parse(g *Grammar, startRule string, input []byte, prefixMode bool) (*ASTNode, error) {
	return ParseWithSource(g, startRule, "<input>", input, prefixMode)
}

// ParseWithSource runs the Packrat PEG parser, tagging any *ParseError with sourceName for #19 diagx.
func ParseWithSource(g *Grammar, startRule string, sourceName string, input []byte, prefixMode bool) (*ASTNode, error) {
	if g == nil || len(g.Rules) == 0 {
		return nil, errors.New("pegx: empty or nil grammar")
	}
	if !utf8x.Validate(input) {
		return nil, errors.New("pegx: input is not valid UTF-8")
	}

	target := startRule
	if len(target) == 0 {
		target = g.StartRule
	}
	ruleID, ok := g.ByName.Get(target)
	if !ok {
		return nil, errors.New("pegx: unknown start rule '" + target + "'")
	}

	hint := len(input) + 16
	if hint > 65536 {
		hint = 65536
	}
	st := &packratState{
		g:           g,
		inputBytes:  input,
		inputStr:    string(input),
		memo:        mapx.NewCap[uint64, memoEntry](hint, hashUint64, equalUint64),
		maxFailPos:  -1,
		expectedSet: mapx.NewStringMap[bool](),
	}

	matched, endPos, node := st.evalRule(ruleID, 0)
	if matched && (prefixMode || endPos == len(input)) {
		return node, nil
	}

	if matched && !prefixMode && endPos < len(input) {
		st.recordFailure(endPos, "EOF")
	}

	failPos := st.maxFailPos
	if failPos < 0 {
		failPos = 0
	}
	expected := make([]string, len(st.expectedList))
	copy(expected, st.expectedList)
	sortx.SortStable(expected, coreio.CompareStrings)

	line, col := 1, 1
	if sf, err := diagx.NewSourceFile(sourceName, input); err == nil {
		coord := sf.ProjectOffset(failPos, 4)
		line = coord.Line
		col = coord.CharCol
	}

	return nil, &ParseError{
		SourceName: sourceName,
		Input:      input,
		Offset:     failPos,
		Line:       line,
		Col:        col,
		Expected:   expected,
	}
}

// CLISpec returns the declarative #12 clispec schema for the `peg-parse` CLI.
func CLISpec() *clispec.CommandSpec {
	return &clispec.CommandSpec{
		Name:        "peg-parse",
		Description: "PEG grammar compiler, static left-recursion validator, and Packrat parser",
		Subcommands: []*clispec.CommandSpec{
			{
				Name:        "check",
				Description: "Parse and statically validate a PEG grammar file",
				Flags: []clispec.FlagSpec{
					{Name: "grammar", Type: "string", Required: true, Description: "Path to PEG grammar file"},
				},
			},
			{
				Name:        "parse",
				Description: "Parse UTF-8 input using a validated PEG grammar",
				Flags: []clispec.FlagSpec{
					{Name: "grammar", Type: "string", Required: true, Description: "Path to PEG grammar file"},
					{Name: "start", Type: "string", Required: false, Description: "Start rule name (defaults to first rule)"},
					{Name: "prefix", Type: "bool", HasDefault: true, Default: jsonx.BoolVal(false), Description: "Accept prefix match starting at offset 0"},
					{Name: "diag-format", Type: "enum", Enum: []string{"text", "json"}, HasDefault: true, Default: jsonx.StringVal("text"), Description: "Parse error diagnostic format (text|json)"},
				},
				Positionals: []clispec.PositionalSpec{
					{Name: "input", Type: "string", Required: false, Description: "Input UTF-8 file (or - for stdin)"},
				},
			},
		},
	}
}
