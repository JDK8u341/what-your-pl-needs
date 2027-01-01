package minimlcc

import (
	"errors"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/bitpackx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/minimlx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/wasmx"
)

const (
	memRootBase     = 1024
	memRootLimit    = 17408 // 2048 i64 slots
	memMarkBase     = 17408
	memMarkLimit    = 32768 // 3840 i32 slots
	memStaticBase   = 32768
	memMaxPages     = 64 // strict 4 MiB ceiling
)

func uleb(dst []byte, u uint64) []byte { return bitpackx.EncodeULEB128(dst, u) }
func sleb(dst []byte, n int64) []byte  { return bitpackx.EncodeSLEB128(dst, n) }

func wasmStr(dst []byte, s string) []byte {
	dst = uleb(dst, uint64(len(s)))
	return append(dst, s...)
}

func wasmSec(id byte, payload []byte) []byte {
	out := []byte{id}
	out = uleb(out, uint64(len(payload)))
	return append(out, payload...)
}

// CompileToWasm compiles canonical MiniML source code to a validated Wasm 1.0 binary.
// optLevel: 0 (-O0) or 1 (-O1, default).
func CompileToWasm(src string, optLevel int) ([]byte, error) {
	if optLevel != 0 && optLevel != 1 {
		return nil, errors.New("minimlcc: invalid optimization level (expected 0 or 1)")
	}
	res := minimlx.TypeCheck("input.ml", src)
	if !res.OK {
		msg := "type check failed"
		if len(res.Diagnostics) > 0 {
			msg = res.Diagnostics[0].Code + ": " + res.Diagnostics[0].Message
		}
		return nil, errors.New(msg)
	}
	ir, err := LowerANF(res.Program)
	if err != nil {
		return nil, err
	}
	if len(res.Bindings) > 0 && res.Program.Expr == nil {
		lastTy := res.Bindings[len(res.Bindings)-1].Type
		ir.MainIsInt = (lastTy == "int")
		ir.MainIsBool = (lastTy == "bool")
	} else {
		// Default untag for main scalar result
		ir.MainIsInt = true
	}
	if optLevel == 1 {
		ir = OptimizeIR(ir)
	}
	wasmBytes, err := emitWasm(ir)
	if err != nil {
		return nil, err
	}
	mod, err := wasmx.DecodeModule(wasmBytes)
	if err != nil {
		return nil, errors.New("minimlcc: internal decode error: " + err.Error())
	}
	if err := wasmx.ValidateModule(mod); err != nil {
		return nil, errors.New("minimlcc: internal validation error: " + err.Error())
	}
	return wasmBytes, nil
}

type wasmEmitter struct {
	ir         *IRProg
	strOffsets []uint32
	heapBase   uint32
	initPages  uint32
	codeStart  int // first user IR func index in Wasm func index space

	// Runtime helper Wasm func indices
	fnGCMark    uint32
	fnGCSweep   uint32
	fnFreeAlloc uint32
	fnGCAlloc   uint32
	fnStrConcat uint32
	fnValEq     uint32
	fnPrintInt  uint32
	fnPrintStr  uint32
	fnWasiWrite uint32

	// Type indices
	tyVoidVoid  uint32
	tyI32ToI32  uint32
	tyI32I32I64 uint32
	tyI64I64I64 uint32
	tyI64ToI64  uint32
	tyVoidToI64 uint32
	tyWasiWrite uint32
	tyDirects   []uint32 // type index per user IRFunc
}

