package wasmx

import (
	"errors"
	"math"
	"unicode/utf8"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/bitpackx"
)

// Wasm 1.0 Core MVP Opcodes.
const (
	OpUnreachable byte = 0x00
	OpNop         byte = 0x01
	OpBlock       byte = 0x02
	OpLoop        byte = 0x03
	OpIf          byte = 0x04
	OpElse        byte = 0x05
	OpEnd         byte = 0x0B
	OpBr          byte = 0x0C
	OpBrIf        byte = 0x0D
	OpBrTable     byte = 0x0E
	OpReturn      byte = 0x0F
	OpCall        byte = 0x10
	OpCallIndir   byte = 0x11

	OpDrop   byte = 0x1A
	OpSelect byte = 0x1B

	OpLocalGet  byte = 0x20
	OpLocalSet  byte = 0x21
	OpLocalTee  byte = 0x22
	OpGlobalGet byte = 0x23
	OpGlobalSet byte = 0x24

	OpI32Load     byte = 0x28
	OpI64Load     byte = 0x29
	OpF32Load     byte = 0x2A
	OpF64Load     byte = 0x2B
	OpI32Load8S   byte = 0x2C
	OpI32Load8U   byte = 0x2D
	OpI32Load16S  byte = 0x2E
	OpI32Load16U  byte = 0x2F
	OpI64Load8S   byte = 0x30
	OpI64Load8U   byte = 0x31
	OpI64Load16S  byte = 0x32
	OpI64Load16U  byte = 0x33
	OpI64Load32S  byte = 0x34
	OpI64Load32U  byte = 0x35
	OpI32Store    byte = 0x36
	OpI64Store    byte = 0x37
	OpF32Store    byte = 0x38
	OpF64Store    byte = 0x39
	OpI32Store8   byte = 0x3A
	OpI32Store16  byte = 0x3B
	OpI64Store8   byte = 0x3C
	OpI64Store16  byte = 0x3D
	OpI64Store32  byte = 0x3E
	OpMemorySize  byte = 0x3F
	OpMemoryGrow  byte = 0x40

	OpI32Const byte = 0x41
	OpI64Const byte = 0x42
	OpF32Const byte = 0x43
	OpF64Const byte = 0x44

	OpI32Eqz byte = 0x45
	OpI32Eq  byte = 0x46
	OpI32Ne  byte = 0x47
	OpI32LtS byte = 0x48
	OpI32LtU byte = 0x49
	OpI32GtS byte = 0x4A
	OpI32GtU byte = 0x4B
	OpI32LeS byte = 0x4C
	OpI32LeU byte = 0x4D
	OpI32GeS byte = 0x4E
	OpI32GeU byte = 0x4F

	OpI64Eqz byte = 0x50
	OpI64Eq  byte = 0x51
	OpI64Ne  byte = 0x52
	OpI64LtS byte = 0x53
	OpI64LtU byte = 0x54
	OpI64GtS byte = 0x55
	OpI64GtU byte = 0x56
	OpI64LeS byte = 0x57
	OpI64LeU byte = 0x58
	OpI64GeS byte = 0x59
	OpI64GeU byte = 0x5A

	OpF32Eq byte = 0x5B
	OpF32Ne byte = 0x5C
	OpF32Lt byte = 0x5D
	OpF32Gt byte = 0x5E
	OpF32Le byte = 0x5F
	OpF32Ge byte = 0x60

	OpF64Eq byte = 0x61
	OpF64Ne byte = 0x62
	OpF64Lt byte = 0x63
	OpF64Gt byte = 0x64
	OpF64Le byte = 0x65
	OpF64Ge byte = 0x66

	OpI32Clz    byte = 0x67
	OpI32Ctz    byte = 0x68
	OpI32Popcnt byte = 0x69
	OpI32Add    byte = 0x6A
	OpI32Sub    byte = 0x6B
	OpI32Mul    byte = 0x6C
	OpI32DivS   byte = 0x6D
	OpI32DivU   byte = 0x6E
	OpI32RemS   byte = 0x6F
	OpI32RemU   byte = 0x70
	OpI32And    byte = 0x71
	OpI32Or     byte = 0x72
	OpI32Xor    byte = 0x73
	OpI32Shl    byte = 0x74
	OpI32ShrS   byte = 0x75
	OpI32ShrU   byte = 0x76
	OpI32Rotl   byte = 0x77
	OpI32Rotr   byte = 0x78

	OpI64Clz    byte = 0x79
	OpI64Ctz    byte = 0x7A
	OpI64Popcnt byte = 0x7B
	OpI64Add    byte = 0x7C
	OpI64Sub    byte = 0x7D
	OpI64Mul    byte = 0x7E
	OpI64DivS   byte = 0x7F
	OpI64DivU   byte = 0x80
	OpI64RemS   byte = 0x81
	OpI64RemU   byte = 0x82
	OpI64And    byte = 0x83
	OpI64Or     byte = 0x84
	OpI64Xor    byte = 0x85
	OpI64Shl    byte = 0x86
	OpI64ShrS   byte = 0x87
	OpI64ShrU   byte = 0x88
	OpI64Rotl   byte = 0x89
	OpI64Rotr   byte = 0x8A

	OpF32Abs      byte = 0x8B
	OpF32Neg      byte = 0x8C
	OpF32Ceil     byte = 0x8D
	OpF32Floor    byte = 0x8E
	OpF32Trunc    byte = 0x8F
	OpF32Nearest  byte = 0x90
	OpF32Sqrt     byte = 0x91
	OpF32Add      byte = 0x92
	OpF32Sub      byte = 0x93
	OpF32Mul      byte = 0x94
	OpF32Div      byte = 0x95
	OpF32Min      byte = 0x96
	OpF32Max      byte = 0x97
	OpF32Copysign byte = 0x98

	OpF64Abs      byte = 0x99
	OpF64Neg      byte = 0x9A
	OpF64Ceil     byte = 0x9B
	OpF64Floor    byte = 0x9C
	OpF64Trunc    byte = 0x9D
	OpF64Nearest  byte = 0x9E
	OpF64Sqrt     byte = 0x9F
	OpF64Add      byte = 0xA0
	OpF64Sub      byte = 0xA1
	OpF64Mul      byte = 0xA2
	OpF64Div      byte = 0xA3
	OpF64Min      byte = 0xA4
	OpF64Max      byte = 0xA5
	OpF64Copysign byte = 0xA6

	OpI32WrapI64        byte = 0xA7
	OpI32TruncF32S      byte = 0xA8
	OpI32TruncF32U      byte = 0xA9
	OpI32TruncF64S      byte = 0xAA
	OpI32TruncF64U      byte = 0xAB
	OpI64ExtendI32S     byte = 0xAC
	OpI64ExtendI32U     byte = 0xAD
	OpI64TruncF32S      byte = 0xAE
	OpI64TruncF32U      byte = 0xAF
	OpI64TruncF64S      byte = 0xB0
	OpI64TruncF64U      byte = 0xB1
	OpF32ConvertI32S    byte = 0xB2
	OpF32ConvertI32U    byte = 0xB3
	OpF32ConvertI64S    byte = 0xB4
	OpF32ConvertI64U    byte = 0xB5
	OpF32DemoteF64      byte = 0xB6
	OpF64ConvertI32S    byte = 0xB7
	OpF64ConvertI32U    byte = 0xB8
	OpF64ConvertI64S    byte = 0xB9
	OpF64ConvertI64U    byte = 0xBA
	OpF64PromoteF32     byte = 0xBB
	OpI32ReinterpretF32 byte = 0xBC
	OpI64ReinterpretF64 byte = 0xBD
	OpF32ReinterpretI32 byte = 0xBE
	OpF64ReinterpretI64 byte = 0xBF
)

