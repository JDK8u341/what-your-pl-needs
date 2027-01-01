package cstlintx

import (
	"errors"
	"strings"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/minimlx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/prettyx"
)

// TriviaKind classifies lossless non-token source trivia.
type TriviaKind uint8

const (
	TriviaSpace TriviaKind = iota
	TriviaNewline
	TriviaComment
)

// Trivia represents a single whitespace, newline, or nested (* ... *) comment piece.
type Trivia struct {
	Kind TriviaKind
	Text string
}

// CSTToken is a MiniML token with attached leading and trailing trivia.
type CSTToken struct {
	Tok             minimlx.Token
	Leading         []Trivia
	TrailingComment string // single-line comment after token before newline (if any)
	TrailingNewline bool   // true if a newline appeared between trailing comment and next token
}

// CSTFile holds the lossless token stream and parsed CST nodes.
type CSTFile struct {
	Source string
	Tokens []CSTToken
	EOF    CSTToken
	Items  []*CSTNode
}

// CSTNode represents a concrete syntax tree node preserving every CSTToken leaf.
type CSTNode struct {
	Kind     string // "Program", "TypeDecl", "LetDecl", "ModuleDecl", "OpenDecl", "Expr", "Pat", "TypeExpr", "Tok"
	SubKind  string
	Tok      *CSTToken
	Children []*CSTNode
}

// ParseCST lexes src losslessly (verifying zero unclosed comments/strings or syntax errors
// via minimlx) and builds a lossless CST with trivia attached.
func ParseCST(src string) (*CSTFile, error) {
	_, parseErrs := minimlx.ParseProgram(src)
	if len(parseErrs) > 0 {
		return nil, errors.New(parseErrs[0].Code + ": " + parseErrs[0].Message)
	}
	rawToks, lexErrs := minimlx.Lex(src)
	if len(lexErrs) > 0 {
		return nil, errors.New(lexErrs[0].Code + ": " + lexErrs[0].Message)
	}

	cstToks := make([]CSTToken, 0, len(rawToks))
	prevEnd := 0
	for idx, rt := range rawToks {
		gap := ""
		if rt.Span.Start > prevEnd {
			gap = src[prevEnd:rt.Span.Start]
		}
		prevEnd = rt.Span.End
		items := splitTrivia(gap)

		if idx > 0 {
			// Any comment before the first newline in `gap` that is at end-of-line
			// (i.e. followed by a newline in `gap`) is attached as TrailingComment on previous token!
			firstNL := -1
			for ti, tr := range items {
				if tr.Kind == TriviaNewline {
					firstNL = ti
					break
				}
			}
			if firstNL >= 0 {
				var preNLComments []string
				for ti := 0; ti < firstNL; ti++ {
					if items[ti].Kind == TriviaComment {
						preNLComments = append(preNLComments, items[ti].Text)
					}
				}
				if len(preNLComments) > 0 {
					cstToks[len(cstToks)-1].TrailingComment = strings.Join(preNLComments, " ")
					cstToks[len(cstToks)-1].TrailingNewline = true
					items = items[firstNL+1:]
				}
			}
		}

		ct := CSTToken{
			Tok:     rt,
			Leading: items,
		}
		if rt.Kind == minimlx.TokEOF {
			return &CSTFile{
				Source: src,
				Tokens: cstToks,
				EOF:    ct,
			}, nil
		}
		cstToks = append(cstToks, ct)
	}

	return &CSTFile{Source: src, Tokens: cstToks}, nil
}

func splitTrivia(gap string) []Trivia {
	var out []Trivia
	n := len(gap)
	i := 0
	for i < n {
		b := gap[i]
		if b == '\n' {
			out = append(out, Trivia{Kind: TriviaNewline, Text: "\n"})
			i++
			continue
		}
		if b == '\r' {
			if i+1 < n && gap[i+1] == '\n' {
				out = append(out, Trivia{Kind: TriviaNewline, Text: "\n"})
				i += 2
			} else {
				out = append(out, Trivia{Kind: TriviaNewline, Text: "\n"})
				i++
			}
			continue
		}
		if b == ' ' || b == '\t' {
			start := i
			for i < n && (gap[i] == ' ' || gap[i] == '\t') {
				i++
			}
			out = append(out, Trivia{Kind: TriviaSpace, Text: gap[start:i]})
			continue
		}
		if b == '(' && i+1 < n && gap[i+1] == '*' {
			start := i
			i += 2
			depth := 1
			for i < n && depth > 0 {
				if gap[i] == '(' && i+1 < n && gap[i+1] == '*' {
					depth++
					i += 2
				} else if gap[i] == '*' && i+1 < n && gap[i+1] == ')' {
					depth--
					i += 2
				} else {
					i++
				}
			}
			out = append(out, Trivia{Kind: TriviaComment, Text: gap[start:i]})
			continue
		}
		i++
	}
	return out
}

