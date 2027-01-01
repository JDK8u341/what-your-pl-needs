package suites

import (
	"encoding/binary"
	"fmt"
	"path/filepath"
	"strings"
	"time"
)

func s88Elf64Audit() ChallengeSuite {
	return ChallengeSuite{
		ID:              88,
		Slug:            "elf64-audit",
		Title:           "ELF64 Binary Inspector, Relocation & Hardening Auditor",
		Stage:           9,
		HostTier:        "L1",
		HarnessMode:     "fs-sandbox",
		DesignPressures: []string{"DP-04", "DP-05", "DP-06", "DP-08"},
		Reuses:          []int{11, 12, 24, 87},
		Cases: func() []TestCase {
			return []TestCase{
				{
					Name:        "elf64_inspect_and_hardening",
					Category:    "smoke",
					Description: "Inspect synthesized ELF64 LSB & MSB binaries with PT_LOAD/PT_GNU_STACK/PT_GNU_RELRO/.dynsym/.dynamic/.rela.dyn",
					Timeout:     15 * time.Second,
					CustomRun:   s88RunSmoke,
				},
				{
					Name:        "elf64_hardening_matrix_and_rv32_disasm",
					Category:    "conformance",
					Description: "Verify hardening combinations (PIE/ET_EXEC, NX, full/partial/none RELRO, canary, stripped) and RV32 .text disasm",
					Timeout:     18 * time.Second,
					CustomRun:   s88RunConformance,
				},
				{
					Name:               "elf64_20_fuzzed_malformed_bounds",
					Category:           "adversarial",
					Description:        "20 malformed ELFs (u64 wraparound, e_shnum OOM bomb, OOB strtab, non-NUL strtab, sh_link loop) exit 1 within 32 MiB RSS",
					Timeout:            20 * time.Second,
					MaxWorkingRSSBytes: 32 * mib64,
					CustomRun:          s88RunAdversarial,
				},
				{
					Name:               "stress_large_symtab_and_rela",
					Category:           "stress",
					Description:        "Parse valid ELF64 with N=2,000 vs 10N=20,000 symbols & relocations within 32 MiB RSS",
					Timeout:            30 * time.Second,
					MaxWorkingRSSBytes: 32 * mib64,
					Stress: &StressSpec{
						MaxWorkingRSSBytes: 32 * mib64,
						Scaling: &ScalingSpec{
							MaxRatio:        25.0,
							SmallCustomRun:  s88MakeStress(2000),
							MinBaseDuration: 15 * time.Millisecond,
						},
					},
					CustomRun: s88MakeStress(20000),
				},
			}
		},
	}
}

