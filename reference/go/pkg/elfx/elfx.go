package elfx

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/cborx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/rv32x"
)

const (
	ptLoad     uint32 = 1
	ptDynamic  uint32 = 2
	ptInterp   uint32 = 3
	ptGnuStack uint32 = 0x6474e551
	ptGnuRelro uint32 = 0x6474e552

	pfX uint32 = 1
	pfW uint32 = 2
	pfR uint32 = 4

	shtNull     uint32 = 0
	shtProgbits uint32 = 1
	shtSymtab   uint32 = 2
	shtStrtab   uint32 = 3
	shtRela     uint32 = 4
	shtDynamic  uint32 = 6
	shtDynsym   uint32 = 11

	dtNull    int64 = 0
	dtNeeded  int64 = 1
	dtBindNow int64 = 24
	dtFlags   int64 = 30
	dtFlags1  int64 = 0x6ffffffb

	dfBindNow uint64 = 0x8
	df1Now    uint64 = 0x1
	df1Pie    uint64 = 0x08000000
)

type byteOrder uint8

const (
	orderLE byteOrder = 1
	orderBE byteOrder = 2
)

func r16(b []byte, o byteOrder) uint16 {
	if o == orderLE {
		return uint16(b[0]) | (uint16(b[1]) << 8)
	}
	return cborx.ReadBE16(b)
}

func r32(b []byte, o byteOrder) uint32 {
	if o == orderLE {
		return uint32(b[0]) | (uint32(b[1]) << 8) | (uint32(b[2]) << 16) | (uint32(b[3]) << 24)
	}
	return cborx.ReadBE32(b)
}

func r64(b []byte, o byteOrder) uint64 {
	if o == orderLE {
		lo := uint64(r32(b[0:4], orderLE))
		hi := uint64(r32(b[4:8], orderLE))
		return lo | (hi << 32)
	}
	return cborx.ReadBE64(b)
}

func safeSlice(buf []byte, off, size uint64) ([]byte, error) {
	n := uint64(len(buf))
	if off > n || size > n-off {
		return nil, fmt.Errorf("E_OOB_SLICE: offset=0x%x size=0x%x exceeds file size 0x%x", off, size, n)
	}
	return buf[int(off):int(off+size)], nil
}

func safeMulU64(a, b uint64) (uint64, error) {
	if a == 0 || b == 0 {
		return 0, nil
	}
	if a > math.MaxUint64/b {
		return 0, errors.New("E_U64_OVERFLOW: integer multiplication overflow")
	}
	return a * b, nil
}

func readSafeCString(tbl []byte, off uint64) (string, error) {
	if off >= uint64(len(tbl)) {
		return "", fmt.Errorf("E_STR_OOB: string offset %d >= table len %d", off, len(tbl))
	}
	for i := int(off); i < len(tbl); i++ {
		if tbl[i] == 0 {
			return string(tbl[int(off):i]), nil
		}
	}
	return "", errors.New("E_UNTERM_STR: string table entry lacks NUL terminator")
}

// ProgramHeader holds a parsed ELF64 program header.
type ProgramHeader struct {
	Type   uint32
	Flags  uint32
	Offset uint64
	VAddr  uint64
	FileSz uint64
	MemSz  uint64
}

// SectionHeader holds a parsed ELF64 section header.
type SectionHeader struct {
	NameIdx   uint32
	Name      string
	Type      uint32
	Flags     uint64
	Addr      uint64
	Offset    uint64
	Size      uint64
	Link      uint32
	Info      uint32
	EntSize   uint64
}

// Symbol holds a parsed ELF64 symbol entry.
type Symbol struct {
	Name  string
	Bind  string
	Type  string
	Value uint64
	Size  uint64
}

// Relocation holds a parsed ELF64 RELA relocation entry.
type Relocation struct {
	Section string
	Offset  uint64
	Type    uint32
	Symbol  string
	Addend  int64
}

// HardeningReport describes binary mitigation status.
type HardeningReport struct {
	PIE      string // "true", "dso", "false"
	NX       bool
	RELRO    string // "full", "partial", "none"
	Canary   bool
	Stripped bool
}

// ELF64 holds the validated structure of an ELF64 binary.
type ELF64 struct {
	Class          string
	Endian         string
	Order          byteOrder
	Type           uint16
	Machine        uint16
	Entry          uint64
	ProgramHeaders []ProgramHeader
	Sections       []SectionHeader
	Needed         []string
	Symbols        []Symbol
	Relocations    []Relocation
	Hardening      HardeningReport
	HasBindNow     bool
	DynFlags       uint64
	DynFlags1      uint64
	HasDynFlags    bool
	HasDynFlags1   bool
}