func f32Bits(v float32) uint32     { return math.Float32bits(v) }
func f64Bits(v float64) uint64     { return math.Float64bits(v) }
func f32FromBits(b uint32) float32 { return math.Float32frombits(b) }
func f64FromBits(b uint64) float64 { return math.Float64frombits(b) }

type binReader struct {
	data []byte
	pos  int
}

func (r *binReader) rem() int { return len(r.data) - r.pos }

func (r *binReader) readByte() (byte, error) {
	if r.pos >= len(r.data) {
		return 0, errors.New("malformed: unexpected EOF")
	}
	b := r.data[r.pos]
	r.pos++
	return b, nil
}

func (r *binReader) readBytes(n int) ([]byte, error) {
	if n < 0 || r.pos+n > len(r.data) {
		return nil, errors.New("malformed: unexpected EOF")
	}
	s := r.data[r.pos : r.pos+n]
	r.pos += n
	return s, nil
}

func (r *binReader) readU32LEB() (uint32, error) {
	v, next, err := bitpackx.DecodeULEB32(r.data, r.pos)
	if err != nil {
		return 0, errors.New("malformed: " + err.Error())
	}
	r.pos = next
	return v, nil
}

func (r *binReader) readS32LEB() (int32, error) {
	v, next, err := bitpackx.DecodeSLEB32(r.data, r.pos)
	if err != nil {
		return 0, errors.New("malformed: " + err.Error())
	}
	r.pos = next
	return v, nil
}

