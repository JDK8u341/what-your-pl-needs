package rv32x

import (
	"errors"
	"fmt"
	"io"
)

func readU16LE(b []byte) uint16 {
	return uint16(b[0]) | (uint16(b[1]) << 8)
}

func readU32LE(b []byte) uint32 {
	return uint32(b[0]) | (uint32(b[1]) << 8) | (uint32(b[2]) << 16) | (uint32(b[3]) << 24)
}

func writeU16LE(b []byte, v uint16) {
	b[0] = byte(v)
	b[1] = byte(v >> 8)
}

func writeU32LE(b []byte, v uint32) {
	b[0] = byte(v)
	b[1] = byte(v >> 8)
	b[2] = byte(v >> 16)
	b[3] = byte(v >> 24)
}

// VM represents a RISC-V RV32IM user-mode virtual machine.
type VM struct {
	Regs      [32]uint32
	PC        uint32
	RAM       []byte
	Steps     uint64
	Halted    bool
	ExitCode  int
	RiscvTest bool
	Stdout    io.Writer
	Stderr    io.Writer
	mtvec     uint32
	mscratch  uint32
}

// NewVM allocates a VM with memBytes bytes of flat virtual RAM.
func NewVM(memBytes int, stdout, stderr io.Writer) *VM {
	if memBytes < 4096 {
		memBytes = 16 * 1024 * 1024
	}
	return &VM{
		RAM:    make([]byte, memBytes),
		Stdout: stdout,
		Stderr: stderr,
	}
}

// LoadELF32 validates and loads an ELF32 little-endian RISC-V executable into VM RAM.
func (vm *VM) LoadELF32(elf []byte) error {
	if len(elf) < 52 {
		return errors.New("rv32x: truncated ELF32 header")
	}
	if elf[0] != 0x7F || elf[1] != 'E' || elf[2] != 'L' || elf[3] != 'F' {
		return errors.New("rv32x: invalid ELF magic")
	}
	if elf[4] != 1 {
		return fmt.Errorf("rv32x: expected ELF32 (EI_CLASS=1), got %d", elf[4])
	}
	if elf[5] != 1 {
		return fmt.Errorf("rv32x: expected little-endian (EI_DATA=1), got %d", elf[5])
	}
	eMachine := readU16LE(elf[18:20])
	if eMachine != 243 {
		return fmt.Errorf("rv32x: expected RISC-V (e_machine=243), got %d", eMachine)
	}
	eEntry := readU32LE(elf[24:28])
	ePhoff := readU32LE(elf[28:32])
	ePhentsize := readU16LE(elf[42:44])
	ePhnum := readU16LE(elf[44:46])

	if ePhnum > 0 {
		if ePhentsize < 32 {
			return errors.New("rv32x: invalid e_phentsize")
		}
		phTotal := uint64(ePhnum) * uint64(ePhentsize)
		if uint64(ePhoff) > uint64(len(elf)) || phTotal > uint64(len(elf))-uint64(ePhoff) {
			return errors.New("rv32x: program header table out of bounds")
		}
	}

	for i := uint16(0); i < ePhnum; i++ {
		off := uint64(ePhoff) + uint64(i)*uint64(ePhentsize)
		ph := elf[off : off+32]
		pType := readU32LE(ph[0:4])
		if pType != 1 { // PT_LOAD
			continue
		}
		pOffset := readU32LE(ph[4:8])
		pVaddr := readU32LE(ph[8:12])
		pFilesz := readU32LE(ph[16:20])
		pMemsz := readU32LE(ph[20:24])
		if pMemsz < pFilesz {
			return errors.New("rv32x: PT_LOAD p_memsz < p_filesz")
		}
		if uint64(pOffset) > uint64(len(elf)) || uint64(pFilesz) > uint64(len(elf))-uint64(pOffset) {
			return errors.New("rv32x: PT_LOAD segment out of file bounds")
		}
		if uint64(pVaddr) > uint64(len(vm.RAM)) || uint64(pMemsz) > uint64(len(vm.RAM))-uint64(pVaddr) {
			return fmt.Errorf("rv32x: PT_LOAD segment [0x%x..0x%x) exceeds RAM (%d bytes)", pVaddr, uint64(pVaddr)+uint64(pMemsz), len(vm.RAM))
		}
		copy(vm.RAM[pVaddr:pVaddr+pFilesz], elf[pOffset:pOffset+pFilesz])
		for z := uint64(pVaddr) + uint64(pFilesz); z < uint64(pVaddr)+uint64(pMemsz); z++ {
			vm.RAM[z] = 0
		}
	}

	vm.PC = eEntry
	for i := range vm.Regs {
		vm.Regs[i] = 0
	}
	vm.Regs[2] = uint32(len(vm.RAM) - 16) // sp
	vm.Steps = 0
	vm.Halted = false
	vm.ExitCode = 0
	return nil
}

