package main

import (
	"io"
	"os"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/unicodex"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/utf8x"
)

func usageError(msg string) {
	_, _ = os.Stderr.Write([]byte("grapheme-fmt: " + msg + "\n"))
	os.Exit(2)
}

func runError(msg string) {
	_, _ = os.Stderr.Write([]byte("grapheme-fmt: " + msg + "\n"))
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

var hexUpper = [16]byte{'0', '1', '2', '3', '4', '5', '6', '7', '8', '9', 'A', 'B', 'C', 'D', 'E', 'F'}

func appendHexCP(dst []byte, cp uint32) []byte {
	var tmp [8]byte
	i := len(tmp)
	for {
		i--
		tmp[i] = hexUpper[cp&0xF]
		cp >>= 4
		if cp == 0 && len(tmp)-i >= 4 {
			break
		}
	}
	return append(dst, tmp[i:]...)
}

func cmdSegment(args []string) {
	hasFile := false
	filePath := ""
	endFlags := false
	for _, arg := range args {
		if !endFlags && arg == "--" {
			endFlags = true
			continue
		}
		if !endFlags && len(arg) > 1 && arg[0] == '-' {
			usageError("unknown flag for segment: " + arg)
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
	data, err := coreio.NewBufReader(f).ReadAllBounded(128 << 20)
	if err != nil {
		runError(err.Error())
	}
	if !utf8x.Validate(data) {
		runError("input is not valid UTF-8")
	}

	w := coreio.NewBufWriter(os.Stdout)
	var lineBuf []byte
	offset := 0
	rem := data
	for len(rem) > 0 {
		cluster, next := unicodex.NextGrapheme(rem)
		end := offset + len(cluster)
		lineBuf = lineBuf[:0]
		first := true
		for pos := 0; pos < len(cluster); {
			cp, width, _ := utf8x.DecodeNext(cluster[pos:])
			if !first {
				lineBuf = append(lineBuf, ' ')
			}
			first = false
			lineBuf = appendHexCP(lineBuf, cp)
			pos += width
		}
		lineBuf = append(lineBuf, "\tw="...)
		lineBuf = coreio.AppendUintDecimal(lineBuf, uint64(unicodex.GraphemeWidth(cluster)))
		lineBuf = append(lineBuf, "\tb="...)
		lineBuf = coreio.AppendUintDecimal(lineBuf, uint64(offset))
		lineBuf = append(lineBuf, '.', '.')
		lineBuf = coreio.AppendUintDecimal(lineBuf, uint64(end))
		lineBuf = append(lineBuf, '\n')
		if err := w.WriteBytes(lineBuf); err != nil {
			runError(err.Error())
		}
		offset = end
		rem = next
	}
	if err := w.Flush(); err != nil {
		runError(err.Error())
	}
}

func cmdWidth(args []string) {
	hasFile := false
	filePath := ""
	endFlags := false
	for _, arg := range args {
		if !endFlags && arg == "--" {
			endFlags = true
			continue
		}
		if !endFlags && len(arg) > 1 && arg[0] == '-' {
			usageError("unknown flag for width: " + arg)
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
	bw := coreio.NewBufWriter(os.Stdout)
	var lineBuf []byte
	var outBuf []byte

	for {
		raw, err := br.ReadLineInto(lineBuf)
		if err == io.EOF {
			break
		}
		if err != nil {
			runError(err.Error())
		}
		lineBuf = raw
		stripped := coreio.StripEOL(raw)
		if !utf8x.Validate(stripped) {
			runError("input is not valid UTF-8")
		}
		dw, gc, cc, bc := unicodex.LineMetrics(stripped)
		outBuf = outBuf[:0]
		outBuf = coreio.AppendUintDecimal(outBuf, uint64(dw))
		outBuf = append(outBuf, '\t')
		outBuf = coreio.AppendUintDecimal(outBuf, uint64(gc))
		outBuf = append(outBuf, '\t')
		outBuf = coreio.AppendUintDecimal(outBuf, uint64(cc))
		outBuf = append(outBuf, '\t')
		outBuf = coreio.AppendUintDecimal(outBuf, uint64(bc))
		outBuf = append(outBuf, '\n')
		if err := bw.WriteBytes(outBuf); err != nil {
			runError(err.Error())
		}
	}
	if err := bw.Flush(); err != nil {
		runError(err.Error())
	}
}

func cmdWrap(args []string) {
	cols := 0
	hasCols := false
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
			case arg == "--cols" || hasPrefix(arg, "--cols="):
				var val string
				if arg == "--cols" {
					if i+1 >= len(args) {
						usageError("missing value for --cols")
					}
					i++
					val = args[i]
				} else {
					val = arg[len("--cols="):]
				}
				v, ok := coreio.ParseUint64(val)
				if !ok || v == 0 || v > 1<<24 {
					usageError("invalid --cols (must be >= 1): " + val)
				}
				cols = int(v)
				hasCols = true
			default:
				usageError("unknown flag for wrap: " + arg)
			}
			continue
		}
		if hasFile {
			usageError("unexpected extra file argument: " + arg)
		}
		hasFile = true
		filePath = arg
	}
	if !hasCols {
		usageError("wrap requires --cols <W>")
	}

	f, shouldClose := openInput(filePath, hasFile)
	if shouldClose {
		defer f.Close()
	}
	br := coreio.NewBufReader(f)
	bw := coreio.NewBufWriter(os.Stdout)
	var lineBuf []byte
	for {
		raw, err := br.ReadLineInto(lineBuf)
		if err == io.EOF {
			break
		}
		if err != nil {
			runError(err.Error())
		}
		lineBuf = raw
		stripped := coreio.StripEOL(raw)
		if !utf8x.Validate(stripped) {
			runError("input is not valid UTF-8")
		}
		wrapped := unicodex.Wrap(string(stripped), cols)
		for _, wl := range wrapped {
			if err := bw.WriteString(wl); err != nil {
				runError(err.Error())
			}
			if err := bw.WriteByte('\n'); err != nil {
				runError(err.Error())
			}
		}
	}
	if err := bw.Flush(); err != nil {
		runError(err.Error())
	}
}

func cmdTruncate(args []string) {
	cols := 0
	hasCols := false
	ellipsis := "…"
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
			case arg == "--cols" || hasPrefix(arg, "--cols="):
				var val string
				if arg == "--cols" {
					if i+1 >= len(args) {
						usageError("missing value for --cols")
					}
					i++
					val = args[i]
				} else {
					val = arg[len("--cols="):]
				}
				v, ok := coreio.ParseUint64(val)
				if !ok || v == 0 || v > 1<<24 {
					usageError("invalid --cols (must be >= 1): " + val)
				}
				cols = int(v)
				hasCols = true
			case arg == "--ellipsis" || hasPrefix(arg, "--ellipsis="):
				if arg == "--ellipsis" {
					if i+1 >= len(args) {
						usageError("missing value for --ellipsis")
					}
					i++
					ellipsis = args[i]
				} else {
					ellipsis = arg[len("--ellipsis="):]
				}
				if !utf8x.Validate([]byte(ellipsis)) {
					usageError("invalid UTF-8 in --ellipsis")
				}
			default:
				usageError("unknown flag for truncate: " + arg)
			}
			continue
		}
		if hasFile {
			usageError("unexpected extra file argument: " + arg)
		}
		hasFile = true
		filePath = arg
	}
	if !hasCols {
		usageError("truncate requires --cols <W>")
	}

	f, shouldClose := openInput(filePath, hasFile)
	if shouldClose {
		defer f.Close()
	}
	br := coreio.NewBufReader(f)
	bw := coreio.NewBufWriter(os.Stdout)
	var lineBuf []byte
	for {
		raw, err := br.ReadLineInto(lineBuf)
		if err == io.EOF {
			break
		}
		if err != nil {
			runError(err.Error())
		}
		lineBuf = raw
		stripped := coreio.StripEOL(raw)
		if !utf8x.Validate(stripped) {
			runError("input is not valid UTF-8")
		}
		out := unicodex.Truncate(string(stripped), cols, ellipsis)
		if err := bw.WriteString(out); err != nil {
			runError(err.Error())
		}
		if err := bw.WriteByte('\n'); err != nil {
			runError(err.Error())
		}
	}
	if err := bw.Flush(); err != nil {
		runError(err.Error())
	}
}

