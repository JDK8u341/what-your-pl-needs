package minimlx

import (
	"strconv"
	"strings"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/diagx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/graphx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
)

// SpanCoord holds 1-based line/col coordinates for diagnostics.
type SpanCoord struct {
	File      string
	StartLine int
	StartCol  int
	EndLine   int
	EndCol    int
}

// Diagnostic represents a compiler diagnostic with source span and optional counterexample.
type Diagnostic struct {
	Code           string
	Severity       string // "error" | "warning"
	Message        string
	ByteSpan       ByteSpan
	Span           SpanCoord
	Counterexample string
}

// BindingType records an inferred top-level binding name and its canonical type string.
type BindingType struct {
	Name string
	Type string
}

// CheckResult holds the full outcome of type-checking a MiniML source file.
type CheckResult struct {
	OK          bool
	Bindings    []BindingType
	Diagnostics []Diagnostic
	Program     *Program
}

// Type represents a Hindley-Milner semantic type.
type Type interface {
	typeNode()
}

type TPrim struct{ Name string } // "int", "bool", "string", "unit"
type TVar struct {
	ID    int
	Level int
	Link  Type
}
type TArrow struct {
	From Type
	To   Type
}
type TTuple struct {
	Elems []Type
}
type TCon struct {
	Name string
	Args []Type
}

func (*TPrim) typeNode()  {}
func (*TVar) typeNode()   {}
func (*TArrow) typeNode() {}
func (*TTuple) typeNode() {}
func (*TCon) typeNode()   {}

var (
	TyInt    Type = &TPrim{Name: "int"}
	TyBool   Type = &TPrim{Name: "bool"}
	TyString Type = &TPrim{Name: "string"}
	TyUnit   Type = &TPrim{Name: "unit"}
)

// Scheme represents a universally quantified polymorphic type.
type Scheme struct {
	Vars []int
	Body Type
}

func Prune(t Type) Type {
	if tv, ok := t.(*TVar); ok && tv.Link != nil {
		root := Prune(tv.Link)
		tv.Link = root
		return root
	}
	return t
}

func occurs(vID, level int, t Type) bool {
	t = Prune(t)
	switch x := t.(type) {
	case *TVar:
		if x.ID == vID {
			return true
		}
		if x.Level > level {
			x.Level = level
		}
		return false
	case *TArrow:
		return occurs(vID, level, x.From) || occurs(vID, level, x.To)
	case *TTuple:
		for _, el := range x.Elems {
			if occurs(vID, level, el) {
				return true
			}
		}
		return false
	case *TCon:
		for _, a := range x.Args {
			if occurs(vID, level, a) {
				return true
			}
		}
		return false
	default:
		return false
	}
}

type unifyErr struct {
	code string
	msg  string
}

func (e *unifyErr) Error() string { return e.msg }

func unify(a, b Type) error {
	a = Prune(a)
	b = Prune(b)
	if a == b {
		return nil
	}
	if va, ok := a.(*TVar); ok {
		if vb, okB := b.(*TVar); okB && va.ID == vb.ID {
			return nil
		}
		if occurs(va.ID, va.Level, b) {
			return &unifyErr{code: "E_OCCURS_CHECK", msg: "infinite type: occurs check failed (" + FormatType(a) + " vs " + FormatType(b) + ")"}
		}
		va.Link = b
		return nil
	}
	if vb, ok := b.(*TVar); ok {
		if occurs(vb.ID, vb.Level, a) {
			return &unifyErr{code: "E_OCCURS_CHECK", msg: "infinite type: occurs check failed (" + FormatType(a) + " vs " + FormatType(b) + ")"}
		}
		vb.Link = a
		return nil
	}

	switch xa := a.(type) {
	case *TPrim:
		if xb, ok := b.(*TPrim); ok && xa.Name == xb.Name {
			return nil
		}
	case *TArrow:
		if xb, ok := b.(*TArrow); ok {
			if err := unify(xa.From, xb.From); err != nil {
				return err
			}
			return unify(xa.To, xb.To)
		}
	case *TTuple:
		if xb, ok := b.(*TTuple); ok && len(xa.Elems) == len(xb.Elems) {
			for i := range xa.Elems {
				if err := unify(xa.Elems[i], xb.Elems[i]); err != nil {
					return err
				}
			}
			return nil
		}
	case *TCon:
		if xb, ok := b.(*TCon); ok && xa.Name == xb.Name && len(xa.Args) == len(xb.Args) {
			for i := range xa.Args {
				if err := unify(xa.Args[i], xb.Args[i]); err != nil {
					return err
				}
			}
			return nil
		}
	}
	return &unifyErr{code: "E_TYPE_MISMATCH", msg: "type mismatch: expected " + FormatType(a) + ", got " + FormatType(b)}
}

// FormatType formats a Type with canonical left-to-right 'a, 'b, ... type variable names.
func FormatType(t Type) string {
	names := mapx.New[int, string](func(k int) uint64 { return uint64(k) * 0x9e3779b97f4a7c15 }, func(a, b int) bool { return a == b })
	nextIdx := 0
	return formatTypePrec(t, 0, names, &nextIdx)
}

func FormatScheme(s Scheme) string {
	return FormatType(s.Body)
}

func typeVarName(idx int) string {
	if idx < 26 {
		return "'" + string(rune('a'+idx))
	}
	return "'t" + strconv.Itoa(idx-25)
}

func formatTypePrec(t Type, prec int, names *mapx.Map[int, string], nextIdx *int) string {
	t = Prune(t)
	switch x := t.(type) {
	case *TPrim:
		return x.Name
	case *TVar:
		if nm, ok := names.Get(x.ID); ok {
			return nm
		}
		nm := typeVarName(*nextIdx)
		*nextIdx++
		names.Put(x.ID, nm)
		return nm
	case *TArrow:
		s := formatTypePrec(x.From, 1, names, nextIdx) + " -> " + formatTypePrec(x.To, 0, names, nextIdx)
		if prec > 0 {
			return "(" + s + ")"
		}
		return s
	case *TTuple:
		var parts []string
		for _, el := range x.Elems {
			parts = append(parts, formatTypePrec(el, 2, names, nextIdx))
		}
		s := strings.Join(parts, " * ")
		if prec > 1 {
			return "(" + s + ")"
		}
		return s
	case *TCon:
		if len(x.Args) == 0 {
			return x.Name
		}
		if len(x.Args) == 1 {
			return formatTypePrec(x.Args[0], 2, names, nextIdx) + " " + x.Name
		}
		var parts []string
		for _, a := range x.Args {
			parts = append(parts, formatTypePrec(a, 0, names, nextIdx))
		}
		return "(" + strings.Join(parts, ", ") + ") " + x.Name
	default:
		return "?"
	}
}

type typeKind uint8

