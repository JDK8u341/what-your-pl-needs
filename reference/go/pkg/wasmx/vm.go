package wasmx

import (
	"errors"
	"io"
	"math"
	"math/bits"
	"os"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
)

const (
	PageSize           = 65536
	DefaultMaxDepth    = 1024
	DefaultMaxMemPages = 4096 // 256 MiB safety cap if module omits max_pages
)

// TrapError represents a Wasm runtime trap or WASI proc_exit termination.
type TrapError struct {
	Message    string
	IsExit     bool
	ExitCode   int
	FuelUsed   int64
}

func (e *TrapError) Error() string {
	return e.Message
}

// Config configures instantiation and execution of a Wasm module.
type Config struct {
	FuelLimit   int64 // <= 0 means unlimited unless EnableFuel is true
	EnableFuel  bool
	MaxDepth    int
	MaxMemPages uint32
	Stdout      io.Writer
	Stderr      io.Writer
	EnableWASI  bool
	Args        []string
}

type rtFunc struct {
	isHost   bool
	typeIdx  uint32
	ft       FuncType
	modName  string
	name     string
	locals   []ValType
	instrs   []Instr
}

type rtExport struct {
	kind  ExportKind
	index uint32
}

type rtCtrl struct {
	opcode      byte
	startArity  int
	endArity    int
	stackHeight int
	startPC     int
	elsePC      int
	endPC       int
}

type rtFrame struct {
	funcIdx     uint32
	instrs      []Instr
	pc          int
	localsBase  int
	stackBase   int
	ctrlBase    int
	returnArity int
}

// Instance represents an instantiated Wasm 1.0 module with explicit heap stacks.
type Instance struct {
	mod         *Module
	cfg         Config
	funcs       []rtFunc
	table       []int64 // -1 = uninitialized, else global func index
	tableHasMax bool
	tableMax    uint32
	mem         []byte
	hasMem      bool
	memHasMax   bool
	memMax      uint32
	globals     []Value
	globalMut   []bool
	exports     *mapx.Map[string, rtExport]

	// Explicit heap-allocated runtime stacks (zero host stack recursion).
	opdStack  []uint64
	locStack  []uint64
	ctrlStack []rtCtrl
	frames    []rtFrame

	fuelRemaining int64
	fuelUsed      int64
	hasFuel       bool
	maxDepth      int
	procExited    bool
	procExitCode  int
	stdout        io.Writer
	stderr        io.Writer
}

// Instantiate validates (unless skipped, here always validated), allocates linear memory,
// evaluates globals, populates active element/data segments, and executes start if present.
func Instantiate(mod *Module, cfg Config) (*Instance, error) {
	if err := ValidateModule(mod); err != nil {
		return nil, err
	}
	if cfg.MaxDepth <= 0 {
		cfg.MaxDepth = DefaultMaxDepth
	}
	if cfg.MaxMemPages == 0 {
		cfg.MaxMemPages = DefaultMaxMemPages
	}
	if cfg.Stdout == nil {
		cfg.Stdout = io.Discard
	}
	if cfg.Stderr == nil {
		cfg.Stderr = os.Stderr
	}

	inst := &Instance{
		mod:           mod,
		cfg:           cfg,
		exports:       mapx.NewStringMap[rtExport](),
		maxDepth:      cfg.MaxDepth,
		hasFuel:       cfg.EnableFuel || cfg.FuelLimit > 0,
		fuelRemaining: cfg.FuelLimit,
		stdout:        cfg.Stdout,
		stderr:        cfg.Stderr,
	}

	for _, imp := range mod.Imports {
		switch imp.Kind {
		case KindFunc:
			if !cfg.EnableWASI || imp.Module != "wasi_snapshot_preview1" {
				return nil, errors.New("unlinkable: unknown import " + imp.Module + "." + imp.Name)
			}
			switch imp.Name {
			case "fd_write", "proc_exit", "args_sizes_get", "args_get", "environ_sizes_get", "environ_get", "fd_close", "fd_seek":
			default:
				return nil, errors.New("unlinkable: unsupported WASI import " + imp.Name)
			}
			ft := mod.Types[imp.TypeIdx]
			inst.funcs = append(inst.funcs, rtFunc{
				isHost:  true,
				typeIdx: imp.TypeIdx,
				ft:      ft,
				modName: imp.Module,
				name:    imp.Name,
			})
		default:
			return nil, errors.New("unlinkable: non-function imports not supported")
		}
	}

	for i, tidx := range mod.FuncTypes {
		ft := mod.Types[tidx]
		body := mod.Codes[i]
		locals := make([]ValType, 0, len(ft.Params)+len(body.Locals))
		locals = append(locals, ft.Params...)
		for _, ld := range body.Locals {
			for k := uint32(0); k < ld.Count; k++ {
				locals = append(locals, ld.Type)
			}
		}
		inst.funcs = append(inst.funcs, rtFunc{
			isHost:  false,
			typeIdx: tidx,
			ft:      ft,
			locals:  locals,
			instrs:  body.Instrs,
		})
	}

	for _, t := range mod.Tables {
		inst.table = make([]int64, t.Limits.Min)
		for i := range inst.table {
			inst.table[i] = -1
		}
		inst.tableHasMax = t.Limits.HasMax
		inst.tableMax = t.Limits.Max
	}

	for _, m := range mod.Memories {
		inst.hasMem = true
		inst.memHasMax = m.Limits.HasMax
		inst.memMax = m.Limits.Max
		if m.Limits.Min > cfg.MaxMemPages {
			return nil, errors.New("uninstantiable: initial memory exceeds host limit")
		}
		inst.mem = make([]byte, int(m.Limits.Min)*PageSize)
	}

	for _, g := range mod.Globals {
		v, err := inst.evalConst(g.Init)
		if err != nil {
			return nil, err
		}
		inst.globals = append(inst.globals, v)
		inst.globalMut = append(inst.globalMut, g.Type.Mutable)
	}

	for _, ex := range mod.Exports {
		inst.exports.Put(ex.Name, rtExport{kind: ex.Kind, index: ex.Index})
	}

	for _, el := range mod.Elems {
		offVal, err := inst.evalConst(el.Offset)
		if err != nil {
			return nil, err
		}
		off := uint64(offVal.AsU32())
		if off+uint64(len(el.FuncIdxs)) > uint64(len(inst.table)) {
			return nil, &TrapError{Message: "elements segment does not fit"}
		}
		for i, fid := range el.FuncIdxs {
			inst.table[int(off)+i] = int64(fid)
		}
	}

	for _, d := range mod.Data {
		offVal, err := inst.evalConst(d.Offset)
		if err != nil {
			return nil, err
		}
		off := uint64(offVal.AsU32())
		if off+uint64(len(d.Data)) > uint64(len(inst.mem)) {
			return nil, &TrapError{Message: "data segment does not fit"}
		}
		copy(inst.mem[int(off):], d.Data)
	}

	if mod.HasStart {
		if _, err := inst.callIndex(mod.StartFunc, nil); err != nil {
			return nil, err
		}
	}
	return inst, nil
}

