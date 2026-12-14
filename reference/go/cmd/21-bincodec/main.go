package main

import (
	"os"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/binx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
)

func usageError(msg string) {
	_, _ = os.Stderr.Write([]byte("bincodec: " + msg + "\n"))
	os.Exit(2)
}

func runError(msg string) {
	_, _ = os.Stderr.Write([]byte("bincodec: " + msg + "\n"))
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

func openInput(path string, hasFile bool) (*os.File, bool) {
	if !hasFile || path == "-" {
		return os.Stdin, false
	}
	f, err := os.Open(path)
	if err != nil {
		runError(path + ": " + err.Error())
	}
	return f, true
}

func cmdEncodeDecode(args []string, isDecode bool) {
	algName := ""
	hasAlg := false
	noPad := false
	ignoreWS := false
	hasFile := false
	filePath := ""
	endFlags := false

	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !endFlags && arg == "--" {
			endFlags = true
			continue
		}
		if !endFlags && len(arg) > 1 && arg[0] == '-' {
			switch {
			case arg == "--alg" || hasPrefix(arg, "--alg="):
				var val string
				if arg == "--alg" {
					if i+1 >= len(args) {
						usageError("missing value for --alg")
					}
					i++
					val = args[i]
				} else {
					val = arg[len("--alg="):]
				}
				algName = val
				hasAlg = true
			case arg == "--no-pad":
				noPad = true
			case arg == "--ignore-ws":
				if !isDecode {
					usageError("--ignore-ws is only valid for decode")
				}
				ignoreWS = true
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

	if !hasAlg {
		usageError("missing required --alg flag")
	}
	alg, ok := binx.ParseAlg(algName)
	if !ok {
		usageError("unknown --alg: " + algName)
	}

	f, shouldClose := openInput(filePath, hasFile)
	if shouldClose {
		defer f.Close()
	}
	br := coreio.NewBufReader(f)
	bw := coreio.NewBufWriter(os.Stdout)

	var err error
	if isDecode {
		err = binx.DecodeStream(br, bw, alg, noPad, ignoreWS)
	} else {
		err = binx.EncodeStream(br, bw, alg, noPad)
	}
	if err != nil {
		runError(err.Error())
	}
}

func cmdHexdump(args []string) {
	width := 16
	hasFile := false
	filePath := ""
	endFlags := false

	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !endFlags && arg == "--" {
			endFlags = true
			continue
		}
		if !endFlags && len(arg) > 1 && arg[0] == '-' {
			switch {
			case arg == "--width" || hasPrefix(arg, "--width="):
				var val string
				if arg == "--width" {
					if i+1 >= len(args) {
						usageError("missing value for --width")
					}
					i++
					val = args[i]
				} else {
					val = arg[len("--width="):]
				}
				v, ok := coreio.ParseUint64(val)
				if !ok || v < 1 || v > 64 {
					usageError("invalid --width (must be 1..64): " + val)
				}
				width = int(v)
			default:
				usageError("unknown flag for hexdump: " + arg)
			}
			continue
		}
		if hasFile {
			usageError("unexpected extra file argument: " + arg)
		}
		hasFile = true
		filePath = arg
	}

	f, shouldClose := openInput(filePath, hasFile)
	if shouldClose {
		defer f.Close()
	}
	if err := binx.Hexdump(coreio.NewBufReader(f), coreio.NewBufWriter(os.Stdout), width); err != nil {
		runError(err.Error())
	}
}

func main() {
	args := os.Args[1:]
	if len(args) == 0 {
		usageError("missing subcommand (encode, decode, hexdump)")
	}
	switch args[0] {
	case "encode":
		cmdEncodeDecode(args[1:], false)
	case "decode":
		cmdEncodeDecode(args[1:], true)
	case "hexdump":
		cmdHexdump(args[1:])
	default:
		usageError("unknown subcommand: " + args[0])
	}
}