const (
	tkPrim typeKind = iota
	tkADT
	tkRecord
	tkAlias
)

type ctorDef struct {
	Name   string
	HasArg bool
	Arg    Type
	Ret    Type
	Vars   []int
}

type fieldDef struct {
	Name string
	Type Type
}

type typeDef struct {
	Name   string
	Kind   typeKind
	Params []int
	Ctors  []ctorDef
	Fields []fieldDef
	Alias  Type
}

type moduleEnv struct {
	Name    string
	Parent  *moduleEnv
	Vals    *mapx.Map[string, Scheme]
	Types   *mapx.Map[string, *typeDef]
	Ctors   *mapx.Map[string, *ctorDef]
	Fields  *mapx.Map[string, *typeDef]
	Modules *mapx.Map[string, *moduleEnv]
}

func newModuleEnv(name string) *moduleEnv {
	return &moduleEnv{
		Name:    name,
		Vals:    mapx.NewStringMap[Scheme](),
		Types:   mapx.NewStringMap[*typeDef](),
		Ctors:   mapx.NewStringMap[*ctorDef](),
		Fields:  mapx.NewStringMap[*typeDef](),
		Modules: mapx.NewStringMap[*moduleEnv](),
	}
}

func (e *moduleEnv) child() *moduleEnv {
	return &moduleEnv{
		Name:   e.Name,
		Parent: e,
		Vals:   mapx.NewStringMap[Scheme](),
	}
}

func (e *moduleEnv) getVal(k string) (Scheme, bool) {
	for cur := e; cur != nil; cur = cur.Parent {
		if cur.Vals != nil {
			if v, ok := cur.Vals.Get(k); ok {
				return v, true
			}
		}
	}
	return Scheme{}, false
}

func (e *moduleEnv) putVal(k string, v Scheme) {
	if e.Vals == nil {
		e.Vals = mapx.NewStringMap[Scheme]()
	}
	e.Vals.Put(k, v)
}

func (e *moduleEnv) getType(k string) (*typeDef, bool) {
	for cur := e; cur != nil; cur = cur.Parent {
		if cur.Types != nil {
			if v, ok := cur.Types.Get(k); ok {
				return v, true
			}
		}
	}
	return nil, false
}

func (e *moduleEnv) getCtor(k string) (*ctorDef, bool) {
	for cur := e; cur != nil; cur = cur.Parent {
		if cur.Ctors != nil {
			if v, ok := cur.Ctors.Get(k); ok {
				return v, true
			}
		}
	}
	return nil, false
}

func (e *moduleEnv) getField(k string) (*typeDef, bool) {
	for cur := e; cur != nil; cur = cur.Parent {
		if cur.Fields != nil {
			if v, ok := cur.Fields.Get(k); ok {
				return v, true
			}
		}
	}
	return nil, false
}

func (e *moduleEnv) getModule(k string) (*moduleEnv, bool) {
	for cur := e; cur != nil; cur = cur.Parent {
		if cur.Modules != nil {
			if v, ok := cur.Modules.Get(k); ok {
				return v, true
			}
		}
	}
	return nil, false
}

func (e *moduleEnv) clone() *moduleEnv {
	return e.child()
}

type inferer struct {
	file       string
	sf         *diagx.SourceFile
	nextID     int
	diags      []Diagnostic
	aliasG     *graphx.Graph
	aliasSpans *mapx.Map[string, ByteSpan]
}

func (inf *inferer) freshTVar(level int) *TVar {
	id := inf.nextID
	inf.nextID++
	return &TVar{ID: id, Level: level}
}

func (inf *inferer) emitDiag(code, sev, msg string, sp ByteSpan, cex string) {
	if sp.Start < 0 {
		sp.Start = 0
	}
	if sp.End < sp.Start {
		sp.End = sp.Start
	}
	var sc SpanCoord
	sc.File = inf.file
	if inf.sf != nil {
		s := sp.Start
		e := sp.End
		if s > len(inf.sf.Data) {
			s = len(inf.sf.Data)
		}
		if e > len(inf.sf.Data) {
			e = len(inf.sf.Data)
		}
		c1 := inf.sf.ProjectOffset(s, 4)
		c2 := inf.sf.ProjectOffset(e, 4)
		sc.StartLine = c1.Line
		sc.StartCol = c1.CharCol
		sc.EndLine = c2.Line
		sc.EndCol = c2.CharCol
	}
	inf.diags = append(inf.diags, Diagnostic{
		Code:           code,
		Severity:       sev,
		Message:        msg,
		ByteSpan:       sp,
		Span:           sc,
		Counterexample: cex,
	})
}

func (inf *inferer) generalize(level int, t Type) Scheme {
	var vars []int
	seen := mapx.New[int, struct{}](func(k int) uint64 { return uint64(k) * 0x9e3779b97f4a7c15 }, func(a, b int) bool { return a == b })
	var collect func(Type)
	collect = func(cur Type) {
		cur = Prune(cur)
		switch x := cur.(type) {
		case *TVar:
			if x.Level > level {
				if _, ok := seen.Get(x.ID); !ok {
					seen.Put(x.ID, struct{}{})
					vars = append(vars, x.ID)
				}
			}
		case *TArrow:
			collect(x.From)
			collect(x.To)
		case *TTuple:
			for _, el := range x.Elems {
				collect(el)
			}
		case *TCon:
			for _, a := range x.Args {
				collect(a)
			}
		}
	}
	collect(t)
	return Scheme{Vars: vars, Body: t}
}

func (inf *inferer) instantiate(sc Scheme, level int) Type {
	if len(sc.Vars) == 0 {
		return sc.Body
	}
	subst := mapx.New[int, Type](func(k int) uint64 { return uint64(k) * 0x9e3779b97f4a7c15 }, func(a, b int) bool { return a == b })
	for _, vid := range sc.Vars {
		subst.Put(vid, inf.freshTVar(level))
	}
	return substType(sc.Body, subst)
}

func substType(t Type, subst *mapx.Map[int, Type]) Type {
	t = Prune(t)
	switch x := t.(type) {
	case *TVar:
		if rep, ok := subst.Get(x.ID); ok {
			return rep
		}
		return x
	case *TArrow:
		return &TArrow{From: substType(x.From, subst), To: substType(x.To, subst)}
	case *TTuple:
		elems := make([]Type, len(x.Elems))
		for i, el := range x.Elems {
			elems[i] = substType(el, subst)
		}
		return &TTuple{Elems: elems}
	case *TCon:
		args := make([]Type, len(x.Args))
		for i, a := range x.Args {
			args[i] = substType(a, subst)
		}
		return &TCon{Name: x.Name, Args: args}
	default:
		return t
	}
}