func (inst *Instance) evalConst(expr []Instr) (Value, error) {
	if len(expr) == 0 {
		return Value{}, errors.New("empty const expr")
	}
	ins := expr[0]
	switch ins.Opcode {
	case OpI32Const:
		return I32Val(ins.I32), nil
	case OpI64Const:
		return I64Val(ins.I64), nil
	case OpF32Const:
		return Value{Type: ValF32, Bits: uint64(ins.F32)}, nil
	case OpF64Const:
		return Value{Type: ValF64, Bits: ins.F64}, nil
	case OpGlobalGet:
		if int(ins.U32A) >= len(inst.globals) {
			return Value{}, errors.New("unknown global in const expr")
		}
		return inst.globals[ins.U32A], nil
	default:
		return Value{}, errors.New("invalid const expr")
	}
}

// MemoryBytes returns a slice view of linear memory.
func (inst *Instance) MemoryBytes() []byte {
	return inst.mem
}

// FuelUsed returns total instructions executed.
func (inst *Instance) FuelUsed() int64 {
	return inst.fuelUsed
}

// ExportFuncType returns the FuncType of an exported function.
func (inst *Instance) ExportFuncType(name string) (FuncType, bool) {
	ex, ok := inst.exports.Get(name)
	if !ok || ex.kind != KindFunc || int(ex.index) >= len(inst.funcs) {
		return FuncType{}, false
	}
	return inst.funcs[ex.index].ft, true
}

// Call invokes an exported function by name with typed arguments.
func (inst *Instance) Call(name string, args []Value) ([]Value, error) {
	ex, ok := inst.exports.Get(name)
	if !ok {
		return nil, errors.New("unknown export: " + name)
	}
	if ex.kind != KindFunc {
		return nil, errors.New("export is not a function: " + name)
	}
	return inst.callIndex(ex.index, args)
}

// RunWASI runs `_start` under WASI Preview 1 and returns exit code (or trap error).
func (inst *Instance) RunWASI() (int, error) {
	ex, ok := inst.exports.Get("_start")
	if !ok || ex.kind != KindFunc {
		return 1, errors.New("missing _start export for WASI")
	}
	_, err := inst.callIndex(ex.index, nil)
	if err != nil {
		var te *TrapError
		if errors.As(err, &te) && te.IsExit {
			return te.ExitCode, nil
		}
		return 1, err
	}
	if inst.procExited {
		return inst.procExitCode, nil
	}
	return 0, nil
}

func (inst *Instance) callIndex(funcIdx uint32, args []Value) ([]Value, error) {
	if int(funcIdx) >= len(inst.funcs) {
		return nil, errors.New("unknown function index")
	}
	fn := &inst.funcs[funcIdx]
	if len(args) != len(fn.ft.Params) {
		return nil, errors.New("argument count mismatch")
	}
	for i, p := range fn.ft.Params {
		if args[i].Type != p {
			return nil, errors.New("argument type mismatch")
		}
	}

	inst.opdStack = inst.opdStack[:0]
	inst.locStack = inst.locStack[:0]
	inst.ctrlStack = inst.ctrlStack[:0]
	inst.frames = inst.frames[:0]
	inst.procExited = false
	inst.procExitCode = 0

	for _, a := range args {
		inst.opdStack = append(inst.opdStack, a.Bits)
	}
	if err := inst.pushFrame(funcIdx); err != nil {
		return nil, err
	}
	if err := inst.execLoop(); err != nil {
		return nil, err
	}

	results := make([]Value, len(fn.ft.Results))
	base := len(inst.opdStack) - len(results)
	if base < 0 {
		return nil, errors.New("internal stack underflow on return")
	}
	for i, rt := range fn.ft.Results {
		results[i] = Value{Type: rt, Bits: inst.opdStack[base+i]}
	}
	return results, nil
}

func (inst *Instance) pushFrame(funcIdx uint32) error {
	if len(inst.frames) >= inst.maxDepth {
		return &TrapError{Message: "call stack exhausted", FuelUsed: inst.fuelUsed}
	}
	fn := &inst.funcs[funcIdx]
	if fn.isHost {
		return inst.callHostFunc(fn)
	}

	nParams := len(fn.ft.Params)
	nLocals := len(fn.locals)
	opdBase := len(inst.opdStack) - nParams
	locBase := len(inst.locStack)
	ctrlBase := len(inst.ctrlStack)

	// Grow locStack cleanly and copy params from operand stack.
	for i := 0; i < nLocals; i++ {
		if i < nParams {
			inst.locStack = append(inst.locStack, inst.opdStack[opdBase+i])
		} else {
			inst.locStack = append(inst.locStack, 0)
		}
	}
	inst.opdStack = inst.opdStack[:opdBase]

	inst.ctrlStack = append(inst.ctrlStack, rtCtrl{
		opcode:      0x00,
		startArity:  0,
		endArity:    len(fn.ft.Results),
		stackHeight: opdBase,
		startPC:     -1,
		elsePC:      -1,
		endPC:       len(fn.instrs) - 1,
	})
	inst.frames = append(inst.frames, rtFrame{
		funcIdx:     funcIdx,
		instrs:      fn.instrs,
		pc:          0,
		localsBase:  locBase,
		stackBase:   opdBase,
		ctrlBase:    ctrlBase,
		returnArity: len(fn.ft.Results),
	})
	return nil
}

func (inst *Instance) popFrame() {
	fr := inst.frames[len(inst.frames)-1]
	arity := fr.returnArity
	retStart := len(inst.opdStack) - arity
	for i := 0; i < arity; i++ {
		inst.opdStack[fr.stackBase+i] = inst.opdStack[retStart+i]
	}
	inst.opdStack = inst.opdStack[:fr.stackBase+arity]
	inst.locStack = inst.locStack[:fr.localsBase]
	inst.ctrlStack = inst.ctrlStack[:fr.ctrlBase]
	inst.frames = inst.frames[:len(inst.frames)-1]
}

