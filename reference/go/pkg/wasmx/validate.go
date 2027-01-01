package wasmx

import (
	"errors"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
)

type ctrlFrame struct {
	opcode      byte
	startTypes  []ValType
	endTypes    []ValType
	height      int
	unreachable bool
}

type valCtx struct {
	mod         *Module
	funcTypes   []FuncType
	globalTypes []GlobalType
	numImpGlob  int
	hasTable    bool
	hasMem      bool
	locals      []ValType
	returnTypes []ValType
	opds        []ValType
	ctrls       []ctrlFrame
}

func (c *valCtx) pushOpd(t ValType) {
	c.opds = append(c.opds, t)
}

func (c *valCtx) pushOpds(ts []ValType) {
	c.opds = append(c.opds, ts...)
}

func (c *valCtx) popOpd() (ValType, error) {
	top := c.ctrls[len(c.ctrls)-1]
	if len(c.opds) == top.height {
		if top.unreachable {
			return ValUnknown, nil
		}
		return ValUnknown, errors.New("invalid: type stack underflow")
	}
	v := c.opds[len(c.opds)-1]
	c.opds = c.opds[:len(c.opds)-1]
	return v, nil
}

func (c *valCtx) popExpect(want ValType) (ValType, error) {
	got, err := c.popOpd()
	if err != nil {
		return ValUnknown, err
	}
	if got == ValUnknown {
		return want, nil
	}
	if want == ValUnknown {
		return got, nil
	}
	if got != want {
		return ValUnknown, errors.New("invalid: type mismatch")
	}
	return got, nil
}

func (c *valCtx) popExpectList(wants []ValType) error {
	for i := len(wants) - 1; i >= 0; i-- {
		if _, err := c.popExpect(wants[i]); err != nil {
			return err
		}
	}
	return nil
}

func (c *valCtx) unreachableFrame() {
	top := &c.ctrls[len(c.ctrls)-1]
	c.opds = c.opds[:top.height]
	top.unreachable = true
}

func labelTypes(f ctrlFrame) []ValType {
	if f.opcode == OpLoop {
		return f.startTypes
	}
	return f.endTypes
}

func (c *valCtx) resolveBlockType(bt BlockType) ([]ValType, []ValType, error) {
	if bt.HasTypeIdx {
		if int(bt.TypeIdx) >= len(c.mod.Types) {
			return nil, nil, errors.New("invalid: unknown block type index")
		}
		ft := c.mod.Types[bt.TypeIdx]
		return ft.Params, ft.Results, nil
	}
	if bt.HasValType {
		return nil, []ValType{bt.ValType}, nil
	}
	return nil, nil, nil
}