func isValue(e Expr) bool {
	switch x := e.(type) {
	case *UnitExpr, *IntLitExpr, *BoolLitExpr, *StringLitExpr, *VarExpr, *QualExpr, *FunExpr:
		return true
	case *TupleExpr:
		for _, el := range x.Elems {
			if !isValue(el) {
				return false
			}
		}
		return true
	case *RecordExpr:
		for _, f := range x.Fields {
			if !isValue(f.Val) {
				return false
			}
		}
		return true
	case *CtorExpr:
		return x.Arg == nil || isValue(x.Arg)
	case *AnnotExpr:
		return isValue(x.Expr)
	default:
		return false
	}
}

// TypeCheck parses, resolves modules/types, runs Hindley-Milner type inference and
// Maranget pattern exhaustiveness checks on MiniML source.
func TypeCheck(file, src string) *CheckResult {
	sf, _ := diagx.NewSourceFile(file, []byte(src))
	inf := &inferer{
		file:       file,
		sf:         sf,
		aliasG:     graphx.NewEmptyGraph(),
		aliasSpans: mapx.NewStringMap[ByteSpan](),
	}
	prog, parseErrs := ParseProgram(src)
	for _, pe := range parseErrs {
		inf.emitDiag(pe.Code, "error", pe.Message, pe.Span, "")
	}

	env := newModuleEnv("")
	initBuiltins(env)

	bindings := inf.checkDecls(env, "", prog.Decls, 0)
	if prog.Expr != nil {
		_ = inf.inferExpr(env, prog.Expr, 0)
	}

	// Check type alias cycles via #38 graphx.
	cyc := graphx.FindShortestCycle(inf.aliasG)
	if cyc.HasCycle {
		span := ByteSpan{}
		for _, name := range cyc.Cycle {
			if s, ok := inf.aliasSpans.Get(name); ok {
				span = s
				break
			}
		}
		inf.emitDiag("E_CYCLIC_TYPE", "error", "cyclic type alias dependency: "+strings.Join(cyc.Cycle, " -> "), span, "")
	}

	hasErr := false
	for _, d := range inf.diags {
		if d.Severity == "error" {
			hasErr = true
			break
		}
	}
	return &CheckResult{
		OK:          !hasErr,
		Bindings:    bindings,
		Diagnostics: inf.diags,
		Program:     prog,
	}
}

func initBuiltins(env *moduleEnv) {
	env.Types.Put("int", &typeDef{Name: "int", Kind: tkPrim})
	env.Types.Put("bool", &typeDef{Name: "bool", Kind: tkPrim})
	env.Types.Put("string", &typeDef{Name: "string", Kind: tkPrim})
	env.Types.Put("unit", &typeDef{Name: "unit", Kind: tkPrim})
	env.Vals.Put("not", Scheme{Body: &TArrow{From: TyBool, To: TyBool}})
	env.Vals.Put("print_int", Scheme{Body: &TArrow{From: TyInt, To: TyUnit}})
	env.Vals.Put("print_string", Scheme{Body: &TArrow{From: TyString, To: TyUnit}})
	env.Vals.Put("string_length", Scheme{Body: &TArrow{From: TyString, To: TyInt}})
}

func (inf *inferer) checkDecls(env *moduleEnv, prefix string, decls []Decl, level int) []BindingType {
	var bindings []BindingType
	for _, d := range decls {
		switch x := d.(type) {
		case *TypeDecl:
			inf.processTypeDecl(env, prefix, x)
		case *LetDecl:
			ty := inf.inferLetDecl(env, x, level)
			if x.Name != "_" {
				bindings = append(bindings, BindingType{Name: x.Name, Type: FormatType(ty)})
			}
		case *ModuleDecl:
			if _, dup := env.Modules.Get(x.Name); dup {
				inf.emitDiag("E_DUP_MODULE", "error", "duplicate module "+x.Name, x.Span, "")
			}
			modEnv := newModuleEnv(x.Name)
			modEnv.Parent = env
			subPrefix := x.Name
			if prefix != "" {
				subPrefix = prefix + "." + x.Name
			}
			_ = inf.checkDecls(modEnv, subPrefix, x.Decls, level)
			env.Modules.Put(x.Name, modEnv)
		case *OpenDecl:
			m, ok := env.getModule(x.Name)
			if !ok {
				inf.emitDiag("E_UNBOUND_MODULE", "error", "unbound module "+x.Name, x.Span, "")
				continue
			}
			m.Vals.ForEach(func(k string, v Scheme) { env.Vals.Put(k, v) })
			m.Types.ForEach(func(k string, v *typeDef) { env.Types.Put(k, v) })
			m.Ctors.ForEach(func(k string, v *ctorDef) { env.Ctors.Put(k, v) })
			m.Fields.ForEach(func(k string, v *typeDef) { env.Fields.Put(k, v) })
			m.Modules.ForEach(func(k string, v *moduleEnv) { env.Modules.Put(k, v) })
		}
	}
	return bindings
}

func (inf *inferer) processTypeDecl(env *moduleEnv, prefix string, td *TypeDecl) {
	paramMap := mapx.NewStringMap[*TVar]()
	paramIDs := make([]int, len(td.Params))
	paramArgs := make([]Type, len(td.Params))
	for i, pn := range td.Params {
		tv := inf.freshTVar(0)
		paramMap.Put(pn, tv)
		paramIDs[i] = tv.ID
		paramArgs[i] = tv
	}
	qualName := td.Name
	if prefix != "" {
		qualName = prefix + "." + td.Name
	}

	def := &typeDef{
		Name:   qualName,
		Params: paramIDs,
	}
	// Pre-register for recursive ADT/Record references.
	env.Types.Put(td.Name, def)

	switch rhs := td.RHS.(type) {
	case *AliasRHS:
		def.Kind = tkAlias
		_ = inf.aliasG.AddNode(qualName, 1)
		inf.aliasSpans.Put(qualName, td.Span)
		inf.collectTypeRefs(env, prefix, qualName, rhs.Type)
		target := inf.resolveTypeExpr(env, rhs.Type, paramMap, 0)
		def.Alias = target
	case *VariantRHS:
		def.Kind = tkADT
		retTy := &TCon{Name: td.Name, Args: paramArgs}
		for _, c := range rhs.Ctors {
			var argTy Type
			hasArg := c.Arg != nil
			if hasArg {
				argTy = inf.resolveTypeExpr(env, c.Arg, paramMap, 0)
			}
			cd := ctorDef{
				Name:   c.Name,
				HasArg: hasArg,
				Arg:    argTy,
				Ret:    retTy,
				Vars:   paramIDs,
			}
			def.Ctors = append(def.Ctors, cd)
			env.Ctors.Put(c.Name, &def.Ctors[len(def.Ctors)-1])
		}
	case *RecordRHS:
		def.Kind = tkRecord
		for _, f := range rhs.Fields {
			fty := inf.resolveTypeExpr(env, f.Type, paramMap, 0)
			def.Fields = append(def.Fields, fieldDef{Name: f.Name, Type: fty})
			env.Fields.Put(f.Name, def)
		}
	}
}