func (inst *Instance) callHostFunc(fn *rtFunc) error {
	nParams := len(fn.ft.Params)
	base := len(inst.opdStack) - nParams
	args := inst.opdStack[base:]

	switch fn.name {
	case "proc_exit":
		code := int(int32(uint32(args[0])))
		inst.opdStack = inst.opdStack[:base]
		inst.procExited = true
		inst.procExitCode = code
		return &TrapError{Message: "wasi proc_exit", IsExit: true, ExitCode: code, FuelUsed: inst.fuelUsed}

	case "fd_write":
		fd := uint32(args[0])
		iovsPtr := uint32(args[1])
		iovsLen := uint32(args[2])
		nwrittenPtr := uint32(args[3])
		inst.opdStack = inst.opdStack[:base]

		if !inst.hasMem {
			return &TrapError{Message: "out of bounds memory access", FuelUsed: inst.fuelUsed}
		}
		var out io.Writer
		switch fd {
		case 1:
			out = inst.stdout
		case 2:
			out = inst.stderr
		default:
			if err := inst.storeU32(nwrittenPtr, 0, 0); err != nil {
				return err
			}
			inst.opdStack = append(inst.opdStack, 8) // EBADF
			return nil
		}

		total := uint32(0)
		for i := uint32(0); i < iovsLen; i++ {
			ptrOff := uint64(iovsPtr) + uint64(i)*8
			bufPtr, err := inst.loadU32Addr(ptrOff)
			if err != nil {
				return err
			}
			bufLen, err := inst.loadU32Addr(ptrOff + 4)
			if err != nil {
				return err
			}
			if uint64(bufPtr)+uint64(bufLen) > uint64(len(inst.mem)) {
				return &TrapError{Message: "out of bounds memory access", FuelUsed: inst.fuelUsed}
			}
			if bufLen > 0 {
				_, _ = out.Write(inst.mem[bufPtr : bufPtr+bufLen])
				total += bufLen
			}
		}
		if err := inst.storeU32(nwrittenPtr, 0, total); err != nil {
			return err
		}
		inst.opdStack = append(inst.opdStack, 0) // ESUCESS
		return nil

	case "args_sizes_get", "environ_sizes_get":
		p0 := uint32(args[0])
		p1 := uint32(args[1])
		inst.opdStack = inst.opdStack[:base]
		if err := inst.storeU32(p0, 0, 0); err != nil {
			return err
		}
		if err := inst.storeU32(p1, 0, 0); err != nil {
			return err
		}
		inst.opdStack = append(inst.opdStack, 0)
		return nil

	case "args_get", "environ_get", "fd_close":
		inst.opdStack = inst.opdStack[:base]
		inst.opdStack = append(inst.opdStack, 0)
		return nil

	case "fd_seek":
		inst.opdStack = inst.opdStack[:base]
		inst.opdStack = append(inst.opdStack, 29) // ESPIPE
		return nil
	}
	return &TrapError{Message: "unsupported host function", FuelUsed: inst.fuelUsed}
}

func (inst *Instance) blockArity(bt BlockType) (int, int) {
	if bt.HasTypeIdx {
		ft := inst.mod.Types[bt.TypeIdx]
		return len(ft.Params), len(ft.Results)
	}
	if bt.HasValType {
		return 0, 1
	}
	return 0, 0
}

func (inst *Instance) doBranch(fr *rtFrame, depth int) bool {
	targetIdx := len(inst.ctrlStack) - 1 - depth
	target := inst.ctrlStack[targetIdx]
	arity := target.endArity
	if target.opcode == OpLoop {
		arity = target.startArity
	}
	topStart := len(inst.opdStack) - arity
	for i := 0; i < arity; i++ {
		inst.opdStack[target.stackHeight+i] = inst.opdStack[topStart+i]
	}
	inst.opdStack = inst.opdStack[:target.stackHeight+arity]

	if target.opcode == 0x00 {
		// Branch to function top-level frame == return.
		inst.popFrame()
		return true
	}
	if target.opcode == OpLoop {
		inst.ctrlStack = inst.ctrlStack[:targetIdx+1]
		fr.pc = target.startPC + 1
		return false
	}
	inst.ctrlStack = inst.ctrlStack[:targetIdx]
	fr.pc = target.endPC + 1
	return false
}

func (inst *Instance) memSlice(base uint32, offset uint32, width uint64) ([]byte, error) {
	addr := uint64(base) + uint64(offset)
	if addr+width > uint64(len(inst.mem)) {
		return nil, &TrapError{Message: "out of bounds memory access", FuelUsed: inst.fuelUsed}
	}
	return inst.mem[addr : addr+width], nil
}

func (inst *Instance) loadU32Addr(addr uint64) (uint32, error) {
	if addr+4 > uint64(len(inst.mem)) {
		return 0, &TrapError{Message: "out of bounds memory access", FuelUsed: inst.fuelUsed}
	}
	b := inst.mem[addr : addr+4]
	return uint32(b[0]) | (uint32(b[1]) << 8) | (uint32(b[2]) << 16) | (uint32(b[3]) << 24), nil
}

func (inst *Instance) storeU32(base, offset, v uint32) error {
	s, err := inst.memSlice(base, offset, 4)
	if err != nil {
		return err
	}
	s[0], s[1], s[2], s[3] = byte(v), byte(v>>8), byte(v>>16), byte(v>>24)
	return nil
}