// ValidateModule performs complete W3C Wasm 1.0 Core MVP static validation
// (module index spaces, limits, constant init expressions, and polymorphic stack typing).
func ValidateModule(mod *Module) error {
	if mod == nil {
		return errors.New("invalid: nil module")
	}

	var funcTypes []FuncType
	var globalTypes []GlobalType
	tableCount := 0
	memCount := 0

	for _, imp := range mod.Imports {
		switch imp.Kind {
		case KindFunc:
			if int(imp.TypeIdx) >= len(mod.Types) {
				return errors.New("invalid: unknown import type")
			}
			funcTypes = append(funcTypes, mod.Types[imp.TypeIdx])
		case KindTable:
			if err := validateLimits(imp.Table.Limits, 0xFFFFFFFF); err != nil {
				return err
			}
			tableCount++
		case KindMem:
			if err := validateLimits(imp.Mem.Limits, 65536); err != nil {
				return err
			}
			memCount++
		case KindGlobal:
			globalTypes = append(globalTypes, imp.Global)
		}
	}
	numImpGlob := len(globalTypes)

	for _, tidx := range mod.FuncTypes {
		if int(tidx) >= len(mod.Types) {
			return errors.New("invalid: unknown function type")
		}
		funcTypes = append(funcTypes, mod.Types[tidx])
	}

	for _, t := range mod.Tables {
		if t.ElemType != 0x70 {
			return errors.New("invalid: unsupported table elemtype")
		}
		if err := validateLimits(t.Limits, 0xFFFFFFFF); err != nil {
			return err
		}
		tableCount++
	}
	if tableCount > 1 {
		return errors.New("invalid: multiple tables")
	}

	for _, m := range mod.Memories {
		if err := validateLimits(m.Limits, 65536); err != nil {
			return err
		}
		memCount++
	}
	if memCount > 1 {
		return errors.New("invalid: multiple memories")
	}

	for _, g := range mod.Globals {
		if err := validateConstExpr(g.Init, g.Type.Type, globalTypes[:numImpGlob]); err != nil {
			return err
		}
		globalTypes = append(globalTypes, g.Type)
	}

	seenExports := mapx.NewStringMap[struct{}]()
	for _, ex := range mod.Exports {
		if _, dup := seenExports.Get(ex.Name); dup {
			return errors.New("invalid: duplicate export name")
		}
		seenExports.Put(ex.Name, struct{}{})
		switch ex.Kind {
		case KindFunc:
			if int(ex.Index) >= len(funcTypes) {
				return errors.New("invalid: unknown export function")
			}
		case KindTable:
			if int(ex.Index) >= tableCount {
				return errors.New("invalid: unknown export table")
			}
		case KindMem:
			if int(ex.Index) >= memCount {
				return errors.New("invalid: unknown export memory")
			}
		case KindGlobal:
			if int(ex.Index) >= len(globalTypes) {
				return errors.New("invalid: unknown export global")
			}
		}
	}

	if mod.HasStart {
		if int(mod.StartFunc) >= len(funcTypes) {
			return errors.New("invalid: unknown start function")
		}
		st := funcTypes[mod.StartFunc]
		if len(st.Params) != 0 || len(st.Results) != 0 {
			return errors.New("invalid: start function must have type () -> ()")
		}
	}

	for _, el := range mod.Elems {
		if int(el.TableIdx) >= tableCount {
			return errors.New("invalid: unknown table in elem segment")
		}
		if err := validateConstExpr(el.Offset, ValI32, globalTypes[:numImpGlob]); err != nil {
			return err
		}
		for _, fid := range el.FuncIdxs {
			if int(fid) >= len(funcTypes) {
				return errors.New("invalid: unknown function in elem segment")
			}
		}
	}

	for _, d := range mod.Data {
		if int(d.MemIdx) >= memCount {
			return errors.New("invalid: unknown memory in data segment")
		}
		if err := validateConstExpr(d.Offset, ValI32, globalTypes[:numImpGlob]); err != nil {
			return err
		}
	}

	if len(mod.FuncTypes) != len(mod.Codes) {
		return errors.New("invalid: function/code count mismatch")
	}

	for i, body := range mod.Codes {
		ft := mod.Types[mod.FuncTypes[i]]
		if err := validateFuncBody(mod, ft, body, funcTypes, globalTypes, numImpGlob, tableCount > 0, memCount > 0); err != nil {
			return err
		}
	}
	return nil
}

func validateLimits(l Limits, bound uint32) error {
	if l.Min > bound {
		return errors.New("invalid: limits min exceeds bound")
	}
	if l.HasMax {
		if l.Max > bound {
			return errors.New("invalid: limits max exceeds bound")
		}
		if l.Max < l.Min {
			return errors.New("invalid: size minimum must not be greater than maximum")
		}
	}
	return nil
}

func validateConstExpr(instrs []Instr, want ValType, impGlobals []GlobalType) error {
	if len(instrs) != 2 || instrs[1].Opcode != OpEnd {
		return errors.New("invalid: constant expression required")
	}
	ins := instrs[0]
	var got ValType
	switch ins.Opcode {
	case OpI32Const:
		got = ValI32
	case OpI64Const:
		got = ValI64
	case OpF32Const:
		got = ValF32
	case OpF64Const:
		got = ValF64
	case OpGlobalGet:
		if int(ins.U32A) >= len(impGlobals) {
			return errors.New("invalid: unknown global in constant expression")
		}
		gt := impGlobals[ins.U32A]
		if gt.Mutable {
			return errors.New("invalid: constant expression cannot reference mutable global")
		}
		got = gt.Type
	default:
		return errors.New("invalid: constant expression required")
	}
	if got != want {
		return errors.New("invalid: type mismatch in constant expression")
	}
	return nil
}

