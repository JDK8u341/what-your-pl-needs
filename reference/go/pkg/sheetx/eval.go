package sheetx

import (
	"math"
	"strconv"
	"strings"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jpathx"
)

func init() {
	// Keep explicit DAG reference to #34 jpathx (Pratt parser pattern).
	_, _ = jpathx.Compile("$")
}

type tokKind uint8

const (
	tokEOF tokKind = iota
	tokNumber
	tokString
	tokIdent
	tokCell
	tokColon
	tokComma
	tokLParen
	tokRParen
	tokPlus
	tokMinus
	tokMul
	tokDiv
	tokPow
	tokAmp
	tokEq
	tokNeq
	tokLt
	tokLe
	tokGt
	tokGe
	tokErr
)

type token struct {
	kind tokKind
	text string
	num  float64
}

func tokenizeFormula(src string) []token {
	var toks []token
	i := 0
	n := len(src)
	for i < n {
		c := src[i]
		if c == ' ' || c == '\t' || c == '\r' || c == '\n' {
			i++
			continue
		}
		switch c {
		case ':':
			toks = append(toks, token{kind: tokColon, text: ":"})
			i++
		case ',':
			toks = append(toks, token{kind: tokComma, text: ","})
			i++
		case '(':
			toks = append(toks, token{kind: tokLParen, text: "("})
			i++
		case ')':
			toks = append(toks, token{kind: tokRParen, text: ")"})
			i++
		case '+':
			toks = append(toks, token{kind: tokPlus, text: "+"})
			i++
		case '-':
			toks = append(toks, token{kind: tokMinus, text: "-"})
			i++
		case '*':
			toks = append(toks, token{kind: tokMul, text: "*"})
			i++
		case '/':
			toks = append(toks, token{kind: tokDiv, text: "/"})
			i++
		case '^':
			toks = append(toks, token{kind: tokPow, text: "^"})
			i++
		case '&':
			toks = append(toks, token{kind: tokAmp, text: "&"})
			i++
		case '=':
			toks = append(toks, token{kind: tokEq, text: "="})
			i++
		case '<':
			if i+1 < n && src[i+1] == '>' {
				toks = append(toks, token{kind: tokNeq, text: "<>"})
				i += 2
			} else if i+1 < n && src[i+1] == '=' {
				toks = append(toks, token{kind: tokLe, text: "<="})
				i += 2
			} else {
				toks = append(toks, token{kind: tokLt, text: "<"})
				i++
			}
		case '>':
			if i+1 < n && src[i+1] == '=' {
				toks = append(toks, token{kind: tokGe, text: ">="})
				i += 2
			} else {
				toks = append(toks, token{kind: tokGt, text: ">"})
				i++
			}
		case '"':
			i++
			var sb strings.Builder
			closed := false
			for i < n {
				if src[i] == '"' {
					if i+1 < n && src[i+1] == '"' {
						sb.WriteByte('"')
						i += 2
						continue
					}
					closed = true
					i++
					break
				}
				sb.WriteByte(src[i])
				i++
			}
			if !closed {
				toks = append(toks, token{kind: tokErr, text: "#VALUE!"})
			} else {
				toks = append(toks, token{kind: tokString, text: sb.String()})
			}
		case '#':
			start := i
			i++
			for i < n && (isAlphaNum(src[i]) || src[i] == '/' || src[i] == '!' || src[i] == '?') {
				i++
			}
			toks = append(toks, token{kind: tokErr, text: strings.ToUpper(src[start:i])})
		default:
			if (c >= '0' && c <= '9') || c == '.' {
				start := i
				for i < n && ((src[i] >= '0' && src[i] <= '9') || src[i] == '.') {
					i++
				}
				if i < n && (src[i] == 'e' || src[i] == 'E') {
					ep := i + 1
					if ep < n && (src[ep] == '+' || src[ep] == '-') {
						ep++
					}
					if ep < n && src[ep] >= '0' && src[ep] <= '9' {
						i = ep
						for i < n && src[i] >= '0' && src[i] <= '9' {
							i++
						}
					}
				}
				f, err := strconv.ParseFloat(src[start:i], 64)
				if err != nil {
					toks = append(toks, token{kind: tokErr, text: "#VALUE!"})
				} else {
					toks = append(toks, token{kind: tokNumber, num: f, text: src[start:i]})
				}
			} else if isIdentStart(c) || c == '$' {
				start := i
				for i < n && (isAlphaNum(src[i]) || src[i] == '$' || src[i] == '_') {
					i++
				}
				word := src[start:i]
				// Look ahead: if followed by '(', it's a function name even if shaped like A1().
				nextNS := i
				for nextNS < n && (src[nextNS] == ' ' || src[nextNS] == '\t') {
					nextNS++
				}
				if nextNS < n && src[nextNS] == '(' {
					toks = append(toks, token{kind: tokIdent, text: strings.ToUpper(word)})
				} else if strings.EqualFold(word, "TRUE") || strings.EqualFold(word, "FALSE") {
					toks = append(toks, token{kind: tokIdent, text: strings.ToUpper(word)})
				} else if _, ok := ParseCellRef(word); ok {
					toks = append(toks, token{kind: tokCell, text: word})
				} else if looksLikeCellRefOOB(word) {
					toks = append(toks, token{kind: tokErr, text: "#REF!"})
				} else {
					toks = append(toks, token{kind: tokIdent, text: strings.ToUpper(word)})
				}
			} else {
				toks = append(toks, token{kind: tokErr, text: "#VALUE!"})
				i++
			}
		}
	}
	toks = append(toks, token{kind: tokEOF})
	return toks
}

