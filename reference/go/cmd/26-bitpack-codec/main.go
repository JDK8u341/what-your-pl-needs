package main

import (
	"bytes"
	"math"
	"os"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/binx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/bitpackx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
)

func usageError(msg string) {
	_, _ = os.Stderr.Write([]byte("bitpack-codec: " + msg + "\n"))
	os.Exit(2)
}

func runError(msg string) {
	_, _ = os.Stderr.Write([]byte("bitpack-codec: " + msg + "\n"))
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

func readAllInput(path string, hasFile bool) ([]byte, error) {
	var f *os.File
	if !hasFile || path == "-" {
		f = os.Stdin
	} else {
		opened, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		defer opened.Close()
		f = opened
	}
	return coreio.NewBufReader(f).ReadAllBounded(128 << 20)
}

func splitFields(data []byte) []string {
	var out []string
	i := 0
	n := len(data)
	for i < n {
		for i < n && (data[i] == ' ' || data[i] == '\t' || data[i] == '\n' || data[i] == '\r') {
			i++
		}
		if i >= n {
			break
		}
		start := i
		for i < n && data[i] != ' ' && data[i] != '\t' && data[i] != '\n' && data[i] != '\r' {
			i++
		}
		out = append(out, string(data[start:i]))
	}
	return out
}

func splitLines(data []byte) []string {
	var out []string
	start := 0
	for i := 0; i <= len(data); i++ {
		if i == len(data) || data[i] == '\n' {
			line := coreio.StripEOLString(string(data[start:i]))
			out = append(out, line)
			start = i + 1
		}
	}
	return out
}

func cmdVarintEnc(args []string) {
	mode := ""
	asHex := false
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
			case arg == "--mode" || hasPrefix(arg, "--mode="):
				var val string
				if arg == "--mode" {
					if i+1 >= len(args) {
						usageError("missing value for --mode")
					}
					i++
					val = args[i]
				} else {
					val = arg[len("--mode="):]
				}
				mode = val
			case arg == "--hex":
				asHex = true
			default:
				usageError("unknown flag for varint-enc: " + arg)
			}
			continue
		}
		if hasFile {
			usageError("unexpected extra file argument: " + arg)
		}
		hasFile = true
		filePath = arg
	}

	switch mode {
	case "uleb32", "sleb32", "uleb64", "sleb64", "zigzag32", "zigzag64":
	default:
		usageError("invalid or missing --mode: " + mode)
	}

	raw, err := readAllInput(filePath, hasFile)
	if err != nil {
		runError(err.Error())
	}
	tokens := splitFields(raw)
	bw := coreio.NewBufWriter(os.Stdout)
	var encBuf [16]byte

	for _, tok := range tokens {
		var encoded []byte
		switch mode {
		case "uleb32":
			u, ok := coreio.ParseUint64(tok)
			if !ok || u > math.MaxUint32 {
				runError("out-of-range uleb32 integer: " + tok)
			}
			encoded = bitpackx.EncodeULEB128(encBuf[:0], u)
		case "sleb32":
			v, ok := coreio.ParseInt64(tok)
			if !ok || v < math.MinInt32 || v > math.MaxInt32 {
				runError("out-of-range sleb32 integer: " + tok)
			}
			encoded = bitpackx.EncodeSLEB128(encBuf[:0], v)
		case "uleb64":
			u, ok := coreio.ParseUint64(tok)
			if !ok {
				runError("out-of-range uleb64 integer: " + tok)
			}
			encoded = bitpackx.EncodeULEB128(encBuf[:0], u)
		case "sleb64":
			v, ok := coreio.ParseInt64(tok)
			if !ok {
				runError("out-of-range sleb64 integer: " + tok)
			}
			encoded = bitpackx.EncodeSLEB128(encBuf[:0], v)
		case "zigzag32":
			v, ok := coreio.ParseInt64(tok)
			if !ok || v < math.MinInt32 || v > math.MaxInt32 {
				runError("out-of-range zigzag32 integer: " + tok)
			}
			encoded = bitpackx.EncodeULEB128(encBuf[:0], uint64(bitpackx.ZigZag32Encode(int32(v))))
		case "zigzag64":
			v, ok := coreio.ParseInt64(tok)
			if !ok {
				runError("out-of-range zigzag64 integer: " + tok)
			}
			encoded = bitpackx.EncodeULEB128(encBuf[:0], bitpackx.ZigZag64Encode(v))
		}
		if asHex {
			_ = bw.WriteString(binx.HexEncodeLower(encoded))
			_ = bw.WriteByte('\n')
		} else {
			_ = bw.WriteBytes(encoded)
		}
	}
	if err := bw.Flush(); err != nil {
		runError(err.Error())
	}
}

