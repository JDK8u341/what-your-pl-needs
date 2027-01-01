package minimlcc

import (
	"errors"
	"strconv"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/minimlx"
)

// IRValKind classifies an ANF atomic value.
type IRValKind uint8

const (
	IRVar IRValKind = iota
	IRInt
	IRBool
	IRUnit
	IRString
	IRFuncRef // top-level function index
)

// IRVal is an ANF atomic operand.
type IRVal struct {
	Kind    IRValKind
	Name    string
	IntVal  int64
	BoolVal bool
	StrVal  string
	FuncIdx int
}

// IROpKind classifies an ANF primitive operation.
type IROpKind uint8

const (
	OpAtom IROpKind = iota
	OpUn
	OpBin
	OpTuple
	OpRecord
	OpField
	OpCtor
	OpClosure
	OpCallDirect
	OpCallClosure
	OpIf
	OpMatch
	OpPrintInt
	OpPrintStr
	OpStrLen
)

// IRMatchArm represents a lowered match branch.
type IRMatchArm struct {
	Kind    string // "wild", "int", "bool", "unit", "str", "ctor", "tuple", "record"
	IntVal  int64
	BoolVal bool
	StrVal  string
	CtorTag int
	BindVar string   // single var or sub-binds
	SubPats []IRPat  // nested structural pattern
	Body    *IRBlock
}

// IRPat represents a lowered structural pattern for runtime matching.
type IRPat struct {
	Kind    string // "wild", "var", "int", "bool", "unit", "str", "ctor", "tuple", "record"
	Name    string
	IntVal  int64
	BoolVal bool
	StrVal  string
	CtorTag int
	FieldIx int
	Sub     []IRPat
}

// IRStmt binds `Target = Op(...)` in ANF.
type IRStmt struct {
	Target   string
	Op       IROpKind
	UnOp     string
	BinOp    string
	Args     []IRVal
	FieldIdx int
	CtorTag  int
	FuncIdx  int
	Cond     IRVal
	Then     *IRBlock
	Else     *IRBlock
	Scrut    IRVal
	Arms     []IRMatchArm
	IsTail   bool
}

// IRBlock is a sequence of ANF statements returning `Result`.
type IRBlock struct {
	Stmts  []IRStmt
	Result IRVal
}

// IRFunc is a closure-converted top-level function.
type IRFunc struct {
	Name       string
	Params     []string // for direct call: user params; for closure thunk: [envPtr, arg]
	IsClosure  bool
	IsSelfRec  bool
	DirectName string
	Arity      int
	Body       *IRBlock
	NumEnv     int
}

// IRProg is the complete closure-converted ANF IR program.
type IRProg struct {
	Funcs     []*IRFunc
	MainFunc  int
	MainIsInt bool
	MainIsBool bool
	UsesWASI  bool
	StringLits []string
}

type lowerCtorMeta struct {
	Tag    int
	HasArg bool
}

type lowerRecMeta struct {
	Fields []string
}

type lowerCtx struct {
	funcs      []*IRFunc
	ctors      *mapx.Map[string, lowerCtorMeta]
	recFields  *mapx.Map[string, int] // field -> index in its record
	strIndex   *mapx.Map[string, int]
	strs       []string
	nextTmp    int
	usesWASI   bool
	topDirects *mapx.Map[string, int] // name -> funcIdx
	topArity   *mapx.Map[string, int]
	topWrapIdx *mapx.Map[string, int] // name -> curried wrapper funcIdx
}

func (c *lowerCtx) fresh(prefix string) string {
	c.nextTmp++
	return prefix + "_" + strconv.Itoa(c.nextTmp)
}

func (c *lowerCtx) internStr(s string) int {
	if idx, ok := c.strIndex.Get(s); ok {
		return idx
	}
	idx := len(c.strs)
	c.strs = append(c.strs, s)
	c.strIndex.Put(s, idx)
	return idx
}