func (vm *VM) checkRange(addr, size uint32) bool {
	return uint64(addr) <= uint64(len(vm.RAM)) && uint64(size) <= uint64(len(vm.RAM))-uint64(addr)
}

// Step executes a single RV32IM instruction at vm.PC.
func (vm *VM) Step() error {
	if vm.Halted {
		return nil
	}
	if (vm.PC&3) != 0 || !vm.checkRange(vm.PC, 4) {
		return fmt.Errorf("instruction fetch fault at pc=0x%08x", vm.PC)
	}
	inst := readU32LE(vm.RAM[vm.PC : vm.PC+4])
	d, ok := DecodeInst(inst)
	if !ok {
		return fmt.Errorf("illegal instruction 0x%08x at pc=0x%08x", inst, vm.PC)
	}

	vm.Steps++
	nextPC := vm.PC + 4

	switch d.Opcode {
	case 0x37: // LUI
		if d.Rd != 0 {
			vm.Regs[d.Rd] = uint32(d.Imm)
		}
	case 0x17: // AUIPC
		if d.Rd != 0 {
			vm.Regs[d.Rd] = uint32(int32(vm.PC) + d.Imm)
		}
	case 0x6F: // JAL
		if d.Rd != 0 {
			vm.Regs[d.Rd] = nextPC
		}
		nextPC = uint32(int32(vm.PC) + d.Imm)
	case 0x67: // JALR
		t := uint32(int32(vm.Regs[d.Rs1])+d.Imm) &^ uint32(1)
		if d.Rd != 0 {
			vm.Regs[d.Rd] = nextPC
		}
		nextPC = t
	case 0x63: // Branches
		a := vm.Regs[d.Rs1]
		b := vm.Regs[d.Rs2]
		take := false
		switch d.Funct3 {
		case 0:
			take = a == b
		case 1:
			take = a != b
		case 4:
			take = int32(a) < int32(b)
		case 5:
			take = int32(a) >= int32(b)
		case 6:
			take = a < b
		case 7:
			take = a >= b
		}
		if take {
			nextPC = uint32(int32(vm.PC) + d.Imm)
		}
	case 0x03: // Loads
		addr := uint32(int32(vm.Regs[d.Rs1]) + d.Imm)
		var val uint32
		switch d.Funct3 {
		case 0: // LB
			if !vm.checkRange(addr, 1) {
				return fmt.Errorf("load byte OOB at 0x%08x", addr)
			}
			val = uint32(int32(int8(vm.RAM[addr])))
		case 1: // LH
			if !vm.checkRange(addr, 2) {
				return fmt.Errorf("load half OOB at 0x%08x", addr)
			}
			val = uint32(int32(int16(readU16LE(vm.RAM[addr : addr+2]))))
		case 2: // LW
			if !vm.checkRange(addr, 4) {
				return fmt.Errorf("load word OOB at 0x%08x", addr)
			}
			val = readU32LE(vm.RAM[addr : addr+4])
		case 4: // LBU
			if !vm.checkRange(addr, 1) {
				return fmt.Errorf("load ubyte OOB at 0x%08x", addr)
			}
			val = uint32(vm.RAM[addr])
		case 5: // LHU
			if !vm.checkRange(addr, 2) {
				return fmt.Errorf("load uhalf OOB at 0x%08x", addr)
			}
			val = uint32(readU16LE(vm.RAM[addr : addr+2]))
		}
		if d.Rd != 0 {
			vm.Regs[d.Rd] = val
		}
	case 0x23: // Stores
		addr := uint32(int32(vm.Regs[d.Rs1]) + d.Imm)
		v := vm.Regs[d.Rs2]
		switch d.Funct3 {
		case 0: // SB
			if !vm.checkRange(addr, 1) {
				return fmt.Errorf("store byte OOB at 0x%08x", addr)
			}
			vm.RAM[addr] = byte(v)
		case 1: // SH
			if !vm.checkRange(addr, 2) {
				return fmt.Errorf("store half OOB at 0x%08x", addr)
			}
			writeU16LE(vm.RAM[addr:addr+2], uint16(v))
		case 2: // SW
			if !vm.checkRange(addr, 4) {
				return fmt.Errorf("store word OOB at 0x%08x", addr)
			}
			writeU32LE(vm.RAM[addr:addr+4], v)
		}
	case 0x13: // OP-IMM
		rs1 := vm.Regs[d.Rs1]
		imm := uint32(d.Imm)
		var res uint32
		switch d.Funct3 {
		case 0:
			res = rs1 + imm
		case 2:
			if int32(rs1) < d.Imm {
				res = 1
			}
		case 3:
			if rs1 < imm {
				res = 1
			}
		case 4:
			res = rs1 ^ imm
		case 6:
			res = rs1 | imm
		case 7:
			res = rs1 & imm
		case 1:
			res = rs1 << (d.Rs2 & 0x1F)
		case 5:
			sh := d.Rs2 & 0x1F
			if d.Funct7 == 0x20 {
				res = uint32(int32(rs1) >> sh)
			} else {
				res = rs1 >> sh
			}
		}
		if d.Rd != 0 {
			vm.Regs[d.Rd] = res
		}
	case 0x33: // OP / M-ext
		a := vm.Regs[d.Rs1]
		b := vm.Regs[d.Rs2]
		var res uint32
		if d.Funct7 == 0x01 {
			res = execMulDiv(d.Funct3, a, b)
		} else {
			switch d.Funct3 {
			case 0:
				if d.Funct7 == 0x20 {
					res = a - b
				} else {
					res = a + b
				}
			case 1:
				res = a << (b & 0x1F)
			case 2:
				if int32(a) < int32(b) {
					res = 1
				}
			case 3:
				if a < b {
					res = 1
				}
			case 4:
				res = a ^ b
			case 5:
				sh := b & 0x1F
				if d.Funct7 == 0x20 {
					res = uint32(int32(a) >> sh)
				} else {
					res = a >> sh
				}
			case 6:
				res = a | b
			case 7:
				res = a & b
			}
		}
		if d.Rd != 0 {
			vm.Regs[d.Rd] = res
		}
	case 0x0F: // FENCE
	case 0x73:
		switch d.Mnemonic {
		case "ecall":
			if err := vm.handleECall(); err != nil {
				return err
			}
		case "ebreak":
			vm.Halted = true
			vm.ExitCode = 0
		case "mret":
			// Minimal support
		default:
			// Minimal CSR read/write (mhartid=0, mtvec, mscratch)
			csr := uint32(d.Imm) & 0xFFF
			old := uint32(0)
			switch csr {
			case 0x305:
				old = vm.mtvec
			case 0x340:
				old = vm.mscratch
			}
			var src uint32
			if d.Funct3 >= 5 {
				src = d.Rs1
			} else {
				src = vm.Regs[d.Rs1]
			}
			newVal := old
			switch d.Funct3 {
			case 1, 5:
				newVal = src
			case 2, 6:
				newVal = old | src
			case 3, 7:
				newVal = old &^ src
			}
			switch csr {
			case 0x305:
				vm.mtvec = newVal
			case 0x340:
				vm.mscratch = newVal
			}
			if d.Rd != 0 {
				vm.Regs[d.Rd] = old
			}
		}
	}

	vm.Regs[0] = 0
	if !vm.Halted {
		vm.PC = nextPC
	}
	return nil
}

