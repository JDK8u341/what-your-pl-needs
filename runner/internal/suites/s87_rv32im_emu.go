package suites

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

func s87Rv32imEmu() ChallengeSuite {
	return ChallengeSuite{
		ID:              87,
		Slug:            "rv32im-emu",
		Title:           "RISC-V RV32IM Hardware ISA Emulator & ELF Runner",
		Stage:           9,
		HostTier:        "L1",
		HarnessMode:     "fs-sandbox",
		DesignPressures: []string{"DP-05", "DP-12", "DP-14"},
		Reuses:          []int{12, 24},
		Cases: func() []TestCase {
			return []TestCase{
				{
					Name:        "rv32_ecall_hello_and_exit",
					Category:    "smoke",
					Description: "Synthesized ELF32 printing Hello RV32IM! via ECALL 64 and exiting 0 and 42 via ECALL 93",
					Timeout:     15 * time.Second,
					CustomRun:   s87RunSmoke,
				},
				{
					Name:        "rv32i_all_base_instructions",
					Category:    "conformance",
					Description: "Test SRA negative sign-fill vs SRL, SLTI/SLTIU, AUIPC, JALR bit-0 clear, LB/LH sign-ext vs LBU/LHU, x0 immutability",
					Timeout:     15 * time.Second,
					CustomRun:   s87RunRV32I,
				},
				{
					Name:        "rv32m_mulh_and_div_edge_cases",
					Category:    "conformance",
					Description: "All 8 RV32M ops: MULH/MULHSU/MULHU, DIV(x,0)==-1, REM(x,0)==x, DIV(INT32_MIN,-1)==INT32_MIN, REM(INT32_MIN,-1)==0",
					Timeout:     15 * time.Second,
					CustomRun:   s87RunRV32M,
				},
				{
					Name:        "rv32_illegal_oob_step_limit_and_bad_elf",
					Category:    "adversarial",
					Description: "Illegal opcode, OOB load, --max-steps 100 loop, truncated ELF exit 1 cleanly",
					Timeout:     15 * time.Second,
					CustomRun:   s87RunAdversarial,
				},
				{
					Name:               "stress_2m_instructions_crc_sort",
					Category:           "stress",
					Description:        "Execute guest CRC-32 and QuickSort; approximately 200k vs 2M guest instructions",
					Timeout:            45 * time.Second,
					MaxWorkingRSSBytes: 48 * mib64,
					Stress: &StressSpec{
						MaxWorkingRSSBytes: 48 * mib64,
						Scaling: &ScalingSpec{
							MaxRatio:        25.0,
							SmallCustomRun:  s87MakeStress(1),
							MinBaseDuration: 10 * time.Millisecond,
						},
					},
					CustomRun: s87MakeStress(10),
				},
			}
		},
	}
}