func validateFuncBody(
	mod *Module,
	ft FuncType,
	body FuncBody,
	funcTypes []FuncType,
	globalTypes []GlobalType,
	numImpGlob int,
	hasTable bool,
	hasMem bool,
) error {
	locals := make([]ValType, 0, len(ft.Params)+len(body.Locals))
	locals = append(locals, ft.Params...)
	for _, ld := range body.Locals {
		for k := uint32(0); k < ld.Count; k++ {
			locals = append(locals, ld.Type)
		}
	}

	ctx := &valCtx{
		mod:         mod,
		funcTypes:   funcTypes,
		globalTypes: globalTypes,
		numImpGlob:  numImpGlob,
		hasTable:    hasTable,
		hasMem:      hasMem,
		locals:      locals,
		returnTypes: ft.Results,
		ctrls: []ctrlFrame{
			{
				opcode:      0x00,
				startTypes:  nil,
				endTypes:    ft.Results,
				height:      0,
				unreachable: false,
			},
		},
	}

	for _, ins := range body.Instrs {
		switch ins.Opcode {
		case OpUnreachable:
			ctx.unreachableFrame()
		case OpNop:

		case OpBlock, OpLoop:
			st, et, err := ctx.resolveBlockType(ins.Block)
			if err != nil {
				return err
			}
			if err := ctx.popExpectList(st); err != nil {
				return err
			}
			height := len(ctx.opds)
			ctx.ctrls = append(ctx.ctrls, ctrlFrame{
				opcode:     ins.Opcode,
				startTypes: st,
				endTypes:   et,
				height:     height,
			})
			ctx.pushOpds(st)

		case OpIf:
			st, et, err := ctx.resolveBlockType(ins.Block)
			if err != nil {
				return err
			}
			if _, err := ctx.popExpect(ValI32); err != nil {
				return err
			}
			if err := ctx.popExpectList(st); err != nil {
				return err
			}
			height := len(ctx.opds)
			ctx.ctrls = append(ctx.ctrls, ctrlFrame{
				opcode:     OpIf,
				startTypes: st,
				endTypes:   et,
				height:     height,
			})
			ctx.pushOpds(st)

		case OpElse:
			top := ctx.ctrls[len(ctx.ctrls)-1]
			if top.opcode != OpIf {
				return errors.New("invalid: else without if")
			}
			if err := ctx.popExpectList(top.endTypes); err != nil {
				return err
			}
			if len(ctx.opds) != top.height {
				return errors.New("invalid: type mismatch at else")
			}
			ctx.ctrls[len(ctx.ctrls)-1] = ctrlFrame{
				opcode:      OpElse,
				startTypes:  top.startTypes,
				endTypes:    top.endTypes,
				height:      top.height,
				unreachable: false,
			}
			ctx.pushOpds(top.startTypes)

		case OpEnd:
			top := ctx.ctrls[len(ctx.ctrls)-1]
			if err := ctx.popExpectList(top.endTypes); err != nil {
				return err
			}
			if len(ctx.opds) != top.height {
				return errors.New("invalid: type mismatch at end")
			}
			if top.opcode == OpIf {
				if !equalValTypeSlice(top.startTypes, top.endTypes) {
					return errors.New("invalid: if without else type mismatch")
				}
			}
			ctx.ctrls = ctx.ctrls[:len(ctx.ctrls)-1]
			ctx.pushOpds(top.endTypes)

		case OpBr:
			depth := int(ins.U32A)
			if depth >= len(ctx.ctrls) {
				return errors.New("invalid: unknown label")
			}
			lt := labelTypes(ctx.ctrls[len(ctx.ctrls)-1-depth])
			if err := ctx.popExpectList(lt); err != nil {
				return err
			}
			ctx.unreachableFrame()

		case OpBrIf:
			depth := int(ins.U32A)
			if depth >= len(ctx.ctrls) {
				return errors.New("invalid: unknown label")
			}
			if _, err := ctx.popExpect(ValI32); err != nil {
				return err
			}
			lt := labelTypes(ctx.ctrls[len(ctx.ctrls)-1-depth])
			if err := ctx.popExpectList(lt); err != nil {
				return err
			}
			ctx.pushOpds(lt)

		case OpBrTable:
			if len(ins.Targets) == 0 {
				return errors.New("invalid: empty br_table")
			}
			def := int(ins.Targets[len(ins.Targets)-1])
			if def >= len(ctx.ctrls) {
				return errors.New("invalid: unknown label in br_table")
			}
			arity := len(labelTypes(ctx.ctrls[len(ctx.ctrls)-1-def]))
			if _, err := ctx.popExpect(ValI32); err != nil {
				return err
			}
			for _, tgt := range ins.Targets {
				d := int(tgt)
				if d >= len(ctx.ctrls) {
					return errors.New("invalid: unknown label in br_table")
				}
				lt := labelTypes(ctx.ctrls[len(ctx.ctrls)-1-d])
				if len(lt) != arity {
					return errors.New("invalid: br_table label arity mismatch")
				}
				// Verify compatibility by peeking/popping on a copy of stack top when needed.
				savedOpds := append([]ValType(nil), ctx.opds...)
				if err := ctx.popExpectList(lt); err != nil {
					return err
				}
				ctx.opds = savedOpds
			}
			defLT := labelTypes(ctx.ctrls[len(ctx.ctrls)-1-def])
			if err := ctx.popExpectList(defLT); err != nil {
				return err
			}
			ctx.unreachableFrame()

		case OpReturn:
			if err := ctx.popExpectList(ctx.returnTypes); err != nil {
				return err
			}
			ctx.unreachableFrame()

		case OpCall:
			if int(ins.U32A) >= len(ctx.funcTypes) {
				return errors.New("invalid: unknown function")
			}
			calFT := ctx.funcTypes[ins.U32A]
			if err := ctx.popExpectList(calFT.Params); err != nil {
				return err
			}
			ctx.pushOpds(calFT.Results)

		case OpCallIndir:
			if !ctx.hasTable {
				return errors.New("invalid: unknown table")
			}
			if int(ins.U32A) >= len(ctx.mod.Types) {
				return errors.New("invalid: unknown type in call_indirect")
			}
			if _, err := ctx.popExpect(ValI32); err != nil {
				return err
			}
			calFT := ctx.mod.Types[ins.U32A]
			if err := ctx.popExpectList(calFT.Params); err != nil {
				return err
			}
			ctx.pushOpds(calFT.Results)

		case OpDrop:
			if _, err := ctx.popOpd(); err != nil {
				return err
			}

		case OpSelect:
			if _, err := ctx.popExpect(ValI32); err != nil {
				return err
			}
			t1, err := ctx.popOpd()
			if err != nil {
				return err
			}
			t2, err := ctx.popOpd()
			if err != nil {
				return err
			}
			if t1 != ValUnknown && t2 != ValUnknown && t1 != t2 {
				return errors.New("invalid: select operand type mismatch")
			}
			if t1 == ValUnknown {
				ctx.pushOpd(t2)
			} else {
				ctx.pushOpd(t1)
			}

		case OpLocalGet:
			if int(ins.U32A) >= len(ctx.locals) {
				return errors.New("invalid: unknown local")
			}
			ctx.pushOpd(ctx.locals[ins.U32A])

		case OpLocalSet:
			if int(ins.U32A) >= len(ctx.locals) {
				return errors.New("invalid: unknown local")
			}
			if _, err := ctx.popExpect(ctx.locals[ins.U32A]); err != nil {
				return err
			}

		case OpLocalTee:
			if int(ins.U32A) >= len(ctx.locals) {
				return errors.New("invalid: unknown local")
			}
			want := ctx.locals[ins.U32A]
			got, err := ctx.popExpect(want)
			if err != nil {
				return err
			}
			ctx.pushOpd(got)

		case OpGlobalGet:
			if int(ins.U32A) >= len(ctx.globalTypes) {
				return errors.New("invalid: unknown global")
			}
			ctx.pushOpd(ctx.globalTypes[ins.U32A].Type)

		case OpGlobalSet:
			if int(ins.U32A) >= len(ctx.globalTypes) {
				return errors.New("invalid: unknown global")
			}
			gt := ctx.globalTypes[ins.U32A]
			if !gt.Mutable {
				return errors.New("invalid: global is immutable")
			}
			if _, err := ctx.popExpect(gt.Type); err != nil {
				return err
			}

		case OpMemorySize:
			if !ctx.hasMem {
				return errors.New("invalid: unknown memory")
			}
			ctx.pushOpd(ValI32)

		case OpMemoryGrow:
			if !ctx.hasMem {
				return errors.New("invalid: unknown memory")
			}
			if _, err := ctx.popExpect(ValI32); err != nil {
				return err
			}
			ctx.pushOpd(ValI32)

		case OpI32Load, OpI64Load, OpF32Load, OpF64Load,
			OpI32Load8S, OpI32Load8U, OpI32Load16S, OpI32Load16U,
			OpI64Load8S, OpI64Load8U, OpI64Load16S, OpI64Load16U, OpI64Load32S, OpI64Load32U:
			if !ctx.hasMem {
				return errors.New("invalid: unknown memory")
			}
			valT, maxAlign := memOpTypeAndMaxAlign(ins.Opcode)
			if ins.U32A > maxAlign {
				return errors.New("invalid: alignment must not be larger than natural")
			}
			if _, err := ctx.popExpect(ValI32); err != nil {
				return err
			}
			ctx.pushOpd(valT)

		case OpI32Store, OpI64Store, OpF32Store, OpF64Store,
			OpI32Store8, OpI32Store16, OpI64Store8, OpI64Store16, OpI64Store32:
			if !ctx.hasMem {
				return errors.New("invalid: unknown memory")
			}
			valT, maxAlign := memOpTypeAndMaxAlign(ins.Opcode)
			if ins.U32A > maxAlign {
				return errors.New("invalid: alignment must not be larger than natural")
			}
			if _, err := ctx.popExpect(valT); err != nil {
				return err
			}
			if _, err := ctx.popExpect(ValI32); err != nil {
				return err
			}

		case OpI32Const:
			ctx.pushOpd(ValI32)
		case OpI64Const:
			ctx.pushOpd(ValI64)
		case OpF32Const:
			ctx.pushOpd(ValF32)
		case OpF64Const:
			ctx.pushOpd(ValF64)

		default:
			if err := validateNumericOp(ctx, ins.Opcode); err != nil {
				return err
			}
		}
	}

	if len(ctx.ctrls) != 0 {
		return errors.New("invalid: unclosed control block")
	}
	return nil
}

