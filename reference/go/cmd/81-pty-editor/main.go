package main

import (
	"fmt"
	"os"
	"strconv"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/clispec"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/tuix"
)

func buildSpec() *clispec.CommandSpec {
	return &clispec.CommandSpec{
		Name:        "pty-editor",
		Description: "PTY/ANSI modal terminal text editor",
		Flags: []clispec.FlagSpec{
			{Name: "readonly", Type: "bool"},
			{Name: "tab-width", Type: "int", HasDefault: true, Default: jsonx.IntVal(4)},
		},
		Positionals: []clispec.PositionalSpec{
			{Name: "file", Type: "string", Required: true},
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
			fmt.Fprintf(os.Stderr, "pty-editor: %s\n", e.Message)
		}
		return 2
	}

	readOnly := false
	if v, ok := out.Flags.Get("readonly"); ok && v.Kind == jsonx.KindBool {
		readOnly = v.Bool
	}
	tabWidth := 4
	if v, ok := out.Flags.Get("tab-width"); ok && v.NumRaw != "" {
		n, err := strconv.Atoi(v.NumRaw)
		if err != nil || n < 1 {
			fmt.Fprintf(os.Stderr, "pty-editor: invalid --tab-width %q (must be >= 1)\n", v.NumRaw)
			return 2
		}
		tabWidth = n
	}

	fileVal, ok := out.Positionals.Get("file")
	if !ok || fileVal.Str == "" {
		fmt.Fprintln(os.Stderr, "pty-editor: missing required <FILE> argument")
		return 2
	}
	filePath := fileVal.Str

	var initial []byte
	info, err := os.Stat(filePath)
	if err == nil {
		if info.IsDir() {
			fmt.Fprintf(os.Stderr, "pty-editor: %q is a directory\n", filePath)
			return 2
		}
		initial, err = os.ReadFile(filePath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "pty-editor: read %q: %v\n", filePath, err)
			return 1
		}
	} else if !os.IsNotExist(err) {
		fmt.Fprintf(os.Stderr, "pty-editor: stat %q: %v\n", filePath, err)
		return 1
	}

	term, err := tuix.OpenRaw()
	if err != nil {
		fmt.Fprintf(os.Stderr, "pty-editor: open terminal: %v\n", err)
		return 1
	}
	defer func() {
		_ = term.CloseRestore()
	}()

	ed := tuix.NewEditor(initial, term, tuix.Options{
		FilePath: filePath,
		ReadOnly: readOnly,
		TabWidth: tabWidth,
	})
	return ed.Run()
}

func main() {
	os.Exit(run(os.Args[1:]))
}