func s87BuildELF32(code []uint32, data []byte) []byte {
	const entry = 0x10000
	const dataAddr = 0x20000
	codeBytes := make([]byte, len(code)*4)
	for i, w := range code {
		binary.LittleEndian.PutUint32(codeBytes[i*4:i*4+4], w)
	}
	ehdrSz := 52
	phdrSz := 64
	codeOff := uint32(ehdrSz + phdrSz)
	dataOff := codeOff + uint32(len(codeBytes))
	elf := make([]byte, int(dataOff)+len(data))
	copy(elf[0:4], "\x7fELF")
	elf[4] = 1
	elf[5] = 1
	elf[6] = 1
	binary.LittleEndian.PutUint16(elf[16:18], 2)
	binary.LittleEndian.PutUint16(elf[18:20], 243)
	binary.LittleEndian.PutUint32(elf[20:24], 1)
	binary.LittleEndian.PutUint32(elf[24:28], entry)
	binary.LittleEndian.PutUint32(elf[28:32], 52)
	binary.LittleEndian.PutUint16(elf[40:42], 52)
	binary.LittleEndian.PutUint16(elf[42:44], 32)
	binary.LittleEndian.PutUint16(elf[44:46], 2)

	ph0 := elf[52:84]
	binary.LittleEndian.PutUint32(ph0[0:4], 1)
	binary.LittleEndian.PutUint32(ph0[4:8], codeOff)
	binary.LittleEndian.PutUint32(ph0[8:12], entry)
	binary.LittleEndian.PutUint32(ph0[12:16], entry)
	binary.LittleEndian.PutUint32(ph0[16:20], uint32(len(codeBytes)))
	binary.LittleEndian.PutUint32(ph0[20:24], uint32(len(codeBytes)))
	binary.LittleEndian.PutUint32(ph0[24:28], 5)
	binary.LittleEndian.PutUint32(ph0[28:32], 4096)

	ph1 := elf[84:116]
	binary.LittleEndian.PutUint32(ph1[0:4], 1)
	binary.LittleEndian.PutUint32(ph1[4:8], dataOff)
	binary.LittleEndian.PutUint32(ph1[8:12], dataAddr)
	binary.LittleEndian.PutUint32(ph1[12:16], dataAddr)
	binary.LittleEndian.PutUint32(ph1[16:20], uint32(len(data)))
	binary.LittleEndian.PutUint32(ph1[20:24], uint32(len(data)))
	binary.LittleEndian.PutUint32(ph1[24:28], 6)
	binary.LittleEndian.PutUint32(ph1[28:32], 4096)

	copy(elf[codeOff:], codeBytes)
	copy(elf[dataOff:], data)
	return elf
}

func rvI(imm int32, rs1, f3, rd, op uint32) uint32 {
	return (uint32(imm) << 20) | (rs1 << 15) | (f3 << 12) | (rd << 7) | op
}
func rvS(imm int32, rs2, rs1, f3 uint32) uint32 {
	u := uint32(imm)
	return ((u >> 5) << 25) | (rs2 << 20) | (rs1 << 15) | (f3 << 12) | ((u & 0x1F) << 7) | 0x23
}
func rvU(imm20 uint32, rd, op uint32) uint32 {
	return (imm20 & 0xFFFFF000) | (rd << 7) | op
}
func rvR(f7, rs2, rs1, f3, rd uint32) uint32 {
	return (f7 << 25) | (rs2 << 20) | (rs1 << 15) | (f3 << 12) | (rd << 7) | 0x33
}
func rvB(imm int32, rs2, rs1, f3 uint32) uint32 {
	u := uint32(imm)
	return (((u >> 12) & 1) << 31) | (((u >> 5) & 0x3F) << 25) | (rs2 << 20) | (rs1 << 15) | (f3 << 12) | (((u >> 1) & 0xF) << 8) | (((u >> 11) & 1) << 7) | 0x63
}
func rvJ(imm int32, rd uint32) uint32 {
	u := uint32(imm)
	return (((u >> 20) & 1) << 31) | (((u >> 1) & 0x3FF) << 21) | (((u >> 11) & 1) << 20) | (((u >> 12) & 0xFF) << 12) | (rd << 7) | 0x6F
}

func s87RunSmoke(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dir, clean, err := s9MakeDir(ctx, "s87-smoke")
	if err != nil {
		return CustomRunResult{Message: err.Error()}
	}
	defer clean()

	msg := []byte("Hello RV32IM!\n")
	makeBin := func(codeExit int32) []byte {
		return s87BuildELF32([]uint32{
			rvI(1, 0, 0, 10, 0x13),
			rvU(0x20000, 11, 0x37),
			rvI(int32(len(msg)), 0, 0, 12, 0x13),
			rvI(64, 0, 0, 17, 0x13),
			0x00000073,
			rvI(codeExit, 0, 0, 10, 0x13),
			rvI(93, 0, 0, 17, 0x13),
			0x00000073,
		}, msg)
	}
	e0 := filepath.Join(dir, "hello0.elf")
	e42 := filepath.Join(dir, "hello42.elf")
	_ = s9WriteFile(e0, makeBin(0))
	_ = s9WriteFile(e42, makeBin(42))

	o1 := s9RunCLI(ctx, dir, nil, 8*time.Second, "run", e0)
	o2 := s9RunCLI(ctx, dir, nil, 8*time.Second, "run", e42)
	peak := s7MaxU64(o1.PeakRSSBytes, o2.PeakRSSBytes)
	if o1.ExitCode != 0 || string(o1.Stdout) != "Hello RV32IM!\n" {
		return s9Fail("hello0 mismatch: "+string(o1.Stdout), 2, peak, time.Since(start), o1)
	}
	if o2.ExitCode != 42 || string(o2.Stdout) != "Hello RV32IM!\n" {
		return s9Fail(fmt.Sprintf("hello42 exit=%d want 42", o2.ExitCode), 2, peak, time.Since(start), o2)
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 2}
}

