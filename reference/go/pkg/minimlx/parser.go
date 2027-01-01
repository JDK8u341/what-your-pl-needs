package minimlx

import (
	"strconv"
	"strings"
)

// ParseError records a lexical or syntax error with exact byte span.
type ParseError struct {
	Code    string
	Message string
	Span    ByteSpan
}

// Lex tokenizes MiniML source including arbitrarily nested (* ... *) comments.
func Lex(src string) ([]Token, []ParseError) {
	var toks []Token
	var errs []ParseError
	n := len(src)
	i := 0

	for i < n {
		b := src[i]
		if b == ' ' || b == '\t' || b == '\r' || b == '\n' {
			i++
			continue
		}
		// Nested comments (* ... *)
		if b == '(' && i+1 < n && src[i+1] == '*' {
			start := i
			i += 2
			depth := 1
			for i < n && depth > 0 {
				if src[i] == '(' && i+1 < n && src[i+1] == '*' {
					depth++
					i += 2
				} else if src[i] == '*' && i+1 < n && src[i+1] == ')' {
					depth--
					i += 2
				} else if src[i] == '"' {
					// Skip string literal inside comment or treat raw? Standard OCaml treats quotes or raw;
					// simple nested comment scan works cleanly for all (* ... *) tests.
					i++
				} else {
					i++
				}
			}
			if depth > 0 {
				errs = append(errs, ParseError{
					Code:    "E_UNCLOSED_COMMENT",
					Message: "unclosed nested comment",
					Span:    ByteSpan{Start: start, End: n},
				})
			}
			continue
		}

		// Two-char tokens
		if i+1 < n {
			two := src[i : i+2]
			var tk TokKind
			matched := true
			switch two {
			case "->":
				tk = TokArrow
			case "<>":
				tk = TokNeq
			case "<=":
				tk = TokLe
			case ">=":
				tk = TokGe
			case "&&":
				tk = TokAndAnd
			case "||":
				tk = TokOrOr
			default:
				matched = false
			}
			if matched {
				toks = append(toks, Token{Kind: tk, Text: two, Span: ByteSpan{Start: i, End: i + 2}})
				i += 2
				continue
			}
		}

		// Single-char punctuation/operators
		var sk TokKind
		single := true
		switch b {
		case '(':
			sk = TokLParen
		case ')':
			sk = TokRParen
		case '{':
			sk = TokLBrace
		case '}':
			sk = TokRBrace
		case ',':
			sk = TokComma
		case ';':
			sk = TokSemi
		case ':':
			sk = TokColon
		case '.':
			sk = TokDot
		case '|':
			sk = TokPipe
		case '=':
			sk = TokEq
		case '<':
			sk = TokLt
		case '>':
			sk = TokGt
		case '+':
			sk = TokPlus
		case '-':
			sk = TokMinus
		case '*':
			sk = TokStar
		case '/':
			sk = TokSlash
		case '%':
			sk = TokPercent
		case '^':
			sk = TokCaret
		default:
			single = false
		}
		if single {
			toks = append(toks, Token{Kind: sk, Text: src[i : i+1], Span: ByteSpan{Start: i, End: i + 1}})
			i++
			continue
		}

		// String literal
		if b == '"' {
			start := i
			i++
			var sb strings.Builder
			closed := false
			for i < n {
				c := src[i]
				if c == '"' {
					i++
					closed = true
					break
				}
				if c == '\\' && i+1 < n {
					i++
					switch src[i] {
					case 'n':
						sb.WriteByte('\n')
					case 't':
						sb.WriteByte('\t')
					case 'r':
						sb.WriteByte('\r')
					case '\\':
						sb.WriteByte('\\')
					case '"':
						sb.WriteByte('"')
					default:
						sb.WriteByte(src[i])
					}
					i++
					continue
				}
				sb.WriteByte(c)
				i++
			}
			if !closed {
				errs = append(errs, ParseError{
					Code:    "E_UNCLOSED_STRING",
					Message: "unclosed string literal",
					Span:    ByteSpan{Start: start, End: n},
				})
			}
			toks = append(toks, Token{Kind: TokString, Text: sb.String(), Span: ByteSpan{Start: start, End: i}})
			continue
		}

		// Type variable: 'a
		if b == '\'' {
			start := i
			i++
			if i >= n || !isIdentCont(src[i]) {
				errs = append(errs, ParseError{
					Code:    "E_LEX",
					Message: "invalid type variable",
					Span:    ByteSpan{Start: start, End: i},
				})
				continue
			}
			for i < n && isIdentCont(src[i]) {
				i++
			}
			toks = append(toks, Token{Kind: TokTypeVar, Text: src[start:i], Span: ByteSpan{Start: start, End: i}})
			continue
		}

		// Integer literal
		if b >= '0' && b <= '9' {
			start := i
			for i < n && ((src[i] >= '0' && src[i] <= '9') || src[i] == '_') {
				i++
			}
			toks = append(toks, Token{Kind: TokInt, Text: strings.ReplaceAll(src[start:i], "_", ""), Span: ByteSpan{Start: start, End: i}})
			continue
		}

		// Identifier / Keyword / UIdent / _
		if isIdentStart(b) {
			start := i
			i++
			for i < n && isIdentCont(src[i]) {
				i++
			}
			txt := src[start:i]
			kind := keywordOrIdent(txt)
			toks = append(toks, Token{Kind: kind, Text: txt, Span: ByteSpan{Start: start, End: i}})
			continue
		}

		errs = append(errs, ParseError{
			Code:    "E_LEX",
			Message: "unexpected character: " + src[i:i+1],
			Span:    ByteSpan{Start: i, End: i + 1},
		})
		i++
	}

	toks = append(toks, Token{Kind: TokEOF, Span: ByteSpan{Start: n, End: n}})
	return toks, errs
}

