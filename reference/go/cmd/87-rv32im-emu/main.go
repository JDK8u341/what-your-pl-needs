package main

import (
	"fmt"
	"os"
	"strconv"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/clispec"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/rv32x"
)

func buildSpec() *clispec.CommandSpec {
	return &clispec.CommandSpec{
		Name:        "rv32im-emu",
		Description: "RISC-V RV32IM hardware ISA emulator and ELF32 runner",
		Subcommands: []*clispec.CommandSpec{
			{
				Name: "run",
				Flags: []clispec.FlagSpec{
					{Name: "max-steps", Type: "int", HasDefault: true, Default: jsonx.IntVal(50000000)},
					{Name: "mem-mb", Type: "int", HasDefault: true, Default: jsonx.IntVal(16)},
					{Name: "stats", Type: "bool"},
					{Name: "riscv-test", Type: "bool"},
				},
				Positionals: []clispec.PositionalSpec{
					{Name: "elf", Type: "string", Required: true},
				},
			},
			{
				Name: "trace",
				Flags: []clispec.FlagSpec{
					{Name: "max-steps", Type: "int", HasDefault: true, Default: jsonx.IntVal(1000)},
					{Name: "mem-mb", Type: "int", HasDefault: true, Default: jsonx.IntVal(16)},
				},
				Positionals: []clispec.PositionalSpec{
					{Name: "elf", Type: "string", Required: true},
				},
			},
		},
	}
}

func run(args []string) int {
	out := clispec.Parse(buildSpec(), args, nil)
	if out.HelpRequested {
		fmt.Print(out.HelpText)
		return 0
	}
	if !out.OK || len(out.Command) < 2 {
		for _, e := range out.Errors {
			fmt.Fprintf(os.Stderr, "rv32im-emu: %s\n", e.Message)
		}
		if len(out.Errors) == 0 {
			fmt.Fprintln(os.Stderr, "rv32im-emu: missing subcommand (run|trace)")
		}
		return 2
	}

	maxStepsV, _ := out.Flags.Get("max-steps")
	maxSteps, err := strconv.ParseInt(maxStepsV.NumRaw, 10, 64)
	if err != nil || maxSteps < 1 {
		fmt.Fprintf(os.Stderr, "rv32im-emu: --max-steps must be >= 1\n")
		return 2
	}

	memMBV, _ := out.Flags.Get("mem-mb")
	memMB, err := strconv.Atoi(memMBV.NumRaw)
	if err != nil || memMB < 1 || memMB > 512 {
		fmt.Fprintf(os.Stderr, "rv32im-emu: --mem-mb must be in [1..512]\n")
		return 2
	}

	elfVal, ok := out.Positionals.Get("elf")
	if !ok || elfVal.Str == "" {
		fmt.Fprintln(os.Stderr, "rv32im-emu: missing <ELF_FILE>")
		return 2
	}
	elfBytes, err := os.ReadFile(elfVal.Str)
	if err != nil {
		fmt.Fprintf(os.Stderr, "rv32im-emu: read %q: %v\n", elfVal.Str, err)
		return 1
	}

	vm := rv32x.NewVM(memMB*1024*1024, os.Stdout, os.Stderr)
	if err := vm.LoadELF32(elfBytes); err != nil {
		fmt.Fprintf(os.Stderr, "rv32im-emu: %v\n", err)
		return 1
	}

	switch out.Command[len(out.Command)-1] {
	case "run":
		if v, ok := out.Flags.Get("riscv-test"); ok && v.Kind == jsonx.KindBool {
			vm.RiscvTest = v.Bool
		}
		wantStats := false
		if v, ok := out.Flags.Get("stats"); ok && v.Kind == jsonx.KindBool {
			wantStats = v.Bool
		}
		if err := vm.Run(uint64(maxSteps)); err != nil {
			fmt.Fprintf(os.Stderr, "rv32im-emu: %v\n", err)
			return 1
		}
		if wantStats {
			fmt.Fprintf(os.Stderr, "steps=%d exit=%d\n", vm.Steps, vm.ExitCode)
		}
		return vm.ExitCode

	case "trace":
		for !vm.Halted && vm.Steps < uint64(maxSteps) {
			pc := vm.PC
			if int(pc)+4 > len(vm.RAM) {
				fmt.Fprintf(os.Stderr, "rv32im-emu: pc OOB 0x%08x\n", pc)
				return 1
			}
			w := uint32(vm.RAM[pc]) | (uint32(vm.RAM[pc+1]) << 8) | (uint32(vm.RAM[pc+2]) << 16) | (uint32(vm.RAM[pc+3]) << 24)
			fmt.Printf("0x%08x\t0x%08x\t%s\n", pc, w, rv32x.FormatAsm(pc, w))
			if err := vm.Step(); err != nil {
				fmt.Fprintf(os.Stderr, "rv32im-emu: %v\n", err)
				return 1
			}
		}
		return 0
	}
	return 2
}

func main() {
	os.Exit(run(os.Args[1:]))
}