// ExtractComments returns the ordered sequence of all (* ... *) comment strings in src.
func ExtractComments(src string) []string {
	var comments []string
	n := len(src)
	i := 0
	for i < n {
		if src[i] == '"' {
			i++
			for i < n {
				if src[i] == '\\' && i+1 < n {
					i += 2
					continue
				}
				if src[i] == '"' {
					i++
					break
				}
				i++
			}
			continue
		}
		if src[i] == '(' && i+1 < n && src[i+1] == '*' {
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
				} else {
					i++
				}
			}
			comments = append(comments, src[start:i])
			continue
		}
		i++
	}
	return comments
}

// FormatSource formats MiniML source using a lossless CST lowered to #37 prettyx.Doc
// with exact comment trivia preservation and strict idempotence.
func FormatSource(src string, printWidth int) (string, error) {
	if printWidth < 1 {
		return "", errors.New("cstlintx: print-width must be >= 1")
	}
	cst, err := ParseCST(src)
	if err != nil {
		return "", err
	}
	if len(cst.Tokens) == 0 {
		var parts []*prettyx.Doc
		parts = append(parts, emitEOFTrivia(cst.EOF.Leading)...)
		out := prettyx.Render(prettyx.Concat(parts...), printWidth)
		if out == "" {
			return "", nil
		}
		if !strings.HasSuffix(out, "\n") {
			out += "\n"
		}
		return out, nil
	}

	f := &cstFormatter{toks: cst.Tokens, eof: cst.EOF}
	rendered := f.formatProgramRendered(printWidth)
	rendered = strings.TrimRight(rendered, " \t\r\n")
	if rendered != "" {
		rendered += "\n"
	}
	return rendered, nil
}

type cstFormatter struct {
	toks []CSTToken
	eof  CSTToken
	pos  int
}

func (f *cstFormatter) hasNext() bool { return f.pos < len(f.toks) }

func (f *cstFormatter) cur() CSTToken {
	if f.pos >= len(f.toks) {
		return f.eof
	}
	return f.toks[f.pos]
}

func (f *cstFormatter) peek(off int) CSTToken {
	if f.pos+off >= len(f.toks) {
		return f.eof
	}
	return f.toks[f.pos+off]
}

func (f *cstFormatter) next() CSTToken {
	t := f.cur()
	if f.pos < len(f.toks) {
		f.pos++
	}
	return t
}

func tokRawText(t minimlx.Token) string {
	if t.Kind == minimlx.TokString {
		// Re-quote string literal safely
		var sb strings.Builder
		sb.WriteByte('"')
		for i := 0; i < len(t.Text); i++ {
			switch t.Text[i] {
			case '\\':
				sb.WriteString(`\\`)
			case '"':
				sb.WriteString(`\"`)
			case '\n':
				sb.WriteString(`\n`)
			case '\t':
				sb.WriteString(`\t`)
			case '\r':
				sb.WriteString(`\r`)
			default:
				sb.WriteByte(t.Text[i])
			}
		}
		sb.WriteByte('"')
		return sb.String()
	}
	return t.Text
}

// leadingDocs renders leading trivia (comments + collapsed blank lines) before a token.
// Returns (docs, hasInlineCommentOnly, blankLinesBefore).
func leadingCommentDocs(tr []Trivia, allowBlank bool) (*prettyx.Doc, bool) {
	var docs []*prettyx.Doc
	nlCount := 0
	seenComment := false
	lastCommentHadNL := false

	for _, item := range tr {
		switch item.Kind {
		case TriviaNewline:
			nlCount++
			if seenComment {
				lastCommentHadNL = true
			}
		case TriviaComment:
			if allowBlank && nlCount >= 2 && len(docs) == 0 {
				docs = append(docs, prettyx.HardLine())
			}
			if seenComment {
				if lastCommentHadNL {
					docs = append(docs, prettyx.HardLine())
					if nlCount >= 2 {
						docs = append(docs, prettyx.HardLine())
					}
				} else {
					docs = append(docs, prettyx.Text(" "))
				}
			}
			docs = append(docs, prettyx.Text(item.Text))
			seenComment = true
			nlCount = 0
			lastCommentHadNL = false
		}
	}

	if !seenComment {
		if allowBlank && nlCount >= 2 {
			return prettyx.HardLine(), false
		}
		return prettyx.Nil(), false
	}
	if lastCommentHadNL || nlCount > 0 {
		docs = append(docs, prettyx.HardLine())
		if allowBlank && nlCount >= 2 {
			docs = append(docs, prettyx.HardLine())
		}
		return prettyx.Concat(docs...), false
	}
	// Inline comment immediately preceding token on same line: emit `(* ... *) `
	docs = append(docs, prettyx.Text(" "))
	return prettyx.Concat(docs...), true
}

func emitEOFTrivia(tr []Trivia) []*prettyx.Doc {
	var docs []*prettyx.Doc
	nlCount := 0
	seen := false
	for _, item := range tr {
		if item.Kind == TriviaNewline {
			nlCount++
		} else if item.Kind == TriviaComment {
			if seen {
				docs = append(docs, prettyx.HardLine())
			}
			if nlCount >= 2 {
				docs = append(docs, prettyx.HardLine())
			}
			docs = append(docs, prettyx.Text(item.Text))
			seen = true
			nlCount = 0
		}
	}
	return docs
}