func emitWasm(ir *IRProg) ([]byte, error) {
	e := &wasmEmitter{ir: ir}

	// Layout static strings starting at memStaticBase (32768), 8-byte aligned.
	curAddr := uint32(memStaticBase)
	var staticData []byte
	for _, s := range ir.StringLits {
		e.strOffsets = append(e.strOffsets, curAddr)
		n := uint32(len(s))
		payloadAligned := (n + 7) &^ 7
		if payloadAligned < 8 {
			payloadAligned = 8
		}
		blkSize := 8 + payloadAligned
		meta := (n << 10) | (2 << 2)
		var hdr [8]byte
		putLE32(hdr[0:4], blkSize)
		putLE32(hdr[4:8], meta)
		staticData = append(staticData, hdr[:]...)
		staticData = append(staticData, s...)
		for k := n; k < payloadAligned; k++ {
			staticData = append(staticData, 0)
		}
		curAddr += blkSize
	}
	e.heapBase = curAddr
	e.initPages = (e.heapBase + 16 + 65535) / 65536
	if e.initPages < 1 {
		e.initPages = 1
	}
	if e.initPages > memMaxPages {
		return nil, errors.New("minimlcc: static data exceeds 4 MiB memory")
	}
	heapEnd := e.initPages * 65536

	// Assign function indices:
	// Optional WASI import fd_write = func 0 if UsesWASI
	nextFunc := uint32(0)
	if ir.UsesWASI {
		e.fnWasiWrite = nextFunc
		nextFunc++
	}
	e.fnGCMark = nextFunc
	nextFunc++
	e.fnGCSweep = nextFunc
	nextFunc++
	e.fnFreeAlloc = nextFunc
	nextFunc++
	e.fnGCAlloc = nextFunc
	nextFunc++
	e.fnStrConcat = nextFunc
	nextFunc++
	e.fnValEq = nextFunc
	nextFunc++
	if ir.UsesWASI {
		e.fnPrintInt = nextFunc
		nextFunc++
		e.fnPrintStr = nextFunc
		nextFunc++
	}
	e.codeStart = int(nextFunc)

	// 1. Type Section
	var types []wasmx.FuncType
	addType := func(params, results []wasmx.ValType) uint32 {
		ft := wasmx.FuncType{Params: params, Results: results}
		for i, existing := range types {
			if existing.Equal(ft) {
				return uint32(i)
			}
		}
		idx := uint32(len(types))
		types = append(types, ft)
		return idx
	}
	e.tyVoidVoid = addType(nil, nil)
	e.tyI32ToI32 = addType([]wasmx.ValType{wasmx.ValI32}, []wasmx.ValType{wasmx.ValI32})
	e.tyI32I32I64 = addType([]wasmx.ValType{wasmx.ValI32, wasmx.ValI32}, []wasmx.ValType{wasmx.ValI64})
	e.tyI64I64I64 = addType([]wasmx.ValType{wasmx.ValI64, wasmx.ValI64}, []wasmx.ValType{wasmx.ValI64})
	e.tyI64ToI64 = addType([]wasmx.ValType{wasmx.ValI64}, []wasmx.ValType{wasmx.ValI64})
	e.tyVoidToI64 = addType(nil, []wasmx.ValType{wasmx.ValI64})
	if ir.UsesWASI {
		e.tyWasiWrite = addType([]wasmx.ValType{wasmx.ValI32, wasmx.ValI32, wasmx.ValI32, wasmx.ValI32}, []wasmx.ValType{wasmx.ValI32})
	}
	e.tyDirects = make([]uint32, len(ir.Funcs))
	for i, fn := range ir.Funcs {
		if i == ir.MainFunc {
			e.tyDirects[i] = e.tyVoidToI64
		} else {
			ps := make([]wasmx.ValType, len(fn.Params))
			for j := range ps {
				ps[j] = wasmx.ValI64
			}
			e.tyDirects[i] = addType(ps, []wasmx.ValType{wasmx.ValI64})
		}
	}

	var typeSec []byte
	typeSec = uleb(typeSec, uint64(len(types)))
	for _, ft := range types {
		typeSec = append(typeSec, 0x60)
		typeSec = uleb(typeSec, uint64(len(ft.Params)))
		for _, p := range ft.Params {
			typeSec = append(typeSec, byte(p))
		}
		typeSec = uleb(typeSec, uint64(len(ft.Results)))
		for _, r := range ft.Results {
			typeSec = append(typeSec, byte(r))
		}
	}

	// 2. Import Section
	var impSec []byte
	if ir.UsesWASI {
		impSec = uleb(impSec, 1)
		impSec = wasmStr(impSec, "wasi_snapshot_preview1")
		impSec = wasmStr(impSec, "fd_write")
		impSec = append(impSec, 0x00)
		impSec = uleb(impSec, uint64(e.tyWasiWrite))
	}

	// 3. Function Section
	var funcTypes []uint32
	funcTypes = append(funcTypes, e.tyVoidVoid)  // gc_mark
	funcTypes = append(funcTypes, e.tyVoidVoid)  // gc_sweep
	funcTypes = append(funcTypes, e.tyI32ToI32)  // freelist_alloc
	funcTypes = append(funcTypes, e.tyI32I32I64) // gc_alloc
	funcTypes = append(funcTypes, e.tyI64I64I64) // str_concat
	funcTypes = append(funcTypes, e.tyI64I64I64) // val_eq
	if ir.UsesWASI {
		funcTypes = append(funcTypes, e.tyI64ToI64)
		funcTypes = append(funcTypes, e.tyI64ToI64)
	}
	funcTypes = append(funcTypes, e.tyDirects...)

	var funcSec []byte
	funcSec = uleb(funcSec, uint64(len(funcTypes)))
	for _, tid := range funcTypes {
		funcSec = uleb(funcSec, uint64(tid))
	}

	// 4. Table Section (for closure call_indirect)
	numUserFuncs := uint32(len(ir.Funcs))
	var tblSec []byte
	tblSec = uleb(tblSec, 1)
	tblSec = append(tblSec, 0x70, 0x00) // funcref, min-only
	tblSec = uleb(tblSec, uint64(numUserFuncs))

	// 5. Memory Section: (memory initPages 64)
	var memSec []byte
	memSec = uleb(memSec, 1)
	memSec = append(memSec, 0x01)
	memSec = uleb(memSec, uint64(e.initPages))
	memSec = uleb(memSec, uint64(memMaxPages))

	// 6. Global Section: $root_sp (0), $free_head (1), $heap_end (2)
	var globSec []byte
	globSec = uleb(globSec, 3)
	// global 0: $root_sp = memRootBase
	globSec = append(globSec, byte(wasmx.ValI32), 0x01, wasmx.OpI32Const)
	globSec = sleb(globSec, int64(memRootBase))
	globSec = append(globSec, wasmx.OpEnd)
	// global 1: $free_head = e.heapBase
	globSec = append(globSec, byte(wasmx.ValI32), 0x01, wasmx.OpI32Const)
	globSec = sleb(globSec, int64(e.heapBase))
	globSec = append(globSec, wasmx.OpEnd)
	// global 2: $heap_end = heapEnd
	globSec = append(globSec, byte(wasmx.ValI32), 0x01, wasmx.OpI32Const)
	globSec = sleb(globSec, int64(heapEnd))
	globSec = append(globSec, wasmx.OpEnd)

	// 7. Export Section: memory + main
	var expSec []byte
	expSec = uleb(expSec, 2)
	expSec = wasmStr(expSec, "memory")
	expSec = append(expSec, 0x02, 0x00)
	expSec = wasmStr(expSec, "main")
	expSec = append(expSec, 0x00)
	expSec = uleb(expSec, uint64(e.codeStart+ir.MainFunc))

	// 9. Element Section: populate table[0..numUserFuncs-1] with user funcs
	var elemSec []byte
	elemSec = uleb(elemSec, 1)
	elemSec = append(elemSec, 0x00, wasmx.OpI32Const, 0x00, wasmx.OpEnd)
	elemSec = uleb(elemSec, uint64(numUserFuncs))
	for i := 0; i < int(numUserFuncs); i++ {
		elemSec = uleb(elemSec, uint64(e.codeStart+i))
	}

	// 10. Code Section
	var bodies [][]byte
	bodies = append(bodies, e.emitGCMark())
	bodies = append(bodies, e.emitGCSweep())
	bodies = append(bodies, e.emitFreeAlloc())
	bodies = append(bodies, e.emitGCAlloc())
	bodies = append(bodies, e.emitStrConcat())
	bodies = append(bodies, e.emitValEq())
	if ir.UsesWASI {
		bodies = append(bodies, e.emitPrintInt())
		bodies = append(bodies, e.emitPrintStr())
	}
	for i, fn := range ir.Funcs {
		bodies = append(bodies, e.emitUserFunc(i, fn))
	}
	var codeSec []byte
	codeSec = uleb(codeSec, uint64(len(bodies)))
	for _, b := range bodies {
		codeSec = uleb(codeSec, uint64(len(b)))
		codeSec = append(codeSec, b...)
	}

	// 11. Data Section: static strings (if any) + initial free block at heapBase
	var initFree [12]byte
	putLE32(initFree[0:4], heapEnd-e.heapBase)
	putLE32(initFree[4:8], 1) // is_free = 1
	putLE32(initFree[8:12], 0)

	var dataSec []byte
	segCount := 1
	if len(staticData) > 0 {
		segCount = 2
	}
	dataSec = uleb(dataSec, uint64(segCount))
	if len(staticData) > 0 {
		dataSec = append(dataSec, 0x00, wasmx.OpI32Const)
		dataSec = sleb(dataSec, int64(memStaticBase))
		dataSec = append(dataSec, wasmx.OpEnd)
		dataSec = uleb(dataSec, uint64(len(staticData)))
		dataSec = append(dataSec, staticData...)
	}
	dataSec = append(dataSec, 0x00, wasmx.OpI32Const)
	dataSec = sleb(dataSec, int64(e.heapBase))
	dataSec = append(dataSec, wasmx.OpEnd)
	dataSec = uleb(dataSec, 12)
	dataSec = append(dataSec, initFree[:]...)

	out := []byte{0x00, 0x61, 0x73, 0x6D, 0x01, 0x00, 0x00, 0x00}
	out = append(out, wasmSec(1, typeSec)...)
	if ir.UsesWASI {
		out = append(out, wasmSec(2, impSec)...)
	}
	out = append(out, wasmSec(3, funcSec)...)
	out = append(out, wasmSec(4, tblSec)...)
	out = append(out, wasmSec(5, memSec)...)
	out = append(out, wasmSec(6, globSec)...)
	out = append(out, wasmSec(7, expSec)...)
	out = append(out, wasmSec(9, elemSec)...)
	out = append(out, wasmSec(10, codeSec)...)
	out = append(out, wasmSec(11, dataSec)...)
	return out, nil
}

func putLE32(b []byte, v uint32) {
	b[0], b[1], b[2], b[3] = byte(v), byte(v>>8), byte(v>>16), byte(v>>24)
}

type bc struct {
	b []byte
}