// LowerANF lowers a MiniML AST into closure-converted ANF IR.
func LowerANF(prog *minimlx.Program) (*IRProg, error) {
	if prog == nil {
		return nil, errors.New("minimlcc: nil program")
	}
	ctx := &lowerCtx{
		ctors:      mapx.NewStringMap[lowerCtorMeta](),
		recFields:  mapx.NewStringMap[int](),
		strIndex:   mapx.NewStringMap[int](),
		topDirects: mapx.NewStringMap[int](),
		topArity:   mapx.NewStringMap[int](),
		topWrapIdx: mapx.NewStringMap[int](),
	}

	env := mapx.NewStringMap[IRVal]()
	var mainStmts []IRStmt
	var lastVal IRVal = IRVal{Kind: IRUnit}

	// Collect type/module/let declarations sequentially.
	nextCtorTag := 1
	var lowerDecls func(decls []minimlx.Decl, modPrefix string, curEnv *mapx.Map[string, IRVal], stmts *[]IRStmt, last *IRVal)
	lowerDecls = func(decls []minimlx.Decl, modPrefix string, curEnv *mapx.Map[string, IRVal], stmts *[]IRStmt, last *IRVal) {
		for _, d := range decls {
			switch x := d.(type) {
			case *minimlx.TypeDecl:
				switch rhs := x.RHS.(type) {
				case *minimlx.VariantRHS:
					for _, ct := range rhs.Ctors {
						meta := lowerCtorMeta{Tag: nextCtorTag, HasArg: ct.Arg != nil}
						nextCtorTag++
						ctx.ctors.Put(ct.Name, meta)
						if modPrefix != "" {
							ctx.ctors.Put(modPrefix+"."+ct.Name, meta)
						}
					}
				case *minimlx.RecordRHS:
					for idx, f := range rhs.Fields {
						ctx.recFields.Put(f.Name, idx)
					}
				}

			case *minimlx.ModuleDecl:
				subEnv := cloneIRMap(curEnv)
				subPrefix := x.Name
				if modPrefix != "" {
					subPrefix = modPrefix + "." + x.Name
				}
				var dummyLast IRVal
				lowerDecls(x.Decls, subPrefix, subEnv, stmts, &dummyLast)
				subEnv.ForEach(func(k string, v IRVal) {
					curEnv.Put(x.Name+"."+k, v)
				})

			case *minimlx.OpenDecl:
				prefix := x.Name + "."
				curEnv.ForEach(func(k string, v IRVal) {
					if len(k) > len(prefix) && k[:len(prefix)] == prefix {
						curEnv.Put(k[len(prefix):], v)
					}
				})

			case *minimlx.LetDecl:
				if len(x.Params) > 0 {
					// Top-level function `let [rec] f p1..pn = body`
					fidx := ctx.lowerTopFunc(x.Name, x.Rec, x.Params, x.Body, curEnv)
					wrapIdx := ctx.buildCurriedWrapper(fidx, len(x.Params))
					ctx.topDirects.Put(x.Name, fidx)
					ctx.topArity.Put(x.Name, len(x.Params))
					ctx.topWrapIdx.Put(x.Name, wrapIdx)
					// Bind `f` as a 0-env closure referencing wrapIdx if used as first-class value!
					tmp := ctx.fresh(x.Name)
					*stmts = append(*stmts, IRStmt{
						Target:  tmp,
						Op:      OpClosure,
						FuncIdx: wrapIdx,
					})
					v := IRVal{Kind: IRVar, Name: tmp}
					curEnv.Put(x.Name, v)
					*last = v
				} else {
					v := ctx.lowerExpr(x.Body, curEnv, stmts, false, "", 0)
					if x.Name != "_" {
						curEnv.Put(x.Name, v)
					}
					*last = v
				}
			}
		}
	}

	lowerDecls(prog.Decls, "", env, &mainStmts, &lastVal)
	if prog.Expr != nil {
		lastVal = ctx.lowerExpr(prog.Expr, env, &mainStmts, false, "", 0)
	}

	mainBody := &IRBlock{Stmts: mainStmts, Result: lastVal}
	mainIdx := len(ctx.funcs)
	ctx.funcs = append(ctx.funcs, &IRFunc{
		Name: "main",
		Body: mainBody,
	})

	return &IRProg{
		Funcs:      ctx.funcs,
		MainFunc:   mainIdx,
		UsesWASI:   ctx.usesWASI,
		StringLits: ctx.strs,
	}, nil
}

func cloneIRMap(m *mapx.Map[string, IRVal]) *mapx.Map[string, IRVal] {
	out := mapx.NewStringMap[IRVal]()
	m.ForEach(func(k string, v IRVal) { out.Put(k, v) })
	return out
}

func (c *lowerCtx) lowerTopFunc(name string, rec bool, params []minimlx.Param, body minimlx.Expr, env *mapx.Map[string, IRVal]) int {
	fidx := len(c.funcs)
	pNames := make([]string, len(params))
	subEnv := cloneIRMap(env)
	for i, p := range params {
		pn := p.Name
		if p.IsUnit || pn == "_" {
			pn = c.fresh("u")
		}
		pNames[i] = pn
		subEnv.Put(pn, IRVal{Kind: IRVar, Name: pn})
	}
	fn := &IRFunc{
		Name:       name,
		Params:     pNames,
		IsSelfRec:  rec,
		DirectName: name,
		Arity:      len(params),
	}
	c.funcs = append(c.funcs, fn)

	if rec {
		c.topDirects.Put(name, fidx)
		c.topArity.Put(name, len(params))
	}

	var stmts []IRStmt
	selfRecTarget := ""
	if rec {
		selfRecTarget = name
	}
	res := c.lowerExpr(body, subEnv, &stmts, true, selfRecTarget, fidx)
	fn.Body = &IRBlock{Stmts: stmts, Result: res}
	return fidx
}