// ParseELF64 strictly bounds-checks and parses an ELF64 binary.
func ParseELF64(buf []byte) (*ELF64, error) {
	hdr, err := safeSlice(buf, 0, 64)
	if err != nil {
		return nil, fmt.Errorf("E_BAD_HEADER: %w", err)
	}
	if hdr[0] != 0x7F || hdr[1] != 'E' || hdr[2] != 'L' || hdr[3] != 'F' {
		return nil, errors.New("E_BAD_MAGIC: missing ELF magic")
	}
	if hdr[4] != 2 {
		return nil, fmt.Errorf("E_BAD_CLASS: expected ELF64 (2), got %d", hdr[4])
	}
	var order byteOrder
	endianStr := "little"
	switch hdr[5] {
	case 1:
		order = orderLE
	case 2:
		order = orderBE
		endianStr = "big"
	default:
		return nil, fmt.Errorf("E_BAD_ENDIAN: invalid EI_DATA %d", hdr[5])
	}

	eType := r16(hdr[16:18], order)
	eMachine := r16(hdr[18:20], order)
	eEntry := r64(hdr[24:32], order)
	ePhoff := r64(hdr[32:40], order)
	eShoff := r64(hdr[40:48], order)
	ePhentsize := r16(hdr[54:56], order)
	ePhnum := r16(hdr[56:58], order)
	eShentsize := r16(hdr[58:60], order)
	eShnum := r16(hdr[60:62], order)
	eShstrndx := r16(hdr[62:64], order)

	elf := &ELF64{
		Class:   "ELF64",
		Endian:  endianStr,
		Order:   order,
		Type:    eType,
		Machine: eMachine,
		Entry:   eEntry,
	}

	if ePhnum > 0 {
		if ePhentsize < 56 {
			return nil, errors.New("E_BAD_PHENT: e_phentsize < 56")
		}
		phBytes, err := safeMulU64(uint64(ePhnum), uint64(ePhentsize))
		if err != nil {
			return nil, err
		}
		phRaw, err := safeSlice(buf, ePhoff, phBytes)
		if err != nil {
			return nil, fmt.Errorf("E_PHDR_OOB: %w", err)
		}
		elf.ProgramHeaders = make([]ProgramHeader, ePhnum)
		for i := 0; i < int(ePhnum); i++ {
			ent := phRaw[i*int(ePhentsize):]
			ph := ProgramHeader{
				Type:   r32(ent[0:4], order),
				Flags:  r32(ent[4:8], order),
				Offset: r64(ent[8:16], order),
				VAddr:  r64(ent[16:24], order),
				FileSz: r64(ent[32:40], order),
				MemSz:  r64(ent[40:48], order),
			}
			// Bounds-check segment payload if backed in file (PT_LOAD / PT_INTERP / PT_DYNAMIC)
			if ph.FileSz > 0 && (ph.Type == ptLoad || ph.Type == ptInterp || ph.Type == ptDynamic) {
				if _, err := safeSlice(buf, ph.Offset, ph.FileSz); err != nil {
					return nil, fmt.Errorf("E_SEG_OOB: segment[%d] %w", i, err)
				}
			}
			elf.ProgramHeaders[i] = ph
		}
	}

	if eShnum > 0 {
		if eShentsize < 64 {
			return nil, errors.New("E_BAD_SHENT: e_shentsize < 64")
		}
		shBytes, err := safeMulU64(uint64(eShnum), uint64(eShentsize))
		if err != nil {
			return nil, err
		}
		shRaw, err := safeSlice(buf, eShoff, shBytes)
		if err != nil {
			return nil, fmt.Errorf("E_SHDR_OOB: %w", err)
		}
		elf.Sections = make([]SectionHeader, eShnum)
		for i := 0; i < int(eShnum); i++ {
			ent := shRaw[i*int(eShentsize):]
			sh := SectionHeader{
				NameIdx: r32(ent[0:4], order),
				Type:    r32(ent[4:8], order),
				Flags:   r64(ent[8:16], order),
				Addr:    r64(ent[16:24], order),
				Offset:  r64(ent[24:32], order),
				Size:    r64(ent[32:40], order),
				Link:    r32(ent[40:44], order),
				Info:    r32(ent[44:48], order),
				EntSize: r64(ent[56:64], order),
			}
			if sh.Type != 8 && sh.Type != shtNull && sh.Size > 0 { // 8 = SHT_NOBITS
				if _, err := safeSlice(buf, sh.Offset, sh.Size); err != nil {
					return nil, fmt.Errorf("E_SEC_OOB: section[%d] %w", i, err)
				}
			}
			elf.Sections[i] = sh
		}

		// Validate sh_link cycles & bounds across all sections.
		for i := range elf.Sections {
			if err := validateShLinkChain(elf.Sections, i); err != nil {
				return nil, err
			}
		}

		// Resolve section names from .shstrtab
		var shstr []byte
		if eShstrndx != 0 && int(eShstrndx) < len(elf.Sections) {
			stSec := elf.Sections[eShstrndx]
			if stSec.Type != shtStrtab && stSec.Size > 0 {
				return nil, errors.New("E_BAD_SHSTRTAB: e_shstrndx section is not SHT_STRTAB")
			}
			if stSec.Size > 0 {
				shstr, err = safeSlice(buf, stSec.Offset, stSec.Size)
				if err != nil {
					return nil, err
				}
				if shstr[len(shstr)-1] != 0 {
					return nil, errors.New("E_UNTERM_STR: .shstrtab not NUL-terminated")
				}
			}
		} else if eShstrndx >= eShnum && eShstrndx != 0xFFFF {
			return nil, fmt.Errorf("E_SHSTRNDX_OOB: %d >= %d", eShstrndx, eShnum)
		}

		for i := range elf.Sections {
			if len(shstr) > 0 {
				name, err := readSafeCString(shstr, uint64(elf.Sections[i].NameIdx))
				if err != nil {
					return nil, fmt.Errorf("section[%d] name: %w", i, err)
				}
				elf.Sections[i].Name = name
			}
		}

		// Validate all SHT_STRTAB sections are NUL-terminated when non-empty.
		for i, sh := range elf.Sections {
			if sh.Type == shtStrtab && sh.Size > 0 {
				stBytes, err := safeSlice(buf, sh.Offset, sh.Size)
				if err != nil {
					return nil, err
				}
				if stBytes[len(stBytes)-1] != 0 {
					return nil, fmt.Errorf("E_UNTERM_STR: strtab section[%d] %q lacks trailing NUL", i, sh.Name)
				}
			}
		}

		// Parse .dynamic, .symtab/.dynsym, .rela.*
		for i, sh := range elf.Sections {
			switch sh.Type {
			case shtDynamic:
				if err := parseDynamicSection(elf, buf, sh); err != nil {
					return nil, fmt.Errorf("section[%d] dynamic: %w", i, err)
				}
			case shtSymtab, shtDynsym:
				if err := parseSymbolSection(elf, buf, sh); err != nil {
					return nil, fmt.Errorf("section[%d] symtab: %w", i, err)
				}
			case shtRela:
				if err := parseRelaSection(elf, buf, sh); err != nil {
					return nil, fmt.Errorf("section[%d] rela: %w", i, err)
				}
			}
		}
	}

	// Also parse PT_DYNAMIC if no SHT_DYNAMIC section existed
	if len(elf.Needed) == 0 && !elf.HasBindNow && !elf.HasDynFlags && !elf.HasDynFlags1 {
		for _, ph := range elf.ProgramHeaders {
			if ph.Type == ptDynamic && ph.FileSz > 0 {
				dynBytes, err := safeSlice(buf, ph.Offset, ph.FileSz)
				if err == nil {
					parseDynamicBytes(elf, dynBytes, nil)
				}
			}
		}
	}

	elf.Hardening = AuditHardening(elf)
	return elf, nil
}

