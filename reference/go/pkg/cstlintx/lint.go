package cstlintx

import (
	"strings"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/diagx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/minimlx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/sortx"
)

// LintOptions configures static lint checks.
type LintOptions struct {
	File          string
	MaxComplexity int
}

// TextEdit represents a byte-offset replacement edit.
type TextEdit struct {
	Start       int
	End         int
	Replacement string
}

// LintDiagnostic represents a static lint finding with optional auto-fix edit.
type LintDiagnostic struct {
	Rule     string
	Severity string
	Message  string
	Span     minimlx.SpanCoord
	ByteSpan minimlx.ByteSpan
	Fixable  bool
	Edit     *TextEdit
}

// LintSource runs all 8 MiniML static lint rules (L001..L008) on src.
func LintSource(src string, opts LintOptions) ([]LintDiagnostic, error) {
	if opts.File == "" {
		opts.File = "input.ml"
	}
	if opts.MaxComplexity <= 0 {
		opts.MaxComplexity = 10
	}

	tcRes := minimlx.TypeCheck(opts.File, src)
	if tcRes.Program == nil {
		return nil, nil
	}
	for _, d := range tcRes.Diagnostics {
		if d.Code == "E_PARSE" || d.Code == "E_UNCLOSED_COMMENT" || d.Code == "E_UNCLOSED_STRING" || d.Code == "E_LEX" {
			return nil, &lintParseError{msg: d.Code + ": " + d.Message}
		}
	}

	sf, _ := diagx.NewSourceFile(opts.File, []byte(src))
	l := &linter{
		file:          opts.File,
		src:           src,
		sf:            sf,
		maxComplexity: opts.MaxComplexity,
	}

	// L003 from minimlx W_REDUNDANT_ARM
	for _, d := range tcRes.Diagnostics {
		if d.Code == "W_REDUNDANT_ARM" {
			l.emit("L003", "warning", "unreachable match arm", d.ByteSpan, nil)
		}
	}

	scope := newLintScope(nil)
	l.walkDecls(tcRes.Program.Decls, scope)
	if tcRes.Program.Expr != nil {
		l.walkExpr(tcRes.Program.Expr, scope)
	}

	sortx.SortStable(l.diags, func(a, b LintDiagnostic) int {
		if a.ByteSpan.Start != b.ByteSpan.Start {
			return a.ByteSpan.Start - b.ByteSpan.Start
		}
		return a.ByteSpan.End - b.ByteSpan.End
	})
	return l.diags, nil
}

type lintParseError struct{ msg string }

func (e *lintParseError) Error() string { return e.msg }

type linter struct {
	file          string
	src           string
	sf            *diagx.SourceFile
	maxComplexity int
	diags         []LintDiagnostic
}

func (l *linter) emit(rule, sev, msg string, sp minimlx.ByteSpan, edit *TextEdit) {
	if sp.Start < 0 {
		sp.Start = 0
	}
	if sp.End < sp.Start {
		sp.End = sp.Start
	}
	var sc minimlx.SpanCoord
	sc.File = l.file
	if l.sf != nil {
		s, e := sp.Start, sp.End
		if s > len(l.sf.Data) {
			s = len(l.sf.Data)
		}
		if e > len(l.sf.Data) {
			e = len(l.sf.Data)
		}
		c1 := l.sf.ProjectOffset(s, 4)
		c2 := l.sf.ProjectOffset(e, 4)
		sc.StartLine = c1.Line
		sc.StartCol = c1.CharCol
		sc.EndLine = c2.Line
		sc.EndCol = c2.CharCol
	}
	l.diags = append(l.diags, LintDiagnostic{
		Rule:     rule,
		Severity: sev,
		Message:  msg,
		Span:     sc,
		ByteSpan: sp,
		Fixable:  edit != nil,
		Edit:     edit,
	})
}

type lintScope struct {
	parent *lintScope
	vars   *mapx.Map[string, bool]
}

func newLintScope(parent *lintScope) *lintScope {
	return &lintScope{
		parent: parent,
		vars:   mapx.NewStringMap[bool](),
	}
}

func (s *lintScope) child() *lintScope {
	return newLintScope(s)
}

func (s *lintScope) has(k string) bool {
	for cur := s; cur != nil; cur = cur.parent {
		if _, ok := cur.vars.Get(k); ok {
			return true
		}
	}
	return false
}