func (inst *Instance) execLoop() error {
	for len(inst.frames) > 0 {
		if inst.hasFuel {
			if inst.fuelRemaining <= 0 {
				return &TrapError{Message: "fuel exhausted", FuelUsed: inst.fuelUsed}
			}
			inst.fuelRemaining--
		}
		inst.fuelUsed++

		fr := &inst.frames[len(inst.frames)-1]
		ins := fr.instrs[fr.pc]

		switch ins.Opcode {
		case OpUnreachable:
			return &TrapError{Message: "unreachable executed", FuelUsed: inst.fuelUsed}
		case OpNop:
			fr.pc++

		case OpBlock, OpLoop:
			sa, ea := inst.blockArity(ins.Block)
			inst.ctrlStack = append(inst.ctrlStack, rtCtrl{
				opcode:      ins.Opcode,
				startArity:  sa,
				endArity:    ea,
				stackHeight: len(inst.opdStack) - sa,
				startPC:     fr.pc,
				elsePC:      ins.ElsePC,
				endPC:       ins.MatchPC,
			})
			fr.pc++

		case OpIf:
			cond := uint32(inst.opdStack[len(inst.opdStack)-1])
			inst.opdStack = inst.opdStack[:len(inst.opdStack)-1]
			sa, ea := inst.blockArity(ins.Block)
			if cond != 0 {
				inst.ctrlStack = append(inst.ctrlStack, rtCtrl{
					opcode:      OpIf,
					startArity:  sa,
					endArity:    ea,
					stackHeight: len(inst.opdStack) - sa,
					startPC:     fr.pc,
					elsePC:      ins.ElsePC,
					endPC:       ins.MatchPC,
				})
				fr.pc++
			} else if ins.ElsePC >= 0 {
				inst.ctrlStack = append(inst.ctrlStack, rtCtrl{
					opcode:      OpElse,
					startArity:  sa,
					endArity:    ea,
					stackHeight: len(inst.opdStack) - sa,
					startPC:     ins.ElsePC,
					elsePC:      -1,
					endPC:       ins.MatchPC,
				})
				fr.pc = ins.ElsePC + 1
			} else {
				fr.pc = ins.MatchPC + 1
			}

		case OpElse:
			// Exiting the `then` arm of an `if` -> pop ctrl and jump past `end`.
			inst.ctrlStack = inst.ctrlStack[:len(inst.ctrlStack)-1]
			fr.pc = ins.MatchPC + 1

		case OpEnd:
			top := inst.ctrlStack[len(inst.ctrlStack)-1]
			inst.ctrlStack = inst.ctrlStack[:len(inst.ctrlStack)-1]
			if top.opcode == 0x00 {
				inst.popFrame()
			} else {
				fr.pc++
			}

		case OpBr:
			inst.doBranch(fr, int(ins.U32A))

		case OpBrIf:
			cond := uint32(inst.opdStack[len(inst.opdStack)-1])
			inst.opdStack = inst.opdStack[:len(inst.opdStack)-1]
			if cond != 0 {
				inst.doBranch(fr, int(ins.U32A))
			} else {
				fr.pc++
			}

		case OpBrTable:
			idx := uint32(inst.opdStack[len(inst.opdStack)-1])
			inst.opdStack = inst.opdStack[:len(inst.opdStack)-1]
			var depth uint32
			if int(idx) < len(ins.Targets)-1 {
				depth = ins.Targets[idx]
			} else {
				depth = ins.Targets[len(ins.Targets)-1]
			}
			inst.doBranch(fr, int(depth))

		case OpReturn:
			inst.popFrame()

		case OpCall:
			fr.pc++
			if err := inst.pushFrame(ins.U32A); err != nil {
				return err
			}

		case OpCallIndir:
			elemIdx := uint32(inst.opdStack[len(inst.opdStack)-1])
			inst.opdStack = inst.opdStack[:len(inst.opdStack)-1]
			if int(elemIdx) >= len(inst.table) {
				return &TrapError{Message: "undefined element", FuelUsed: inst.fuelUsed}
			}
			fidx := inst.table[elemIdx]
			if fidx < 0 {
				return &TrapError{Message: "uninitialized element", FuelUsed: inst.fuelUsed}
			}
			wantFT := inst.mod.Types[ins.U32A]
			gotFT := inst.funcs[fidx].ft
			if !wantFT.Equal(gotFT) {
				return &TrapError{Message: "indirect call type mismatch", FuelUsed: inst.fuelUsed}
			}
			fr.pc++
			if err := inst.pushFrame(uint32(fidx)); err != nil {
				return err
			}

		case OpDrop:
			inst.opdStack = inst.opdStack[:len(inst.opdStack)-1]
			fr.pc++

		case OpSelect:
			c := uint32(inst.opdStack[len(inst.opdStack)-1])
			v2 := inst.opdStack[len(inst.opdStack)-2]
			v1 := inst.opdStack[len(inst.opdStack)-3]
			inst.opdStack = inst.opdStack[:len(inst.opdStack)-3]
			if c != 0 {
				inst.opdStack = append(inst.opdStack, v1)
			} else {
				inst.opdStack = append(inst.opdStack, v2)
			}
			fr.pc++

		case OpLocalGet:
			inst.opdStack = append(inst.opdStack, inst.locStack[fr.localsBase+int(ins.U32A)])
			fr.pc++
		case OpLocalSet:
			inst.locStack[fr.localsBase+int(ins.U32A)] = inst.opdStack[len(inst.opdStack)-1]
			inst.opdStack = inst.opdStack[:len(inst.opdStack)-1]
			fr.pc++
		case OpLocalTee:
			inst.locStack[fr.localsBase+int(ins.U32A)] = inst.opdStack[len(inst.opdStack)-1]
			fr.pc++
		case OpGlobalGet:
			inst.opdStack = append(inst.opdStack, inst.globals[ins.U32A].Bits)
			fr.pc++
		case OpGlobalSet:
			inst.globals[ins.U32A].Bits = inst.opdStack[len(inst.opdStack)-1]
			inst.opdStack = inst.opdStack[:len(inst.opdStack)-1]
			fr.pc++

		case OpMemorySize:
			inst.opdStack = append(inst.opdStack, uint64(len(inst.mem)/PageSize))
			fr.pc++

		case OpMemoryGrow:
			delta := uint32(inst.opdStack[len(inst.opdStack)-1])
			curPages := uint32(len(inst.mem) / PageSize)
			newPages64 := uint64(curPages) + uint64(delta)
			maxAllowed := uint64(inst.cfg.MaxMemPages)
			if inst.memHasMax && uint64(inst.memMax) < maxAllowed {
				maxAllowed = uint64(inst.memMax)
			}
			if maxAllowed > 65536 {
				maxAllowed = 65536
			}
			if newPages64 > maxAllowed {
				inst.opdStack[len(inst.opdStack)-1] = uint64(uint32(0xFFFFFFFF))
			} else {
				if delta > 0 {
					grown := make([]byte, int(newPages64)*PageSize)
					copy(grown, inst.mem)
					inst.mem = grown
				}
				inst.opdStack[len(inst.opdStack)-1] = uint64(curPages)
			}
			fr.pc++

		case OpI32Const:
			inst.opdStack = append(inst.opdStack, uint64(uint32(ins.I32)))
			fr.pc++
		case OpI64Const:
			inst.opdStack = append(inst.opdStack, uint64(ins.I64))
			fr.pc++
		case OpF32Const:
			inst.opdStack = append(inst.opdStack, uint64(ins.F32))
			fr.pc++
		case OpF64Const:
			inst.opdStack = append(inst.opdStack, ins.F64)
			fr.pc++

		default:
			if err := inst.execMemOrNumeric(ins); err != nil {
				return err
			}
			fr.pc++
		}
	}
	return nil
}