func isIdentStart(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_'
}

func isIdentCont(b byte) bool {
	return isIdentStart(b) || (b >= '0' && b <= '9') || b == '\''
}

func keywordOrIdent(s string) TokKind {
	switch s {
	case "_":
		return TokUnder
	case "type":
		return TokType
	case "let":
		return TokLet
	case "rec":
		return TokRec
	case "in":
		return TokIn
	case "fun":
		return TokFun
	case "if":
		return TokIf
	case "then":
		return TokThen
	case "else":
		return TokElse
	case "match":
		return TokMatch
	case "with":
		return TokWith
	case "module":
		return TokModule
	case "struct":
		return TokStruct
	case "end":
		return TokEnd
	case "open":
		return TokOpen
	case "of":
		return TokOf
	case "not":
		return TokNot
	case "true", "false":
		return TokBool
	default:
		if s[0] >= 'A' && s[0] <= 'Z' {
			return TokUIdent
		}
		return TokIdent
	}
}

type parser struct {
	toks []Token
	pos  int
	errs []ParseError
}

func (p *parser) cur() Token {
	if p.pos >= len(p.toks) {
		return p.toks[len(p.toks)-1]
	}
	return p.toks[p.pos]
}

func (p *parser) peek(off int) Token {
	idx := p.pos + off
	if idx >= len(p.toks) {
		return p.toks[len(p.toks)-1]
	}
	return p.toks[idx]
}

func (p *parser) next() Token {
	t := p.cur()
	if p.pos < len(p.toks)-1 {
		p.pos++
	}
	return t
}

func (p *parser) match(k TokKind) bool {
	if p.cur().Kind == k {
		p.next()
		return true
	}
	return false
}

func (p *parser) expect(k TokKind, msg string) (Token, bool) {
	if p.cur().Kind == k {
		return p.next(), true
	}
	t := p.cur()
	end := t.Span.End
	if end <= t.Span.Start {
		end = t.Span.Start + 1
	}
	p.errs = append(p.errs, ParseError{
		Code:    "E_PARSE",
		Message: msg + " (got " + t.Text + ")",
		Span:    ByteSpan{Start: t.Span.Start, End: end},
	})
	return t, false
}

func (p *parser) skipToTopSync() {
	for p.cur().Kind != TokEOF {
		k := p.cur().Kind
		if k == TokType || k == TokLet || k == TokModule || k == TokOpen || k == TokEnd {
			return
		}
		p.next()
	}
}

// ParseProgram parses a complete MiniML source file with declaration-level error recovery.
func ParseProgram(src string) (*Program, []ParseError) {
	toks, lexErrs := Lex(src)
	p := &parser{toks: toks, errs: lexErrs}
	prog := &Program{}

	for p.cur().Kind != TokEOF {
		// Optional trailing `;;`
		if p.cur().Kind == TokSemi {
			p.next()
			continue
		}
		if isDeclStart(p.cur()) {
			before := len(p.errs)
			d := p.parseDecl()
			if d != nil {
				prog.Decls = append(prog.Decls, d)
			} else if len(p.errs) > before {
				p.skipToTopSync()
			}
			continue
		}
		// Optional trailing expression at end of program
		e := p.parseExpr()
		if e != nil {
			prog.Expr = e
		}
		if p.cur().Kind == TokSemi {
			p.next()
		}
		if p.cur().Kind != TokEOF && !isDeclStart(p.cur()) {
			t := p.cur()
			p.errs = append(p.errs, ParseError{
				Code:    "E_PARSE",
				Message: "unexpected token: " + t.Text,
				Span:    t.Span,
			})
			p.skipToTopSync()
		}
	}
	return prog, p.errs
}

func isDeclStart(t Token) bool {
	return t.Kind == TokType || t.Kind == TokLet || t.Kind == TokModule || t.Kind == TokOpen
}

