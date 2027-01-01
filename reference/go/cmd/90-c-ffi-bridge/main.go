package main

import (
	"fmt"
	"io"
	"os"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/clispec"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/ffix"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
)

func buildSpec() *clispec.CommandSpec {
	return &clispec.CommandSpec{
		Name:        "c-ffi-bridge",
		Description: "C ABI / FFI bridge and native dynamic plugin host",
		Flags: []clispec.FlagSpec{
			{Name: "lib", Type: "string", Required: true},
			{Name: "task", Type: "string", HasDefault: true, Default: jsonx.StringVal("-")},
		},
	}
}

func run(args []string) int {
	out := clispec.Parse(buildSpec(), args, nil)
	if out.HelpRequested {
		fmt.Print(out.HelpText)
		return 0
	}
	if !out.OK {
		for _, e := range out.Errors {
			fmt.Fprintf(os.Stderr, "c-ffi-bridge: %s\n", e.Message)
		}
		return 2
	}

	libV, _ := out.Flags.Get("lib")
	taskV, _ := out.Flags.Get("task")

	var taskBytes []byte
	var err error
	if taskV.Str == "" || taskV.Str == "-" {
		taskBytes, err = io.ReadAll(os.Stdin)
	} else {
		taskBytes, err = os.ReadFile(taskV.Str)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "c-ffi-bridge: read task: %v\n", err)
		return 1
	}

	fb, err := ffix.OpenFixtureBridge(libV.Str)
	if err != nil {
		fmt.Fprintf(os.Stderr, "c-ffi-bridge: %v\n", err)
		return 1
	}
	defer fb.Close()

	rep, err := fb.ExecuteTasksJSON(taskBytes)
	if err != nil {
		fmt.Fprintf(os.Stderr, "c-ffi-bridge: %v\n", err)
		return 1
	}
	b, err := jsonx.EncodeCanonicalJCS(rep)
	if err != nil {
		fmt.Fprintf(os.Stderr, "c-ffi-bridge: encode json: %v\n", err)
		return 1
	}
	_, _ = os.Stdout.Write(append(b, '\n'))
	return 0
}

func main() {
	os.Exit(run(os.Args[1:]))
}