func validateShLinkChain(secs []SectionHeader, start int) error {
	var visited [16]int
	depth := 0
	cur := start
	for {
		link := secs[cur].Link
		if link == 0 {
			return nil
		}
		if int(link) >= len(secs) {
			return fmt.Errorf("E_SHLINK_OOB: section[%d].sh_link=%d >= %d", cur, link, len(secs))
		}
		if int(link) == cur {
			return fmt.Errorf("E_SHLINK_CYCLE: self-loop at section[%d]", cur)
		}
		for k := 0; k < depth; k++ {
			if visited[k] == int(link) {
				return fmt.Errorf("E_SHLINK_CYCLE: cycle involving section[%d]", link)
			}
		}
		if depth >= len(visited) {
			return errors.New("E_SHLINK_DEPTH: sh_link chain exceeded 16")
		}
		visited[depth] = cur
		depth++
		cur = int(link)
	}
}

func parseDynamicSection(elf *ELF64, buf []byte, sh SectionHeader) error {
	if sh.Size == 0 {
		return nil
	}
	if sh.Size%16 != 0 {
		return errors.New("E_BAD_DYN: dynamic size not multiple of 16")
	}
	dynBytes, err := safeSlice(buf, sh.Offset, sh.Size)
	if err != nil {
		return err
	}
	var strTbl []byte
	if int(sh.Link) < len(elf.Sections) && elf.Sections[sh.Link].Size > 0 {
		strTbl, err = safeSlice(buf, elf.Sections[sh.Link].Offset, elf.Sections[sh.Link].Size)
		if err != nil {
			return err
		}
	}
	return parseDynamicBytes(elf, dynBytes, strTbl)
}