func (s *lintScope) put(k string) {
	s.vars.Put(k, true)
}

func (l *linter) slice(sp minimlx.ByteSpan) string {
	if sp.Start < 0 || sp.End > len(l.src) || sp.Start > sp.End {
		return ""
	}
	return l.src[sp.Start:sp.End]
}

func (l *linter) walkDecls(decls []minimlx.Decl, scope *lintScope) {
	for _, d := range decls {
		switch x := d.(type) {
		case *minimlx.LetDecl:
			if len(x.Params) > 0 {
				comp := 1 + exprBranchComplexity(x.Body)
				if comp > l.maxComplexity {
					l.emit("L005", "warning", "high cyclomatic complexity in function "+x.Name, x.Span, nil)
				}
			}
			sub := scope.child()
			if x.Rec && x.Name != "_" {
				sub.put(x.Name)
			}
			for _, p := range x.Params {
				if !p.IsUnit && p.Name != "_" {
					if sub.has(p.Name) {
						l.emit("L002", "warning", "variable shadowing: "+p.Name, p.Span, nil)
					}
					sub.put(p.Name)
				}
			}
			l.walkExpr(x.Body, sub)
			if x.Name != "_" {
				scope.put(x.Name)
			}
		case *minimlx.ModuleDecl:
			sub := scope.child()
			l.walkDecls(x.Decls, sub)
		}
	}
}

func exprBranchComplexity(e minimlx.Expr) int {
	if e == nil {
		return 0
	}
	switch x := e.(type) {
	case *minimlx.IfExpr:
		return 1 + exprBranchComplexity(x.Cond) + exprBranchComplexity(x.Then) + exprBranchComplexity(x.Else)
	case *minimlx.MatchExpr:
		c := 0
		if len(x.Arms) > 1 {
			c = len(x.Arms) - 1
		}
		c += exprBranchComplexity(x.Scrut)
		for _, a := range x.Arms {
			c += exprBranchComplexity(a.Body)
		}
		return c
	case *minimlx.BinExpr:
		c := exprBranchComplexity(x.Left) + exprBranchComplexity(x.Right)
		if x.Op == "&&" || x.Op == "||" {
			c++
		}
		return c
	case *minimlx.UnExpr:
		return exprBranchComplexity(x.Arg)
	case *minimlx.AppExpr:
		return exprBranchComplexity(x.Fn) + exprBranchComplexity(x.Arg)
	case *minimlx.LetExpr:
		return exprBranchComplexity(x.Bind) + exprBranchComplexity(x.In)
	case *minimlx.FunExpr:
		return exprBranchComplexity(x.Body)
	case *minimlx.TupleExpr:
		c := 0
		for _, el := range x.Elems {
			c += exprBranchComplexity(el)
		}
		return c
	case *minimlx.RecordExpr:
		c := 0
		for _, f := range x.Fields {
			c += exprBranchComplexity(f.Val)
		}
		return c
	case *minimlx.FieldExpr:
		return exprBranchComplexity(x.Recv)
	case *minimlx.CtorExpr:
		return exprBranchComplexity(x.Arg)
	case *minimlx.AnnotExpr:
		return exprBranchComplexity(x.Expr)
	default:
		return 0
	}
}

func isLiteralPure(e minimlx.Expr) bool {
	switch e.(type) {
	case *minimlx.UnitExpr, *minimlx.IntLitExpr, *minimlx.BoolLitExpr, *minimlx.StringLitExpr:
		return true
	default:
		return false
	}
}