func (f *cstFormatter) emitLeaf(ct CSTToken, allowBlank bool) (*prettyx.Doc, bool) {
	lead, _ := leadingCommentDocs(ct.Leading, allowBlank)
	txt := prettyx.Text(tokRawText(ct.Tok))
	if ct.TrailingComment != "" {
		return prettyx.Concat(lead, txt, prettyx.Text(" "+ct.TrailingComment), prettyx.HardLine()), true
	}
	return prettyx.Concat(lead, txt), false
}

// sepAfter emits `defaultSep` unless the preceding token ended with a trailing comment HardLine.
func sepAfter(endedWithNL bool, defaultSep *prettyx.Doc) *prettyx.Doc {
	if endedWithNL {
		return prettyx.Nil()
	}
	return defaultSep
}

func (f *cstFormatter) formatProgramRendered(printWidth int) string {
	var sb strings.Builder
	first := true
	for f.hasNext() {
		if f.cur().Tok.Kind == minimlx.TokSemi {
			t := f.next()
			if ld, _ := leadingCommentDocs(t.Leading, !first); ld != prettyx.Nil() {
				sb.WriteString(prettyx.Render(ld, printWidth))
			}
			continue
		}
		if !first {
			sb.WriteByte('\n')
		}
		first = false
		var declDoc *prettyx.Doc
		switch f.cur().Tok.Kind {
		case minimlx.TokType:
			declDoc = f.formatTypeDecl()
		case minimlx.TokLet:
			declDoc = f.formatLetDecl(true)
		case minimlx.TokModule:
			declDoc = f.formatModuleDecl()
		case minimlx.TokOpen:
			declDoc = f.formatOpenDecl()
		default:
			declDoc = f.formatExpr()
		}
		sb.WriteString(prettyx.Render(declDoc, printWidth))
	}

	eofDocs := emitEOFTrivia(f.eof.Leading)
	if len(eofDocs) > 0 {
		if sb.Len() > 0 {
			sb.WriteByte('\n')
		}
		sb.WriteString(prettyx.Render(prettyx.Concat(eofDocs...), printWidth))
	}
	return sb.String()
}

func (f *cstFormatter) formatOpenDecl() *prettyx.Doc {
	var parts []*prettyx.Doc
	d, nl := f.emitLeaf(f.next(), true) // open
	parts = append(parts, d, sepAfter(nl, prettyx.Text(" ")))
	if f.hasNext() {
		d2, _ := f.emitLeaf(f.next(), false)
		parts = append(parts, d2)
	}
	return prettyx.Concat(parts...)
}

func (f *cstFormatter) formatModuleDecl() *prettyx.Doc {
	var parts []*prettyx.Doc
	for _, want := range []minimlx.TokKind{minimlx.TokModule, minimlx.TokUIdent, minimlx.TokEq, minimlx.TokStruct} {
		if !f.hasNext() {
			break
		}
		d, nl := f.emitLeaf(f.next(), want == minimlx.TokModule)
		parts = append(parts, d)
		if want != minimlx.TokStruct {
			parts = append(parts, sepAfter(nl, prettyx.Text(" ")))
		} else {
			parts = append(parts, sepAfter(nl, prettyx.HardLine()))
		}
	}

	var bodyItems []*prettyx.Doc
	first := true
	for f.hasNext() && f.cur().Tok.Kind != minimlx.TokEnd {
		if !first {
			bodyItems = append(bodyItems, prettyx.HardLine())
		}
		first = false
		switch f.cur().Tok.Kind {
		case minimlx.TokType:
			bodyItems = append(bodyItems, f.formatTypeDecl())
		case minimlx.TokLet:
			bodyItems = append(bodyItems, f.formatLetDecl(true))
		case minimlx.TokModule:
			bodyItems = append(bodyItems, f.formatModuleDecl())
		case minimlx.TokOpen:
			bodyItems = append(bodyItems, f.formatOpenDecl())
		default:
			d, _ := f.emitLeaf(f.next(), false)
			bodyItems = append(bodyItems, d)
		}
	}
	if len(bodyItems) > 0 {
		parts = append(parts, prettyx.Nest(2, prettyx.Concat(bodyItems...)))
		parts = append(parts, prettyx.HardLine())
	}
	if f.hasNext() && f.cur().Tok.Kind == minimlx.TokEnd {
		d, _ := f.emitLeaf(f.next(), false)
		parts = append(parts, d)
	}
	return prettyx.Concat(parts...)
}

