package main

import (
	"io"
	"os"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/prettyx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/tomlx"
)

func usageError(msg string) {
	_, _ = os.Stderr.Write([]byte("doc-fmt: " + msg + "\n"))
	os.Exit(2)
}

func runError(msg string) {
	_, _ = os.Stderr.Write([]byte("doc-fmt: " + msg + "\n"))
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

func nextFlagVal(args []string, idx *int, flag string) string {
	if *idx+1 >= len(args) {
		usageError("missing value for " + flag)
	}
	*idx++
	return args[*idx]
}

func readInput(filePath string, hasFile bool) []byte {
	if !hasFile || filePath == "-" {
		data, err := io.ReadAll(os.Stdin)
		if err != nil {
			runError("failed reading stdin: " + err.Error())
		}
		return data
	}
	data, err := os.ReadFile(filePath)
	if err != nil {
		runError("cannot read " + filePath + ": " + err.Error())
	}
	return data
}

func writeOutput(s string) {
	bw := coreio.NewBufWriter(os.Stdout)
	if err := bw.WriteString(s); err != nil {
		runError(err.Error())
	}
	if err := bw.Flush(); err != nil {
		runError(err.Error())
	}
}

func parseCommonArgs(args []string, allowIndent bool) (width int, indent int, filePath string, hasFile bool) {
	width = 80
	indent = 2
	endFlags := false

	for i := 0; i < len(args); i++ {
		a := args[i]
		if !endFlags && a == "--" {
			endFlags = true
			continue
		}
		if !endFlags && len(a) > 1 && a[0] == '-' {
			switch {
			case a == "--width":
				raw := nextFlagVal(args, &i, "--width")
				v, ok := coreio.ParseInt64(raw)
				if !ok || v < 1 || v > 10000000 {
					usageError("--width must be an integer >= 1")
				}
				width = int(v)
			case hasPrefix(a, "--width="):
				raw := a[len("--width="):]
				v, ok := coreio.ParseInt64(raw)
				if !ok || v < 1 || v > 10000000 {
					usageError("--width must be an integer >= 1")
				}
				width = int(v)
			case allowIndent && a == "--indent":
				raw := nextFlagVal(args, &i, "--indent")
				v, ok := coreio.ParseInt64(raw)
				if !ok || v < 0 || v > 16 {
					usageError("--indent must be an integer in [0..16]")
				}
				indent = int(v)
			case allowIndent && hasPrefix(a, "--indent="):
				raw := a[len("--indent="):]
				v, ok := coreio.ParseInt64(raw)
				if !ok || v < 0 || v > 16 {
					usageError("--indent must be an integer in [0..16]")
				}
				indent = int(v)
			default:
				usageError("unknown flag: " + a)
			}
			continue
		}
		if hasFile {
			usageError("unexpected extra positional argument: " + a)
		}
		hasFile = true
		filePath = a
	}
	return width, indent, filePath, hasFile
}

func cmdFormatDoc(args []string) {
	width, _, filePath, hasFile := parseCommonArgs(args, false)
	data := readInput(filePath, hasFile)

	// 500 nested Groups produce ~1500 JSON nesting levels; DefaultMaxDepth is 4096.
	val, err := jsonx.Parse(data, jsonx.DefaultMaxDepth)
	if err != nil {
		runError("invalid doc IR JSON: " + err.Error())
	}
	doc, err := prettyx.ParseDocJSON(val)
	if err != nil {
		runError(err.Error())
	}
	writeOutput(prettyx.Render(doc, width))
}

func cmdFormatJSON(args []string) {
	width, indent, filePath, hasFile := parseCommonArgs(args, true)
	data := readInput(filePath, hasFile)

	val, err := jsonx.Parse(data, jsonx.DefaultMaxDepth)
	if err != nil {
		runError("invalid JSON: " + err.Error())
	}
	writeOutput(prettyx.FormatJSON(val, width, indent))
}

func cmdFormatTOML(args []string) {
	width, indent, filePath, hasFile := parseCommonArgs(args, true)
	data := readInput(filePath, hasFile)

	tbl, err := tomlx.Parse(data)
	if err != nil {
		runError("invalid TOML: " + err.Error())
	}
	writeOutput(prettyx.FormatTOML(tbl, width, indent))
}

func main() {
	args := os.Args[1:]
	if len(args) == 0 {
		usageError("missing subcommand (format-doc, format-json, format-toml)")
	}
	switch args[0] {
	case "format-doc":
		cmdFormatDoc(args[1:])
	case "format-json":
		cmdFormatJSON(args[1:])
	case "format-toml":
		cmdFormatTOML(args[1:])
	default:
		usageError("unknown subcommand: " + args[0])
	}
}
