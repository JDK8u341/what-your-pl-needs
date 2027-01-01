package minimlcc

import (
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/clispec"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/minimlx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/wasmx"
)

var _ = clispec.FlagSpec{}

// CLI executes the miniml-wasm command-line interface.
func CLI(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	_ = stdin
	if len(args) == 0 {
		_, _ = io.WriteString(stderr, "usage: miniml-wasm <compile|run> [FLAGS] <INPUT.ml>\n")
		return 2
	}
	switch args[0] {
	case "compile":
		return cliCompile(args[1:], stdout, stderr)
	case "run":
		return cliRun(args[1:], stdout, stderr)
	default:
		_, _ = io.WriteString(stderr, "miniml-wasm: unknown subcommand: "+args[0]+"\n")
		return 2
	}
}

func cliCompile(args []string, stdout, stderr io.Writer) int {
	opt := 1
	outPath := ""
	emitIR := false
	inPath := ""

	for i := 0; i < len(args); i++ {
		a := args[i]
		switch a {
		case "-O0":
			opt = 0
		case "-O1":
			opt = 1
		case "--emit-ir":
			emitIR = true
		case "--out":
			if i+1 >= len(args) {
				_, _ = io.WriteString(stderr, "miniml-wasm: --out requires a path\n")
				return 2
			}
			i++
			outPath = args[i]
		default:
			if strings.HasPrefix(a, "-") || inPath != "" {
				_, _ = io.WriteString(stderr, "miniml-wasm: invalid argument: "+a+"\n")
				return 2
			}
			inPath = a
		}
	}
	if inPath == "" || outPath == "" {
		_, _ = io.WriteString(stderr, "usage: miniml-wasm compile [-O0|-O1] --out <OUT.wasm> [--emit-ir] <INPUT.ml>\n")
		return 2
	}

	raw, err := os.ReadFile(inPath)
	if err != nil {
		_, _ = io.WriteString(stderr, "miniml-wasm: "+err.Error()+"\n")
		return 1
	}

	if emitIR {
		res := minimlx.TypeCheck(inPath, string(raw))
		if res.OK {
			ir, _ := LowerANF(res.Program)
			if opt == 1 {
				ir = OptimizeIR(ir)
			}
			for _, fn := range ir.Funcs {
				_, _ = io.WriteString(stdout, "fn "+fn.Name+"\n")
			}
		}
	}

	wasmBytes, err := CompileToWasm(string(raw), opt)
	if err != nil {
		_, _ = io.WriteString(stderr, err.Error()+"\n")
		return 1
	}
	if err := os.WriteFile(outPath, wasmBytes, 0o644); err != nil {
		_, _ = io.WriteString(stderr, "miniml-wasm: "+err.Error()+"\n")
		return 1
	}
	return 0
}

func cliRun(args []string, stdout, stderr io.Writer) int {
	opt := 1
	fuel := int64(0)
	enableFuel := false
	inPath := ""

	for i := 0; i < len(args); i++ {
		a := args[i]
		switch a {
		case "-O0":
			opt = 0
		case "-O1":
			opt = 1
		case "--fuel":
			if i+1 >= len(args) {
				_, _ = io.WriteString(stderr, "miniml-wasm: --fuel requires a value\n")
				return 2
			}
			i++
			v, ok := coreio.ParseInt64(args[i])
			if !ok || v < 0 {
				_, _ = io.WriteString(stderr, "miniml-wasm: invalid --fuel value\n")
				return 2
			}
			fuel = v
			enableFuel = true
		default:
			if strings.HasPrefix(a, "-") || inPath != "" {
				_, _ = io.WriteString(stderr, "miniml-wasm: invalid argument: "+a+"\n")
				return 2
			}
			inPath = a
		}
	}
	if inPath == "" {
		_, _ = io.WriteString(stderr, "usage: miniml-wasm run [-O0|-O1] [--fuel <N>] <INPUT.ml>\n")
		return 2
	}

	raw, err := os.ReadFile(inPath)
	if err != nil {
		_, _ = io.WriteString(stderr, "miniml-wasm: "+err.Error()+"\n")
		return 1
	}
	tcRes := minimlx.TypeCheck(inPath, string(raw))
	if !tcRes.OK {
		for _, d := range tcRes.Diagnostics {
			_, _ = io.WriteString(stderr, d.Code+": "+d.Message+"\n")
		}
		return 1
	}

	wasmBytes, err := CompileToWasm(string(raw), opt)
	if err != nil {
		_, _ = io.WriteString(stderr, err.Error()+"\n")
		return 1
	}
	mod, err := wasmx.DecodeModule(wasmBytes)
	if err != nil {
		_, _ = io.WriteString(stderr, err.Error()+"\n")
		return 1
	}
	inst, err := wasmx.Instantiate(mod, wasmx.Config{
		FuelLimit:   fuel,
		EnableFuel:  enableFuel,
		MaxDepth:    wasmx.DefaultMaxDepth,
		MaxMemPages: memMaxPages,
		EnableWASI:  true,
		Stdout:      stdout,
		Stderr:      stderr,
	})
	if err != nil {
		_, _ = io.WriteString(stderr, err.Error()+"\n")
		return 1
	}
	res, err := inst.Call("main", nil)
	if err != nil {
		_, _ = io.WriteString(stderr, "trap: "+err.Error()+"\n")
		return 1
	}
	if len(res) > 0 {
		lastTy := ""
		if len(tcRes.Bindings) > 0 && tcRes.Program.Expr == nil {
			lastTy = tcRes.Bindings[len(tcRes.Bindings)-1].Type
		}
		if lastTy == "bool" {
			if res[0].AsI64() != 0 {
				_, _ = io.WriteString(stdout, "true\n")
			} else {
				_, _ = io.WriteString(stdout, "false\n")
			}
		} else {
			_, _ = io.WriteString(stdout, strconv.FormatInt(res[0].AsI64(), 10)+"\n")
		}
	}
	return 0
}