func s88BuildELF64(bigEndian bool, eType uint16, nx, relroFull, relroPartial, canary, stripped bool, numSyms int) []byte {
	var bo binary.ByteOrder = binary.LittleEndian
	eiData := byte(1)
	if bigEndian {
		bo = binary.BigEndian
		eiData = 2
	}

	var shstr []byte
	addShStr := func(s string) uint32 {
		off := uint32(len(shstr))
		shstr = append(shstr, s...)
		shstr = append(shstr, 0)
		return off
	}
	addShStr("")
	shNameShstr := addShStr(".shstrtab")
	shNameDynstr := addShStr(".dynstr")
	shNameDynsym := addShStr(".dynsym")
	shNameDynamic := addShStr(".dynamic")
	shNameRela := addShStr(".rela.dyn")
	shNameSymtab := addShStr(".symtab")

	var dynstr []byte
	addDynStr := func(s string) uint32 {
		off := uint32(len(dynstr))
		dynstr = append(dynstr, s...)
		dynstr = append(dynstr, 0)
		return off
	}
	addDynStr("")
	strLibc := addDynStr("libc.so.6")
	strStart := addDynStr("__libc_start_main")
	var strCanary uint32
	if canary {
		strCanary = addDynStr("__stack_chk_fail")
	}
	symNameOffs := make([]uint32, numSyms)
	for i := 0; i < numSyms; i++ {
		symNameOffs[i] = addDynStr(fmt.Sprintf("sym_%05d", i))
	}

	// Build .dynsym (entries: 0=UNDEF, 1=__libc_start_main, optional 2=__stack_chk_fail, plus numSyms)
	symCount := 2 + numSyms
	if canary {
		symCount++
	}
	dynsym := make([]byte, symCount*24)
	bo.PutUint32(dynsym[24:28], strStart)
	dynsym[28] = 0x12 // GLOBAL FUNC
	if canary {
		bo.PutUint32(dynsym[48:52], strCanary)
		dynsym[52] = 0x12
	}
	baseIdx := 2
	if canary {
		baseIdx = 3
	}
	for i := 0; i < numSyms; i++ {
		off := (baseIdx + i) * 24
		bo.PutUint32(dynsym[off:off+4], symNameOffs[i])
		dynsym[off+4] = 0x12
		bo.PutUint64(dynsym[off+8:off+16], uint64(0x1000+i*4))
		bo.PutUint64(dynsym[off+16:off+24], 4)
	}

	// .dynamic: DT_NEEDED, optional DT_BIND_NOW, DT_NULL
	var dynEntries [][2]uint64
	dynEntries = append(dynEntries, [2]uint64{1, uint64(strLibc)})
	if relroFull {
		dynEntries = append(dynEntries, [2]uint64{24, 0}) // DT_BIND_NOW
	}
	dynEntries = append(dynEntries, [2]uint64{0, 0})
	dynamic := make([]byte, len(dynEntries)*16)
	for i, de := range dynEntries {
		bo.PutUint64(dynamic[i*16:i*16+8], de[0])
		bo.PutUint64(dynamic[i*16+8:i*16+16], de[1])
	}

	// .rela.dyn
	relaCount := 1 + numSyms
	rela := make([]byte, relaCount*24)
	bo.PutUint64(rela[0:8], 0x3000)
	bo.PutUint64(rela[8:16], (uint64(1)<<32)|8)
	for i := 0; i < numSyms; i++ {
		off := (1 + i) * 24
		bo.PutUint64(rela[off:off+8], uint64(0x4000+i*8))
		bo.PutUint64(rela[off+8:off+16], (uint64(baseIdx+i)<<32)|8)
	}

	// Program headers
	type phDef struct {
		typ, flags uint32
	}
	phs := []phDef{{1, 5}} // PT_LOAD
	if eType == 3 {
		phs = append(phs, phDef{3, 4}) // PT_INTERP
	}
	stackFlags := uint32(7) // RWX
	if nx {
		stackFlags = 6 // RW
	}
	phs = append(phs, phDef{0x6474e551, stackFlags}) // PT_GNU_STACK
	if relroFull || relroPartial {
		phs = append(phs, phDef{0x6474e552, 4}) // PT_GNU_RELRO
	}

	// Layout: Ehdr(64) + Phdrs + data sections + Shdrs
	phOff := uint64(64)
	cur := phOff + uint64(len(phs)*56)

	shstrOff := cur
	cur += uint64(len(shstr))
	dynstrOff := cur
	cur += uint64(len(dynstr))
	dynsymOff := cur
	cur += uint64(len(dynsym))
	dynamicOff := cur
	cur += uint64(len(dynamic))
	relaOff := cur
	cur += uint64(len(rela))

	numSh := 6
	if !stripped {
		numSh = 7
	}
	shOff := cur
	totalSize := shOff + uint64(numSh*64)

	buf := make([]byte, totalSize)
	copy(buf[0:4], "\x7fELF")
	buf[4] = 2
	buf[5] = eiData
	buf[6] = 1
	bo.PutUint16(buf[16:18], eType)
	bo.PutUint16(buf[18:20], 62) // x86-64
	bo.PutUint32(buf[20:24], 1)
	bo.PutUint64(buf[24:32], 0x1040)
	bo.PutUint64(buf[32:40], phOff)
	bo.PutUint64(buf[40:48], shOff)
	bo.PutUint16(buf[52:54], 64)
	bo.PutUint16(buf[54:56], 56)
	bo.PutUint16(buf[56:58], uint16(len(phs)))
	bo.PutUint16(buf[58:60], 64)
	bo.PutUint16(buf[60:62], uint16(numSh))
	bo.PutUint16(buf[62:64], 1) // .shstrtab is section 1

	for i, ph := range phs {
		p := buf[int(phOff)+i*56:]
		bo.PutUint32(p[0:4], ph.typ)
		bo.PutUint32(p[4:8], ph.flags)
	}
	copy(buf[shstrOff:], shstr)
	copy(buf[dynstrOff:], dynstr)
	copy(buf[dynsymOff:], dynsym)
	copy(buf[dynamicOff:], dynamic)
	copy(buf[relaOff:], rela)

	writeSh := func(idx int, nameIdx, typ uint32, off, sz uint64, link uint32, entSz uint64) {
		s := buf[int(shOff)+idx*64:]
		bo.PutUint32(s[0:4], nameIdx)
		bo.PutUint32(s[4:8], typ)
		bo.PutUint64(s[24:32], off)
		bo.PutUint64(s[32:40], sz)
		bo.PutUint32(s[40:44], link)
		bo.PutUint64(s[56:64], entSz)
	}
	writeSh(1, shNameShstr, 3, shstrOff, uint64(len(shstr)), 0, 0)
	writeSh(2, shNameDynstr, 3, dynstrOff, uint64(len(dynstr)), 0, 0)
	writeSh(3, shNameDynsym, 11, dynsymOff, uint64(len(dynsym)), 2, 24)
	writeSh(4, shNameDynamic, 6, dynamicOff, uint64(len(dynamic)), 2, 16)
	writeSh(5, shNameRela, 4, relaOff, uint64(len(rela)), 3, 24)
	if !stripped {
		writeSh(6, shNameSymtab, 2, dynsymOff, uint64(len(dynsym)), 2, 24)
	}
	return buf
}