func (c *bc) op(o byte)           { c.b = append(c.b, o) }
func (c *bc) u32(v uint32)        { c.b = uleb(c.b, uint64(v)) }
func (c *bc) i32c(v int32)        { c.b = append(c.b, wasmx.OpI32Const); c.b = sleb(c.b, int64(v)) }
func (c *bc) i64c(v int64)        { c.b = append(c.b, wasmx.OpI64Const); c.b = sleb(c.b, v) }
func (c *bc) lget(idx uint32)     { c.op(wasmx.OpLocalGet); c.u32(idx) }
func (c *bc) lset(idx uint32)     { c.op(wasmx.OpLocalSet); c.u32(idx) }
func (c *bc) ltee(idx uint32)     { c.op(wasmx.OpLocalTee); c.u32(idx) }
func (c *bc) gget(idx uint32)     { c.op(wasmx.OpGlobalGet); c.u32(idx) }
func (c *bc) gset(idx uint32)     { c.op(wasmx.OpGlobalSet); c.u32(idx) }
func (c *bc) call(idx uint32)     { c.op(wasmx.OpCall); c.u32(idx) }
func (c *bc) load32(off uint32)   { c.op(wasmx.OpI32Load); c.u32(2); c.u32(off) }
func (c *bc) load64(off uint32)   { c.op(wasmx.OpI64Load); c.u32(3); c.u32(off) }
func (c *bc) load8u(off uint32)   { c.op(wasmx.OpI32Load8U); c.u32(0); c.u32(off) }
func (c *bc) store32(off uint32)  { c.op(wasmx.OpI32Store); c.u32(2); c.u32(off) }
func (c *bc) store64(off uint32)  { c.op(wasmx.OpI64Store); c.u32(3); c.u32(off) }
func (c *bc) store8(off uint32)   { c.op(wasmx.OpI32Store8); c.u32(0); c.u32(off) }

func wrapBody(localGroups [][2]uint32, code []byte) []byte {
	var out []byte
	out = uleb(out, uint64(len(localGroups)))
	for _, g := range localGroups {
		out = uleb(out, uint64(g[0]))
		out = append(out, byte(g[1]))
	}
	out = append(out, code...)
	out = append(out, wasmx.OpEnd)
	return out
}

// emitGCMark emits iterative mark-stack tracer over [memRootBase..$root_sp).
func (e *wasmEmitter) emitGCMark() []byte {
	// locals: 0:p(i32), 1:mark_sp(i32), 2:ptr(i32), 3:meta(i32), 4:n(i32), 5:i(i32), 6:v(i64)
	var c bc
	c.i32c(memMarkBase)
	c.lset(1) // mark_sp
	c.i32c(memRootBase)
	c.lset(0) // p

	// Loop 1: scan shadow root stack
	c.op(wasmx.OpBlock); c.op(0x40)
	c.op(wasmx.OpLoop); c.op(0x40)
	c.lget(0); c.gget(0); c.op(wasmx.OpI32GeU); c.op(wasmx.OpBrIf); c.u32(1)
	c.lget(0); c.load64(0); c.ltee(6)
	c.i64c(1); c.op(wasmx.OpI64And); c.op(wasmx.OpI64Eqz)
	c.op(wasmx.OpIf); c.op(0x40)
	c.lget(6); c.op(wasmx.OpI32WrapI64); c.ltee(2)
	c.i32c(int32(e.heapBase)); c.op(wasmx.OpI32GeU)
	c.op(wasmx.OpIf); c.op(0x40)
	c.lget(2); c.load32(4); c.ltee(3)
	c.i32c(2); c.op(wasmx.OpI32And); c.op(wasmx.OpI32Eqz)
	c.op(wasmx.OpIf); c.op(0x40)
	c.lget(2); c.lget(3); c.i32c(2); c.op(wasmx.OpI32Or); c.store32(4)
	c.lget(1); c.i32c(memMarkLimit); c.op(wasmx.OpI32LtU)
	c.op(wasmx.OpIf); c.op(0x40)
	c.lget(1); c.lget(2); c.store32(0)
	c.lget(1); c.i32c(4); c.op(wasmx.OpI32Add); c.lset(1)
	c.op(wasmx.OpEnd)
	c.op(wasmx.OpEnd)
	c.op(wasmx.OpEnd)
	c.op(wasmx.OpEnd)
	c.lget(0); c.i32c(8); c.op(wasmx.OpI32Add); c.lset(0)
	c.op(wasmx.OpBr); c.u32(0)
	c.op(wasmx.OpEnd); c.op(wasmx.OpEnd)

	// Loop 2: drain mark_sp worklist
	c.op(wasmx.OpBlock); c.op(0x40)
	c.op(wasmx.OpLoop); c.op(0x40)
	c.lget(1); c.i32c(memMarkBase); c.op(wasmx.OpI32LeU); c.op(wasmx.OpBrIf); c.u32(1)
	c.lget(1); c.i32c(4); c.op(wasmx.OpI32Sub); c.ltee(1)
	c.load32(0); c.ltee(2)
	c.load32(4); c.ltee(3)
	c.i32c(2); c.op(wasmx.OpI32ShrU); c.i32c(0xFF); c.op(wasmx.OpI32And); c.i32c(2); c.op(wasmx.OpI32Ne)
	c.op(wasmx.OpIf); c.op(0x40)
	c.lget(3); c.i32c(10); c.op(wasmx.OpI32ShrU); c.lset(4) // n_vals
	c.i32c(0); c.lset(5) // i
	c.op(wasmx.OpBlock); c.op(0x40)
	c.op(wasmx.OpLoop); c.op(0x40)
	c.lget(5); c.lget(4); c.op(wasmx.OpI32GeU); c.op(wasmx.OpBrIf); c.u32(1)
	c.lget(2); c.lget(5); c.i32c(3); c.op(wasmx.OpI32Shl); c.op(wasmx.OpI32Add); c.load64(8); c.ltee(6)
	c.i64c(1); c.op(wasmx.OpI64And); c.op(wasmx.OpI64Eqz)
	c.op(wasmx.OpIf); c.op(0x40)
	c.lget(6); c.op(wasmx.OpI32WrapI64); c.ltee(0) // child ptr in local 0
	c.i32c(int32(e.heapBase)); c.op(wasmx.OpI32GeU)
	c.op(wasmx.OpIf); c.op(0x40)
	c.lget(0); c.load32(4); c.ltee(3)
	c.i32c(2); c.op(wasmx.OpI32And); c.op(wasmx.OpI32Eqz)
	c.op(wasmx.OpIf); c.op(0x40)
	c.lget(0); c.lget(3); c.i32c(2); c.op(wasmx.OpI32Or); c.store32(4)
	c.lget(1); c.i32c(memMarkLimit); c.op(wasmx.OpI32LtU)
	c.op(wasmx.OpIf); c.op(0x40)
	c.lget(1); c.lget(0); c.store32(0)
	c.lget(1); c.i32c(4); c.op(wasmx.OpI32Add); c.lset(1)
	c.op(wasmx.OpEnd)
	c.op(wasmx.OpEnd)
	c.op(wasmx.OpEnd)
	c.op(wasmx.OpEnd)
	c.lget(5); c.i32c(1); c.op(wasmx.OpI32Add); c.lset(5)
	c.op(wasmx.OpBr); c.u32(0)
	c.op(wasmx.OpEnd); c.op(wasmx.OpEnd)
	c.op(wasmx.OpEnd)
	c.op(wasmx.OpBr); c.u32(0)
	c.op(wasmx.OpEnd); c.op(wasmx.OpEnd)

	return wrapBody([][2]uint32{{6, uint32(wasmx.ValI32)}, {1, uint32(wasmx.ValI64)}}, c.b)
}