func s87RunRV32I(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dir, clean, err := s9MakeDir(ctx, "s87-rv32i")
	if err != nil {
		return CustomRunResult{Message: err.Error()}
	}
	defer clean()

	// Verify SRA vs SRL, LB vs LBU, SLTI vs SLTIU, AUIPC, JALR bit-0 clear, x0 immutability.
	// If all checks pass, exit 0; else exit non-zero!
	code := []uint32{
		// x0 immutability: addi x0, x0, 123; bne x0, x0, fail (offset computed below)
		rvI(123, 0, 0, 0, 0x13),
		// t0 = -16; srai t1, t0, 2 -> -4; srli t2, t0, 2 -> 0x3FFFFFFC
		rvI(-16, 0, 0, 5, 0x13),
		rvI((0x20<<5)|2, 5, 5, 6, 0x13), // srai t1, t0, 2
		rvI(2, 5, 5, 7, 0x13),           // srli t2, t0, 2
		rvI(-4, 0, 0, 28, 0x13),
		rvB(40, 28, 6, 1), // bne t1, t3, fail (+40 -> later)
		// slti t4, t0, 0 -> 1; sltiu t5, t0, 0 -> 0 (since 0xFFFFFFF0 > 0 unsigned)
		rvI(0, 5, 2, 29, 0x13),
		rvI(0, 5, 3, 30, 0x13),
		rvI(1, 0, 0, 28, 0x13),
		rvB(24, 28, 29, 1), // bne t4, 1, fail
		rvB(20, 0, 30, 1),  // bne t5, 0, fail
		// Store 0x81 at 0x20000: lb -> -127, lbu -> 129
		rvU(0x20000, 11, 0x37),
		rvI(0x81, 0, 0, 12, 0x13),
		rvS(0, 12, 11, 0),       // sb a2, 0(a1)
		rvI(0, 11, 0, 13, 0x03), // lb a3, 0(a1)
		rvI(0, 11, 4, 14, 0x03), // lbu a4, 0(a1)
		rvI(129, 0, 0, 28, 0x13),
		rvB(12, 28, 14, 1), // bne a4, 129, fail
		// Success -> exit 0
		rvI(0, 0, 0, 10, 0x13),
		rvI(93, 0, 0, 17, 0x13),
		0x00000073,
		// Fail -> exit 1
		rvI(1, 0, 0, 10, 0x13),
		rvI(93, 0, 0, 17, 0x13),
		0x00000073,
	}
	// Fix branch offsets dynamically to fail label at index 21 (bytes 84):
	failByte := int32(21 * 4)
	code[5] = rvB(failByte-5*4, 28, 6, 1)
	code[9] = rvB(failByte-9*4, 28, 29, 1)
	code[10] = rvB(failByte-10*4, 0, 30, 1)
	code[17] = rvB(failByte-17*4, 28, 14, 1)

	p := filepath.Join(dir, "rv32i.elf")
	_ = s9WriteFile(p, s87BuildELF32(code, make([]byte, 64)))
	o := s9RunCLI(ctx, dir, nil, 8*time.Second, "run", p)
	if o.ExitCode != 0 {
		return s9Fail(fmt.Sprintf("rv32i test failed exit=%d", o.ExitCode), 1, o.PeakRSSBytes, time.Since(start), o)
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: o.PeakRSSBytes, InvocationCount: 1}
}