// buildCurriedWrapper creates closure-callable wrappers `fn(env, arg)` so multi-arg
// top-level functions can also be passed as first-class curried values (e.g. `map f xs`).
func (c *lowerCtx) buildCurriedWrapper(targetFidx int, arity int) int {
	if arity <= 0 {
		return targetFidx
	}
	// Stage 0..arity-1: each stage takes (env, arg_i) and either accumulates into next closure or calls targetFidx!
	var buildStage func(stage int) int
	buildStage = func(stage int) int {
		wIdx := len(c.funcs)
		fn := &IRFunc{
			Name:      c.fresh("wrap"),
			Params:    []string{"__env", "__arg"},
			IsClosure: true,
			Arity:     2,
		}
		c.funcs = append(c.funcs, fn)
		var stmts []IRStmt
		if stage+1 < arity {
			nextIdx := buildStage(stage + 1)
			// Extract prior `stage` captured args from __env[1..stage] and append __arg -> new closure!
			capArgs := make([]IRVal, stage+1)
			for k := 0; k < stage; k++ {
				fv := c.fresh("fv")
				stmts = append(stmts, IRStmt{
					Target:   fv,
					Op:       OpField,
					Args:     []IRVal{{Kind: IRVar, Name: "__env"}},
					FieldIdx: k + 1,
				})
				capArgs[k] = IRVal{Kind: IRVar, Name: fv}
			}
			capArgs[stage] = IRVal{Kind: IRVar, Name: "__arg"}
			res := c.fresh("cls")
			stmts = append(stmts, IRStmt{
				Target:  res,
				Op:      OpClosure,
				FuncIdx: nextIdx,
				Args:    capArgs,
			})
			fn.Body = &IRBlock{Stmts: stmts, Result: IRVal{Kind: IRVar, Name: res}}
		} else {
			// Final stage: extract `arity-1` captured args + `__arg`, call targetFidx directly!
			callArgs := make([]IRVal, arity)
			for k := 0; k < arity-1; k++ {
				fv := c.fresh("fv")
				stmts = append(stmts, IRStmt{
					Target:   fv,
					Op:       OpField,
					Args:     []IRVal{{Kind: IRVar, Name: "__env"}},
					FieldIdx: k + 1,
				})
				callArgs[k] = IRVal{Kind: IRVar, Name: fv}
			}
			callArgs[arity-1] = IRVal{Kind: IRVar, Name: "__arg"}
			res := c.fresh("res")
			stmts = append(stmts, IRStmt{
				Target:  res,
				Op:      OpCallDirect,
				FuncIdx: targetFidx,
				Args:    callArgs,
			})
			fn.Body = &IRBlock{Stmts: stmts, Result: IRVal{Kind: IRVar, Name: res}}
		}
		return wIdx
	}
	return buildStage(0)
}

func collectAppChain(e minimlx.Expr) (minimlx.Expr, []minimlx.Expr) {
	var args []minimlx.Expr
	cur := e
	for {
		app, ok := cur.(*minimlx.AppExpr)
		if !ok {
			break
		}
		args = append(args, app.Arg)
		cur = app.Fn
	}
	for i, j := 0, len(args)-1; i < j; i, j = i+1, j-1 {
		args[i], args[j] = args[j], args[i]
	}
	return cur, args
}

func freeVarsExpr(e minimlx.Expr, bound *mapx.Map[string, struct{}], out *mapx.Map[string, struct{}]) {
	if e == nil {
		return
	}
	switch x := e.(type) {
	case *minimlx.VarExpr:
		if _, ok := bound.Get(x.Name); !ok {
			out.Put(x.Name, struct{}{})
		}
	case *minimlx.QualExpr:
		q := x.Mod + "." + x.Name
		if _, ok := bound.Get(q); !ok {
			out.Put(q, struct{}{})
		}
	case *minimlx.FunExpr:
		nb := cloneSet(bound)
		for _, p := range x.Params {
			if !p.IsUnit && p.Name != "_" {
				nb.Put(p.Name, struct{}{})
			}
		}
		freeVarsExpr(x.Body, nb, out)
	case *minimlx.AppExpr:
		freeVarsExpr(x.Fn, bound, out)
		freeVarsExpr(x.Arg, bound, out)
	case *minimlx.UnExpr:
		freeVarsExpr(x.Arg, bound, out)
	case *minimlx.BinExpr:
		freeVarsExpr(x.Left, bound, out)
		freeVarsExpr(x.Right, bound, out)
	case *minimlx.LetExpr:
		nb := cloneSet(bound)
		if x.Rec {
			nb.Put(x.Name, struct{}{})
		}
		for _, p := range x.Params {
			if !p.IsUnit && p.Name != "_" {
				nb.Put(p.Name, struct{}{})
			}
		}
		freeVarsExpr(x.Bind, nb, out)
		inB := cloneSet(bound)
		if x.Name != "_" {
			inB.Put(x.Name, struct{}{})
		}
		freeVarsExpr(x.In, inB, out)
	case *minimlx.IfExpr:
		freeVarsExpr(x.Cond, bound, out)
		freeVarsExpr(x.Then, bound, out)
		freeVarsExpr(x.Else, bound, out)
	case *minimlx.TupleExpr:
		for _, el := range x.Elems {
			freeVarsExpr(el, bound, out)
		}
	case *minimlx.RecordExpr:
		for _, f := range x.Fields {
			freeVarsExpr(f.Val, bound, out)
		}
	case *minimlx.FieldExpr:
		freeVarsExpr(x.Recv, bound, out)
	case *minimlx.CtorExpr:
		freeVarsExpr(x.Arg, bound, out)
	case *minimlx.AnnotExpr:
		freeVarsExpr(x.Expr, bound, out)
	case *minimlx.MatchExpr:
		freeVarsExpr(x.Scrut, bound, out)
		for _, arm := range x.Arms {
			ab := cloneSet(bound)
			bindPatVars(arm.Pat, ab)
			freeVarsExpr(arm.Body, ab, out)
		}
	}
}