func (f *cstFormatter) formatTypeDecl() *prettyx.Doc {
	var parts []*prettyx.Doc
	d, nl := f.emitLeaf(f.next(), true) // type
	parts = append(parts, d, sepAfter(nl, prettyx.Text(" ")))

	// Emit params + name + '='
	for f.hasNext() && f.cur().Tok.Kind != minimlx.TokEq {
		t := f.next()
		dt, nlt := f.emitLeaf(t, false)
		parts = append(parts, dt)
		if t.Tok.Kind == minimlx.TokLParen || f.cur().Tok.Kind == minimlx.TokRParen || f.cur().Tok.Kind == minimlx.TokComma {
			if f.cur().Tok.Kind == minimlx.TokComma {
				continue
			}
			if t.Tok.Kind == minimlx.TokComma {
				parts = append(parts, sepAfter(nlt, prettyx.Text(" ")))
			}
			continue
		}
		parts = append(parts, sepAfter(nlt, prettyx.Text(" ")))
	}
	if f.hasNext() && f.cur().Tok.Kind == minimlx.TokEq {
		de, nle := f.emitLeaf(f.next(), false)
		parts = append(parts, de, sepAfter(nle, prettyx.Line()))
	}

	if f.hasNext() && f.cur().Tok.Kind == minimlx.TokLBrace {
		parts = append(parts, f.formatRecordType())
	} else if f.hasNext() && (f.cur().Tok.Kind == minimlx.TokPipe || f.cur().Tok.Kind == minimlx.TokUIdent) {
		parts = append(parts, f.formatVariantType())
	} else {
		parts = append(parts, f.formatTypeExpr())
	}
	return prettyx.Group(prettyx.Concat(parts...))
}

func (f *cstFormatter) formatRecordType() *prettyx.Doc {
	var parts []*prettyx.Doc
	lb, nlb := f.emitLeaf(f.next(), false) // {
	parts = append(parts, lb, sepAfter(nlb, prettyx.Line()))
	var fields []*prettyx.Doc
	for f.hasNext() && f.cur().Tok.Kind != minimlx.TokRBrace {
		var fp []*prettyx.Doc
		fn, nlf := f.emitLeaf(f.next(), false)
		fp = append(fp, fn)
		if f.hasNext() && f.cur().Tok.Kind == minimlx.TokColon {
			fc, nlc := f.emitLeaf(f.next(), false)
			fp = append(fp, sepAfter(nlf, prettyx.Text("")), fc, sepAfter(nlc, prettyx.Text(" ")))
		}
		fp = append(fp, f.formatTypeExpr())
		if f.hasNext() && f.cur().Tok.Kind == minimlx.TokSemi {
			fs, nls := f.emitLeaf(f.next(), false)
			fp = append(fp, fs)
			if f.cur().Tok.Kind != minimlx.TokRBrace {
				fp = append(fp, sepAfter(nls, prettyx.Line()))
			} else {
				fp = append(fp, sepAfter(nls, prettyx.Line()))
			}
		}
		fields = append(fields, prettyx.Concat(fp...))
	}
	parts = append(parts, prettyx.Nest(2, prettyx.Concat(fields...)))
	if f.hasNext() && f.cur().Tok.Kind == minimlx.TokRBrace {
		if len(fields) == 0 {
			// already had Line after {
		}
		rb, _ := f.emitLeaf(f.next(), false)
		parts = append(parts, rb)
	}
	return prettyx.Group(prettyx.Concat(parts...))
}

func (f *cstFormatter) formatVariantType() *prettyx.Doc {
	var arms []*prettyx.Doc
	if f.hasNext() && f.cur().Tok.Kind == minimlx.TokPipe {
		p, nlp := f.emitLeaf(f.next(), false)
		arms = append(arms, p, sepAfter(nlp, prettyx.Text(" ")))
	}
	for f.hasNext() {
		var arm []*prettyx.Doc
		ct, nlct := f.emitLeaf(f.next(), false)
		arm = append(arm, ct)
		if f.hasNext() && f.cur().Tok.Kind == minimlx.TokOf {
			of, nlof := f.emitLeaf(f.next(), false)
			arm = append(arm, sepAfter(nlct, prettyx.Text(" ")), of, sepAfter(nlof, prettyx.Text(" ")), f.formatTypeExpr())
		}
		arms = append(arms, prettyx.Concat(arm...))
		if f.hasNext() && f.cur().Tok.Kind == minimlx.TokPipe {
			p, nlp := f.emitLeaf(f.next(), false)
			arms = append(arms, prettyx.Line(), p, sepAfter(nlp, prettyx.Text(" ")))
		} else {
			break
		}
	}
	return prettyx.Nest(2, prettyx.Concat(arms...))
}