func (inst *Instance) execMemOrNumeric(ins Instr) error {
	op := ins.Opcode
	switch op {
	// Loads
	case OpI32Load, OpF32Load:
		base := uint32(inst.opdStack[len(inst.opdStack)-1])
		s, err := inst.memSlice(base, ins.U32B, 4)
		if err != nil {
			return err
		}
		v := uint32(s[0]) | (uint32(s[1]) << 8) | (uint32(s[2]) << 16) | (uint32(s[3]) << 24)
		inst.opdStack[len(inst.opdStack)-1] = uint64(v)
	case OpI64Load, OpF64Load:
		base := uint32(inst.opdStack[len(inst.opdStack)-1])
		s, err := inst.memSlice(base, ins.U32B, 8)
		if err != nil {
			return err
		}
		var v uint64
		for i := 0; i < 8; i++ {
			v |= uint64(s[i]) << uint(8*i)
		}
		inst.opdStack[len(inst.opdStack)-1] = v
	case OpI32Load8S:
		base := uint32(inst.opdStack[len(inst.opdStack)-1])
		s, err := inst.memSlice(base, ins.U32B, 1)
		if err != nil {
			return err
		}
		inst.opdStack[len(inst.opdStack)-1] = uint64(uint32(int32(int8(s[0]))))
	case OpI32Load8U:
		base := uint32(inst.opdStack[len(inst.opdStack)-1])
		s, err := inst.memSlice(base, ins.U32B, 1)
		if err != nil {
			return err
		}
		inst.opdStack[len(inst.opdStack)-1] = uint64(s[0])
	case OpI32Load16S:
		base := uint32(inst.opdStack[len(inst.opdStack)-1])
		s, err := inst.memSlice(base, ins.U32B, 2)
		if err != nil {
			return err
		}
		v := uint16(s[0]) | (uint16(s[1]) << 8)
		inst.opdStack[len(inst.opdStack)-1] = uint64(uint32(int32(int16(v))))
	case OpI32Load16U:
		base := uint32(inst.opdStack[len(inst.opdStack)-1])
		s, err := inst.memSlice(base, ins.U32B, 2)
		if err != nil {
			return err
		}
		v := uint16(s[0]) | (uint16(s[1]) << 8)
		inst.opdStack[len(inst.opdStack)-1] = uint64(v)
	case OpI64Load8S:
		base := uint32(inst.opdStack[len(inst.opdStack)-1])
		s, err := inst.memSlice(base, ins.U32B, 1)
		if err != nil {
			return err
		}
		inst.opdStack[len(inst.opdStack)-1] = uint64(int64(int8(s[0])))
	case OpI64Load8U:
		base := uint32(inst.opdStack[len(inst.opdStack)-1])
		s, err := inst.memSlice(base, ins.U32B, 1)
		if err != nil {
			return err
		}
		inst.opdStack[len(inst.opdStack)-1] = uint64(s[0])
	case OpI64Load16S:
		base := uint32(inst.opdStack[len(inst.opdStack)-1])
		s, err := inst.memSlice(base, ins.U32B, 2)
		if err != nil {
			return err
		}
		v := uint16(s[0]) | (uint16(s[1]) << 8)
		inst.opdStack[len(inst.opdStack)-1] = uint64(int64(int16(v)))
	case OpI64Load16U:
		base := uint32(inst.opdStack[len(inst.opdStack)-1])
		s, err := inst.memSlice(base, ins.U32B, 2)
		if err != nil {
			return err
		}
		v := uint16(s[0]) | (uint16(s[1]) << 8)
		inst.opdStack[len(inst.opdStack)-1] = uint64(v)
	case OpI64Load32S:
		base := uint32(inst.opdStack[len(inst.opdStack)-1])
		s, err := inst.memSlice(base, ins.U32B, 4)
		if err != nil {
			return err
		}
		v := uint32(s[0]) | (uint32(s[1]) << 8) | (uint32(s[2]) << 16) | (uint32(s[3]) << 24)
		inst.opdStack[len(inst.opdStack)-1] = uint64(int64(int32(v)))
	case OpI64Load32U:
		base := uint32(inst.opdStack[len(inst.opdStack)-1])
		s, err := inst.memSlice(base, ins.U32B, 4)
		if err != nil {
			return err
		}
		v := uint32(s[0]) | (uint32(s[1]) << 8) | (uint32(s[2]) << 16) | (uint32(s[3]) << 24)
		inst.opdStack[len(inst.opdStack)-1] = uint64(v)

	// Stores
	case OpI32Store, OpF32Store, OpI64Store32:
		val := uint32(inst.opdStack[len(inst.opdStack)-1])
		base := uint32(inst.opdStack[len(inst.opdStack)-2])
		inst.opdStack = inst.opdStack[:len(inst.opdStack)-2]
		return inst.storeU32(base, ins.U32B, val)
	case OpI64Store, OpF64Store:
		val := inst.opdStack[len(inst.opdStack)-1]
		base := uint32(inst.opdStack[len(inst.opdStack)-2])
		inst.opdStack = inst.opdStack[:len(inst.opdStack)-2]
		s, err := inst.memSlice(base, ins.U32B, 8)
		if err != nil {
			return err
		}
		for i := 0; i < 8; i++ {
			s[i] = byte(val >> uint(8*i))
		}
	case OpI32Store8, OpI64Store8:
		val := byte(inst.opdStack[len(inst.opdStack)-1])
		base := uint32(inst.opdStack[len(inst.opdStack)-2])
		inst.opdStack = inst.opdStack[:len(inst.opdStack)-2]
		s, err := inst.memSlice(base, ins.U32B, 1)
		if err != nil {
			return err
		}
		s[0] = val
	case OpI32Store16, OpI64Store16:
		val := uint16(inst.opdStack[len(inst.opdStack)-1])
		base := uint32(inst.opdStack[len(inst.opdStack)-2])
		inst.opdStack = inst.opdStack[:len(inst.opdStack)-2]
		s, err := inst.memSlice(base, ins.U32B, 2)
		if err != nil {
			return err
		}
		s[0], s[1] = byte(val), byte(val>>8)

	// i32 comparisons
	case OpI32Eqz:
		a := uint32(inst.opdStack[len(inst.opdStack)-1])
		inst.opdStack[len(inst.opdStack)-1] = boolU64(a == 0)
	case OpI32Eq, OpI32Ne, OpI32LtS, OpI32LtU, OpI32GtS, OpI32GtU, OpI32LeS, OpI32LeU, OpI32GeS, OpI32GeU:
		b := uint32(inst.opdStack[len(inst.opdStack)-1])
		a := uint32(inst.opdStack[len(inst.opdStack)-2])
		inst.opdStack = inst.opdStack[:len(inst.opdStack)-1]
		var res bool
		switch op {
		case OpI32Eq:
			res = a == b
		case OpI32Ne:
			res = a != b
		case OpI32LtS:
			res = int32(a) < int32(b)
		case OpI32LtU:
			res = a < b
		case OpI32GtS:
			res = int32(a) > int32(b)
		case OpI32GtU:
			res = a > b
		case OpI32LeS:
			res = int32(a) <= int32(b)
		case OpI32LeU:
			res = a <= b
		case OpI32GeS:
			res = int32(a) >= int32(b)
		case OpI32GeU:
			res = a >= b
		}
		inst.opdStack[len(inst.opdStack)-1] = boolU64(res)

	// i64 comparisons
	case OpI64Eqz:
		a := inst.opdStack[len(inst.opdStack)-1]
		inst.opdStack[len(inst.opdStack)-1] = boolU64(a == 0)
	case OpI64Eq, OpI64Ne, OpI64LtS, OpI64LtU, OpI64GtS, OpI64GtU, OpI64LeS, OpI64LeU, OpI64GeS, OpI64GeU:
		b := inst.opdStack[len(inst.opdStack)-1]
		a := inst.opdStack[len(inst.opdStack)-2]
		inst.opdStack = inst.opdStack[:len(inst.opdStack)-1]
		var res bool
		switch op {
		case OpI64Eq:
			res = a == b
		case OpI64Ne:
			res = a != b
		case OpI64LtS:
			res = int64(a) < int64(b)
		case OpI64LtU:
			res = a < b
		case OpI64GtS:
			res = int64(a) > int64(b)
		case OpI64GtU:
			res = a > b
		case OpI64LeS:
			res = int64(a) <= int64(b)
		case OpI64LeU:
			res = a <= b
		case OpI64GeS:
			res = int64(a) >= int64(b)
		case OpI64GeU:
			res = a >= b
		}
		inst.opdStack[len(inst.opdStack)-1] = boolU64(res)

	// f32 comparisons
	case OpF32Eq, OpF32Ne, OpF32Lt, OpF32Gt, OpF32Le, OpF32Ge:
		b := f32FromBits(uint32(inst.opdStack[len(inst.opdStack)-1]))
		a := f32FromBits(uint32(inst.opdStack[len(inst.opdStack)-2]))
		inst.opdStack = inst.opdStack[:len(inst.opdStack)-1]
		var res bool
		switch op {
		case OpF32Eq:
			res = a == b
		case OpF32Ne:
			res = a != b
		case OpF32Lt:
			res = a < b
		case OpF32Gt:
			res = a > b
		case OpF32Le:
			res = a <= b
		case OpF32Ge:
			res = a >= b
		}
		inst.opdStack[len(inst.opdStack)-1] = boolU64(res)

	// f64 comparisons
	case OpF64Eq, OpF64Ne, OpF64Lt, OpF64Gt, OpF64Le, OpF64Ge:
		b := f64FromBits(inst.opdStack[len(inst.opdStack)-1])
		a := f64FromBits(inst.opdStack[len(inst.opdStack)-2])
		inst.opdStack = inst.opdStack[:len(inst.opdStack)-1]
		var res bool
		switch op {
		case OpF64Eq:
			res = a == b
		case OpF64Ne:
			res = a != b
		case OpF64Lt:
			res = a < b
		case OpF64Gt:
			res = a > b
		case OpF64Le:
			res = a <= b
		case OpF64Ge:
			res = a >= b
		}
		inst.opdStack[len(inst.opdStack)-1] = boolU64(res)

	// i32 arithmetic
	case OpI32Clz:
		a := uint32(inst.opdStack[len(inst.opdStack)-1])
		inst.opdStack[len(inst.opdStack)-1] = uint64(bits.LeadingZeros32(a))
	case OpI32Ctz:
		a := uint32(inst.opdStack[len(inst.opdStack)-1])
		inst.opdStack[len(inst.opdStack)-1] = uint64(bits.TrailingZeros32(a))
	case OpI32Popcnt:
		a := uint32(inst.opdStack[len(inst.opdStack)-1])
		inst.opdStack[len(inst.opdStack)-1] = uint64(bits.OnesCount32(a))
	case OpI32Add, OpI32Sub, OpI32Mul, OpI32DivS, OpI32DivU, OpI32RemS, OpI32RemU,
		OpI32And, OpI32Or, OpI32Xor, OpI32Shl, OpI32ShrS, OpI32ShrU, OpI32Rotl, OpI32Rotr:
		b := uint32(inst.opdStack[len(inst.opdStack)-1])
		a := uint32(inst.opdStack[len(inst.opdStack)-2])
		inst.opdStack = inst.opdStack[:len(inst.opdStack)-1]
		var res uint32
		switch op {
		case OpI32Add:
			res = a + b
		case OpI32Sub:
			res = a - b
		case OpI32Mul:
			res = a * b
		case OpI32DivS:
			if b == 0 {
				return &TrapError{Message: "integer divide by zero", FuelUsed: inst.fuelUsed}
			}
			sa, sb := int32(a), int32(b)
			if sa == math.MinInt32 && sb == -1 {
				return &TrapError{Message: "integer overflow", FuelUsed: inst.fuelUsed}
			}
			res = uint32(sa / sb)
		case OpI32DivU:
			if b == 0 {
				return &TrapError{Message: "integer divide by zero", FuelUsed: inst.fuelUsed}
			}
			res = a / b
		case OpI32RemS:
			if b == 0 {
				return &TrapError{Message: "integer divide by zero", FuelUsed: inst.fuelUsed}
			}
			sa, sb := int32(a), int32(b)
			if sa == math.MinInt32 && sb == -1 {
				res = 0
			} else {
				res = uint32(sa % sb)
			}
		case OpI32RemU:
			if b == 0 {
				return &TrapError{Message: "integer divide by zero", FuelUsed: inst.fuelUsed}
			}
			res = a % b
		case OpI32And:
			res = a & b
		case OpI32Or:
			res = a | b
		case OpI32Xor:
			res = a ^ b
		case OpI32Shl:
			res = a << (b & 31)
		case OpI32ShrS:
			res = uint32(int32(a) >> (b & 31))
		case OpI32ShrU:
			res = a >> (b & 31)
		case OpI32Rotl:
			res = bits.RotateLeft32(a, int(b&31))
		case OpI32Rotr:
			res = bits.RotateLeft32(a, -int(b&31))
		}
		inst.opdStack[len(inst.opdStack)-1] = uint64(res)

	// i64 arithmetic
	case OpI64Clz:
		a := inst.opdStack[len(inst.opdStack)-1]
		inst.opdStack[len(inst.opdStack)-1] = uint64(bits.LeadingZeros64(a))
	case OpI64Ctz:
		a := inst.opdStack[len(inst.opdStack)-1]
		inst.opdStack[len(inst.opdStack)-1] = uint64(bits.TrailingZeros64(a))
	case OpI64Popcnt:
		a := inst.opdStack[len(inst.opdStack)-1]
		inst.opdStack[len(inst.opdStack)-1] = uint64(bits.OnesCount64(a))
	case OpI64Add, OpI64Sub, OpI64Mul, OpI64DivS, OpI64DivU, OpI64RemS, OpI64RemU,
		OpI64And, OpI64Or, OpI64Xor, OpI64Shl, OpI64ShrS, OpI64ShrU, OpI64Rotl, OpI64Rotr:
		b := inst.opdStack[len(inst.opdStack)-1]
		a := inst.opdStack[len(inst.opdStack)-2]
		inst.opdStack = inst.opdStack[:len(inst.opdStack)-1]
		var res uint64
		switch op {
		case OpI64Add:
			res = a + b
		case OpI64Sub:
			res = a - b
		case OpI64Mul:
			res = a * b
		case OpI64DivS:
			if b == 0 {
				return &TrapError{Message: "integer divide by zero", FuelUsed: inst.fuelUsed}
			}
			sa, sb := int64(a), int64(b)
			if sa == math.MinInt64 && sb == -1 {
				return &TrapError{Message: "integer overflow", FuelUsed: inst.fuelUsed}
			}
			res = uint64(sa / sb)
		case OpI64DivU:
			if b == 0 {
				return &TrapError{Message: "integer divide by zero", FuelUsed: inst.fuelUsed}
			}
			res = a / b
		case OpI64RemS:
			if b == 0 {
				return &TrapError{Message: "integer divide by zero", FuelUsed: inst.fuelUsed}
			}
			sa, sb := int64(a), int64(b)
			if sa == math.MinInt64 && sb == -1 {
				res = 0
			} else {
				res = uint64(sa % sb)
			}
		case OpI64RemU:
			if b == 0 {
				return &TrapError{Message: "integer divide by zero", FuelUsed: inst.fuelUsed}
			}
			res = a % b
		case OpI64And:
			res = a & b
		case OpI64Or:
			res = a | b
		case OpI64Xor:
			res = a ^ b
		case OpI64Shl:
			res = a << (b & 63)
		case OpI64ShrS:
			res = uint64(int64(a) >> (b & 63))
		case OpI64ShrU:
			res = a >> (b & 63)
		case OpI64Rotl:
			res = bits.RotateLeft64(a, int(b&63))
		case OpI64Rotr:
			res = bits.RotateLeft64(a, -int(b&63))
		}
		inst.opdStack[len(inst.opdStack)-1] = res

	// f32 arithmetic
	case OpF32Abs:
		b := uint32(inst.opdStack[len(inst.opdStack)-1])
		inst.opdStack[len(inst.opdStack)-1] = uint64(b & 0x7FFFFFFF)
	case OpF32Neg:
		b := uint32(inst.opdStack[len(inst.opdStack)-1])
		inst.opdStack[len(inst.opdStack)-1] = uint64(b ^ 0x80000000)
	case OpF32Ceil:
		v := f32FromBits(uint32(inst.opdStack[len(inst.opdStack)-1]))
		inst.opdStack[len(inst.opdStack)-1] = uint64(canonF32(float32(math.Ceil(float64(v)))))
	case OpF32Floor:
		v := f32FromBits(uint32(inst.opdStack[len(inst.opdStack)-1]))
		inst.opdStack[len(inst.opdStack)-1] = uint64(canonF32(float32(math.Floor(float64(v)))))
	case OpF32Trunc:
		v := f32FromBits(uint32(inst.opdStack[len(inst.opdStack)-1]))
		inst.opdStack[len(inst.opdStack)-1] = uint64(canonF32(float32(math.Trunc(float64(v)))))
	case OpF32Nearest:
		v := f32FromBits(uint32(inst.opdStack[len(inst.opdStack)-1]))
		inst.opdStack[len(inst.opdStack)-1] = uint64(canonF32(float32(math.RoundToEven(float64(v)))))
	case OpF32Sqrt:
		v := f32FromBits(uint32(inst.opdStack[len(inst.opdStack)-1]))
		inst.opdStack[len(inst.opdStack)-1] = uint64(canonF32(float32(math.Sqrt(float64(v)))))
	case OpF32Add, OpF32Sub, OpF32Mul, OpF32Div, OpF32Min, OpF32Max, OpF32Copysign:
		bb := uint32(inst.opdStack[len(inst.opdStack)-1])
		ab := uint32(inst.opdStack[len(inst.opdStack)-2])
		inst.opdStack = inst.opdStack[:len(inst.opdStack)-1]
		a := f32FromBits(ab)
		b := f32FromBits(bb)
		var outBits uint32
		switch op {
		case OpF32Add:
			outBits = canonF32(a + b)
		case OpF32Sub:
			outBits = canonF32(a - b)
		case OpF32Mul:
			outBits = canonF32(a * b)
		case OpF32Div:
			outBits = canonF32(a / b)
		case OpF32Min:
			outBits = wasmF32Min(a, b)
		case OpF32Max:
			outBits = wasmF32Max(a, b)
		case OpF32Copysign:
			outBits = (ab & 0x7FFFFFFF) | (bb & 0x80000000)
		}
		inst.opdStack[len(inst.opdStack)-1] = uint64(outBits)

	// f64 arithmetic
	case OpF64Abs:
		b := inst.opdStack[len(inst.opdStack)-1]
		inst.opdStack[len(inst.opdStack)-1] = b & 0x7FFFFFFFFFFFFFFF
	case OpF64Neg:
		b := inst.opdStack[len(inst.opdStack)-1]
		inst.opdStack[len(inst.opdStack)-1] = b ^ 0x8000000000000000
	case OpF64Ceil:
		v := f64FromBits(inst.opdStack[len(inst.opdStack)-1])
		inst.opdStack[len(inst.opdStack)-1] = canonF64(math.Ceil(v))
	case OpF64Floor:
		v := f64FromBits(inst.opdStack[len(inst.opdStack)-1])
		inst.opdStack[len(inst.opdStack)-1] = canonF64(math.Floor(v))
	case OpF64Trunc:
		v := f64FromBits(inst.opdStack[len(inst.opdStack)-1])
		inst.opdStack[len(inst.opdStack)-1] = canonF64(math.Trunc(v))
	case OpF64Nearest:
		v := f64FromBits(inst.opdStack[len(inst.opdStack)-1])
		inst.opdStack[len(inst.opdStack)-1] = canonF64(math.RoundToEven(v))
	case OpF64Sqrt:
		v := f64FromBits(inst.opdStack[len(inst.opdStack)-1])
		inst.opdStack[len(inst.opdStack)-1] = canonF64(math.Sqrt(v))
	case OpF64Add, OpF64Sub, OpF64Mul, OpF64Div, OpF64Min, OpF64Max, OpF64Copysign:
		bb := inst.opdStack[len(inst.opdStack)-1]
		ab := inst.opdStack[len(inst.opdStack)-2]
		inst.opdStack = inst.opdStack[:len(inst.opdStack)-1]
		a := f64FromBits(ab)
		b := f64FromBits(bb)
		var outBits uint64
		switch op {
		case OpF64Add:
			outBits = canonF64(a + b)
		case OpF64Sub:
			outBits = canonF64(a - b)
		case OpF64Mul:
			outBits = canonF64(a * b)
		case OpF64Div:
			outBits = canonF64(a / b)
		case OpF64Min:
			outBits = wasmF64Min(a, b)
		case OpF64Max:
			outBits = wasmF64Max(a, b)
		case OpF64Copysign:
			outBits = (ab & 0x7FFFFFFFFFFFFFFF) | (bb & 0x8000000000000000)
		}
		inst.opdStack[len(inst.opdStack)-1] = outBits

	// Conversions & reinterpretations
	case OpI32WrapI64:
		inst.opdStack[len(inst.opdStack)-1] = uint64(uint32(inst.opdStack[len(inst.opdStack)-1]))
	case OpI32TruncF32S:
		v := float64(f32FromBits(uint32(inst.opdStack[len(inst.opdStack)-1])))
		if math.IsNaN(v) {
			return &TrapError{Message: "invalid conversion to integer", FuelUsed: inst.fuelUsed}
		}
		if v >= 2147483648.0 || v < -2147483648.0 {
			return &TrapError{Message: "integer overflow", FuelUsed: inst.fuelUsed}
		}
		inst.opdStack[len(inst.opdStack)-1] = uint64(uint32(int32(v)))
	case OpI32TruncF32U:
		v := float64(f32FromBits(uint32(inst.opdStack[len(inst.opdStack)-1])))
		if math.IsNaN(v) {
			return &TrapError{Message: "invalid conversion to integer", FuelUsed: inst.fuelUsed}
		}
		if v >= 4294967296.0 || v <= -1.0 {
			return &TrapError{Message: "integer overflow", FuelUsed: inst.fuelUsed}
		}
		inst.opdStack[len(inst.opdStack)-1] = uint64(uint32(v))
	case OpI32TruncF64S:
		v := f64FromBits(inst.opdStack[len(inst.opdStack)-1])
		if math.IsNaN(v) {
			return &TrapError{Message: "invalid conversion to integer", FuelUsed: inst.fuelUsed}
		}
		if v >= 2147483648.0 || v <= -2147483649.0 {
			return &TrapError{Message: "integer overflow", FuelUsed: inst.fuelUsed}
		}
		inst.opdStack[len(inst.opdStack)-1] = uint64(uint32(int32(v)))
	case OpI32TruncF64U:
		v := f64FromBits(inst.opdStack[len(inst.opdStack)-1])
		if math.IsNaN(v) {
			return &TrapError{Message: "invalid conversion to integer", FuelUsed: inst.fuelUsed}
		}
		if v >= 4294967296.0 || v <= -1.0 {
			return &TrapError{Message: "integer overflow", FuelUsed: inst.fuelUsed}
		}
		inst.opdStack[len(inst.opdStack)-1] = uint64(uint32(v))
	case OpI64ExtendI32S:
		inst.opdStack[len(inst.opdStack)-1] = uint64(int64(int32(uint32(inst.opdStack[len(inst.opdStack)-1]))))
	case OpI64ExtendI32U:
		inst.opdStack[len(inst.opdStack)-1] = uint64(uint32(inst.opdStack[len(inst.opdStack)-1]))
	case OpI64TruncF32S:
		v := float64(f32FromBits(uint32(inst.opdStack[len(inst.opdStack)-1])))
		if math.IsNaN(v) {
			return &TrapError{Message: "invalid conversion to integer", FuelUsed: inst.fuelUsed}
		}
		if v >= 9223372036854775808.0 || v < -9223372036854775808.0 {
			return &TrapError{Message: "integer overflow", FuelUsed: inst.fuelUsed}
		}
		inst.opdStack[len(inst.opdStack)-1] = uint64(int64(v))
	case OpI64TruncF32U:
		v := float64(f32FromBits(uint32(inst.opdStack[len(inst.opdStack)-1])))
		if math.IsNaN(v) {
			return &TrapError{Message: "invalid conversion to integer", FuelUsed: inst.fuelUsed}
		}
		if v >= 18446744073709551616.0 || v <= -1.0 {
			return &TrapError{Message: "integer overflow", FuelUsed: inst.fuelUsed}
		}
		inst.opdStack[len(inst.opdStack)-1] = uint64(v)
	case OpI64TruncF64S:
		v := f64FromBits(inst.opdStack[len(inst.opdStack)-1])
		if math.IsNaN(v) {
			return &TrapError{Message: "invalid conversion to integer", FuelUsed: inst.fuelUsed}
		}
		if v >= 9223372036854775808.0 || v < -9223372036854775808.0 {
			return &TrapError{Message: "integer overflow", FuelUsed: inst.fuelUsed}
		}
		inst.opdStack[len(inst.opdStack)-1] = uint64(int64(v))
	case OpI64TruncF64U:
		v := f64FromBits(inst.opdStack[len(inst.opdStack)-1])
		if math.IsNaN(v) {
			return &TrapError{Message: "invalid conversion to integer", FuelUsed: inst.fuelUsed}
		}
		if v >= 18446744073709551616.0 || v <= -1.0 {
			return &TrapError{Message: "integer overflow", FuelUsed: inst.fuelUsed}
		}
		inst.opdStack[len(inst.opdStack)-1] = uint64(v)
	case OpF32ConvertI32S:
		inst.opdStack[len(inst.opdStack)-1] = uint64(f32Bits(float32(int32(uint32(inst.opdStack[len(inst.opdStack)-1])))))
	case OpF32ConvertI32U:
		inst.opdStack[len(inst.opdStack)-1] = uint64(f32Bits(float32(uint32(inst.opdStack[len(inst.opdStack)-1]))))
	case OpF32ConvertI64S:
		inst.opdStack[len(inst.opdStack)-1] = uint64(f32Bits(float32(int64(inst.opdStack[len(inst.opdStack)-1]))))
	case OpF32ConvertI64U:
		inst.opdStack[len(inst.opdStack)-1] = uint64(f32Bits(float32(inst.opdStack[len(inst.opdStack)-1])))
	case OpF32DemoteF64:
		inst.opdStack[len(inst.opdStack)-1] = uint64(canonF32(float32(f64FromBits(inst.opdStack[len(inst.opdStack)-1]))))
	case OpF64ConvertI32S:
		inst.opdStack[len(inst.opdStack)-1] = f64Bits(float64(int32(uint32(inst.opdStack[len(inst.opdStack)-1]))))
	case OpF64ConvertI32U:
		inst.opdStack[len(inst.opdStack)-1] = f64Bits(float64(uint32(inst.opdStack[len(inst.opdStack)-1])))
	case OpF64ConvertI64S:
		inst.opdStack[len(inst.opdStack)-1] = f64Bits(float64(int64(inst.opdStack[len(inst.opdStack)-1])))
	case OpF64ConvertI64U:
		inst.opdStack[len(inst.opdStack)-1] = f64Bits(float64(inst.opdStack[len(inst.opdStack)-1]))
	case OpF64PromoteF32:
		inst.opdStack[len(inst.opdStack)-1] = canonF64(float64(f32FromBits(uint32(inst.opdStack[len(inst.opdStack)-1]))))
	case OpI32ReinterpretF32, OpF32ReinterpretI32:
		inst.opdStack[len(inst.opdStack)-1] = uint64(uint32(inst.opdStack[len(inst.opdStack)-1]))
	case OpI64ReinterpretF64, OpF64ReinterpretI64:
		// bit-preserving no-op on uint64 slot

	default:
		return &TrapError{Message: "unimplemented opcode", FuelUsed: inst.fuelUsed}
	}
	return nil
}

