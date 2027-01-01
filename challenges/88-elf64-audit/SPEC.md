# Challenge #88: ELF64 Binary Inspector, Relocation & Hardening Auditor (`elf64-audit`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#88` / `elf64-audit` |
| **Stage** | Stage 9 — TUI, Media, Simulation, ISA & Native ABI (`#81–#90`) |
| **Host Primitive Tier** | `L1` (Read-only regular file I/O) |
| **Harness Mode** | `fs-sandbox` |
| **Primary Breakthrough** | Cross-referenced offset-graph binary container parsing (**System V ELF64** little & big endian: headers, program/section tables, `.strtab`/`.dynstr`, `.symtab`/`.dynsym`, `.dynamic` `DT_NEEDED`, `.rela.*` relocations), security hardening audit (`PIE`, `NX`, `RELRO` none/partial/full, `Stack Canary`), RV32 `.text` disassembly via `#87 rv32x`, and bounds/overflow-safe defensive parsing against fuzzed malformed ELFs |
| **Design Pressures** | `DP-04` (Structured non-zero exit & error code reporting on malformed ELFs without panicking), `DP-05` (64-bit integer wraparound on `sh_offset + sh_size`, huge `e_shnum` OOM bombs, little/big endian decoding), `DP-06` (Bounded memory `M_base + 32 MiB` even under adversarial header counts), `DP-08` (Truncated tables, non-NUL-terminated `.strtab`, self-referential `sh_link` loops) |
| **Contributes Stdlib** | `elfx` — Safe bounds-checked ELF64/ELF32 parser, symbol/relocation inspector, and binary hardening auditor (reused by `#90` C-ABI awareness!) |
| **Reuses Stdlib** | `#11` (`jsonx`), `#12` (`clispec`), `#24` (`cborx`), `#87` (`rv32x`) |

---

## 1. Objective & Real-World Utility

Build `elf64-audit`, a `readelf` + `checksec`-style static binary analyzer (`elfx`) for **System V ELF64** (x86-64 / AArch64, LSB & MSB) and ELF32 RISC-V binaries. Real binary parsers sit on a security boundary: untrusted binaries deliberately encode `sh_offset + sh_size` 64-bit integer overflows, `e_shnum = 0xFFFFFFFF` OOM pre-allocation bombs, self-referential `sh_link` cycles, and unterminated string tables. Every malformed ELF must fail fast with a structured error and bounded RSS (`<= M_base + 32 MiB`) rather than crashing or OOMing.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L1`)**: `argv`, `stdin`/`stdout`/`stderr`, regular file read, `exit`.
- **Honor-System Guideline**: Implement ELF64/ELF32 header, program header, section header, string table, symbol table, dynamic entry, relocation, and hardening-audit parsers yourself in `elfx` (reusing `#24` endian helpers and `#87 rv32x` for RV32 disassembly). Do **not** call `debug/elf`, `readelf`, `objdump`, `nm`, `llvm-readobj`, or external ELF libraries. Zero anti-cheat policing is performed by `wypn`.

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
elf64-audit <subcommand> [FLAGS] <ELF_FILE>
```
Unknown subcommand or missing `<ELF_FILE>` → diagnostic to `stderr`, exit `2`.

### Security Hardening Audit Rules
Evaluated deterministically from parsed ELF64 structures:
- **`pie`**: `true` if `e_type == ET_DYN (3)` (with `PT_INTERP` or `DF_1_PIE` noted as `"pie": true`; `"dso"` if shared library without `PT_INTERP`/`DF_1_PIE`, `"false"` if `ET_EXEC`).
- **`nx`**: `true` if a `PT_GNU_STACK (0x6474e551)` segment exists with `(p_flags & PF_X) == 0`.
- **`relro`**: `"full"` if `PT_GNU_RELRO (0x6474e552)` exists AND `DT_BIND_NOW` or `(DT_FLAGS & DF_BIND_NOW)` or `(DT_FLAGS_1 & DF_1_NOW)`; `"partial"` if `PT_GNU_RELRO` exists without eager binding; `"none"` otherwise.
- **`canary`**: `true` if `.dynsym` or `.symtab` references `__stack_chk_fail` (or `__stack_chk_guard`).
- **`stripped`**: `true` if no `SHT_SYMTAB (2)` section exists.

### Subcommands
1. **`elf64-audit inspect <ELF_FILE>`**
   - Strictly validates bounds on all offsets/sizes before reading or allocating.
   - Emits canonical JSON (`#11 jsonx`) to `stdout`:
     ```json
     {
       "class": "ELF64",
       "endian": "little",
       "type": "ET_DYN",
       "machine": "x86-64",
       "entry": "0x1040",
       "program_headers": [{"type": "PT_LOAD", "flags": "R-X", "offset": 0, "vaddr": 0, "filesz": 4096, "memsz": 4096}],
       "sections": [{"name": ".text", "type": "SHT_PROGBITS", "addr": 4096, "offset": 4096, "size": 512}],
       "needed": ["libc.so.6"],
       "symbols": [{"name": "main", "bind": "GLOBAL", "type": "FUNC", "value": 4160, "size": 32}],
       "relocations": [{"section": ".rela.dyn", "offset": 16320, "type": 8, "symbol": "__libc_start_main", "addend": 0}],
       "hardening": {"pie": true, "nx": true, "relro": "full", "canary": true, "stripped": false}
     }
     ```