func (f *cstFormatter) formatTypeExpr() *prettyx.Doc {
	var parts []*prettyx.Doc
	for f.hasNext() {
		k := f.cur().Tok.Kind
		if k == minimlx.TokPipe || k == minimlx.TokSemi || k == minimlx.TokRBrace || k == minimlx.TokEq ||
			k == minimlx.TokType || k == minimlx.TokLet || k == minimlx.TokModule || k == minimlx.TokOpen || k == minimlx.TokEnd || k == minimlx.TokIn {
			break
		}
		if k == minimlx.TokRParen {
			break
		}
		if k == minimlx.TokLParen {
			d, _ := f.emitLeaf(f.next(), false)
			parts = append(parts, d)
			inner := f.formatTypeExpr()
			parts = append(parts, inner)
			for f.hasNext() && f.cur().Tok.Kind == minimlx.TokComma {
				cm, nlc := f.emitLeaf(f.next(), false)
				parts = append(parts, cm, sepAfter(nlc, prettyx.Text(" ")), f.formatTypeExpr())
			}
			if f.hasNext() && f.cur().Tok.Kind == minimlx.TokRParen {
				rp, nlr := f.emitLeaf(f.next(), false)
				parts = append(parts, rp)
				if f.hasNext() && (f.cur().Tok.Kind == minimlx.TokIdent || f.cur().Tok.Kind == minimlx.TokUIdent || f.cur().Tok.Kind == minimlx.TokArrow || f.cur().Tok.Kind == minimlx.TokStar) {
					parts = append(parts, sepAfter(nlr, prettyx.Text(" ")))
				}
			}
			continue
		}
		t := f.next()
		d, nl := f.emitLeaf(t, false)
		parts = append(parts, d)
		if t.Tok.Kind == minimlx.TokDot || f.cur().Tok.Kind == minimlx.TokDot {
			continue
		}
		nk := f.cur().Tok.Kind
		if nk == minimlx.TokArrow || nk == minimlx.TokStar || nk == minimlx.TokIdent || nk == minimlx.TokUIdent {
			parts = append(parts, sepAfter(nl, prettyx.Text(" ")))
		} else if t.Tok.Kind == minimlx.TokArrow || t.Tok.Kind == minimlx.TokStar {
			parts = append(parts, sepAfter(nl, prettyx.Text(" ")))
		}
	}
	return prettyx.Concat(parts...)
}

func (f *cstFormatter) formatLetDecl(topLevel bool) *prettyx.Doc {
	var head []*prettyx.Doc
	dl, nll := f.emitLeaf(f.next(), topLevel) // let
	head = append(head, dl, sepAfter(nll, prettyx.Text(" ")))
	if f.hasNext() && f.cur().Tok.Kind == minimlx.TokRec {
		dr, nlr := f.emitLeaf(f.next(), false)
		head = append(head, dr, sepAfter(nlr, prettyx.Text(" ")))
	}
	if f.hasNext() {
		dn, nln := f.emitLeaf(f.next(), false) // ident
		head = append(head, dn)
		if f.hasNext() && f.cur().Tok.Kind != minimlx.TokColon {
			head = append(head, sepAfter(nln, prettyx.Text(" ")))
		}
	}
	// params
	for f.hasNext() && f.cur().Tok.Kind != minimlx.TokEq && f.cur().Tok.Kind != minimlx.TokColon {
		pDoc, nlp := f.formatParam()
		head = append(head, pDoc, sepAfter(nlp, prettyx.Text(" ")))
	}
	// optional : type
	if f.hasNext() && f.cur().Tok.Kind == minimlx.TokColon {
		dc, nlc := f.emitLeaf(f.next(), false)
		head = append(head, prettyx.Text(" "), dc, sepAfter(nlc, prettyx.Text(" ")), f.formatTypeExpr(), prettyx.Text(" "))
	}
	if f.hasNext() && f.cur().Tok.Kind == minimlx.TokEq {
		de, nle := f.emitLeaf(f.next(), false)
		head = append(head, de)
		body := f.formatExpr()
		if !topLevel && f.hasNext() && f.cur().Tok.Kind == minimlx.TokIn {
			di, nli := f.emitLeaf(f.next(), false)
			inBody := f.formatExpr()
			return prettyx.Concat(
				prettyx.Group(prettyx.Concat(append(head, prettyx.Nest(2, prettyx.Concat(sepAfter(nle, prettyx.Line()), body)), sepAfter(false, prettyx.Line()), di)...)),
				sepAfter(nli, prettyx.Line()),
				inBody,
			)
		}
		if topLevel && f.hasNext() && f.cur().Tok.Kind == minimlx.TokIn {
			di, nli := f.emitLeaf(f.next(), false)
			inBody := f.formatExpr()
			return prettyx.Concat(
				prettyx.Group(prettyx.Concat(append(head, prettyx.Nest(2, prettyx.Concat(sepAfter(nle, prettyx.Line()), body)), prettyx.Line(), di)...)),
				sepAfter(nli, prettyx.Line()),
				inBody,
			)
		}
		return prettyx.Group(prettyx.Concat(append(head, prettyx.Nest(2, prettyx.Concat(sepAfter(nle, prettyx.Line()), body)))...))
	}
	return prettyx.Concat(head...)
}

func (f *cstFormatter) formatParam() (*prettyx.Doc, bool) {
	if f.cur().Tok.Kind == minimlx.TokLParen {
		var parts []*prettyx.Doc
		lp, nll := f.emitLeaf(f.next(), false)
		parts = append(parts, lp)
		if f.hasNext() && f.cur().Tok.Kind == minimlx.TokRParen {
			rp, nlr := f.emitLeaf(f.next(), false)
			parts = append(parts, sepAfter(nll, prettyx.Nil()), rp)
			return prettyx.Concat(parts...), nlr
		}
		// (x : t)
		for f.hasNext() && f.cur().Tok.Kind != minimlx.TokRParen {
			if f.cur().Tok.Kind == minimlx.TokColon {
				dc, nlc := f.emitLeaf(f.next(), false)
				parts = append(parts, prettyx.Text(" "), dc, sepAfter(nlc, prettyx.Text(" ")), f.formatTypeExpr())
				continue
			}
			d, _ := f.emitLeaf(f.next(), false)
			parts = append(parts, d)
		}
		if f.hasNext() && f.cur().Tok.Kind == minimlx.TokRParen {
			rp, nlr := f.emitLeaf(f.next(), false)
			parts = append(parts, rp)
			return prettyx.Concat(parts...), nlr
		}
		return prettyx.Concat(parts...), false
	}
	return f.emitLeaf(f.next(), false)
}

