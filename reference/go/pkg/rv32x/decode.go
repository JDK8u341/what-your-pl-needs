package rv32x

import (
	"fmt"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/cborx"
)

// DecodedInst represents a decoded 32-bit RISC-V RV32IM instruction.
type DecodedInst struct {
	Word   uint32
	Opcode uint32
	Rd     uint32
	Funct3 uint32
	Rs1    uint32
	Rs2    uint32
	Funct7 uint32
	Imm    int32
	Mnemonic string
}

var abiRegNames = [32]string{
	"zero", "ra", "sp", "gp", "tp", "t0", "t1", "t2",
	"s0", "s1", "a0", "a1", "a2", "a3", "a4", "a5",
	"a6", "a7", "s2", "s3", "s4", "s5", "s6", "s7",
	"s8", "s9", "s10", "s11", "t3", "t4", "t5", "t6",
}

func regName(r uint32) string {
	if r < 32 {
		return abiRegNames[r]
	}
	return "x?"
}

func sext(val uint32, bits uint) int32 {
	shift := 32 - bits
	return int32(val<<shift) >> shift
}

func decodeImmI(inst uint32) int32 {
	return sext(inst>>20, 12)
}

func decodeImmS(inst uint32) int32 {
	raw := ((inst >> 25) << 5) | ((inst >> 7) & 0x1F)
	return sext(raw, 12)
}

func decodeImmB(inst uint32) int32 {
	b12 := (inst >> 31) & 1
	b11 := (inst >> 7) & 1
	b10_5 := (inst >> 25) & 0x3F
	b4_1 := (inst >> 8) & 0xF
	raw := (b12 << 12) | (b11 << 11) | (b10_5 << 5) | (b4_1 << 1)
	return sext(raw, 13)
}

func decodeImmU(inst uint32) int32 {
	return int32(inst & 0xFFFFF000)
}

func decodeImmJ(inst uint32) int32 {
	b20 := (inst >> 31) & 1
	b19_12 := (inst >> 12) & 0xFF
	b11 := (inst >> 20) & 1
	b10_1 := (inst >> 21) & 0x3FF
	raw := (b20 << 20) | (b19_12 << 12) | (b11 << 11) | (b10_1 << 1)
	return sext(raw, 21)
}