func (p *parser) parseDecl() Decl {
	switch p.cur().Kind {
	case TokType:
		return p.parseTypeDecl()
	case TokLet:
		return p.parseLetDecl()
	case TokModule:
		return p.parseModuleDecl()
	case TokOpen:
		start := p.next().Span.Start
		ut, ok := p.expect(TokUIdent, "expected module name after open")
		if !ok {
			return nil
		}
		return &OpenDecl{Name: ut.Text, Span: ByteSpan{Start: start, End: ut.Span.End}}
	default:
		return nil
	}
}

func (p *parser) parseTypeDecl() Decl {
	start := p.next().Span.Start
	var params []string
	if p.cur().Kind == TokTypeVar {
		params = append(params, p.next().Text)
	} else if p.cur().Kind == TokLParen {
		p.next()
		for {
			tv, ok := p.expect(TokTypeVar, "expected type parameter")
			if !ok {
				return nil
			}
			params = append(params, tv.Text)
			if !p.match(TokComma) {
				break
			}
		}
		if _, ok := p.expect(TokRParen, "expected ')' after type parameters"); !ok {
			return nil
		}
	}
	nt, ok := p.expect(TokIdent, "expected type name")
	if !ok {
		return nil
	}
	if _, ok := p.expect(TokEq, "expected '=' in type declaration"); !ok {
		return nil
	}

	var rhs TypeRHS
	end := nt.Span.End

	if p.cur().Kind == TokLBrace {
		p.next()
		var fields []FieldDecl
		for p.cur().Kind != TokRBrace && p.cur().Kind != TokEOF {
			ft, ok := p.expect(TokIdent, "expected record field name")
			if !ok {
				return nil
			}
			if _, ok := p.expect(TokColon, "expected ':' after field name"); !ok {
				return nil
			}
			te := p.parseTypeExpr()
			if te == nil {
				return nil
			}
			fields = append(fields, FieldDecl{
				Name: ft.Text,
				Type: te,
				Span: ByteSpan{Start: ft.Span.Start, End: te.TypeSpan().End},
			})
			if !p.match(TokSemi) {
				break
			}
		}
		rb, ok := p.expect(TokRBrace, "expected '}' closing record type")
		if !ok {
			return nil
		}
		end = rb.Span.End
		rhs = &RecordRHS{Fields: fields}
	} else if p.cur().Kind == TokPipe || p.cur().Kind == TokUIdent {
		p.match(TokPipe)
		var ctors []CtorDecl
		for {
			ct, ok := p.expect(TokUIdent, "expected constructor name")
			if !ok {
				return nil
			}
			cEnd := ct.Span.End
			var arg TypeExpr
			if p.match(TokOf) {
				arg = p.parseTypeExpr()
				if arg == nil {
					return nil
				}
				cEnd = arg.TypeSpan().End
			}
			ctors = append(ctors, CtorDecl{
				Name: ct.Text,
				Arg:  arg,
				Span: ByteSpan{Start: ct.Span.Start, End: cEnd},
			})
			end = cEnd
			if !p.match(TokPipe) {
				break
			}
		}
		rhs = &VariantRHS{Ctors: ctors}
	} else {
		te := p.parseTypeExpr()
		if te == nil {
			return nil
		}
		end = te.TypeSpan().End
		rhs = &AliasRHS{Type: te}
	}

	return &TypeDecl{
		Params: params,
		Name:   nt.Text,
		RHS:    rhs,
		Span:   ByteSpan{Start: start, End: end},
	}
}

func (p *parser) parseLetDecl() Decl {
	// Note: top-level `let x = ... in ...` is also supported if `in` follows!
	// If `in` follows at top-level, wait: if it's `let x = e1 in e2` as trailing expr, parseLetDecl stops before `in` only if not top-level;
	// at top-level, if there is an `in` right after `body`, wait: let's peek? No, in MiniML `decl ::= "let" ... "=" expr`.
	// If someone writes `let x = 1 in x + 1` at EOF as an expression, handle gracefully:
	// Parse `let` decl, and if `TokIn` follows, wait — standard ML separates top-level `let x = e` from `let x = e1 in e2`!
	// If `TokIn` immediately follows `body`, convert it to trailing `Expr` if at program end? Actually we don't need to guess: `let` decl doesn't have `in`. Wait: what if `let a = 1 in a` is the whole program?
	// Let's handle that cleanly: if `TokIn` follows `body` in `parseLetDecl`, parse `inBody` and store it? Better: in `parseProgram`, if `let` has `in`, it's an expr! Wait — how to tell without backtracking? Check `savedPos := p.pos`! That's trivial and 100% deterministic!
	start := p.next().Span.Start
	rec := p.match(TokRec)
	var nt Token
	var ok bool
	if p.cur().Kind == TokUnder {
		nt = p.next()
		ok = true
	} else {
		nt, ok = p.expect(TokIdent, "expected identifier after let")
	}
	if !ok {
		return nil
	}
	params := p.parseParams()
	var retAnn TypeExpr
	if p.match(TokColon) {
		retAnn = p.parseTypeExpr()
	}
	if _, ok := p.expect(TokEq, "expected '=' in let binding"); !ok {
		return nil
	}
	body := p.parseExpr()
	if body == nil {
		return nil
	}
	if p.cur().Kind == TokIn {
		// Top-level `let ... in ...` expression! Re-wrap as a synthetic `let _ = ...`? Or handle in parseProgram!
		p.next()
		inExpr := p.parseExpr()
		if inExpr == nil {
			return nil
		}
		return &LetDecl{
			Rec:    false,
			Name:   "_",
			Body:   &LetExpr{Rec: rec, Name: nt.Text, Params: params, RetAnn: retAnn, Bind: body, In: inExpr, Span: ByteSpan{Start: start, End: inExpr.ExprSpan().End}},
			Span:   ByteSpan{Start: start, End: inExpr.ExprSpan().End},
		}
	}
	return &LetDecl{
		Rec:    rec,
		Name:   nt.Text,
		Params: params,
		RetAnn: retAnn,
		Body:   body,
		Span:   ByteSpan{Start: start, End: body.ExprSpan().End},
	}
}