func parseDynamicBytes(elf *ELF64, dynBytes, strTbl []byte) error {
	for off := 0; off+16 <= len(dynBytes); off += 16 {
		tag := int64(r64(dynBytes[off:off+8], elf.Order))
		val := r64(dynBytes[off+8:off+16], elf.Order)
		if tag == dtNull {
			break
		}
		switch tag {
		case dtNeeded:
			if len(strTbl) > 0 {
				s, err := readSafeCString(strTbl, val)
				if err != nil {
					return err
				}
				elf.Needed = append(elf.Needed, s)
			}
		case dtBindNow:
			elf.HasBindNow = true
		case dtFlags:
			elf.HasDynFlags = true
			elf.DynFlags = val
		case dtFlags1:
			elf.HasDynFlags1 = true
			elf.DynFlags1 = val
		}
	}
	return nil
}

func parseSymbolSection(elf *ELF64, buf []byte, sh SectionHeader) error {
	if sh.Size == 0 {
		return nil
	}
	entSz := sh.EntSize
	if entSz == 0 {
		entSz = 24
	}
	if entSz < 24 || sh.Size%entSz != 0 {
		return errors.New("E_BAD_SYMTAB: invalid symbol entry size")
	}
	symBytes, err := safeSlice(buf, sh.Offset, sh.Size)
	if err != nil {
		return err
	}
	var strTbl []byte
	if int(sh.Link) < len(elf.Sections) && elf.Sections[sh.Link].Size > 0 {
		strTbl, err = safeSlice(buf, elf.Sections[sh.Link].Offset, elf.Sections[sh.Link].Size)
		if err != nil {
			return err
		}
	}
	cnt := int(sh.Size / entSz)
	for i := 0; i < cnt; i++ {
		ent := symBytes[i*int(entSz):]
		stName := r32(ent[0:4], elf.Order)
		stInfo := ent[4]
		stVal := r64(ent[8:16], elf.Order)
		stSz := r64(ent[16:24], elf.Order)
		name := ""
		if len(strTbl) > 0 && stName != 0 {
			name, err = readSafeCString(strTbl, uint64(stName))
			if err != nil {
				return err
			}
		}
		if i == 0 && name == "" && stVal == 0 && stSz == 0 {
			continue // STN_UNDEF
		}
		elf.Symbols = append(elf.Symbols, Symbol{
			Name:  name,
			Bind:  symBindName(stInfo >> 4),
			Type:  symTypeName(stInfo & 0xF),
			Value: stVal,
			Size:  stSz,
		})
	}
	return nil
}

func parseRelaSection(elf *ELF64, buf []byte, sh SectionHeader) error {
	if sh.Size == 0 {
		return nil
	}
	entSz := sh.EntSize
	if entSz == 0 {
		entSz = 24
	}
	if entSz < 24 || sh.Size%entSz != 0 {
		return errors.New("E_BAD_RELA: invalid rela entry size")
	}
	relaBytes, err := safeSlice(buf, sh.Offset, sh.Size)
	if err != nil {
		return err
	}

	// Resolve associated symtab + strtab if sh.Link points to a symtab.
	var symBytes, strTbl []byte
	var symEntSz uint64
	if int(sh.Link) < len(elf.Sections) {
		symSec := elf.Sections[sh.Link]
		if (symSec.Type == shtSymtab || symSec.Type == shtDynsym) && symSec.Size > 0 {
			symEntSz = symSec.EntSize
			if symEntSz == 0 {
				symEntSz = 24
			}
			if symEntSz >= 24 {
				symBytes, err = safeSlice(buf, symSec.Offset, symSec.Size)
				if err != nil {
					return err
				}
				if int(symSec.Link) < len(elf.Sections) && elf.Sections[symSec.Link].Size > 0 {
					strTbl, err = safeSlice(buf, elf.Sections[symSec.Link].Offset, elf.Sections[symSec.Link].Size)
					if err != nil {
						return err
					}
				}
			}
		}
	}

	cnt := int(sh.Size / entSz)
	for i := 0; i < cnt; i++ {
		ent := relaBytes[i*int(entSz):]
		rOff := r64(ent[0:8], elf.Order)
		rInfo := r64(ent[8:16], elf.Order)
		rAdd := int64(r64(ent[16:24], elf.Order))
		symIdx := uint32(rInfo >> 32)
		rType := uint32(rInfo & 0xFFFFFFFF)

		symName := ""
		if len(symBytes) > 0 && symIdx > 0 {
			sOff := uint64(symIdx) * symEntSz
			if sOff+24 <= uint64(len(symBytes)) && len(strTbl) > 0 {
				stName := r32(symBytes[sOff:sOff+4], elf.Order)
				if stName != 0 {
					symName, err = readSafeCString(strTbl, uint64(stName))
					if err != nil {
						return err
					}
				}
			}
		}
		elf.Relocations = append(elf.Relocations, Relocation{
			Section: sh.Name,
			Offset:  rOff,
			Type:    rType,
			Symbol:  symName,
			Addend:  rAdd,
		})
	}
	return nil
}