func (f *cstFormatter) formatExpr() *prettyx.Doc {
	if !f.hasNext() {
		return prettyx.Nil()
	}
	switch f.cur().Tok.Kind {
	case minimlx.TokLet:
		return f.formatLetDecl(false)
	case minimlx.TokFun:
		var parts []*prettyx.Doc
		df, nlf := f.emitLeaf(f.next(), false)
		parts = append(parts, df, sepAfter(nlf, prettyx.Text(" ")))
		for f.hasNext() && f.cur().Tok.Kind != minimlx.TokArrow {
			pd, nlp := f.formatParam()
			parts = append(parts, pd, sepAfter(nlp, prettyx.Text(" ")))
		}
		if f.hasNext() && f.cur().Tok.Kind == minimlx.TokArrow {
			da, nla := f.emitLeaf(f.next(), false)
			parts = append(parts, da)
			body := f.formatExpr()
			return prettyx.Group(prettyx.Concat(append(parts, prettyx.Nest(2, prettyx.Concat(sepAfter(nla, prettyx.Line()), body)))...))
		}
		return prettyx.Concat(parts...)
	case minimlx.TokIf:
		var parts []*prettyx.Doc
		di, nli := f.emitLeaf(f.next(), false)
		cond := f.formatExpr()
		parts = append(parts, di, sepAfter(nli, prettyx.Text(" ")), cond)
		if f.hasNext() && f.cur().Tok.Kind == minimlx.TokThen {
			dt, nlt := f.emitLeaf(f.next(), false)
			thenE := f.formatExpr()
			parts = append(parts, prettyx.Line(), dt, prettyx.Nest(2, prettyx.Concat(sepAfter(nlt, prettyx.Line()), thenE)))
		}
		if f.hasNext() && f.cur().Tok.Kind == minimlx.TokElse {
			de, nle := f.emitLeaf(f.next(), false)
			elseE := f.formatExpr()
			parts = append(parts, prettyx.Line(), de, prettyx.Nest(2, prettyx.Concat(sepAfter(nle, prettyx.Line()), elseE)))
		}
		return prettyx.Group(prettyx.Concat(parts...))
	case minimlx.TokMatch:
		var parts []*prettyx.Doc
		dm, nlm := f.emitLeaf(f.next(), false)
		scrut := f.formatExpr()
		parts = append(parts, dm, sepAfter(nlm, prettyx.Text(" ")), scrut)
		if f.hasNext() && f.cur().Tok.Kind == minimlx.TokWith {
			dw, nlw := f.emitLeaf(f.next(), false)
			parts = append(parts, prettyx.Text(" "), dw)
			if nlw {
				parts = append(parts, prettyx.Nil())
			}
		}
		if f.hasNext() && f.cur().Tok.Kind == minimlx.TokPipe {
			dp, nlp := f.emitLeaf(f.next(), false)
			parts = append(parts, prettyx.HardLine(), dp, sepAfter(nlp, prettyx.Text(" ")))
		} else {
			parts = append(parts, prettyx.HardLine(), prettyx.Text("| "))
		}
		for f.hasNext() {
			pat := f.formatPat()
			var arm []*prettyx.Doc
			arm = append(arm, pat)
			if f.hasNext() && f.cur().Tok.Kind == minimlx.TokArrow {
				da, nla := f.emitLeaf(f.next(), false)
				arm = append(arm, prettyx.Text(" "), da)
				body := f.formatExpr()
				arm = append(arm, prettyx.Nest(2, prettyx.Concat(sepAfter(nla, prettyx.Line()), body)))
			}
			parts = append(parts, prettyx.Group(prettyx.Concat(arm...)))
			if f.hasNext() && f.cur().Tok.Kind == minimlx.TokPipe {
				dp, nlp := f.emitLeaf(f.next(), false)
				parts = append(parts, prettyx.HardLine(), dp, sepAfter(nlp, prettyx.Text(" ")))
			} else {
				break
			}
		}
		return prettyx.Concat(parts...)
	default:
		return f.formatTupleExpr()
	}
}

func (f *cstFormatter) formatTupleExpr() *prettyx.Doc {
	first := f.formatBinExpr()
	if !f.hasNext() || f.cur().Tok.Kind != minimlx.TokComma {
		return first
	}
	items := []*prettyx.Doc{first}
	for f.hasNext() && f.cur().Tok.Kind == minimlx.TokComma {
		dc, nlc := f.emitLeaf(f.next(), false)
		items = append(items, dc, sepAfter(nlc, prettyx.Line()), f.formatBinExpr())
	}
	return prettyx.Group(prettyx.Concat(items...))
}

