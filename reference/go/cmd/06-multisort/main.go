package main

import (
	"io"
	"math"
	"os"
	"strconv"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/mapx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/sortx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/utf8x"
)

type keyKind uint8

const (
	keyLex keyKind = iota
	keyFold
	keyInt
	keyFloat
)

type keySpec struct {
	wholeLine bool
	start     int // 1-based
	end       int // 1-based (>= start)
	hasMods   bool
	optN      bool
	optG      bool
	optR      bool
	optF      bool
	kind      keyKind
	reverse   bool
}

type cliOpts struct {
	hasSep     bool
	sep        byte
	keys       []keySpec
	globalN    bool
	globalG    bool
	globalR    bool
	globalF    bool
	unique     bool
	check      bool
	hasFileArg bool
	inputFile  string
}

type fieldRange struct {
	start int
	end   int
}

// byteSpan references a raw line inside the flat byte arena without any Go pointers.
type byteSpan struct {
	off    uint64
	length uint64
}

// parsedKey stores a pre-extracted key with zero Go pointers (noscan in GC):
// - keyInt:   a = uint64(int64)
// - keyFloat: a = math.Float64bits(float64)
// - keyLex / keyFold: a = arena offset, b = byte length
type parsedKey struct {
	a uint64
	b uint64
}

func usageError(msg string) {
	_, _ = os.Stderr.Write([]byte("multisort: " + msg + "\n"))
	os.Exit(2)
}

func parseKeySpec(raw string) keySpec {
	if len(raw) == 0 {
		usageError("empty -k spec")
	}
	pos := 0
	startDigits := pos
	for pos < len(raw) && raw[pos] >= '0' && raw[pos] <= '9' {
		pos++
	}
	if pos == startDigits {
		usageError("missing field start in -k " + raw)
	}
	startVal, ok := coreio.ParseUint64(raw[startDigits:pos])
	if !ok || startVal == 0 || startVal > 1<<30 {
		usageError("invalid field start in -k " + raw)
	}
	endVal := startVal
	if pos < len(raw) && raw[pos] == ',' {
		pos++
		endDigits := pos
		for pos < len(raw) && raw[pos] >= '0' && raw[pos] <= '9' {
			pos++
		}
		if pos == endDigits {
			usageError("missing field end in -k " + raw)
		}
		ev, eok := coreio.ParseUint64(raw[endDigits:pos])
		if !eok || ev < startVal || ev > 1<<30 {
			usageError("invalid field end in -k " + raw)
		}
		endVal = ev
	}

	ks := keySpec{
		start: int(startVal),
		end:   int(endVal),
	}
	for ; pos < len(raw); pos++ {
		ks.hasMods = true
		switch raw[pos] {
		case 'n':
			ks.optN = true
		case 'g':
			ks.optG = true
		case 'r':
			ks.optR = true
		case 'f':
			ks.optF = true
		default:
			usageError("invalid modifier in -k " + raw)
		}
	}
	if ks.optN && ks.optG {
		usageError("cannot combine n and g modifiers in -k " + raw)
	}
	return ks
}

