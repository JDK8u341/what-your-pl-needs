package main

import (
	"os"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/clispec"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/pegx"
)

const maxFileBytes int64 = 128 << 20

func usageError(msg string) {
	_, _ = os.Stderr.Write([]byte("peg-parse: " + msg + "\n"))
	os.Exit(2)
}

func runError(msg string) {
	_, _ = os.Stderr.Write([]byte("peg-parse: " + msg + "\n"))
	os.Exit(1)
}

func readFileBytes(path string) []byte {
	f, err := os.Open(path)
	if err != nil {
		runError(path + ": " + err.Error())
	}
	defer f.Close()
	br := coreio.NewBufReader(f)
	data, err := br.ReadAllBounded(maxFileBytes)
	if err != nil {
		runError(path + ": " + err.Error())
	}
	return data
}

func readInputBytes(fileVal *jsonx.Value) ([]byte, string) {
	if fileVal == nil || fileVal.Kind != jsonx.KindString || len(fileVal.Str) == 0 || fileVal.Str == "-" {
		br := coreio.NewBufReader(os.Stdin)
		data, err := br.ReadAllBounded(maxFileBytes)
		if err != nil {
			runError(err.Error())
		}
		return data, "<stdin>"
	}
	return readFileBytes(fileVal.Str), fileVal.Str
}

func writeJSON(f *os.File, v *jsonx.Value) {
	bw := coreio.NewBufWriter(f)
	if err := jsonx.WriteCompact(bw, v); err != nil {
		runError(err.Error())
	}
	if err := bw.WriteByte('\n'); err != nil {
		runError(err.Error())
	}
	if err := bw.Flush(); err != nil {
		runError(err.Error())
	}
}

func main() {
	spec := pegx.CLISpec()
	outcome := clispec.Parse(spec, os.Args[1:], nil)
	if outcome.HelpRequested {
		_, _ = os.Stdout.Write([]byte(outcome.HelpText))
		return
	}
	if !outcome.OK {
		if len(outcome.Errors) > 0 {
			usageError(outcome.Errors[0].Message)
		}
		usageError("invalid command line arguments")
	}
	if len(outcome.Command) < 2 {
		usageError("missing subcommand (check, parse)")
	}

	subcmd := outcome.Command[1]
	gramVal, ok := outcome.Flags.Get("grammar")
	if !ok || gramVal == nil || gramVal.Kind != jsonx.KindString {
		usageError("missing required flag: --grammar")
	}

	gramBytes := readFileBytes(gramVal.Str)
	g, err := pegx.CompileGrammarBytes(gramBytes)
	if err != nil {
		runError(err.Error())
	}

	switch subcmd {
	case "check":
		writeJSON(os.Stdout, g.CheckJSON())

	case "parse":
		startRule := ""
		if sv, has := outcome.Flags.Get("start"); has && sv != nil && sv.Kind == jsonx.KindString {
			if len(sv.Str) == 0 {
				runError("unknown start rule ''")
			}
			startRule = sv.Str
		}
		prefixMode := false
		if pv, has := outcome.Flags.Get("prefix"); has && pv != nil && pv.Kind == jsonx.KindBool {
			prefixMode = pv.Bool
		}
		diagFmt := "text"
		if dv, has := outcome.Flags.Get("diag-format"); has && dv != nil && dv.Kind == jsonx.KindString {
			diagFmt = dv.Str
		}

		inputVal, _ := outcome.Positionals.Get("input")
		inputBytes, srcName := readInputBytes(inputVal)

		ast, perr := pegx.ParseWithSource(g, startRule, srcName, inputBytes, prefixMode)
		if perr != nil {
			if pe, isParseErr := perr.(*pegx.ParseError); isParseErr {
				if diagFmt == "json" {
					writeJSON(os.Stderr, pe.ToJSON())
				} else {
					_, _ = os.Stderr.Write([]byte(pe.RenderDiagText()))
				}
				os.Exit(1)
			}
			runError(perr.Error())
		}

		writeJSON(os.Stdout, ast.ToJSON())

	default:
		usageError("unknown subcommand: " + subcmd)
	}
}