func s88RunSmoke(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dir, clean, err := s9MakeDir(ctx, "s88-smoke")
	if err != nil {
		return CustomRunResult{Message: err.Error()}
	}
	defer clean()

	lsbPath := filepath.Join(dir, "lsb.elf")
	msbPath := filepath.Join(dir, "msb.elf")
	_ = s9WriteFile(lsbPath, s88BuildELF64(false, 3, true, true, false, true, false, 2))
	_ = s9WriteFile(msbPath, s88BuildELF64(true, 3, true, true, false, true, false, 2))

	o1 := s9RunCLI(ctx, dir, nil, 8*time.Second, "inspect", lsbPath)
	o2 := s9RunCLI(ctx, dir, nil, 8*time.Second, "inspect", msbPath)
	peak := s7MaxU64(o1.PeakRSSBytes, o2.PeakRSSBytes)
	if o1.ExitCode != 0 || o2.ExitCode != 0 {
		return s9Fail("inspect failed", 2, peak, time.Since(start), o2)
	}
	m1, err1 := s9ParseJSONObject(o1.Stdout)
	m2, err2 := s9ParseJSONObject(o2.Stdout)
	if err1 != nil || err2 != nil {
		return s9Fail("parse inspect JSON failed", 2, peak, time.Since(start), o1)
	}
	if m1["endian"] != "little" || m2["endian"] != "big" {
		return s9Fail(fmt.Sprintf("endian mismatch: %v %v", m1["endian"], m2["endian"]), 2, peak, time.Since(start), o2)
	}
	h1, _ := m1["hardening"].(map[string]any)
	if h1["pie"] != true || h1["nx"] != true || h1["relro"] != "full" || h1["canary"] != true || h1["stripped"] != false {
		return s9Fail(fmt.Sprintf("unexpected hardening: %v", h1), 2, peak, time.Since(start), o1)
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 2}
}

