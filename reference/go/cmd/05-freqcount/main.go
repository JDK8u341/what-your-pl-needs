package main

import (
	"io"
	"os"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/utf8x"
)

type cliConfig struct {
	hasDelim   bool
	delim      []byte
	hasField   bool
	field      uint64
	foldASCII  bool
	hasTop     bool
	topK       uint64
	minCount   uint64
	inputFile  string
	hasFileArg bool
}

func usageError(msg string) {
	_, _ = os.Stderr.Write([]byte("freqcount: " + msg + "\n"))
	os.Exit(2)
}

func parseFlags(args []string) cliConfig {
	cfg := cliConfig{
		minCount: 1,
	}
	endFlags := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !endFlags && arg == "--" {
			endFlags = true
			continue
		}
		if !endFlags && len(arg) > 1 && arg[0] == '-' {
			switch {
			case arg == "-i":
				cfg.foldASCII = true
			case arg == "-d":
				if i+1 >= len(args) {
					usageError("missing value for -d")
				}
				i++
				if len(args[i]) == 0 {
					usageError("delimiter -d must be non-empty")
				}
				cfg.hasDelim = true
				cfg.delim = []byte(args[i])
			case arg == "-f":
				if i+1 >= len(args) {
					usageError("missing value for -f")
				}
				i++
				v, ok := coreio.ParseUint64(args[i])
				if !ok || v == 0 {
					usageError("invalid positive field index for -f: " + args[i])
				}
				cfg.hasField = true
				cfg.field = v
			case arg == "--top" || hasPrefix(arg, "--top="):
				var valStr string
				if arg == "--top" {
					if i+1 >= len(args) {
						usageError("missing value for --top")
					}
					i++
					valStr = args[i]
				} else {
					valStr = arg[len("--top="):]
				}
				v, ok := coreio.ParseUint64(valStr)
				if !ok {
					usageError("invalid non-negative integer for --top: " + valStr)
				}
				cfg.hasTop = true
				cfg.topK = v
			case arg == "--min-count" || hasPrefix(arg, "--min-count="):
				var valStr string
				if arg == "--min-count" {
					if i+1 >= len(args) {
						usageError("missing value for --min-count")
					}
					i++
					valStr = args[i]
				} else {
					valStr = arg[len("--min-count="):]
				}
				v, ok := coreio.ParseUint64(valStr)
				if !ok || v == 0 {
					usageError("invalid positive integer for --min-count: " + valStr)
				}
				cfg.minCount = v
			default:
				usageError("unknown flag: " + arg)
			}
			continue
		}
		if cfg.hasFileArg {
			usageError("unexpected extra positional file argument: " + arg)
		}
		cfg.hasFileArg = true
		cfg.inputFile = arg
	}
	if cfg.hasDelim && !cfg.hasField {
		cfg.hasField = true
		cfg.field = 1
	}
	return cfg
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

func indexSubslice(haystack, needle []byte) int {
	nLen := len(needle)
	if nLen == 0 {
		return 0
	}
	if nLen == 1 {
		return coreio.IndexByte(haystack, needle[0])
	}
	limit := len(haystack) - nLen
	first := needle[0]
	for i := 0; i <= limit; i++ {
		if haystack[i] != first {
			continue
		}
		match := true
		for j := 1; j < nLen; j++ {
			if haystack[i+j] != needle[j] {
				match = false
				break
			}
		}
		if match {
			return i
		}
	}
	return -1
}

// extractField extracts the configured key slice from line (with EOL already stripped).
// Returns (key, true) if present, or (nil, false) if the line has fewer than cfg.field fields.
func extractField(line []byte, cfg cliConfig) ([]byte, bool) {
	if !cfg.hasDelim && !cfg.hasField {
		return line, true
	}
	if cfg.hasDelim {
		var fieldIdx uint64 = 1
		pos := 0
		for {
			rel := indexSubslice(line[pos:], cfg.delim)
			if rel < 0 {
				if fieldIdx == cfg.field {
					return line[pos:], true
				}
				return nil, false
			}
			if fieldIdx == cfg.field {
				return line[pos : pos+rel], true
			}
			pos += rel + len(cfg.delim)
			fieldIdx++
		}
	}
	// Whitespace-delimited mode (runs of ASCII ' ' and '\t', trimming leading/trailing).
	n := len(line)
	pos := 0
	var fieldIdx uint64
	for pos < n {
		for pos < n && (line[pos] == ' ' || line[pos] == '\t') {
			pos++
		}
		if pos >= n {
			break
		}
		start := pos
		for pos < n && line[pos] != ' ' && line[pos] != '\t' {
			pos++
		}
		fieldIdx++
		if fieldIdx == cfg.field {
			return line[start:pos], true
		}
	}
	return nil, false
}

