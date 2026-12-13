package main

import (
	"os"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
)

func usageError(msg string) {
	_, _ = os.Stderr.Write([]byte("jsoncodec: " + msg + "\n"))
	os.Exit(2)
}

func runError(msg string) {
	_, _ = os.Stderr.Write([]byte("jsoncodec: " + msg + "\n"))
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

func readAllInput(path string, hasFile bool) ([]byte, error) {
	var f *os.File
	if !hasFile || path == "-" {
		f = os.Stdin
	} else {
		opened, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		defer opened.Close()
		f = opened
	}
	br := coreio.NewBufReader(f)
	// Bounded at 256 MiB to protect memory while easily handling large JSON inputs.
	return br.ReadAllBounded(256 << 20)
}

func main() {
	args := os.Args[1:]
	if len(args) == 0 {
		usageError("missing subcommand (validate, minify, pretty, canonical)")
	}
	sub := args[0]
	if sub != "validate" && sub != "minify" && sub != "pretty" && sub != "canonical" {
		usageError("unknown subcommand: " + sub)
	}

	maxDepth := jsonx.DefaultMaxDepth
	indent := 2
	hasFile := false
	filePath := ""
	endFlags := false

	for i := 1; i < len(args); i++ {
		arg := args[i]
		if !endFlags && arg == "--" {
			endFlags = true
			continue
		}
		if !endFlags && len(arg) > 1 && arg[0] == '-' {
			switch {
			case arg == "--max-depth" || hasPrefix(arg, "--max-depth="):
				var valStr string
				if arg == "--max-depth" {
					if i+1 >= len(args) {
						usageError("missing value for --max-depth")
					}
					i++
					valStr = args[i]
				} else {
					valStr = arg[len("--max-depth="):]
				}
				v, ok := coreio.ParseUint64(valStr)
				if !ok || v == 0 || v > 1<<24 {
					usageError("invalid --max-depth: " + valStr)
				}
				maxDepth = int(v)
			case arg == "--indent" || hasPrefix(arg, "--indent="):
				if sub != "pretty" {
					usageError("--indent is only supported by pretty")
				}
				var valStr string
				if arg == "--indent" {
					if i+1 >= len(args) {
						usageError("missing value for --indent")
					}
					i++
					valStr = args[i]
				} else {
					valStr = arg[len("--indent="):]
				}
				v, ok := coreio.ParseUint64(valStr)
				if !ok || v > 8 {
					usageError("invalid --indent (must be 0..8): " + valStr)
				}
				indent = int(v)
			default:
				usageError("unknown flag: " + arg)
			}
			continue
		}
		if hasFile {
			usageError("unexpected extra positional file argument: " + arg)
		}
		hasFile = true
		filePath = arg
	}

	data, err := readAllInput(filePath, hasFile)
	if err != nil {
		runError(err.Error())
	}

	val, err := jsonx.Parse(data, maxDepth)
	if err != nil {
		runError(err.Error())
	}
	data = nil

	if sub == "validate" {
		return
	}

	w := coreio.NewBufWriter(os.Stdout)
	switch sub {
	case "minify":
		err = jsonx.WriteCompact(w, val)
	case "pretty":
		err = jsonx.WritePretty(w, val, indent)
	case "canonical":
		err = jsonx.WriteCanonicalJCS(w, val)
	}
	if err != nil {
		runError(err.Error())
	}
	if err := w.WriteByte('\n'); err != nil {
		runError(err.Error())
	}
	if err := w.Flush(); err != nil {
		runError(err.Error())
	}
}