func splitSingleByte(s string, delim byte) []string {
	var out []string
	pos := 0
	for {
		rel := coreio.IndexByteString(s[pos:], delim)
		if rel < 0 {
			out = append(out, s[pos:])
			break
		}
		out = append(out, s[pos:pos+rel])
		pos += rel + 1
	}
	return out
}

func cmdTable(args []string) {
	delim := byte('\t')
	pad := 2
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
				if len(val) != 1 {
					usageError("--delim must be a single byte")
				}
				delim = val[0]
			case arg == "--pad" || hasPrefix(arg, "--pad="):
				var val string
				if arg == "--pad" {
					if i+1 >= len(args) {
						usageError("missing value for --pad")
					}
					i++
					val = args[i]
				} else {
					val = arg[len("--pad="):]
				}
				v, ok := coreio.ParseUint64(val)
				if !ok || v == 0 || v > 1024 {
					usageError("invalid --pad (must be >= 1): " + val)
				}
				pad = int(v)
			default:
				usageError("unknown flag for table: " + arg)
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
	br := coreio.NewBufReader(f)
	type cell struct {
		text  string
		width int
	}
	var rows [][]cell
	var colMax []int
	var lineBuf []byte

	for {
		raw, err := br.ReadLineInto(lineBuf)
		if err == io.EOF {
			break
		}
		if err != nil {
			runError(err.Error())
		}
		lineBuf = raw
		stripped := coreio.StripEOL(raw)
		if !utf8x.Validate(stripped) {
			runError("input is not valid UTF-8")
		}
		parts := splitSingleByte(string(stripped), delim)
		row := make([]cell, len(parts))
		for j, p := range parts {
			w := unicodex.StringWidth(p)
			row[j] = cell{text: p, width: w}
			for len(colMax) <= j {
				colMax = append(colMax, 0)
			}
			if w > colMax[j] {
				colMax[j] = w
			}
		}
		rows = append(rows, row)
	}

	bw := coreio.NewBufWriter(os.Stdout)
	for _, row := range rows {
		for j, c := range row {
			if err := bw.WriteString(c.text); err != nil {
				runError(err.Error())
			}
			if j < len(row)-1 {
				spaces := colMax[j] - c.width + pad
				for s := 0; s < spaces; s++ {
					if err := bw.WriteByte(' '); err != nil {
						runError(err.Error())
					}
				}
			}
		}
		if err := bw.WriteByte('\n'); err != nil {
			runError(err.Error())
		}
	}
	if err := bw.Flush(); err != nil {
		runError(err.Error())
	}
}

func main() {
	args := os.Args[1:]
	if len(args) == 0 {
		usageError("missing subcommand (segment, width, wrap, truncate, table)")
	}
	switch args[0] {
	case "segment":
		cmdSegment(args[1:])
	case "width":
		cmdWidth(args[1:])
	case "wrap":
		cmdWrap(args[1:])
	case "truncate":
		cmdTruncate(args[1:])
	case "table":
		cmdTable(args[1:])
	default:
		usageError("unknown subcommand: " + args[0])
	}
}
