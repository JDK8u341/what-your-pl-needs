package sqlx

import (
	"strconv"
	"strings"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/diagx"
)

type tokKind uint8

const (
	tkEOF tokKind = iota
	tkIdent
	tkNumber
	tkString
	tkComma
	tkSemi
	tkDot
	tkLParen
	tkRParen
	tkPlus
	tkMinus
	tkStar
	tkSlash
	tkPercent
	tkEq
	tkNeq
	tkLt
	tkLe
	tkGt
	tkGe
	tkConcat
)

type token struct {
	kind   tokKind
	lexeme string
	upper  string
	offset int
}

// DiagError formats a SQL parse/bind error using #19 diagx.
type DiagError struct {
	Src     string
	Offset  int
	Message string
}

func (e *DiagError) Error() string {
	sf, err := diagx.NewSourceFile("<sql>", []byte(e.Src))
	if err != nil {
		return "sqlx: " + e.Message
	}
	off := e.Offset
	if off < 0 {
		off = 0
	}
	if off > len(e.Src) {
		off = len(e.Src)
	}
	coord := sf.ProjectOffset(off, 4)
	return "sqlx:<sql>:" + coreio.FormatIntDecimal(int64(coord.Line)) + ":" + coreio.FormatIntDecimal(int64(coord.CharCol)) + ": " + e.Message
}