func isBinTok(k minimlx.TokKind) bool {
	switch k {
	case minimlx.TokOrOr, minimlx.TokAndAnd, minimlx.TokEq, minimlx.TokNeq,
		minimlx.TokLt, minimlx.TokLe, minimlx.TokGt, minimlx.TokGe,
		minimlx.TokCaret, minimlx.TokPlus, minimlx.TokMinus,
		minimlx.TokStar, minimlx.TokSlash, minimlx.TokPercent:
		return true
	}
	return false
}

func (f *cstFormatter) formatBinExpr() *prettyx.Doc {
	first := f.formatAppExpr()
	if !f.hasNext() || !isBinTok(f.cur().Tok.Kind) {
		return first
	}
	parts := []*prettyx.Doc{first}
	for f.hasNext() && isBinTok(f.cur().Tok.Kind) {
		op, nlo := f.emitLeaf(f.next(), false)
		rhs := f.formatAppExpr()
		parts = append(parts, prettyx.Text(" "), op, sepAfter(nlo, prettyx.Line()), rhs)
	}
	return prettyx.Group(prettyx.Concat(parts...))
}

func isCSTExprAtomStart(t minimlx.Token) bool {
	switch t.Kind {
	case minimlx.TokIdent, minimlx.TokUIdent, minimlx.TokInt, minimlx.TokString, minimlx.TokBool, minimlx.TokLParen, minimlx.TokLBrace:
		return true
	}
	return false
}

func (f *cstFormatter) formatAppExpr() *prettyx.Doc {
	if f.hasNext() && (f.cur().Tok.Kind == minimlx.TokMinus || f.cur().Tok.Kind == minimlx.TokNot) {
		u, nlu := f.emitLeaf(f.next(), false)
		needSpace := u != nil && f.cur().Tok.Kind != minimlx.TokLParen
		if f.toks[f.pos-1].Tok.Kind == minimlx.TokNot {
			needSpace = true
		}
		arg := f.formatAppExpr()
		if needSpace {
			return prettyx.Concat(u, sepAfter(nlu, prettyx.Text(" ")), arg)
		}
		return prettyx.Concat(u, arg)
	}
	first := f.formatPostfixExpr()
	if !f.hasNext() || !isCSTExprAtomStart(f.cur().Tok) {
		return first
	}
	parts := []*prettyx.Doc{first}
	for f.hasNext() && isCSTExprAtomStart(f.cur().Tok) {
		parts = append(parts, prettyx.Line(), f.formatPostfixExpr())
	}
	return prettyx.Group(prettyx.Concat(parts...))
}

func (f *cstFormatter) formatPostfixExpr() *prettyx.Doc {
	e := f.formatAtomExpr()
	for f.hasNext() && f.cur().Tok.Kind == minimlx.TokDot {
		dd, nld := f.emitLeaf(f.next(), false)
		if !f.hasNext() {
			e = prettyx.Concat(e, dd)
			break
		}
		fld, _ := f.emitLeaf(f.next(), false)
		e = prettyx.Concat(e, dd, sepAfter(nld, prettyx.Nil()), fld)
	}
	return e
}

func (f *cstFormatter) formatAtomExpr() *prettyx.Doc {
	if !f.hasNext() {
		return prettyx.Nil()
	}
	switch f.cur().Tok.Kind {
	case minimlx.TokLParen:
		lp, nll := f.emitLeaf(f.next(), false)
		if f.hasNext() && f.cur().Tok.Kind == minimlx.TokRParen {
			rp, _ := f.emitLeaf(f.next(), false)
			return prettyx.Concat(lp, sepAfter(nll, prettyx.Nil()), rp)
		}
		inner := f.formatExpr()
		var annDoc *prettyx.Doc = prettyx.Nil()
		if f.hasNext() && f.cur().Tok.Kind == minimlx.TokColon {
			dc, nlc := f.emitLeaf(f.next(), false)
			annDoc = prettyx.Concat(prettyx.Text(" "), dc, sepAfter(nlc, prettyx.Text(" ")), f.formatTypeExpr())
		}
		var rpDoc *prettyx.Doc = prettyx.Nil()
		if f.hasNext() && f.cur().Tok.Kind == minimlx.TokRParen {
			rpDoc, _ = f.emitLeaf(f.next(), false)
		}
		return prettyx.Group(prettyx.Concat(lp, sepAfter(nll, prettyx.SoftLine()), inner, annDoc, rpDoc))

	case minimlx.TokLBrace:
		var parts []*prettyx.Doc
		lb, nlb := f.emitLeaf(f.next(), false)
		parts = append(parts, lb, sepAfter(nlb, prettyx.Text(" ")))
		for f.hasNext() && f.cur().Tok.Kind != minimlx.TokRBrace {
			fn, nlf := f.emitLeaf(f.next(), false)
			parts = append(parts, fn)
			if f.hasNext() && f.cur().Tok.Kind == minimlx.TokEq {
				eq, nle := f.emitLeaf(f.next(), false)
				parts = append(parts, sepAfter(nlf, prettyx.Text(" ")), eq, sepAfter(nle, prettyx.Text(" ")), f.formatBinExpr())
			}
			if f.hasNext() && f.cur().Tok.Kind == minimlx.TokSemi {
				sm, nls := f.emitLeaf(f.next(), false)
				parts = append(parts, sm)
				if f.cur().Tok.Kind != minimlx.TokRBrace {
					parts = append(parts, sepAfter(nls, prettyx.Line()))
				} else {
					parts = append(parts, sepAfter(nls, prettyx.Text(" ")))
				}
			}
		}
		if f.hasNext() && f.cur().Tok.Kind == minimlx.TokRBrace {
			if len(parts) > 2 && parts[len(parts)-1] != prettyx.Text(" ") {
				parts = append(parts, prettyx.Text(" "))
			}
			rb, _ := f.emitLeaf(f.next(), false)
			parts = append(parts, rb)
		}
		return prettyx.Group(prettyx.Concat(parts...))

	default:
		d, _ := f.emitLeaf(f.next(), false)
		return d
	}
}