func cloneSet(s *mapx.Map[string, struct{}]) *mapx.Map[string, struct{}] {
	o := mapx.NewStringMap[struct{}]()
	s.ForEach(func(k string, v struct{}) { o.Put(k, v) })
	return o
}

func bindPatVars(p minimlx.Pat, b *mapx.Map[string, struct{}]) {
	switch x := p.(type) {
	case *minimlx.VarPat:
		b.Put(x.Name, struct{}{})
	case *minimlx.CtorPat:
		if x.Arg != nil {
			bindPatVars(x.Arg, b)
		}
	case *minimlx.TuplePat:
		for _, el := range x.Elems {
			bindPatVars(el, b)
		}
	case *minimlx.RecordPat:
		for _, f := range x.Fields {
			bindPatVars(f.Pat, b)
		}
	}
}

func (c *lowerCtx) lowerExpr(e minimlx.Expr, env *mapx.Map[string, IRVal], stmts *[]IRStmt, isTail bool, selfName string, selfIdx int) IRVal {
	if e == nil {
		return IRVal{Kind: IRUnit}
	}
	switch x := e.(type) {
	case *minimlx.UnitExpr:
		return IRVal{Kind: IRUnit}
	case *minimlx.IntLitExpr:
		return IRVal{Kind: IRInt, IntVal: x.Value}
	case *minimlx.BoolLitExpr:
		return IRVal{Kind: IRBool, BoolVal: x.Value}
	case *minimlx.StringLitExpr:
		idx := c.internStr(x.Value)
		return IRVal{Kind: IRString, StrVal: x.Value, IntVal: int64(idx)}
	case *minimlx.VarExpr:
		if v, ok := env.Get(x.Name); ok {
			return v
		}
		// Top-level function used as first-class value: materialize closure
		if wrapIdx, ok := c.topWrapIdx.Get(x.Name); ok {
			t := c.fresh(x.Name)
			*stmts = append(*stmts, IRStmt{Target: t, Op: OpClosure, FuncIdx: wrapIdx})
			return IRVal{Kind: IRVar, Name: t}
		}
		return IRVal{Kind: IRUnit}
	case *minimlx.QualExpr:
		if v, ok := env.Get(x.Mod + "." + x.Name); ok {
			return v
		}
		return IRVal{Kind: IRUnit}
	case *minimlx.AnnotExpr:
		return c.lowerExpr(x.Expr, env, stmts, isTail, selfName, selfIdx)

	case *minimlx.UnExpr:
		av := c.lowerExpr(x.Arg, env, stmts, false, "", 0)
		t := c.fresh("un")
		*stmts = append(*stmts, IRStmt{Target: t, Op: OpUn, UnOp: x.Op, Args: []IRVal{av}})
		return IRVal{Kind: IRVar, Name: t}

	case *minimlx.BinExpr:
		if x.Op == "&&" || x.Op == "||" {
			// Short-circuit via If
			lv := c.lowerExpr(x.Left, env, stmts, false, "", 0)
			var tStmts, eStmts []IRStmt
			var tRes, eRes IRVal
			if x.Op == "&&" {
				tRes = c.lowerExpr(x.Right, env, &tStmts, isTail, selfName, selfIdx)
				eRes = IRVal{Kind: IRBool, BoolVal: false}
			} else {
				tRes = IRVal{Kind: IRBool, BoolVal: true}
				eRes = c.lowerExpr(x.Right, env, &eStmts, isTail, selfName, selfIdx)
			}
			t := c.fresh("sc")
			*stmts = append(*stmts, IRStmt{
				Target: t,
				Op:     OpIf,
				Cond:   lv,
				Then:   &IRBlock{Stmts: tStmts, Result: tRes},
				Else:   &IRBlock{Stmts: eStmts, Result: eRes},
			})
			return IRVal{Kind: IRVar, Name: t}
		}
		lv := c.lowerExpr(x.Left, env, stmts, false, "", 0)
		rv := c.lowerExpr(x.Right, env, stmts, false, "", 0)
		t := c.fresh("bin")
		*stmts = append(*stmts, IRStmt{Target: t, Op: OpBin, BinOp: x.Op, Args: []IRVal{lv, rv}})
		return IRVal{Kind: IRVar, Name: t}

	case *minimlx.TupleExpr:
		args := make([]IRVal, len(x.Elems))
		for i, el := range x.Elems {
			args[i] = c.lowerExpr(el, env, stmts, false, "", 0)
		}
		t := c.fresh("tup")
		*stmts = append(*stmts, IRStmt{Target: t, Op: OpTuple, Args: args})
		return IRVal{Kind: IRVar, Name: t}

	case *minimlx.RecordExpr:
		args := make([]IRVal, len(x.Fields))
		for _, f := range x.Fields {
			idx := 0
			if fi, ok := c.recFields.Get(f.Name); ok && fi < len(args) {
				idx = fi
			}
			args[idx] = c.lowerExpr(f.Val, env, stmts, false, "", 0)
		}
		t := c.fresh("rec")
		*stmts = append(*stmts, IRStmt{Target: t, Op: OpRecord, Args: args})
		return IRVal{Kind: IRVar, Name: t}

	case *minimlx.FieldExpr:
		rv := c.lowerExpr(x.Recv, env, stmts, false, "", 0)
		idx, _ := c.recFields.Get(x.Field)
		t := c.fresh("fld")
		*stmts = append(*stmts, IRStmt{Target: t, Op: OpField, Args: []IRVal{rv}, FieldIdx: idx})
		return IRVal{Kind: IRVar, Name: t}

	case *minimlx.CtorExpr:
		key := x.Name
		if x.Mod != "" {
			key = x.Mod + "." + x.Name
		}
		meta, _ := c.ctors.Get(key)
		var args []IRVal
		if x.Arg != nil {
			args = []IRVal{c.lowerExpr(x.Arg, env, stmts, false, "", 0)}
		}
		t := c.fresh("adt")
		*stmts = append(*stmts, IRStmt{Target: t, Op: OpCtor, CtorTag: meta.Tag, Args: args})
		return IRVal{Kind: IRVar, Name: t}

	case *minimlx.IfExpr:
		cv := c.lowerExpr(x.Cond, env, stmts, false, "", 0)
		var tStmts, eStmts []IRStmt
		tRes := c.lowerExpr(x.Then, env, &tStmts, isTail, selfName, selfIdx)
		eRes := c.lowerExpr(x.Else, env, &eStmts, isTail, selfName, selfIdx)
		t := c.fresh("ifv")
		*stmts = append(*stmts, IRStmt{
			Target: t,
			Op:     OpIf,
			Cond:   cv,
			Then:   &IRBlock{Stmts: tStmts, Result: tRes},
			Else:   &IRBlock{Stmts: eStmts, Result: eRes},
			IsTail: isTail,
		})
		return IRVal{Kind: IRVar, Name: t}

	case *minimlx.LetExpr:
		subEnv := cloneIRMap(env)
		if len(x.Params) > 0 {
			// Local function `let [rec] f p1..pn = bind in inExpr` -> lower as nested lambda/rec!
			if !x.Rec {
				lam := &minimlx.FunExpr{Params: x.Params, Body: x.Bind, Span: x.Span}
				fv := c.lowerExpr(lam, env, stmts, false, "", 0)
				if x.Name != "_" {
					subEnv.Put(x.Name, fv)
				}
				return c.lowerExpr(x.In, subEnv, stmts, isTail, selfName, selfIdx)
			}
			// Local `let rec` with params: lift to top-level self-rec function capturing free vars if needed
			fidx := c.lowerTopFunc(x.Name, true, x.Params, x.Bind, env)
			wrapIdx := c.buildCurriedWrapper(fidx, len(x.Params))
			c.topDirects.Put(x.Name, fidx)
			c.topArity.Put(x.Name, len(x.Params))
			c.topWrapIdx.Put(x.Name, wrapIdx)
			cls := c.fresh(x.Name)
			*stmts = append(*stmts, IRStmt{Target: cls, Op: OpClosure, FuncIdx: wrapIdx})
			subEnv.Put(x.Name, IRVal{Kind: IRVar, Name: cls})
			return c.lowerExpr(x.In, subEnv, stmts, isTail, selfName, selfIdx)
		}
		bv := c.lowerExpr(x.Bind, env, stmts, false, "", 0)
		if x.Name != "_" {
			subEnv.Put(x.Name, bv)
		}
		return c.lowerExpr(x.In, subEnv, stmts, isTail, selfName, selfIdx)

	case *minimlx.FunExpr:
		// Lower multi-param fun `fun p1 p2 -> body` as nested single-arg closures.
		var lowerLam func(idx int, curEnv *mapx.Map[string, IRVal], curStmts *[]IRStmt) IRVal
		lowerLam = func(idx int, curEnv *mapx.Map[string, IRVal], curStmts *[]IRStmt) IRVal {
			p := x.Params[idx]
			pn := p.Name
			if p.IsUnit || pn == "_" {
				pn = c.fresh("u")
			}
			var innerExpr minimlx.Expr
			if idx+1 < len(x.Params) {
				innerExpr = &minimlx.FunExpr{Params: x.Params[idx+1:], Body: x.Body, Span: x.Span}
			} else {
				innerExpr = x.Body
			}
			bound := mapx.NewStringMap[struct{}]()
			bound.Put(pn, struct{}{})
			freeSet := mapx.NewStringMap[struct{}]()
			freeVarsExpr(innerExpr, bound, freeSet)

			var fvNames []string
			var fvVals []IRVal
			freeSet.ForEach(func(k string, _ struct{}) {
				if v, ok := curEnv.Get(k); ok {
					fvNames = append(fvNames, k)
					fvVals = append(fvVals, v)
				}
			})

			lamIdx := len(c.funcs)
			lamFn := &IRFunc{
				Name:      c.fresh("lam"),
				Params:    []string{"__env", pn},
				IsClosure: true,
				Arity:     2,
				NumEnv:    len(fvNames),
			}
			c.funcs = append(c.funcs, lamFn)

			lamEnv := mapx.NewStringMap[IRVal]()
			var lamStmts []IRStmt
			for k, fvn := range fvNames {
				tmp := c.fresh("cap_" + fvn)
				lamStmts = append(lamStmts, IRStmt{
					Target:   tmp,
					Op:       OpField,
					Args:     []IRVal{{Kind: IRVar, Name: "__env"}},
					FieldIdx: k + 1,
				})
				lamEnv.Put(fvn, IRVal{Kind: IRVar, Name: tmp})
			}
			lamEnv.Put(pn, IRVal{Kind: IRVar, Name: pn})

			res := c.lowerExpr(innerExpr, lamEnv, &lamStmts, true, "", 0)
			lamFn.Body = &IRBlock{Stmts: lamStmts, Result: res}

			cls := c.fresh("cls")
			*curStmts = append(*curStmts, IRStmt{
				Target:  cls,
				Op:      OpClosure,
				FuncIdx: lamIdx,
				Args:    fvVals,
			})
			return IRVal{Kind: IRVar, Name: cls}
		}
		return lowerLam(0, env, stmts)

	case *minimlx.AppExpr:
		head, args := collectAppChain(x)
		if ve, ok := head.(*minimlx.VarExpr); ok {
			if ve.Name == "not" && len(args) == 1 {
				av := c.lowerExpr(args[0], env, stmts, false, "", 0)
				t := c.fresh("not")
				*stmts = append(*stmts, IRStmt{Target: t, Op: OpUn, UnOp: "not", Args: []IRVal{av}})
				return IRVal{Kind: IRVar, Name: t}
			}
			if ve.Name == "print_int" && len(args) == 1 {
				c.usesWASI = true
				av := c.lowerExpr(args[0], env, stmts, false, "", 0)
				t := c.fresh("pi")
				*stmts = append(*stmts, IRStmt{Target: t, Op: OpPrintInt, Args: []IRVal{av}})
				return IRVal{Kind: IRVar, Name: t}
			}
			if ve.Name == "print_string" && len(args) == 1 {
				c.usesWASI = true
				av := c.lowerExpr(args[0], env, stmts, false, "", 0)
				t := c.fresh("ps")
				*stmts = append(*stmts, IRStmt{Target: t, Op: OpPrintStr, Args: []IRVal{av}})
				return IRVal{Kind: IRVar, Name: t}
			}
			if ve.Name == "string_length" && len(args) == 1 {
				av := c.lowerExpr(args[0], env, stmts, false, "", 0)
				t := c.fresh("slen")
				*stmts = append(*stmts, IRStmt{Target: t, Op: OpStrLen, Args: []IRVal{av}})
				return IRVal{Kind: IRVar, Name: t}
			}
			if dirIdx, ok := c.topDirects.Get(ve.Name); ok {
				arity, _ := c.topArity.Get(ve.Name)
				if len(args) == arity {
					argVals := make([]IRVal, len(args))
					for i, a := range args {
						argVals[i] = c.lowerExpr(a, env, stmts, false, "", 0)
					}
					t := c.fresh("call")
					*stmts = append(*stmts, IRStmt{
						Target:  t,
						Op:      OpCallDirect,
						FuncIdx: dirIdx,
						Args:    argVals,
						IsTail:  isTail && ve.Name == selfName && dirIdx == selfIdx,
					})
					return IRVal{Kind: IRVar, Name: t}
				}
			}
		}

		// General curried closure application
		fnVal := c.lowerExpr(head, env, stmts, false, "", 0)
		for _, a := range args {
			av := c.lowerExpr(a, env, stmts, false, "", 0)
			t := c.fresh("app")
			*stmts = append(*stmts, IRStmt{Target: t, Op: OpCallClosure, Args: []IRVal{fnVal, av}})
			fnVal = IRVal{Kind: IRVar, Name: t}
		}
		return fnVal

	case *minimlx.MatchExpr:
		sv := c.lowerExpr(x.Scrut, env, stmts, false, "", 0)
		arms := make([]IRMatchArm, len(x.Arms))
		for i, a := range x.Arms {
			armEnv := cloneIRMap(env)
			lp := c.lowerPat(a.Pat, armEnv)
			var armStmts []IRStmt
			res := c.lowerExpr(a.Body, armEnv, &armStmts, isTail, selfName, selfIdx)
			arms[i] = IRMatchArm{
				SubPats: []IRPat{lp},
				Body:    &IRBlock{Stmts: armStmts, Result: res},
			}
		}
		t := c.fresh("mat")
		*stmts = append(*stmts, IRStmt{Target: t, Op: OpMatch, Scrut: sv, Arms: arms, IsTail: isTail})
		return IRVal{Kind: IRVar, Name: t}
	}
	return IRVal{Kind: IRUnit}
}

