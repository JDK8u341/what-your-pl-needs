# Challenge #87: RISC-V RV32IM Hardware ISA Emulator & ELF Runner (`rv32im-emu`)

| Field | Value |
| :--- | :--- |
| **ID / Slug** | `#87` / `rv32im-emu` |
| **Stage** | Stage 9 — TUI, Media, Simulation, ISA & Native ABI (`#81–#90`) |
| **Host Primitive Tier** | `L1` (Regular ELF file read + `stdout`/`stderr` + exit code) |
| **Harness Mode** | `fs-sandbox` |
| **Primary Breakthrough** | Bit-exact **RISC-V RV32IM** instruction decoder (40 base RV32I + 8 M-extension instructions), 12/20-bit signed immediate sign-extension, 64-bit intermediate high multiplication (`MULH`/`MULHSU`/`MULHU`), specification-exact division edge cases (`x / 0 == -1`, `INT32_MIN / -1 == INT32_MIN` without host SIGFPE!), ELF32 `PT_LOAD` loader, and minimal `ECALL` host ABI |
| **Design Pressures** | `DP-05` (Signed vs unsigned shifts `SRA`/`SRL`, sign-extension, 64-bit multiply overflow, and RV32M divide-by-zero / `INT32_MIN / -1` edge rules), `DP-12` (Flat byte-addressed virtual RAM & tight fetch-decode-execute loop throughput across 2,000,000+ instructions), `DP-14` (Two's-complement bit-level fidelity matching official `riscv-tests`) |
| **Contributes Stdlib** | `rv32x` — RV32IM instruction decoder/disassembler, CPU state & memory bus, ELF32 loader, and `ECALL` runtime (reused by `#88` ELF64/RV32 `.text` disassembler & `#91` Wasm VM instruction dispatch!) |
| **Reuses Stdlib** | `#12` (`clispec`), `#24` (`cborx` little-endian decoders) |

---

## 1. Objective & Real-World Utility

Build `rv32im-emu`, a bit-accurate user-mode **RISC-V 32-bit (`RV32IM`)** ISA emulator and ELF32 loader (`rv32x`) capable of executing real C programs compiled with `riscv32-unknown-elf-gcc` as well as the official `riscv-tests` (`rv32ui-p-*` / `rv32um-p-*`) suite. Emulating a real hardware ISA strips away every high-level abstraction: sign extension, `x0` hardwiring, `AUIPC`/`JALR` alignment, `SRA` arithmetic shifts, and RV32M division edge cases must match silicon bit-for-bit.

---

## 2. Host Primitives & Honor-System Boundary

- **Allowed (`L1`)**: `argv`, `stdin`/`stdout`/`stderr`, regular file read, `exit`.
- **Honor-System Guideline**: Implement the ELF32 `PT_LOAD` parser, flat virtual memory, 32-bit instruction decoder, RV32I + RV32M ALU/branch/load-store/CSR-minimal execution loop, and `ECALL` syscall handler yourself in `rv32x`. Do **not** shell out to `qemu-riscv32`, `spike`, or bind external emulator libraries. Zero anti-cheat policing is performed by `wypn`.

---

## 3. Exact CLI & Wire Contract

### Invocation
```text
rv32im-emu <subcommand> [FLAGS] <ELF_FILE>
```
Unknown subcommand or invalid `--max-steps < 1` / `--mem-mb < 1` → diagnostic to `stderr`, exit `2`.

### ISA & Memory Specification (`RV32IM`)
1. **ELF32 Loader**:
   - Validates ELF32 little-endian RISC-V header (`\x7fELF`, `EI_CLASS=1`, `EI_DATA=1`, `e_machine=243` / `0xF3`).
   - Loads every `PT_LOAD` (`p_type == 1`) program header into flat virtual RAM (default 16 MiB, configurable `--mem-mb`), zero-filling `p_memsz - p_filesz` `.bss` bytes; out-of-bounds segment or truncated file → exit `1`.
   - Sets initial `pc = e_entry`, stack pointer `x2 (sp) = ram_size - 16`.
2. **All 48 RV32IM Instructions**:
   - **RV32I (40)**: `LUI`, `AUIPC`, `JAL`, `JALR`, `BEQ`, `BNE`, `BLT`, `BGE`, `BLTU`, `BGEU`, `LB`, `LH`, `LW`, `LBU`, `LHU`, `SB`, `SH`, `SW`, `ADDI`, `SLTI`, `SLTIU`, `XORI`, `ORI`, `ANDI`, `SLLI`, `SRLI`, `SRAI`, `ADD`, `SUB`, `SLL`, `SLT`, `SLTU`, `XOR`, `SRL`, `SRA`, `OR`, `AND`, `FENCE` (no-op), `ECALL`, `EBREAK` (halt). *(Also handle `CSRR*`/`MRET` minimally if `riscv-tests` binaries emit test preamble CSR reads/writes, e.g. `mhartid=0`.)*
   - **RV32M (8)**: `MUL`, `MULH` (signed×signed upper 32), `MULHSU` (signed×unsigned upper 32), `MULHU` (unsigned×unsigned upper 32), `DIV`, `DIVU`, `REM`, `REMU`.
   - **`x0` Hardwire Invariant**: Writes to `rd == 0` are strictly discarded (`regs[0] == 0` always).
   - **RV32M Division Edge Semantics**:
     - `DIV(x, 0) = -1` (`0xFFFFFFFF`), `DIVU(x, 0) = 0xFFFFFFFF`
     - `REM(x, 0) = x`, `REMU(x, 0) = x`
     - `DIV(0x80000000, -1) = 0x80000000`, `REM(0x80000000, -1) = 0` (MUST NOT trigger host integer divide-by-zero / overflow fault!)
3. **`ECALL` Host ABI**:
   - Linux/Newlib `ECALL` convention (`a7 = x17` syscall number):
     - `a7 == 64` (`SYS_write`): writes `a2` bytes from guest address `a1` to host `stdout` (if `a0 == 1`) or `stderr` (if `a0 == 2`); returns bytes written in `a0`.
     - `a7 == 93` (`SYS_exit`): halts emulation cleanly and exits with guest exit code `a0 & 0xFF` (or `0` when `--riscv-test` mode sees `gp (x3) == 1` pass / `(gp >> 1)` fail code!).

### Subcommands
1. **`rv32im-emu run [--max-steps <N>] [--mem-mb <M>] [--stats] [--riscv-test] <ELF_FILE>`**
   - Executes the ELF binary cleanly, streaming guest `SYS_write` output directly to host `stdout`/`stderr`.
   - `--stats`: emits `steps=<N> exit=<CODE>\n` to `stderr`.
   - Exceeding `--max-steps` or invalid instruction/out-of-bounds RAM access → diagnostic to `stderr`, exit `1` (or guest exit code on `SYS_exit`).
2. **`rv32im-emu trace [--max-steps <N>] <ELF_FILE>`**
   - Emits per-step execution trace lines (`<pc_hex>\t<inst_hex>\t<asm>\n`) to `stdout` (capped by `--max-steps`).

### Exit Codes
- Guest `SYS_exit` code (`0` on normal guest exit) for `run`.
- `1`: Invalid ELF32, illegal instruction, out-of-bounds memory access, or `--max-steps` exceeded.
- `2`: Invalid CLI subcommand/flags.

---

## 4. Paradigm-Agnostic Algorithm Pseudocode

### Bit-Exact RV32IM Decode & Edge-Safe ALU (`rv32x`)
```text
FUNCTION sext(val: u32, bits: int) -> i32:
    shift = 32 - bits
    RETURN i32(val << shift) >> shift          // arithmetic shift extends bit (bits-1)

FUNCTION rv32m_div_s(rs1: i32, rs2: i32) -> i32:
    IF rs2 == 0: RETURN -1                      // 0xFFFFFFFF per RISC-V Unprivileged Spec!
    IF rs1 == -2147483648 AND rs2 == -1: RETURN -2147483648
    RETURN rs1 / rs2                            // truncating toward zero

FUNCTION rv32m_rem_s(rs1: i32, rs2: i32) -> i32:
    IF rs2 == 0: RETURN rs1
    IF rs1 == -2147483648 AND rs2 == -1: RETURN 0
    RETURN rs1 % rs2

FUNCTION step_cpu(cpu: CPU) -> StepOutcome:
    IF (cpu.pc & 3) != 0 OR cpu.pc + 4 > len(cpu.ram): RETURN Trap(MisalignedOrFault)
    inst = read_u32_le(cpu.ram, cpu.pc)
    opcode = inst & 0x7F
    rd     = (inst >> 7) & 0x1F
    funct3 = (inst >> 12) & 0x7
    rs1    = (inst >> 15) & 0x1F
    rs2    = (inst >> 20) & 0x1F
    funct7 = (inst >> 25) & 0x7F
    next_pc = cpu.pc + 4

    MATCH opcode:
        0x37: set_reg(cpu, rd, inst & 0xFFFFF000)                           // LUI
        0x17: set_reg(cpu, rd, cpu.pc + (inst & 0xFFFFF000))                // AUIPC
        0x6F: imm_j = decode_j_imm(inst); set_reg(cpu, rd, next_pc); next_pc = cpu.pc + imm_j  // JAL
        0x67: imm_i = sext(inst >> 20, 12); t = (cpu.regs[rs1] + imm_i) & ~1; set_reg(cpu, rd, next_pc); next_pc = t // JALR
        0x63: IF branch_cond(funct3, cpu.regs[rs1], cpu.regs[rs2]): next_pc = cpu.pc + decode_b_imm(inst)
        0x03: addr = cpu.regs[rs1] + sext(inst >> 20, 12); set_reg(cpu, rd, load(cpu.ram, funct3, addr))
        0x23: addr = cpu.regs[rs1] + decode_s_imm(inst); store(cpu.ram, funct3, addr, cpu.regs[rs2])
        0x13: set_reg(cpu, rd, alu_imm(funct3, funct7, cpu.regs[rs1], inst))
        0x33: IF funct7 == 0x01: set_reg(cpu, rd, alu_muldiv(funct3, cpu.regs[rs1], cpu.regs[rs2]))
              ELSE:              set_reg(cpu, rd, alu_reg(funct3, funct7, cpu.regs[rs1], cpu.regs[rs2]))
        0x73: IF inst == 0x00000073: RETURN handle_ecall(cpu)
              ELSE IF inst == 0x00100073: RETURN Halt(0)
        _:    RETURN Trap(IllegalInstruction)
    cpu.regs[0] = 0
    cpu.pc = next_pc
    RETURN Continue
```

---

## 5. Automated Acceptance Test Matrix

### Gate 1 — Functional, Conformance & Adversarial Correctness
| Tier | Case ID | Description | Oracle |
| :--- | :--- | :--- | :--- |
| `smoke` | `rv32_ecall_hello_and_exit` | Synthesized ELF32 printing `"Hello RV32IM!\n"` via `ECALL 64` and exiting `0` via `ECALL 93` (and non-zero exit `42`) | `ExactBytes` |
| `conformance` | `rv32i_all_base_instructions` | Synthesized test ELFs covering all 40 RV32I ops (`SRA` negative sign-fill vs `SRL`, `SLTI`/`SLTIU`, `AUIPC`, `JALR` bit-0 clear, `LB`/`LH` sign-ext vs `LBU`/`LHU` zero-ext, `x0` immutability) | `ExactBytes` |
| `conformance` | `rv32m_mulh_and_div_edge_cases` | All 8 RV32M ops: 64-bit `MULH`/`MULHSU`/`MULHU` high halves, `DIV(x, 0) == -1`, `REM(x, 0) == x`, `DIV(INT32_MIN, -1) == INT32_MIN`, `REM(INT32_MIN, -1) == 0` | `ExactBytes` |
| `adversarial` | `rv32_illegal_oob_step_limit_and_bad_elf` | Illegal opcode, out-of-bounds load/store, `--max-steps 100` infinite loop, truncated ELF32 → exit `1` cleanly (zero host crash!) | `ExitAndNonEmptyStderr` |

### Gate 2 — Design Pressure
| Case ID | Workload | Pass Threshold | Targeted Pressure |
| :--- | :--- | :--- | :--- |
| `stress_2m_instructions_crc_sort` | Execute deterministic RV32IM ELF routines (CRC-32 + QuickSort) running `N=200,000` vs `10N=2,000,000` instructions | Exact expected `stdout` output & exit code, `PeakRSS <= M_base + 48 MiB`, `ScalingRatio <= 25.0`, timeout `45s` | `DP-05`, `DP-12`, `DP-14` |

---

## 6. Stdlib Reuse Contract (`rv32x`)

Export from `rv32x` for `#88–#100`:
- `DecodeInst(word uint32) -> (DecodedInst, ok)` & `FormatAsm(pc, word)` (directly reused by `#88 elfx` for RV32 `.text` disassembly!)
- `VM` (`LoadELF32`, `Step`, `Run`) — VM fetch/decode dispatch pattern informs `#91 wasmx`