func (e *wasmEmitter) emitGCSweep() []byte {
	// locals: 0:p, 1:sz, 2:meta, 3:run_start, 4:run_size, 5:new_head (all i32)
	var c bc
	c.i32c(int32(e.heapBase)); c.lset(0)
	c.i32c(0); c.lset(3)
	c.i32c(0); c.lset(4)
	c.i32c(0); c.lset(5)

	c.op(wasmx.OpBlock); c.op(0x40)
	c.op(wasmx.OpLoop); c.op(0x40)
	c.lget(0); c.gget(2); c.op(wasmx.OpI32GeU); c.op(wasmx.OpBrIf); c.u32(1)
	c.lget(0); c.load32(0); c.lset(1)
	c.lget(0); c.load32(4); c.ltee(2)
	c.i32c(2); c.op(wasmx.OpI32And)
	c.op(wasmx.OpIf); c.op(0x40)
	// live: clear mark bit
	c.lget(0); c.lget(2); c.i32c(-3); c.op(wasmx.OpI32And); c.store32(4)
	c.lget(3); c.i32c(0); c.op(wasmx.OpI32Ne)
	c.op(wasmx.OpIf); c.op(0x40)
	c.lget(3); c.lget(4); c.store32(0)
	c.lget(3); c.i32c(1); c.store32(4)
	c.lget(3); c.lget(5); c.store32(8)
	c.lget(3); c.lset(5)
	c.i32c(0); c.lset(3)
	c.i32c(0); c.lset(4)
	c.op(wasmx.OpEnd)
	c.op(wasmx.OpElse)
	// dead/free: coalesce
	c.lget(3); c.op(wasmx.OpI32Eqz)
	c.op(wasmx.OpIf); c.op(0x40)
	c.lget(0); c.lset(3)
	c.lget(1); c.lset(4)
	c.op(wasmx.OpElse)
	c.lget(4); c.lget(1); c.op(wasmx.OpI32Add); c.lset(4)
	c.op(wasmx.OpEnd)
	c.op(wasmx.OpEnd)

	c.lget(0); c.lget(1); c.op(wasmx.OpI32Add); c.lset(0)
	c.op(wasmx.OpBr); c.u32(0)
	c.op(wasmx.OpEnd); c.op(wasmx.OpEnd)

	c.lget(3); c.i32c(0); c.op(wasmx.OpI32Ne)
	c.op(wasmx.OpIf); c.op(0x40)
	c.lget(3); c.lget(4); c.store32(0)
	c.lget(3); c.i32c(1); c.store32(4)
	c.lget(3); c.lget(5); c.store32(8)
	c.lget(3); c.lset(5)
	c.op(wasmx.OpEnd)
	c.lget(5); c.gset(1)

	return wrapBody([][2]uint32{{6, uint32(wasmx.ValI32)}}, c.b)
}

func (e *wasmEmitter) emitFreeAlloc() []byte {
	// param 0: req(i32) -> i32
	// locals: 1:prev, 2:cur, 3:sz, 4:next, 5:rem
	var c bc
	c.i32c(0); c.lset(1)
	c.gget(1); c.lset(2)
	c.op(wasmx.OpBlock); c.op(0x40)
	c.op(wasmx.OpLoop); c.op(0x40)
	c.lget(2); c.op(wasmx.OpI32Eqz); c.op(wasmx.OpBrIf); c.u32(1)
	c.lget(2); c.load32(0); c.ltee(3)
	c.lget(0); c.op(wasmx.OpI32GeU)
	c.op(wasmx.OpIf); c.op(0x40)
	c.lget(2); c.load32(8); c.lset(4)
	c.lget(3); c.lget(0); c.op(wasmx.OpI32Sub); c.i32c(16); c.op(wasmx.OpI32GeU)
	c.op(wasmx.OpIf); c.op(0x40)
	c.lget(2); c.lget(0); c.op(wasmx.OpI32Add); c.ltee(5)
	c.lget(3); c.lget(0); c.op(wasmx.OpI32Sub); c.store32(0)
	c.lget(5); c.i32c(1); c.store32(4)
	c.lget(5); c.lget(4); c.store32(8)
	c.lget(1); c.op(wasmx.OpI32Eqz)
	c.op(wasmx.OpIf); c.op(0x40); c.lget(5); c.gset(1); c.op(wasmx.OpElse); c.lget(1); c.lget(5); c.store32(8); c.op(wasmx.OpEnd)
	c.lget(2); c.lget(0); c.store32(0)
	c.op(wasmx.OpElse)
	c.lget(1); c.op(wasmx.OpI32Eqz)
	c.op(wasmx.OpIf); c.op(0x40); c.lget(4); c.gset(1); c.op(wasmx.OpElse); c.lget(1); c.lget(4); c.store32(8); c.op(wasmx.OpEnd)
	c.op(wasmx.OpEnd)
	c.lget(2); c.op(wasmx.OpReturn)
	c.op(wasmx.OpEnd)
	c.lget(2); c.lset(1)
	c.lget(2); c.load32(8); c.lset(2)
	c.op(wasmx.OpBr); c.u32(0)
	c.op(wasmx.OpEnd); c.op(wasmx.OpEnd)
	c.i32c(0)
	return wrapBody([][2]uint32{{5, uint32(wasmx.ValI32)}}, c.b)
}

func (e *wasmEmitter) emitGCAlloc() []byte {
	// params: 0:n_vals(i32), 1:tag(i32) -> i64
	// locals: 2:req, 3:p, 4:need_pages, 5:old_pages, 6:new_blk, 7:new_sz, 8:i
	var c bc
	c.lget(1); c.i32c(2); c.op(wasmx.OpI32Eq)
	c.op(wasmx.OpIf); c.op(byte(wasmx.ValI32))
	c.lget(0); c.i32c(7); c.op(wasmx.OpI32Add); c.i32c(-8); c.op(wasmx.OpI32And)
	c.op(wasmx.OpElse)
	c.lget(0); c.i32c(3); c.op(wasmx.OpI32Shl)
	c.op(wasmx.OpEnd)
	c.i32c(8); c.op(wasmx.OpI32Add); c.ltee(2)
	c.i32c(16); c.op(wasmx.OpI32LtU)
	c.op(wasmx.OpIf); c.op(0x40); c.i32c(16); c.lset(2); c.op(wasmx.OpEnd)

	c.lget(2); c.call(e.fnFreeAlloc); c.ltee(3)
	c.op(wasmx.OpI32Eqz)
	c.op(wasmx.OpIf); c.op(0x40)
	c.call(e.fnGCMark)
	c.call(e.fnGCSweep)
	c.lget(2); c.call(e.fnFreeAlloc); c.ltee(3)
	c.op(wasmx.OpI32Eqz)
	c.op(wasmx.OpIf); c.op(0x40)
	// Try memory.grow within max_pages = 64
	c.lget(2); c.i32c(65535); c.op(wasmx.OpI32Add); c.i32c(16); c.op(wasmx.OpI32ShrU); c.lset(4)
	c.lget(4); c.op(wasmx.OpMemoryGrow); c.op(0x00); c.ltee(5)
	c.i32c(-1); c.op(wasmx.OpI32Eq)
	c.op(wasmx.OpIf); c.op(0x40); c.op(wasmx.OpUnreachable); c.op(wasmx.OpEnd)
	c.lget(5); c.i32c(16); c.op(wasmx.OpI32Shl); c.lset(6)
	c.lget(4); c.i32c(16); c.op(wasmx.OpI32Shl); c.lset(7)
	c.lget(6); c.lget(7); c.store32(0)
	c.lget(6); c.i32c(1); c.store32(4)
	c.lget(6); c.gget(1); c.store32(8)
	c.lget(6); c.gset(1)
	c.lget(6); c.lget(7); c.op(wasmx.OpI32Add); c.gset(2)
	c.lget(2); c.call(e.fnFreeAlloc); c.ltee(3)
	c.op(wasmx.OpI32Eqz)
	c.op(wasmx.OpIf); c.op(0x40); c.op(wasmx.OpUnreachable); c.op(wasmx.OpEnd)
	c.op(wasmx.OpEnd)
	c.op(wasmx.OpEnd)

	// Set header meta: (n_vals << 10) | (tag << 2)
	c.lget(3)
	c.lget(0); c.i32c(10); c.op(wasmx.OpI32Shl)
	c.lget(1); c.i32c(2); c.op(wasmx.OpI32Shl); c.op(wasmx.OpI32Or)
	c.store32(4)

	// Zero payload words (with 1 if tag != 2 so GC treats uninit Value slots as unit; 0 if tag == 2)
	c.lget(3); c.load32(0); c.lset(7) // actual blk size
	c.i32c(8); c.lset(8)
	c.op(wasmx.OpBlock); c.op(0x40)
	c.op(wasmx.OpLoop); c.op(0x40)
	c.lget(8); c.lget(7); c.op(wasmx.OpI32GeU); c.op(wasmx.OpBrIf); c.u32(1)
	c.lget(3); c.lget(8); c.op(wasmx.OpI32Add)
	c.lget(1); c.i32c(2); c.op(wasmx.OpI32Eq)
	c.op(wasmx.OpIf); c.op(byte(wasmx.ValI64)); c.i64c(0); c.op(wasmx.OpElse); c.i64c(1); c.op(wasmx.OpEnd)
	c.store64(0)
	c.lget(8); c.i32c(8); c.op(wasmx.OpI32Add); c.lset(8)
	c.op(wasmx.OpBr); c.u32(0)
	c.op(wasmx.OpEnd); c.op(wasmx.OpEnd)

	c.lget(3); c.op(wasmx.OpI64ExtendI32U)
	return wrapBody([][2]uint32{{7, uint32(wasmx.ValI32)}}, c.b)
}