// Local clean-room merge sort to preserve acyclic DAG (#05 cannot import #06 sortx).
func sortFreqEntries(items []mapx.Entry[string, uint64]) {
	n := len(items)
	if n <= 1 {
		return
	}
	src := items
	dst := make([]mapx.Entry[string, uint64], n)
	swapped := false
	for width := 1; width < n; width *= 2 {
		for left := 0; left < n; left += 2 * width {
			mid := left + width
			if mid > n {
				mid = n
			}
			right := left + 2*width
			if right > n {
				right = n
			}
			i, j, k := left, mid, left
			for i < mid && j < right {
				if entryBefore(src[i], src[j]) {
					dst[k] = src[i]
					i++
				} else {
					dst[k] = src[j]
					j++
				}
				k++
			}
			for i < mid {
				dst[k] = src[i]
				i++
				k++
			}
			for j < right {
				dst[k] = src[j]
				j++
				k++
			}
		}
		src, dst = dst, src
		swapped = !swapped
	}
	if swapped {
		copy(items, src)
	}
}

func entryBefore(a, b mapx.Entry[string, uint64]) bool {
	if a.Value != b.Value {
		return a.Value > b.Value
	}
	return coreio.CompareStrings(a.Key, b.Key) <= 0
}

func main() {
	cfg := parseFlags(os.Args[1:])

	var inFile *os.File
	if !cfg.hasFileArg || cfg.inputFile == "-" {
		inFile = os.Stdin
	} else {
		f, err := os.Open(cfg.inputFile)
		if err != nil {
			_, _ = os.Stderr.Write([]byte("freqcount: " + cfg.inputFile + ": " + err.Error() + "\n"))
			os.Exit(1)
		}
		inFile = f
		defer f.Close()
	}

	if cfg.hasDelim {
		_ = utf8x.Validate(cfg.delim)
	}

	counts := mapx.NewStringMap[uint64]()
	r := coreio.NewBufReader(inFile)
	var lineBuf []byte

	for {
		line, err := r.ReadLineInto(lineBuf)
		if err == io.EOF {
			break
		}
		if err != nil {
			_, _ = os.Stderr.Write([]byte("freqcount: read error: " + err.Error() + "\n"))
			os.Exit(1)
		}
		lineBuf = line
		trimmed := coreio.StripEOL(line)
		key, ok := extractField(trimmed, cfg)
		if !ok {
			continue
		}
		if cfg.foldASCII {
			coreio.ToLowerASCIIInPlace(key)
		}
		mapx.IncrementBytes(counts, key)
	}

	if cfg.hasTop && cfg.topK == 0 {
		return
	}

	entries := make([]mapx.Entry[string, uint64], 0, counts.Len())
	counts.ForEach(func(k string, v uint64) {
		if v >= cfg.minCount {
			entries = append(entries, mapx.Entry[string, uint64]{Key: k, Value: v})
		}
	})

	sortFreqEntries(entries)

	limit := len(entries)
	if cfg.hasTop && cfg.topK < uint64(limit) {
		limit = int(cfg.topK)
	}

	w := coreio.NewBufWriter(os.Stdout)
	var numBuf [24]byte
	for i := 0; i < limit; i++ {
		num := coreio.AppendUintDecimal(numBuf[:0], entries[i].Value)
		if err := w.WriteBytes(num); err != nil {
			_, _ = os.Stderr.Write([]byte("freqcount: write error: " + err.Error() + "\n"))
			os.Exit(1)
		}
		if err := w.WriteByte('\t'); err != nil {
			_, _ = os.Stderr.Write([]byte("freqcount: write error: " + err.Error() + "\n"))
			os.Exit(1)
		}
		if err := w.WriteString(entries[i].Key); err != nil {
			_, _ = os.Stderr.Write([]byte("freqcount: write error: " + err.Error() + "\n"))
			os.Exit(1)
		}
		if err := w.WriteByte('\n'); err != nil {
			_, _ = os.Stderr.Write([]byte("freqcount: write error: " + err.Error() + "\n"))
			os.Exit(1)
		}
	}
	if err := w.Flush(); err != nil {
		_, _ = os.Stderr.Write([]byte("freqcount: flush error: " + err.Error() + "\n"))
		os.Exit(1)
	}
}
