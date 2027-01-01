package main

import (
	"fmt"
	"os"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/clispec"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/elfx"
)

func buildSpec() *clispec.CommandSpec {
	return &clispec.CommandSpec{
		Name:        "elf64-audit",
		Description: "ELF64 binary inspector, relocation and hardening auditor",
		Subcommands: []*clispec.CommandSpec{
			{
				Name: "inspect",
				Positionals: []clispec.PositionalSpec{
					{Name: "elf", Type: "string", Required: true},
				},
			},
			{
				Name: "disasm",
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
			fmt.Fprintf(os.Stderr, "elf64-audit: %s\n", e.Message)
		}
		if len(out.Errors) == 0 {
			fmt.Fprintln(os.Stderr, "elf64-audit: missing subcommand (inspect|disasm)")
		}
		return 2
	}

	elfVal, ok := out.Positionals.Get("elf")
	if !ok || elfVal.Str == "" {
		fmt.Fprintln(os.Stderr, "elf64-audit: missing <ELF_FILE>")
		return 2
	}
	raw, err := os.ReadFile(elfVal.Str)
	if err != nil {
		fmt.Fprintf(os.Stderr, "elf64-audit: read %q: %v\n", elfVal.Str, err)
		return 1
	}

	switch out.Command[len(out.Command)-1] {
	case "inspect":
		elf, err := elfx.ParseELF64(raw)
		if err != nil {
			fmt.Fprintf(os.Stderr, "elf64-audit: %v\n", err)
			return 1
		}
		if err := elf.WriteInspectJSON(os.Stdout); err != nil {
			fmt.Fprintf(os.Stderr, "elf64-audit: %v\n", err)
			return 1
		}
		return 0

	case "disasm":
		lines, err := elfx.DisassembleRV32Text(raw)
		if err != nil {
			fmt.Fprintf(os.Stderr, "elf64-audit: %v\n", err)
			return 1
		}
		for _, ln := range lines {
			fmt.Printf("0x%08x\t0x%08x\t%s\n", ln.Addr, ln.Word, ln.Asm)
		}
		return 0
	}
	return 2
}

func main() {
	os.Exit(run(os.Args[1:]))
}