func (p *parser) parseModuleDecl() Decl {
	start := p.next().Span.Start
	nt, ok := p.expect(TokUIdent, "expected module name")
	if !ok {
		return nil
	}
	if _, ok := p.expect(TokEq, "expected '=' in module declaration"); !ok {
		return nil
	}
	if _, ok := p.expect(TokStruct, "expected 'struct' in module declaration"); !ok {
		return nil
	}
	var decls []Decl
	for p.cur().Kind != TokEnd && p.cur().Kind != TokEOF {
		if p.cur().Kind == TokSemi {
			p.next()
			continue
		}
		if !isDeclStart(p.cur()) {
			t := p.cur()
			p.errs = append(p.errs, ParseError{
				Code:    "E_PARSE",
				Message: "expected declaration inside struct (got " + t.Text + ")",
				Span:    t.Span,
			})
			p.skipToTopSync()
			if p.cur().Kind == TokEnd || p.cur().Kind == TokEOF {
				break
			}
			continue
		}
		before := len(p.errs)
		d := p.parseDecl()
		if d != nil {
			decls = append(decls, d)
		} else if len(p.errs) > before {
			p.skipToTopSync()
		}
	}
	endTok, ok := p.expect(TokEnd, "expected 'end' closing struct")
	end := nt.Span.End
	if ok {
		end = endTok.Span.End
	}
	return &ModuleDecl{Name: nt.Text, Decls: decls, Span: ByteSpan{Start: start, End: end}}
}

func (p *parser) parseParams() []Param {
	var params []Param
	for {
		switch p.cur().Kind {
		case TokIdent:
			t := p.next()
			params = append(params, Param{Name: t.Text, Span: t.Span})
		case TokUnder:
			t := p.next()
			params = append(params, Param{Name: "_", Span: t.Span})
		case TokLParen:
			if p.peek(1).Kind == TokRParen {
				l := p.next()
				r := p.next()
				params = append(params, Param{Name: "()", IsUnit: true, Span: ByteSpan{Start: l.Span.Start, End: r.Span.End}})
				continue
			}
			if (p.peek(1).Kind == TokIdent || p.peek(1).Kind == TokUnder) && p.peek(2).Kind == TokColon {
				l := p.next()
				nt := p.next()
				p.next() // :
				te := p.parseTypeExpr()
				r, ok := p.expect(TokRParen, "expected ')' after typed parameter")
				end := nt.Span.End
				if ok {
					end = r.Span.End
				}
				params = append(params, Param{Name: nt.Text, Ann: te, Span: ByteSpan{Start: l.Span.Start, End: end}})
				continue
			}
			return params
		default:
			return params
		}
	}
}

func (p *parser) parseTypeExpr() TypeExpr {
	lhs := p.parseTupleType()
	if lhs == nil {
		return nil
	}
	if p.match(TokArrow) {
		rhs := p.parseTypeExpr()
		if rhs == nil {
			return nil
		}
		return &TArrowExpr{
			From: lhs,
			To:   rhs,
			Span: ByteSpan{Start: lhs.TypeSpan().Start, End: rhs.TypeSpan().End},
		}
	}
	return lhs
}

func (p *parser) parseTupleType() TypeExpr {
	first := p.parsePostfixType()
	if first == nil {
		return nil
	}
	if p.cur().Kind != TokStar {
		return first
	}
	elems := []TypeExpr{first}
	for p.match(TokStar) {
		next := p.parsePostfixType()
		if next == nil {
			return nil
		}
		elems = append(elems, next)
	}
	return &TTupleExpr{
		Elems: elems,
		Span:  ByteSpan{Start: first.TypeSpan().Start, End: elems[len(elems)-1].TypeSpan().End},
	}
}