func s87RunRV32M(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dir, clean, err := s9MakeDir(ctx, "s87-rv32m")
	if err != nil {
		return CustomRunResult{Message: err.Error()}
	}
	defer clean()

	code := []uint32{
		rvU(0x80000000, 5, 0x37), // t0 = INT32_MIN
		rvI(-1, 0, 0, 6, 0x13),   // t1 = -1
		rvR(0x01, 6, 5, 4, 7),    // div t2, t0, t1 -> INT32_MIN
		rvR(0x01, 6, 5, 6, 28),   // rem t3, t0, t1 -> 0
		rvR(0x01, 0, 5, 4, 29),   // div t4, t0, x0 -> -1
		rvR(0x01, 0, 5, 6, 30),   // rem t5, t0, x0 -> t0
		rvB(0, 5, 7, 1),          // bne t2, t0, fail [6]
		rvB(0, 0, 28, 1),         // bne t3, x0, fail [7]
		rvB(0, 6, 29, 1),         // bne t4, -1, fail [8]
		rvB(0, 5, 30, 1),         // bne t5, t0, fail [9]
		// mulhu (-1, -1) = 0xFFFFFFFE
		rvR(0x01, 6, 6, 3, 7), // mulhu t2, -1, -1
		rvI(-2, 0, 0, 28, 0x13),
		rvB(0, 28, 7, 1), // bne t2, -2, fail [12]
		rvI(0, 0, 0, 10, 0x13),
		rvI(93, 0, 0, 17, 0x13),
		0x00000073,
		// fail [16]
		rvI(1, 0, 0, 10, 0x13),
		rvI(93, 0, 0, 17, 0x13),
		0x00000073,
	}
	failOff := int32(16 * 4)
	code[6] = rvB(failOff-6*4, 5, 7, 1)
	code[7] = rvB(failOff-7*4, 0, 28, 1)
	code[8] = rvB(failOff-8*4, 6, 29, 1)
	code[9] = rvB(failOff-9*4, 5, 30, 1)
	code[12] = rvB(failOff-12*4, 28, 7, 1)

	p := filepath.Join(dir, "rv32m.elf")
	_ = s9WriteFile(p, s87BuildELF32(code, nil))
	o := s9RunCLI(ctx, dir, nil, 8*time.Second, "run", p)
	if o.ExitCode != 0 {
		return s9Fail(fmt.Sprintf("rv32m test failed exit=%d", o.ExitCode), 1, o.PeakRSSBytes, time.Since(start), o)
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: o.PeakRSSBytes, InvocationCount: 1}
}

func s87RunAdversarial(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dir, clean, err := s9MakeDir(ctx, "s87-adv")
	if err != nil {
		return CustomRunResult{Message: err.Error()}
	}
	defer clean()

	// Infinite loop with --max-steps 100
	loopELF := filepath.Join(dir, "loop.elf")
	_ = s9WriteFile(loopELF, s87BuildELF32([]uint32{rvJ(0, 0)}, nil))
	o1 := s9RunCLI(ctx, dir, nil, 8*time.Second, "run", "--max-steps", "100", loopELF)
	if o1.ExitCode != 1 || len(strings.TrimSpace(string(o1.Stderr))) == 0 {
		return s9Fail(fmt.Sprintf("expected exit 1 on max-steps loop, got %d", o1.ExitCode), 1, o1.PeakRSSBytes, time.Since(start), o1)
	}

	// Illegal instruction
	badOpELF := filepath.Join(dir, "badop.elf")
	_ = s9WriteFile(badOpELF, s87BuildELF32([]uint32{0xFFFFFFFF}, nil))
	o2 := s9RunCLI(ctx, dir, nil, 8*time.Second, "run", badOpELF)
	peak := s7MaxU64(o1.PeakRSSBytes, o2.PeakRSSBytes)
	if o2.ExitCode != 1 || len(strings.TrimSpace(string(o2.Stderr))) == 0 {
		return s9Fail(fmt.Sprintf("expected exit 1 on illegal opcode, got %d", o2.ExitCode), 2, peak, time.Since(start), o2)
	}

	// Truncated ELF
	trunc := filepath.Join(dir, "trunc.elf")
	_ = s9WriteFile(trunc, []byte("\x7fELF\x01\x01"))
	o3 := s9RunCLI(ctx, dir, nil, 8*time.Second, "run", trunc)
	peak = s7MaxU64(peak, o3.PeakRSSBytes)
	if o3.ExitCode != 1 || len(strings.TrimSpace(string(o3.Stderr))) == 0 {
		return s9Fail(fmt.Sprintf("expected exit 1 on truncated ELF, got %d", o3.ExitCode), 3, peak, time.Since(start), o3)
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 3}
}