// AuditHardening evaluates security hardening properties of an ELF64.
func AuditHardening(elf *ELF64) HardeningReport {
	var rep HardeningReport
	hasInterp := false
	hasRelro := false
	for _, ph := range elf.ProgramHeaders {
		switch ph.Type {
		case ptInterp:
			hasInterp = true
		case ptGnuStack:
			if (ph.Flags & pfX) == 0 {
				rep.NX = true
			}
		case ptGnuRelro:
			hasRelro = true
		}
	}

	switch elf.Type {
	case 3: // ET_DYN
		if hasInterp || (elf.DynFlags1&df1Pie) != 0 {
			rep.PIE = "true"
		} else {
			rep.PIE = "dso"
		}
	default:
		rep.PIE = "false"
	}

	if hasRelro {
		if elf.HasBindNow || (elf.DynFlags&dfBindNow) != 0 || (elf.DynFlags1&df1Now) != 0 {
			rep.RELRO = "full"
		} else {
			rep.RELRO = "partial"
		}
	} else {
		rep.RELRO = "none"
	}

	rep.Stripped = true
	for _, sh := range elf.Sections {
		if sh.Type == shtSymtab {
			rep.Stripped = false
			break
		}
	}

	for _, sym := range elf.Symbols {
		if sym.Name == "__stack_chk_fail" || sym.Name == "__stack_chk_guard" {
			rep.Canary = true
			break
		}
	}
	return rep
}

// AsmLine represents one disassembled RV32 instruction.
type AsmLine struct {
	Addr uint32
	Word uint32
	Asm  string
}

// DisassembleRV32Text parses an ELF32/ELF64 RISC-V (e_machine=243) binary and disassembles .text via #87 rv32x.
func DisassembleRV32Text(buf []byte) ([]AsmLine, error) {
	hdr, err := safeSlice(buf, 0, 52)
	if err != nil {
		return nil, fmt.Errorf("E_BAD_HEADER: %w", err)
	}
	if hdr[0] != 0x7F || hdr[1] != 'E' || hdr[2] != 'L' || hdr[3] != 'F' {
		return nil, errors.New("E_BAD_MAGIC")
	}
	cls := hdr[4]
	if hdr[5] != 1 {
		return nil, errors.New("disasm requires little-endian ELF")
	}
	eMachine := r16(hdr[18:20], orderLE)
	if eMachine != 243 {
		return nil, fmt.Errorf("disasm requires RISC-V (e_machine=243), got %d", eMachine)
	}

	var textAddr, textOff, textSize uint64
	found := false

	if cls == 1 {
		eShoff := uint64(r32(hdr[32:36], orderLE))
		eShentsize := r16(hdr[46:48], orderLE)
		eShnum := r16(hdr[48:50], orderLE)
		eShstrndx := r16(hdr[50:52], orderLE)
		if eShnum == 0 || eShentsize < 40 {
			return nil, errors.New("no section headers in ELF32")
		}
		shBytes, err := safeMulU64(uint64(eShnum), uint64(eShentsize))
		if err != nil {
			return nil, err
		}
		shRaw, err := safeSlice(buf, eShoff, shBytes)
		if err != nil {
			return nil, err
		}
		var shstr []byte
		if eShstrndx < eShnum {
			stEnt := shRaw[int(eShstrndx)*int(eShentsize):]
			stOff := uint64(r32(stEnt[16:20], orderLE))
			stSz := uint64(r32(stEnt[20:24], orderLE))
			shstr, err = safeSlice(buf, stOff, stSz)
			if err != nil {
				return nil, err
			}
		}
		for i := 0; i < int(eShnum); i++ {
			ent := shRaw[i*int(eShentsize):]
			nameIdx := r32(ent[0:4], orderLE)
			if len(shstr) > 0 {
				name, err := readSafeCString(shstr, uint64(nameIdx))
				if err == nil && name == ".text" {
					textAddr = uint64(r32(ent[12:16], orderLE))
					textOff = uint64(r32(ent[16:20], orderLE))
					textSize = uint64(r32(ent[20:24], orderLE))
					found = true
					break
				}
			}
		}
	} else if cls == 2 {
		elf, err := ParseELF64(buf)
		if err != nil {
			return nil, err
		}
		for _, sh := range elf.Sections {
			if sh.Name == ".text" {
				textAddr = sh.Addr
				textOff = sh.Offset
				textSize = sh.Size
				found = true
				break
			}
		}
	} else {
		return nil, errors.New("E_BAD_CLASS")
	}

	if !found {
		return nil, errors.New("missing .text section")
	}
	textBytes, err := safeSlice(buf, textOff, textSize)
	if err != nil {
		return nil, err
	}
	out := make([]AsmLine, 0, len(textBytes)/4)
	for off := 0; off+4 <= len(textBytes); off += 4 {
		w := r32(textBytes[off:off+4], orderLE)
		pc := uint32(textAddr + uint64(off))
		out = append(out, AsmLine{
			Addr: pc,
			Word: w,
			Asm:  rv32x.FormatAsm(pc, w),
		})
	}
	return out, nil
}