func cmdVarintDec(args []string) {
	mode := ""
	asHex := false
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
			case arg == "--mode" || hasPrefix(arg, "--mode="):
				var val string
				if arg == "--mode" {
					if i+1 >= len(args) {
						usageError("missing value for --mode")
					}
					i++
					val = args[i]
				} else {
					val = arg[len("--mode="):]
				}
				mode = val
			case arg == "--hex":
				asHex = true
			default:
				usageError("unknown flag for varint-dec: " + arg)
			}
			continue
		}
		if hasFile {
			usageError("unexpected extra file argument: " + arg)
		}
		hasFile = true
		filePath = arg
	}

	switch mode {
	case "uleb32", "sleb32", "uleb64", "sleb64", "zigzag32", "zigzag64":
	default:
		usageError("invalid or missing --mode: " + mode)
	}

	raw, err := readAllInput(filePath, hasFile)
	if err != nil {
		runError(err.Error())
	}
	data := raw
	if asHex {
		data, err = binx.HexDecodeBytes(raw, true)
		if err != nil {
			runError("invalid hex input: " + err.Error())
		}
	}

	bw := coreio.NewBufWriter(os.Stdout)
	var numBuf [32]byte
	pos := 0
	for pos < len(data) {
		switch mode {
		case "uleb32":
			v, next, derr := bitpackx.DecodeULEB32(data, pos)
			if derr != nil {
				runError(derr.Error())
			}
			pos = next
			_ = bw.WriteBytes(coreio.AppendUintDecimal(numBuf[:0], uint64(v)))
		case "sleb32":
			v, next, derr := bitpackx.DecodeSLEB32(data, pos)
			if derr != nil {
				runError(derr.Error())
			}
			pos = next
			_ = bw.WriteBytes(coreio.AppendIntDecimal(numBuf[:0], int64(v)))
		case "uleb64":
			v, next, derr := bitpackx.DecodeULEB64(data, pos)
			if derr != nil {
				runError(derr.Error())
			}
			pos = next
			_ = bw.WriteBytes(coreio.AppendUintDecimal(numBuf[:0], v))
		case "sleb64":
			v, next, derr := bitpackx.DecodeSLEB64(data, pos)
			if derr != nil {
				runError(derr.Error())
			}
			pos = next
			_ = bw.WriteBytes(coreio.AppendIntDecimal(numBuf[:0], v))
		case "zigzag32":
			u, next, derr := bitpackx.DecodeULEB32(data, pos)
			if derr != nil {
				runError(derr.Error())
			}
			pos = next
			_ = bw.WriteBytes(coreio.AppendIntDecimal(numBuf[:0], int64(bitpackx.ZigZag32Decode(u))))
		case "zigzag64":
			u, next, derr := bitpackx.DecodeULEB64(data, pos)
			if derr != nil {
				runError(derr.Error())
			}
			pos = next
			_ = bw.WriteBytes(coreio.AppendIntDecimal(numBuf[:0], bitpackx.ZigZag64Decode(u)))
		}
		_ = bw.WriteByte('\n')
	}
	if err := bw.Flush(); err != nil {
		runError(err.Error())
	}
}

