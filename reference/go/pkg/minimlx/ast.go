package minimlx

import (
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jpathx"
)

var _ = jpathx.Compile

// ByteSpan records a [Start, End) byte range in a source buffer.
type ByteSpan struct {
	Start int
	End   int
}

// TokKind identifies a MiniML lexical token.
type TokKind uint8

const (
	TokEOF TokKind = iota
	TokIdent
	TokUIdent
	TokTypeVar // 'a
	TokInt
	TokString
	TokBool

	// Keywords
	TokType
	TokLet
	TokRec
	TokIn
	TokFun
	TokIf
	TokThen
	TokElse
	TokMatch
	TokWith
	TokModule
	TokStruct
	TokEnd
	TokOpen
	TokOf
	TokNot

	// Punctuation & Operators
	TokLParen
	TokRParen
	TokLBrace
	TokRBrace
	TokComma
	TokSemi
	TokColon
	TokDot
	TokPipe
	TokArrow    // ->
	TokEq       // =
	TokNeq      // <>
	TokLt       // <
	TokLe       // <=
	TokGt       // >
	TokGe       // >=
	TokPlus     // +
	TokMinus    // -
	TokStar     // *
	TokSlash    // /
	TokPercent  // %
	TokCaret    // ^
	TokAndAnd   // &&
	TokOrOr     // ||
	TokUnder    // _
)

// Token represents a lexed MiniML token.
type Token struct {
	Kind TokKind
	Text string
	Span ByteSpan
}

// Program is the root AST node.
type Program struct {
	Decls []Decl
	Expr  Expr // optional trailing expression
}

// Decl represents a top-level or module-level declaration.
type Decl interface {
	declNode()
	DeclSpan() ByteSpan
}

// TypeDecl: `type 'a list = Nil | Cons of 'a * 'a list` or record or alias.
type TypeDecl struct {
	Params []string
	Name   string
	RHS    TypeRHS
	Span   ByteSpan
}

func (*TypeDecl) declNode()          {}
func (d *TypeDecl) DeclSpan() ByteSpan { return d.Span }

// TypeRHS represents the right-hand side of a `type` declaration.
type TypeRHS interface {
	typeRHSNode()
}

type CtorDecl struct {
	Name string
	Arg  TypeExpr // nil if nullary
	Span ByteSpan
}

type VariantRHS struct {
	Ctors []CtorDecl
}

func (*VariantRHS) typeRHSNode() {}

type FieldDecl struct {
	Name string
	Type TypeExpr
	Span ByteSpan
}

type RecordRHS struct {
	Fields []FieldDecl
}

func (*RecordRHS) typeRHSNode() {}

type AliasRHS struct {
	Type TypeExpr
}

func (*AliasRHS) typeRHSNode() {}

// LetDecl: `let [rec] name param* [: type] = expr`
type LetDecl struct {
	Rec    bool
	Name   string
	Params []Param
	RetAnn TypeExpr
	Body   Expr
	Span   ByteSpan
}

func (*LetDecl) declNode()          {}
func (d *LetDecl) DeclSpan() ByteSpan { return d.Span }

// ModuleDecl: `module Name = struct decl* end`
type ModuleDecl struct {
	Name  string
	Decls []Decl
	Span  ByteSpan
}

func (*ModuleDecl) declNode()          {}
func (d *ModuleDecl) DeclSpan() ByteSpan { return d.Span }

// OpenDecl: `open Name`
type OpenDecl struct {
	Name string
	Span ByteSpan
}

func (*OpenDecl) declNode()          {}
func (d *OpenDecl) DeclSpan() ByteSpan { return d.Span }

// Param represents a function parameter `x` or `(x : t)` or `()`.
type Param struct {
	Name   string
	IsUnit bool
	Ann    TypeExpr
	Span   ByteSpan
}

// TypeExpr represents a syntactic type annotation.
type TypeExpr interface {
	typeExprNode()
	TypeSpan() ByteSpan
}

type TVarExpr struct {
	Name string
	Span ByteSpan
}

func (*TVarExpr) typeExprNode()      {}
func (t *TVarExpr) TypeSpan() ByteSpan { return t.Span }