// ToJSON converts ELF64 into the canonical #88 inspect JSON value.
func (e *ELF64) ToJSON() *jsonx.Value {
	obj := jsonx.ObjectVal()
	obj.ObjSet("class", jsonx.StringVal(e.Class))
	obj.ObjSet("endian", jsonx.StringVal(e.Endian))
	obj.ObjSet("type", jsonx.StringVal(elfTypeName(e.Type)))
	obj.ObjSet("machine", jsonx.StringVal(elfMachineName(e.Machine)))
	obj.ObjSet("entry", jsonx.StringVal(fmt.Sprintf("0x%x", e.Entry)))

	phs := make([]*jsonx.Value, len(e.ProgramHeaders))
	for i, ph := range e.ProgramHeaders {
		p := jsonx.ObjectVal()
		p.ObjSet("type", jsonx.StringVal(ptTypeName(ph.Type)))
		p.ObjSet("flags", jsonx.StringVal(pfFlagsStr(ph.Flags)))
		p.ObjSet("offset", jsonx.UintVal(ph.Offset))
		p.ObjSet("vaddr", jsonx.UintVal(ph.VAddr))
		p.ObjSet("filesz", jsonx.UintVal(ph.FileSz))
		p.ObjSet("memsz", jsonx.UintVal(ph.MemSz))
		phs[i] = p
	}
	obj.ObjSet("program_headers", jsonx.ArrayVal(phs))

	secs := make([]*jsonx.Value, len(e.Sections))
	for i, sh := range e.Sections {
		s := jsonx.ObjectVal()
		s.ObjSet("name", jsonx.StringVal(sh.Name))
		s.ObjSet("type", jsonx.StringVal(shTypeName(sh.Type)))
		s.ObjSet("addr", jsonx.UintVal(sh.Addr))
		s.ObjSet("offset", jsonx.UintVal(sh.Offset))
		s.ObjSet("size", jsonx.UintVal(sh.Size))
		secs[i] = s
	}
	obj.ObjSet("sections", jsonx.ArrayVal(secs))

	needed := make([]*jsonx.Value, len(e.Needed))
	for i, nd := range e.Needed {
		needed[i] = jsonx.StringVal(nd)
	}
	obj.ObjSet("needed", jsonx.ArrayVal(needed))

	syms := make([]*jsonx.Value, len(e.Symbols))
	for i, sym := range e.Symbols {
		sv := jsonx.ObjectVal()
		sv.ObjSet("name", jsonx.StringVal(sym.Name))
		sv.ObjSet("bind", jsonx.StringVal(sym.Bind))
		sv.ObjSet("type", jsonx.StringVal(sym.Type))
		sv.ObjSet("value", jsonx.UintVal(sym.Value))
		sv.ObjSet("size", jsonx.UintVal(sym.Size))
		syms[i] = sv
	}
	obj.ObjSet("symbols", jsonx.ArrayVal(syms))

	relas := make([]*jsonx.Value, len(e.Relocations))
	for i, rel := range e.Relocations {
		rv := jsonx.ObjectVal()
		rv.ObjSet("section", jsonx.StringVal(rel.Section))
		rv.ObjSet("offset", jsonx.UintVal(rel.Offset))
		rv.ObjSet("type", jsonx.UintVal(uint64(rel.Type)))
		rv.ObjSet("symbol", jsonx.StringVal(rel.Symbol))
		rv.ObjSet("addend", jsonx.IntVal(rel.Addend))
		relas[i] = rv
	}
	obj.ObjSet("relocations", jsonx.ArrayVal(relas))

	hard := jsonx.ObjectVal()
	switch e.Hardening.PIE {
	case "true":
		hard.ObjSet("pie", jsonx.BoolVal(true))
	case "false":
		hard.ObjSet("pie", jsonx.BoolVal(false))
	default:
		hard.ObjSet("pie", jsonx.StringVal(e.Hardening.PIE))
	}
	hard.ObjSet("nx", jsonx.BoolVal(e.Hardening.NX))
	hard.ObjSet("relro", jsonx.StringVal(e.Hardening.RELRO))
	hard.ObjSet("canary", jsonx.BoolVal(e.Hardening.Canary))
	hard.ObjSet("stripped", jsonx.BoolVal(e.Hardening.Stripped))
	obj.ObjSet("hardening", hard)

	return obj
}