func (c *lowerCtx) lowerPat(p minimlx.Pat, env *mapx.Map[string, IRVal]) IRPat {
	switch x := p.(type) {
	case *minimlx.WildPat:
		return IRPat{Kind: "wild"}
	case *minimlx.UnitPat:
		return IRPat{Kind: "unit"}
	case *minimlx.VarPat:
		env.Put(x.Name, IRVal{Kind: IRVar, Name: x.Name})
		return IRPat{Kind: "var", Name: x.Name}
	case *minimlx.IntPat:
		return IRPat{Kind: "int", IntVal: x.Value}
	case *minimlx.BoolPat:
		return IRPat{Kind: "bool", BoolVal: x.Value}
	case *minimlx.StringPat:
		idx := c.internStr(x.Value)
		return IRPat{Kind: "str", StrVal: x.Value, IntVal: int64(idx)}
	case *minimlx.TuplePat:
		subs := make([]IRPat, len(x.Elems))
		for i, el := range x.Elems {
			subs[i] = c.lowerPat(el, env)
		}
		return IRPat{Kind: "tuple", Sub: subs}
	case *minimlx.RecordPat:
		subs := make([]IRPat, len(x.Fields))
		for i, f := range x.Fields {
			idx, _ := c.recFields.Get(f.Name)
			sp := c.lowerPat(f.Pat, env)
			sp.FieldIx = idx
			subs[i] = sp
		}
		return IRPat{Kind: "record", Sub: subs}
	case *minimlx.CtorPat:
		key := x.Name
		if x.Mod != "" {
			key = x.Mod + "." + x.Name
		}
		meta, _ := c.ctors.Get(key)
		var subs []IRPat
		if x.Arg != nil {
			subs = []IRPat{c.lowerPat(x.Arg, env)}
		}
		return IRPat{Kind: "ctor", CtorTag: meta.Tag, Sub: subs}
	}
	return IRPat{Kind: "wild"}
}