func (r *binReader) readS64LEB() (int64, error) {
	v, next, err := bitpackx.DecodeSLEB64(r.data, r.pos)
	if err != nil {
		return 0, errors.New("malformed: " + err.Error())
	}
	r.pos = next
	return v, nil
}

func (r *binReader) readS33LEB() (int64, error) {
	// Wasm 1.0 blocktype s33: up to 5 bytes signed LEB128 in [-2^32, 2^32-1].
	var result uint64
	var shift uint
	for count := 1; count <= 5; count++ {
		if r.pos >= len(r.data) {
			return 0, errors.New("malformed: truncated s33")
		}
		b := r.data[r.pos]
		r.pos++
		if count == 5 {
			if !((b <= 0x0F) || (b >= 0x70 && b <= 0x7F)) {
				return 0, errors.New("malformed: overlong s33 blocktype")
			}
		}
		result |= uint64(b&0x7F) << shift
		shift += 7
		if (b & 0x80) == 0 {
			if shift < 64 && (b&0x40) != 0 {
				result |= ^uint64(0) << shift
			}
			return int64(result), nil
		}
	}
	return 0, errors.New("malformed: s33 exceeds 5 bytes")
}

func (r *binReader) readU32Raw() (uint32, error) {
	b, err := r.readBytes(4)
	if err != nil {
		return 0, err
	}
	return uint32(b[0]) | (uint32(b[1]) << 8) | (uint32(b[2]) << 16) | (uint32(b[3]) << 24), nil
}

func (r *binReader) readU64Raw() (uint64, error) {
	b, err := r.readBytes(8)
	if err != nil {
		return 0, err
	}
	var v uint64
	for i := 0; i < 8; i++ {
		v |= uint64(b[i]) << uint(8*i)
	}
	return v, nil
}

func (r *binReader) readName() (string, error) {
	n, err := r.readU32LEB()
	if err != nil {
		return "", err
	}
	if int(n) > r.rem() {
		return "", errors.New("malformed: name length exceeds section")
	}
	raw, err := r.readBytes(int(n))
	if err != nil {
		return "", err
	}
	if !utf8.Valid(raw) {
		return "", errors.New("malformed: invalid UTF-8 in name")
	}
	return string(raw), nil
}

func decodeValType(b byte) (ValType, error) {
	switch ValType(b) {
	case ValI32, ValI64, ValF32, ValF64:
		return ValType(b), nil
	default:
		return 0, errors.New("malformed: invalid value type")
	}
}