func writeJSONStr(bw *bufio.Writer, s string) {
	_ = bw.WriteByte('"')
	const hex = "0123456789abcdef"
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch c {
		case '"':
			_, _ = bw.WriteString(`\"`)
		case '\\':
			_, _ = bw.WriteString(`\\`)
		case '\b':
			_, _ = bw.WriteString(`\b`)
		case '\f':
			_, _ = bw.WriteString(`\f`)
		case '\n':
			_, _ = bw.WriteString(`\n`)
		case '\r':
			_, _ = bw.WriteString(`\r`)
		case '\t':
			_, _ = bw.WriteString(`\t`)
		default:
			if c < 0x20 {
				_, _ = bw.WriteString(`\u00`)
				_ = bw.WriteByte(hex[c>>4])
				_ = bw.WriteByte(hex[c&0xF])
			} else {
				_ = bw.WriteByte(c)
			}
		}
	}
	_ = bw.WriteByte('"')
}

// WriteInspectJSON streams canonical JCS JSON for ELF64 inspect directly to w without materializing a large AST.
func (e *ELF64) WriteInspectJSON(w io.Writer) error {
	bw := bufio.NewWriterSize(w, 65536)
	var numBuf [32]byte
	writeUint := func(v uint64) {
		b := strconv.AppendUint(numBuf[:0], v, 10)
		_, _ = bw.Write(b)
	}
	writeInt := func(v int64) {
		b := strconv.AppendInt(numBuf[:0], v, 10)
		_, _ = bw.Write(b)
	}
	writeBool := func(v bool) {
		if v {
			_, _ = bw.WriteString("true")
		} else {
			_, _ = bw.WriteString("false")
		}
	}

	_, _ = bw.WriteString(`{"class":`)
	writeJSONStr(bw, e.Class)
	_, _ = bw.WriteString(`,"endian":`)
	writeJSONStr(bw, e.Endian)
	_, _ = bw.WriteString(`,"entry":`)
	writeJSONStr(bw, fmt.Sprintf("0x%x", e.Entry))

	_, _ = bw.WriteString(`,"hardening":{"canary":`)
	writeBool(e.Hardening.Canary)
	_, _ = bw.WriteString(`,"nx":`)
	writeBool(e.Hardening.NX)
	_, _ = bw.WriteString(`,"pie":`)
	switch e.Hardening.PIE {
	case "true":
		_, _ = bw.WriteString("true")
	case "false":
		_, _ = bw.WriteString("false")
	default:
		writeJSONStr(bw, e.Hardening.PIE)
	}
	_, _ = bw.WriteString(`,"relro":`)
	writeJSONStr(bw, e.Hardening.RELRO)
	_, _ = bw.WriteString(`,"stripped":`)
	writeBool(e.Hardening.Stripped)
	_ = bw.WriteByte('}')

	_, _ = bw.WriteString(`,"machine":`)
	writeJSONStr(bw, elfMachineName(e.Machine))

	_, _ = bw.WriteString(`,"needed":[`)
	for i, nd := range e.Needed {
		if i > 0 {
			_ = bw.WriteByte(',')
		}
		writeJSONStr(bw, nd)
	}
	_ = bw.WriteByte(']')

	_, _ = bw.WriteString(`,"program_headers":[`)
	for i, ph := range e.ProgramHeaders {
		if i > 0 {
			_ = bw.WriteByte(',')
		}
		_, _ = bw.WriteString(`{"filesz":`)
		writeUint(ph.FileSz)
		_, _ = bw.WriteString(`,"flags":`)
		writeJSONStr(bw, pfFlagsStr(ph.Flags))
		_, _ = bw.WriteString(`,"memsz":`)
		writeUint(ph.MemSz)
		_, _ = bw.WriteString(`,"offset":`)
		writeUint(ph.Offset)
		_, _ = bw.WriteString(`,"type":`)
		writeJSONStr(bw, ptTypeName(ph.Type))
		_, _ = bw.WriteString(`,"vaddr":`)
		writeUint(ph.VAddr)
		_ = bw.WriteByte('}')
	}
	_ = bw.WriteByte(']')

	_, _ = bw.WriteString(`,"relocations":[`)
	for i, rel := range e.Relocations {
		if i > 0 {
			_ = bw.WriteByte(',')
		}
		_, _ = bw.WriteString(`{"addend":`)
		writeInt(rel.Addend)
		_, _ = bw.WriteString(`,"offset":`)
		writeUint(rel.Offset)
		_, _ = bw.WriteString(`,"section":`)
		writeJSONStr(bw, rel.Section)
		_, _ = bw.WriteString(`,"symbol":`)
		writeJSONStr(bw, rel.Symbol)
		_, _ = bw.WriteString(`,"type":`)
		writeUint(uint64(rel.Type))
		_ = bw.WriteByte('}')
	}
	_ = bw.WriteByte(']')

	_, _ = bw.WriteString(`,"sections":[`)
	for i, sh := range e.Sections {
		if i > 0 {
			_ = bw.WriteByte(',')
		}
		_, _ = bw.WriteString(`{"addr":`)
		writeUint(sh.Addr)
		_, _ = bw.WriteString(`,"name":`)
		writeJSONStr(bw, sh.Name)
		_, _ = bw.WriteString(`,"offset":`)
		writeUint(sh.Offset)
		_, _ = bw.WriteString(`,"size":`)
		writeUint(sh.Size)
		_, _ = bw.WriteString(`,"type":`)
		writeJSONStr(bw, shTypeName(sh.Type))
		_ = bw.WriteByte('}')
	}
	_ = bw.WriteByte(']')

	_, _ = bw.WriteString(`,"symbols":[`)
	for i, sym := range e.Symbols {
		if i > 0 {
			_ = bw.WriteByte(',')
		}
		_, _ = bw.WriteString(`{"bind":`)
		writeJSONStr(bw, sym.Bind)
		_, _ = bw.WriteString(`,"name":`)
		writeJSONStr(bw, sym.Name)
		_, _ = bw.WriteString(`,"size":`)
		writeUint(sym.Size)
		_, _ = bw.WriteString(`,"type":`)
		writeJSONStr(bw, sym.Type)
		_, _ = bw.WriteString(`,"value":`)
		writeUint(sym.Value)
		_ = bw.WriteByte('}')
	}
	_ = bw.WriteByte(']')

	_, _ = bw.WriteString(`,"type":`)
	writeJSONStr(bw, elfTypeName(e.Type))
	_, _ = bw.WriteString("}\n")
	return bw.Flush()
}

