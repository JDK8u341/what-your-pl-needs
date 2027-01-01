package suites

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/runner/internal/oracle"
)

func suite26BitpackCodec() ChallengeSuite {
	return ChallengeSuite{
		ID:              26,
		Slug:            "bitpack-codec",
		Title:           "Unaligned Bitstream, LEB128/ZigZag Varint, Min-Heap & Canonical Huffman",
		Stage:           3,
		HostTier:        "L1",
		HarnessMode:     "fs-sandbox",
		DesignPressures: []string{"DP-05", "DP-08", "DP-12"},
		Reuses:          []int{1, 5, 6, 12, 21},
		Cases:           buildCases26BitpackCodec,
	}
}

// Reference LEB128 / ZigZag encoders for runner-side test vector generation.
func refEncodeULEB(v uint64) []byte {
	var out []byte
	for {
		b := byte(v & 0x7F)
		v >>= 7
		if v != 0 {
			b |= 0x80
		}
		out = append(out, b)
		if v == 0 {
			break
		}
	}
	return out
}

func refEncodeSLEB(v int64) []byte {
	var out []byte
	for {
		b := byte(v & 0x7F)
		v >>= 7
		more := !((v == 0 && (b&0x40) == 0) || (v == -1 && (b&0x40) != 0))
		if more {
			b |= 0x80
		}
		out = append(out, b)
		if !more {
			break
		}
	}
	return out
}

func refZigZag32(n int32) uint32 {
	if n >= 0 {
		return uint32(n) << 1
	}
	return (uint32(-(n + 1)) << 1) | 1
}

func refZigZag64(n int64) uint64 {
	if n >= 0 {
		return uint64(n) << 1
	}
	return (uint64(-(n + 1)) << 1) | 1
}

type refBitField struct {
	width int
	val   uint32
}

func refPackBits(fields []refBitField, msb bool) []byte {
	var out []byte
	var cur byte
	bitPos := 0
	for _, f := range fields {
		if msb {
			for i := f.width - 1; i >= 0; i-- {
				bit := byte((f.val >> uint(i)) & 1)
				cur |= bit << uint(7-bitPos)
				bitPos++
				if bitPos == 8 {
					out = append(out, cur)
					cur = 0
					bitPos = 0
				}
			}
		} else {
			for i := 0; i < f.width; i++ {
				bit := byte((f.val >> uint(i)) & 1)
				cur |= bit << uint(bitPos)
				bitPos++
				if bitPos == 8 {
					out = append(out, cur)
					cur = 0
					bitPos = 0
				}
			}
		}
	}
	if bitPos > 0 {
		out = append(out, cur)
	}
	return out
}

// refBuildHUF1 builds a valid HUF1 binary container for a given raw payload using a
// simple canonical length table (used to verify huff-dec independently of huff-enc).
func refBuildHUF1(data []byte) []byte {
	var out bytes.Buffer
	out.WriteString("HUF1")
	var lenBuf [8]byte
	binary.LittleEndian.PutUint64(lenBuf[:], uint64(len(data)))
	out.Write(lenBuf[:])
	if len(data) == 0 {
		return out.Bytes()
	}

	// Collect distinct symbols in ascending order.
	var seen [256]bool
	var syms []int
	for _, b := range data {
		if !seen[b] {
			seen[b] = true
			syms = append(syms, int(b))
		}
	}
	var lengths [256]byte
	if len(syms) == 1 {
		lengths[syms[0]] = 1
	} else {
		// Assign uniform ceiling-log2 code length (valid Kraft <= 1 and <= 8 bits).
		bits := 1
		for (1 << bits) < len(syms) {
			bits++
		}
		for _, s := range syms {
			lengths[s] = byte(bits)
		}
	}
	out.Write(lengths[:])

	// Build RFC 1951 §3.2.2 canonical codes.
	var blCount [16]uint32
	for _, l := range lengths {
		if l > 0 {
			blCount[l]++
		}
	}
	var nextCode [16]uint32
	var code uint32
	for bits := 1; bits <= 15; bits++ {
		code = (code + blCount[bits-1]) << 1
		nextCode[bits] = code
	}
	var codes [256]uint32
	for s := 0; s < 256; s++ {
		if l := lengths[s]; l > 0 {
			codes[s] = nextCode[l]
			nextCode[l]++
		}
	}

	// Emit MSB-first canonical bitstream.
	var cur byte
	bitPos := 0
	for _, b := range data {
		l := int(lengths[b])
		c := codes[b]
		for i := l - 1; i >= 0; i-- {
			bit := byte((c >> uint(i)) & 1)
			cur |= bit << uint(7-bitPos)
			bitPos++
			if bitPos == 8 {
				out.WriteByte(cur)
				cur = 0
				bitPos = 0
			}
		}
	}
	if bitPos > 0 {
		out.WriteByte(cur)
	}
	return out.Bytes()
}