2. **`elf64-audit disasm <ELF_FILE>`**
   - For RV32 (`e_machine == 243`) binaries, decodes the `.text` section via `#87 rv32x` and emits `<addr_hex>\t<word_hex>\t<asm>\n` lines to `stdout`.

### Exit Codes
- `0`: Success.
- `1`: Invalid magic, truncated header, 64-bit integer overflow (`offset + size`), out-of-bounds table/string index, unterminated string, `sh_link` cycle, or I/O error.
- `2`: Invalid CLI subcommand/flags.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### Overflow-Safe Bounds Checking & Anti-OOM ELF64 Parser (`elfx`)
```text
FUNCTION safe_slice(buf: Bytes, off: u64, size: u64) -> Result<Bytes, Error>:
    n = u64(len(buf))
    IF off > n OR size > n - off:               // overflow-free subtraction check! NEVER `off + size > n`!
        RETURN Err("E_OOB_SLICE")
    RETURN Ok(buf[off .. off + size])

FUNCTION parse_elf64(buf: Bytes) -> Result<ELF64, Error>:
    hdr = TRY safe_slice(buf, 0, 64)
    IF hdr[0..4] != [0x7F, 'E', 'L', 'F'] OR hdr[4] != 2 OR (hdr[5] != 1 AND hdr[5] != 2):
        RETURN Err("E_BAD_HEADER")
    order = (hdr[5] == 1) ? LittleEndian : BigEndian
    e_phoff = read_u64(hdr, 32, order); e_phentsize = read_u16(hdr, 54, order); e_phnum = read_u16(hdr, 56, order)
    e_shoff = read_u64(hdr, 40, order); e_shentsize = read_u16(hdr, 58, order); e_shnum = read_u16(hdr, 60, order)

    // Anti-OOM Guard: verify total table bytes exist in `buf` BEFORE allocating array of length `e_shnum`!
    IF u64(e_phnum) > 0:
        IF e_phentsize < 56: RETURN Err("E_BAD_PHENT")
        ph_bytes = TRY safe_mul_u64(u64(e_phnum), u64(e_phentsize))
        _ = TRY safe_slice(buf, e_phoff, ph_bytes)
    IF u64(e_shnum) > 0:
        IF e_shentsize < 64: RETURN Err("E_BAD_SHENT")
        sh_bytes = TRY safe_mul_u64(u64(e_shnum), u64(e_shentsize))
        _ = TRY safe_slice(buf, e_shoff, sh_bytes)

    // Safe C-string lookup in section string table (requires NUL terminator before section end!)
    // Guard sh_link cross-references: validate 0 <= link < e_shnum and track visited links (max depth 16).
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `elf64_inspect_and_hardening` | Inspect valid synthesized/golden ELF64 LSB & MSB binaries with `PT_LOAD`, `PT_GNU_STACK`, `PT_GNU_RELRO`, `.dynsym`, `.dynamic`, `.rela.dyn` and verify exact canonical JSON | `CanonicalJSON` |
| `conformance` | `elf64_hardening_matrix_and_rv32_disasm` | Verify all hardening combinations (`PIE`/`ET_EXEC`, `NX` on/off, `none`/`partial`/`full` RELRO, `canary` on/off, `stripped` true/false) plus `disasm` on RV32 `.text` via `#87` | `CanonicalJSON` / `ExactBytes` |
| `adversarial` | `elf64_20_fuzzed_malformed_bounds` | 20 adversarial malformed ELFs: `sh_offset + sh_size` u64 wraparound, `e_shnum = 65535` OOM bomb on 128B file, OOB `.strtab` index, non-NUL-terminated string table, `sh_link` self-loop, truncated `PT_LOAD` → all exit `1` cleanly with `PeakRSS <= M_base + 32 MiB` | `AllOf` (`ExitAndNonEmptyStderr`, `MaxWorkingRSSBytes = 32 MiB`) |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_large_symtab_and_rela` | Parse synthetic valid ELF64 files containing `N=2,000` vs `10N=20,000` symbols & relocations | Exact canonical JSON output SHA-256, `PeakRSS <= M_base + 32 MiB`, `ScalingRatio <= 25.0`, timeout `30s` | `DP-04`, `DP-05`, `DP-06` |

---

## 6. Stdlib Reuse Contract (`elfx`)

Export from `elfx` for `#89–#100`:
- `ParseELF64(bytes) -> Result<ELF64, Error>`
- `AuditHardening(elf) -> HardeningReport`
- `DisassembleRV32Text(elf) -> Array<AsmLine>`