func execMulDiv(funct3 uint32, rs1, rs2 uint32) uint32 {
	switch funct3 {
	case 0: // MUL
		return uint32(int32(rs1) * int32(rs2))
	case 1: // MULH (signed x signed upper 32)
		prod := int64(int32(rs1)) * int64(int32(rs2))
		return uint32(uint64(prod) >> 32)
	case 2: // MULHSU (signed x unsigned upper 32)
		prod := int64(int32(rs1)) * int64(uint64(rs2))
		return uint32(uint64(prod) >> 32)
	case 3: // MULHU (unsigned x unsigned upper 32)
		prod := uint64(rs1) * uint64(rs2)
		return uint32(prod >> 32)
	case 4: // DIV (signed)
		a := int32(rs1)
		b := int32(rs2)
		if b == 0 {
			return 0xFFFFFFFF
		}
		if a == -2147483648 && b == -1 {
			return uint32(a)
		}
		return uint32(a / b)
	case 5: // DIVU (unsigned)
		if rs2 == 0 {
			return 0xFFFFFFFF
		}
		return rs1 / rs2
	case 6: // REM (signed)
		a := int32(rs1)
		b := int32(rs2)
		if b == 0 {
			return rs1
		}
		if a == -2147483648 && b == -1 {
			return 0
		}
		return uint32(a % b)
	case 7: // REMU (unsigned)
		if rs2 == 0 {
			return rs1
		}
		return rs1 % rs2
	default:
		return 0
	}
}