func equalValTypeSlice(a, b []ValType) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func memOpTypeAndMaxAlign(op byte) (ValType, uint32) {
	switch op {
	case OpI32Load, OpI32Store:
		return ValI32, 2
	case OpI64Load, OpI64Store:
		return ValI64, 3
	case OpF32Load, OpF32Store:
		return ValF32, 2
	case OpF64Load, OpF64Store:
		return ValF64, 3
	case OpI32Load8S, OpI32Load8U, OpI32Store8:
		return ValI32, 0
	case OpI32Load16S, OpI32Load16U, OpI32Store16:
		return ValI32, 1
	case OpI64Load8S, OpI64Load8U, OpI64Store8:
		return ValI64, 0
	case OpI64Load16S, OpI64Load16U, OpI64Store16:
		return ValI64, 1
	case OpI64Load32S, OpI64Load32U, OpI64Store32:
		return ValI64, 2
	}
	return ValUnknown, 0
}

func validateNumericOp(ctx *valCtx, op byte) error {
	unOp := func(arg, res ValType) error {
		if _, err := ctx.popExpect(arg); err != nil {
			return err
		}
		ctx.pushOpd(res)
		return nil
	}
	binOp := func(arg1, arg2, res ValType) error {
		if _, err := ctx.popExpect(arg2); err != nil {
			return err
		}
		if _, err := ctx.popExpect(arg1); err != nil {
			return err
		}
		ctx.pushOpd(res)
		return nil
	}

	switch {
	case op == OpI32Eqz:
		return unOp(ValI32, ValI32)
	case op >= OpI32Eq && op <= OpI32GeU:
		return binOp(ValI32, ValI32, ValI32)
	case op == OpI64Eqz:
		return unOp(ValI64, ValI32)
	case op >= OpI64Eq && op <= OpI64GeU:
		return binOp(ValI64, ValI64, ValI32)
	case op >= OpF32Eq && op <= OpF32Ge:
		return binOp(ValF32, ValF32, ValI32)
	case op >= OpF64Eq && op <= OpF64Ge:
		return binOp(ValF64, ValF64, ValI32)

	case op == OpI32Clz || op == OpI32Ctz || op == OpI32Popcnt:
		return unOp(ValI32, ValI32)
	case op >= OpI32Add && op <= OpI32Rotr:
		return binOp(ValI32, ValI32, ValI32)

	case op == OpI64Clz || op == OpI64Ctz || op == OpI64Popcnt:
		return unOp(ValI64, ValI64)
	case op >= OpI64Add && op <= OpI64Rotr:
		return binOp(ValI64, ValI64, ValI64)

	case op >= OpF32Abs && op <= OpF32Sqrt:
		return unOp(ValF32, ValF32)
	case op >= OpF32Add && op <= OpF32Copysign:
		return binOp(ValF32, ValF32, ValF32)

	case op >= OpF64Abs && op <= OpF64Sqrt:
		return unOp(ValF64, ValF64)
	case op >= OpF64Add && op <= OpF64Copysign:
		return binOp(ValF64, ValF64, ValF64)

	case op == OpI32WrapI64:
		return unOp(ValI64, ValI32)
	case op >= OpI32TruncF32S && op <= OpI32TruncF32U:
		return unOp(ValF32, ValI32)
	case op >= OpI32TruncF64S && op <= OpI32TruncF64U:
		return unOp(ValF64, ValI32)
	case op == OpI64ExtendI32S || op == OpI64ExtendI32U:
		return unOp(ValI32, ValI64)
	case op >= OpI64TruncF32S && op <= OpI64TruncF32U:
		return unOp(ValF32, ValI64)
	case op >= OpI64TruncF64S && op <= OpI64TruncF64U:
		return unOp(ValF64, ValI64)
	case op == OpF32ConvertI32S || op == OpF32ConvertI32U:
		return unOp(ValI32, ValF32)
	case op == OpF32ConvertI64S || op == OpF32ConvertI64U:
		return unOp(ValI64, ValF32)
	case op == OpF32DemoteF64:
		return unOp(ValF64, ValF32)
	case op == OpF64ConvertI32S || op == OpF64ConvertI32U:
		return unOp(ValI32, ValF64)
	case op == OpF64ConvertI64S || op == OpF64ConvertI64U:
		return unOp(ValI64, ValF64)
	case op == OpF64PromoteF32:
		return unOp(ValF32, ValF64)
	case op == OpI32ReinterpretF32:
		return unOp(ValF32, ValI32)
	case op == OpI64ReinterpretF64:
		return unOp(ValF64, ValI64)
	case op == OpF32ReinterpretI32:
		return unOp(ValI32, ValF32)
	case op == OpF64ReinterpretI64:
		return unOp(ValI64, ValF64)
	default:
		return errors.New("invalid: unknown numeric opcode")
	}
}