func isNameFreeIn(name string, e minimlx.Expr) bool {
	if e == nil {
		return false
	}
	switch x := e.(type) {
	case *minimlx.VarExpr:
		return x.Name == name
	case *minimlx.FunExpr:
		for _, p := range x.Params {
			if p.Name == name {
				return false
			}
		}
		return isNameFreeIn(name, x.Body)
	case *minimlx.AppExpr:
		return isNameFreeIn(name, x.Fn) || isNameFreeIn(name, x.Arg)
	case *minimlx.UnExpr:
		return isNameFreeIn(name, x.Arg)
	case *minimlx.BinExpr:
		return isNameFreeIn(name, x.Left) || isNameFreeIn(name, x.Right)
	case *minimlx.LetExpr:
		if x.Rec && x.Name == name {
			return false
		}
		bindFree := true
		for _, p := range x.Params {
			if p.Name == name {
				bindFree = false
				break
			}
		}
		if bindFree && isNameFreeIn(name, x.Bind) {
			return true
		}
		if x.Name == name {
			return false
		}
		return isNameFreeIn(name, x.In)
	case *minimlx.IfExpr:
		return isNameFreeIn(name, x.Cond) || isNameFreeIn(name, x.Then) || isNameFreeIn(name, x.Else)
	case *minimlx.MatchExpr:
		if isNameFreeIn(name, x.Scrut) {
			return true
		}
		for _, a := range x.Arms {
			if !patBinds(a.Pat, name) && isNameFreeIn(name, a.Body) {
				return true
			}
		}
		return false
	case *minimlx.TupleExpr:
		for _, el := range x.Elems {
			if isNameFreeIn(name, el) {
				return true
			}
		}
		return false
	case *minimlx.RecordExpr:
		for _, f := range x.Fields {
			if isNameFreeIn(name, f.Val) {
				return true
			}
		}
		return false
	case *minimlx.FieldExpr:
		return isNameFreeIn(name, x.Recv)
	case *minimlx.CtorExpr:
		return isNameFreeIn(name, x.Arg)
	case *minimlx.AnnotExpr:
		return isNameFreeIn(name, x.Expr)
	default:
		return false
	}
}

func patBinds(p minimlx.Pat, name string) bool {
	switch x := p.(type) {
	case *minimlx.VarPat:
		return x.Name == name
	case *minimlx.CtorPat:
		return x.Arg != nil && patBinds(x.Arg, name)
	case *minimlx.TuplePat:
		for _, el := range x.Elems {
			if patBinds(el, name) {
				return true
			}
		}
	case *minimlx.RecordPat:
		for _, f := range x.Fields {
			if patBinds(f.Pat, name) {
				return true
			}
		}
	}
	return false
}

func collectPatNames(p minimlx.Pat, out *[]minimlx.Param) {
	switch x := p.(type) {
	case *minimlx.VarPat:
		*out = append(*out, minimlx.Param{Name: x.Name, Span: x.Span})
	case *minimlx.CtorPat:
		if x.Arg != nil {
			collectPatNames(x.Arg, out)
		}
	case *minimlx.TuplePat:
		for _, el := range x.Elems {
			collectPatNames(el, out)
		}
	case *minimlx.RecordPat:
		for _, f := range x.Fields {
			collectPatNames(f.Pat, out)
		}
	}
}

func wrapIfCompound(s string, e minimlx.Expr) string {
	switch e.(type) {
	case *minimlx.VarExpr, *minimlx.QualExpr, *minimlx.IntLitExpr, *minimlx.BoolLitExpr, *minimlx.StringLitExpr, *minimlx.UnitExpr, *minimlx.FieldExpr:
		return s
	default:
		if strings.HasPrefix(s, "(") && strings.HasSuffix(s, ")") {
			return s
		}
		return "(" + s + ")"
	}
}

