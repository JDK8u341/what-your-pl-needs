package main

import (
	"os"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/deflatex"
)

func usageError(msg string) {
	_, _ = os.Stderr.Write([]byte("gzip-deflate: " + msg + "\n"))
	os.Exit(2)
}

func runError(msg string) {
	_, _ = os.Stderr.Write([]byte("gzip-deflate: " + msg + "\n"))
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

func main() {
	args := os.Args[1:]
	if len(args) == 0 {
		usageError("missing subcommand (compress, decompress)")
	}
	sub := args[0]
	if sub != "compress" && sub != "decompress" {
		usageError("unknown subcommand: " + sub)
	}

	format := ""
	level := 6
	maxOutput := uint64(0)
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
			case arg == "--format" || hasPrefix(arg, "--format="):
				var val string
				if arg == "--format" {
					if i+1 >= len(args) {
						usageError("missing value for --format")
					}
					i++
					val = args[i]
				} else {
					val = arg[len("--format="):]
				}
				format = val
			case arg == "--level" || hasPrefix(arg, "--level="):
				if sub != "compress" {
					usageError("--level is only valid for compress")
				}
				var val string
				if arg == "--level" {
					if i+1 >= len(args) {
						usageError("missing value for --level")
					}
					i++
					val = args[i]
				} else {
					val = arg[len("--level="):]
				}
				if val != "0" && val != "1" && val != "6" {
					usageError("invalid --level (must be 0, 1, or 6): " + val)
				}
				if val == "0" {
					level = 0
				} else if val == "1" {
					level = 1
				} else {
					level = 6
				}
			case arg == "--max-output" || hasPrefix(arg, "--max-output="):
				if sub != "decompress" {
					usageError("--max-output is only valid for decompress")
				}
				var val string
				if arg == "--max-output" {
					if i+1 >= len(args) {
						usageError("missing value for --max-output")
					}
					i++
					val = args[i]
				} else {
					val = arg[len("--max-output="):]
				}
				v, ok := coreio.ParseUint64(val)
				if !ok {
					usageError("invalid non-negative --max-output: " + val)
				}
				maxOutput = v
			default:
				usageError("unknown flag: " + arg)
			}
			continue
		}
		if hasFile {
			usageError("unexpected extra file argument: " + arg)
		}
		hasFile = true
		filePath = arg
	}

	if format != "raw" && format != "gzip" && format != "zlib" {
		usageError("invalid or missing --format (raw|gzip|zlib): " + format)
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

	br := coreio.NewBufReader(f)
	bw := coreio.NewBufWriter(os.Stdout)
	var err error
	if sub == "compress" {
		switch format {
		case "raw":
			err = deflatex.CompressRaw(br, bw, level)
		case "gzip":
			err = deflatex.CompressGzip(br, bw, level)
		case "zlib":
			err = deflatex.CompressZlib(br, bw, level)
		}
	} else {
		switch format {
		case "raw":
			err = deflatex.DecompressRaw(br, bw, maxOutput)
		case "gzip":
			err = deflatex.DecompressGzip(br, bw, maxOutput)
		case "zlib":
			err = deflatex.DecompressZlib(br, bw, maxOutput)
		}
	}
	if err != nil {
		runError(err.Error())
	}
}