func boolU64(b bool) uint64 {
	if b {
		return 1
	}
	return 0
}

func canonF32(f float32) uint32 {
	if math.IsNaN(float64(f)) {
		return 0x7FC00000
	}
	return math.Float32bits(f)
}

func canonF64(f float64) uint64 {
	if math.IsNaN(f) {
		return 0x7FF8000000000000
	}
	return math.Float64bits(f)
}

func wasmF32Min(a, b float32) uint32 {
	if math.IsNaN(float64(a)) || math.IsNaN(float64(b)) {
		return 0x7FC00000
	}
	if a == 0 && b == 0 {
		if math.Signbit(float64(a)) || math.Signbit(float64(b)) {
			return 0x80000000
		}
		return 0
	}
	if a < b {
		return math.Float32bits(a)
	}
	return math.Float32bits(b)
}

func wasmF32Max(a, b float32) uint32 {
	if math.IsNaN(float64(a)) || math.IsNaN(float64(b)) {
		return 0x7FC00000
	}
	if a == 0 && b == 0 {
		if !math.Signbit(float64(a)) || !math.Signbit(float64(b)) {
			return 0
		}
		return 0x80000000
	}
	if a > b {
		return math.Float32bits(a)
	}
	return math.Float32bits(b)
}

func wasmF64Min(a, b float64) uint64 {
	if math.IsNaN(a) || math.IsNaN(b) {
		return 0x7FF8000000000000
	}
	if a == 0 && b == 0 {
		if math.Signbit(a) || math.Signbit(b) {
			return 0x8000000000000000
		}
		return 0
	}
	if a < b {
		return math.Float64bits(a)
	}
	return math.Float64bits(b)
}

func wasmF64Max(a, b float64) uint64 {
	if math.IsNaN(a) || math.IsNaN(b) {
		return 0x7FF8000000000000
	}
	if a == 0 && b == 0 {
		if !math.Signbit(a) || !math.Signbit(b) {
			return 0
		}
		return 0x8000000000000000
	}
	if a > b {
		return math.Float64bits(a)
	}
	return math.Float64bits(b)
}

var _ = coreio.FormatIntDecimal