func validateHUF1Header(blob []byte, wantOrigLen uint64) (lengths [256]byte, err error) {
	if len(blob) < 12 {
		return lengths, fmt.Errorf("HUF1 too short: %d bytes", len(blob))
	}
	if string(blob[:4]) != "HUF1" {
		return lengths, fmt.Errorf("bad HUF1 magic %q", string(blob[:4]))
	}
	gotLen := binary.LittleEndian.Uint64(blob[4:12])
	if gotLen != wantOrigLen {
		return lengths, fmt.Errorf("HUF1 orig_len = %d, want %d", gotLen, wantOrigLen)
	}
	if wantOrigLen == 0 {
		if len(blob) != 12 {
			return lengths, fmt.Errorf("empty HUF1 must be exactly 12 bytes, got %d", len(blob))
		}
		return lengths, nil
	}
	if len(blob) < 268 {
		return lengths, fmt.Errorf("non-empty HUF1 shorter than 268 bytes (%d)", len(blob))
	}
	copy(lengths[:], blob[12:268])
	var kraft uint32
	nonZero := 0
	for s, l := range lengths {
		if l > 15 {
			return lengths, fmt.Errorf("symbol %d has code length %d > 15", s, l)
		}
		if l > 0 {
			nonZero++
			kraft += 1 << (15 - l)
		}
	}
	if nonZero == 0 {
		return lengths, fmt.Errorf("non-empty HUF1 has zero symbols with length > 0")
	}
	if kraft > (1 << 15) {
		return lengths, fmt.Errorf("HUF1 over-subscribed Kraft sum %d > 32768", kraft)
	}
	return lengths, nil
}

func buildVarintBatch(count int) ([]byte, []byte, string) {
	var inBuf bytes.Buffer
	var rawEnc bytes.Buffer
	var decLines bytes.Buffer
	state := uint64(0x9E3779B97F4A7C15)
	for i := 0; i < count; i++ {
		state ^= state << 13
		state ^= state >> 7
		state ^= state << 17
		var v int64
		switch i % 7 {
		case 0:
			v = int64(state % 128)
		case 1:
			v = -int64(state % 128)
		case 2:
			v = int64(state & 0xFFFF)
		case 3:
			v = -int64(state & 0xFFFFFFFF)
		case 4:
			v = int64(state)
		case 5:
			v = math.MinInt64
		default:
			v = math.MaxInt64
		}
		s := strconv.FormatInt(v, 10)
		inBuf.WriteString(s)
		inBuf.WriteByte('\n')
		decLines.WriteString(s)
		decLines.WriteByte('\n')
		rawEnc.Write(refEncodeULEB(refZigZag64(v)))
	}
	return inBuf.Bytes(), rawEnc.Bytes(), decLines.String()
}

func buildSkewedTextPayload(size int) []byte {
	const corpus = "The quick brown fox jumps over the lazy dog. " +
		"Canonical Huffman coding assigns shorter bitstrings to frequent symbols like e, t, a, o, i, n, s, r! " +
		"000000000000000011111111222233445566778899\n"
	out := make([]byte, size)
	for i := 0; i < size; i++ {
		out[i] = corpus[i%len(corpus)]
	}
	return out
}

