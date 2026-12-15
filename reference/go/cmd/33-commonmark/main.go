package main

import (
	"os"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mdownx"
)

func usageError(msg string) {
	_, _ = os.Stderr.Write([]byte("commonmark: " + msg + "\n"))
	os.Exit(2)
}

func runError(msg string) {
	_, _ = os.Stderr.Write([]byte("commonmark: " + msg + "\n"))
	os.Exit(1)
}

func readInput(args []string) string {
	hasFile := false
	filePath := ""
	endFlags := false
	for _, arg := range args {
		if !endFlags && arg == "--" {
			endFlags = true
			continue
		}
		if !endFlags && len(arg) > 1 && arg[0] == '-' {
			usageError("unknown flag: " + arg)
		}
		if hasFile {
			usageError("unexpected extra argument: " + arg)
		}
		hasFile = true
		filePath = arg
	}

	var f *os.File
	if !hasFile || filePath == "-" {
		f = os.Stdin
	} else {
		opened, err := os.Open(filePath)
		if err != nil {
			runError(filePath + ": " + err.Error())
		}
		defer opened.Close()
		f = opened
	}

	raw, err := coreio.NewBufReader(f).ReadAllBounded(128 << 20)
	if err != nil {
		runError(err.Error())
	}
	return string(raw)
}

func main() {
	args := os.Args[1:]
	if len(args) == 0 {
		usageError("missing subcommand (render, ast)")
	}
	switch args[0] {
	case "render":
		src := readInput(args[1:])
		doc := mdownx.Parse(src)
		html := mdownx.RenderHTML(doc)
		bw := coreio.NewBufWriter(os.Stdout)
		if err := bw.WriteString(html); err != nil {
			runError(err.Error())
		}
		if err := bw.Flush(); err != nil {
			runError(err.Error())
		}
	case "ast":
		src := readInput(args[1:])
		doc := mdownx.Parse(src)
		bw := coreio.NewBufWriter(os.Stdout)
		if err := jsonx.WriteCompact(bw, doc.ToJSON()); err != nil {
			runError(err.Error())
		}
		_ = bw.WriteByte('\n')
		if err := bw.Flush(); err != nil {
			runError(err.Error())
		}
	default:
		usageError("unknown subcommand: " + args[0])
	}
}