func s88RunConformance(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dir, clean, err := s9MakeDir(ctx, "s88-conf")
	if err != nil {
		return CustomRunResult{Message: err.Error()}
	}
	defer clean()

	// Hardening matrix: ET_EXEC + NX=false + RELRO=partial + Canary=false + Stripped=true
	p1 := filepath.Join(dir, "weak.elf")
	_ = s9WriteFile(p1, s88BuildELF64(false, 2, false, false, true, false, true, 1))
	o1 := s9RunCLI(ctx, dir, nil, 8*time.Second, "inspect", p1)
	if o1.ExitCode != 0 {
		return s9Fail("inspect weak failed", 1, o1.PeakRSSBytes, time.Since(start), o1)
	}
	m1, _ := s9ParseJSONObject(o1.Stdout)
	h1, _ := m1["hardening"].(map[string]any)
	if h1["pie"] != false || h1["nx"] != false || h1["relro"] != "partial" || h1["canary"] != false || h1["stripped"] != true {
		return s9Fail(fmt.Sprintf("weak hardening mismatch: %v", h1), 1, o1.PeakRSSBytes, time.Since(start), o1)
	}

	// RV32 ELF32 with .text section for disasm
	rvELF := s88BuildRV32DisasmELF([]uint32{
		rvI(1, 0, 0, 10, 0x13),
		rvI(93, 0, 0, 17, 0x13),
		0x00000073,
	})
	rvPath := filepath.Join(dir, "rv32.elf")
	_ = s9WriteFile(rvPath, rvELF)
	o2 := s9RunCLI(ctx, dir, nil, 8*time.Second, "disasm", rvPath)
	peak := s7MaxU64(o1.PeakRSSBytes, o2.PeakRSSBytes)
	if o2.ExitCode != 0 || !strings.Contains(string(o2.Stdout), "addi a0, zero, 1") || !strings.Contains(string(o2.Stdout), "ecall") {
		return s9Fail("rv32 disasm mismatch: "+string(o2.Stdout), 2, peak, time.Since(start), o2)
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 2}
}

func s88BuildRV32DisasmELF(code []uint32) []byte {
	shstr := []byte("\x00.shstrtab\x00.text\x00")
	text := make([]byte, len(code)*4)
	for i, w := range code {
		binary.LittleEndian.PutUint32(text[i*4:i*4+4], w)
	}
	shstrOff := uint32(52)
	textOff := shstrOff + uint32(len(shstr))
	shOff := textOff + uint32(len(text))
	buf := make([]byte, int(shOff)+3*40)
	copy(buf[0:4], "\x7fELF")
	buf[4] = 1
	buf[5] = 1
	buf[6] = 1
	binary.LittleEndian.PutUint16(buf[16:18], 2)
	binary.LittleEndian.PutUint16(buf[18:20], 243)
	binary.LittleEndian.PutUint32(buf[20:24], 1)
	binary.LittleEndian.PutUint32(buf[24:28], 0x10000)
	binary.LittleEndian.PutUint32(buf[32:36], shOff)
	binary.LittleEndian.PutUint16(buf[40:42], 52)
	binary.LittleEndian.PutUint16(buf[46:48], 40)
	binary.LittleEndian.PutUint16(buf[48:50], 3)
	binary.LittleEndian.PutUint16(buf[50:52], 1)
	copy(buf[shstrOff:], shstr)
	copy(buf[textOff:], text)

	sh1 := buf[shOff+40 : shOff+80]
	binary.LittleEndian.PutUint32(sh1[0:4], 1)
	binary.LittleEndian.PutUint32(sh1[4:8], 3)
	binary.LittleEndian.PutUint32(sh1[16:20], shstrOff)
	binary.LittleEndian.PutUint32(sh1[20:24], uint32(len(shstr)))

	sh2 := buf[shOff+80 : shOff+120]
	binary.LittleEndian.PutUint32(sh2[0:4], 11)
	binary.LittleEndian.PutUint32(sh2[4:8], 1)
	binary.LittleEndian.PutUint32(sh2[12:16], 0x10000)
	binary.LittleEndian.PutUint32(sh2[16:20], textOff)
	binary.LittleEndian.PutUint32(sh2[20:24], uint32(len(text)))
	return buf
}