func (vm *VM) handleECall() error {
	a7 := vm.Regs[17]
	switch a7 {
	case 64: // SYS_write(fd=a0, buf=a1, count=a2)
		fd := vm.Regs[10]
		bufAddr := vm.Regs[11]
		cnt := vm.Regs[12]
		if !vm.checkRange(bufAddr, cnt) {
			return fmt.Errorf("SYS_write OOB [0x%08x..+0x%x)", bufAddr, cnt)
		}
		data := vm.RAM[bufAddr : bufAddr+cnt]
		var w io.Writer
		if fd == 1 {
			w = vm.Stdout
		} else if fd == 2 {
			w = vm.Stderr
		}
		if w != nil {
			n, err := w.Write(data)
			if err != nil {
				vm.Regs[10] = 0xFFFFFFFF
				return err
			}
			vm.Regs[10] = uint32(n)
		} else {
			vm.Regs[10] = 0xFFFFFFFF
		}
		return nil

	case 93: // SYS_exit(code=a0)
		code := int(vm.Regs[10] & 0xFF)
		if vm.RiscvTest {
			gp := vm.Regs[3]
			if gp == 1 {
				code = 0
			} else {
				code = int((gp >> 1) & 0xFF)
				if code == 0 {
					code = 1
				}
			}
		}
		vm.ExitCode = code
		vm.Halted = true
		return nil

	default:
		return fmt.Errorf("unsupported ecall a7=%d", a7)
	}
}

// Run executes until halt or maxSteps exceeded.
func (vm *VM) Run(maxSteps uint64) error {
	for !vm.Halted {
		if maxSteps > 0 && vm.Steps >= maxSteps {
			return fmt.Errorf("max-steps limit %d exceeded at pc=0x%08x", maxSteps, vm.PC)
		}
		if err := vm.Step(); err != nil {
			return err
		}
	}
	return nil
}