func decodeLimits(r *binReader) (Limits, error) {
	flag, err := r.readByte()
	if err != nil {
		return Limits{}, err
	}
	switch flag {
	case 0x00:
		minV, err := r.readU32LEB()
		return Limits{Min: minV, HasMax: false}, err
	case 0x01:
		minV, err := r.readU32LEB()
		if err != nil {
			return Limits{}, err
		}
		maxV, err := r.readU32LEB()
		return Limits{Min: minV, Max: maxV, HasMax: true}, err
	default:
		return Limits{}, errors.New("malformed: invalid limits flag")
	}
}

func decodeTableType(r *binReader) (TableType, error) {
	elem, err := r.readByte()
	if err != nil {
		return TableType{}, err
	}
	if elem != 0x70 {
		return TableType{}, errors.New("malformed: unsupported table elemtype")
	}
	lim, err := decodeLimits(r)
	return TableType{ElemType: elem, Limits: lim}, err
}

func decodeMemType(r *binReader) (MemType, error) {
	lim, err := decodeLimits(r)
	return MemType{Limits: lim}, err
}

func decodeGlobalType(r *binReader) (GlobalType, error) {
	vb, err := r.readByte()
	if err != nil {
		return GlobalType{}, err
	}
	vt, err := decodeValType(vb)
	if err != nil {
		return GlobalType{}, err
	}
	mut, err := r.readByte()
	if err != nil {
		return GlobalType{}, err
	}
	if mut != 0x00 && mut != 0x01 {
		return GlobalType{}, errors.New("malformed: invalid global mutability")
	}
	return GlobalType{Type: vt, Mutable: mut == 0x01}, nil
}

