package main

import (
	"os"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/tapx"
)

func usageError(msg string) {
	_, _ = os.Stderr.Write([]byte("tap-check: " + msg + "\n"))
	os.Exit(2)
}

func runError(msg string) {
	_, _ = os.Stderr.Write([]byte("tap-check: " + msg + "\n"))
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

func parseFile(p *tapx.Parser, path string) error {
	if path == "-" {
		return p.ParseStream(coreio.NewBufReader(os.Stdin))
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return p.ParseStream(coreio.NewBufReader(f))
}

func main() {
	format := "summary"
	var files []string
	endFlags := false

	args := os.Args[1:]
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !endFlags && arg == "--" {
			endFlags = true
			continue
		}
		if !endFlags && len(arg) > 1 && arg[0] == '-' {
			switch {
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
				if format != "summary" && format != "json" {
					usageError("invalid --format (expected summary or json): " + format)
				}
			default:
				usageError("unknown flag: " + arg)
			}
			continue
		}
		files = append(files, arg)
	}

	parser := tapx.NewParser()
	if len(files) == 0 {
		if err := parser.ParseStream(coreio.NewBufReader(os.Stdin)); err != nil {
			runError(err.Error())
		}
	} else {
		for _, path := range files {
			if err := parseFile(parser, path); err != nil {
				runError(path + ": " + err.Error())
			}
		}
	}

	w := coreio.NewBufWriter(os.Stdout)
	var werr error
	if format == "json" {
		werr = tapx.WriteJSON(w, parser.Summary)
	} else {
		werr = tapx.WriteSummary(w, parser.Summary)
	}
	if werr != nil {
		runError(werr.Error())
	}

	if !parser.Summary.PassedSuite() {
		os.Exit(1)
	}
}