func (e *wasmEmitter) emitStrConcat() []byte {
	// params: 0:a(i64), 1:b(i64) -> i64
	// Push a, b on shadow root stack across gc_alloc!
	// locals: 2:pa, 3:pb, 4:la, 5:lb, 6:pd, 7:i, 8:rb (i32), 9:res (i64)
	var c bc
	c.gget(0); c.lset(8)
	c.lget(8); c.lget(0); c.store64(0)
	c.lget(8); c.lget(1); c.store64(8)
	c.lget(8); c.i32c(16); c.op(wasmx.OpI32Add); c.gset(0)

	c.lget(0); c.op(wasmx.OpI32WrapI64); c.load32(4); c.i32c(10); c.op(wasmx.OpI32ShrU); c.lset(4)
	c.lget(1); c.op(wasmx.OpI32WrapI64); c.load32(4); c.i32c(10); c.op(wasmx.OpI32ShrU); c.lset(5)
	c.lget(4); c.lget(5); c.op(wasmx.OpI32Add); c.i32c(2); c.call(e.fnGCAlloc); c.ltee(9)
	c.op(wasmx.OpI32WrapI64); c.lset(6)

	c.lget(8); c.load64(0); c.op(wasmx.OpI32WrapI64); c.lset(2)
	c.lget(8); c.load64(8); c.op(wasmx.OpI32WrapI64); c.lset(3)

	c.i32c(0); c.lset(7)
	c.op(wasmx.OpBlock); c.op(0x40)
	c.op(wasmx.OpLoop); c.op(0x40)
	c.lget(7); c.lget(4); c.op(wasmx.OpI32GeU); c.op(wasmx.OpBrIf); c.u32(1)
	c.lget(6); c.lget(7); c.op(wasmx.OpI32Add)
	c.lget(2); c.lget(7); c.op(wasmx.OpI32Add); c.load8u(8)
	c.store8(8)
	c.lget(7); c.i32c(1); c.op(wasmx.OpI32Add); c.lset(7)
	c.op(wasmx.OpBr); c.u32(0)
	c.op(wasmx.OpEnd); c.op(wasmx.OpEnd)

	c.i32c(0); c.lset(7)
	c.op(wasmx.OpBlock); c.op(0x40)
	c.op(wasmx.OpLoop); c.op(0x40)
	c.lget(7); c.lget(5); c.op(wasmx.OpI32GeU); c.op(wasmx.OpBrIf); c.u32(1)
	c.lget(6); c.lget(4); c.op(wasmx.OpI32Add); c.lget(7); c.op(wasmx.OpI32Add)
	c.lget(3); c.lget(7); c.op(wasmx.OpI32Add); c.load8u(8)
	c.store8(8)
	c.lget(7); c.i32c(1); c.op(wasmx.OpI32Add); c.lset(7)
	c.op(wasmx.OpBr); c.u32(0)
	c.op(wasmx.OpEnd); c.op(wasmx.OpEnd)

	c.lget(8); c.gset(0)
	c.lget(9)
	return wrapBody([][2]uint32{{7, uint32(wasmx.ValI32)}, {1, uint32(wasmx.ValI64)}}, c.b)
}

func (e *wasmEmitter) emitValEq() []byte {
	// params: 0:a(i64), 1:b(i64) -> i64 (tagged bool)
	// Fast structural equality: if a==b -> true; if either odd -> false; compare tag & contents.
	// locals: 2:pa, 3:pb, 4:ma, 5:mb, 6:n, 7:i (i32)
	var c bc
	c.lget(0); c.lget(1); c.op(wasmx.OpI64Eq)
	c.op(wasmx.OpIf); c.op(0x40); c.i64c(3); c.op(wasmx.OpReturn); c.op(wasmx.OpEnd)
	c.lget(0); c.lget(1); c.op(wasmx.OpI64Or); c.i64c(1); c.op(wasmx.OpI64And); c.i64c(0); c.op(wasmx.OpI64Ne)
	c.op(wasmx.OpIf); c.op(0x40); c.i64c(1); c.op(wasmx.OpReturn); c.op(wasmx.OpEnd) // 1 = tagged false (0<<1|1)

	c.lget(0); c.op(wasmx.OpI32WrapI64); c.ltee(2)
	c.load32(4); c.lset(4)
	c.lget(1); c.op(wasmx.OpI32WrapI64); c.ltee(3)
	c.load32(4); c.lset(5)
	c.lget(4); c.lget(5); c.op(wasmx.OpI32Ne)
	c.op(wasmx.OpIf); c.op(0x40); c.i64c(1); c.op(wasmx.OpReturn); c.op(wasmx.OpEnd)

	c.lget(4); c.i32c(10); c.op(wasmx.OpI32ShrU); c.lset(6)
	c.lget(4); c.i32c(2); c.op(wasmx.OpI32ShrU); c.i32c(0xFF); c.op(wasmx.OpI32And); c.i32c(2); c.op(wasmx.OpI32Eq)
	c.op(wasmx.OpIf); c.op(0x40)
	// String byte-by-byte compare
	c.i32c(0); c.lset(7)
	c.op(wasmx.OpBlock); c.op(0x40)
	c.op(wasmx.OpLoop); c.op(0x40)
	c.lget(7); c.lget(6); c.op(wasmx.OpI32GeU); c.op(wasmx.OpBrIf); c.u32(1)
	c.lget(2); c.lget(7); c.op(wasmx.OpI32Add); c.load8u(8)
	c.lget(3); c.lget(7); c.op(wasmx.OpI32Add); c.load8u(8)
	c.op(wasmx.OpI32Ne)
	c.op(wasmx.OpIf); c.op(0x40); c.i64c(1); c.op(wasmx.OpReturn); c.op(wasmx.OpEnd)
	c.lget(7); c.i32c(1); c.op(wasmx.OpI32Add); c.lset(7)
	c.op(wasmx.OpBr); c.u32(0)
	c.op(wasmx.OpEnd); c.op(wasmx.OpEnd)
	c.i64c(3); c.op(wasmx.OpReturn)
	c.op(wasmx.OpEnd)

	// Tuple/ADT/Record recursive compare
	c.i32c(0); c.lset(7)
	c.op(wasmx.OpBlock); c.op(0x40)
	c.op(wasmx.OpLoop); c.op(0x40)
	c.lget(7); c.lget(6); c.op(wasmx.OpI32GeU); c.op(wasmx.OpBrIf); c.u32(1)
	c.lget(2); c.lget(7); c.i32c(3); c.op(wasmx.OpI32Shl); c.op(wasmx.OpI32Add); c.load64(8)
	c.lget(3); c.lget(7); c.i32c(3); c.op(wasmx.OpI32Shl); c.op(wasmx.OpI32Add); c.load64(8)
	c.call(e.fnValEq)
	c.i64c(1); c.op(wasmx.OpI64Eq)
	c.op(wasmx.OpIf); c.op(0x40); c.i64c(1); c.op(wasmx.OpReturn); c.op(wasmx.OpEnd)
	c.lget(7); c.i32c(1); c.op(wasmx.OpI32Add); c.lset(7)
	c.op(wasmx.OpBr); c.u32(0)
	c.op(wasmx.OpEnd); c.op(wasmx.OpEnd)
	c.i64c(3)
	return wrapBody([][2]uint32{{6, uint32(wasmx.ValI32)}}, c.b)
}