func elfTypeName(t uint16) string {
	switch t {
	case 1:
		return "ET_REL"
	case 2:
		return "ET_EXEC"
	case 3:
		return "ET_DYN"
	case 4:
		return "ET_CORE"
	default:
		return fmt.Sprintf("ET_0x%x", t)
	}
}

func elfMachineName(m uint16) string {
	switch m {
	case 62:
		return "x86-64"
	case 183:
		return "AArch64"
	case 243:
		return "RISC-V"
	default:
		return fmt.Sprintf("EM_%d", m)
	}
}

func ptTypeName(t uint32) string {
	switch t {
	case ptLoad:
		return "PT_LOAD"
	case ptDynamic:
		return "PT_DYNAMIC"
	case ptInterp:
		return "PT_INTERP"
	case ptGnuStack:
		return "PT_GNU_STACK"
	case ptGnuRelro:
		return "PT_GNU_RELRO"
	default:
		return fmt.Sprintf("PT_0x%x", t)
	}
}

func pfFlagsStr(f uint32) string {
	b := [3]byte{'-', '-', '-'}
	if f&pfR != 0 {
		b[0] = 'R'
	}
	if f&pfW != 0 {
		b[1] = 'W'
	}
	if f&pfX != 0 {
		b[2] = 'X'
	}
	return string(b[:])
}

func shTypeName(t uint32) string {
	switch t {
	case shtNull:
		return "SHT_NULL"
	case shtProgbits:
		return "SHT_PROGBITS"
	case shtSymtab:
		return "SHT_SYMTAB"
	case shtStrtab:
		return "SHT_STRTAB"
	case shtRela:
		return "SHT_RELA"
	case shtDynamic:
		return "SHT_DYNAMIC"
	case 8:
		return "SHT_NOBITS"
	case shtDynsym:
		return "SHT_DYNSYM"
	default:
		return fmt.Sprintf("SHT_0x%x", t)
	}
}

func symBindName(b uint8) string {
	switch b {
	case 0:
		return "LOCAL"
	case 1:
		return "GLOBAL"
	case 2:
		return "WEAK"
	default:
		return fmt.Sprintf("BIND_%d", b)
	}
}

func symTypeName(t uint8) string {
	switch t {
	case 0:
		return "NOTYPE"
	case 1:
		return "OBJECT"
	case 2:
		return "FUNC"
	case 3:
		return "SECTION"
	case 4:
		return "FILE"
	default:
		return fmt.Sprintf("STT_%d", t)
	}
}