type TNameExpr struct {
	ModPath []string
	Name    string
	Args    []TypeExpr
	Span    ByteSpan
}

func (*TNameExpr) typeExprNode()      {}
func (t *TNameExpr) TypeSpan() ByteSpan { return t.Span }

type TArrowExpr struct {
	From TypeExpr
	To   TypeExpr
	Span ByteSpan
}

func (*TArrowExpr) typeExprNode()      {}
func (t *TArrowExpr) TypeSpan() ByteSpan { return t.Span }

type TTupleExpr struct {
	Elems []TypeExpr
	Span  ByteSpan
}

func (*TTupleExpr) typeExprNode()      {}
func (t *TTupleExpr) TypeSpan() ByteSpan { return t.Span }

// Expr represents a MiniML expression.
type Expr interface {
	exprNode()
	ExprSpan() ByteSpan
}

type UnitExpr struct{ Span ByteSpan }
type IntLitExpr struct {
	Value int64
	Span  ByteSpan
}
type BoolLitExpr struct {
	Value bool
	Span  ByteSpan
}
type StringLitExpr struct {
	Value string
	Span  ByteSpan
}
type VarExpr struct {
	Name string
	Span ByteSpan
}
type QualExpr struct {
	Mod  string
	Name string
	Span ByteSpan
}
type FieldExpr struct {
	Recv  Expr
	Field string
	Span  ByteSpan
}
type CtorExpr struct {
	Mod  string
	Name string
	Arg  Expr // nil if nullary
	Span ByteSpan
}
type TupleExpr struct {
	Elems []Expr
	Span  ByteSpan
}
type RecordFieldInit struct {
	Name string
	Val  Expr
	Span ByteSpan
}
type RecordExpr struct {
	Fields []RecordFieldInit
	Span   ByteSpan
}
type FunExpr struct {
	Params []Param
	Body   Expr
	Span   ByteSpan
}
type AppExpr struct {
	Fn   Expr
	Arg  Expr
	Span ByteSpan
}
type UnExpr struct {
	Op   string
	Arg  Expr
	Span ByteSpan
}
type BinExpr struct {
	Op    string
	Left  Expr
	Right Expr
	Span  ByteSpan
}
type LetExpr struct {
	Rec    bool
	Name   string
	Params []Param
	RetAnn TypeExpr
	Bind   Expr
	In     Expr
	Span   ByteSpan
}
type IfExpr struct {
	Cond Expr
	Then Expr
	Else Expr
	Span ByteSpan
}
type MatchArm struct {
	Pat  Pat
	Body Expr
	Span ByteSpan
}
type MatchExpr struct {
	Scrut Expr
	Arms  []MatchArm
	Span  ByteSpan
}
type AnnotExpr struct {
	Expr Expr
	Ann  TypeExpr
	Span ByteSpan
}

func (*UnitExpr) exprNode()          {}
func (e *UnitExpr) ExprSpan() ByteSpan { return e.Span }
func (*IntLitExpr) exprNode()        {}
func (e *IntLitExpr) ExprSpan() ByteSpan { return e.Span }
func (*BoolLitExpr) exprNode()       {}
func (e *BoolLitExpr) ExprSpan() ByteSpan { return e.Span }
func (*StringLitExpr) exprNode()     {}
func (e *StringLitExpr) ExprSpan() ByteSpan { return e.Span }
func (*VarExpr) exprNode()           {}
func (e *VarExpr) ExprSpan() ByteSpan { return e.Span }
func (*QualExpr) exprNode()          {}
func (e *QualExpr) ExprSpan() ByteSpan { return e.Span }
func (*FieldExpr) exprNode()         {}
func (e *FieldExpr) ExprSpan() ByteSpan { return e.Span }
func (*CtorExpr) exprNode()          {}
func (e *CtorExpr) ExprSpan() ByteSpan { return e.Span }
func (*TupleExpr) exprNode()         {}
func (e *TupleExpr) ExprSpan() ByteSpan { return e.Span }
func (*RecordExpr) exprNode()        {}
func (e *RecordExpr) ExprSpan() ByteSpan { return e.Span }
func (*FunExpr) exprNode()           {}
func (e *FunExpr) ExprSpan() ByteSpan { return e.Span }
func (*AppExpr) exprNode()           {}
func (e *AppExpr) ExprSpan() ByteSpan { return e.Span }
func (*UnExpr) exprNode()            {}
func (e *UnExpr) ExprSpan() ByteSpan { return e.Span }
func (*BinExpr) exprNode()           {}
func (e *BinExpr) ExprSpan() ByteSpan { return e.Span }
func (*LetExpr) exprNode()           {}
func (e *LetExpr) ExprSpan() ByteSpan { return e.Span }
func (*IfExpr) exprNode()            {}
func (e *IfExpr) ExprSpan() ByteSpan { return e.Span }
func (*MatchExpr) exprNode()         {}
func (e *MatchExpr) ExprSpan() ByteSpan { return e.Span }
func (*AnnotExpr) exprNode()         {}
func (e *AnnotExpr) ExprSpan() ByteSpan { return e.Span }