func parseArgs(args []string) cliOpts {
	var opts cliOpts
	endFlags := false

	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !endFlags && arg == "--" {
			endFlags = true
			continue
		}
		if !endFlags && len(arg) > 1 && arg[0] == '-' {
			if arg[1] == '-' {
				usageError("unknown flag: " + arg)
			}
			for j := 1; j < len(arg); j++ {
				ch := arg[j]
				switch ch {
				case 'n':
					opts.globalN = true
				case 'g':
					opts.globalG = true
				case 'r':
					opts.globalR = true
				case 'f':
					opts.globalF = true
				case 'u':
					opts.unique = true
				case 'c':
					opts.check = true
				case 't':
					var sepStr string
					if j+1 < len(arg) {
						sepStr = arg[j+1:]
						j = len(arg)
					} else {
						if i+1 >= len(args) {
							usageError("missing argument for -t")
						}
						i++
						sepStr = args[i]
					}
					if len(sepStr) != 1 {
						usageError("separator -t must be a single byte")
					}
					opts.hasSep = true
					opts.sep = sepStr[0]
				case 'k':
					var specStr string
					if j+1 < len(arg) {
						specStr = arg[j+1:]
						j = len(arg)
					} else {
						if i+1 >= len(args) {
							usageError("missing argument for -k")
						}
						i++
						specStr = args[i]
					}
					opts.keys = append(opts.keys, parseKeySpec(specStr))
				default:
					usageError("unknown flag -" + string(ch))
				}
			}
			continue
		}
		if opts.hasFileArg {
			usageError("unexpected extra positional argument: " + arg)
		}
		opts.hasFileArg = true
		opts.inputFile = arg
	}

	if opts.globalN && opts.globalG {
		usageError("cannot specify both -n and -g")
	}

	if len(opts.keys) == 0 {
		ks := keySpec{
			wholeLine: true,
			optN:      opts.globalN,
			optG:      opts.globalG,
			optR:      opts.globalR,
			optF:      opts.globalF,
		}
		finalizeKeySpec(&ks)
		opts.keys = []keySpec{ks}
	} else {
		for i := range opts.keys {
			if !opts.keys[i].hasMods {
				opts.keys[i].optN = opts.globalN
				opts.keys[i].optG = opts.globalG
				opts.keys[i].optR = opts.globalR
				opts.keys[i].optF = opts.globalF
			}
			finalizeKeySpec(&opts.keys[i])
		}
	}
	return opts
}

func finalizeKeySpec(ks *keySpec) {
	ks.reverse = ks.optR
	switch {
	case ks.optN:
		ks.kind = keyInt
	case ks.optG:
		ks.kind = keyFloat
	case ks.optF:
		ks.kind = keyFold
	default:
		ks.kind = keyLex
	}
}

func splitFieldSpans(line []byte, hasSep bool, sep byte, dst []fieldRange) []fieldRange {
	dst = dst[:0]
	n := len(line)
	if hasSep {
		pos := 0
		for {
			rel := coreio.IndexByte(line[pos:], sep)
			if rel < 0 {
				dst = append(dst, fieldRange{start: pos, end: n})
				return dst
			}
			dst = append(dst, fieldRange{start: pos, end: pos + rel})
			pos += rel + 1
		}
	}
	pos := 0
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
		dst = append(dst, fieldRange{start: start, end: pos})
	}
	return dst
}

func trimASCIISpaceBytes(b []byte) []byte {
	lo := 0
	for lo < len(b) && (b[lo] == ' ' || b[lo] == '\t') {
		lo++
	}
	hi := len(b)
	for hi > lo && (b[hi-1] == ' ' || b[hi-1] == '\t') {
		hi--
	}
	return b[lo:hi]
}

func parseIntKeyBytes(raw []byte) int64 {
	b := trimASCIISpaceBytes(raw)
	if len(b) == 0 {
		return 0
	}
	neg := false
	i := 0
	if b[0] == '-' {
		neg = true
		i = 1
	} else if b[0] == '+' {
		i = 1
	}
	if i >= len(b) {
		return 0
	}
	const maxInt64 = uint64(1<<63 - 1)
	const minInt64Abs = uint64(1 << 63)
	limit := maxInt64
	if neg {
		limit = minInt64Abs
	}
	cutoff := limit / 10
	var u uint64
	for ; i < len(b); i++ {
		c := b[i]
		if c < '0' || c > '9' {
			return 0
		}
		d := uint64(c - '0')
		if u > cutoff {
			return 0
		}
		u10 := u * 10
		if u10 > limit-d {
			return 0
		}
		u = u10 + d
	}
	if neg {
		if u == minInt64Abs {
			return -1 << 63
		}
		return -int64(u)
	}
	return int64(u)
}

func parseFloatKeyBytes(raw []byte) float64 {
	b := trimASCIISpaceBytes(raw)
	if len(b) == 0 {
		return 0.0
	}
	s := string(b)
	lower := coreio.ToLowerASCII(s)
	switch lower {
	case "nan", "+nan", "-nan":
		return math.NaN()
	case "inf", "+inf", "infinity", "+infinity":
		return math.Inf(1)
	case "-inf", "-infinity":
		return math.Inf(-1)
	}
	for i := 0; i < len(lower); i++ {
		if lower[i] == '_' || lower[i] == 'x' {
			return 0.0
		}
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0.0
	}
	return v
}