func (p *parser) parsePostfixType() TypeExpr {
	base := p.parseAtomType()
	if base == nil {
		return nil
	}
	for p.cur().Kind == TokIdent || p.cur().Kind == TokUIdent {
		modPath, nameTok, ok := p.parseTypeNameTail()
		if !ok {
			break
		}
		base = &TNameExpr{
			ModPath: modPath,
			Name:    nameTok.Text,
			Args:    []TypeExpr{base},
			Span:    ByteSpan{Start: base.TypeSpan().Start, End: nameTok.Span.End},
		}
	}
	return base
}

func (p *parser) parseTypeNameTail() ([]string, Token, bool) {
	var modPath []string
	for p.cur().Kind == TokUIdent && p.peek(1).Kind == TokDot {
		modPath = append(modPath, p.next().Text)
		p.next()
	}
	if p.cur().Kind == TokIdent {
		return modPath, p.next(), true
	}
	return nil, Token{}, false
}

func (p *parser) parseAtomType() TypeExpr {
	switch p.cur().Kind {
	case TokTypeVar:
		t := p.next()
		return &TVarExpr{Name: t.Text, Span: t.Span}
	case TokIdent, TokUIdent:
		start := p.cur().Span.Start
		modPath, nt, ok := p.parseTypeNameTail()
		if !ok {
			t := p.cur()
			p.errs = append(p.errs, ParseError{Code: "E_PARSE", Message: "expected type identifier", Span: t.Span})
			return nil
		}
		return &TNameExpr{ModPath: modPath, Name: nt.Text, Span: ByteSpan{Start: start, End: nt.Span.End}}
	case TokLParen:
		start := p.next().Span.Start
		first := p.parseTypeExpr()
		if first == nil {
			return nil
		}
		if p.match(TokComma) {
			args := []TypeExpr{first}
			for {
				a := p.parseTypeExpr()
				if a == nil {
					return nil
				}
				args = append(args, a)
				if !p.match(TokComma) {
					break
				}
			}
			if _, ok := p.expect(TokRParen, "expected ')' after type arguments"); !ok {
				return nil
			}
			modPath, nt, ok := p.parseTypeNameTail()
			if !ok {
				t := p.cur()
				p.errs = append(p.errs, ParseError{Code: "E_PARSE", Message: "expected type constructor name", Span: t.Span})
				return nil
			}
			return &TNameExpr{ModPath: modPath, Name: nt.Text, Args: args, Span: ByteSpan{Start: start, End: nt.Span.End}}
		}
		if _, ok := p.expect(TokRParen, "expected ')' in type"); !ok {
			return nil
		}
		return first
	default:
		t := p.cur()
		p.errs = append(p.errs, ParseError{Code: "E_PARSE", Message: "expected type expression (got " + t.Text + ")", Span: t.Span})
		return nil
	}
}

func (p *parser) parseExpr() Expr {
	switch p.cur().Kind {
	case TokLet:
		start := p.next().Span.Start
		rec := p.match(TokRec)
		var nt Token
		var ok bool
		if p.cur().Kind == TokUnder {
			nt = p.next()
			ok = true
		} else {
			nt, ok = p.expect(TokIdent, "expected identifier in let")
		}
		if !ok {
			return nil
		}
		params := p.parseParams()
		var retAnn TypeExpr
		if p.match(TokColon) {
			retAnn = p.parseTypeExpr()
		}
		if _, ok := p.expect(TokEq, "expected '=' in let"); !ok {
			return nil
		}
		bind := p.parseExpr()
		if bind == nil {
			return nil
		}
		if _, ok := p.expect(TokIn, "expected 'in' in let expression"); !ok {
			return nil
		}
		inExpr := p.parseExpr()
		if inExpr == nil {
			return nil
		}
		return &LetExpr{
			Rec:    rec,
			Name:   nt.Text,
			Params: params,
			RetAnn: retAnn,
			Bind:   bind,
			In:     inExpr,
			Span:   ByteSpan{Start: start, End: inExpr.ExprSpan().End},
		}

	case TokFun:
		start := p.next().Span.Start
		params := p.parseParams()
		if len(params) == 0 {
			t := p.cur()
			p.errs = append(p.errs, ParseError{Code: "E_PARSE", Message: "expected parameter after 'fun'", Span: t.Span})
			return nil
		}
		if _, ok := p.expect(TokArrow, "expected '->' after fun parameters"); !ok {
			return nil
		}
		body := p.parseExpr()
		if body == nil {
			return nil
		}
		return &FunExpr{Params: params, Body: body, Span: ByteSpan{Start: start, End: body.ExprSpan().End}}

	case TokIf:
		start := p.next().Span.Start
		cond := p.parseExpr()
		if cond == nil {
			return nil
		}
		if _, ok := p.expect(TokThen, "expected 'then' in if expression"); !ok {
			return nil
		}
		thenE := p.parseExpr()
		if thenE == nil {
			return nil
		}
		if _, ok := p.expect(TokElse, "expected 'else' in if expression"); !ok {
			return nil
		}
		elseE := p.parseExpr()
		if elseE == nil {
			return nil
		}
		return &IfExpr{Cond: cond, Then: thenE, Else: elseE, Span: ByteSpan{Start: start, End: elseE.ExprSpan().End}}

	case TokMatch:
		start := p.next().Span.Start
		scrut := p.parseExpr()
		if scrut == nil {
			return nil
		}
		if _, ok := p.expect(TokWith, "expected 'with' in match expression"); !ok {
			return nil
		}
		p.match(TokPipe)
		var arms []MatchArm
		for {
			pat := p.parsePat()
			if pat == nil {
				return nil
			}
			if _, ok := p.expect(TokArrow, "expected '->' in match arm"); !ok {
				return nil
			}
			body := p.parseExpr()
			if body == nil {
				return nil
			}
			arms = append(arms, MatchArm{
				Pat:  pat,
				Body: body,
				Span: ByteSpan{Start: pat.PatSpan().Start, End: body.ExprSpan().End},
			})
			if !p.match(TokPipe) {
				break
			}
		}
		end := scrut.ExprSpan().End
		if len(arms) > 0 {
			end = arms[len(arms)-1].Span.End
		}
		return &MatchExpr{Scrut: scrut, Arms: arms, Span: ByteSpan{Start: start, End: end}}

	default:
		return p.parseTupleExpr()
	}
}

