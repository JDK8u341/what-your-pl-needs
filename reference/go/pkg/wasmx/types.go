package wasmx

import (
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/cborx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/rv32x"
)

func init() {
	_ = cborx.MaxNestingDepth
	_ = rv32x.FormatAsm
}

// ValType represents a Wasm 1.0 value type or polymorphic Unknown during validation.
type ValType uint8

const (
	ValUnknown ValType = 0x00
	ValI32     ValType = 0x7F
	ValI64     ValType = 0x7E
	ValF32     ValType = 0x7D
	ValF64     ValType = 0x7C
)

func (v ValType) String() string {
	switch v {
	case ValI32:
		return "i32"
	case ValI64:
		return "i64"
	case ValF32:
		return "f32"
	case ValF64:
		return "f64"
	default:
		return "unknown"
	}
}

// BlockType represents the signature of a structured control instruction.
type BlockType struct {
	HasTypeIdx bool
	TypeIdx    uint32
	HasValType bool
	ValType    ValType
}

// FuncType represents a Wasm function signature.
type FuncType struct {
	Params  []ValType
	Results []ValType
}

func (a FuncType) Equal(b FuncType) bool {
	if len(a.Params) != len(b.Params) || len(a.Results) != len(b.Results) {
		return false
	}
	for i := range a.Params {
		if a.Params[i] != b.Params[i] {
			return false
		}
	}
	for i := range a.Results {
		if a.Results[i] != b.Results[i] {
			return false
		}
	}
	return true
}

// Limits describes min/max bounds for tables and memories.
type Limits struct {
	Min    uint32
	Max    uint32
	HasMax bool
}

// TableType describes a Wasm table (MVP: funcref = 0x70).
type TableType struct {
	ElemType byte
	Limits   Limits
}

// MemType describes a Wasm linear memory.
type MemType struct {
	Limits Limits
}

// GlobalType describes a Wasm global variable's type and mutability.
type GlobalType struct {
	Type    ValType
	Mutable bool
}

// ExportKind identifies the kind of an import/export item.
type ExportKind uint8

const (
	KindFunc   ExportKind = 0x00
	KindTable  ExportKind = 0x01
	KindMem    ExportKind = 0x02
	KindGlobal ExportKind = 0x03
)

// Import represents an entry in the import section.
type Import struct {
	Module string
	Name   string
	Kind   ExportKind
	TypeIdx uint32
	Table  TableType
	Mem    MemType
	Global GlobalType
}

// Export represents an entry in the export section.
type Export struct {
	Name  string
	Kind  ExportKind
	Index uint32
}

// Global represents a defined global with an init expression.
type Global struct {
	Type GlobalType
	Init []Instr
}

// ElemSeg represents an active element segment initializing a table.
type ElemSeg struct {
	TableIdx uint32
	Offset   []Instr
	FuncIdxs []uint32
}

// DataSeg represents an active data segment initializing linear memory.
type DataSeg struct {
	MemIdx uint32
	Offset []Instr
	Data   []byte
}

// LocalDecl represents a run-length-encoded group of local variables.
type LocalDecl struct {
	Count uint32
	Type  ValType
}

// FuncBody represents a decoded function body from the code section.
type FuncBody struct {
	Locals []LocalDecl
	Instrs []Instr
}

// Instr represents a decoded Wasm 1.0 instruction with precomputed control-flow jump targets.
type Instr struct {
	Opcode   byte
	Block    BlockType
	U32A     uint32
	U32B     uint32
	I32      int32
	I64      int64
	F32      uint32
	F64      uint64
	Targets  []uint32 // br_table targets; last element is default target
	ElsePC   int      // for OpIf: index of matching OpElse (or -1)
	MatchPC  int      // for OpBlock/OpLoop/OpIf: index of matching OpEnd; for OpElse: index of matching OpEnd
}

// Module represents a decoded Wasm 1.0 binary module.
type Module struct {
	Types      []FuncType
	Imports    []Import
	FuncTypes  []uint32
	Tables     []TableType
	Memories   []MemType
	Globals    []Global
	Exports    []Export
	HasStart   bool
	StartFunc  uint32
	Elems      []ElemSeg
	Codes      []FuncBody
	Data       []DataSeg
	DataCount  int
	HasDataCnt bool
}

// Value represents a runtime Wasm 1.0 scalar value.
type Value struct {
	Type ValType
	Bits uint64
}

func I32Val(v int32) Value   { return Value{Type: ValI32, Bits: uint64(uint32(v))} }
func I64Val(v int64) Value   { return Value{Type: ValI64, Bits: uint64(v)} }
func F32Val(v float32) Value { return Value{Type: ValF32, Bits: uint64(f32Bits(v))} }
func F64Val(v float64) Value { return Value{Type: ValF64, Bits: f64Bits(v)} }

func (v Value) AsI32() int32 { return int32(uint32(v.Bits)) }
func (v Value) AsU32() uint32 { return uint32(v.Bits) }
func (v Value) AsI64() int64 { return int64(v.Bits) }
func (v Value) AsU64() uint64 { return v.Bits }
func (v Value) AsF32() float32 { return f32FromBits(uint32(v.Bits)) }
func (v Value) AsF64() float64 { return f64FromBits(v.Bits) }