func (inf *inferer) collectTypeRefs(env *moduleEnv, prefix, from string, te TypeExpr) {
	switch x := te.(type) {
	case *TNameExpr:
		// Use actual resolved names across modules. For an unresolved forward
		// reference, retain a qualified syntactic name so a later declaration
		// can close an alias cycle without conflating unrelated local names.
		name := x.Name
		target := env
		if len(x.ModPath) > 0 {
			name = strings.Join(x.ModPath, ".") + "." + x.Name
			for i, part := range x.ModPath {
				var sub *moduleEnv
				var ok bool
				if i == 0 {
					sub, ok = target.getModule(part)
				} else {
					sub, ok = target.Modules.Get(part)
				}
				if !ok {
					target = nil
					break
				}
				target = sub
			}
		}
		if prefix != "" {
			name = prefix + "." + name
		}
		if target != nil {
			var td *typeDef
			var ok bool
			if len(x.ModPath) == 0 {
				td, ok = target.getType(x.Name)
			} else {
				td, ok = target.Types.Get(x.Name)
			}
			if ok {
				name = td.Name
			}
		}
		_ = inf.aliasG.AddNode(name, 1)
		_ = inf.aliasG.AddEdge(from, name)
		for _, a := range x.Args {
			inf.collectTypeRefs(env, prefix, from, a)
		}
	case *TArrowExpr:
		inf.collectTypeRefs(env, prefix, from, x.From)
		inf.collectTypeRefs(env, prefix, from, x.To)
	case *TTupleExpr:
		for _, el := range x.Elems {
			inf.collectTypeRefs(env, prefix, from, el)
		}
	}
}

func (inf *inferer) resolveTypeExpr(env *moduleEnv, te TypeExpr, params *mapx.Map[string, *TVar], level int) Type {
	if te == nil {
		return inf.freshTVar(level)
	}
	switch x := te.(type) {
	case *TVarExpr:
		if tv, ok := params.Get(x.Name); ok {
			return tv
		}
		tv := inf.freshTVar(level)
		params.Put(x.Name, tv)
		return tv
	case *TArrowExpr:
		return &TArrow{
			From: inf.resolveTypeExpr(env, x.From, params, level),
			To:   inf.resolveTypeExpr(env, x.To, params, level),
		}
	case *TTupleExpr:
		elems := make([]Type, len(x.Elems))
		for i, el := range x.Elems {
			elems[i] = inf.resolveTypeExpr(env, el, params, level)
		}
		return &TTuple{Elems: elems}
	case *TNameExpr:
		curEnv := env
		for idx, mname := range x.ModPath {
			var sub *moduleEnv
			var ok bool
			if idx == 0 {
				sub, ok = curEnv.getModule(mname)
			} else {
				sub, ok = curEnv.Modules.Get(mname)
			}
			if !ok {
				inf.emitDiag("E_UNBOUND_MODULE", "error", "unbound module "+mname, x.Span, "")
				return inf.freshTVar(level)
			}
			curEnv = sub
		}
		var td *typeDef
		var ok bool
		if len(x.ModPath) > 0 {
			td, ok = curEnv.Types.Get(x.Name)
		} else {
			td, ok = curEnv.getType(x.Name)
		}
		if !ok {
			inf.emitDiag("E_UNBOUND_TYPE", "error", "unbound type "+x.Name, x.Span, "")
			return inf.freshTVar(level)
		}
		if len(x.Args) != len(td.Params) {
			inf.emitDiag("E_TYPE_ARITY", "error", "type constructor "+x.Name+" arity mismatch", x.Span, "")
			return inf.freshTVar(level)
		}
		args := make([]Type, len(x.Args))
		for i, a := range x.Args {
			args[i] = inf.resolveTypeExpr(env, a, params, level)
		}
		if td.Kind == tkPrim {
			switch x.Name {
			case "int":
				return TyInt
			case "bool":
				return TyBool
			case "string":
				return TyString
			case "unit":
				return TyUnit
			}
		}
		if td.Kind == tkAlias && td.Alias != nil {
			subst := mapx.New[int, Type](func(k int) uint64 { return uint64(k) * 0x9e3779b97f4a7c15 }, func(a, b int) bool { return a == b })
			for i, pid := range td.Params {
				subst.Put(pid, args[i])
			}
			return substType(td.Alias, subst)
		}
		return &TCon{Name: x.Name, Args: args}
	default:
		return inf.freshTVar(level)
	}
}

func (inf *inferer) unifyAt(a, b Type, sp ByteSpan) bool {
	if err := unify(a, b); err != nil {
		if ue, ok := err.(*unifyErr); ok {
			inf.emitDiag(ue.code, "error", ue.msg, sp, "")
		} else {
			inf.emitDiag("E_TYPE_MISMATCH", "error", err.Error(), sp, "")
		}
		return false
	}
	return true
}

func (inf *inferer) inferLetDecl(env *moduleEnv, ld *LetDecl, level int) Type {
	sub := env.clone()
	newLevel := level + 1
	var bindExpr Expr = ld.Body
	if len(ld.Params) > 0 {
		bindExpr = &FunExpr{Params: ld.Params, Body: ld.Body, Span: ld.Span}
	}

	var recTV Type
	if ld.Rec {
		recTV = inf.freshTVar(newLevel)
		sub.Vals.Put(ld.Name, Scheme{Body: recTV})
	}

	t := inf.inferExpr(sub, bindExpr, newLevel)
	if ld.RetAnn != nil {
		annTy := inf.resolveTypeExpr(sub, ld.RetAnn, mapx.NewStringMap[*TVar](), newLevel)
		// If params were given, RetAnn annotates the return type of the body, not the whole arrow!
		if len(ld.Params) > 0 {
			retPart := t
			for range ld.Params {
				if arr, ok := Prune(retPart).(*TArrow); ok {
					retPart = arr.To
				}
			}
			inf.unifyAt(annTy, retPart, ld.Span)
		} else {
			inf.unifyAt(annTy, t, ld.Span)
		}
	}
	if ld.Rec {
		inf.unifyAt(recTV, t, ld.Span)
	}

	var sc Scheme
	if isValue(bindExpr) || ld.Rec {
		sc = inf.generalize(level, t)
	} else {
		// Value restriction: keep non-values monomorphic!
		sc = Scheme{Body: t}
	}
	if ld.Name != "_" {
		env.Vals.Put(ld.Name, sc)
	}
	return t
}