// Scan the full SQL source, but keep only one statement's tokens alive.
// Semicolons in literals and comments are consumed by the lexer, not split
// by string operations. Offsets remain relative to the original source.
func lexSQLStatements(src string, emit func([]token) error) error {
	var toks []token
	i := 0
	n := len(src)
	for i < n {
		c := src[i]
		if c == ' ' || c == '\t' || c == '\r' || c == '\n' {
			i++
			continue
		}
		if c == '-' && i+1 < n && src[i+1] == '-' {
			i += 2
			for i < n && src[i] != '\n' {
				i++
			}
			continue
		}
		if c == '/' && i+1 < n && src[i+1] == '*' {
			start := i
			i += 2
			closed := false
			for i+1 < n {
				if src[i] == '*' && src[i+1] == '/' {
					i += 2
					closed = true
					break
				}
				i++
			}
			if !closed {
				return &DiagError{Src: src, Offset: start, Message: "unterminated block comment"}
			}
			continue
		}
		start := i
		switch c {
		case ',':
			toks = append(toks, token{kind: tkComma, lexeme: ",", offset: start})
			i++
		case ';':
			if err := emit(append(toks, token{kind: tkEOF, offset: start})); err != nil {
				return err
			}
			clear(toks)
			toks = toks[:0]
			i++
		case '.':
			toks = append(toks, token{kind: tkDot, lexeme: ".", offset: start})
			i++
		case '(':
			toks = append(toks, token{kind: tkLParen, lexeme: "(", offset: start})
			i++
		case ')':
			toks = append(toks, token{kind: tkRParen, lexeme: ")", offset: start})
			i++
		case '+':
			toks = append(toks, token{kind: tkPlus, lexeme: "+", offset: start})
			i++
		case '-':
			toks = append(toks, token{kind: tkMinus, lexeme: "-", offset: start})
			i++
		case '*':
			toks = append(toks, token{kind: tkStar, lexeme: "*", offset: start})
			i++
		case '/':
			toks = append(toks, token{kind: tkSlash, lexeme: "/", offset: start})
			i++
		case '%':
			toks = append(toks, token{kind: tkPercent, lexeme: "%", offset: start})
			i++
		case '=':
			toks = append(toks, token{kind: tkEq, lexeme: "=", offset: start})
			i++
		case '!':
			if i+1 < n && src[i+1] == '=' {
				toks = append(toks, token{kind: tkNeq, lexeme: "!=", offset: start})
				i += 2
			} else {
				return &DiagError{Src: src, Offset: start, Message: "unexpected '!'"}
			}
		case '<':
			if i+1 < n && src[i+1] == '=' {
				toks = append(toks, token{kind: tkLe, lexeme: "<=", offset: start})
				i += 2
			} else if i+1 < n && src[i+1] == '>' {
				toks = append(toks, token{kind: tkNeq, lexeme: "<>", offset: start})
				i += 2
			} else {
				toks = append(toks, token{kind: tkLt, lexeme: "<", offset: start})
				i++
			}
		case '>':
			if i+1 < n && src[i+1] == '=' {
				toks = append(toks, token{kind: tkGe, lexeme: ">=", offset: start})
				i += 2
			} else {
				toks = append(toks, token{kind: tkGt, lexeme: ">", offset: start})
				i++
			}
		case '|':
			if i+1 < n && src[i+1] == '|' {
				toks = append(toks, token{kind: tkConcat, lexeme: "||", offset: start})
				i += 2
			} else {
				return &DiagError{Src: src, Offset: start, Message: "unexpected '|'"}
			}
		case '\'':
			i++
			var sb strings.Builder
			closed := false
			for i < n {
				if src[i] == '\'' {
					if i+1 < n && src[i+1] == '\'' {
						sb.WriteByte('\'')
						i += 2
						continue
					}
					i++
					closed = true
					break
				}
				sb.WriteByte(src[i])
				i++
			}
			if !closed {
				return &DiagError{Src: src, Offset: start, Message: "unterminated string literal"}
			}
			toks = append(toks, token{kind: tkString, lexeme: sb.String(), offset: start})
		case '"':
			i++
			var sb strings.Builder
			closed := false
			for i < n {
				if src[i] == '"' {
					i++
					closed = true
					break
				}
				sb.WriteByte(src[i])
				i++
			}
			if !closed {
				return &DiagError{Src: src, Offset: start, Message: "unterminated quoted identifier"}
			}
			id := sb.String()
			toks = append(toks, token{kind: tkIdent, lexeme: id, upper: strings.ToUpper(id), offset: start})
		default:
			if c >= '0' && c <= '9' {
				for i < n && src[i] >= '0' && src[i] <= '9' {
					i++
				}
				if i < n && src[i] == '.' && i+1 < n && src[i+1] >= '0' && src[i+1] <= '9' {
					i++
					for i < n && src[i] >= '0' && src[i] <= '9' {
						i++
					}
				}
				if i < n && (src[i] == 'e' || src[i] == 'E') {
					i++
					if i < n && (src[i] == '+' || src[i] == '-') {
						i++
					}
					if i >= n || src[i] < '0' || src[i] > '9' {
						return &DiagError{Src: src, Offset: start, Message: "invalid exponent in number"}
					}
					for i < n && src[i] >= '0' && src[i] <= '9' {
						i++
					}
				}
				toks = append(toks, token{kind: tkNumber, lexeme: src[start:i], offset: start})
			} else if isIdentStart(c) {
				for i < n && isIdentCont(src[i]) {
					i++
				}
				id := src[start:i]
				toks = append(toks, token{kind: tkIdent, lexeme: id, upper: strings.ToUpper(id), offset: start})
			} else {
				return &DiagError{Src: src, Offset: start, Message: "unexpected character: " + string(c)}
			}
		}
	}
	toks = append(toks, token{kind: tkEOF, offset: n})
	return emit(toks)
}

func isIdentStart(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
}

func isIdentCont(c byte) bool {
	return isIdentStart(c) || (c >= '0' && c <= '9')
}

// Parser parses semicolon-separated SQL statements.
type Parser struct {
	src  string
	toks []token
	pos  int
}