func (e *wasmEmitter) emitPrintStr() []byte {
	// param 0: str_ptr(i64) -> unit(1)
	var c bc
	c.i32c(0); c.lget(0); c.op(wasmx.OpI32WrapI64); c.i32c(8); c.op(wasmx.OpI32Add); c.store32(0)
	c.i32c(4); c.lget(0); c.op(wasmx.OpI32WrapI64); c.load32(4); c.i32c(10); c.op(wasmx.OpI32ShrU); c.store32(0)
	c.i32c(1); c.i32c(0); c.i32c(1); c.i32c(12); c.call(e.fnWasiWrite); c.op(wasmx.OpDrop)
	c.i64c(1)
	return wrapBody(nil, c.b)
}

func (e *wasmEmitter) emitPrintInt() []byte {
	// param 0: tagged_int(i64) -> unit(1)
	// locals: 1:v(i64), 2:neg(i32), 3:pos(i32), 4:d(i32)
	var c bc
	c.lget(0); c.i64c(1); c.op(wasmx.OpI64ShrS); c.lset(1)
	c.i32c(120); c.lset(3)
	c.lget(3); c.i32c(10); c.store8(0) // trailing \n
	c.lget(1); c.i64c(0); c.op(wasmx.OpI64LtS)
	c.op(wasmx.OpIf); c.op(0x40); c.i32c(1); c.lset(2); c.i64c(0); c.lget(1); c.op(wasmx.OpI64Sub); c.lset(1); c.op(wasmx.OpEnd)
	c.op(wasmx.OpBlock); c.op(0x40)
	c.op(wasmx.OpLoop); c.op(0x40)
	c.lget(3); c.i32c(1); c.op(wasmx.OpI32Sub); c.lset(3)
	c.lget(1); c.i64c(10); c.op(wasmx.OpI64RemU); c.op(wasmx.OpI32WrapI64); c.i32c(48); c.op(wasmx.OpI32Add); c.lset(4)
	c.lget(3); c.lget(4); c.store8(0)
	c.lget(1); c.i64c(10); c.op(wasmx.OpI64DivU); c.ltee(1)
	c.op(wasmx.OpI64Eqz); c.op(wasmx.OpBrIf); c.u32(1)
	c.op(wasmx.OpBr); c.u32(0)
	c.op(wasmx.OpEnd); c.op(wasmx.OpEnd)
	c.lget(2)
	c.op(wasmx.OpIf); c.op(0x40); c.lget(3); c.i32c(1); c.op(wasmx.OpI32Sub); c.ltee(3); c.i32c(45); c.store8(0); c.op(wasmx.OpEnd)
	c.i32c(0); c.lget(3); c.store32(0)
	c.i32c(4); c.i32c(121); c.lget(3); c.op(wasmx.OpI32Sub); c.store32(0)
	c.i32c(1); c.i32c(0); c.i32c(1); c.i32c(12); c.call(e.fnWasiWrite); c.op(wasmx.OpDrop)
	c.i64c(1)
	return wrapBody([][2]uint32{{1, uint32(wasmx.ValI64)}, {3, uint32(wasmx.ValI32)}}, c.b)
}

type fnCompileCtx struct {
	e        *wasmEmitter
	fnIdx    int
	fn       *IRFunc
	slots    *mapx.Map[string, int]
	numSlots int
	lRootB   uint32
	lTmpA    uint32
	lTmpB    uint32
	lTmpI    uint32
}

func (f *fnCompileCtx) slotOf(name string) int {
	if s, ok := f.slots.Get(name); ok {
		return s
	}
	s := f.numSlots
	f.numSlots++
	f.slots.Put(name, s)
	return s
}

func collectBlockSlots(b *IRBlock, f *fnCompileCtx) {
	if b == nil {
		return
	}
	for _, st := range b.Stmts {
		if st.Target != "" {
			f.slotOf(st.Target)
		}
		collectBlockSlots(st.Then, f)
		collectBlockSlots(st.Else, f)
		for _, arm := range st.Arms {
			for _, p := range arm.SubPats {
				collectPatSlots(p, f)
			}
			collectBlockSlots(arm.Body, f)
		}
	}
}

func collectPatSlots(p IRPat, f *fnCompileCtx) {
	if p.Kind == "var" && p.Name != "" {
		f.slotOf(p.Name)
	}
	for _, sp := range p.Sub {
		collectPatSlots(sp, f)
	}
}

func (e *wasmEmitter) emitUserFunc(fnIdx int, fn *IRFunc) []byte {
	nParams := len(fn.Params)
	fc := &fnCompileCtx{
		e:      e,
		fnIdx:  fnIdx,
		fn:     fn,
		slots:  mapx.NewStringMap[int](),
		lRootB: uint32(nParams),
		lTmpA:  uint32(nParams + 1),
		lTmpB:  uint32(nParams + 2),
		lTmpI:  uint32(nParams + 3),
	}
	for _, p := range fn.Params {
		fc.slotOf(p)
	}
	collectBlockSlots(fn.Body, fc)

	var bodyBC bc
	if fn.IsSelfRec {
		bodyBC.op(wasmx.OpLoop); bodyBC.op(byte(wasmx.ValI64))
	}

	fc.emitBlock(&bodyBC, fn.Body, 0)

	if fn.IsSelfRec {
		bodyBC.op(wasmx.OpEnd)
	}

	var c bc
	// Prologue: push shadow root slots [my_root_base .. my_root_base + numSlots*8)
	if fc.numSlots > 0 {
		c.gget(0); c.ltee(fc.lRootB)
		c.i32c(int32(fc.numSlots * 8)); c.op(wasmx.OpI32Add); c.gset(0)
		for s := 0; s < fc.numSlots; s++ {
			c.lget(fc.lRootB)
			if s < nParams {
				c.lget(uint32(s))
			} else {
				c.i64c(1) // tagged unit
			}
			c.store64(uint32(s * 8))
		}
	}
	c.b = append(c.b, bodyBC.b...)

	if fnIdx == e.ir.MainFunc && (e.ir.MainIsInt || e.ir.MainIsBool) {
		c.i64c(1); c.op(wasmx.OpI64ShrS)
	}

	if fc.numSlots > 0 {
		c.lset(fc.lTmpA)
		c.lget(fc.lRootB); c.gset(0)
		c.lget(fc.lTmpA)
	}

	return wrapBody([][2]uint32{
		{1, uint32(wasmx.ValI32)}, // lRootB
		{2, uint32(wasmx.ValI64)}, // lTmpA, lTmpB
		{1, uint32(wasmx.ValI32)}, // lTmpI
	}, c.b)
}

func (f *fnCompileCtx) loadSlot(c *bc, name string) {
	s := f.slotOf(name)
	c.lget(f.lRootB)
	c.load64(uint32(s * 8))
}

