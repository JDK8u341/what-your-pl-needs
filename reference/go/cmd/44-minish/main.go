package main

import (
	"io"
	"os"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/shellx"
)

func writeErr(msg string) {
	_, _ = os.Stderr.WriteString(msg + "\n")
}

func main() {
	shellx.KeepShellAliveOnSIGPIPE()
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	var script string
	var scriptName = "minish"
	var posArgs []string

	if len(args) > 0 && args[0] == "-c" {
		if len(args) < 2 {
			writeErr("minish: -c requires a script argument")
			return 2
		}
		script = args[1]
		if len(args) > 2 {
			scriptName = args[2]
			posArgs = args[3:]
		}
	} else if len(args) > 0 && len(args[0]) > 0 && args[0][0] == '-' {
		writeErr("minish: unknown flag: " + args[0])
		return 2
	} else if len(args) > 0 {
		scriptName = args[0]
		data, err := os.ReadFile(args[0])
		if err != nil {
			writeErr("minish: " + args[0] + ": " + err.Error())
			return 1
		}
		script = string(data)
		posArgs = args[1:]
	} else {
		data, err := io.ReadAll(os.Stdin)
		if err != nil {
			writeErr("minish: read stdin: " + err.Error())
			return 1
		}
		script = string(data)
	}

	cwd, err := os.Getwd()
	if err != nil {
		cwd = "."
	}
	st := shellx.NewShellState(cwd, os.Environ(), scriptName, posArgs)
	code, _ := shellx.ExecScript(script, st)
	return code
}