// DecodeModule decodes a W3C Wasm 1.0 Core MVP binary module, enforcing strict
// magic/version, section ordering, and non-overlong LEB128 via bitpackx.
func DecodeModule(data []byte) (*Module, error) {
	if len(data) < 8 {
		return nil, errors.New("malformed: unexpected end of Wasm binary")
	}
	if data[0] != 0x00 || data[1] != 0x61 || data[2] != 0x73 || data[3] != 0x6D {
		return nil, errors.New("malformed: magic header not detected")
	}
	if data[4] != 0x01 || data[5] != 0x00 || data[6] != 0x00 || data[7] != 0x00 {
		return nil, errors.New("malformed: unknown binary version")
	}

	mod := &Module{}
	r := &binReader{data: data, pos: 8}
	lastSec := byte(0)

	for r.rem() > 0 {
		secID, err := r.readByte()
		if err != nil {
			return nil, err
		}
		secLen, err := r.readU32LEB()
		if err != nil {
			return nil, err
		}
		if int(secLen) > r.rem() {
			return nil, errors.New("malformed: section size exceeds module")
		}
		secBytes, err := r.readBytes(int(secLen))
		if err != nil {
			return nil, err
		}
		sr := &binReader{data: secBytes, pos: 0}

		if secID == 0 {
			// Custom section: validate name UTF-8 only, ignore payload.
			if _, err := sr.readName(); err != nil {
				return nil, err
			}
			continue
		}
		if secID > 11 {
			return nil, errors.New("malformed: invalid section id")
		}
		if secID <= lastSec {
			return nil, errors.New("malformed: unexpected content / out-of-order or duplicate section")
		}
		lastSec = secID

		switch secID {
		case 1: // Type
			cnt, err := sr.readU32LEB()
			if err != nil {
				return nil, err
			}
			if cnt > 1_000_000 {
				return nil, errors.New("malformed: type count too large")
			}
			mod.Types = make([]FuncType, cnt)
			for i := uint32(0); i < cnt; i++ {
				tag, err := sr.readByte()
				if err != nil || tag != 0x60 {
					return nil, errors.New("malformed: expected functype 0x60")
				}
				pc, err := sr.readU32LEB()
				if err != nil || int(pc) > sr.rem() {
					return nil, errors.New("malformed: bad param count")
				}
				params := make([]ValType, pc)
				for j := uint32(0); j < pc; j++ {
					b, err := sr.readByte()
					if err != nil {
						return nil, err
					}
					vt, err := decodeValType(b)
					if err != nil {
						return nil, err
					}
					params[j] = vt
				}
				rc, err := sr.readU32LEB()
				if err != nil || int(rc) > sr.rem() {
					return nil, errors.New("malformed: bad result count")
				}
				results := make([]ValType, rc)
				for j := uint32(0); j < rc; j++ {
					b, err := sr.readByte()
					if err != nil {
						return nil, err
					}
					vt, err := decodeValType(b)
					if err != nil {
						return nil, err
					}
					results[j] = vt
				}
				mod.Types[i] = FuncType{Params: params, Results: results}
			}

		case 2: // Import
			cnt, err := sr.readU32LEB()
			if err != nil || cnt > 1_000_000 {
				return nil, errors.New("malformed: bad import count")
			}
			mod.Imports = make([]Import, cnt)
			for i := uint32(0); i < cnt; i++ {
				modName, err := sr.readName()
				if err != nil {
					return nil, err
				}
				itemName, err := sr.readName()
				if err != nil {
					return nil, err
				}
				kindB, err := sr.readByte()
				if err != nil {
					return nil, err
				}
				imp := Import{Module: modName, Name: itemName, Kind: ExportKind(kindB)}
				switch ExportKind(kindB) {
				case KindFunc:
					tid, err := sr.readU32LEB()
					if err != nil {
						return nil, err
					}
					imp.TypeIdx = tid
				case KindTable:
					tt, err := decodeTableType(sr)
					if err != nil {
						return nil, err
					}
					imp.Table = tt
				case KindMem:
					mt, err := decodeMemType(sr)
					if err != nil {
						return nil, err
					}
					imp.Mem = mt
				case KindGlobal:
					gt, err := decodeGlobalType(sr)
					if err != nil {
						return nil, err
					}
					imp.Global = gt
				default:
					return nil, errors.New("malformed: invalid import kind")
				}
				mod.Imports[i] = imp
			}

		case 3: // Function
			cnt, err := sr.readU32LEB()
			if err != nil || cnt > 1_000_000 {
				return nil, errors.New("malformed: bad function count")
			}
			mod.FuncTypes = make([]uint32, cnt)
			for i := uint32(0); i < cnt; i++ {
				tid, err := sr.readU32LEB()
				if err != nil {
					return nil, err
				}
				mod.FuncTypes[i] = tid
			}

		case 4: // Table
			cnt, err := sr.readU32LEB()
			if err != nil || cnt > 1000 {
				return nil, errors.New("malformed: bad table count")
			}
			mod.Tables = make([]TableType, cnt)
			for i := uint32(0); i < cnt; i++ {
				tt, err := decodeTableType(sr)
				if err != nil {
					return nil, err
				}
				mod.Tables[i] = tt
			}

		case 5: // Memory
			cnt, err := sr.readU32LEB()
			if err != nil || cnt > 1000 {
				return nil, errors.New("malformed: bad memory count")
			}
			mod.Memories = make([]MemType, cnt)
			for i := uint32(0); i < cnt; i++ {
				mt, err := decodeMemType(sr)
				if err != nil {
					return nil, err
				}
				mod.Memories[i] = mt
			}

		case 6: // Global
			cnt, err := sr.readU32LEB()
			if err != nil || cnt > 1_000_000 {
				return nil, errors.New("malformed: bad global count")
			}
			mod.Globals = make([]Global, cnt)
			for i := uint32(0); i < cnt; i++ {
				gt, err := decodeGlobalType(sr)
				if err != nil {
					return nil, err
				}
				initExpr, err := decodeExpr(sr)
				if err != nil {
					return nil, err
				}
				mod.Globals[i] = Global{Type: gt, Init: initExpr}
			}

		case 7: // Export
			cnt, err := sr.readU32LEB()
			if err != nil || cnt > 1_000_000 {
				return nil, errors.New("malformed: bad export count")
			}
			mod.Exports = make([]Export, cnt)
			for i := uint32(0); i < cnt; i++ {
				name, err := sr.readName()
				if err != nil {
					return nil, err
				}
				kb, err := sr.readByte()
				if err != nil {
					return nil, err
				}
				if ExportKind(kb) > KindGlobal {
					return nil, errors.New("malformed: invalid export kind")
				}
				idx, err := sr.readU32LEB()
				if err != nil {
					return nil, err
				}
				mod.Exports[i] = Export{Name: name, Kind: ExportKind(kb), Index: idx}
			}

		case 8: // Start
			fid, err := sr.readU32LEB()
			if err != nil {
				return nil, err
			}
			mod.HasStart = true
			mod.StartFunc = fid

		case 9: // Element
			cnt, err := sr.readU32LEB()
			if err != nil || cnt > 1_000_000 {
				return nil, errors.New("malformed: bad elem count")
			}
			mod.Elems = make([]ElemSeg, cnt)
			for i := uint32(0); i < cnt; i++ {
				tidx, err := sr.readU32LEB()
				if err != nil {
					return nil, err
				}
				offExpr, err := decodeExpr(sr)
				if err != nil {
					return nil, err
				}
				fc, err := sr.readU32LEB()
				if err != nil || fc > 1_000_000 {
					return nil, errors.New("malformed: bad elem func count")
				}
				fids := make([]uint32, fc)
				for j := uint32(0); j < fc; j++ {
					fid, err := sr.readU32LEB()
					if err != nil {
						return nil, err
					}
					fids[j] = fid
				}
				mod.Elems[i] = ElemSeg{TableIdx: tidx, Offset: offExpr, FuncIdxs: fids}
			}

		case 10: // Code
			cnt, err := sr.readU32LEB()
			if err != nil || cnt > 1_000_000 {
				return nil, errors.New("malformed: bad code count")
			}
			mod.Codes = make([]FuncBody, cnt)
			for i := uint32(0); i < cnt; i++ {
				bLen, err := sr.readU32LEB()
				if err != nil || int(bLen) > sr.rem() {
					return nil, errors.New("malformed: function body size mismatch")
				}
				bodyBytes, err := sr.readBytes(int(bLen))
				if err != nil {
					return nil, err
				}
				br := &binReader{data: bodyBytes, pos: 0}
				lcnt, err := br.readU32LEB()
				if err != nil || lcnt > 100_000 {
					return nil, errors.New("malformed: bad local decl count")
				}
				locals := make([]LocalDecl, lcnt)
				totalLocals := uint64(0)
				for j := uint32(0); j < lcnt; j++ {
					lc, err := br.readU32LEB()
					if err != nil {
						return nil, err
					}
					totalLocals += uint64(lc)
					if totalLocals > 50000 {
						return nil, errors.New("malformed: too many locals")
					}
					vb, err := br.readByte()
					if err != nil {
						return nil, err
					}
					vt, err := decodeValType(vb)
					if err != nil {
						return nil, err
					}
					locals[j] = LocalDecl{Count: lc, Type: vt}
				}
				instrs, err := decodeExpr(br)
				if err != nil {
					return nil, err
				}
				if br.rem() != 0 {
					return nil, errors.New("malformed: trailing bytes after function end")
				}
				mod.Codes[i] = FuncBody{Locals: locals, Instrs: instrs}
			}

		case 11: // Data
			cnt, err := sr.readU32LEB()
			if err != nil || cnt > 1_000_000 {
				return nil, errors.New("malformed: bad data segment count")
			}
			mod.Data = make([]DataSeg, cnt)
			for i := uint32(0); i < cnt; i++ {
				midx, err := sr.readU32LEB()
				if err != nil {
					return nil, err
				}
				offExpr, err := decodeExpr(sr)
				if err != nil {
					return nil, err
				}
				dlen, err := sr.readU32LEB()
				if err != nil || int(dlen) > sr.rem() {
					return nil, errors.New("malformed: data segment size mismatch")
				}
				raw, err := sr.readBytes(int(dlen))
				if err != nil {
					return nil, err
				}
				cp := make([]byte, len(raw))
				copy(cp, raw)
				mod.Data[i] = DataSeg{MemIdx: midx, Offset: offExpr, Data: cp}
			}
		}

		if sr.rem() != 0 {
			return nil, errors.New("malformed: section size mismatch (trailing bytes)")
		}
	}

	if len(mod.FuncTypes) != len(mod.Codes) {
		return nil, errors.New("malformed: function and code section have inconsistent lengths")
	}
	return mod, nil
}