func (f *fnCompileCtx) storeSlot(c *bc, name string) {
	// Assumes value is on top of stack; uses lTmpA.
	s := f.slotOf(name)
	c.lset(f.lTmpA)
	c.lget(f.lRootB)
	c.lget(f.lTmpA)
	c.store64(uint32(s * 8))
}

func (f *fnCompileCtx) emitVal(c *bc, v IRVal) {
	switch v.Kind {
	case IRInt:
		c.i64c((v.IntVal << 1) | 1)
	case IRBool:
		if v.BoolVal {
			c.i64c(3)
		} else {
			c.i64c(1)
		}
	case IRUnit:
		c.i64c(1)
	case IRString:
		off := f.e.strOffsets[v.IntVal]
		c.i64c(int64(off))
	case IRVar:
		f.loadSlot(c, v.Name)
	}
}

func (f *fnCompileCtx) emitBlock(c *bc, b *IRBlock, loopDepth int) {
	if b == nil {
		c.i64c(1)
		return
	}
	for _, st := range b.Stmts {
		f.emitStmt(c, st, loopDepth)
	}
	f.emitVal(c, b.Result)
}

func (f *fnCompileCtx) emitStmt(c *bc, st IRStmt, loopDepth int) {
	switch st.Op {
	case OpAtom:
		f.emitVal(c, st.Args[0])
		f.storeSlot(c, st.Target)

	case OpUn:
		f.emitVal(c, st.Args[0])
		if st.UnOp == "-" {
			c.i64c(1); c.op(wasmx.OpI64ShrS)
			c.lset(f.lTmpA)
			c.i64c(0); c.lget(f.lTmpA); c.op(wasmx.OpI64Sub)
			c.i64c(1); c.op(wasmx.OpI64Shl); c.i64c(1); c.op(wasmx.OpI64Or)
		} else {
			// not: 3 <-> 1 (XOR 2)
			c.i64c(2); c.op(wasmx.OpI64Xor)
		}
		f.storeSlot(c, st.Target)

	case OpBin:
		if st.BinOp == "^" {
			f.emitVal(c, st.Args[0])
			f.emitVal(c, st.Args[1])
			c.call(f.e.fnStrConcat)
			f.storeSlot(c, st.Target)
			return
		}
		if st.BinOp == "=" || st.BinOp == "<>" {
			f.emitVal(c, st.Args[0])
			f.emitVal(c, st.Args[1])
			c.call(f.e.fnValEq)
			if st.BinOp == "<>" {
				c.i64c(2); c.op(wasmx.OpI64Xor)
			}
			f.storeSlot(c, st.Target)
			return
		}
		// Integer arithmetic / comparison
		f.emitVal(c, st.Args[0]); c.i64c(1); c.op(wasmx.OpI64ShrS)
		f.emitVal(c, st.Args[1]); c.i64c(1); c.op(wasmx.OpI64ShrS)
		switch st.BinOp {
		case "+":
			c.op(wasmx.OpI64Add); c.i64c(1); c.op(wasmx.OpI64Shl); c.i64c(1); c.op(wasmx.OpI64Or)
		case "-":
			c.op(wasmx.OpI64Sub); c.i64c(1); c.op(wasmx.OpI64Shl); c.i64c(1); c.op(wasmx.OpI64Or)
		case "*":
			c.op(wasmx.OpI64Mul); c.i64c(1); c.op(wasmx.OpI64Shl); c.i64c(1); c.op(wasmx.OpI64Or)
		case "/":
			c.op(wasmx.OpI64DivS); c.i64c(1); c.op(wasmx.OpI64Shl); c.i64c(1); c.op(wasmx.OpI64Or)
		case "%":
			c.op(wasmx.OpI64RemS); c.i64c(1); c.op(wasmx.OpI64Shl); c.i64c(1); c.op(wasmx.OpI64Or)
		case "<":
			c.op(wasmx.OpI64LtS); c.op(wasmx.OpI64ExtendI32U); c.i64c(1); c.op(wasmx.OpI64Shl); c.i64c(1); c.op(wasmx.OpI64Or)
		case "<=":
			c.op(wasmx.OpI64LeS); c.op(wasmx.OpI64ExtendI32U); c.i64c(1); c.op(wasmx.OpI64Shl); c.i64c(1); c.op(wasmx.OpI64Or)
		case ">":
			c.op(wasmx.OpI64GtS); c.op(wasmx.OpI64ExtendI32U); c.i64c(1); c.op(wasmx.OpI64Shl); c.i64c(1); c.op(wasmx.OpI64Or)
		case ">=":
			c.op(wasmx.OpI64GeS); c.op(wasmx.OpI64ExtendI32U); c.i64c(1); c.op(wasmx.OpI64Shl); c.i64c(1); c.op(wasmx.OpI64Or)
		}
		f.storeSlot(c, st.Target)

	case OpTuple, OpRecord:
		n := len(st.Args)
		c.i32c(int32(n)); c.i32c(0); c.call(f.e.fnGCAlloc); c.lset(f.lTmpB)
		for i, a := range st.Args {
			f.emitVal(c, a)
			c.lset(f.lTmpA)
			c.lget(f.lTmpB); c.op(wasmx.OpI32WrapI64); c.lget(f.lTmpA); c.store64(uint32(8 + i*8))
		}
		c.lget(f.lTmpB)
		f.storeSlot(c, st.Target)

	case OpField:
		f.emitVal(c, st.Args[0])
		c.op(wasmx.OpI32WrapI64)
		c.load64(uint32(8 + st.FieldIdx*8))
		f.storeSlot(c, st.Target)

	case OpCtor:
		n := 1
		if len(st.Args) > 0 {
			n = 2
		}
		c.i32c(int32(n)); c.i32c(1); c.call(f.e.fnGCAlloc); c.lset(f.lTmpB)
		c.lget(f.lTmpB); c.op(wasmx.OpI32WrapI64); c.i64c((int64(st.CtorTag) << 1) | 1); c.store64(8)
		if len(st.Args) > 0 {
			f.emitVal(c, st.Args[0])
			c.lset(f.lTmpA)
			c.lget(f.lTmpB); c.op(wasmx.OpI32WrapI64); c.lget(f.lTmpA); c.store64(16)
		}
		c.lget(f.lTmpB)
		f.storeSlot(c, st.Target)

	case OpClosure:
		n := 1 + len(st.Args)
		c.i32c(int32(n)); c.i32c(0); c.call(f.e.fnGCAlloc); c.lset(f.lTmpB)
		c.lget(f.lTmpB); c.op(wasmx.OpI32WrapI64); c.i64c((int64(st.FuncIdx) << 1) | 1); c.store64(8)
		for i, a := range st.Args {
			f.emitVal(c, a)
			c.lset(f.lTmpA)
			c.lget(f.lTmpB); c.op(wasmx.OpI32WrapI64); c.lget(f.lTmpA); c.store64(uint32(16 + i*8))
		}
		c.lget(f.lTmpB)
		f.storeSlot(c, st.Target)

	case OpCallDirect:
		if st.IsTail && f.fn.IsSelfRec && st.FuncIdx == f.fnIdx {
			// TCO loop lowering: evaluate all args, store into params' root slots, br $tail!
			tmpNames := make([]string, len(st.Args))
			for i, a := range st.Args {
				f.emitVal(c, a)
				tmp := "__tco_" + f.fn.Params[i]
				tmpNames[i] = tmp
				s := f.slotOf(tmp)
				c.lset(f.lTmpA)
				c.lget(f.lRootB); c.lget(f.lTmpA); c.store64(uint32(s * 8))
			}
			for i, pn := range f.fn.Params {
				f.loadSlot(c, tmpNames[i])
				f.storeSlot(c, pn)
			}
			c.op(wasmx.OpBr); c.u32(uint32(loopDepth))
			return
		}
		for _, a := range st.Args {
			f.emitVal(c, a)
		}
		c.call(uint32(f.e.codeStart + st.FuncIdx))
		f.storeSlot(c, st.Target)

	case OpCallClosure:
		// Args[0] = closure_ptr, Args[1] = arg_val
		f.emitVal(c, st.Args[0])
		f.emitVal(c, st.Args[1])
		f.emitVal(c, st.Args[0])
		c.op(wasmx.OpI32WrapI64); c.load64(8); c.i64c(1); c.op(wasmx.OpI64ShrS); c.op(wasmx.OpI32WrapI64)
		c.op(wasmx.OpCallIndir); c.u32(f.e.tyI64I64I64); c.op(0x00)
		f.storeSlot(c, st.Target)

	case OpIf:
		f.emitVal(c, st.Cond)
		c.i64c(1); c.op(wasmx.OpI64ShrS); c.op(wasmx.OpI32WrapI64)
		c.op(wasmx.OpIf); c.op(byte(wasmx.ValI64))
		f.emitBlock(c, st.Then, loopDepth+1)
		c.op(wasmx.OpElse)
		f.emitBlock(c, st.Else, loopDepth+1)
		c.op(wasmx.OpEnd)
		f.storeSlot(c, st.Target)

	case OpMatch:
		f.emitMatch(c, st, loopDepth)

	case OpPrintInt:
		f.emitVal(c, st.Args[0])
		c.call(f.e.fnPrintInt)
		f.storeSlot(c, st.Target)

	case OpPrintStr:
		f.emitVal(c, st.Args[0])
		c.call(f.e.fnPrintStr)
		f.storeSlot(c, st.Target)

	case OpStrLen:
		f.emitVal(c, st.Args[0])
		c.op(wasmx.OpI32WrapI64); c.load32(4); c.i32c(10); c.op(wasmx.OpI32ShrU)
		c.op(wasmx.OpI64ExtendI32U); c.i64c(1); c.op(wasmx.OpI64Shl); c.i64c(1); c.op(wasmx.OpI64Or)
		f.storeSlot(c, st.Target)
	}
}

