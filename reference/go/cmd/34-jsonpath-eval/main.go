package main

import (
	"os"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jpathx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
)

func usageError(msg string) {
	_, _ = os.Stderr.Write([]byte("jsonpath-eval: " + msg + "\n"))
	os.Exit(2)
}

func runError(msg string) {
	_, _ = os.Stderr.Write([]byte("jsonpath-eval: " + msg + "\n"))
	os.Exit(1)
}

func hasPrefix(s, p string) bool {
	if len(s) < len(p) {
		return false
	}
	for i := 0; i < len(p); i++ {
		if s[i] != p[i] {
			return false
		}
	}
	return true
}

func cmdQuery(args []string) {
	pathExpr := ""
	hasPath := false
	normalizedPaths := false
	filePath := ""
	hasFile := false
	endFlags := false

	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !endFlags && arg == "--" {
			endFlags = true
			continue
		}
		if !endFlags && len(arg) > 1 && arg[0] == '-' {
			switch {
			case arg == "--path":
				if i+1 >= len(args) {
					usageError("missing value for --path")
				}
				i++
				pathExpr = args[i]
				hasPath = true
			case hasPrefix(arg, "--path="):
				pathExpr = arg[len("--path="):]
				hasPath = true
			case arg == "--normalized-paths":
				normalizedPaths = true
			default:
				usageError("unknown flag for query: " + arg)
			}
			continue
		}
		if hasFile {
			usageError("unexpected extra argument: " + arg)
		}
		hasFile = true
		filePath = arg
	}

	if !hasPath {
		usageError("query requires --path <EXPR>")
	}

	q, err := jpathx.Compile(pathExpr)
	if err != nil {
		if de, ok := err.(*jpathx.DiagError); ok {
			_, _ = os.Stderr.Write([]byte(de.RenderDiag()))
		} else {
			_, _ = os.Stderr.Write([]byte("jsonpath-eval: " + err.Error() + "\n"))
		}
		os.Exit(1)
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
	doc, err := jsonx.Parse(raw, 2048)
	if err != nil {
		runError(err.Error())
	}

	matches := q.Eval(doc)
	arr := make([]*jsonx.Value, len(matches))
	if normalizedPaths {
		for i, m := range matches {
			arr[i] = jsonx.StringVal(m.NormalizedPath)
		}
	} else {
		for i, m := range matches {
			arr[i] = m.Value
		}
	}

	bw := coreio.NewBufWriter(os.Stdout)
	if err := jsonx.WriteCompact(bw, jsonx.ArrayVal(arr)); err != nil {
		runError(err.Error())
	}
	_ = bw.WriteByte('\n')
	if err := bw.Flush(); err != nil {
		runError(err.Error())
	}
}

func main() {
	args := os.Args[1:]
	if len(args) == 0 {
		usageError("missing subcommand (query)")
	}
	switch args[0] {
	case "query":
		cmdQuery(args[1:])
	default:
		usageError("unknown subcommand: " + args[0])
	}
}