func (p *parser) parseTupleExpr() Expr {
	first := p.parseBinExpr(1)
	if first == nil {
		return nil
	}
	if p.cur().Kind != TokComma {
		return first
	}
	elems := []Expr{first}
	for p.match(TokComma) {
		e := p.parseBinExpr(1)
		if e == nil {
			return nil
		}
		elems = append(elems, e)
	}
	return &TupleExpr{
		Elems: elems,
		Span:  ByteSpan{Start: first.ExprSpan().Start, End: elems[len(elems)-1].ExprSpan().End},
	}
}

func binPrec(k TokKind) (int, string, bool) {
	switch k {
	case TokOrOr:
		return 1, "||", true
	case TokAndAnd:
		return 2, "&&", true
	case TokEq:
		return 3, "=", true
	case TokNeq:
		return 3, "<>", true
	case TokLt:
		return 3, "<", true
	case TokLe:
		return 3, "<=", true
	case TokGt:
		return 3, ">", true
	case TokGe:
		return 3, ">=", true
	case TokCaret:
		return 4, "^", true
	case TokPlus:
		return 5, "+", true
	case TokMinus:
		return 5, "-", true
	case TokStar:
		return 6, "*", true
	case TokSlash:
		return 6, "/", true
	case TokPercent:
		return 6, "%", true
	default:
		return 0, "", false
	}
}

func (p *parser) parseBinExpr(minPrec int) Expr {
	lhs := p.parseUnaryExpr()
	if lhs == nil {
		return nil
	}
	for {
		prec, op, ok := binPrec(p.cur().Kind)
		if !ok || prec < minPrec {
			break
		}
		p.next()
		nextMin := prec + 1
		if op == "||" || op == "&&" || op == "^" {
			nextMin = prec
		}
		rhs := p.parseBinExpr(nextMin)
		if rhs == nil {
			return nil
		}
		lhs = &BinExpr{
			Op:    op,
			Left:  lhs,
			Right: rhs,
			Span:  ByteSpan{Start: lhs.ExprSpan().Start, End: rhs.ExprSpan().End},
		}
	}
	return lhs
}

func (p *parser) parseUnaryExpr() Expr {
	if p.cur().Kind == TokMinus {
		t := p.next()
		arg := p.parseUnaryExpr()
		if arg == nil {
			return nil
		}
		return &UnExpr{Op: "-", Arg: arg, Span: ByteSpan{Start: t.Span.Start, End: arg.ExprSpan().End}}
	}
	if p.cur().Kind == TokNot {
		t := p.next()
		arg := p.parseUnaryExpr()
		if arg == nil {
			return nil
		}
		return &UnExpr{Op: "not", Arg: arg, Span: ByteSpan{Start: t.Span.Start, End: arg.ExprSpan().End}}
	}
	return p.parseAppExpr()
}