func (f *fnCompileCtx) emitMatch(c *bc, st IRStmt, loopDepth int) {
	// Evaluate scrutinee into a temp root slot so it's GC-safe across arm bodies.
	scrutName := "__scrut_" + st.Target
	f.emitVal(c, st.Scrut)
	f.storeSlot(c, scrutName)

	// Nested if-else chain checking each arm's pattern.
	if len(st.Arms) == 0 {
		c.op(wasmx.OpUnreachable)
		return
	}
	var emitArm func(idx int, d int)
	emitArm = func(idx int, d int) {
		if idx == len(st.Arms)-1 {
			// Last arm (guaranteed exhaustive by minimlx, still bind vars if any)
			f.emitPatCheck(c, st.Arms[idx].SubPats[0], scrutName)
			c.op(wasmx.OpDrop) // last arm must match
			f.emitPatBind(c, st.Arms[idx].SubPats[0], scrutName)
			f.emitBlock(c, st.Arms[idx].Body, d)
			return
		}
		f.emitPatCheck(c, st.Arms[idx].SubPats[0], scrutName)
		c.op(wasmx.OpIf); c.op(byte(wasmx.ValI64))
		f.emitPatBind(c, st.Arms[idx].SubPats[0], scrutName)
		f.emitBlock(c, st.Arms[idx].Body, d+1)
		c.op(wasmx.OpElse)
		emitArm(idx+1, d+1)
		c.op(wasmx.OpEnd)
	}
	emitArm(0, loopDepth)
	f.storeSlot(c, st.Target)
}

// emitPatCheck pushes i32 (1 if matches, 0 if not).
func (f *fnCompileCtx) emitPatCheck(c *bc, p IRPat, valSlot string) {
	switch p.Kind {
	case "wild", "var", "unit":
		c.i32c(1)
	case "int":
		f.loadSlot(c, valSlot)
		c.i64c((p.IntVal << 1) | 1)
		c.op(wasmx.OpI64Eq)
	case "bool":
		f.loadSlot(c, valSlot)
		if p.BoolVal {
			c.i64c(3)
		} else {
			c.i64c(1)
		}
		c.op(wasmx.OpI64Eq)
	case "str":
		f.loadSlot(c, valSlot)
		c.i64c(int64(f.e.strOffsets[p.IntVal]))
		c.call(f.e.fnValEq)
		c.i64c(3); c.op(wasmx.OpI64Eq)
	case "ctor":
		f.loadSlot(c, valSlot)
		c.op(wasmx.OpI32WrapI64); c.load64(8)
		c.i64c((int64(p.CtorTag) << 1) | 1)
		c.op(wasmx.OpI64Eq)
		if len(p.Sub) > 0 && p.Sub[0].Kind != "wild" && p.Sub[0].Kind != "var" {
			c.op(wasmx.OpIf); c.op(byte(wasmx.ValI32))
			subSlot := "__psub_" + valSlot
			f.loadSlot(c, valSlot); c.op(wasmx.OpI32WrapI64); c.load64(16)
			f.storeSlot(c, subSlot)
			f.emitPatCheck(c, p.Sub[0], subSlot)
			c.op(wasmx.OpElse); c.i32c(0); c.op(wasmx.OpEnd)
		}
	case "tuple":
		c.i32c(1)
		for i, sp := range p.Sub {
			if sp.Kind == "wild" || sp.Kind == "var" {
				continue
			}
			subSlot := "__ptup_" + valSlot
			f.loadSlot(c, valSlot); c.op(wasmx.OpI32WrapI64); c.load64(uint32(8 + i*8))
			f.storeSlot(c, subSlot)
			f.emitPatCheck(c, sp, subSlot)
			c.op(wasmx.OpI32And)
		}
	case "record":
		c.i32c(1)
		for _, sp := range p.Sub {
			if sp.Kind == "wild" || sp.Kind == "var" {
				continue
			}
			subSlot := "__prec_" + valSlot
			f.loadSlot(c, valSlot); c.op(wasmx.OpI32WrapI64); c.load64(uint32(8 + sp.FieldIx*8))
			f.storeSlot(c, subSlot)
			f.emitPatCheck(c, sp, subSlot)
			c.op(wasmx.OpI32And)
		}
	default:
		c.i32c(1)
	}
}

func (f *fnCompileCtx) emitPatBind(c *bc, p IRPat, valSlot string) {
	switch p.Kind {
	case "var":
		if p.Name != "" && p.Name != "_" {
			f.loadSlot(c, valSlot)
			f.storeSlot(c, p.Name)
		}
	case "ctor":
		if len(p.Sub) > 0 {
			subSlot := "__bsub_" + valSlot
			f.loadSlot(c, valSlot); c.op(wasmx.OpI32WrapI64); c.load64(16)
			f.storeSlot(c, subSlot)
			f.emitPatBind(c, p.Sub[0], subSlot)
		}
	case "tuple":
		for i, sp := range p.Sub {
			subSlot := "__btup_" + valSlot
			f.loadSlot(c, valSlot); c.op(wasmx.OpI32WrapI64); c.load64(uint32(8 + i*8))
			f.storeSlot(c, subSlot)
			f.emitPatBind(c, sp, subSlot)
		}
	case "record":
		for _, sp := range p.Sub {
			subSlot := "__brec_" + valSlot
			f.loadSlot(c, valSlot); c.op(wasmx.OpI32WrapI64); c.load64(uint32(8 + sp.FieldIx*8))
			f.storeSlot(c, subSlot)
			f.emitPatBind(c, sp, subSlot)
		}
	}
}