func (f *cstFormatter) formatPat() *prettyx.Doc {
	first := f.formatPatCtor()
	if !f.hasNext() || f.cur().Tok.Kind != minimlx.TokComma {
		return first
	}
	parts := []*prettyx.Doc{first}
	for f.hasNext() && f.cur().Tok.Kind == minimlx.TokComma {
		dc, nlc := f.emitLeaf(f.next(), false)
		parts = append(parts, dc, sepAfter(nlc, prettyx.Text(" ")), f.formatPatCtor())
	}
	return prettyx.Concat(parts...)
}

func isCSTPatAtomStart(t minimlx.Token) bool {
	switch t.Kind {
	case minimlx.TokUnder, minimlx.TokIdent, minimlx.TokUIdent, minimlx.TokInt, minimlx.TokBool, minimlx.TokString, minimlx.TokLParen, minimlx.TokLBrace:
		return true
	}
	return false
}

func (f *cstFormatter) formatPatCtor() *prettyx.Doc {
	if f.hasNext() && f.cur().Tok.Kind == minimlx.TokUIdent {
		ct, nl := f.emitLeaf(f.next(), false)
		var parts []*prettyx.Doc
		parts = append(parts, ct)
		if f.hasNext() && f.cur().Tok.Kind == minimlx.TokDot {
			dd, _ := f.emitLeaf(f.next(), false)
			parts = append(parts, dd)
			if f.hasNext() {
				ct2, nl2 := f.emitLeaf(f.next(), false)
				parts = append(parts, ct2)
				nl = nl2
			}
		}
		if f.hasNext() && isCSTPatAtomStart(f.cur().Tok) {
			parts = append(parts, sepAfter(nl, prettyx.Text(" ")), f.formatPatAtom())
		}
		return prettyx.Concat(parts...)
	}
	return f.formatPatAtom()
}

func (f *cstFormatter) formatPatAtom() *prettyx.Doc {
	if !f.hasNext() {
		return prettyx.Nil()
	}
	switch f.cur().Tok.Kind {
	case minimlx.TokLParen:
		lp, nll := f.emitLeaf(f.next(), false)
		if f.hasNext() && f.cur().Tok.Kind == minimlx.TokRParen {
			rp, _ := f.emitLeaf(f.next(), false)
			return prettyx.Concat(lp, sepAfter(nll, prettyx.Nil()), rp)
		}
		inner := f.formatPat()
		var rpDoc *prettyx.Doc = prettyx.Nil()
		if f.hasNext() && f.cur().Tok.Kind == minimlx.TokRParen {
			rpDoc, _ = f.emitLeaf(f.next(), false)
		}
		return prettyx.Concat(lp, sepAfter(nll, prettyx.Nil()), inner, rpDoc)
	case minimlx.TokLBrace:
		var parts []*prettyx.Doc
		lb, nlb := f.emitLeaf(f.next(), false)
		parts = append(parts, lb, sepAfter(nlb, prettyx.Text(" ")))
		for f.hasNext() && f.cur().Tok.Kind != minimlx.TokRBrace {
			fn, nlf := f.emitLeaf(f.next(), false)
			parts = append(parts, fn)
			if f.hasNext() && f.cur().Tok.Kind == minimlx.TokEq {
				eq, nle := f.emitLeaf(f.next(), false)
				parts = append(parts, sepAfter(nlf, prettyx.Text(" ")), eq, sepAfter(nle, prettyx.Text(" ")), f.formatPat())
			}
			if f.hasNext() && f.cur().Tok.Kind == minimlx.TokSemi {
				sm, nls := f.emitLeaf(f.next(), false)
				parts = append(parts, sm)
				if f.cur().Tok.Kind != minimlx.TokRBrace {
					parts = append(parts, sepAfter(nls, prettyx.Text(" ")))
				}
			}
		}
		if f.hasNext() && f.cur().Tok.Kind == minimlx.TokRBrace {
			rb, _ := f.emitLeaf(f.next(), false)
			parts = append(parts, prettyx.Text(" "), rb)
		}
		return prettyx.Concat(parts...)
	default:
		d, _ := f.emitLeaf(f.next(), false)
		return d
	}
}