func (p *parser) parseAppExpr() Expr {
	// Constructor application: UIdent [atom] or Mod.UIdent [atom]
	if p.cur().Kind == TokUIdent {
		if p.peek(1).Kind == TokDot && p.peek(2).Kind == TokUIdent {
			modT := p.next()
			p.next() // .
			ct := p.next()
			var arg Expr
			if isAtomStart(p.cur()) {
				arg = p.parsePostfixExpr()
			}
			end := ct.Span.End
			if arg != nil {
				end = arg.ExprSpan().End
			}
			return &CtorExpr{Mod: modT.Text, Name: ct.Text, Arg: arg, Span: ByteSpan{Start: modT.Span.Start, End: end}}
		}
		if p.peek(1).Kind != TokDot {
			ct := p.next()
			var arg Expr
			if isAtomStart(p.cur()) {
				arg = p.parsePostfixExpr()
			}
			end := ct.Span.End
			if arg != nil {
				end = arg.ExprSpan().End
			}
			return &CtorExpr{Name: ct.Text, Arg: arg, Span: ByteSpan{Start: ct.Span.Start, End: end}}
		}
	}

	fn := p.parsePostfixExpr()
	if fn == nil {
		return nil
	}
	for isAtomStart(p.cur()) {
		arg := p.parsePostfixExpr()
		if arg == nil {
			return nil
		}
		fn = &AppExpr{Fn: fn, Arg: arg, Span: ByteSpan{Start: fn.ExprSpan().Start, End: arg.ExprSpan().End}}
	}
	return fn
}

func isAtomStart(t Token) bool {
	switch t.Kind {
	case TokIdent, TokUIdent, TokInt, TokString, TokBool, TokLParen, TokLBrace:
		return true
	default:
		return false
	}
}

func (p *parser) parsePostfixExpr() Expr {
	e := p.parseAtomExpr()
	if e == nil {
		return nil
	}
	for p.cur().Kind == TokDot {
		p.next()
		ft, ok := p.expect(TokIdent, "expected field name after '.'")
		if !ok {
			return e
		}
		e = &FieldExpr{Recv: e, Field: ft.Text, Span: ByteSpan{Start: e.ExprSpan().Start, End: ft.Span.End}}
	}
	return e
}

func (p *parser) parseAtomExpr() Expr {
	switch p.cur().Kind {
	case TokInt:
		t := p.next()
		v, err := strconv.ParseInt(t.Text, 10, 64)
		if err != nil {
			p.errs = append(p.errs, ParseError{Code: "E_PARSE", Message: "invalid integer literal", Span: t.Span})
			return nil
		}
		return &IntLitExpr{Value: v, Span: t.Span}
	case TokBool:
		t := p.next()
		return &BoolLitExpr{Value: t.Text == "true", Span: t.Span}
	case TokString:
		t := p.next()
		return &StringLitExpr{Value: t.Text, Span: t.Span}
	case TokIdent:
		t := p.next()
		return &VarExpr{Name: t.Text, Span: t.Span}
	case TokUIdent:
		if p.peek(1).Kind == TokDot {
			modT := p.next()
			p.next() // .
			if p.cur().Kind == TokUIdent {
				ct := p.next()
				return &CtorExpr{Mod: modT.Text, Name: ct.Text, Span: ByteSpan{Start: modT.Span.Start, End: ct.Span.End}}
			}
			it, ok := p.expect(TokIdent, "expected identifier after module qualifier")
			if !ok {
				return nil
			}
			return &QualExpr{Mod: modT.Text, Name: it.Text, Span: ByteSpan{Start: modT.Span.Start, End: it.Span.End}}
		}
		ct := p.next()
		return &CtorExpr{Name: ct.Text, Span: ct.Span}
	case TokLParen:
		start := p.next().Span.Start
		if p.cur().Kind == TokRParen {
			r := p.next()
			return &UnitExpr{Span: ByteSpan{Start: start, End: r.Span.End}}
		}
		e := p.parseExpr()
		if e == nil {
			return nil
		}
		if p.match(TokColon) {
			te := p.parseTypeExpr()
			if te == nil {
				return nil
			}
			r, ok := p.expect(TokRParen, "expected ')' after type annotation")
			end := te.TypeSpan().End
			if ok {
				end = r.Span.End
			}
			return &AnnotExpr{Expr: e, Ann: te, Span: ByteSpan{Start: start, End: end}}
		}
		r, ok := p.expect(TokRParen, "expected ')'")
		if ok {
			SetExprSpan(e, ByteSpan{Start: start, End: r.Span.End})
		}
		return e
	case TokLBrace:
		start := p.next().Span.Start
		var fields []RecordFieldInit
		for p.cur().Kind != TokRBrace && p.cur().Kind != TokEOF {
			ft, ok := p.expect(TokIdent, "expected record field name")
			if !ok {
				return nil
			}
			if _, ok := p.expect(TokEq, "expected '=' in record literal"); !ok {
				return nil
			}
			val := p.parseBinExpr(1)
			if val == nil {
				return nil
			}
			fields = append(fields, RecordFieldInit{
				Name: ft.Text,
				Val:  val,
				Span: ByteSpan{Start: ft.Span.Start, End: val.ExprSpan().End},
			})
			if !p.match(TokSemi) {
				break
			}
		}
		rb, ok := p.expect(TokRBrace, "expected '}'")
		end := start + 1
		if ok {
			end = rb.Span.End
		}
		return &RecordExpr{Fields: fields, Span: ByteSpan{Start: start, End: end}}
	default:
		t := p.cur()
		p.errs = append(p.errs, ParseError{Code: "E_PARSE", Message: "expected expression (got " + t.Text + ")", Span: t.Span})
		return nil
	}
}