func parseWidthsCSV(s string) ([]uint, bool) {
	if len(s) == 0 {
		return nil, false
	}
	var out []uint
	pos := 0
	for {
		rel := coreio.IndexByteString(s[pos:], ',')
		var tok string
		if rel < 0 {
			tok = s[pos:]
		} else {
			tok = s[pos : pos+rel]
		}
		v, ok := coreio.ParseUint64(tok)
		if !ok || v < 1 || v > 24 {
			return nil, false
		}
		out = append(out, uint(v))
		if rel < 0 {
			break
		}
		pos += rel + 1
	}
	return out, true
}

func cmdBitpack(args []string) {
	order := ""
	mode := ""
	widthsStr := ""
	asHex := false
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
			case arg == "--order" || hasPrefix(arg, "--order="):
				var val string
				if arg == "--order" {
					if i+1 >= len(args) {
						usageError("missing value for --order")
					}
					i++
					val = args[i]
				} else {
					val = arg[len("--order="):]
				}
				order = val
			case arg == "--mode" || hasPrefix(arg, "--mode="):
				var val string
				if arg == "--mode" {
					if i+1 >= len(args) {
						usageError("missing value for --mode")
					}
					i++
					val = args[i]
				} else {
					val = arg[len("--mode="):]
				}
				mode = val
			case arg == "--widths" || hasPrefix(arg, "--widths="):
				var val string
				if arg == "--widths" {
					if i+1 >= len(args) {
						usageError("missing value for --widths")
					}
					i++
					val = args[i]
				} else {
					val = arg[len("--widths="):]
				}
				widthsStr = val
			case arg == "--hex":
				asHex = true
			default:
				usageError("unknown flag for bitpack: " + arg)
			}
			continue
		}
		if hasFile {
			usageError("unexpected extra file argument: " + arg)
		}
		hasFile = true
		filePath = arg
	}

	if order != "lsb" && order != "msb" {
		usageError("invalid or missing --order (lsb|msb): " + order)
	}
	if mode != "pack" && mode != "unpack" {
		usageError("invalid or missing --mode (pack|unpack): " + mode)
	}

	raw, err := readAllInput(filePath, hasFile)
	if err != nil {
		runError(err.Error())
	}

	if mode == "pack" {
		var out bytes.Buffer
		bw := coreio.NewBufWriter(&out)
		lw := bitpackx.NewLSBWriter(bw)
		mw := bitpackx.NewMSBWriter(bw)
		for _, line := range splitLines(raw) {
			trimmed := coreio.TrimASCIISpace(line)
			if len(trimmed) == 0 {
				continue
			}
			colon := coreio.IndexByteString(trimmed, ':')
			if colon <= 0 || colon == len(trimmed)-1 {
				runError("invalid bitpack line (expected width:val): " + trimmed)
			}
			wVal, okW := coreio.ParseUint64(trimmed[:colon])
			vVal, okV := coreio.ParseUint64(trimmed[colon+1:])
			if !okW || !okV || wVal < 1 || wVal > 24 || vVal >= (uint64(1)<<wVal) {
				runError("invalid width or value in bitpack line: " + trimmed)
			}
			if order == "lsb" {
				if err := lw.WriteBits(uint32(vVal), uint(wVal)); err != nil {
					runError(err.Error())
				}
			} else {
				if err := mw.WriteBits(uint32(vVal), uint(wVal)); err != nil {
					runError(err.Error())
				}
			}
		}
		if order == "lsb" {
			if err := lw.Flush(); err != nil {
				runError(err.Error())
			}
		} else {
			if err := mw.Flush(); err != nil {
				runError(err.Error())
			}
		}
		stdout := coreio.NewBufWriter(os.Stdout)
		if asHex {
			_ = stdout.WriteString(binx.HexEncodeLower(out.Bytes()) + "\n")
		} else {
			_ = stdout.WriteBytes(out.Bytes())
		}
		if err := stdout.Flush(); err != nil {
			runError(err.Error())
		}
		return
	}

	// unpack
	widths, ok := parseWidthsCSV(widthsStr)
	if !ok {
		usageError("unpack requires valid --widths W1,W2,... (each 1..24)")
	}
	data := raw
	if asHex {
		data, err = binx.HexDecodeBytes(raw, true)
		if err != nil {
			runError("invalid hex input: " + err.Error())
		}
	}
	br := coreio.NewBufReader(bytes.NewReader(data))
	lr := bitpackx.NewLSBReader(br)
	mr := bitpackx.NewMSBReader(br)
	bw := coreio.NewBufWriter(os.Stdout)
	for _, w := range widths {
		var val uint32
		if order == "lsb" {
			val, err = lr.ReadBits(w)
		} else {
			val, err = mr.ReadBits(w)
		}
		if err != nil {
			runError("insufficient bits in bitstream: " + err.Error())
		}
		_ = bw.WriteString(coreio.FormatUintDecimal(uint64(w)) + ":" + coreio.FormatUintDecimal(uint64(val)) + "\n")
	}
	if err := bw.Flush(); err != nil {
		runError(err.Error())
	}
}