// DecodeInst decodes a 32-bit little-endian RV32IM instruction word.
func DecodeInst(word uint32) (DecodedInst, bool) {
	// Keep explicit DAG reference to #24 cborx.
	_ = cborx.MaxNestingDepth

	d := DecodedInst{
		Word:   word,
		Opcode: word & 0x7F,
		Rd:     (word >> 7) & 0x1F,
		Funct3: (word >> 12) & 0x7,
		Rs1:    (word >> 15) & 0x1F,
		Rs2:    (word >> 20) & 0x1F,
		Funct7: (word >> 25) & 0x7F,
	}

	switch d.Opcode {
	case 0x37:
		d.Imm = decodeImmU(word)
		d.Mnemonic = "lui"
		return d, true
	case 0x17:
		d.Imm = decodeImmU(word)
		d.Mnemonic = "auipc"
		return d, true
	case 0x6F:
		d.Imm = decodeImmJ(word)
		d.Mnemonic = "jal"
		return d, true
	case 0x67:
		if d.Funct3 != 0 {
			return d, false
		}
		d.Imm = decodeImmI(word)
		d.Mnemonic = "jalr"
		return d, true
	case 0x63:
		d.Imm = decodeImmB(word)
		switch d.Funct3 {
		case 0:
			d.Mnemonic = "beq"
		case 1:
			d.Mnemonic = "bne"
		case 4:
			d.Mnemonic = "blt"
		case 5:
			d.Mnemonic = "bge"
		case 6:
			d.Mnemonic = "bltu"
		case 7:
			d.Mnemonic = "bgeu"
		default:
			return d, false
		}
		return d, true
	case 0x03:
		d.Imm = decodeImmI(word)
		switch d.Funct3 {
		case 0:
			d.Mnemonic = "lb"
		case 1:
			d.Mnemonic = "lh"
		case 2:
			d.Mnemonic = "lw"
		case 4:
			d.Mnemonic = "lbu"
		case 5:
			d.Mnemonic = "lhu"
		default:
			return d, false
		}
		return d, true
	case 0x23:
		d.Imm = decodeImmS(word)
		switch d.Funct3 {
		case 0:
			d.Mnemonic = "sb"
		case 1:
			d.Mnemonic = "sh"
		case 2:
			d.Mnemonic = "sw"
		default:
			return d, false
		}
		return d, true
	case 0x13:
		d.Imm = decodeImmI(word)
		switch d.Funct3 {
		case 0:
			d.Mnemonic = "addi"
		case 2:
			d.Mnemonic = "slti"
		case 3:
			d.Mnemonic = "sltiu"
		case 4:
			d.Mnemonic = "xori"
		case 6:
			d.Mnemonic = "ori"
		case 7:
			d.Mnemonic = "andi"
		case 1:
			if d.Funct7 != 0 {
				return d, false
			}
			d.Imm = int32(d.Rs2)
			d.Mnemonic = "slli"
		case 5:
			d.Imm = int32(d.Rs2)
			if d.Funct7 == 0x00 {
				d.Mnemonic = "srli"
			} else if d.Funct7 == 0x20 {
				d.Mnemonic = "srai"
			} else {
				return d, false
			}
		default:
			return d, false
		}
		return d, true
	case 0x33:
		if d.Funct7 == 0x01 {
			switch d.Funct3 {
			case 0:
				d.Mnemonic = "mul"
			case 1:
				d.Mnemonic = "mulh"
			case 2:
				d.Mnemonic = "mulhsu"
			case 3:
				d.Mnemonic = "mulhu"
			case 4:
				d.Mnemonic = "div"
			case 5:
				d.Mnemonic = "divu"
			case 6:
				d.Mnemonic = "rem"
			case 7:
				d.Mnemonic = "remu"
			}
			return d, true
		}
		switch d.Funct3 {
		case 0:
			if d.Funct7 == 0x00 {
				d.Mnemonic = "add"
			} else if d.Funct7 == 0x20 {
				d.Mnemonic = "sub"
			} else {
				return d, false
			}
		case 1:
			if d.Funct7 != 0 {
				return d, false
			}
			d.Mnemonic = "sll"
		case 2:
			if d.Funct7 != 0 {
				return d, false
			}
			d.Mnemonic = "slt"
		case 3:
			if d.Funct7 != 0 {
				return d, false
			}
			d.Mnemonic = "sltu"
		case 4:
			if d.Funct7 != 0 {
				return d, false
			}
			d.Mnemonic = "xor"
		case 5:
			if d.Funct7 == 0x00 {
				d.Mnemonic = "srl"
			} else if d.Funct7 == 0x20 {
				d.Mnemonic = "sra"
			} else {
				return d, false
			}
		case 6:
			if d.Funct7 != 0 {
				return d, false
			}
			d.Mnemonic = "or"
		case 7:
			if d.Funct7 != 0 {
				return d, false
			}
			d.Mnemonic = "and"
		default:
			return d, false
		}
		return d, true
	case 0x0F:
		if d.Funct3 == 0 || d.Funct3 == 1 {
			d.Mnemonic = "fence"
			return d, true
		}
		return d, false
	case 0x73:
		if word == 0x00000073 {
			d.Mnemonic = "ecall"
			return d, true
		}
		if word == 0x00100073 {
			d.Mnemonic = "ebreak"
			return d, true
		}
		if word == 0x30200073 {
			d.Mnemonic = "mret"
			return d, true
		}
		if d.Funct3 >= 1 && d.Funct3 <= 7 && d.Funct3 != 4 {
			d.Imm = int32(word >> 20)
			switch d.Funct3 {
			case 1:
				d.Mnemonic = "csrrw"
			case 2:
				d.Mnemonic = "csrrs"
			case 3:
				d.Mnemonic = "csrrc"
			case 5:
				d.Mnemonic = "csrrwi"
			case 6:
				d.Mnemonic = "csrrsi"
			case 7:
				d.Mnemonic = "csrrci"
			}
			return d, true
		}
		return d, false
	}
	return d, false
}

// FormatAsm disassembles a 32-bit RV32IM instruction at pc into human-readable assembly.
func FormatAsm(pc uint32, word uint32) string {
	d, ok := DecodeInst(word)
	if !ok {
		return fmt.Sprintf(".word 0x%08x", word)
	}
	switch d.Opcode {
	case 0x37, 0x17:
		return fmt.Sprintf("%s %s, 0x%x", d.Mnemonic, regName(d.Rd), uint32(d.Imm)>>12)
	case 0x6F:
		target := uint32(int32(pc) + d.Imm)
		return fmt.Sprintf("%s %s, 0x%x", d.Mnemonic, regName(d.Rd), target)
	case 0x67:
		return fmt.Sprintf("%s %s, %d(%s)", d.Mnemonic, regName(d.Rd), d.Imm, regName(d.Rs1))
	case 0x63:
		target := uint32(int32(pc) + d.Imm)
		return fmt.Sprintf("%s %s, %s, 0x%x", d.Mnemonic, regName(d.Rs1), regName(d.Rs2), target)
	case 0x03:
		return fmt.Sprintf("%s %s, %d(%s)", d.Mnemonic, regName(d.Rd), d.Imm, regName(d.Rs1))
	case 0x23:
		return fmt.Sprintf("%s %s, %d(%s)", d.Mnemonic, regName(d.Rs2), d.Imm, regName(d.Rs1))
	case 0x13:
		return fmt.Sprintf("%s %s, %s, %d", d.Mnemonic, regName(d.Rd), regName(d.Rs1), d.Imm)
	case 0x33:
		return fmt.Sprintf("%s %s, %s, %s", d.Mnemonic, regName(d.Rd), regName(d.Rs1), regName(d.Rs2))
	case 0x0F:
		return "fence"
	case 0x73:
		if d.Mnemonic == "ecall" || d.Mnemonic == "ebreak" || d.Mnemonic == "mret" {
			return d.Mnemonic
		}
		return fmt.Sprintf("%s %s, 0x%x, %s", d.Mnemonic, regName(d.Rd), uint32(d.Imm), regName(d.Rs1))
	default:
		return fmt.Sprintf(".word 0x%08x", word)
	}
}