func hasASCIIUpper(b []byte) bool {
	for i := 0; i < len(b); i++ {
		if b[i] >= 'A' && b[i] <= 'Z' {
			return true
		}
	}
	return false
}

// extractKeysIntoArena appends all keys for strippedLine (already stored in arena at lineOff)
// directly into keysDst and arena with zero per-row heap allocations.
func extractKeysIntoArena(
	strippedLine []byte,
	lineOff uint64,
	opts cliOpts,
	fields []fieldRange,
	tmpKey []byte,
	arena []byte,
	keysDst []parsedKey,
) ([]fieldRange, []byte, []byte, []parsedKey) {
	if !opts.keys[0].wholeLine {
		fields = splitFieldSpans(strippedLine, opts.hasSep, opts.sep, fields)
	}
	joinSep := byte(' ')
	if opts.hasSep {
		joinSep = opts.sep
	}

	for _, ks := range opts.keys {
		var keyBytes []byte
		directArenaOff := uint64(0)
		isDirect := false

		if ks.wholeLine {
			keyBytes = strippedLine
			directArenaOff = lineOff
			isDirect = true
		} else if ks.start > len(fields) {
			keyBytes = nil
			directArenaOff = lineOff
			isDirect = true
		} else if ks.start == ks.end {
			fr := fields[ks.start-1]
			keyBytes = strippedLine[fr.start:fr.end]
			directArenaOff = lineOff + uint64(fr.start)
			isDirect = true
		} else {
			hi := ks.end
			if hi > len(fields) {
				hi = len(fields)
			}
			tmpKey = tmpKey[:0]
			for idx := ks.start - 1; idx < hi; idx++ {
				if idx > ks.start-1 {
					tmpKey = append(tmpKey, joinSep)
				}
				fr := fields[idx]
				tmpKey = append(tmpKey, strippedLine[fr.start:fr.end]...)
			}
			keyBytes = tmpKey
		}

		switch ks.kind {
		case keyInt:
			keysDst = append(keysDst, parsedKey{a: uint64(parseIntKeyBytes(keyBytes))})
		case keyFloat:
			keysDst = append(keysDst, parsedKey{a: math.Float64bits(parseFloatKeyBytes(keyBytes))})
		case keyFold:
			if isDirect && !hasASCIIUpper(keyBytes) {
				keysDst = append(keysDst, parsedKey{a: directArenaOff, b: uint64(len(keyBytes))})
			} else {
				off := uint64(len(arena))
				arena = append(arena, keyBytes...)
				coreio.ToLowerASCIIInPlace(arena[off:])
				keysDst = append(keysDst, parsedKey{a: off, b: uint64(len(keyBytes))})
			}
		default: // keyLex
			if isDirect {
				keysDst = append(keysDst, parsedKey{a: directArenaOff, b: uint64(len(keyBytes))})
			} else {
				off := uint64(len(arena))
				arena = append(arena, keyBytes...)
				keysDst = append(keysDst, parsedKey{a: off, b: uint64(len(keyBytes))})
			}
		}
	}

	return fields, tmpKey, arena, keysDst
}

func compareKey(a parsedKey, arenaA []byte, b parsedKey, arenaB []byte, ks keySpec) int {
	var c int
	switch ks.kind {
	case keyInt:
		ia := int64(a.a)
		ib := int64(b.a)
		if ia < ib {
			c = -1
		} else if ia > ib {
			c = 1
		}
	case keyFloat:
		c = sortx.CompareFloatGeneral(math.Float64frombits(a.a), math.Float64frombits(b.a))
	default:
		c = coreio.CompareBytes(arenaA[a.a:a.a+a.b], arenaB[b.a:b.a+b.b])
	}
	if ks.reverse {
		c = -c
	}
	return c
}