func formatBinaryMSB(code uint32, length uint8) string {
	buf := make([]byte, length)
	for i := 0; i < int(length); i++ {
		shift := uint(int(length) - 1 - i)
		if ((code >> shift) & 1) != 0 {
			buf[i] = '1'
		} else {
			buf[i] = '0'
		}
	}
	return string(buf)
}

func cmdCanonicalCodes(args []string) {
	hasFile := false
	filePath := ""
	endFlags := false
	for _, arg := range args {
		if !endFlags && arg == "--" {
			endFlags = true
			continue
		}
		if !endFlags && len(arg) > 1 && arg[0] == '-' {
			usageError("unknown flag for canonical-codes: " + arg)
		}
		if hasFile {
			usageError("unexpected extra file argument: " + arg)
		}
		hasFile = true
		filePath = arg
	}

	raw, err := readAllInput(filePath, hasFile)
	if err != nil {
		runError(err.Error())
	}
	toks := splitFields(raw)
	lengths := make([]uint8, len(toks))
	for i, tok := range toks {
		v, ok := coreio.ParseUint64(tok)
		if !ok || v > 15 {
			runError("invalid bit length (must be 0..15): " + tok)
		}
		lengths[i] = uint8(v)
	}
	codes, err := bitpackx.BuildCanonicalCodes(lengths, 15)
	if err != nil {
		runError(err.Error())
	}
	bw := coreio.NewBufWriter(os.Stdout)
	for sym, L := range lengths {
		if L > 0 {
			_ = bw.WriteString(coreio.FormatUintDecimal(uint64(sym)) + "\t" +
				coreio.FormatUintDecimal(uint64(L)) + "\t" +
				formatBinaryMSB(codes[sym], L) + "\n")
		}
	}
	if err := bw.Flush(); err != nil {
		runError(err.Error())
	}
}

func cmdHuff(args []string, decode bool) {
	hasFile := false
	filePath := ""
	endFlags := false
	for _, arg := range args {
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

	if !decode {
		raw, err := readAllInput(filePath, hasFile)
		if err != nil {
			runError(err.Error())
		}
		if err := bitpackx.EncodeHUF1(raw, coreio.NewBufWriter(os.Stdout)); err != nil {
			runError(err.Error())
		}
		return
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
	if err := bitpackx.DecodeHUF1(coreio.NewBufReader(f), coreio.NewBufWriter(os.Stdout)); err != nil {
		runError(err.Error())
	}
}

func main() {
	args := os.Args[1:]
	if len(args) == 0 {
		usageError("missing subcommand (varint-enc, varint-dec, bitpack, canonical-codes, huff-enc, huff-dec)")
	}
	switch args[0] {
	case "varint-enc":
		cmdVarintEnc(args[1:])
	case "varint-dec":
		cmdVarintDec(args[1:])
	case "bitpack":
		cmdBitpack(args[1:])
	case "canonical-codes":
		cmdCanonicalCodes(args[1:])
	case "huff-enc":
		cmdHuff(args[1:], false)
	case "huff-dec":
		cmdHuff(args[1:], true)
	default:
		usageError("unknown subcommand: " + args[0])
	}
}