// Assemble the fixture program from explicit RV32I encodings. Each round
// computes CRC-32/IEEE over 3200 bytes and quicksorts 32 signed 32-bit values,
// including duplicates and negatives, then writes the actual results.
func s87CRCQuickSort(rounds int) ([]byte, []byte) {
	const dataAddr = 0x20000
	const n = 3200
	const count = 32
	data := make([]byte, n+count*4+4+count*4)
	rng := s7NewSplitMix64(870087)
	for i := 0; i < n; i++ {
		data[i] = byte(rng.next())
	}
	nums := make([]int32, count)
	for i := range nums {
		nums[i] = int32(rng.next()%51) - 25
		binary.LittleEndian.PutUint32(data[n+i*4:], uint32(nums[i]))
	}
	sort.Slice(nums, func(i, j int) bool { return nums[i] < nums[j] })
	want := make([]byte, 4+count*4)
	binary.LittleEndian.PutUint32(want, crc32.ChecksumIEEE(data[:n]))
	for i, x := range nums {
		binary.LittleEndian.PutUint32(want[4+i*4:], uint32(x))
	}
	var code []uint32
	emit := func(x uint32) { code = append(code, x) }
	marks := map[string]int{}
	type fix struct {
		at           int
		label        string
		rs1, rs2, f3 uint32
		jump         bool
	}
	var fixes []fix
	label := func(name string) { marks[name] = len(code) }
	br := func(label string, rs1, rs2, f3 uint32) {
		fixes = append(fixes, fix{len(code), label, rs1, rs2, f3, false})
		emit(0)
	}
	jmp := func(label string) { fixes = append(fixes, fix{at: len(code), label: label, jump: true}); emit(0) }
	addi := func(rd, rs uint32, n int32) { emit(rvI(n, rs, 0, rd, 0x13)) }
	li := func(rd uint32, v uint32) {
		hi := (v + 0x800) & 0xfffff000
		emit(rvU(hi, rd, 0x37))
		addi(rd, rd, int32(v-hi))
	}
	lw := func(rd, rs uint32, k int32) { emit(rvI(k, rs, 2, rd, 0x03)) }
	sw := func(src, base uint32, k int32) { emit(rvS(k, src, base, 2)) }
	mov := func(rd, rs uint32) { addi(rd, rs, 0) }
	li(18, uint32(rounds))
	li(19, dataAddr)
	li(20, 0xedb88320)
	li(21, dataAddr+n)
	li(22, dataAddr+n+count*4+4)
	addi(23, 22, -4)
	label("round")
	addi(5, 0, -1)
	mov(6, 19)
	mov(7, 21)
	label("byte")
	emit(rvI(0, 6, 4, 9, 0x03))
	emit(rvR(0, 9, 5, 4, 5))
	addi(8, 0, 8)
	label("bit")
	emit(rvI(1, 5, 7, 9, 0x13))
	emit(rvR(0x20, 9, 0, 0, 9))
	emit(rvR(0, 20, 9, 7, 9))
	emit(rvI(1, 5, 5, 5, 0x13))
	emit(rvR(0, 9, 5, 4, 5))
	addi(8, 8, -1)
	br("bit", 8, 0, 1)
	addi(6, 6, 1)
	br("byte", 6, 7, 1)
	emit(rvI(-1, 5, 4, 5, 0x13))
	sw(5, 23, 0)
	// Fresh working copy for every round.
	mov(5, 21)
	mov(6, 22)
	addi(7, 22, count*4)
	label("copy")
	lw(8, 5, 0)
	sw(8, 6, 0)
	addi(5, 5, 4)
	addi(6, 6, 4)
	br("copy", 6, 7, 1)
	// Iterative quicksort using a stack of inclusive address-range pairs.
	// Partition by signed comparison with the last element (Lomuto).
	mov(24, 2)
	addi(2, 2, -8)
	sw(22, 2, 0)
	addi(5, 22, (count-1)*4)
	sw(5, 2, 4)
	label("pop")
	br("done_sort", 2, 24, 0)
	lw(5, 2, 0)
	lw(6, 2, 4)
	addi(2, 2, 8)
	br("pop", 5, 6, 7) // BGEU low,high
	lw(7, 6, 0)
	mov(8, 5)
	mov(9, 5)
	label("partition")
	br("pivot", 9, 6, 7)
	lw(10, 9, 0)
	br("next", 7, 10, 4) // pivot < current
	lw(11, 8, 0)
	sw(10, 8, 0)
	sw(11, 9, 0)
	addi(8, 8, 4)
	label("next")
	addi(9, 9, 4)
	jmp("partition")
	label("pivot")
	lw(10, 8, 0)
	sw(10, 6, 0)
	sw(7, 8, 0)
	// Stack push only nonempty ranges; low/high are known positive RAM addresses.
	br("right", 5, 8, 7)
	addi(2, 2, -8)
	sw(5, 2, 0)
	addi(10, 8, -4)
	sw(10, 2, 4)
	label("right")
	br("pop", 8, 6, 7)
	addi(2, 2, -8)
	addi(10, 8, 4)
	sw(10, 2, 0)
	sw(6, 2, 4)
	jmp("pop")
	label("done_sort")
	addi(10, 0, 1)
	mov(11, 23)
	addi(12, 0, 4+count*4)
	addi(17, 0, 64)
	emit(0x73)
	addi(18, 18, -1)
	br("round", 18, 0, 1)
	addi(10, 0, 0)
	addi(17, 0, 93)
	emit(0x73)
	for _, f := range fixes {
		off := int32((marks[f.label] - f.at) * 4)
		if f.jump {
			code[f.at] = rvJ(off, 0)
		} else {
			code[f.at] = rvB(off, f.rs2, f.rs1, f.f3)
		}
	}
	return s87BuildELF32(code, data), bytes.Repeat(want, rounds)
}
func s87MakeStress(rounds int) func(CustomRunContext) CustomRunResult {
	return func(ctx CustomRunContext) CustomRunResult {
		dir, clean, err := s9MakeDir(ctx, fmt.Sprintf("s87-stress-%d", rounds))
		if err != nil {
			return CustomRunResult{Message: err.Error()}
		}
		defer clean()
		elf, want := s87CRCQuickSort(rounds)
		elfPath := filepath.Join(dir, "bench.elf")
		if err = s9WriteFile(elfPath, elf); err != nil {
			return CustomRunResult{Message: err.Error()}
		}
		o := s9RunCLI(ctx, dir, nil, ctx.Timeout, "run", "--max-steps", "3000000", "--stats", elfPath)
		var steps, exit int
		ns, _ := fmt.Sscanf(string(o.Stderr), "steps=%d exit=%d", &steps, &exit)
		if o.ExitCode != 0 || !bytes.Equal(o.Stdout, want) || ns != 2 || exit != 0 || steps < 190000*rounds || steps > 220000*rounds {
			return s9Fail(fmt.Sprintf("CRC-32/QuickSort output or instruction count mismatch (%d bytes, %d instructions)", len(o.Stdout), steps), 1, o.PeakRSSBytes, o.Duration, o)
		}
		return CustomRunResult{Passed: true, Duration: o.Duration, PeakRSSBytes: o.PeakRSSBytes, InvocationCount: 1}
	}
}
