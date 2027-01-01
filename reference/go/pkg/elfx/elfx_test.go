package elfx

import "testing"

func w16LE(b []byte, v uint16) {
	b[0] = byte(v)
	b[1] = byte(v >> 8)
}
func w32LE(b []byte, v uint32) {
	b[0] = byte(v)
	b[1] = byte(v >> 8)
	b[2] = byte(v >> 16)
	b[3] = byte(v >> 24)
}
func w64LE(b []byte, v uint64) {
	w32LE(b[0:4], uint32(v))
	w32LE(b[4:8], uint32(v>>32))
}

func TestELF64BoundsAndHardening(t *testing.T) {
	// 1. Adversarial u64 overflow / OOM bomb: e_shnum = 65535 on 128-byte buffer
	bomb := make([]byte, 128)
	copy(bomb[0:4], "\x7fELF")
	bomb[4] = 2
	bomb[5] = 1
	w64LE(bomb[40:48], 64)   // e_shoff
	w16LE(bomb[58:60], 64)   // e_shentsize
	w16LE(bomb[60:62], 65535) // e_shnum
	if _, err := ParseELF64(bomb); err == nil {
		t.Fatal("expected error for e_shnum OOM bomb")
	}

	// 2. Valid minimal ELF64 with PT_INTERP, PT_GNU_STACK (RW), PT_GNU_RELRO, .dynsym (__stack_chk_fail)
	buf := make([]byte, 512)
	copy(buf[0:4], "\x7fELF")
	buf[4] = 2
	buf[5] = 1
	w16LE(buf[16:18], 3)  // ET_DYN
	w16LE(buf[18:20], 62) // x86-64
	w64LE(buf[24:32], 0x1040)
	w64LE(buf[32:40], 64)  // e_phoff
	w64LE(buf[40:48], 240) // e_shoff
	w16LE(buf[54:56], 56)  // e_phentsize
	w16LE(buf[56:58], 3)   // e_phnum
	w16LE(buf[58:60], 64)  // e_shentsize
	w16LE(buf[60:62], 3)   // e_shnum
	w16LE(buf[62:64], 1)   // e_shstrndx

	// PH 0: PT_INTERP
	w32LE(buf[64:68], ptInterp)
	// PH 1: PT_GNU_STACK (RW, no PF_X)
	w32LE(buf[64+56:64+60], ptGnuStack)
	w32LE(buf[64+60:64+64], pfR|pfW)
	// PH 2: PT_GNU_RELRO
	w32LE(buf[64+112:64+116], ptGnuRelro)

	// .shstrtab at offset 440..472
	copy(buf[440:], "\x00.shstrtab\x00.dynsym\x00")
	// SH 0: NULL
	// SH 1: .shstrtab
	sh1 := buf[240+64 : 240+128]
	w32LE(sh1[0:4], 1)
	w32LE(sh1[4:8], shtStrtab)
	w64LE(sh1[24:32], 440)
	w64LE(sh1[32:40], 32)
	// SH 2: .dynsym (link=1)
	sh2 := buf[240+128 : 240+192]
	w32LE(sh2[0:4], 11)
	w32LE(sh2[4:8], shtDynsym)
	w64LE(sh2[24:32], 472)
	w64LE(sh2[32:40], 24)
	w32LE(sh2[40:44], 1)
	w64LE(sh2[56:64], 24)

	elf, err := ParseELF64(buf)
	if err != nil {
		t.Fatalf("ParseELF64 valid: %v", err)
	}
	if elf.Hardening.PIE != "true" || !elf.Hardening.NX || elf.Hardening.RELRO != "partial" || !elf.Hardening.Stripped {
		t.Fatalf("unexpected hardening: %+v", elf.Hardening)
	}
}