// OptimizeIR runs -O1 optimization passes: constant folding, algebraic simplification,
// common subexpression elimination (CSE), and dead code elimination (DCE).
func OptimizeIR(prog *IRProg) *IRProg {
	if prog == nil {
		return nil
	}
	for _, fn := range prog.Funcs {
		if fn.Body != nil {
			optBlock(fn.Body)
		}
	}
	return prog
}

func optBlock(blk *IRBlock) {
	optBlockWithConsts(blk, mapx.NewStringMap[IRVal]())
}

func optBlockWithConsts(blk *IRBlock, parentConsts *mapx.Map[string, IRVal]) {
	if blk == nil {
		return
	}
	consts := cloneIRMap(parentConsts)
	cse := mapx.NewStringMap[IRVal]()

	var resolve func(v IRVal) IRVal
	resolve = func(v IRVal) IRVal {
		for v.Kind == IRVar {
			c, ok := consts.Get(v.Name)
			if !ok {
				break
			}
			v = c
		}
		return v
	}

	var out []IRStmt
	for _, st := range blk.Stmts {
		st.Cond = resolve(st.Cond)
		st.Scrut = resolve(st.Scrut)
		for i := range st.Args {
			st.Args[i] = resolve(st.Args[i])
		}

		// Constant folding & algebraic simplification
		switch st.Op {
		case OpUn:
			a := st.Args[0]
			if st.UnOp == "-" && a.Kind == IRInt {
				consts.Put(st.Target, IRVal{Kind: IRInt, IntVal: -a.IntVal})
				continue
			}
			if st.UnOp == "not" && a.Kind == IRBool {
				consts.Put(st.Target, IRVal{Kind: IRBool, BoolVal: !a.BoolVal})
				continue
			}
			key := "un:" + st.UnOp + ":" + valKey(a)
			if prev, ok := cse.Get(key); ok {
				consts.Put(st.Target, prev)
				continue
			}
			cse.Put(key, IRVal{Kind: IRVar, Name: st.Target})

		case OpBin:
			a, b := st.Args[0], st.Args[1]
			if a.Kind == IRInt && b.Kind == IRInt {
				if folded, ok := foldIntBin(st.BinOp, a.IntVal, b.IntVal); ok {
					consts.Put(st.Target, folded)
					continue
				}
			}
			if a.Kind == IRBool && b.Kind == IRBool {
				if st.BinOp == "=" {
					consts.Put(st.Target, IRVal{Kind: IRBool, BoolVal: a.BoolVal == b.BoolVal})
					continue
				}
				if st.BinOp == "<>" {
					consts.Put(st.Target, IRVal{Kind: IRBool, BoolVal: a.BoolVal != b.BoolVal})
					continue
				}
			}
			// Algebraic identities
			if (st.BinOp == "+" && b.Kind == IRInt && b.IntVal == 0) ||
				(st.BinOp == "-" && b.Kind == IRInt && b.IntVal == 0) ||
				(st.BinOp == "*" && b.Kind == IRInt && b.IntVal == 1) ||
				(st.BinOp == "/" && b.Kind == IRInt && b.IntVal == 1) {
				consts.Put(st.Target, a)
				continue
			}
			if st.BinOp == "+" && a.Kind == IRInt && a.IntVal == 0 {
				consts.Put(st.Target, b)
				continue
			}
			if st.BinOp == "*" && ((a.Kind == IRInt && a.IntVal == 0) || (b.Kind == IRInt && b.IntVal == 0)) {
				consts.Put(st.Target, IRVal{Kind: IRInt, IntVal: 0})
				continue
			}
			if st.BinOp == "*" && a.Kind == IRInt && a.IntVal == 1 {
				consts.Put(st.Target, b)
				continue
			}
			key := "bin:" + st.BinOp + ":" + valKey(a) + ":" + valKey(b)
			if prev, ok := cse.Get(key); ok {
				consts.Put(st.Target, prev)
				continue
			}
			cse.Put(key, IRVal{Kind: IRVar, Name: st.Target})

		case OpIf:
			if st.Cond.Kind == IRBool {
				var chosen *IRBlock
				if st.Cond.BoolVal {
					chosen = st.Then
				} else {
					chosen = st.Else
				}
				optBlockWithConsts(chosen, consts)
				for _, cs := range chosen.Stmts {
					out = append(out, cs)
				}
				consts.Put(st.Target, resolve(chosen.Result))
				continue
			}
			optBlockWithConsts(st.Then, consts)
			optBlockWithConsts(st.Else, consts)

		case OpMatch:
			for i := range st.Arms {
				optBlockWithConsts(st.Arms[i].Body, consts)
			}
		}
		out = append(out, st)
	}

	blk.Result = resolve(blk.Result)

	// Dead Code Elimination (DCE): remove pure statements whose target is never used.
	used := mapx.NewStringMap[struct{}]()
	markValUsed(blk.Result, used)
	kept := make([]IRStmt, 0, len(out))
	for i := len(out) - 1; i >= 0; i-- {
		st := out[i]
		_, isUsed := used.Get(st.Target)
		if !isUsed && isPureStmt(st) {
			continue
		}
		markStmtUses(st, used)
		kept = append(kept, st)
	}
	for i, j := 0, len(kept)-1; i < j; i, j = i+1, j-1 {
		kept[i], kept[j] = kept[j], kept[i]
	}
	blk.Stmts = kept
}