func main() {
	opts := parseArgs(os.Args[1:])

	var inFile *os.File
	if !opts.hasFileArg || opts.inputFile == "-" {
		inFile = os.Stdin
	} else {
		f, err := os.Open(opts.inputFile)
		if err != nil {
			_, _ = os.Stderr.Write([]byte("multisort: " + opts.inputFile + ": " + err.Error() + "\n"))
			os.Exit(1)
		}
		inFile = f
		defer f.Close()
	}

	// Keep stdlib DAG references explicit (#02 utf8x, #05 mapx).
	_ = utf8x.ValidScalar('a')
	_ = mapx.HashString64("")

	r := coreio.NewBufReader(inFile)
	var lineBuf []byte
	var fieldScratch []fieldRange
	var tmpKey []byte
	numKeys := len(opts.keys)

	if opts.check {
		var prevArena, curArena []byte
		prevKeys := make([]parsedKey, 0, numKeys)
		curKeys := make([]parsedKey, 0, numKeys)
		var lineNum uint64

		for {
			line, err := r.ReadLineInto(lineBuf)
			if err == io.EOF {
				break
			}
			if err != nil {
				_, _ = os.Stderr.Write([]byte("multisort: read error: " + err.Error() + "\n"))
				os.Exit(1)
			}
			lineBuf = line
			lineNum++
			stripped := coreio.StripEOL(line)

			curArena = append(curArena[:0], stripped...)
			curKeys = curKeys[:0]
			fieldScratch, tmpKey, curArena, curKeys = extractKeysIntoArena(
				stripped, 0, opts, fieldScratch, tmpKey, curArena, curKeys,
			)

			if lineNum > 1 {
				cmp := 0
				for k := 0; k < numKeys; k++ {
					cmp = compareKey(prevKeys[k], prevArena, curKeys[k], curArena, opts.keys[k])
					if cmp != 0 {
						break
					}
				}
				if cmp > 0 || (opts.unique && cmp == 0) {
					_, _ = os.Stderr.Write([]byte("multisort: disorder at line " + coreio.FormatUintDecimal(lineNum) + "\n"))
					os.Exit(1)
				}
			}

			prevArena, curArena = curArena, prevArena
			prevKeys, curKeys = curKeys, prevKeys
		}
		return
	}

	// Contiguous pointer-free arena storage for all lines & pre-extracted keys.
	var arena []byte
	var rawSpans []byteSpan
	var allKeys []parsedKey

	for {
		line, err := r.ReadLineInto(lineBuf)
		if err == io.EOF {
			break
		}
		if err != nil {
			_, _ = os.Stderr.Write([]byte("multisort: read error: " + err.Error() + "\n"))
			os.Exit(1)
		}
		lineBuf = line
		stripped := coreio.StripEOL(line)

		lineOff := uint64(len(arena))
		arena = append(arena, stripped...)
		rawSpans = append(rawSpans, byteSpan{off: lineOff, length: uint64(len(stripped))})
		fieldScratch, tmpKey, arena, allKeys = extractKeysIntoArena(
			stripped, lineOff, opts, fieldScratch, tmpKey, arena, allKeys,
		)
	}

	nRows := len(rawSpans)
	if nRows == 0 {
		return
	}

	order := make([]int32, nRows)
	for i := range order {
		order[i] = int32(i)
	}

	specs := opts.keys
	cmpIdx := func(ia, ib int32) int {
		baseA := int(ia) * numKeys
		baseB := int(ib) * numKeys
		for k := 0; k < numKeys; k++ {
			if c := compareKey(allKeys[baseA+k], arena, allKeys[baseB+k], arena, specs[k]); c != 0 {
				return c
			}
		}
		return 0
	}
	sortx.SortStable(order, cmpIdx)

	w := coreio.NewBufWriter(os.Stdout)
	for i := 0; i < nRows; i++ {
		if opts.unique && i > 0 && cmpIdx(order[i-1], order[i]) == 0 {
			continue
		}
		sp := rawSpans[order[i]]
		if err := w.WriteBytes(arena[sp.off : sp.off+sp.length]); err != nil {
			_, _ = os.Stderr.Write([]byte("multisort: write error: " + err.Error() + "\n"))
			os.Exit(1)
		}
		if err := w.WriteByte('\n'); err != nil {
			_, _ = os.Stderr.Write([]byte("multisort: write error: " + err.Error() + "\n"))
			os.Exit(1)
		}
	}
	if err := w.Flush(); err != nil {
		_, _ = os.Stderr.Write([]byte("multisort: flush error: " + err.Error() + "\n"))
		os.Exit(1)
	}
}