func buildCases26BitpackCodec() []TestCase {
	// 1. Varint vectors across all 6 modes (both raw binary and --hex round-trip).
	type varintModeSpec struct {
		mode   string
		values []string
		hexes  []string
		raw    []byte
	}
	makeMode := func(mode string, vals []string, encode func(string) []byte) varintModeSpec {
		var hexes []string
		var raw []byte
		for _, v := range vals {
			b := encode(v)
			hexes = append(hexes, hex.EncodeToString(b))
			raw = append(raw, b...)
		}
		return varintModeSpec{mode: mode, values: vals, hexes: hexes, raw: raw}
	}
	modeSpecs := []varintModeSpec{
		makeMode("uleb32",
			[]string{"0", "1", "127", "128", "16383", "16384", "624485", "4294967295"},
			func(s string) []byte {
				u, _ := strconv.ParseUint(s, 10, 32)
				return refEncodeULEB(u)
			}),
		makeMode("sleb32",
			[]string{"0", "1", "-1", "63", "64", "-64", "-65", "127", "-128", "-123456", "2147483647", "-2147483648"},
			func(s string) []byte {
				n, _ := strconv.ParseInt(s, 10, 32)
				return refEncodeSLEB(n)
			}),
		makeMode("uleb64",
			[]string{"0", "1", "127", "128", "4294967295", "4294967296", "9223372036854775807", "18446744073709551615"},
			func(s string) []byte {
				u, _ := strconv.ParseUint(s, 10, 64)
				return refEncodeULEB(u)
			}),
		makeMode("sleb64",
			[]string{"0", "1", "-1", "63", "64", "-64", "-65", "2147483647", "-2147483648", "9223372036854775807", "-9223372036854775808"},
			func(s string) []byte {
				n, _ := strconv.ParseInt(s, 10, 64)
				return refEncodeSLEB(n)
			}),
		makeMode("zigzag32",
			[]string{"0", "-1", "1", "-2", "2", "127", "-128", "2147483647", "-2147483648"},
			func(s string) []byte {
				n, _ := strconv.ParseInt(s, 10, 32)
				return refEncodeULEB(uint64(refZigZag32(int32(n))))
			}),
		makeMode("zigzag64",
			[]string{"0", "-1", "1", "-2", "2", "127", "-128", "9223372036854775807", "-9223372036854775808"},
			func(s string) []byte {
				n, _ := strconv.ParseInt(s, 10, 64)
				return refEncodeULEB(refZigZag64(n))
			}),
	}

	// Bitpack test fields covering widths 1, 3, 5, 7, 13, 17, 24.
	bitFields := []refBitField{
		{1, 1},
		{3, 5},
		{5, 19},
		{7, 0x5A},
		{13, 0x1A5C},
		{17, 0x1BEEF},
		{24, 0xABCDEF},
		{1, 0},
		{4, 15},
	}
	var packLines bytes.Buffer
	var widthStrs []string
	for _, f := range bitFields {
		fmt.Fprintf(&packLines, "%d:%d\n", f.width, f.val)
		widthStrs = append(widthStrs, strconv.Itoa(f.width))
	}
	widthsCSV := strings.Join(widthStrs, ",")
	wantPackLSB := refPackBits(bitFields, false)
	wantPackMSB := refPackBits(bitFields, true)

	// Fibonacci-frequency payload: 20 symbols with F_1..F_20 frequencies -> unconstrained depth 19 (> 15!).
	var fibPayload bytes.Buffer
	f1, f2 := 1, 1
	for sym := 0; sym < 20; sym++ {
		count := f1
		for k := 0; k < count; k++ {
			fibPayload.WriteByte(byte('A' + sym))
		}
		f1, f2 = f2, f1+f2
	}
	fibBytes := fibPayload.Bytes() // 17,710 bytes
	allABytes := bytes.Repeat([]byte{'A'}, 65536)
	englishSample := buildSkewedTextPayload(16384)
	refHufInput := []byte("Canonical HUF1 interop verification: 0123456789 \x00\xff\x7f\x80!")
	refHufBlob := refBuildHUF1(refHufInput)

	cases := []TestCase{
		// ---- Gate 1: Smoke ----
		{
			Name:        "varint_roundtrip_all_modes",
			Category:    CategorySmoke,
			Description: "All 6 varint modes (uleb32/sleb32/uleb64/sleb64/zigzag32/zigzag64) across boundary extremes (raw & --hex)",
			Argv:        []string{"varint-enc", "--mode", "uleb32", "--hex"},
			Stdin:       []byte(strings.Join(modeSpecs[0].values, "\n") + "\n"),
			Timeout:     10 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "VarintAllModes",
				Fn: func(act oracle.Actual) oracle.Result {
					want0 := strings.Join(modeSpecs[0].hexes, "\n") + "\n"
					if res := (oracle.ExactBytes{Expected: []byte(want0)}).Verify(act); !res.Passed {
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					for _, ms := range modeSpecs {
						inTxt := []byte(strings.Join(ms.values, " ") + "\n")
						wantLines := []byte(strings.Join(ms.values, "\n") + "\n")
						wantHex := []byte(strings.Join(ms.hexes, "\n") + "\n")

						// 1. Raw encode
						encRaw, err := act.Invoke([]string{"varint-enc", "--mode", ms.mode}, inTxt)
						if err != nil {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("%s raw enc invoke: %v", ms.mode, err)}
						}
						if r := (oracle.ExactBytes{Expected: ms.raw}).Verify(encRaw); !r.Passed {
							r.Message = fmt.Sprintf("%s raw encode: %s", ms.mode, r.Message)
							return r
						}

						// 2. Hex encode
						encHex, err := act.Invoke([]string{"varint-enc", "--mode", ms.mode, "--hex"}, inTxt)
						if err != nil {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("%s hex enc invoke: %v", ms.mode, err)}
						}
						if r := (oracle.ExactBytes{Expected: wantHex}).Verify(encHex); !r.Passed {
							r.Message = fmt.Sprintf("%s hex encode: %s", ms.mode, r.Message)
							return r
						}

						// 3. Raw decode
						decRaw, err := act.Invoke([]string{"varint-dec", "--mode", ms.mode}, ms.raw)
						if err != nil {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("%s raw dec invoke: %v", ms.mode, err)}
						}
						if r := (oracle.ExactBytes{Expected: wantLines}).Verify(decRaw); !r.Passed {
							r.Message = fmt.Sprintf("%s raw decode: %s", ms.mode, r.Message)
							return r
						}

						// 4. Hex decode (including uppercase hex)
						decHex, err := act.Invoke([]string{"varint-dec", "--mode", ms.mode, "--hex"}, []byte(strings.ToUpper(string(wantHex))))
						if err != nil {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("%s hex dec invoke: %v", ms.mode, err)}
						}
						if r := (oracle.ExactBytes{Expected: wantLines}).Verify(decHex); !r.Passed {
							r.Message = fmt.Sprintf("%s hex decode: %s", ms.mode, r.Message)
							return r
						}
					}
					return oracle.Result{Passed: true, Message: "all 6 varint modes verified"}
				},
			},
		},

		// ---- Gate 1: Conformance ----
		{
			Name:        "wasm_overlong_varint_reject",
			Category:    CategoryConformance,
			Description: "Rejects all Wasm 1.0 §5.2.2 overlong varints, unused high bits, truncated streams, and out-of-range inputs",
			Argv:        []string{"varint-dec", "--mode", "uleb32", "--hex"},
			Stdin:       []byte("808080808000\n"), // 6-byte uleb32
			Timeout:     10 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "WasmOverlongVarintReject",
				Fn: func(act oracle.Actual) oracle.Result {
					reject1 := oracle.ExitAndNonEmptyStderr{WantExit: 1}
					if res := reject1.Verify(act); !res.Passed {
						res.Message = "6B uleb32: " + res.Message
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					badDec := []struct {
						label string
						mode  string
						hexIn string
					}{
						{"uleb32_5th_byte_0x10", "uleb32", "8080808010"},
						{"uleb32_5th_byte_0x7f", "uleb32", "ffffffff7f"},
						{"uleb32_truncated", "uleb32", "80"},
						{"zigzag32_6bytes", "zigzag32", "808080808000"},
						{"zigzag32_5th_byte_0x10", "zigzag32", "8080808010"},
						{"sleb32_6bytes", "sleb32", "808080808000"},
						{"sleb32_5th_byte_0x08", "sleb32", "8080808008"},
						{"sleb32_5th_byte_0x77", "sleb32", "8080808077"},
						{"sleb32_5th_byte_0x40", "sleb32", "8080808040"},
						{"uleb64_11bytes", "uleb64", "8080808080808080808000"},
						{"uleb64_10th_byte_0x02", "uleb64", "80808080808080808002"},
						{"zigzag64_10th_byte_0x02", "zigzag64", "80808080808080808002"},
						{"sleb64_11bytes", "sleb64", "8080808080808080808000"},
						{"sleb64_10th_byte_0x01", "sleb64", "80808080808080808001"},
						{"sleb64_10th_byte_0x7e", "sleb64", "8080808080808080807e"},
						{"sleb64_truncated", "sleb64", "ff80"},
					}
					for _, tc := range badDec {
						raw, _ := hex.DecodeString(tc.hexIn)
						r, err := act.Invoke([]string{"varint-dec", "--mode", tc.mode}, raw)
						if err != nil {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("%s invoke: %v", tc.label, err)}
						}
						if res := reject1.Verify(r); !res.Passed {
							res.Message = fmt.Sprintf("%s: %s", tc.label, res.Message)
							return res
						}
					}
					// Out-of-range inputs to varint-enc -> exit 1
					badEnc := []struct {
						label string
						mode  string
						val   string
					}{
						{"uleb32_neg", "uleb32", "-1\n"},
						{"uleb32_overflow", "uleb32", "4294967296\n"},
						{"sleb32_overflow", "sleb32", "2147483648\n"},
						{"sleb32_underflow", "sleb32", "-2147483649\n"},
						{"uleb64_overflow", "uleb64", "18446744073709551616\n"},
						{"sleb64_overflow", "sleb64", "9223372036854775808\n"},
					}
					for _, tc := range badEnc {
						r, err := act.Invoke([]string{"varint-enc", "--mode", tc.mode}, []byte(tc.val))
						if err != nil {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("%s invoke: %v", tc.label, err)}
						}
						if res := reject1.Verify(r); !res.Passed {
							res.Message = fmt.Sprintf("%s: %s", tc.label, res.Message)
							return res
						}
					}
					return oracle.Result{Passed: true, Message: "all 23 invalid varint vectors rejected"}
				},
			},
		},
		{
			Name:        "bitpack_lsb_and_msb",
			Category:    CategoryConformance,
			Description: "Unaligned 1..24-bit packing & unpacking in both LSB and MSB orders against exact reference bytes",
			Argv:        []string{"bitpack", "--order", "lsb", "--mode", "pack", "--hex"},
			Stdin:       packLines.Bytes(),
			Timeout:     10 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "BitpackLSBAndMSB",
				Fn: func(act oracle.Actual) oracle.Result {
					if res := (oracle.ExactBytes{Expected: []byte(hex.EncodeToString(wantPackLSB) + "\n")}).Verify(act); !res.Passed {
						res.Message = "lsb pack --hex: " + res.Message
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					// LSB raw pack -> unpack
					lsbRaw, err := act.Invoke([]string{"bitpack", "--order", "lsb", "--mode", "pack"}, packLines.Bytes())
					if err != nil {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("lsb pack raw: %v", err)}
					}
					if res := (oracle.ExactBytes{Expected: wantPackLSB}).Verify(lsbRaw); !res.Passed {
						res.Message = "lsb pack raw: " + res.Message
						return res
					}
					lsbUnpack, err := act.Invoke([]string{"bitpack", "--order", "lsb", "--mode", "unpack", "--widths", widthsCSV}, wantPackLSB)
					if err != nil {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("lsb unpack: %v", err)}
					}
					if res := (oracle.ExactBytes{Expected: packLines.Bytes()}).Verify(lsbUnpack); !res.Passed {
						res.Message = "lsb unpack: " + res.Message
						return res
					}

					// MSB hex pack, raw pack, and hex unpack
					msbHex, err := act.Invoke([]string{"bitpack", "--order", "msb", "--mode", "pack", "--hex"}, packLines.Bytes())
					if err != nil {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("msb pack hex: %v", err)}
					}
					if res := (oracle.ExactBytes{Expected: []byte(hex.EncodeToString(wantPackMSB) + "\n")}).Verify(msbHex); !res.Passed {
						res.Message = "msb pack hex: " + res.Message
						return res
					}
					msbUnpack, err := act.Invoke([]string{"bitpack", "--order", "msb", "--mode", "unpack", "--widths", widthsCSV, "--hex"}, msbHex.Stdout)
					if err != nil {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("msb unpack hex: %v", err)}
					}
					if res := (oracle.ExactBytes{Expected: packLines.Bytes()}).Verify(msbUnpack); !res.Passed {
						res.Message = "msb unpack hex: " + res.Message
						return res
					}

					// Insufficient bits -> exit 1
					shortUnpack, err := act.Invoke([]string{"bitpack", "--order", "lsb", "--mode", "unpack", "--widths", "8,8"}, []byte{0xFF})
					if err != nil {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("short unpack: %v", err)}
					}
					if res := (oracle.ExitAndNonEmptyStderr{WantExit: 1}).Verify(shortUnpack); !res.Passed {
						res.Message = "short unpack: " + res.Message
						return res
					}
					return oracle.Result{Passed: true, Message: "LSB and MSB bitpack verified"}
				},
			},
		},
		{
			Name:        "rfc1951_canonical_codes",
			Category:    CategoryConformance,
			Description: "RFC 1951 §3.2.2 canonical Huffman code assignment and Kraft over-subscription rejection",
			Argv:        []string{"canonical-codes"},
			Stdin:       []byte("3 3 3 3 3 2 4 4\n"),
			Timeout:     10 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "RFC1951CanonicalCodes",
				Fn: func(act oracle.Actual) oracle.Result {
					wantRFC := "0\t3\t010\n1\t3\t011\n2\t3\t100\n3\t3\t101\n4\t3\t110\n5\t2\t00\n6\t4\t1110\n7\t4\t1111\n"
					if res := (oracle.ExactBytes{Expected: []byte(wantRFC)}).Verify(act); !res.Passed {
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					// Sparse lengths (0-length symbols skipped)
					sparse, err := act.Invoke([]string{"canonical-codes"}, []byte("0 2 0 1 2\n"))
					if err != nil {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("sparse invoke: %v", err)}
					}
					if res := (oracle.ExactBytes{Expected: []byte("1\t2\t10\n3\t1\t0\n4\t2\t11\n")}).Verify(sparse); !res.Passed {
						res.Message = "sparse canonical codes: " + res.Message
						return res
					}
					// Over-subscribed Kraft [1, 1, 1] -> exit 1
					over, err := act.Invoke([]string{"canonical-codes"}, []byte("1 1 1\n"))
					if err != nil {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("oversub invoke: %v", err)}
					}
					if res := (oracle.ExitAndNonEmptyStderr{WantExit: 1}).Verify(over); !res.Passed {
						res.Message = "over-subscribed Kraft: " + res.Message
						return res
					}
					// Length > 15 -> exit 1
					tooLong, err := act.Invoke([]string{"canonical-codes"}, []byte("16 1\n"))
					if err != nil {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("len16 invoke: %v", err)}
					}
					if res := (oracle.ExitAndNonEmptyStderr{WantExit: 1}).Verify(tooLong); !res.Passed {
						res.Message = "length > 15: " + res.Message
						return res
					}
					return oracle.Result{Passed: true, Message: "canonical codes & Kraft checks verified"}
				},
			},
		},
		{
			Name:        "huffman_edge_cases",
			Category:    CategoryConformance,
			Description: "HUF1 empty (12B), 1-byte, 64KB single-symbol (1-bit code), Fibonacci (<=15-bit clamp), English (<0.65x), and independent HUF1 interop decode",
			Argv:        []string{"huff-enc"},
			Stdin:       []byte{},
			Timeout:     15 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "HuffmanEdgeCases",
				Fn: func(act oracle.Actual) oracle.Result {
					// 1. Empty file -> exact 12 bytes "HUF1" + 8 zero bytes
					wantEmpty := []byte{'H', 'U', 'F', '1', 0, 0, 0, 0, 0, 0, 0, 0}
					if res := (oracle.ExactBytes{Expected: wantEmpty}).Verify(act); !res.Passed {
						res.Message = "empty huff-enc: " + res.Message
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					decEmpty, err := act.Invoke([]string{"huff-dec"}, act.Stdout)
					if err != nil {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("empty huff-dec: %v", err)}
					}
					if res := (oracle.ExactBytes{Expected: []byte{}}).Verify(decEmpty); !res.Passed {
						res.Message = "empty huff-dec: " + res.Message
						return res
					}

					// 2. Single byte "Z"
					enc1, err := act.Invoke([]string{"huff-enc"}, []byte("Z"))
					if err != nil || enc1.ExitCode != 0 {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("1-byte huff-enc failed: exit=%d err=%v", enc1.ExitCode, err)}
					}
					l1, err := validateHUF1Header(enc1.Stdout, 1)
					if err != nil {
						return oracle.Result{Passed: false, Message: "1-byte header: " + err.Error()}
					}
					if l1['Z'] != 1 {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("1-byte single symbol 'Z' length = %d, want 1", l1['Z'])}
					}
					dec1, err := act.Invoke([]string{"huff-dec"}, enc1.Stdout)
					if err != nil {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("1-byte huff-dec: %v", err)}
					}
					if res := (oracle.ExactBytes{Expected: []byte("Z")}).Verify(dec1); !res.Passed {
						return res
					}

					// 3. 64 KB all-'A' single-symbol (must assign 1-bit code, exact size 268 + 8192 = 8460B)
					encA, err := act.Invoke([]string{"huff-enc"}, allABytes)
					if err != nil || encA.ExitCode != 0 {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("64KB single-symbol huff-enc failed: exit=%d err=%v", encA.ExitCode, err)}
					}
					lA, err := validateHUF1Header(encA.Stdout, uint64(len(allABytes)))
					if err != nil {
						return oracle.Result{Passed: false, Message: "64KB single-symbol header: " + err.Error()}
					}
					if lA['A'] != 1 {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("single-symbol 'A' length = %d, want 1", lA['A'])}
					}
					if len(encA.Stdout) != 268+len(allABytes)/8 {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("64KB single-symbol compressed len = %d, want %d", len(encA.Stdout), 268+len(allABytes)/8)}
					}
					decA, err := act.Invoke([]string{"huff-dec"}, encA.Stdout)
					if err != nil {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("64KB single-symbol huff-dec: %v", err)}
					}
					if res := (oracle.ExactBytes{Expected: allABytes}).Verify(decA); !res.Passed {
						return res
					}

					// 4. Fibonacci-frequency input (unconstrained depth 19 -> must clamp <= 15!)
					encFib, err := act.Invoke([]string{"huff-enc"}, fibBytes)
					if err != nil || encFib.ExitCode != 0 {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("fibonacci huff-enc failed: exit=%d err=%v", encFib.ExitCode, err)}
					}
					if _, err := validateHUF1Header(encFib.Stdout, uint64(len(fibBytes))); err != nil {
						return oracle.Result{Passed: false, Message: "fibonacci header: " + err.Error()}
					}
					decFib, err := act.Invoke([]string{"huff-dec"}, encFib.Stdout)
					if err != nil {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("fibonacci huff-dec: %v", err)}
					}
					if res := (oracle.ExactBytes{Expected: fibBytes}).Verify(decFib); !res.Passed {
						res.Message = "fibonacci round-trip: " + res.Message
						return res
					}

					// 5. English text compression ratio (< 0.65 * orig) + round-trip
					encEng, err := act.Invoke([]string{"huff-enc"}, englishSample)
					if err != nil || encEng.ExitCode != 0 {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("english huff-enc failed: exit=%d err=%v", encEng.ExitCode, err)}
					}
					if _, err := validateHUF1Header(encEng.Stdout, uint64(len(englishSample))); err != nil {
						return oracle.Result{Passed: false, Message: "english header: " + err.Error()}
					}
					maxLen := int(float64(len(englishSample)) * 0.65)
					if len(encEng.Stdout) >= maxLen {
						return oracle.Result{
							Passed:  false,
							Message: fmt.Sprintf("english HUF1 compressed size %d >= 0.65 * %d (%d)", len(encEng.Stdout), len(englishSample), maxLen),
						}
					}
					decEng, err := act.Invoke([]string{"huff-dec"}, encEng.Stdout)
					if err != nil {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("english huff-dec: %v", err)}
					}
					if res := (oracle.ExactBytes{Expected: englishSample}).Verify(decEng); !res.Passed {
						res.Message = "english round-trip: " + res.Message
						return res
					}

					// 6. Interop decode of runner-built canonical HUF1 container
					decRef, err := act.Invoke([]string{"huff-dec"}, refHufBlob)
					if err != nil {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("ref HUF1 huff-dec: %v", err)}
					}
					if res := (oracle.ExactBytes{Expected: refHufInput}).Verify(decRef); !res.Passed {
						res.Message = "ref HUF1 interop decode: " + res.Message
						return res
					}

					return oracle.Result{Passed: true, Message: "all 6 HUF1 edge & interop cases verified"}
				},
			},
		},

		// ---- Gate 1: Adversarial ----
		{
			Name:        "corrupt_huf1_and_cli",
			Category:    CategoryAdversarial,
			Description: "Rejects corrupt HUF1 containers (exit 1) and invalid CLI subcommands/flags (exit 2)",
			Argv:        []string{"huff-dec"},
			Stdin:       []byte("HUF2\x00\x00\x00\x00\x00\x00\x00\x00"),
			Timeout:     10 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "CorruptHUF1AndCLI",
				Fn: func(act oracle.Actual) oracle.Result {
					reject1 := oracle.ExitAndNonEmptyStderr{WantExit: 1}
					reject2 := oracle.ExitAndNonEmptyStderr{WantExit: 2}
					if res := reject1.Verify(act); !res.Passed {
						res.Message = "bad magic: " + res.Message
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}

					// Build corrupt HUF1 payloads
					overSub := make([]byte, 270)
					copy(overSub[:4], "HUF1")
					binary.LittleEndian.PutUint64(overSub[4:12], 4)
					overSub[12] = 1
					overSub[13] = 1
					overSub[14] = 1 // Kraft = 1.5 > 1

					len16 := make([]byte, 270)
					copy(len16[:4], "HUF1")
					binary.LittleEndian.PutUint64(len16[4:12], 1)
					len16[12+65] = 16 // > 15

					truncStream := append([]byte(nil), refHufBlob[:len(refHufBlob)-2]...)
					excessTrail := append(append([]byte(nil), refHufBlob...), 0xFF)

					badHuf := []struct {
						label string
						data  []byte
					}{
						{"too_short_5b", []byte("HUF1\x00")},
						{"short_header", append([]byte("HUF1\x05\x00\x00\x00\x00\x00\x00\x00"), make([]byte, 40)...)},
						{"over_subscribed", overSub},
						{"length_16", len16},
						{"truncated_bitstream", truncStream},
						{"excess_trailing_nonzero", excessTrail},
					}
					for _, tc := range badHuf {
						r, err := act.Invoke([]string{"huff-dec"}, tc.data)
						if err != nil {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("%s invoke: %v", tc.label, err)}
						}
						if res := reject1.Verify(r); !res.Passed {
							res.Message = fmt.Sprintf("%s: %s", tc.label, res.Message)
							return res
						}
					}

					badCLI := []struct {
						label string
						argv  []string
					}{
						{"unknown_subcmd", []string{"bogus"}},
						{"bad_varint_mode", []string{"varint-enc", "--mode", "u128"}},
						{"bad_bitpack_order", []string{"bitpack", "--order", "middle", "--mode", "pack"}},
						{"bad_bitpack_mode", []string{"bitpack", "--order", "lsb", "--mode", "flip"}},
					}
					for _, tc := range badCLI {
						r, err := act.Invoke(tc.argv, nil)
						if err != nil {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("%s invoke: %v", tc.label, err)}
						}
						if res := reject2.Verify(r); !res.Passed {
							res.Message = fmt.Sprintf("%s: %s", tc.label, res.Message)
							return res
						}
					}
					return oracle.Result{Passed: true, Message: "all corrupt HUF1 & CLI error checks passed"}
				},
			},
		},
	}

	// ---- Gate 2: Stress (Varint N=20k vs 10N=200k + Huffman N=100KB vs 10N=1MB) ----
	smallVarIn, smallVarEnc, smallVarDec := buildVarintBatch(20_000)
	smallVarDecSHA := sha256.Sum256([]byte(smallVarDec))
	largeVarIn, largeVarEnc, largeVarDec := buildVarintBatch(200_000)
	largeVarEncSHA := sha256.Sum256(largeVarEnc)
	largeVarDecSHA := sha256.Sum256([]byte(largeVarDec))

	smallHufIn := buildSkewedTextPayload(100 * 1024)
	largeHufIn := buildSkewedTextPayload(1024 * 1024)
	smallHufSHA := sha256.Sum256(smallHufIn)
	largeHufSHA := sha256.Sum256(largeHufIn)

	cases = append(cases,
		TestCase{
			Name:        "stress_varint_scaling",
			Category:    CategoryStress,
			Description: "varint-enc/dec zigzag64 scaling on N=20,000 vs 10N=200,000 64-bit ints (RSS <= M_base + 32 MiB, ratio <= 25)",
			Argv:        []string{"varint-enc", "--mode", "zigzag64"},
			Stdin:       largeVarIn,
			Timeout:     30 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "Varint200kRoundTrip",
				Fn: func(act oracle.Actual) oracle.Result {
					if act.ExitCode != 0 {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("exit=%d stderr=%q", act.ExitCode, string(act.Stderr))}
					}
					if sha256.Sum256(act.Stdout) != largeVarEncSHA {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("200k encoded varint SHA mismatch (got %d bytes, want %d)", len(act.Stdout), len(largeVarEnc))}
					}
					if act.Invoke != nil {
						dec, err := act.Invoke([]string{"varint-dec", "--mode", "zigzag64"}, act.Stdout)
						if err != nil || dec.ExitCode != 0 {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("200k varint-dec failed: exit=%d err=%v", dec.ExitCode, err)}
						}
						if sha256.Sum256(dec.Stdout) != largeVarDecSHA {
							return oracle.Result{Passed: false, Message: "200k varint-dec round-trip SHA mismatch"}
						}
					}
					return oracle.Result{Passed: true, Message: "200k zigzag64 encode+decode exact"}
				},
			},
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 32 << 20,
				Scaling: &ScalingSpec{
					SmallArgv:    []string{"varint-enc", "--mode", "zigzag64"},
					SmallStdin:   smallVarIn,
					SmallTimeout: 30 * time.Second,
					SmallOracle: oracle.CustomFunc{
						Label: "Varint20kRoundTrip",
						Fn: func(act oracle.Actual) oracle.Result {
							if res := (oracle.ExactBytes{Expected: smallVarEnc}).Verify(act); !res.Passed {
								return res
							}
							if act.Invoke != nil {
								dec, err := act.Invoke([]string{"varint-dec", "--mode", "zigzag64"}, act.Stdout)
								if err != nil || dec.ExitCode != 0 {
									return oracle.Result{Passed: false, Message: fmt.Sprintf("20k varint-dec failed: exit=%d err=%v", dec.ExitCode, err)}
								}
								if sha256.Sum256(dec.Stdout) != smallVarDecSHA {
									return oracle.Result{Passed: false, Message: "20k varint-dec round-trip SHA mismatch"}
								}
							}
							return oracle.Result{Passed: true, Message: "20k zigzag64 encode+decode exact"}
						},
					},
					MaxRatio: 25.0,
				},
			},
		},
		TestCase{
			Name:        "stress_huffman_scaling",
			Category:    CategoryStress,
			Description: "huff-enc/dec scaling on N=100KB vs 10N=1MB skewed text (RSS <= M_base + 32 MiB, ratio <= 25)",
			Argv:        []string{"huff-enc"},
			Stdin:       largeHufIn,
			Timeout:     30 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "Huffman1MBRoundTrip",
				Fn: func(act oracle.Actual) oracle.Result {
					if act.ExitCode != 0 {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("exit=%d stderr=%q", act.ExitCode, string(act.Stderr))}
					}
					if _, err := validateHUF1Header(act.Stdout, uint64(len(largeHufIn))); err != nil {
						return oracle.Result{Passed: false, Message: "1MB HUF1 header: " + err.Error()}
					}
					if act.Invoke != nil {
						dec, err := act.Invoke([]string{"huff-dec"}, act.Stdout)
						if err != nil || dec.ExitCode != 0 {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("1MB huff-dec failed: exit=%d err=%v", dec.ExitCode, err)}
						}
						if sha256.Sum256(dec.Stdout) != largeHufSHA {
							return oracle.Result{Passed: false, Message: "1MB huff-dec round-trip SHA mismatch"}
						}
					}
					return oracle.Result{Passed: true, Message: fmt.Sprintf("1MB HUF1 encode (%dB) + decode exact", len(act.Stdout))}
				},
			},
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 32 << 20,
				Scaling: &ScalingSpec{
					SmallArgv:    []string{"huff-enc"},
					SmallStdin:   smallHufIn,
					SmallTimeout: 30 * time.Second,
					SmallOracle: oracle.CustomFunc{
						Label: "Huffman100KBRoundTrip",
						Fn: func(act oracle.Actual) oracle.Result {
							if act.ExitCode != 0 {
								return oracle.Result{Passed: false, Message: fmt.Sprintf("exit=%d", act.ExitCode)}
							}
							if _, err := validateHUF1Header(act.Stdout, uint64(len(smallHufIn))); err != nil {
								return oracle.Result{Passed: false, Message: err.Error()}
							}
							if act.Invoke != nil {
								dec, err := act.Invoke([]string{"huff-dec"}, act.Stdout)
								if err != nil || dec.ExitCode != 0 || sha256.Sum256(dec.Stdout) != smallHufSHA {
									return oracle.Result{Passed: false, Message: "100KB huff-dec mismatch"}
								}
							}
							return oracle.Result{Passed: true, Message: "100KB HUF1 ok"}
						},
					},
					MaxRatio: 25.0,
				},
			},
		},
	)

	return cases
}