func s88RunAdversarial(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dir, clean, err := s9MakeDir(ctx, "s88-adv")
	if err != nil {
		return CustomRunResult{Message: err.Error()}
	}
	defer clean()

	base := s88BuildELF64(false, 3, true, true, false, true, false, 1)
	fuzzed := make([][]byte, 20)
	// 0: bad magic
	fuzzed[0] = []byte("NOTELF")
	// 1: truncated 32-byte header
	fuzzed[1] = append([]byte(nil), base[:32]...)
	// 2: e_shnum = 65535 OOM bomb
	b2 := append([]byte(nil), base[:128]...)
	binary.LittleEndian.PutUint16(b2[60:62], 65535)
	fuzzed[2] = b2
	// 3: e_phnum = 65535 OOM bomb
	b3 := append([]byte(nil), base[:128]...)
	binary.LittleEndian.PutUint16(b3[56:58], 65535)
	fuzzed[3] = b3
	// 4: sh_offset + sh_size u64 wraparound
	b4 := append([]byte(nil), base...)
	shOff := int(binary.LittleEndian.Uint64(b4[40:48]))
	binary.LittleEndian.PutUint64(b4[shOff+64+24:shOff+64+32], 0xFFFFFFFFFFFFFFF0)
	binary.LittleEndian.PutUint64(b4[shOff+64+32:shOff+64+40], 0x100)
	fuzzed[4] = b4
	// 5: non-NUL-terminated .shstrtab
	b5 := append([]byte(nil), base...)
	shstrOff := int(binary.LittleEndian.Uint64(b5[shOff+64+24 : shOff+64+32]))
	shstrSz := int(binary.LittleEndian.Uint64(b5[shOff+64+32 : shOff+64+40]))
	for k := 0; k < shstrSz; k++ {
		if b5[shstrOff+k] == 0 {
			b5[shstrOff+k] = 'X'
		}
	}
	fuzzed[5] = b5
	// 6: sh_link self-loop on section 3
	b6 := append([]byte(nil), base...)
	binary.LittleEndian.PutUint32(b6[shOff+3*64+40:shOff+3*64+44], 3)
	fuzzed[6] = b6
	// 7: sh_link 2-node cycle (2->3->2)
	b7 := append([]byte(nil), base...)
	binary.LittleEndian.PutUint32(b7[shOff+2*64+40:shOff+2*64+44], 3)
	binary.LittleEndian.PutUint32(b7[shOff+3*64+40:shOff+3*64+44], 2)
	fuzzed[7] = b7
	// 8..19: various corrupted/OOB fields
	for idx := 8; idx < 20; idx++ {
		bx := append([]byte(nil), base...)
		switch idx {
		case 8:
			bx[4] = 9 // invalid EI_CLASS
		case 9:
			bx[5] = 9 // invalid EI_DATA
		case 10:
			binary.LittleEndian.PutUint16(bx[54:56], 8) // bad e_phentsize
		case 11:
			binary.LittleEndian.PutUint16(bx[58:60], 8) // bad e_shentsize
		case 12:
			binary.LittleEndian.PutUint16(bx[62:64], 999) // OOB e_shstrndx
		case 13:
			binary.LittleEndian.PutUint64(bx[64+32:64+40], 99999999) // OOB PT_LOAD filesz
		case 14:
			binary.LittleEndian.PutUint32(bx[shOff+3*64+40:shOff+3*64+44], 999) // OOB sh_link
		case 15:
			binary.LittleEndian.PutUint32(bx[shOff+2*64+0:shOff+2*64+4], 99999) // OOB sh_name
		case 16:
			binary.LittleEndian.PutUint64(bx[shOff+3*64+56:shOff+3*64+64], 7) // bad sym entsize
		case 17:
			binary.LittleEndian.PutUint64(bx[shOff+5*64+56:shOff+5*64+64], 7) // bad rela entsize
		case 18:
			bx = bx[:len(bx)-10] // truncated shdr table
		case 19:
			binary.LittleEndian.PutUint64(bx[shOff+4*64+32:shOff+4*64+40], 7) // misaligned dynamic size
		}
		fuzzed[idx] = bx
	}

	var peak uint64
	inv := 0
	for i, fb := range fuzzed {
		p := filepath.Join(dir, fmt.Sprintf("fuzz_%02d.elf", i))
		_ = s9WriteFile(p, fb)
		o := s9RunCLI(ctx, dir, nil, 5*time.Second, "inspect", p)
		inv++
		peak = s7MaxU64(peak, o.PeakRSSBytes)
		if o.ExitCode != 1 || len(strings.TrimSpace(string(o.Stderr))) == 0 {
			return s9Fail(fmt.Sprintf("fuzzed ELF #%d expected exit 1 + stderr, got exit=%d", i, o.ExitCode), inv, peak, time.Since(start), o)
		}
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: inv}
}