func (inf *inferer) inferExpr(env *moduleEnv, e Expr, level int) Type {
	if e == nil {
		return inf.freshTVar(level)
	}
	switch x := e.(type) {
	case *UnitExpr:
		return TyUnit
	case *IntLitExpr:
		return TyInt
	case *BoolLitExpr:
		return TyBool
	case *StringLitExpr:
		return TyString
	case *VarExpr:
		sc, ok := env.getVal(x.Name)
		if !ok {
			inf.emitDiag("E_UNBOUND_IDENT", "error", "unbound identifier "+x.Name, x.Span, "")
			return inf.freshTVar(level)
		}
		return inf.instantiate(sc, level)
	case *QualExpr:
		m, ok := env.getModule(x.Mod)
		if !ok {
			inf.emitDiag("E_UNBOUND_MODULE", "error", "unbound module "+x.Mod, x.Span, "")
			return inf.freshTVar(level)
		}
		sc, ok := m.Vals.Get(x.Name)
		if !ok {
			inf.emitDiag("E_UNBOUND_IDENT", "error", "unbound identifier "+x.Mod+"."+x.Name, x.Span, "")
			return inf.freshTVar(level)
		}
		return inf.instantiate(sc, level)

	case *FunExpr:
		sub := env.clone()
		paramTypes := make([]Type, len(x.Params))
		annParams := mapx.NewStringMap[*TVar]()
		for i, p := range x.Params {
			var pt Type
			if p.IsUnit {
				pt = TyUnit
			} else if p.Ann != nil {
				pt = inf.resolveTypeExpr(sub, p.Ann, annParams, level)
			} else {
				pt = inf.freshTVar(level)
			}
			paramTypes[i] = pt
			if !p.IsUnit && p.Name != "_" {
				sub.Vals.Put(p.Name, Scheme{Body: pt})
			}
		}
		resTy := inf.inferExpr(sub, x.Body, level)
		for i := len(paramTypes) - 1; i >= 0; i-- {
			resTy = &TArrow{From: paramTypes[i], To: resTy}
		}
		return resTy

	case *AppExpr:
		fnTy := inf.inferExpr(env, x.Fn, level)
		argTy := inf.inferExpr(env, x.Arg, level)
		retTy := inf.freshTVar(level)
		inf.unifyAt(fnTy, &TArrow{From: argTy, To: retTy}, x.Span)
		return Prune(retTy)

	case *UnExpr:
		argTy := inf.inferExpr(env, x.Arg, level)
		if x.Op == "-" {
			inf.unifyAt(TyInt, argTy, x.Span)
			return TyInt
		}
		if x.Op == "not" {
			inf.unifyAt(TyBool, argTy, x.Span)
			return TyBool
		}
		return inf.freshTVar(level)

	case *BinExpr:
		lt := inf.inferExpr(env, x.Left, level)
		rt := inf.inferExpr(env, x.Right, level)
		switch x.Op {
		case "+", "-", "*", "/", "%":
			inf.unifyAt(TyInt, lt, x.Left.ExprSpan())
			inf.unifyAt(TyInt, rt, x.Right.ExprSpan())
			return TyInt
		case "^":
			inf.unifyAt(TyString, lt, x.Left.ExprSpan())
			inf.unifyAt(TyString, rt, x.Right.ExprSpan())
			return TyString
		case "&&", "||":
			inf.unifyAt(TyBool, lt, x.Left.ExprSpan())
			inf.unifyAt(TyBool, rt, x.Right.ExprSpan())
			return TyBool
		case "=", "<>", "<", "<=", ">", ">=":
			inf.unifyAt(lt, rt, x.Span)
			return TyBool
		}
		return inf.freshTVar(level)

	case *LetExpr:
		sub := env.clone()
		newLevel := level + 1
		var bindExpr Expr = x.Bind
		if len(x.Params) > 0 {
			bindExpr = &FunExpr{Params: x.Params, Body: x.Bind, Span: x.Span}
		}
		var recTV Type
		if x.Rec {
			recTV = inf.freshTVar(newLevel)
			sub.Vals.Put(x.Name, Scheme{Body: recTV})
		}
		bt := inf.inferExpr(sub, bindExpr, newLevel)
		if x.RetAnn != nil {
			annTy := inf.resolveTypeExpr(sub, x.RetAnn, mapx.NewStringMap[*TVar](), newLevel)
			if len(x.Params) > 0 {
				retPart := bt
				for range x.Params {
					if arr, ok := Prune(retPart).(*TArrow); ok {
						retPart = arr.To
					}
				}
				inf.unifyAt(annTy, retPart, x.Span)
			} else {
				inf.unifyAt(annTy, bt, x.Span)
			}
		}
		if x.Rec {
			inf.unifyAt(recTV, bt, x.Span)
		}
		var sc Scheme
		if isValue(bindExpr) || x.Rec {
			sc = inf.generalize(level, bt)
		} else {
			sc = Scheme{Body: bt}
		}
		inEnv := env.clone()
		if x.Name != "_" {
			inEnv.Vals.Put(x.Name, sc)
		}
		return inf.inferExpr(inEnv, x.In, level)

	case *IfExpr:
		ct := inf.inferExpr(env, x.Cond, level)
		inf.unifyAt(TyBool, ct, x.Cond.ExprSpan())
		tt := inf.inferExpr(env, x.Then, level)
		et := inf.inferExpr(env, x.Else, level)
		inf.unifyAt(tt, et, x.Span)
		return Prune(tt)

	case *TupleExpr:
		elems := make([]Type, len(x.Elems))
		for i, el := range x.Elems {
			elems[i] = inf.inferExpr(env, el, level)
		}
		return &TTuple{Elems: elems}

	case *RecordExpr:
		if len(x.Fields) == 0 {
			inf.emitDiag("E_EMPTY_RECORD", "error", "empty record literal", x.Span, "")
			return inf.freshTVar(level)
		}
		td, ok := env.getField(x.Fields[0].Name)
		if !ok {
			inf.emitDiag("E_UNBOUND_FIELD", "error", "unbound record field "+x.Fields[0].Name, x.Fields[0].Span, "")
			return inf.freshTVar(level)
		}
		subst := mapx.New[int, Type](func(k int) uint64 { return uint64(k) * 0x9e3779b97f4a7c15 }, func(a, b int) bool { return a == b })
		args := make([]Type, len(td.Params))
		for i, pid := range td.Params {
			tv := inf.freshTVar(level)
			subst.Put(pid, tv)
			args[i] = tv
		}
		seenFields := mapx.NewStringMap[bool]()
		for _, fi := range x.Fields {
			seenFields.Put(fi.Name, true)
			valTy := inf.inferExpr(env, fi.Val, level)
			var wantTy Type
			found := false
			for _, fdef := range td.Fields {
				if fdef.Name == fi.Name {
					wantTy = substType(fdef.Type, subst)
					found = true
					break
				}
			}
			if !found {
				inf.emitDiag("E_UNBOUND_FIELD", "error", "field "+fi.Name+" does not belong to record "+td.Name, fi.Span, "")
			} else {
				inf.unifyAt(wantTy, valTy, fi.Span)
			}
		}
		for _, fdef := range td.Fields {
			if _, ok := seenFields.Get(fdef.Name); !ok {
				inf.emitDiag("E_MISSING_FIELD", "error", "missing record field "+fdef.Name, x.Span, "")
			}
		}
		return &TCon{Name: baseTypeName(td.Name), Args: args}

	case *FieldExpr:
		recvTy := inf.inferExpr(env, x.Recv, level)
		td, ok := env.getField(x.Field)
		if !ok {
			inf.emitDiag("E_UNBOUND_FIELD", "error", "unbound field "+x.Field, x.Span, "")
			return inf.freshTVar(level)
		}
		subst := mapx.New[int, Type](func(k int) uint64 { return uint64(k) * 0x9e3779b97f4a7c15 }, func(a, b int) bool { return a == b })
		args := make([]Type, len(td.Params))
		for i, pid := range td.Params {
			tv := inf.freshTVar(level)
			subst.Put(pid, tv)
			args[i] = tv
		}
		recCon := &TCon{Name: baseTypeName(td.Name), Args: args}
		inf.unifyAt(recCon, recvTy, x.Recv.ExprSpan())
		for _, fdef := range td.Fields {
			if fdef.Name == x.Field {
				return Prune(substType(fdef.Type, subst))
			}
		}
		return inf.freshTVar(level)

	case *CtorExpr:
		var cd *ctorDef
		var ok bool
		if x.Mod != "" {
			sub, mok := env.getModule(x.Mod)
			if !mok {
				inf.emitDiag("E_UNBOUND_MODULE", "error", "unbound module "+x.Mod, x.Span, "")
				return inf.freshTVar(level)
			}
			cd, ok = sub.Ctors.Get(x.Name)
		} else {
			cd, ok = env.getCtor(x.Name)
		}
		if !ok {
			inf.emitDiag("E_UNBOUND_CTOR", "error", "unbound constructor "+x.Name, x.Span, "")
			return inf.freshTVar(level)
		}
		subst := mapx.New[int, Type](func(k int) uint64 { return uint64(k) * 0x9e3779b97f4a7c15 }, func(a, b int) bool { return a == b })
		for _, vid := range cd.Vars {
			subst.Put(vid, inf.freshTVar(level))
		}
		if cd.HasArg {
			if x.Arg == nil {
				inf.emitDiag("E_CTOR_ARITY", "error", "constructor "+x.Name+" expects an argument", x.Span, "")
				return substType(cd.Ret, subst)
			}
			argTy := inf.inferExpr(env, x.Arg, level)
			wantArg := substType(cd.Arg, subst)
			inf.unifyAt(wantArg, argTy, x.Arg.ExprSpan())
		} else if x.Arg != nil {
			inf.emitDiag("E_CTOR_ARITY", "error", "constructor "+x.Name+" takes no arguments", x.Span, "")
		}
		return Prune(substType(cd.Ret, subst))

	case *AnnotExpr:
		t := inf.inferExpr(env, x.Expr, level)
		ann := inf.resolveTypeExpr(env, x.Ann, mapx.NewStringMap[*TVar](), level)
		inf.unifyAt(ann, t, x.Span)
		return Prune(ann)

	case *MatchExpr:
		scrutTy := inf.inferExpr(env, x.Scrut, level)
		resTy := inf.freshTVar(level)
		for _, arm := range x.Arms {
			armEnv := env.clone()
			inf.inferPat(env, armEnv, arm.Pat, scrutTy, level)
			bodyTy := inf.inferExpr(armEnv, arm.Body, level)
			inf.unifyAt(resTy, bodyTy, arm.Body.ExprSpan())
		}
		inf.checkMatchPatterns(env, scrutTy, x)
		return Prune(resTy)
	}
	return inf.freshTVar(level)
}