// ParseAll parses one or more SQL statements separated by ';'.
func ParseAll(src string) ([]Stmt, error) {
	var stmts []Stmt
	err := lexSQLStatements(src, func(toks []token) error {
		p := &Parser{src: src, toks: toks}
		if p.peek().kind == tkEOF {
			return nil
		}
		st, err := p.parseStmt()
		if err != nil {
			return err
		}
		if p.peek().kind != tkEOF {
			return p.errAt(p.peek(), "expected ';' or EOF after statement")
		}
		stmts = append(stmts, st)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return stmts, nil
}

func (p *Parser) peek() token {
	if p.pos >= len(p.toks) {
		return token{kind: tkEOF, offset: len(p.src)}
	}
	return p.toks[p.pos]
}

func (p *Parser) peekN(n int) token {
	if p.pos+n >= len(p.toks) {
		return token{kind: tkEOF, offset: len(p.src)}
	}
	return p.toks[p.pos+n]
}

func (p *Parser) next() token {
	t := p.peek()
	if p.pos < len(p.toks) {
		p.pos++
	}
	return t
}

func (p *Parser) errAt(t token, msg string) error {
	return &DiagError{Src: p.src, Offset: t.offset, Message: msg}
}

func (p *Parser) matchKW(kw string) bool {
	t := p.peek()
	if t.kind == tkIdent && t.upper == kw {
		p.next()
		return true
	}
	return false
}

func (p *Parser) isKW(kw string) bool {
	t := p.peek()
	return t.kind == tkIdent && t.upper == kw
}

func (p *Parser) expectKW(kw string) error {
	t := p.peek()
	if t.kind == tkIdent && t.upper == kw {
		p.next()
		return nil
	}
	return p.errAt(t, "expected keyword "+kw)
}

func (p *Parser) expectIdent() (string, error) {
	t := p.peek()
	if t.kind != tkIdent {
		return "", p.errAt(t, "expected identifier")
	}
	p.next()
	return t.lexeme, nil
}

func (p *Parser) expectKind(k tokKind, desc string) (token, error) {
	t := p.peek()
	if t.kind != k {
		return token{}, p.errAt(t, "expected "+desc)
	}
	p.next()
	return t, nil
}

func (p *Parser) parseStmt() (Stmt, error) {
	t := p.peek()
	if t.kind != tkIdent {
		return nil, p.errAt(t, "expected SQL statement keyword")
	}
	switch t.upper {
	case "CREATE":
		return p.parseCreate()
	case "DROP":
		return p.parseDrop()
	case "INSERT":
		return p.parseInsert()
	case "UPDATE":
		return p.parseUpdate()
	case "DELETE":
		return p.parseDelete()
	case "SELECT":
		return p.parseSelect()
	default:
		return nil, p.errAt(t, "unsupported SQL statement: "+t.lexeme)
	}
}

func (p *Parser) parseCreate() (Stmt, error) {
	p.next() // CREATE
	if p.matchKW("TABLE") {
		ine := false
		if p.matchKW("IF") {
			if err := p.expectKW("NOT"); err != nil {
				return nil, err
			}
			if err := p.expectKW("EXISTS"); err != nil {
				return nil, err
			}
			ine = true
		}
		tname, err := p.expectIdent()
		if err != nil {
			return nil, err
		}
		if _, err := p.expectKind(tkLParen, "'('"); err != nil {
			return nil, err
		}
		var cols []ColumnDef
		for {
			cname, err := p.expectIdent()
			if err != nil {
				return nil, err
			}
			ctypeTok := p.peek()
			if ctypeTok.kind != tkIdent {
				return nil, p.errAt(ctypeTok, "expected column type")
			}
			p.next()
			ct, err := ParseColType(ctypeTok.upper)
			if err != nil {
				return nil, p.errAt(ctypeTok, err.Error())
			}
			if p.peek().kind == tkLParen {
				// Optional precision like VARCHAR(255)
				p.next()
				for p.peek().kind != tkRParen && p.peek().kind != tkEOF {
					p.next()
				}
				if _, err := p.expectKind(tkRParen, "')'"); err != nil {
					return nil, err
				}
			}
			cd := ColumnDef{Name: cname, Type: ct}
			for {
				if p.matchKW("PRIMARY") {
					if err := p.expectKW("KEY"); err != nil {
						return nil, err
					}
					cd.PrimaryKey = true
					cd.NotNull = true
				} else if p.matchKW("NOT") {
					if err := p.expectKW("NULL"); err != nil {
						return nil, err
					}
					cd.NotNull = true
				} else if p.matchKW("NULL") {
					// nullable
				} else {
					break
				}
			}
			cols = append(cols, cd)
			if p.peek().kind == tkComma {
				p.next()
				continue
			}
			break
		}
		if _, err := p.expectKind(tkRParen, "')'"); err != nil {
			return nil, err
		}
		return &CreateTableStmt{IfNotExists: ine, Table: tname, Columns: cols}, nil
	}
	unique := p.matchKW("UNIQUE")
	if p.matchKW("INDEX") {
		ine := false
		if p.matchKW("IF") {
			if err := p.expectKW("NOT"); err != nil {
				return nil, err
			}
			if err := p.expectKW("EXISTS"); err != nil {
				return nil, err
			}
			ine = true
		}
		iname, err := p.expectIdent()
		if err != nil {
			return nil, err
		}
		if err := p.expectKW("ON"); err != nil {
			return nil, err
		}
		tname, err := p.expectIdent()
		if err != nil {
			return nil, err
		}
		if _, err := p.expectKind(tkLParen, "'('"); err != nil {
			return nil, err
		}
		cname, err := p.expectIdent()
		if err != nil {
			return nil, err
		}
		if _, err := p.expectKind(tkRParen, "')'"); err != nil {
			return nil, err
		}
		return &CreateIndexStmt{IfNotExists: ine, Unique: unique, IndexName: iname, Table: tname, Column: cname}, nil
	}
	return nil, p.errAt(p.peek(), "expected TABLE or INDEX after CREATE")
}

func (p *Parser) parseDrop() (Stmt, error) {
	p.next()
	if err := p.expectKW("TABLE"); err != nil {
		return nil, err
	}
	ie := false
	if p.matchKW("IF") {
		if err := p.expectKW("EXISTS"); err != nil {
			return nil, err
		}
		ie = true
	}
	tname, err := p.expectIdent()
	if err != nil {
		return nil, err
	}
	return &DropTableStmt{IfExists: ie, Table: tname}, nil
}

func (p *Parser) parseInsert() (Stmt, error) {
	p.next()
	if err := p.expectKW("INTO"); err != nil {
		return nil, err
	}
	tname, err := p.expectIdent()
	if err != nil {
		return nil, err
	}
	var cols []string
	if p.peek().kind == tkLParen {
		p.next()
		for {
			c, err := p.expectIdent()
			if err != nil {
				return nil, err
			}
			cols = append(cols, c)
			if p.peek().kind == tkComma {
				p.next()
				continue
			}
			break
		}
		if _, err := p.expectKind(tkRParen, "')'"); err != nil {
			return nil, err
		}
	}
	if err := p.expectKW("VALUES"); err != nil {
		return nil, err
	}
	var rows [][]Expr
	for {
		if _, err := p.expectKind(tkLParen, "'('"); err != nil {
			return nil, err
		}
		var vals []Expr
		for {
			e, err := p.parseExpr()
			if err != nil {
				return nil, err
			}
			vals = append(vals, e)
			if p.peek().kind == tkComma {
				p.next()
				continue
			}
			break
		}
		if _, err := p.expectKind(tkRParen, "')'"); err != nil {
			return nil, err
		}
		rows = append(rows, vals)
		if p.peek().kind == tkComma {
			p.next()
			continue
		}
		break
	}
	return &InsertStmt{Table: tname, Columns: cols, Rows: rows}, nil
}

func (p *Parser) parseUpdate() (Stmt, error) {
	p.next()
	tname, err := p.expectIdent()
	if err != nil {
		return nil, err
	}
	if err := p.expectKW("SET"); err != nil {
		return nil, err
	}
	var sets []Assignment
	for {
		col, err := p.expectIdent()
		if err != nil {
			return nil, err
		}
		if _, err := p.expectKind(tkEq, "'='"); err != nil {
			return nil, err
		}
		val, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		sets = append(sets, Assignment{Col: col, Expr: val})
		if p.peek().kind == tkComma {
			p.next()
			continue
		}
		break
	}
	var where Expr
	if p.matchKW("WHERE") {
		where, err = p.parseExpr()
		if err != nil {
			return nil, err
		}
	}
	return &UpdateStmt{Table: tname, Sets: sets, Where: where}, nil
}

func (p *Parser) parseDelete() (Stmt, error) {
	p.next()
	if err := p.expectKW("FROM"); err != nil {
		return nil, err
	}
	tname, err := p.expectIdent()
	if err != nil {
		return nil, err
	}
	var where Expr
	if p.matchKW("WHERE") {
		where, err = p.parseExpr()
		if err != nil {
			return nil, err
		}
	}
	return &DeleteStmt{Table: tname, Where: where}, nil
}

func isClauseKeyword(upper string) bool {
	switch upper {
	case "FROM", "WHERE", "GROUP", "HAVING", "ORDER", "LIMIT", "OFFSET", "ON", "JOIN", "INNER", "LEFT", "UNION":
		return true
	}
	return false
}

func (p *Parser) parseSelect() (*SelectStmt, error) {
	if err := p.expectKW("SELECT"); err != nil {
		return nil, err
	}
	st := &SelectStmt{}
	if p.matchKW("DISTINCT") {
		st.Distinct = true
	}
	for {
		if p.peek().kind == tkStar {
			p.next()
			st.Items = append(st.Items, SelectItem{Star: true})
		} else if p.peek().kind == tkIdent && p.peekN(1).kind == tkDot && p.peekN(2).kind == tkStar {
			tbl := p.next().lexeme
			p.next()
			p.next()
			st.Items = append(st.Items, SelectItem{Star: true, TableStar: tbl})
		} else {
			e, err := p.parseExpr()
			if err != nil {
				return nil, err
			}
			alias := ""
			if p.matchKW("AS") {
				alias, err = p.expectIdent()
				if err != nil {
					return nil, err
				}
			} else if p.peek().kind == tkIdent && !isClauseKeyword(p.peek().upper) {
				alias = p.next().lexeme
			}
			st.Items = append(st.Items, SelectItem{Expr: e, Alias: alias})
		}
		if p.peek().kind == tkComma {
			p.next()
			continue
		}
		break
	}

	if p.matchKW("FROM") {
		tr, err := p.parseTableRef()
		if err != nil {
			return nil, err
		}
		st.From = &tr
		for {
			if p.peek().kind == tkComma {
				p.next()
				rhs, err := p.parseTableRef()
				if err != nil {
					return nil, err
				}
				st.Joins = append(st.Joins, JoinClause{Type: JoinInner, Right: rhs})
				continue
			}
			jt := JoinInner
			hasJoin := false
			if p.matchKW("INNER") {
				if err := p.expectKW("JOIN"); err != nil {
					return nil, err
				}
				jt = JoinInner
				hasJoin = true
			} else if p.matchKW("LEFT") {
				_ = p.matchKW("OUTER")
				if err := p.expectKW("JOIN"); err != nil {
					return nil, err
				}
				jt = JoinLeft
				hasJoin = true
			} else if p.matchKW("JOIN") {
				jt = JoinInner
				hasJoin = true
			}
			if !hasJoin {
				break
			}
			rhs, err := p.parseTableRef()
			if err != nil {
				return nil, err
			}
			var onExpr Expr
			if p.matchKW("ON") {
				onExpr, err = p.parseExpr()
				if err != nil {
					return nil, err
				}
			}
			st.Joins = append(st.Joins, JoinClause{Type: jt, Right: rhs, On: onExpr})
		}
	}

	if p.matchKW("WHERE") {
		w, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		st.Where = w
	}

	if p.matchKW("GROUP") {
		if err := p.expectKW("BY"); err != nil {
			return nil, err
		}
		for {
			e, err := p.parseExpr()
			if err != nil {
				return nil, err
			}
			st.GroupBy = append(st.GroupBy, e)
			if p.peek().kind == tkComma {
				p.next()
				continue
			}
			break
		}
	}

	if p.matchKW("HAVING") {
		h, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		st.Having = h
	}

	if p.matchKW("ORDER") {
		if err := p.expectKW("BY"); err != nil {
			return nil, err
		}
		for {
			e, err := p.parseExpr()
			if err != nil {
				return nil, err
			}
			desc := false
			if p.matchKW("DESC") {
				desc = true
			} else {
				_ = p.matchKW("ASC")
			}
			st.OrderBy = append(st.OrderBy, OrderItem{Expr: e, Desc: desc})
			if p.peek().kind == tkComma {
				p.next()
				continue
			}
			break
		}
	}

	if p.matchKW("LIMIT") {
		nt := p.peek()
		if nt.kind != tkNumber {
			return nil, p.errAt(nt, "expected integer after LIMIT")
		}
		p.next()
		lim, ok := coreio.ParseInt64(nt.lexeme)
		if !ok || lim < 0 {
			return nil, p.errAt(nt, "invalid LIMIT value")
		}
		st.HasLimit = true
		st.Limit = lim
		if p.matchKW("OFFSET") {
			ot := p.peek()
			if ot.kind != tkNumber {
				return nil, p.errAt(ot, "expected integer after OFFSET")
			}
			p.next()
			off, ok := coreio.ParseInt64(ot.lexeme)
			if !ok || off < 0 {
				return nil, p.errAt(ot, "invalid OFFSET value")
			}
			st.Offset = off
		}
	}
	return st, nil
}

func (p *Parser) parseTableRef() (TableRef, error) {
	if p.peek().kind == tkLParen {
		p.next()
		sub, err := p.parseSelect()
		if err != nil {
			return TableRef{}, err
		}
		if _, err := p.expectKind(tkRParen, "')'"); err != nil {
			return TableRef{}, err
		}
		alias := ""
		if p.matchKW("AS") {
			alias, err = p.expectIdent()
			if err != nil {
				return TableRef{}, err
			}
		} else if p.peek().kind == tkIdent && !isClauseKeyword(p.peek().upper) {
			alias = p.next().lexeme
		}
		return TableRef{Subquery: sub, Alias: alias}, nil
	}
	name, err := p.expectIdent()
	if err != nil {
		return TableRef{}, err
	}
	alias := ""
	if p.matchKW("AS") {
		alias, err = p.expectIdent()
		if err != nil {
			return TableRef{}, err
		}
	} else if p.peek().kind == tkIdent && !isClauseKeyword(p.peek().upper) {
		alias = p.next().lexeme
	}
	return TableRef{Table: name, Alias: alias}, nil
}

// ---------- Expressions ----------

func (p *Parser) parseExpr() (Expr, error) {
	return p.parseOr()
}

func (p *Parser) parseOr() (Expr, error) {
	left, err := p.parseAnd()
	if err != nil {
		return nil, err
	}
	for p.matchKW("OR") {
		right, err := p.parseAnd()
		if err != nil {
			return nil, err
		}
		left = &BinaryExpr{Op: "OR", Left: left, Right: right}
	}
	return left, nil
}

func (p *Parser) parseAnd() (Expr, error) {
	left, err := p.parseNot()
	if err != nil {
		return nil, err
	}
	for p.matchKW("AND") {
		right, err := p.parseNot()
		if err != nil {
			return nil, err
		}
		left = &BinaryExpr{Op: "AND", Left: left, Right: right}
	}
	return left, nil
}

func (p *Parser) parseNot() (Expr, error) {
	if p.matchKW("NOT") {
		if p.matchKW("EXISTS") {
			if _, err := p.expectKind(tkLParen, "'('"); err != nil {
				return nil, err
			}
			sub, err := p.parseSelect()
			if err != nil {
				return nil, err
			}
			if _, err := p.expectKind(tkRParen, "')'"); err != nil {
				return nil, err
			}
			return &ExistsExpr{Select: sub, Not: true}, nil
		}
		sub, err := p.parseNot()
		if err != nil {
			return nil, err
		}
		return &UnaryExpr{Op: "NOT", Expr: sub}, nil
	}
	return p.parseCmp()
}

func (p *Parser) parseCmp() (Expr, error) {
	left, err := p.parseAdd()
	if err != nil {
		return nil, err
	}
	for {
		if p.matchKW("IS") {
			not := p.matchKW("NOT")
			if err := p.expectKW("NULL"); err != nil {
				return nil, err
			}
			left = &IsNullExpr{Expr: left, Not: not}
			continue
		}
		not := false
		if p.isKW("NOT") {
			n2 := p.peekN(1)
			if n2.kind == tkIdent && (n2.upper == "IN" || n2.upper == "BETWEEN" || n2.upper == "LIKE") {
				p.next()
				not = true
			}
		}
		if p.matchKW("IN") {
			if _, err := p.expectKind(tkLParen, "'('"); err != nil {
				return nil, err
			}
			if p.isKW("SELECT") {
				sub, err := p.parseSelect()
				if err != nil {
					return nil, err
				}
				if _, err := p.expectKind(tkRParen, "')'"); err != nil {
					return nil, err
				}
				left = &InListExpr{Expr: left, Subq: sub, Not: not}
			} else {
				var items []Expr
				if p.peek().kind != tkRParen {
					for {
						e, err := p.parseExpr()
						if err != nil {
							return nil, err
						}
						items = append(items, e)
						if p.peek().kind == tkComma {
							p.next()
							continue
						}
						break
					}
				}
				if _, err := p.expectKind(tkRParen, "')'"); err != nil {
					return nil, err
				}
				left = &InListExpr{Expr: left, List: items, Not: not}
			}
			continue
		}
		if p.matchKW("BETWEEN") {
			lo, err := p.parseAdd()
			if err != nil {
				return nil, err
			}
			if err := p.expectKW("AND"); err != nil {
				return nil, err
			}
			hi, err := p.parseAdd()
			if err != nil {
				return nil, err
			}
			left = &BetweenExpr{Expr: left, Lo: lo, Hi: hi, Not: not}
			continue
		}
		if p.matchKW("LIKE") {
			pat, err := p.parseAdd()
			if err != nil {
				return nil, err
			}
			left = &LikeExpr{Expr: left, Pattern: pat, Not: not}
			continue
		}
		if not {
			return nil, p.errAt(p.peek(), "unexpected NOT")
		}

		var op string
		switch p.peek().kind {
		case tkEq:
			op = "="
		case tkNeq:
			op = "!="
		case tkLt:
			op = "<"
		case tkLe:
			op = "<="
		case tkGt:
			op = ">"
		case tkGe:
			op = ">="
		}
		if op == "" {
			break
		}
		p.next()
		right, err := p.parseAdd()
		if err != nil {
			return nil, err
		}
		left = &BinaryExpr{Op: op, Left: left, Right: right}
	}
	return left, nil
}

func (p *Parser) parseAdd() (Expr, error) {
	left, err := p.parseMul()
	if err != nil {
		return nil, err
	}
	for {
		k := p.peek().kind
		if k != tkPlus && k != tkMinus && k != tkConcat {
			break
		}
		op := p.next().lexeme
		right, err := p.parseMul()
		if err != nil {
			return nil, err
		}
		left = &BinaryExpr{Op: op, Left: left, Right: right}
	}
	return left, nil
}

func (p *Parser) parseMul() (Expr, error) {
	left, err := p.parseUnary()
	if err != nil {
		return nil, err
	}
	for {
		k := p.peek().kind
		if k != tkStar && k != tkSlash && k != tkPercent {
			break
		}
		op := p.next().lexeme
		right, err := p.parseUnary()
		if err != nil {
			return nil, err
		}
		left = &BinaryExpr{Op: op, Left: left, Right: right}
	}
	return left, nil
}

func (p *Parser) parseUnary() (Expr, error) {
	if p.peek().kind == tkMinus {
		p.next()
		sub, err := p.parseUnary()
		if err != nil {
			return nil, err
		}
		return &UnaryExpr{Op: "-", Expr: sub}, nil
	}
	if p.peek().kind == tkPlus {
		p.next()
		return p.parseUnary()
	}
	return p.parsePrimary()
}

func (p *Parser) parsePrimary() (Expr, error) {
	t := p.peek()
	switch t.kind {
	case tkNumber:
		p.next()
		if strings.ContainsAny(t.lexeme, ".eE") {
			f, err := strconv.ParseFloat(t.lexeme, 64)
			if err != nil {
				return nil, p.errAt(t, "invalid float literal")
			}
			return &LiteralExpr{Val: RealVal(f)}, nil
		}
		i64, ok := coreio.ParseInt64(t.lexeme)
		if !ok {
			f, err := strconv.ParseFloat(t.lexeme, 64)
			if err != nil {
				return nil, p.errAt(t, "invalid number literal")
			}
			return &LiteralExpr{Val: RealVal(f)}, nil
		}
		return &LiteralExpr{Val: IntVal(i64)}, nil
	case tkString:
		p.next()
		return &LiteralExpr{Val: TextVal(t.lexeme)}, nil
	case tkLParen:
		p.next()
		if p.isKW("SELECT") {
			sub, err := p.parseSelect()
			if err != nil {
				return nil, err
			}
			if _, err := p.expectKind(tkRParen, "')'"); err != nil {
				return nil, err
			}
			return &SubqueryExpr{Select: sub}, nil
		}
		e, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		if _, err := p.expectKind(tkRParen, "')'"); err != nil {
			return nil, err
		}
		return e, nil
	case tkIdent:
		switch t.upper {
		case "NULL":
			p.next()
			return &LiteralExpr{Val: NullVal()}, nil
		case "TRUE":
			p.next()
			return &LiteralExpr{Val: BoolVal(true)}, nil
		case "FALSE":
			p.next()
			return &LiteralExpr{Val: BoolVal(false)}, nil
		case "EXISTS":
			p.next()
			if _, err := p.expectKind(tkLParen, "'('"); err != nil {
				return nil, err
			}
			sub, err := p.parseSelect()
			if err != nil {
				return nil, err
			}
			if _, err := p.expectKind(tkRParen, "')'"); err != nil {
				return nil, err
			}
			return &ExistsExpr{Select: sub, Not: false}, nil
		case "CASE":
			p.next()
			var ce CaseExpr
			if !p.isKW("WHEN") {
				op, err := p.parseExpr()
				if err != nil {
					return nil, err
				}
				ce.Operand = op
			}
			for p.matchKW("WHEN") {
				w, err := p.parseExpr()
				if err != nil {
					return nil, err
				}
				if err := p.expectKW("THEN"); err != nil {
					return nil, err
				}
				th, err := p.parseExpr()
				if err != nil {
					return nil, err
				}
				ce.Whens = append(ce.Whens, CaseWhen{When: w, Then: th})
			}
			if len(ce.Whens) == 0 {
				return nil, p.errAt(p.peek(), "CASE requires at least one WHEN")
			}
			if p.matchKW("ELSE") {
				el, err := p.parseExpr()
				if err != nil {
					return nil, err
				}
				ce.Else = el
			}
			if err := p.expectKW("END"); err != nil {
				return nil, err
			}
			return &ce, nil
		}
		p.next()
		if p.peek().kind == tkLParen {
			p.next()
			call := &CallExpr{Name: t.upper}
			if p.peek().kind == tkStar {
				p.next()
				call.Star = true
			} else if p.peek().kind != tkRParen {
				if p.matchKW("DISTINCT") {
					call.Distinct = true
				}
				for {
					a, err := p.parseExpr()
					if err != nil {
						return nil, err
					}
					call.Args = append(call.Args, a)
					if p.peek().kind == tkComma {
						p.next()
						continue
					}
					break
				}
			}
			if _, err := p.expectKind(tkRParen, "')'"); err != nil {
				return nil, err
			}
			return call, nil
		}
		if p.peek().kind == tkDot {
			p.next()
			colTok, err := p.expectIdent()
			if err != nil {
				return nil, err
			}
			return &ColRefExpr{Table: t.lexeme, Col: colTok}, nil
		}
		return &ColRefExpr{Col: t.lexeme}, nil
	default:
		return nil, p.errAt(t, "unexpected token in expression")
	}
}