func valKey(v IRVal) string {
	switch v.Kind {
	case IRVar:
		return "v:" + v.Name
	case IRInt:
		return "i:" + strconv.FormatInt(v.IntVal, 10)
	case IRBool:
		if v.BoolVal {
			return "b:1"
		}
		return "b:0"
	case IRUnit:
		return "u"
	default:
		return "s:" + v.StrVal
	}
}

func foldIntBin(op string, a, b int64) (IRVal, bool) {
	switch op {
	case "+":
		return IRVal{Kind: IRInt, IntVal: a + b}, true
	case "-":
		return IRVal{Kind: IRInt, IntVal: a - b}, true
	case "*":
		return IRVal{Kind: IRInt, IntVal: a * b}, true
	case "/":
		if b == 0 {
			return IRVal{}, false
		}
		return IRVal{Kind: IRInt, IntVal: a / b}, true
	case "%":
		if b == 0 {
			return IRVal{}, false
		}
		return IRVal{Kind: IRInt, IntVal: a % b}, true
	case "=":
		return IRVal{Kind: IRBool, BoolVal: a == b}, true
	case "<>":
		return IRVal{Kind: IRBool, BoolVal: a != b}, true
	case "<":
		return IRVal{Kind: IRBool, BoolVal: a < b}, true
	case "<=":
		return IRVal{Kind: IRBool, BoolVal: a <= b}, true
	case ">":
		return IRVal{Kind: IRBool, BoolVal: a > b}, true
	case ">=":
		return IRVal{Kind: IRBool, BoolVal: a >= b}, true
	}
	return IRVal{}, false
}

func isPureStmt(st IRStmt) bool {
	switch st.Op {
	case OpAtom, OpUn, OpTuple, OpRecord, OpField, OpCtor, OpClosure, OpStrLen:
		return true
	case OpBin:
		return st.BinOp != "/" && st.BinOp != "%"
	default:
		return false
	}
}

func markValUsed(v IRVal, used *mapx.Map[string, struct{}]) {
	if v.Kind == IRVar {
		used.Put(v.Name, struct{}{})
	}
}

func markBlockUses(b *IRBlock, used *mapx.Map[string, struct{}]) {
	if b == nil {
		return
	}
	markValUsed(b.Result, used)
	for _, st := range b.Stmts {
		markStmtUses(st, used)
	}
}

func markStmtUses(st IRStmt, used *mapx.Map[string, struct{}]) {
	markValUsed(st.Cond, used)
	markValUsed(st.Scrut, used)
	for _, a := range st.Args {
		markValUsed(a, used)
	}
	markBlockUses(st.Then, used)
	markBlockUses(st.Else, used)
	for _, arm := range st.Arms {
		markBlockUses(arm.Body, used)
	}
}