func (l *linter) walkExpr(e minimlx.Expr, scope *lintScope) {
	if e == nil {
		return
	}
	switch x := e.(type) {
	case *minimlx.LetExpr:
		// L007: dead-let-unit (`let _ = () in e` or `let _ = <lit> in e`)
		if x.Name == "_" && len(x.Params) == 0 && isLiteralPure(x.Bind) {
			rep := l.slice(x.In.ExprSpan())
			l.emit("L007", "warning", "dead let _ = <literal> binding", x.Span, &TextEdit{
				Start:       x.Span.Start,
				End:         x.Span.End,
				Replacement: rep,
			})
		} else if x.Name != "_" && !strings.HasPrefix(x.Name, "_") {
			// L001: unused-binding
			if !isNameFreeIn(x.Name, x.In) {
				l.emit("L001", "warning", "unused binding "+x.Name, x.Span, nil)
			}
			// L002: variable-shadowing
			if scope.has(x.Name) {
				l.emit("L002", "warning", "variable shadowing: "+x.Name, x.Span, nil)
			}
		}

		bindScope := scope.child()
		if x.Rec && x.Name != "_" {
			bindScope.put(x.Name)
		}
		for _, p := range x.Params {
			if !p.IsUnit && p.Name != "_" {
				if bindScope.has(p.Name) {
					l.emit("L002", "warning", "variable shadowing: "+p.Name, p.Span, nil)
				}
				bindScope.put(p.Name)
			}
		}
		l.walkExpr(x.Bind, bindScope)
		inScope := scope.child()
		if x.Name != "_" {
			inScope.put(x.Name)
		}
		l.walkExpr(x.In, inScope)

	case *minimlx.FunExpr:
		// L008: eta-reducible (`fun x -> f x` where x not free in f)
		if len(x.Params) == 1 && !x.Params[0].IsUnit && x.Params[0].Name != "_" && x.Params[0].Ann == nil {
			pname := x.Params[0].Name
			if app, ok := x.Body.(*minimlx.AppExpr); ok {
				if argV, okA := app.Arg.(*minimlx.VarExpr); okA && argV.Name == pname && !isNameFreeIn(pname, app.Fn) {
					switch app.Fn.(type) {
					case *minimlx.VarExpr, *minimlx.QualExpr:
						rep := l.slice(app.Fn.ExprSpan())
						l.emit("L008", "warning", "eta-reducible lambda", x.Span, &TextEdit{
							Start:       x.Span.Start,
							End:         x.Span.End,
							Replacement: rep,
						})
					}
				}
			}
		}
		sub := scope.child()
		for _, p := range x.Params {
			if !p.IsUnit && p.Name != "_" {
				if sub.has(p.Name) {
					l.emit("L002", "warning", "variable shadowing: "+p.Name, p.Span, nil)
				}
				sub.put(p.Name)
			}
		}
		l.walkExpr(x.Body, sub)

	case *minimlx.IfExpr:
		// L006: constant-condition (`if true then a else b` or `if false then a else b`)
		if cb, ok := x.Cond.(*minimlx.BoolLitExpr); ok {
			var chosen minimlx.Expr = x.Then
			if !cb.Value {
				chosen = x.Else
			}
			rep := l.slice(chosen.ExprSpan())
			l.emit("L006", "warning", "constant condition in if expression", x.Span, &TextEdit{
				Start:       x.Span.Start,
				End:         x.Span.End,
				Replacement: rep,
			})
		} else if tb, okT := x.Then.(*minimlx.BoolLitExpr); okT {
			if eb, okE := x.Else.(*minimlx.BoolLitExpr); okE && tb.Value != eb.Value {
				// L004: redundant-bool (`if c then true else false` / `if c then false else true`)
				cText := l.slice(x.Cond.ExprSpan())
				rep := cText
				if !tb.Value {
					rep = "not " + wrapIfCompound(cText, x.Cond)
				}
				l.emit("L004", "warning", "redundant boolean if expression", x.Span, &TextEdit{
					Start:       x.Span.Start,
					End:         x.Span.End,
					Replacement: rep,
				})
			}
		}
		l.walkExpr(x.Cond, scope)
		l.walkExpr(x.Then, scope)
		l.walkExpr(x.Else, scope)

	case *minimlx.BinExpr:
		// L004: redundant-bool (`x = true` / `true = x` / `x = false` / `false = x`)
		if x.Op == "=" {
			if rb, ok := x.Right.(*minimlx.BoolLitExpr); ok {
				rep := l.slice(x.Left.ExprSpan())
				if !rb.Value {
					rep = "not " + wrapIfCompound(rep, x.Left)
				}
				l.emit("L004", "warning", "redundant boolean comparison", x.Span, &TextEdit{
					Start:       x.Span.Start,
					End:         x.Span.End,
					Replacement: rep,
				})
			} else if lb, ok := x.Left.(*minimlx.BoolLitExpr); ok {
				rep := l.slice(x.Right.ExprSpan())
				if !lb.Value {
					rep = "not " + wrapIfCompound(rep, x.Right)
				}
				l.emit("L004", "warning", "redundant boolean comparison", x.Span, &TextEdit{
					Start:       x.Span.Start,
					End:         x.Span.End,
					Replacement: rep,
				})
			}
		}
		l.walkExpr(x.Left, scope)
		l.walkExpr(x.Right, scope)

	case *minimlx.UnExpr:
		// L004: `not (not x)`
		if x.Op == "not" {
			if inner, ok := x.Arg.(*minimlx.UnExpr); ok && inner.Op == "not" {
				rep := wrapIfCompound(l.slice(inner.Arg.ExprSpan()), inner.Arg)
				l.emit("L004", "warning", "redundant double negation", x.Span, &TextEdit{
					Start:       x.Span.Start,
					End:         x.Span.End,
					Replacement: rep,
				})
			}
		}
		l.walkExpr(x.Arg, scope)

	case *minimlx.AppExpr:
		// Also check `not (not x)` if `not` was parsed as AppExpr
		if fv, ok := x.Fn.(*minimlx.VarExpr); ok && fv.Name == "not" {
			if okI, inner := unwrapNot(x.Arg); okI && inner != nil {
				rep := wrapIfCompound(l.slice(inner.ExprSpan()), inner)
				l.emit("L004", "warning", "redundant double negation", x.Span, &TextEdit{
					Start:       x.Span.Start,
					End:         x.Span.End,
					Replacement: rep,
				})
			}
		}
		l.walkExpr(x.Fn, scope)
		l.walkExpr(x.Arg, scope)

	case *minimlx.MatchExpr:
		l.walkExpr(x.Scrut, scope)
		for _, a := range x.Arms {
			sub := scope.child()
			var pnames []minimlx.Param
			collectPatNames(a.Pat, &pnames)
			for _, pn := range pnames {
				if pn.Name != "_" {
					if sub.has(pn.Name) {
						l.emit("L002", "warning", "variable shadowing: "+pn.Name, pn.Span, nil)
					}
					sub.put(pn.Name)
				}
			}
			l.walkExpr(a.Body, sub)
		}

	case *minimlx.TupleExpr:
		for _, el := range x.Elems {
			l.walkExpr(el, scope)
		}
	case *minimlx.RecordExpr:
		for _, f := range x.Fields {
			l.walkExpr(f.Val, scope)
		}
	case *minimlx.FieldExpr:
		l.walkExpr(x.Recv, scope)
	case *minimlx.CtorExpr:
		l.walkExpr(x.Arg, scope)
	case *minimlx.AnnotExpr:
		l.walkExpr(x.Expr, scope)
	}
}

