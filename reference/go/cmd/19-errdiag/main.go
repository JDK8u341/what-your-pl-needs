package main

import (
	"os"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/diagx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/envx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
)

func usageError(msg string) {
	_, _ = os.Stderr.Write([]byte("errdiag: " + msg + "\n"))
	os.Exit(2)
}

func runError(msg string) {
	_, _ = os.Stderr.Write([]byte("errdiag: " + msg + "\n"))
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

func readAllSource(path string) ([]byte, error) {
	if path == "-" {
		return coreio.NewBufReader(os.Stdin).ReadAllBounded(128 << 20)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return coreio.NewBufReader(f).ReadAllBounded(128 << 20)
}

func main() {
	sourcePath := ""
	diagPath := ""
	format := "text"
	colorMode := "auto"
	tabWidth := 4

	args := os.Args[1:]
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--source":
			if i+1 >= len(args) {
				usageError("missing value for --source")
			}
			i++
			sourcePath = args[i]
		case hasPrefix(arg, "--source="):
			sourcePath = arg[len("--source="):]
		case arg == "--diag":
			if i+1 >= len(args) {
				usageError("missing value for --diag")
			}
			i++
			diagPath = args[i]
		case hasPrefix(arg, "--diag="):
			diagPath = arg[len("--diag="):]
		case arg == "--format" || hasPrefix(arg, "--format="):
			if arg == "--format" {
				if i+1 >= len(args) {
					usageError("missing value for --format")
				}
				i++
				format = args[i]
			} else {
				format = arg[len("--format="):]
			}
			if format != "text" && format != "sarif" && format != "json" {
				usageError("invalid --format (expected text, sarif, or json): " + format)
			}
		case arg == "--color" || hasPrefix(arg, "--color="):
			if arg == "--color" {
				if i+1 >= len(args) {
					usageError("missing value for --color")
				}
				i++
				colorMode = args[i]
			} else {
				colorMode = arg[len("--color="):]
			}
			if colorMode != "auto" && colorMode != "always" && colorMode != "never" {
				usageError("invalid --color (expected auto, always, or never): " + colorMode)
			}
		case arg == "--tab-width" || hasPrefix(arg, "--tab-width="):
			var val string
			if arg == "--tab-width" {
				if i+1 >= len(args) {
					usageError("missing value for --tab-width")
				}
				i++
				val = args[i]
			} else {
				val = arg[len("--tab-width="):]
			}
			v, ok := coreio.ParseUint64(val)
			if !ok || v == 0 || v > 64 {
				usageError("invalid --tab-width (must be positive integer): " + val)
			}
			tabWidth = int(v)
		default:
			usageError("unexpected argument: " + arg)
		}
	}

	if sourcePath == "" || diagPath == "" {
		usageError("requires both --source <FILE> and --diag <FILE|->")
	}

	srcBytes, err := readAllSource(sourcePath)
	if err != nil {
		runError("source: " + err.Error())
	}
	srcFile, err := diagx.NewSourceFile(sourcePath, srcBytes)
	if err != nil {
		runError(err.Error())
	}

	diagBytes, err := readAllSource(diagPath)
	if err != nil {
		runError("diag: " + err.Error())
	}
	diagVal, err := jsonx.Parse(diagBytes, jsonx.DefaultMaxDepth)
	if err != nil {
		runError("invalid diagnostic JSON: " + err.Error())
	}
	bundle, err := diagx.ParseBundleJSON(diagVal, srcFile)
	if err != nil {
		runError(err.Error())
	}

	bw := coreio.NewBufWriter(os.Stdout)
	switch format {
	case "text":
		useColor := false
		switch colorMode {
		case "always":
			useColor = true
		case "never":
			useColor = false
		case "auto":
			env := envx.OverlayEnv(os.Environ(), nil)
			noColor, hasNo := env.Lookup("NO_COLOR")
			forceColor, _ := env.Lookup("FORCE_COLOR")
			if hasNo && len(noColor) > 0 {
				useColor = false
			} else if forceColor == "1" {
				useColor = true
			}
		}
		if err := diagx.RenderText(srcFile, bundle, diagx.TextOptions{
			Color:    useColor,
			TabWidth: tabWidth,
		}, bw); err != nil {
			runError(err.Error())
		}

	case "json":
		out, err := jsonx.EncodeCompact(diagx.RenderResolvedJSON(srcFile, bundle, tabWidth))
		if err != nil {
			runError(err.Error())
		}
		_ = bw.WriteBytes(out)
		_ = bw.WriteByte('\n')
		if err := bw.Flush(); err != nil {
			runError(err.Error())
		}

	case "sarif":
		out, err := jsonx.EncodeCompact(diagx.RenderSARIF(srcFile, bundle, tabWidth))
		if err != nil {
			runError(err.Error())
		}
		_ = bw.WriteBytes(out)
		_ = bw.WriteByte('\n')
		if err := bw.Flush(); err != nil {
			runError(err.Error())
		}
	}
}
