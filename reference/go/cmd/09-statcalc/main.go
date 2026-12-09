package main

import (
	"io"
	"os"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/csvx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/numx"
)

func usageError(msg string) {
	_, _ = os.Stderr.Write([]byte("statcalc: " + msg + "\n"))
	os.Exit(2)
}

func runError(msg string) {
	_, _ = os.Stderr.Write([]byte("statcalc: " + msg + "\n"))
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

func iterValues(f *os.File, isCSV bool, colName string, onValue func(raw string) error) error {
	br := coreio.NewBufReader(f)
	if isCSV {
		cr := csvx.NewReader(br, ',')
		header, eof, err := cr.NextRecord()
		if err != nil {
			return err
		}
		if eof {
			return io.ErrUnexpectedEOF
		}
		colIdx := -1
		for i, h := range header {
			if h == colName {
				colIdx = i
				break
			}
		}
		if colIdx < 0 {
			return os.ErrNotExist
		}
		for {
			rec, eof, rerr := cr.NextRecord()
			if rerr != nil {
				return rerr
			}
			if eof {
				break
			}
			cell := ""
			if colIdx < len(rec) {
				cell = rec[colIdx]
			}
			if err := onValue(cell); err != nil {
				return err
			}
		}
		return nil
	}

	var lineBuf []byte
	for {
		line, err := br.ReadLineInto(lineBuf)
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		lineBuf = line
		trimmed := coreio.TrimASCIIWhitespace(string(line))
		if len(trimmed) == 0 {
			continue
		}
		if err := onValue(trimmed); err != nil {
			return err
		}
	}
	return nil
}

func cmdStats(args []string) {
	isCSV := false
	colName := ""
	hasCol := false
	skipNaN := false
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
			case arg == "--csv":
				isCSV = true
			case arg == "--skip-nan":
				skipNaN = true
			case arg == "--col" || hasPrefix(arg, "--col="):
				if arg == "--col" {
					if i+1 >= len(args) {
						usageError("missing value for --col")
					}
					i++
					colName = args[i]
				} else {
					colName = arg[len("--col="):]
				}
				hasCol = true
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

	if isCSV && (!hasCol || len(colName) == 0) {
		usageError("stats --csv requires --col <NAME>")
	}
	if !isCSV && hasCol {
		usageError("--col requires --csv")
	}

	f, shouldClose := openInput(filePath, hasFile)
	if shouldClose {
		defer f.Close()
	}

	st := numx.NewOnlineStats()
	var vals []float64
	var skipped uint64

	err := iterValues(f, isCSV, colName, func(raw string) error {
		v, isNaN, isInf, perr := numx.ParseFloatStrict(raw)
		if perr != nil {
			runError(perr.Error())
		}
		if isNaN {
			if skipNaN {
				skipped++
				return nil
			}
			runError("encountered NaN without --skip-nan")
		}
		if isInf {
			runError("encountered non-finite infinity value: " + raw)
		}
		st.Update(v)
		vals = append(vals, v)
		return nil
	})
	if err != nil {
		if err == os.ErrNotExist {
			runError("column not found in CSV header: " + colName)
		}
		if err == io.ErrUnexpectedEOF {
			runError("empty CSV input")
		}
		runError(err.Error())
	}

	if st.N == 0 {
		runError("empty dataset (no valid numeric observations)")
	}

	numx.SortFloats(vals)
	median := numx.QuantileSorted(vals, 0.50)
	p95 := numx.QuantileSorted(vals, 0.95)
	p99 := numx.QuantileSorted(vals, 0.99)

	w := coreio.NewBufWriter(os.Stdout)
	_ = w.WriteString("count=" + coreio.FormatUintDecimal(st.N) + "\n")
	_ = w.WriteString("skipped=" + coreio.FormatUintDecimal(skipped) + "\n")
	_ = w.WriteString("sum=" + numx.FormatStatFloat(st.Sum()) + "\n")
	_ = w.WriteString("mean=" + numx.FormatStatFloat(st.Mean) + "\n")
	_ = w.WriteString("variance=" + numx.FormatStatFloat(st.Variance()) + "\n")
	_ = w.WriteString("stddev=" + numx.FormatStatFloat(st.StdDev()) + "\n")
	_ = w.WriteString("min=" + numx.FormatStatFloat(st.Min) + "\n")
	_ = w.WriteString("max=" + numx.FormatStatFloat(st.Max) + "\n")
	_ = w.WriteString("median=" + numx.FormatStatFloat(median) + "\n")
	_ = w.WriteString("p95=" + numx.FormatStatFloat(p95) + "\n")
	_ = w.WriteString("p99=" + numx.FormatStatFloat(p99) + "\n")
	if err := w.Flush(); err != nil {
		runError(err.Error())
	}
}

func cmdLedger(args []string) {
	hasScale := false
	scale := 0
	rateBps := int64(0)
	isCSV := false
	colName := ""
	hasCol := false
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
			case arg == "--csv":
				isCSV = true
			case arg == "--col" || hasPrefix(arg, "--col="):
				if arg == "--col" {
					if i+1 >= len(args) {
						usageError("missing value for --col")
					}
					i++
					colName = args[i]
				} else {
					colName = arg[len("--col="):]
				}
				hasCol = true
			case arg == "--scale" || hasPrefix(arg, "--scale="):
				var val string
				if arg == "--scale" {
					if i+1 >= len(args) {
						usageError("missing value for --scale")
					}
					i++
					val = args[i]
				} else {
					val = arg[len("--scale="):]
				}
				v, ok := coreio.ParseUint64(val)
				if !ok || v > 6 {
					usageError("invalid --scale (must be integer in 0..6): " + val)
				}
				hasScale = true
				scale = int(v)
			case arg == "--rate-bps" || hasPrefix(arg, "--rate-bps="):
				var val string
				if arg == "--rate-bps" {
					if i+1 >= len(args) {
						usageError("missing value for --rate-bps")
					}
					i++
					val = args[i]
				} else {
					val = arg[len("--rate-bps="):]
				}
				v, ok := coreio.ParseUint64(val)
				if !ok || v > 100000 {
					usageError("invalid --rate-bps (must be integer in 0..100000): " + val)
				}
				rateBps = int64(v)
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

	if !hasScale {
		usageError("ledger requires --scale S (0..6)")
	}
	if isCSV && (!hasCol || len(colName) == 0) {
		usageError("ledger --csv requires --col <NAME>")
	}
	if !isCSV && hasCol {
		usageError("--col requires --csv")
	}

	f, shouldClose := openInput(filePath, hasFile)
	if shouldClose {
		defer f.Close()
	}

	var count uint64
	var total int64
	err := iterValues(f, isCSV, colName, func(raw string) error {
		d, perr := numx.ParseDecimal64(raw, scale)
		if perr != nil {
			runError(perr.Error())
		}
		next, oerr := numx.CheckedAdd(total, d.Scaled)
		if oerr != nil {
			runError(oerr.Error())
		}
		total = next
		count++
		return nil
	})
	if err != nil {
		if err == os.ErrNotExist {
			runError("column not found in CSV header: " + colName)
		}
		if err == io.ErrUnexpectedEOF {
			runError("empty CSV input")
		}
		runError(err.Error())
	}

	if count == 0 {
		runError("empty ledger dataset")
	}

	tax, err := numx.MulDivHalfEven(total, rateBps, 10000)
	if err != nil {
		runError(err.Error())
	}
	grandTotal, err := numx.CheckedAdd(total, tax)
	if err != nil {
		runError(err.Error())
	}

	w := coreio.NewBufWriter(os.Stdout)
	_ = w.WriteString("count=" + coreio.FormatUintDecimal(count) + "\n")
	_ = w.WriteString("total=" + numx.FormatDecimal64(total, scale) + "\n")
	_ = w.WriteString("tax=" + numx.FormatDecimal64(tax, scale) + "\n")
	_ = w.WriteString("grand_total=" + numx.FormatDecimal64(grandTotal, scale) + "\n")
	if err := w.Flush(); err != nil {
		runError(err.Error())
	}
}

func main() {
	args := os.Args[1:]
	if len(args) == 0 {
		usageError("missing subcommand (stats or ledger)")
	}
	switch args[0] {
	case "stats":
		cmdStats(args[1:])
	case "ledger":
		cmdLedger(args[1:])
	default:
		usageError("unknown subcommand: " + args[0])
	}
}
