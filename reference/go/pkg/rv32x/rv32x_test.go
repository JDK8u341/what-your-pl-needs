package rv32x

import (
	"bytes"
	"testing"
)

func buildTestELF32(code []uint32, data []byte) []byte {
	const entry = 0x10000
	const dataAddr = 0x20000
	var codeBytes []byte
	for _, w := range code {
		var b [4]byte
		writeU32LE(b[:], w)
		codeBytes = append(codeBytes, b[:]...)
	}

	ehdrSize := 52
	phdrSize := 32 * 2
	codeOff := uint32(ehdrSize + phdrSize)
	dataOff := codeOff + uint32(len(codeBytes))
	total := int(dataOff) + len(data)
	elf := make([]byte, total)

	// ELF32 header
	copy(elf[0:4], "\x7fELF")
	elf[4] = 1 // ELFCLASS32
	elf[5] = 1 // ELFDATA2LSB
	elf[6] = 1 // EV_CURRENT
	writeU16LE(elf[16:18], 2)     // ET_EXEC
	writeU16LE(elf[18:20], 243)   // EM_RISCV
	writeU32LE(elf[20:24], 1)     // EV_CURRENT
	writeU32LE(elf[24:28], entry) // e_entry
	writeU32LE(elf[28:32], 52)    // e_phoff
	writeU16LE(elf[40:42], 52)    // e_ehsize
	writeU16LE(elf[42:44], 32)    // e_phentsize
	writeU16LE(elf[44:46], 2)     // e_phnum

	// PT_LOAD 0: code
	ph0 := elf[52 : 52+32]
	writeU32LE(ph0[0:4], 1)
	writeU32LE(ph0[4:8], codeOff)
	writeU32LE(ph0[8:12], entry)
	writeU32LE(ph0[12:16], entry)
	writeU32LE(ph0[16:20], uint32(len(codeBytes)))
	writeU32LE(ph0[20:24], uint32(len(codeBytes)))
	writeU32LE(ph0[24:28], 5) // PF_R|PF_X
	writeU32LE(ph0[28:32], 4096)

	// PT_LOAD 1: data
	ph1 := elf[52+32 : 52+64]
	writeU32LE(ph1[0:4], 1)
	writeU32LE(ph1[4:8], dataOff)
	writeU32LE(ph1[8:12], dataAddr)
	writeU32LE(ph1[12:16], dataAddr)
	writeU32LE(ph1[16:20], uint32(len(data)))
	writeU32LE(ph1[20:24], uint32(len(data)))
	writeU32LE(ph1[24:28], 6) // PF_R|PF_W
	writeU32LE(ph1[28:32], 4096)

	copy(elf[codeOff:], codeBytes)
	copy(elf[dataOff:], data)
	return elf
}

func encI(imm int32, rs1, funct3, rd, opcode uint32) uint32 {
	return (uint32(imm) << 20) | (rs1 << 15) | (funct3 << 12) | (rd << 7) | opcode
}
func encU(imm20 uint32, rd, opcode uint32) uint32 {
	return (imm20 & 0xFFFFF000) | (rd << 7) | opcode
}
func encR(funct7, rs2, rs1, funct3, rd, opcode uint32) uint32 {
	return (funct7 << 25) | (rs2 << 20) | (rs1 << 15) | (funct3 << 12) | (rd << 7) | opcode
}

func TestRV32IMHelloAndDivEdges(t *testing.T) {
	msg := []byte("Hello RV32IM!\n")
	code := []uint32{
		encI(1, 0, 0, 10, 0x13),         // addi a0, x0, 1 (fd=1)
		encU(0x20000, 11, 0x37),         // lui a1, 0x20000
		encI(int32(len(msg)), 0, 0, 12, 0x13), // addi a2, x0, len
		encI(64, 0, 0, 17, 0x13),        // addi a7, x0, 64 (SYS_write)
		0x00000073,                      // ecall
		// Test DIV(0x80000000, -1) == 0x80000000, DIV(x, 0) == -1, REM(0x80000000, -1) == 0
		encU(0x80000000, 5, 0x37),       // lui t0, 0x80000 (INT32_MIN)
		encI(-1, 0, 0, 6, 0x13),         // addi t1, x0, -1
		encR(0x01, 6, 5, 4, 7, 0x33),    // div t2, t0, t1
		encR(0x01, 6, 5, 6, 28, 0x33),   // rem t3, t0, t1
		encR(0x01, 0, 5, 4, 29, 0x33),   // div t4, t0, x0
		encI(99, 0, 0, 0, 0x13),         // addi x0, x0, 99 (x0 stays 0)
		encI(42, 0, 0, 10, 0x13),        // addi a0, x0, 42
		encI(93, 0, 0, 17, 0x13),        // addi a7, x0, 93 (SYS_exit)
		0x00000073,                      // ecall
	}
	elf := buildTestELF32(code, msg)

	var out bytes.Buffer
	vm := NewVM(1024*1024, &out, &out)
	if err := vm.LoadELF32(elf); err != nil {
		t.Fatalf("LoadELF32: %v", err)
	}
	if err := vm.Run(10000); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if out.String() != "Hello RV32IM!\n" {
		t.Fatalf("stdout = %q", out.String())
	}
	if vm.ExitCode != 42 {
		t.Fatalf("ExitCode = %d, want 42", vm.ExitCode)
	}
	if vm.Regs[0] != 0 || vm.Regs[7] != 0x80000000 || vm.Regs[28] != 0 || vm.Regs[29] != 0xFFFFFFFF {
		t.Fatalf("RV32M edge regs: x0=%x t2=%x t3=%x t4=%x", vm.Regs[0], vm.Regs[7], vm.Regs[28], vm.Regs[29])
	}
	if asm := FormatAsm(0x10000, code[0]); asm != "addi a0, zero, 1" {
		t.Fatalf("FormatAsm = %q", asm)
	}
}