func baseTypeName(s string) string {
	if idx := strings.LastIndexByte(s, '.'); idx >= 0 {
		return s[idx+1:]
	}
	return s
}

func (inf *inferer) inferPat(env, armEnv *moduleEnv, p Pat, expected Type, level int) {
	if p == nil {
		return
	}
	switch x := p.(type) {
	case *WildPat:
	case *UnitPat:
		inf.unifyAt(TyUnit, expected, x.Span)
	case *IntPat:
		inf.unifyAt(TyInt, expected, x.Span)
	case *BoolPat:
		inf.unifyAt(TyBool, expected, x.Span)
	case *StringPat:
		inf.unifyAt(TyString, expected, x.Span)
	case *VarPat:
		armEnv.Vals.Put(x.Name, Scheme{Body: expected})
	case *TuplePat:
		elems := make([]Type, len(x.Elems))
		for i := range elems {
			elems[i] = inf.freshTVar(level)
		}
		inf.unifyAt(&TTuple{Elems: elems}, expected, x.Span)
		for i, ep := range x.Elems {
			inf.inferPat(env, armEnv, ep, elems[i], level)
		}
	case *RecordPat:
		if len(x.Fields) == 0 {
			return
		}
		td, ok := env.getField(x.Fields[0].Name)
		if !ok {
			inf.emitDiag("E_UNBOUND_FIELD", "error", "unbound record field "+x.Fields[0].Name, x.Span, "")
			return
		}
		subst := mapx.New[int, Type](func(k int) uint64 { return uint64(k) * 0x9e3779b97f4a7c15 }, func(a, b int) bool { return a == b })
		args := make([]Type, len(td.Params))
		for i, pid := range td.Params {
			tv := inf.freshTVar(level)
			subst.Put(pid, tv)
			args[i] = tv
		}
		inf.unifyAt(&TCon{Name: baseTypeName(td.Name), Args: args}, expected, x.Span)
		for _, fp := range x.Fields {
			found := false
			for _, fdef := range td.Fields {
				if fdef.Name == fp.Name {
					inf.inferPat(env, armEnv, fp.Pat, substType(fdef.Type, subst), level)
					found = true
					break
				}
			}
			if !found {
				inf.emitDiag("E_UNBOUND_FIELD", "error", "field "+fp.Name+" not in record "+td.Name, fp.Span, "")
			}
		}
	case *CtorPat:
		var cd *ctorDef
		var ok bool
		if x.Mod != "" {
			sub, mok := env.getModule(x.Mod)
			if !mok {
				inf.emitDiag("E_UNBOUND_MODULE", "error", "unbound module "+x.Mod, x.Span, "")
				return
			}
			cd, ok = sub.Ctors.Get(x.Name)
		} else {
			cd, ok = env.getCtor(x.Name)
		}
		if !ok {
			inf.emitDiag("E_UNBOUND_CTOR", "error", "unbound constructor "+x.Name, x.Span, "")
			return
		}
		subst := mapx.New[int, Type](func(k int) uint64 { return uint64(k) * 0x9e3779b97f4a7c15 }, func(a, b int) bool { return a == b })
		for _, vid := range cd.Vars {
			subst.Put(vid, inf.freshTVar(level))
		}
		inf.unifyAt(substType(cd.Ret, subst), expected, x.Span)
		if cd.HasArg {
			if x.Arg == nil {
				inf.emitDiag("E_CTOR_ARITY", "error", "constructor "+x.Name+" pattern requires an argument", x.Span, "")
				return
			}
			inf.inferPat(env, armEnv, x.Arg, substType(cd.Arg, subst), level)
		} else if x.Arg != nil {
			inf.emitDiag("E_CTOR_ARITY", "error", "constructor "+x.Name+" takes no arguments", x.Span, "")
		}
	}
}

