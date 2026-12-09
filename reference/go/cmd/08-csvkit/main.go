package main

import (
	"io"
	"os"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/csvx"
)

func usageError(msg string) {
	_, _ = os.Stderr.Write([]byte("csvkit: " + msg + "\n"))
	os.Exit(2)
}

func runError(msg string) {
	_, _ = os.Stderr.Write([]byte("csvkit: " + msg + "\n"))
	os.Exit(1)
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

func splitCommaSpec(spec string) []string {
	if len(spec) == 0 {
		return nil
	}
	var out []string
	pos := 0
	for {
		rel := coreio.IndexByteString(spec[pos:], ',')
		if rel < 0 {
			out = append(out, spec[pos:])
			break
		}
		out = append(out, spec[pos:pos+rel])
		pos += rel + 1
	}
	return out
}

func cmdValidate(args []string) {
	strictCols := false
	delim := byte(',')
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
			case arg == "--strict-cols":
				strictCols = true
			case arg == "--delim" || hasPrefix(arg, "--delim="):
				var val string
				if arg == "--delim" {
					if i+1 >= len(args) {
						usageError("missing value for --delim")
					}
					i++
					val = args[i]
				} else {
					val = arg[len("--delim="):]
				}
				d, err := csvx.ValidateDelim(val)
				if err != nil {
					usageError(err.Error())
				}
				delim = d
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

	f, shouldClose := openInput(filePath, hasFile)
	if shouldClose {
		defer f.Close()
	}

	reader := csvx.NewReader(coreio.NewBufReader(f), delim)
	var rows uint64
	cols := 0
	for {
		rec, eof, err := reader.NextRecord()
		if err != nil {
			runError(err.Error())
		}
		if eof {
			break
		}
		rows++
		if rows == 1 {
			cols = len(rec)
		} else if strictCols && len(rec) != cols {
			runError("ragged row at row " + coreio.FormatUintDecimal(rows) + ": expected " +
				coreio.FormatUintDecimal(uint64(cols)) + " cols, got " + coreio.FormatUintDecimal(uint64(len(rec))))
		}
	}

	w := coreio.NewBufWriter(os.Stdout)
	_ = w.WriteString("rows=" + coreio.FormatUintDecimal(rows) + " cols=" + coreio.FormatUintDecimal(uint64(cols)) + "\n")
	if err := w.Flush(); err != nil {
		runError(err.Error())
	}
}

func cmdSelect(args []string) {
	colsSpec := ""
	hasCols := false
	noHeader := false
	delim := byte(',')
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
			case arg == "--no-header":
				noHeader = true
			case arg == "--cols" || hasPrefix(arg, "--cols="):
				if arg == "--cols" {
					if i+1 >= len(args) {
						usageError("missing value for --cols")
					}
					i++
					colsSpec = args[i]
				} else {
					colsSpec = arg[len("--cols="):]
				}
				hasCols = true
			case arg == "--delim" || hasPrefix(arg, "--delim="):
				var val string
				if arg == "--delim" {
					if i+1 >= len(args) {
						usageError("missing value for --delim")
					}
					i++
					val = args[i]
				} else {
					val = arg[len("--delim="):]
				}
				d, err := csvx.ValidateDelim(val)
				if err != nil {
					usageError(err.Error())
				}
				delim = d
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

	if !hasCols || len(colsSpec) == 0 {
		usageError("select requires non-empty --cols <SPEC>")
	}
	tokens := splitCommaSpec(colsSpec)
	for _, tok := range tokens {
		if len(tok) == 0 {
			usageError("empty column entry in --cols")
		}
	}

	var indices []int
	if noHeader {
		indices = make([]int, len(tokens))
		for i, tok := range tokens {
			v, ok := coreio.ParseUint64(tok)
			if !ok || v == 0 || v > 1<<30 {
				usageError("invalid 1-based column index in --cols: " + tok)
			}
			indices[i] = int(v - 1)
		}
	}

	f, shouldClose := openInput(filePath, hasFile)
	if shouldClose {
		defer f.Close()
	}

	reader := csvx.NewReader(coreio.NewBufReader(f), delim)
	writer := csvx.NewWriter(coreio.NewBufWriter(os.Stdout), delim)

	if !noHeader {
		header, eof, err := reader.NextRecord()
		if err != nil {
			runError(err.Error())
		}
		if eof {
			runError("empty CSV input (missing header)")
		}
		indices = make([]int, len(tokens))
		for i, name := range tokens {
			found := -1
			for j, h := range header {
				if h == name {
					found = j
					break
				}
			}
			if found < 0 {
				runError("unknown header column: " + name)
			}
			indices[i] = found
		}
		proj := make([]string, len(indices))
		for i, idx := range indices {
			proj[i] = header[idx]
		}
		if err := writer.WriteRecord(proj); err != nil {
			runError(err.Error())
		}
	}

	proj := make([]string, len(indices))
	for {
		rec, eof, err := reader.NextRecord()
		if err != nil {
			runError(err.Error())
		}
		if eof {
			break
		}
		for i, idx := range indices {
			if idx < len(rec) {
				proj[i] = rec[idx]
			} else {
				proj[i] = ""
			}
		}
		if err := writer.WriteRecord(proj); err != nil {
			runError(err.Error())
		}
	}

	if err := writer.Flush(); err != nil {
		runError(err.Error())
	}
}

func cmdToTSV(args []string) {
	delim := byte(',')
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
			case arg == "--delim" || hasPrefix(arg, "--delim="):
				var val string
				if arg == "--delim" {
					if i+1 >= len(args) {
						usageError("missing value for --delim")
					}
					i++
					val = args[i]
				} else {
					val = arg[len("--delim="):]
				}
				d, err := csvx.ValidateDelim(val)
				if err != nil {
					usageError(err.Error())
				}
				delim = d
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

	f, shouldClose := openInput(filePath, hasFile)
	if shouldClose {
		defer f.Close()
	}

	reader := csvx.NewReader(coreio.NewBufReader(f), delim)
	bw := coreio.NewBufWriter(os.Stdout)

	for {
		rec, eof, err := reader.NextRecord()
		if err != nil {
			runError(err.Error())
		}
		if eof {
			break
		}
		if err := csvx.WriteTSVRecord(bw, rec); err != nil {
			runError(err.Error())
		}
	}
	if err := bw.Flush(); err != nil {
		runError(err.Error())
	}
}

func cmdFromTSV(args []string) {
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
			usageError("unknown flag: " + arg)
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

	br := coreio.NewBufReader(f)
	_, _ = br.ConsumePrefix([]byte{0xEF, 0xBB, 0xBF})
	writer := csvx.NewWriter(coreio.NewBufWriter(os.Stdout), ',')

	var lineBuf []byte
	for {
		line, err := br.ReadLineInto(lineBuf)
		if err == io.EOF {
			break
		}
		if err != nil {
			runError(err.Error())
		}
		lineBuf = line
		fields, perr := csvx.ParseTSVLine(coreio.StripEOL(line))
		if perr != nil {
			runError(perr.Error())
		}
		if err := writer.WriteRecord(fields); err != nil {
			runError(err.Error())
		}
	}
	if err := writer.Flush(); err != nil {
		runError(err.Error())
	}
}

func cmdJoin(args []string) {
	leftPath := ""
	rightPath := ""
	onCol := ""
	how := "inner"
	delim := byte(',')

	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--left" || hasPrefix(arg, "--left="):
			if arg == "--left" {
				if i+1 >= len(args) {
					usageError("missing value for --left")
				}
				i++
				leftPath = args[i]
			} else {
				leftPath = arg[len("--left="):]
			}
		case arg == "--right" || hasPrefix(arg, "--right="):
			if arg == "--right" {
				if i+1 >= len(args) {
					usageError("missing value for --right")
				}
				i++
				rightPath = args[i]
			} else {
				rightPath = arg[len("--right="):]
			}
		case arg == "--on" || hasPrefix(arg, "--on="):
			if arg == "--on" {
				if i+1 >= len(args) {
					usageError("missing value for --on")
				}
				i++
				onCol = args[i]
			} else {
				onCol = arg[len("--on="):]
			}
		case arg == "--how" || hasPrefix(arg, "--how="):
			if arg == "--how" {
				if i+1 >= len(args) {
					usageError("missing value for --how")
				}
				i++
				how = args[i]
			} else {
				how = arg[len("--how="):]
			}
		case arg == "--delim" || hasPrefix(arg, "--delim="):
			var val string
			if arg == "--delim" {
				if i+1 >= len(args) {
					usageError("missing value for --delim")
				}
				i++
				val = args[i]
			} else {
				val = arg[len("--delim="):]
			}
			d, err := csvx.ValidateDelim(val)
			if err != nil {
				usageError(err.Error())
			}
			delim = d
		default:
			usageError("unexpected argument for join: " + arg)
		}
	}

	if leftPath == "" || rightPath == "" || onCol == "" {
		usageError("join requires --left, --right, and --on")
	}
	if how != "inner" && how != "left" {
		usageError("join --how must be inner or left, got: " + how)
	}

	lf, err := os.Open(leftPath)
	if err != nil {
		runError(leftPath + ": " + err.Error())
	}
	defer lf.Close()

	rf, err := os.Open(rightPath)
	if err != nil {
		runError(rightPath + ": " + err.Error())
	}
	defer rf.Close()

	leftReader := csvx.NewReader(coreio.NewBufReader(lf), delim)
	rightReader := csvx.NewReader(coreio.NewBufReader(rf), delim)
	outWriter := csvx.NewWriter(coreio.NewBufWriter(os.Stdout), delim)

	if err := csvx.HashJoin(leftReader, rightReader, outWriter, onCol, how); err != nil {
		runError(err.Error())
	}
}

func main() {
	args := os.Args[1:]
	if len(args) == 0 {
		usageError("missing subcommand (validate, select, to-tsv, from-tsv, join)")
	}
	switch args[0] {
	case "validate":
		cmdValidate(args[1:])
	case "select":
		cmdSelect(args[1:])
	case "to-tsv":
		cmdToTSV(args[1:])
	case "from-tsv":
		cmdFromTSV(args[1:])
	case "join":
		cmdJoin(args[1:])
	default:
		usageError("unknown subcommand: " + args[0])
	}
}