func isAlphaNum(c byte) bool {
	return (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
}

func isIdentStart(c byte) bool {
	return (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')
}

func looksLikeCellRefOOB(s string) bool {
	t := strings.ReplaceAll(s, "$", "")
	i := 0
	for i < len(t) && ((t[i] >= 'A' && t[i] <= 'Z') || (t[i] >= 'a' && t[i] <= 'z')) {
		i++
	}
	if i == 0 || i == len(t) {
		return false
	}
	for j := i; j < len(t); j++ {
		if t[j] < '0' || t[j] > '9' {
			return false
		}
	}
	return true
}

type exprKind uint8

const (
	exprLit exprKind = iota
	exprCell
	exprRange
	exprUnary
	exprBinary
	exprCall
)

type exprNode struct {
	kind  exprKind
	val   CellValue
	cell  CellID
	rng   RangeRef
	op    tokKind
	left  *exprNode
	right *exprNode
	name  string
	args  []*exprNode
}

type formulaParser struct {
	toks []token
	pos  int
}

func (p *formulaParser) peek() token {
	if p.pos >= len(p.toks) {
		return token{kind: tokEOF}
	}
	return p.toks[p.pos]
}

func (p *formulaParser) next() token {
	t := p.peek()
	if p.pos < len(p.toks) {
		p.pos++
	}
	return t
}

func parseFormulaAST(formula string) *exprNode {
	src := strings.TrimSpace(formula)
	if strings.HasPrefix(src, "=") {
		src = src[1:]
	}
	p := &formulaParser{toks: tokenizeFormula(src)}
	node := p.parseExpr(1)
	if p.peek().kind != tokEOF {
		return &exprNode{kind: exprLit, val: ErrorVal("#VALUE!")}
	}
	return node
}

func infixBP(k tokKind) (int, int, bool) {
	switch k {
	case tokEq, tokNeq, tokLt, tokLe, tokGt, tokGe:
		return 10, 11, true
	case tokAmp:
		return 20, 21, true
	case tokPlus, tokMinus:
		return 30, 31, true
	case tokMul, tokDiv:
		return 40, 41, true
	case tokPow:
		return 51, 50, true // right-associative
	default:
		return 0, 0, false
	}
}

func (p *formulaParser) parseExpr(minBP int) *exprNode {
	lhs := p.parsePrefix()
	for {
		op := p.peek()
		lbp, rbp, ok := infixBP(op.kind)
		if !ok || lbp < minBP {
			break
		}
		p.next()
		rhs := p.parseExpr(rbp)
		lhs = &exprNode{kind: exprBinary, op: op.kind, left: lhs, right: rhs}
	}
	return lhs
}

func (p *formulaParser) parsePrefix() *exprNode {
	t := p.next()
	switch t.kind {
	case tokNumber:
		return &exprNode{kind: exprLit, val: NumberVal(t.num)}
	case tokString:
		return &exprNode{kind: exprLit, val: StringVal(t.text)}
	case tokErr:
		return &exprNode{kind: exprLit, val: ErrorVal(t.text)}
	case tokPlus, tokMinus:
		rhs := p.parseExpr(60)
		return &exprNode{kind: exprUnary, op: t.kind, left: rhs}
	case tokLParen:
		inner := p.parseExpr(1)
		if p.peek().kind != tokRParen {
			return &exprNode{kind: exprLit, val: ErrorVal("#VALUE!")}
		}
		p.next()
		return inner
	case tokCell:
		cid, ok := ParseCellRef(t.text)
		if !ok {
			return &exprNode{kind: exprLit, val: ErrorVal("#REF!")}
		}
		if p.peek().kind == tokColon {
			p.next()
			t2 := p.next()
			if t2.kind != tokCell {
				return &exprNode{kind: exprLit, val: ErrorVal("#REF!")}
			}
			cid2, ok2 := ParseCellRef(t2.text)
			if !ok2 {
				return &exprNode{kind: exprLit, val: ErrorVal("#REF!")}
			}
			if cid.Col > cid2.Col {
				cid.Col, cid2.Col = cid2.Col, cid.Col
			}
			if cid.Row > cid2.Row {
				cid.Row, cid2.Row = cid2.Row, cid.Row
			}
			return &exprNode{kind: exprRange, rng: RangeRef{Start: cid, End: cid2}}
		}
		return &exprNode{kind: exprCell, cell: cid}
	case tokIdent:
		if t.text == "TRUE" {
			return &exprNode{kind: exprLit, val: BoolVal(true)}
		}
		if t.text == "FALSE" {
			return &exprNode{kind: exprLit, val: BoolVal(false)}
		}
		if p.peek().kind != tokLParen {
			return &exprNode{kind: exprLit, val: ErrorVal("#NAME?")}
		}
		p.next() // '('
		var args []*exprNode
		if p.peek().kind != tokRParen {
			for {
				arg := p.parseExpr(1)
				args = append(args, arg)
				if p.peek().kind == tokComma {
					p.next()
					continue
				}
				break
			}
		}
		if p.peek().kind != tokRParen {
			return &exprNode{kind: exprLit, val: ErrorVal("#VALUE!")}
		}
		p.next()
		return &exprNode{kind: exprCall, name: t.text, args: args}
	default:
		return &exprNode{kind: exprLit, val: ErrorVal("#VALUE!")}
	}
}

func coerceNumber(v CellValue) (float64, bool) {
	switch v.Kind {
	case ValEmpty:
		return 0, true
	case ValNumber:
		return v.Num, true
	case ValBool:
		if v.Bool {
			return 1, true
		}
		return 0, true
	case ValString:
		if v.Str == "" {
			return 0, true
		}
		f, err := strconv.ParseFloat(strings.TrimSpace(v.Str), 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return 0, false
		}
		return f, true
	default:
		return 0, false
	}
}

func coerceBool(v CellValue) (bool, bool) {
	switch v.Kind {
	case ValEmpty:
		return false, true
	case ValBool:
		return v.Bool, true
	case ValNumber:
		return v.Num != 0, true
	case ValString:
		if strings.EqualFold(v.Str, "TRUE") {
			return true, true
		}
		if strings.EqualFold(v.Str, "FALSE") {
			return false, true
		}
		return false, false
	default:
		return false, false
	}
}

func coerceString(v CellValue) string {
	switch v.Kind {
	case ValEmpty:
		return ""
	case ValString:
		return v.Str
	case ValBool:
		if v.Bool {
			return "TRUE"
		}
		return "FALSE"
	case ValNumber:
		return strconv.FormatFloat(v.Num, 'g', -1, 64)
	case ValError:
		return v.Err
	default:
		return ""
	}
}

func compareValues(a, b CellValue) (int, bool) {
	if a.Kind == ValEmpty && b.Kind == ValEmpty {
		return 0, true
	}
	if a.Kind == ValEmpty {
		if b.Kind == ValNumber {
			return compareFloat(0, b.Num), true
		}
		if b.Kind == ValString {
			return strings.Compare("", b.Str), true
		}
		if b.Kind == ValBool {
			if b.Bool {
				return -1, true
			}
			return 0, true
		}
	}
	if b.Kind == ValEmpty {
		if a.Kind == ValNumber {
			return compareFloat(a.Num, 0), true
		}
		if a.Kind == ValString {
			return strings.Compare(a.Str, ""), true
		}
		if a.Kind == ValBool {
			if a.Bool {
				return 1, true
			}
			return 0, true
		}
	}
	if a.Kind == ValNumber && b.Kind == ValNumber {
		return compareFloat(a.Num, b.Num), true
	}
	if a.Kind == ValString && b.Kind == ValString {
		return strings.Compare(a.Str, b.Str), true
	}
	if a.Kind == ValBool && b.Kind == ValBool {
		if a.Bool == b.Bool {
			return 0, true
		}
		if !a.Bool && b.Bool {
			return -1, true
		}
		return 1, true
	}
	// Cross-type order: Number < String < Bool
	rank := func(k ValueKind) int {
		switch k {
		case ValNumber:
			return 1
		case ValString:
			return 2
		case ValBool:
			return 3
		default:
			return 0
		}
	}
	ra, rb := rank(a.Kind), rank(b.Kind)
	if ra < rb {
		return -1, true
	}
	if ra > rb {
		return 1, true
	}
	return 0, false
}

func compareFloat(a, b float64) int {
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}