// ---------- Maranget Pattern Matrix Exhaustiveness & Redundancy ----------

type mPatKind uint8

const (
	mpWild mPatKind = iota
	mpCtor
)

type mPat struct {
	kind  mPatKind
	ctor  string // "true", "false", "()", "Tuple", "Record", "Int:42", "Str:foo", or ADT Ctor name
	label string // human-readable constructor name
	sub   []mPat
}

func patToMPat(env *moduleEnv, p Pat, ty Type) mPat {
	ty = Prune(ty)
	switch x := p.(type) {
	case *WildPat, *VarPat:
		return mPat{kind: mpWild}
	case *UnitPat:
		return mPat{kind: mpCtor, ctor: "()", label: "()"}
	case *BoolPat:
		if x.Value {
			return mPat{kind: mpCtor, ctor: "true", label: "true"}
		}
		return mPat{kind: mpCtor, ctor: "false", label: "false"}
	case *IntPat:
		s := strconv.FormatInt(x.Value, 10)
		return mPat{kind: mpCtor, ctor: "Int:" + s, label: s}
	case *StringPat:
		return mPat{kind: mpCtor, ctor: "Str:" + x.Value, label: strconv.Quote(x.Value)}
	case *TuplePat:
		var subTypes []Type
		if tt, ok := ty.(*TTuple); ok && len(tt.Elems) == len(x.Elems) {
			subTypes = tt.Elems
		}
		subs := make([]mPat, len(x.Elems))
		for i, ep := range x.Elems {
			var st Type = TyUnit
			if i < len(subTypes) {
				st = subTypes[i]
			}
			subs[i] = patToMPat(env, ep, st)
		}
		return mPat{kind: mpCtor, ctor: "Tuple", label: "Tuple", sub: subs}
	case *RecordPat:
		if tc, ok := ty.(*TCon); ok {
			if td, ok2 := env.getType(tc.Name); ok2 && td.Kind == tkRecord {
				subs := make([]mPat, len(td.Fields))
				for i := range subs {
					subs[i] = mPat{kind: mpWild}
				}
				for _, fp := range x.Fields {
					for i, fd := range td.Fields {
						if fd.Name == fp.Name {
							subs[i] = patToMPat(env, fp.Pat, fd.Type)
							break
						}
					}
				}
				return mPat{kind: mpCtor, ctor: "Record", label: "Record", sub: subs}
			}
		}
		return mPat{kind: mpWild}
	case *CtorPat:
		var argTy Type
		if cd, ok := env.getCtor(x.Name); ok && cd.HasArg {
			argTy = instantiateCtorArg(cd, ty)
		}
		var subs []mPat
		if x.Arg != nil {
			subs = []mPat{patToMPat(env, x.Arg, argTy)}
		}
		return mPat{kind: mpCtor, ctor: x.Name, label: x.Name, sub: subs}
	default:
		return mPat{kind: mpWild}
	}
}

func instantiateCtorArg(cd *ctorDef, scrutTy Type) Type {
	scrutTy = Prune(scrutTy)
	if tc, ok := scrutTy.(*TCon); ok && len(tc.Args) == len(cd.Vars) {
		subst := mapx.New[int, Type](func(k int) uint64 { return uint64(k) * 0x9e3779b97f4a7c15 }, func(a, b int) bool { return a == b })
		for i, vid := range cd.Vars {
			subst.Put(vid, tc.Args[i])
		}
		return substType(cd.Arg, subst)
	}
	return cd.Arg
}

type sigmaCtor struct {
	key      string
	label    string
	subTypes []Type
}

func signatureForType(env *moduleEnv, ty Type) (ctors []sigmaCtor, complete bool) {
	ty = Prune(ty)
	switch x := ty.(type) {
	case *TPrim:
		switch x.Name {
		case "bool":
			return []sigmaCtor{
				{key: "true", label: "true"},
				{key: "false", label: "false"},
			}, true
		case "unit":
			return []sigmaCtor{{key: "()", label: "()"}}, true
		default:
			return nil, false
		}
	case *TTuple:
		return []sigmaCtor{{key: "Tuple", label: "Tuple", subTypes: x.Elems}}, true
	case *TCon:
		td, ok := env.getType(x.Name)
		if !ok {
			return nil, false
		}
		switch td.Kind {
		case tkADT:
			subst := mapx.New[int, Type](func(k int) uint64 { return uint64(k) * 0x9e3779b97f4a7c15 }, func(a, b int) bool { return a == b })
			if len(x.Args) == len(td.Params) {
				for i, pid := range td.Params {
					subst.Put(pid, x.Args[i])
				}
			}
			out := make([]sigmaCtor, 0, len(td.Ctors))
			for _, c := range td.Ctors {
				var subs []Type
				if c.HasArg {
					subs = []Type{substType(c.Arg, subst)}
				}
				out = append(out, sigmaCtor{key: c.Name, label: c.Name, subTypes: subs})
			}
			return out, true
		case tkRecord:
			subst := mapx.New[int, Type](func(k int) uint64 { return uint64(k) * 0x9e3779b97f4a7c15 }, func(a, b int) bool { return a == b })
			if len(x.Args) == len(td.Params) {
				for i, pid := range td.Params {
					subst.Put(pid, x.Args[i])
				}
			}
			subs := make([]Type, len(td.Fields))
			for i, fd := range td.Fields {
				subs[i] = substType(fd.Type, subst)
			}
			return []sigmaCtor{{key: "Record", label: "Record", subTypes: subs}}, true
		}
	}
	return nil, false
}

