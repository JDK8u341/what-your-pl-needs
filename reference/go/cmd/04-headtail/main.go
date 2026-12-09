package main

import (
	"os"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/ringbuf"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/utf8x"
)

type windowMode int

const (
	modeHeadLines windowMode = iota
	modeHeadBytes
	modeTailLines
	modeTailLinesFrom
	modeTailBytes
)

func usageError(msg string) {
	_, _ = os.Stderr.Write([]byte("headtail: " + msg + "\n"))
	os.Exit(2)
}

func parseWindowArgs(args []string) (mode windowMode, count uint64, files []string) {
	if len(args) == 0 {
		usageError("missing subcommand (expected head or tail)")
	}
	sub := args[0]
	if sub != "head" && sub != "tail" {
		usageError("unknown subcommand: " + sub)
	}

	hasN := false
	hasC := false
	plusMode := false
	count = 10

	i := 1
	for i < len(args) {
		arg := args[i]
		if arg == "--" {
			i++
			files = append(files, args[i:]...)
			break
		}
		if arg == "-" || len(arg) == 0 || arg[0] != '-' {
			files = append(files, args[i:]...)
			break
		}
		if arg == "-n" || (len(arg) > 2 && arg[0] == '-' && arg[1] == 'n') {
			if hasC {
				usageError("cannot specify both -n and -c")
			}
			var valStr string
			if arg == "-n" {
				if i+1 >= len(args) {
					usageError("missing value for -n")
				}
				i++
				valStr = args[i]
			} else {
				valStr = arg[2:]
			}
			if len(valStr) == 0 {
				usageError("empty value for -n")
			}
			isPlus := false
			if valStr[0] == '+' {
				if sub != "tail" {
					usageError("+K is only supported with tail -n")
				}
				isPlus = true
				valStr = valStr[1:]
			}
			v, ok := coreio.ParseUint64(valStr)
			if !ok {
				usageError("invalid integer for -n: " + args[i])
			}
			hasN = true
			plusMode = isPlus
			count = v
			i++
			continue
		}
		if arg == "-c" || (len(arg) > 2 && arg[0] == '-' && arg[1] == 'c') {
			if hasN {
				usageError("cannot specify both -n and -c")
			}
			var valStr string
			if arg == "-c" {
				if i+1 >= len(args) {
					usageError("missing value for -c")
				}
				i++
				valStr = args[i]
			} else {
				valStr = arg[2:]
			}
			v, ok := coreio.ParseUint64(valStr)
			if !ok {
				usageError("invalid integer for -c: " + args[i])
			}
			hasC = true
			count = v
			i++
			continue
		}
		usageError("unknown flag: " + arg)
	}

	if sub == "head" {
		if hasC {
			mode = modeHeadBytes
		} else {
			mode = modeHeadLines
		}
	} else {
		if hasC {
			mode = modeTailBytes
		} else if plusMode {
			mode = modeTailLinesFrom
		} else {
			mode = modeTailLines
		}
	}
	return mode, count, files
}

func runWindow(r *coreio.BufReader, w *coreio.BufWriter, mode windowMode, count uint64) error {
	switch mode {
	case modeHeadLines:
		return ringbuf.HeadLines(r, w, count)
	case modeHeadBytes:
		return ringbuf.HeadBytes(r, w, count)
	case modeTailLines:
		return ringbuf.TailLines(r, w, count)
	case modeTailLinesFrom:
		return ringbuf.TailLinesFrom(r, w, count)
	case modeTailBytes:
		return ringbuf.TailBytes(r, w, count)
	default:
		return nil
	}
}

// processFile opens, processes, and immediately closes a single input file
// so file descriptors never accumulate across large multi-file runs (DP-07).
func processFile(arg string, w *coreio.BufWriter, mode windowMode, count uint64, showHeader bool, printedCount *int) bool {
	var f *os.File
	var label string
	isStdin := arg == "-"
	if isStdin {
		f = os.Stdin
		label = "standard input"
	} else {
		opened, err := os.Open(arg)
		if err != nil {
			_, _ = os.Stderr.Write([]byte("headtail: " + arg + ": " + err.Error() + "\n"))
			return false
		}
		f = opened
		defer f.Close()
		label = arg
	}

	if showHeader {
		if *printedCount > 0 {
			if err := w.WriteByte('\n'); err != nil {
				_, _ = os.Stderr.Write([]byte("headtail: write error: " + err.Error() + "\n"))
				return false
			}
		}
		if err := w.WriteString("==> " + label + " <==\n"); err != nil {
			_, _ = os.Stderr.Write([]byte("headtail: write error: " + err.Error() + "\n"))
			return false
		}
	}
	*printedCount++

	// Validate header label UTF-8 without altering raw arg bytes (references utf8x).
	_ = utf8x.Validate([]byte(label))

	r := coreio.NewBufReader(f)
	if err := runWindow(r, w, mode, count); err != nil {
		_, _ = os.Stderr.Write([]byte("headtail: " + arg + ": " + err.Error() + "\n"))
		return false
	}
	return true
}

func main() {
	mode, count, files := parseWindowArgs(os.Args[1:])
	w := coreio.NewBufWriter(os.Stdout)

	if len(files) == 0 {
		r := coreio.NewBufReader(os.Stdin)
		if err := runWindow(r, w, mode, count); err != nil {
			_, _ = os.Stderr.Write([]byte("headtail: " + err.Error() + "\n"))
			os.Exit(1)
		}
		if err := w.Flush(); err != nil {
			_, _ = os.Stderr.Write([]byte("headtail: " + err.Error() + "\n"))
			os.Exit(1)
		}
		return
	}

	showHeader := len(files) >= 2
	printedCount := 0
	hadError := false
	for _, arg := range files {
		if !processFile(arg, w, mode, count, showHeader, &printedCount) {
			hadError = true
		}
	}
	if err := w.Flush(); err != nil {
		_, _ = os.Stderr.Write([]byte("headtail: " + err.Error() + "\n"))
		os.Exit(1)
	}
	if hadError {
		os.Exit(1)
	}
}