func decodeBlockType(r *binReader) (BlockType, error) {
	if r.pos >= len(r.data) {
		return BlockType{}, errors.New("malformed: unexpected EOF in blocktype")
	}
	b := r.data[r.pos]
	if b == 0x40 {
		r.pos++
		return BlockType{}, nil
	}
	if b == byte(ValI32) || b == byte(ValI64) || b == byte(ValF32) || b == byte(ValF64) {
		r.pos++
		return BlockType{HasValType: true, ValType: ValType(b)}, nil
	}
	v, err := r.readS33LEB()
	if err != nil {
		return BlockType{}, err
	}
	if v < 0 {
		return BlockType{}, errors.New("malformed: invalid negative blocktype")
	}
	return BlockType{HasTypeIdx: true, TypeIdx: uint32(v)}, nil
}

func decodeExpr(r *binReader) ([]Instr, error) {
	var instrs []Instr
	type openFrame struct {
		opcode byte
		pc     int
		elsePC int
	}
	stack := []openFrame{{opcode: 0x00, pc: -1, elsePC: -1}} // synthetic function/expr root

	for {
		op, err := r.readByte()
		if err != nil {
			return nil, errors.New("malformed: END opcode expected")
		}
		ins := Instr{Opcode: op, ElsePC: -1, MatchPC: -1}
		pc := len(instrs)

		switch op {
		case OpUnreachable, OpNop, OpReturn, OpDrop, OpSelect,
			OpI32Eqz, OpI32Eq, OpI32Ne, OpI32LtS, OpI32LtU, OpI32GtS, OpI32GtU, OpI32LeS, OpI32LeU, OpI32GeS, OpI32GeU,
			OpI64Eqz, OpI64Eq, OpI64Ne, OpI64LtS, OpI64LtU, OpI64GtS, OpI64GtU, OpI64LeS, OpI64LeU, OpI64GeS, OpI64GeU,
			OpF32Eq, OpF32Ne, OpF32Lt, OpF32Gt, OpF32Le, OpF32Ge,
			OpF64Eq, OpF64Ne, OpF64Lt, OpF64Gt, OpF64Le, OpF64Ge,
			OpI32Clz, OpI32Ctz, OpI32Popcnt, OpI32Add, OpI32Sub, OpI32Mul, OpI32DivS, OpI32DivU, OpI32RemS, OpI32RemU,
			OpI32And, OpI32Or, OpI32Xor, OpI32Shl, OpI32ShrS, OpI32ShrU, OpI32Rotl, OpI32Rotr,
			OpI64Clz, OpI64Ctz, OpI64Popcnt, OpI64Add, OpI64Sub, OpI64Mul, OpI64DivS, OpI64DivU, OpI64RemS, OpI64RemU,
			OpI64And, OpI64Or, OpI64Xor, OpI64Shl, OpI64ShrS, OpI64ShrU, OpI64Rotl, OpI64Rotr,
			OpF32Abs, OpF32Neg, OpF32Ceil, OpF32Floor, OpF32Trunc, OpF32Nearest, OpF32Sqrt, OpF32Add, OpF32Sub, OpF32Mul, OpF32Div, OpF32Min, OpF32Max, OpF32Copysign,
			OpF64Abs, OpF64Neg, OpF64Ceil, OpF64Floor, OpF64Trunc, OpF64Nearest, OpF64Sqrt, OpF64Add, OpF64Sub, OpF64Mul, OpF64Div, OpF64Min, OpF64Max, OpF64Copysign,
			OpI32WrapI64, OpI32TruncF32S, OpI32TruncF32U, OpI32TruncF64S, OpI32TruncF64U,
			OpI64ExtendI32S, OpI64ExtendI32U, OpI64TruncF32S, OpI64TruncF32U, OpI64TruncF64S, OpI64TruncF64U,
			OpF32ConvertI32S, OpF32ConvertI32U, OpF32ConvertI64S, OpF32ConvertI64U, OpF32DemoteF64,
			OpF64ConvertI32S, OpF64ConvertI32U, OpF64ConvertI64S, OpF64ConvertI64U, OpF64PromoteF32,
			OpI32ReinterpretF32, OpI64ReinterpretF64, OpF32ReinterpretI32, OpF64ReinterpretI64:
			// no immediates

		case OpBlock, OpLoop, OpIf:
			bt, err := decodeBlockType(r)
			if err != nil {
				return nil, err
			}
			ins.Block = bt
			stack = append(stack, openFrame{opcode: op, pc: pc, elsePC: -1})

		case OpElse:
			top := &stack[len(stack)-1]
			if top.opcode != OpIf || top.elsePC != -1 {
				return nil, errors.New("malformed: unexpected else")
			}
			top.elsePC = pc
			instrs[top.pc].ElsePC = pc

		case OpEnd:
			instrs = append(instrs, ins)
			top := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if top.pc >= 0 {
				instrs[top.pc].MatchPC = pc
				if top.elsePC >= 0 {
					instrs[top.elsePC].MatchPC = pc
				}
			}
			if len(stack) == 0 {
				return instrs, nil
			}
			continue

		case OpBr, OpBrIf, OpCall, OpLocalGet, OpLocalSet, OpLocalTee, OpGlobalGet, OpGlobalSet:
			v, err := r.readU32LEB()
			if err != nil {
				return nil, err
			}
			ins.U32A = v

		case OpBrTable:
			cnt, err := r.readU32LEB()
			if err != nil || int(cnt) > r.rem() {
				return nil, errors.New("malformed: bad br_table count")
			}
			targets := make([]uint32, cnt+1)
			for i := uint32(0); i <= cnt; i++ {
				t, err := r.readU32LEB()
				if err != nil {
					return nil, err
				}
				targets[i] = t
			}
			ins.Targets = targets

		case OpCallIndir:
			tidx, err := r.readU32LEB()
			if err != nil {
				return nil, err
			}
			tbl, err := r.readByte()
			if err != nil || tbl != 0x00 {
				return nil, errors.New("malformed: zero byte expected after call_indirect")
			}
			ins.U32A = tidx

		case OpMemorySize, OpMemoryGrow:
			z, err := r.readByte()
			if err != nil || z != 0x00 {
				return nil, errors.New("malformed: zero byte expected after memory op")
			}

		case OpI32Load, OpI64Load, OpF32Load, OpF64Load,
			OpI32Load8S, OpI32Load8U, OpI32Load16S, OpI32Load16U,
			OpI64Load8S, OpI64Load8U, OpI64Load16S, OpI64Load16U, OpI64Load32S, OpI64Load32U,
			OpI32Store, OpI64Store, OpF32Store, OpF64Store,
			OpI32Store8, OpI32Store16, OpI64Store8, OpI64Store16, OpI64Store32:
			align, err := r.readU32LEB()
			if err != nil {
				return nil, err
			}
			off, err := r.readU32LEB()
			if err != nil {
				return nil, err
			}
			ins.U32A = align
			ins.U32B = off

		case OpI32Const:
			v, err := r.readS32LEB()
			if err != nil {
				return nil, err
			}
			ins.I32 = v

		case OpI64Const:
			v, err := r.readS64LEB()
			if err != nil {
				return nil, err
			}
			ins.I64 = v

		case OpF32Const:
			v, err := r.readU32Raw()
			if err != nil {
				return nil, err
			}
			ins.F32 = v

		case OpF64Const:
			v, err := r.readU64Raw()
			if err != nil {
				return nil, err
			}
			ins.F64 = v

		default:
			return nil, errors.New("malformed: illegal opcode")
		}

		instrs = append(instrs, ins)
	}
}