func (p *parser) parsePat() Pat {
	first := p.parsePatCtor()
	if first == nil {
		return nil
	}
	if p.cur().Kind == TokComma {
		elems := []Pat{first}
		for p.match(TokComma) {
			next := p.parsePatCtor()
			if next == nil {
				return nil
			}
			elems = append(elems, next)
		}
		return &TuplePat{
			Elems: elems,
			Span:  ByteSpan{Start: first.PatSpan().Start, End: elems[len(elems)-1].PatSpan().End},
		}
	}
	return first
}

func (p *parser) parsePatCtor() Pat {
	if p.cur().Kind == TokUIdent {
		if p.peek(1).Kind == TokDot && p.peek(2).Kind == TokUIdent {
			modT := p.next()
			p.next()
			ct := p.next()
			var arg Pat
			if isPatAtomStart(p.cur()) {
				arg = p.parsePatAtom()
			}
			end := ct.Span.End
			if arg != nil {
				end = arg.PatSpan().End
			}
			return &CtorPat{Mod: modT.Text, Name: ct.Text, Arg: arg, Span: ByteSpan{Start: modT.Span.Start, End: end}}
		}
		ct := p.next()
		var arg Pat
		if isPatAtomStart(p.cur()) {
			arg = p.parsePatAtom()
		}
		end := ct.Span.End
		if arg != nil {
			end = arg.PatSpan().End
		}
		return &CtorPat{Name: ct.Text, Arg: arg, Span: ByteSpan{Start: ct.Span.Start, End: end}}
	}
	return p.parsePatAtom()
}

func isPatAtomStart(t Token) bool {
	switch t.Kind {
	case TokUnder, TokIdent, TokUIdent, TokInt, TokBool, TokString, TokLParen, TokLBrace:
		return true
	default:
		return false
	}
}

func (p *parser) parsePatAtom() Pat {
	switch p.cur().Kind {
	case TokUnder:
		t := p.next()
		return &WildPat{Span: t.Span}
	case TokIdent:
		t := p.next()
		return &VarPat{Name: t.Text, Span: t.Span}
	case TokInt:
		t := p.next()
		v, _ := strconv.ParseInt(t.Text, 10, 64)
		return &IntPat{Value: v, Span: t.Span}
	case TokBool:
		t := p.next()
		return &BoolPat{Value: t.Text == "true", Span: t.Span}
	case TokString:
		t := p.next()
		return &StringPat{Value: t.Text, Span: t.Span}
	case TokUIdent:
		ct := p.next()
		return &CtorPat{Name: ct.Text, Span: ct.Span}
	case TokLParen:
		start := p.next().Span.Start
		if p.cur().Kind == TokRParen {
			r := p.next()
			return &UnitPat{Span: ByteSpan{Start: start, End: r.Span.End}}
		}
		first := p.parsePat()
		if first == nil {
			return nil
		}
		if p.match(TokComma) {
			elems := []Pat{first}
			for {
				el := p.parsePat()
				if el == nil {
					return nil
				}
				elems = append(elems, el)
				if !p.match(TokComma) {
					break
				}
			}
			rb, _ := p.expect(TokRParen, "expected ')' in tuple pattern")
			return &TuplePat{Elems: elems, Span: ByteSpan{Start: start, End: rb.Span.End}}
		}
		_, _ = p.expect(TokRParen, "expected ')' in pattern")
		return first
	case TokLBrace:
		start := p.next().Span.Start
		var fields []RecordFieldPat
		for p.cur().Kind != TokRBrace && p.cur().Kind != TokEOF {
			ft, ok := p.expect(TokIdent, "expected field name in record pattern")
			if !ok {
				return nil
			}
			var fp Pat
			end := ft.Span.End
			if p.match(TokEq) {
				fp = p.parsePat()
				if fp == nil {
					return nil
				}
				end = fp.PatSpan().End
			} else {
				fp = &VarPat{Name: ft.Text, Span: ft.Span}
			}
			fields = append(fields, RecordFieldPat{Name: ft.Text, Pat: fp, Span: ByteSpan{Start: ft.Span.Start, End: end}})
			if !p.match(TokSemi) {
				break
			}
		}
		rb, _ := p.expect(TokRBrace, "expected '}' in record pattern")
		return &RecordPat{Fields: fields, Span: ByteSpan{Start: start, End: rb.Span.End}}
	default:
		t := p.cur()
		p.errs = append(p.errs, ParseError{Code: "E_PARSE", Message: "expected pattern (got " + t.Text + ")", Span: t.Span})
		return nil
	}
}