func unwrapNot(e minimlx.Expr) (bool, minimlx.Expr) {
	if u, ok := e.(*minimlx.UnExpr); ok && u.Op == "not" {
		return true, u.Arg
	}
	if a, ok := e.(*minimlx.AppExpr); ok {
		if fv, okF := a.Fn.(*minimlx.VarExpr); okF && fv.Name == "not" {
			return true, a.Arg
		}
	}
	return false, nil
}

// ApplyEditsSafely filters overlapping edits (keeping non-overlapping earliest spans)
// and applies them in strictly descending byte-offset order so earlier offsets stay valid.
func ApplyEditsSafely(src string, edits []TextEdit) (string, int) {
	if len(edits) == 0 {
		return src, 0
	}
	sorted := make([]TextEdit, len(edits))
	copy(sorted, edits)
	sortx.SortStable(sorted, func(a, b TextEdit) int {
		if a.Start != b.Start {
			return a.Start - b.Start
		}
		return a.End - b.End
	})

	var accepted []TextEdit
	prevEnd := 0
	for _, e := range sorted {
		if e.Start < 0 || e.End > len(src) || e.Start > e.End {
			continue
		}
		if e.Start >= prevEnd {
			accepted = append(accepted, e)
			prevEnd = e.End
		}
	}
	out := []byte(src)
	for i := len(accepted) - 1; i >= 0; i-- {
		e := accepted[i]
		next := make([]byte, 0, len(out)-(e.End-e.Start)+len(e.Replacement))
		next = append(next, out[:e.Start]...)
		next = append(next, e.Replacement...)
		next = append(next, out[e.End:]...)
		out = next
	}
	return string(out), len(accepted)
}

// ApplyFixes iteratively applies conflict-free auto-fixes until no fixable lint smells remain.
func ApplyFixes(src string, opts LintOptions) (string, int, error) {
	cur := src
	totalApplied := 0
	for pass := 0; pass < 16; pass++ {
		diags, err := LintSource(cur, opts)
		if err != nil {
			return cur, totalApplied, err
		}
		var edits []TextEdit
		for _, d := range diags {
			if d.Fixable && d.Edit != nil {
				edits = append(edits, *d.Edit)
			}
		}
		if len(edits) == 0 {
			break
		}
		next, applied := ApplyEditsSafely(cur, edits)
		if applied == 0 || next == cur {
			break
		}
		cur = next
		totalApplied += applied
	}
	return cur, totalApplied, nil
}