func s88MakeStress(numSyms int) func(CustomRunContext) CustomRunResult {
	return func(ctx CustomRunContext) CustomRunResult {
		if ctx.Ctx != nil && ctx.Ctx.Err() != nil {
			return CustomRunResult{Message: ctx.Ctx.Err().Error(), TimedOut: true}
		}
		dir, clean, err := s9MakeDir(ctx, fmt.Sprintf("s88-stress-%d", numSyms))
		if err != nil {
			return CustomRunResult{Message: err.Error()}
		}
		defer clean()

		// Use one dynamic symbol table here: the unstripped Gate 1 fixture also
		// exposes the same bytes through a second .symtab section.
		p := filepath.Join(dir, "big.elf")
		_ = s9WriteFile(p, s88BuildELF64(false, 3, true, true, false, true, true, numSyms))
		o := s9RunCLI(ctx, dir, nil, 25*time.Second, "inspect", p)
		if o.ExitCode != 0 {
			return s9Fail("stress inspect failed", 1, o.PeakRSSBytes, o.Duration, o)
		}
		m, err := s9ParseJSONObject(o.Stdout)
		if err != nil {
			return s9Fail(err.Error(), 1, o.PeakRSSBytes, o.Duration, o)
		}
		syms, _ := m["symbols"].([]any)

		// All generated global symbol payloads and relocation bindings have a
		// closed-form oracle. Resolve by name: no dependence on JSON output order.
		symWant := map[string]int{}
		for i := 0; i < numSyms; i++ {
			symWant[fmt.Sprintf("sym_%05d", i)] = i
		}
		seen := make([]bool, numSyms)
		special := map[string]bool{}
		for _, v := range syms {
			m, _ := v.(map[string]any)
			nm, _ := m["name"].(string)
			i, ok := symWant[nm]
			if !ok {
				val, vok := s9ToFloat(m["value"])
				sz, sok := s9ToFloat(m["size"])
				if (nm == "" || nm == "__libc_start_main" || nm == "__stack_chk_fail") && !special[nm] && vok && sok && val == 0 && sz == 0 && (nm == "" || m["bind"] == "GLOBAL" && m["type"] == "FUNC") {
					special[nm] = true
					continue
				}
				return s9Fail("unexpected symbol "+nm, 1, o.PeakRSSBytes, o.Duration, o)
			}
			val, vok := s9ToFloat(m["value"])
			sz, sok := s9ToFloat(m["size"])
			if seen[i] || !vok || !sok || val != float64(0x1000+i*4) || sz != 4 || m["type"] != "FUNC" || m["bind"] != "GLOBAL" {
				return s9Fail(fmt.Sprintf("incorrect ELF symbol record: %s", nm), 1, o.PeakRSSBytes, o.Duration, o)
			}
			seen[i] = true
		}
		if !special["__libc_start_main"] || !special["__stack_chk_fail"] {
			return s9Fail("missing imported ELF symbol", 1, o.PeakRSSBytes, o.Duration, o)
		}
		for i, ok := range seen {
			if !ok {
				return s9Fail(fmt.Sprintf("missing symbol %d", i), 1, o.PeakRSSBytes, o.Duration, o)
			}
			seen[i] = false
		}
		rels, _ := m["relocations"].([]any)
		if len(rels) != numSyms+1 {
			return s9Fail(fmt.Sprintf("got %d vs %d relocations", len(rels), numSyms+1), 1, o.PeakRSSBytes, o.Duration, o)
		}
		var start bool
		for _, v := range rels {
			m, _ := v.(map[string]any)
			nm, _ := m["symbol"].(string)
			off, a := s9ToFloat(m["offset"])
			typ, b := s9ToFloat(m["type"])
			add, c := s9ToFloat(m["addend"])
			if !a || !b || !c || typ != 8 || add != 0 || m["section"] != ".rela.dyn" {
				return s9Fail("invalid relocation fields for "+nm, 1, o.PeakRSSBytes, o.Duration, o)
			}
			if nm == "__libc_start_main" && off == 0x3000 && !start {
				start = true
				continue
			}
			i, ok := symWant[nm]
			if !ok || seen[i] || off != float64(0x4000+8*i) {
				return s9Fail(fmt.Sprintf("incorrect relocation symbol/offset: %s @ %g", nm, off), 1, o.PeakRSSBytes, o.Duration, o)
			}
			seen[i] = true
		}
		return CustomRunResult{Passed: true, Duration: o.Duration, PeakRSSBytes: o.PeakRSSBytes, InvocationCount: 1}
	}
}