func specializeMatrix(ctor string, arity int, matrix [][]mPat) [][]mPat {
	var out [][]mPat
	for _, row := range matrix {
		if len(row) == 0 {
			continue
		}
		head := row[0]
		tail := row[1:]
		if head.kind == mpWild {
			newRow := make([]mPat, arity+len(tail))
			for i := 0; i < arity; i++ {
				newRow[i] = mPat{kind: mpWild}
			}
			copy(newRow[arity:], tail)
			out = append(out, newRow)
		} else if head.ctor == ctor {
			newRow := make([]mPat, len(head.sub)+len(tail))
			copy(newRow, head.sub)
			copy(newRow[len(head.sub):], tail)
			out = append(out, newRow)
		}
	}
	return out
}

func defaultMatrix(matrix [][]mPat) [][]mPat {
	var out [][]mPat
	for _, row := range matrix {
		if len(row) == 0 {
			continue
		}
		if row[0].kind == mpWild {
			out = append(out, row[1:])
		}
	}
	return out
}

func isUseful(env *moduleEnv, matrix [][]mPat, q []mPat, colTypes []Type) bool {
	if len(q) == 0 {
		return len(matrix) == 0
	}
	if len(matrix) == 0 {
		return true
	}
	q0 := q[0]
	qRest := q[1:]
	t0 := colTypes[0]
	tRest := colTypes[1:]

	if q0.kind == mpCtor {
		sp := specializeMatrix(q0.ctor, len(q0.sub), matrix)
		nq := append(append([]mPat(nil), q0.sub...), qRest...)
		var subTypes []Type
		ctors, _ := signatureForType(env, t0)
		for _, sc := range ctors {
			if sc.key == q0.ctor {
				subTypes = sc.subTypes
				break
			}
		}
		for len(subTypes) < len(q0.sub) {
			subTypes = append(subTypes, nil)
		}
		nt := append(append([]Type(nil), subTypes...), tRest...)
		return isUseful(env, sp, nq, nt)
	}

	// q0 is wildcard: inspect head constructors in column 0.
	sig, complete := signatureForType(env, t0)
	if complete && len(sig) > 0 {
		allPresent := true
		for _, sc := range sig {
			found := false
			for _, row := range matrix {
				if row[0].kind == mpCtor && row[0].ctor == sc.key {
					found = true
					break
				}
			}
			if !found {
				allPresent = false
				break
			}
		}
		if allPresent {
			for _, sc := range sig {
				sp := specializeMatrix(sc.key, len(sc.subTypes), matrix)
				nq := make([]mPat, len(sc.subTypes)+len(qRest))
				for i := range sc.subTypes {
					nq[i] = mPat{kind: mpWild}
				}
				copy(nq[len(sc.subTypes):], qRest)
				nt := append(append([]Type(nil), sc.subTypes...), tRest...)
				if isUseful(env, sp, nq, nt) {
					return true
				}
			}
			return false
		}
	}
	return isUseful(env, defaultMatrix(matrix), qRest, tRest)
}

func missingWitness(env *moduleEnv, matrix [][]mPat, colTypes []Type) ([]mPat, bool) {
	if len(colTypes) == 0 {
		if len(matrix) == 0 {
			return nil, true
		}
		return nil, false
	}
	t0 := colTypes[0]
	tRest := colTypes[1:]
	sig, complete := signatureForType(env, t0)

	if complete && len(sig) > 0 {
		// Check whether all constructors appear in col 0.
		var missing []sigmaCtor
		for _, sc := range sig {
			found := false
			for _, row := range matrix {
				if row[0].kind == mpCtor && row[0].ctor == sc.key {
					found = true
					break
				}
			}
			if !found {
				missing = append(missing, sc)
			}
		}
		if len(missing) == 0 {
			// All constructors present -> recurse into each specialized matrix!
			for _, sc := range sig {
				sp := specializeMatrix(sc.key, len(sc.subTypes), matrix)
				nt := append(append([]Type(nil), sc.subTypes...), tRest...)
				if w, ok := missingWitness(env, sp, nt); ok {
					k := len(sc.subTypes)
					node := mPat{kind: mpCtor, ctor: sc.key, label: sc.label, sub: w[:k]}
					return append([]mPat{node}, w[k:]...), true
				}
			}
			return nil, false
		}
		// Some constructor(s) missing -> check default matrix for remaining columns.
		if wRest, ok := missingWitness(env, defaultMatrix(matrix), tRest); ok {
			mc := missing[0]
			subs := make([]mPat, len(mc.subTypes))
			for i := range subs {
				subs[i] = mPat{kind: mpWild}
			}
			node := mPat{kind: mpCtor, ctor: mc.key, label: mc.label, sub: subs}
			return append([]mPat{node}, wRest...), true
		}
		return nil, false
	}

	// Infinite signature (int/string/etc.) -> recurse on default matrix.
	if wRest, ok := missingWitness(env, defaultMatrix(matrix), tRest); ok {
		return append([]mPat{{kind: mpWild}}, wRest...), true
	}
	return nil, false
}

func formatMPat(env *moduleEnv, p mPat, ty Type) string {
	if p.kind == mpWild {
		return "_"
	}
	if p.ctor == "Tuple" {
		var parts []string
		tt, _ := Prune(ty).(*TTuple)
		for i, s := range p.sub {
			var st Type
			if tt != nil && i < len(tt.Elems) {
				st = tt.Elems[i]
			}
			parts = append(parts, formatMPat(env, s, st))
		}
		return "(" + strings.Join(parts, ", ") + ")"
	}
	if p.ctor == "Record" {
		if tc, ok := Prune(ty).(*TCon); ok {
			if td, ok2 := env.getType(tc.Name); ok2 && td.Kind == tkRecord {
				var parts []string
				for i, fd := range td.Fields {
					parts = append(parts, fd.Name+" = "+formatMPat(env, p.sub[i], fd.Type))
				}
				return "{ " + strings.Join(parts, "; ") + " }"
			}
		}
	}
	if len(p.sub) == 0 {
		return p.label
	}
	argStr := formatMPat(env, p.sub[0], nil)
	if strings.Contains(argStr, " ") && !strings.HasPrefix(argStr, "(") {
		argStr = "(" + argStr + ")"
	}
	return p.label + " " + argStr
}

func (inf *inferer) checkMatchPatterns(env *moduleEnv, scrutTy Type, m *MatchExpr) {
	var prior [][]mPat
	colTypes := []Type{scrutTy}
	for _, arm := range m.Arms {
		mp := patToMPat(env, arm.Pat, scrutTy)
		if !isUseful(env, prior, []mPat{mp}, colTypes) {
			inf.emitDiag("W_REDUNDANT_ARM", "warning", "this match arm is unreachable", arm.Span, "")
		}
		prior = append(prior, []mPat{mp})
	}
	if w, ok := missingWitness(env, prior, colTypes); ok && len(w) > 0 {
		cex := formatMPat(env, w[0], scrutTy)
		inf.emitDiag("E_NON_EXHAUSTIVE", "error", "pattern matching is not exhaustive; missing case: "+cex, m.Span, cex)
	}
}