// SetExprSpan updates the ByteSpan of an Expr node in place.
func SetExprSpan(e Expr, sp ByteSpan) {
	switch x := e.(type) {
	case *UnitExpr:
		x.Span = sp
	case *IntLitExpr:
		x.Span = sp
	case *BoolLitExpr:
		x.Span = sp
	case *StringLitExpr:
		x.Span = sp
	case *VarExpr:
		x.Span = sp
	case *QualExpr:
		x.Span = sp
	case *FieldExpr:
		x.Span = sp
	case *CtorExpr:
		x.Span = sp
	case *TupleExpr:
		x.Span = sp
	case *RecordExpr:
		x.Span = sp
	case *FunExpr:
		x.Span = sp
	case *AppExpr:
		x.Span = sp
	case *UnExpr:
		x.Span = sp
	case *BinExpr:
		x.Span = sp
	case *LetExpr:
		x.Span = sp
	case *IfExpr:
		x.Span = sp
	case *MatchExpr:
		x.Span = sp
	case *AnnotExpr:
		x.Span = sp
	}
}

// Pat represents a MiniML pattern.
type Pat interface {
	patNode()
	PatSpan() ByteSpan
}

type WildPat struct{ Span ByteSpan }
type UnitPat struct{ Span ByteSpan }
type VarPat struct {
	Name string
	Span ByteSpan
}
type IntPat struct {
	Value int64
	Span  ByteSpan
}
type BoolPat struct {
	Value bool
	Span  ByteSpan
}
type StringPat struct {
	Value string
	Span  ByteSpan
}
type CtorPat struct {
	Mod  string
	Name string
	Arg  Pat // nil if nullary
	Span ByteSpan
}
type TuplePat struct {
	Elems []Pat
	Span  ByteSpan
}
type RecordFieldPat struct {
	Name string
	Pat  Pat
	Span ByteSpan
}
type RecordPat struct {
	Fields []RecordFieldPat
	Span   ByteSpan
}

func (*WildPat) patNode()          {}
func (p *WildPat) PatSpan() ByteSpan { return p.Span }
func (*UnitPat) patNode()          {}
func (p *UnitPat) PatSpan() ByteSpan { return p.Span }
func (*VarPat) patNode()           {}
func (p *VarPat) PatSpan() ByteSpan { return p.Span }
func (*IntPat) patNode()           {}
func (p *IntPat) PatSpan() ByteSpan { return p.Span }
func (*BoolPat) patNode()          {}
func (p *BoolPat) PatSpan() ByteSpan { return p.Span }
func (*StringPat) patNode()        {}
func (p *StringPat) PatSpan() ByteSpan { return p.Span }
func (*CtorPat) patNode()          {}
func (p *CtorPat) PatSpan() ByteSpan { return p.Span }
func (*TuplePat) patNode()         {}
func (p *TuplePat) PatSpan() ByteSpan { return p.Span }
func (*RecordPat) patNode()        {}
func (p *RecordPat) PatSpan() ByteSpan { return p.Span }
