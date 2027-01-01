package suites

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"io"
	"strings"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/runner/internal/oracle"
)

func suite27GzipDeflate() ChallengeSuite {
	return ChallengeSuite{
		ID:              27,
		Slug:            "gzip-deflate",
		Title:           "RFC 1951/1952/1950 DEFLATE, Gzip & Zlib Engine",
		Stage:           3,
		HostTier:        "L1",
		HarnessMode:     "fs-sandbox",
		DesignPressures: []string{"DP-05", "DP-06", "DP-12"},
		Reuses:          []int{1, 12, 21, 22, 26},
		Cases:           buildCases27GzipDeflate,
	}
}

// LSB bit writer for crafting exact RFC 1951 DEFLATE test blocks.
type refDeflateBitWriter struct {
	buf    bytes.Buffer
	cur    byte
	bitPos uint
}

func (w *refDeflateBitWriter) writeBitsLSB(val uint32, n uint) {
	for i := uint(0); i < n; i++ {
		if ((val >> i) & 1) != 0 {
			w.cur |= 1 << w.bitPos
		}
		w.bitPos++
		if w.bitPos == 8 {
			w.buf.WriteByte(w.cur)
			w.cur = 0
			w.bitPos = 0
		}
	}
}

// writeBitsMSB writes an n-bit canonical Huffman code MSB-first into the LSB-first stream.
func (w *refDeflateBitWriter) writeBitsMSB(val uint32, n uint) {
	for i := int(n) - 1; i >= 0; i-- {
		if ((val >> uint(i)) & 1) != 0 {
			w.cur |= 1 << w.bitPos
		}
		w.bitPos++
		if w.bitPos == 8 {
			w.buf.WriteByte(w.cur)
			w.cur = 0
			w.bitPos = 0
		}
	}
}

func (w *refDeflateBitWriter) writeFixedLitLen(sym int) {
	// RFC 1951 §3.2.6 fixed Huffman codes:
	//   0..143: 8 bits, 00110000..10111111 (48 + sym)
	// 144..255: 9 bits, 110010000..111111111 (400 + sym - 144)
	// 256..279: 7 bits, 0000000..0010111 (sym - 256)
	// 280..287: 8 bits, 11000000..11000111 (192 + sym - 280)
	switch {
	case sym <= 143:
		w.writeBitsMSB(uint32(48+sym), 8)
	case sym <= 255:
		w.writeBitsMSB(uint32(400+sym-144), 9)
	case sym <= 279:
		w.writeBitsMSB(uint32(sym-256), 7)
	default:
		w.writeBitsMSB(uint32(192+sym-280), 8)
	}
}

func (w *refDeflateBitWriter) flush() []byte {
	if w.bitPos > 0 {
		w.buf.WriteByte(w.cur)
		w.cur = 0
		w.bitPos = 0
	}
	return w.buf.Bytes()
}

// craftFixedOverlapRLEBlock builds a genuine RFC 1951 BTYPE=01 (Fixed Huffman) stream
// exercising overlapping self-referential back-references:
//   - literal 'A' + match(len=258, dist=1) -> 259 'A's
//   - literals "XYZ" + match(len=15, dist=3) -> "XYZXYZXYZXYZXYZXYZ" (18 bytes)
//
// Total plaintext = 277 bytes.
func craftFixedOverlapRLEBlock() (stream []byte, plain []byte) {
	var bw refDeflateBitWriter
	bw.writeBitsLSB(1, 1) // BFINAL = 1
	bw.writeBitsLSB(1, 2) // BTYPE = 01 (Fixed Huffman)

	// Literal 'A'
	bw.writeFixedLitLen('A')
	// Length 258 -> sym 285, 0 extra bits; distance 1 -> dist sym 0 (5 bits MSB 00000), 0 extra bits
	bw.writeFixedLitLen(285)
	bw.writeBitsMSB(0, 5)

	// Literals 'X', 'Y', 'Z'
	bw.writeFixedLitLen('X')
	bw.writeFixedLitLen('Y')
	bw.writeFixedLitLen('Z')
	// Length 15 -> sym 267 (base 15, 1 extra bit = 0); distance 3 -> dist sym 2 (base 3, 0 extra bits)
	bw.writeFixedLitLen(267)
	bw.writeBitsLSB(0, 1)
	bw.writeBitsMSB(2, 5)

	// EOB (sym 256)
	bw.writeFixedLitLen(256)

	var p bytes.Buffer
	p.Write(bytes.Repeat([]byte{'A'}, 259))
	p.Write(bytes.Repeat([]byte("XYZ"), 6))
	return bw.flush(), p.Bytes()
}

// craftStoredTwoBlocks builds a genuine RFC 1951 two-block BTYPE=00 Stored stream.
func craftStoredTwoBlocks(part1, part2 []byte) []byte {
	var out bytes.Buffer
	writeBlock := func(final byte, p []byte) {
		out.WriteByte(final) // BFINAL in bit 0, BTYPE=00 in bits 1..2, pad bits=0
		var hdr [4]byte
		binary.LittleEndian.PutUint16(hdr[0:2], uint16(len(p)))
		binary.LittleEndian.PutUint16(hdr[2:4], ^uint16(len(p)))
		out.Write(hdr[:])
		out.Write(p)
	}
	writeBlock(0, part1)
	writeBlock(1, part2)
	return out.Bytes()
}

// craftBadDistFixedBlock builds a BTYPE=01 stream with literal 'A' then match(len=3, dist=2),
// which violates distance <= total_emitted.
func craftBadDistFixedBlock() []byte {
	var bw refDeflateBitWriter
	bw.writeBitsLSB(1, 1) // BFINAL = 1
	bw.writeBitsLSB(1, 2) // BTYPE = 01
	bw.writeFixedLitLen('A')
	bw.writeFixedLitLen(257) // length 3, 0 extra bits
	bw.writeBitsMSB(1, 5)    // dist sym 1 => distance 2 (> 1 emitted!)
	bw.writeFixedLitLen(256)
	return bw.flush()
}

// craftGzipWithAllOptionalHeaders builds an RFC 1952 Gzip stream setting
// FHCRC | FEXTRA | FNAME | FCOMMENT so the decoder must parse & verify all 4 optional header fields.
func craftGzipWithAllOptionalHeaders(plain []byte) []byte {
	var rawBuf bytes.Buffer
	fw, _ := flate.NewWriter(&rawBuf, flate.DefaultCompression)
	_, _ = fw.Write(plain)
	_ = fw.Close()

	var hdr bytes.Buffer
	// ID1=0x1f, ID2=0x8b, CM=8, FLG=FHCRC(0x02)|FEXTRA(0x04)|FNAME(0x08)|FCOMMENT(0x10) = 0x1E
	hdr.Write([]byte{0x1f, 0x8b, 0x08, 0x1e, 0x78, 0x56, 0x34, 0x12, 0x00, 0x03})
	// FEXTRA: XLEN=6 + 6 bytes
	hdr.Write([]byte{0x06, 0x00, 'W', 'Y', 'P', 'N', 0x01, 0x02})
	// FNAME (zero-terminated)
	hdr.WriteString("stage3-interop.txt\x00")
	// FCOMMENT (zero-terminated)
	hdr.WriteString("RFC 1952 header flags test\x00")
	// FHCRC: low 16 bits LE of IEEE CRC-32 of header bytes so far
	hcrc := uint16(crc32.ChecksumIEEE(hdr.Bytes()) & 0xFFFF)
	var hcrcBuf [2]byte
	binary.LittleEndian.PutUint16(hcrcBuf[:], hcrc)
	hdr.Write(hcrcBuf[:])

	var out bytes.Buffer
	out.Write(hdr.Bytes())
	out.Write(rawBuf.Bytes())

	var trailer [8]byte
	binary.LittleEndian.PutUint32(trailer[0:4], crc32.ChecksumIEEE(plain))
	binary.LittleEndian.PutUint32(trailer[4:8], uint32(len(plain)))
	out.Write(trailer[:])
	return out.Bytes()
}

func refGzipCompress(data []byte, level int) []byte {
	var buf bytes.Buffer
	gw, _ := gzip.NewWriterLevel(&buf, level)
	_, _ = gw.Write(data)
	_ = gw.Close()
	return buf.Bytes()
}

func refZlibCompress(data []byte, level int) []byte {
	var buf bytes.Buffer
	zw, _ := zlib.NewWriterLevel(&buf, level)
	_, _ = zw.Write(data)
	_ = zw.Close()
	return buf.Bytes()
}

func refFlateCompress(data []byte, level int) []byte {
	var buf bytes.Buffer
	fw, _ := flate.NewWriter(&buf, level)
	_, _ = fw.Write(data)
	_ = fw.Close()
	return buf.Bytes()
}

func refDecompressByFormat(format string, compressed []byte) ([]byte, error) {
	switch format {
	case "raw":
		r := flate.NewReader(bytes.NewReader(compressed))
		defer r.Close()
		return io.ReadAll(r)
	case "gzip":
		r, err := gzip.NewReader(bytes.NewReader(compressed))
		if err != nil {
			return nil, err
		}
		defer r.Close()
		return io.ReadAll(r)
	case "zlib":
		r, err := zlib.NewReader(bytes.NewReader(compressed))
		if err != nil {
			return nil, err
		}
		defer r.Close()
		return io.ReadAll(r)
	default:
		return nil, fmt.Errorf("unknown format %q", format)
	}
}

func buildDeflateStructuredCorpus(size int) []byte {
	const block = "func deflateVerify(window []byte, dist, length int) error {\n" +
		"    // RFC 1951 §3.2.5 overlapping back-reference copy across 32 KiB circular window\n" +
		"    for i := 0; i < length; i++ {\n" +
		"        b := window[(pos - dist) & 0x7FFF]\n" +
		"        window[pos] = b\n" +
		"        pos = (pos + 1) & 0x7FFF\n" +
		"    }\n" +
		"    return nil\n" +
		"}\n"
	out := make([]byte, 0, size)
	lineNo := 0
	for len(out) < size {
		chunk := fmt.Sprintf("// block=%05d hash=%04x\n%s", lineNo, (lineNo*2654435761)&0xFFFF, block)
		rem := size - len(out)
		if len(chunk) > rem {
			out = append(out, chunk[:rem]...)
		} else {
			out = append(out, chunk...)
		}
		lineNo++
	}
	return out
}

func buildCases27GzipDeflate() []TestCase {
	fixedRLEStream, fixedRLEPlain := craftFixedOverlapRLEBlock()
	storedPart1 := []byte("stored-block-one: \x00\x01\x02\xff")
	storedPart2 := []byte("stored-block-two: end-of-stream!")
	storedStream := craftStoredTwoBlocks(storedPart1, storedPart2)
	storedPlain := append(append([]byte(nil), storedPart1...), storedPart2...)

	dynPlain := buildDeflateStructuredCorpus(16384)
	dynStream := refFlateCompress(dynPlain, flate.BestCompression)

	gzHeaderPlain := []byte("Gzip header flags FEXTRA + FNAME + FCOMMENT + FHCRC payload!\n" + strings.Repeat("deflate-test ", 50))
	gzHeaderStream := craftGzipWithAllOptionalHeaders(gzHeaderPlain)

	zlibPlain := make([]byte, 2048)
	for i := range zlibPlain {
		zlibPlain[i] = byte((i*7 + i/16) & 0xFF)
	}
	zlibStream := refZlibCompress(zlibPlain, flate.DefaultCompression)

	// Multi-member .gz (member 1 + empty member 2 + member 3)
	mm1 := []byte("member-one-alpha\n")
	mm2 := []byte{}
	mm3 := append([]byte("member-three-gamma\n"), bytes.Repeat([]byte("multi-member-check!"), 64)...)
	multiMemberStream := append(append(refGzipCompress(mm1, gzip.DefaultCompression), refGzipCompress(mm2, gzip.DefaultCompression)...), refGzipCompress(mm3, gzip.BestCompression)...)
	multiMemberPlain := append(append([]byte(nil), mm1...), mm3...)

	// 64 KB corpus for compression ratio check (>= 2.2x)
	ratioCorpus := buildDeflateStructuredCorpus(65536)

	// Valid reference streams to corrupt for adversarial tests
	validGz := refGzipCompress([]byte("integrity test payload for gzip-deflate adversarial checks"), gzip.DefaultCompression)
	validZl := refZlibCompress([]byte("integrity test payload for zlib adversarial checks"), zlib.DefaultCompression)

	// 20 MB zero-byte decompression bomb (~19.5 KB compressed)
	bombGz := refGzipCompress(make([]byte, 20*1024*1024), gzip.BestCompression)

	cases := []TestCase{
		// ---- Gate 1: Smoke ----
		{
			Name:        "roundtrip_raw_gzip_zlib",
			Category:    CategorySmoke,
			Description: "Compress & decompress empty, small, and repetitive inputs across raw/gzip/zlib and levels 0/1/6 with Go stdlib interop",
			Argv:        []string{"compress", "--format", "gzip", "--level", "6"},
			Stdin:       []byte("hello"),
			Timeout:     15 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "RoundTripRawGzipZlib",
				Fn: func(act oracle.Actual) oracle.Result {
					if act.ExitCode != 0 {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("initial gzip compress exit=%d stderr=%q", act.ExitCode, string(act.Stderr))}
					}
					decRef, err := refDecompressByFormat("gzip", act.Stdout)
					if err != nil || !bytes.Equal(decRef, []byte("hello")) {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("Go gzip.NewReader failed on target output: %v (got %q)", err, string(decRef))}
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					payloads := []struct {
						name string
						data []byte
					}{
						{"empty", []byte{}},
						{"hello", []byte("hello")},
						{"repetitive", bytes.Repeat([]byte("abcd1234efgh5678"), 256)},
					}
					formats := []string{"raw", "gzip", "zlib"}
					levels := []string{"0", "1", "6"}
					for _, p := range payloads {
						for _, f := range formats {
							for _, lv := range levels {
								enc, err := act.Invoke([]string{"compress", "--format", f, "--level", lv}, p.data)
								if err != nil || enc.ExitCode != 0 {
									return oracle.Result{Passed: false, Message: fmt.Sprintf("compress %s/%s/L%s failed: exit=%d err=%v stderr=%q", p.name, f, lv, enc.ExitCode, err, string(enc.Stderr))}
								}
								// Verify standard Go stdlib decodes target output
								refOut, err := refDecompressByFormat(f, enc.Stdout)
								if err != nil || !bytes.Equal(refOut, p.data) {
									return oracle.Result{Passed: false, Message: fmt.Sprintf("ref %s decode failed on %s/L%s: err=%v (got %dB want %dB)", f, p.name, lv, err, len(refOut), len(p.data))}
								}
								// Verify target decodes its own output
								dec, err := act.Invoke([]string{"decompress", "--format", f}, enc.Stdout)
								if err != nil || dec.ExitCode != 0 {
									return oracle.Result{Passed: false, Message: fmt.Sprintf("decompress %s/%s/L%s failed: exit=%d err=%v", p.name, f, lv, dec.ExitCode, err)}
								}
								if !bytes.Equal(dec.Stdout, p.data) {
									return oracle.Result{Passed: false, Message: fmt.Sprintf("round-trip mismatch %s/%s/L%s: got %dB want %dB", p.name, f, lv, len(dec.Stdout), len(p.data))}
								}
							}
						}
					}
					return oracle.Result{Passed: true, Message: "27 format/level/payload round-trip + stdlib interop checks passed"}
				},
			},
		},

		// ---- Gate 1: Conformance ----
		{
			Name:        "interop_decode_ref_blocks",
			Category:    CategoryConformance,
			Description: "Decompress reference Stored (00), Fixed+Overlapping-RLE (01), Dynamic (10), Zlib, and Gzip FEXTRA/FNAME/FCOMMENT/FHCRC streams",
			Argv:        []string{"decompress", "--format", "raw"},
			Stdin:       fixedRLEStream,
			Timeout:     15 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "InteropDecodeRefBlocks",
				Fn: func(act oracle.Actual) oracle.Result {
					if res := (oracle.ExactBytes{Expected: fixedRLEPlain}).Verify(act); !res.Passed {
						res.Message = "Fixed BTYPE=01 overlapping RLE (dist=1 len=258 & dist=3 len=15): " + res.Message
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					checks := []struct {
						label  string
						format string
						in     []byte
						want   []byte
					}{
						{"stored_btype00_two_blocks", "raw", storedStream, storedPlain},
						{"dynamic_btype10_16kb", "raw", dynStream, dynPlain},
						{"gzip_all_optional_headers", "gzip", gzHeaderStream, gzHeaderPlain},
						{"zlib_binary_payload", "zlib", zlibStream, zlibPlain},
					}
					for _, c := range checks {
						r, err := act.Invoke([]string{"decompress", "--format", c.format}, c.in)
						if err != nil {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("%s invoke: %v", c.label, err)}
						}
						if res := (oracle.ExactBytes{Expected: c.want}).Verify(r); !res.Passed {
							res.Message = fmt.Sprintf("%s: %s", c.label, res.Message)
							return res
						}
					}
					return oracle.Result{Passed: true, Message: "Stored/Fixed+RLE/Dynamic/Gzip-headers/Zlib interop verified"}
				},
			},
		},
		{
			Name:        "gzip_multi_member_stream",
			Category:    CategoryConformance,
			Description: "Decompress 3 concatenated RFC 1952 Gzip members (including an empty middle member)",
			Argv:        []string{"decompress", "--format", "gzip"},
			Stdin:       multiMemberStream,
			Timeout:     10 * time.Second,
			Oracle:      oracle.ExactBytes{Expected: multiMemberPlain},
		},
		{
			Name:        "interop_encode_ratio_check",
			Category:    CategoryConformance,
			Description: "Compress 64 KB structured corpus at --level 6 (gzip & zlib): Go stdlib decodes identically AND ratio >= 2.2x",
			Argv:        []string{"compress", "--format", "gzip", "--level", "6"},
			Stdin:       ratioCorpus,
			Timeout:     15 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "InteropEncodeRatio",
				Fn: func(act oracle.Actual) oracle.Result {
					checkCompressed := func(format string, out []byte, exitCode int, stderr []byte) error {
						if exitCode != 0 {
							return fmt.Errorf("%s compress exit=%d stderr=%q", format, exitCode, string(stderr))
						}
						dec, err := refDecompressByFormat(format, out)
						if err != nil {
							return fmt.Errorf("Go %s decode failed: %v", format, err)
						}
						if !bytes.Equal(dec, ratioCorpus) {
							return fmt.Errorf("Go %s decoded bytes mismatch (got %dB want %dB)", format, len(dec), len(ratioCorpus))
						}
						ratio := float64(len(ratioCorpus)) / float64(len(out))
						if ratio < 2.2 {
							return fmt.Errorf("%s compression ratio %.2fx < 2.20x (%dB -> %dB)", format, ratio, len(ratioCorpus), len(out))
						}
						return nil
					}
					if err := checkCompressed("gzip", act.Stdout, act.ExitCode, act.Stderr); err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					zl, err := act.Invoke([]string{"compress", "--format", "zlib", "--level", "6"}, ratioCorpus)
					if err != nil {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("zlib invoke: %v", err)}
					}
					if err := checkCompressed("zlib", zl.Stdout, zl.ExitCode, zl.Stderr); err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					return oracle.Result{
						Passed: true,
						Message: fmt.Sprintf("gzip=%.2fx zlib=%.2fx (>= 2.2x) + stdlib interop exact",
							float64(len(ratioCorpus))/float64(len(act.Stdout)),
							float64(len(ratioCorpus))/float64(len(zl.Stdout))),
					}
				},
			},
		},

		// ---- Gate 1: Adversarial ----
		{
			Name:        "corrupt_streams_reject",
			Category:    CategoryAdversarial,
			Description: "Rejects corrupt Gzip/Zlib/DEFLATE headers, checksums, BTYPE=11, LEN!=^NLEN, OOB distance, truncation (exit 1) and bad CLI (exit 2)",
			Argv:        []string{"decompress", "--format", "raw"},
			Stdin:       []byte{0x07}, // BFINAL=1, BTYPE=11 (reserved!)
			Timeout:     10 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "CorruptStreamsReject",
				Fn: func(act oracle.Actual) oracle.Result {
					reject1 := oracle.ExitAndNonEmptyStderr{WantExit: 1}
					reject2 := oracle.ExitAndNonEmptyStderr{WantExit: 2}
					if res := reject1.Verify(act); !res.Passed {
						res.Message = "BTYPE=11: " + res.Message
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}

					flipByte := func(src []byte, idx int) []byte {
						cp := append([]byte(nil), src...)
						cp[idx] ^= 0x01
						return cp
					}

					badGzCRC := flipByte(validGz, len(validGz)-8)
					badGzISIZE := flipByte(validGz, len(validGz)-1)
					badGzFLG := flipByte(validGz, 3)
					badGzFLG[3] |= 0x20 // reserved FLG bit
					badGzTrail := append(append([]byte(nil), validGz...), 0xDE, 0xAD)
					badGzFHCRC := append([]byte(nil), gzHeaderStream...)
					// Flip low byte of FHCRC right before the DEFLATE payload
					badGzFHCRC[10+2+6+len("stage3-interop.txt\x00")+len("RFC 1952 header flags test\x00")] ^= 0x01

					badZlFCheck := flipByte(validZl, 1)
					badZlFDict := append([]byte(nil), validZl...)
					// Set FDICT bit (0x20) and adjust FCHECK so mod 31 == 0
					badZlFDict[1] = (badZlFDict[1] | 0x20) & 0xE0
					rem := (int(badZlFDict[0])*256 + int(badZlFDict[1])) % 31
					if rem != 0 {
						badZlFDict[1] += byte(31 - rem)
					}
					badZlAdler := flipByte(validZl, len(validZl)-1)
					badZlTrail := append(append([]byte(nil), validZl...), 0x99)

					badStoredNLEN := []byte{0x01, 0x03, 0x00, 0x00, 0x00, 'a', 'b', 'c'} // NLEN != ^LEN

					corrupt := []struct {
						label  string
						format string
						data   []byte
					}{
						{"gzip_bad_crc32", "gzip", badGzCRC},
						{"gzip_bad_isize", "gzip", badGzISIZE},
						{"gzip_reserved_flg", "gzip", badGzFLG},
						{"gzip_bad_fhcrc", "gzip", badGzFHCRC},
						{"gzip_trailing_garbage", "gzip", badGzTrail},
						{"gzip_truncated", "gzip", validGz[:len(validGz)-5]},
						{"zlib_bad_fcheck", "zlib", badZlFCheck},
						{"zlib_fdict_preset", "zlib", badZlFDict},
						{"zlib_bad_adler32", "zlib", badZlAdler},
						{"zlib_trailing_garbage", "zlib", badZlTrail},
						{"zlib_truncated", "zlib", validZl[:len(validZl)-3]},
						{"raw_stored_bad_nlen", "raw", badStoredNLEN},
						{"raw_dist_gt_emitted", "raw", craftBadDistFixedBlock()},
						{"raw_truncated", "raw", dynStream[:len(dynStream)/2]},
					}
					for _, tc := range corrupt {
						r, err := act.Invoke([]string{"decompress", "--format", tc.format}, tc.data)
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
						{"unknown_subcmd", []string{"zip", "--format", "gzip"}},
						{"bad_format", []string{"compress", "--format", "bz2"}},
						{"bad_level", []string{"compress", "--format", "gzip", "--level", "9"}},
						{"neg_max_output", []string{"decompress", "--format", "gzip", "--max-output", "-5"}},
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
					return oracle.Result{Passed: true, Message: "all 19 corrupt stream & CLI error cases rejected"}
				},
			},
		},
		{
			Name:        "decompression_bomb_cap",
			Category:    CategoryAdversarial,
			Description: "~20 KB .gz bomb expanding to 20 MB of zeros aborts immediately under --max-output 65536 (exit 1, PeakRSS <= M_base + 16 MiB, < 5s)",
			Argv:        []string{"decompress", "--format", "gzip", "--max-output", "65536", "bomb.gz"},
			Fixtures: []FixtureFile{
				{RelPath: "bomb.gz", Content: bombGz},
			},
			Timeout:            5 * time.Second,
			MaxWorkingRSSBytes: 16 << 20,
			Oracle: oracle.CustomFunc{
				Label: "DecompressionBombCap",
				Fn: func(act oracle.Actual) oracle.Result {
					if res := (oracle.ExitAndNonEmptyStderr{WantExit: 1}).Verify(act); !res.Passed {
						return res
					}
					if len(act.Stdout) > 65536 {
						return oracle.Result{
							Passed:  false,
							Message: fmt.Sprintf("decompression bomb emitted %d bytes past --max-output 65536", len(act.Stdout)),
						}
					}
					return oracle.Result{Passed: true, Message: fmt.Sprintf("bomb aborted cleanly (emitted %d <= 65536B)", len(act.Stdout))}
				},
			},
		},
	}

	// ---- Gate 2: Stress (4 MB streaming decompress RSS + 400KB vs 4MB scaling) ----
	smallCorpus := buildDeflateStructuredCorpus(400 * 1024)
	largeCorpus := buildDeflateStructuredCorpus(4 * 1024 * 1024)
	smallCorpusSHA := sha256.Sum256(smallCorpus)
	largeCorpusSHA := sha256.Sum256(largeCorpus)
	smallGz := refGzipCompress(smallCorpus, gzip.DefaultCompression)
	largeGz := refGzipCompress(largeCorpus, gzip.DefaultCompression)

	hashStreamVerifier := func(wantLen int64, wantSHA [32]byte) func(r io.Reader) error {
		return func(r io.Reader) error {
			h := sha256.New()
			n, err := io.Copy(h, r)
			if err != nil {
				return err
			}
			if n != wantLen {
				return fmt.Errorf("decompressed length = %d, want %d", n, wantLen)
			}
			var got [32]byte
			copy(got[:], h.Sum(nil))
			if got != wantSHA {
				return fmt.Errorf("decompressed SHA-256 = %x, want %x", got, wantSHA)
			}
			return nil
		}
	}

	cases = append(cases,
		TestCase{
			Name:           "stress_stream_4mb_decompress",
			Category:       CategoryStress,
			Description:    "Stream-decompress 400 KB vs 4 MB Gzip (PeakRSS <= M_base + 24 MiB, ScalingRatio <= 25.0)",
			Argv:           []string{"decompress", "--format", "gzip"},
			StdinGen:       func(w io.Writer) error { _, err := w.Write(largeGz); return err },
			StdoutConsumer: hashStreamVerifier(int64(len(largeCorpus)), largeCorpusSHA),
			Timeout:        30 * time.Second,
			Oracle:         oracle.ExactBytes{Expected: []byte{}},
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 24 << 20,
				Scaling: &ScalingSpec{
					SmallArgv:           []string{"decompress", "--format", "gzip"},
					SmallStdinGen:       func(w io.Writer) error { _, err := w.Write(smallGz); return err },
					SmallStdoutConsumer: hashStreamVerifier(int64(len(smallCorpus)), smallCorpusSHA),
					SmallTimeout:        30 * time.Second,
					SmallOracle:         oracle.ExactBytes{Expected: []byte{}},
					MaxRatio:            25.0,
				},
			},
		},
		TestCase{
			Name:        "stress_compress_4mb_scaling",
			Category:    CategoryStress,
			Description: "Compress 400 KB vs 4 MB structured data at --level 6 (PeakRSS <= M_base + 24 MiB, ScalingRatio <= 25.0)",
			Argv:        []string{"compress", "--format", "gzip", "--level", "6"},
			StdinGen:    func(w io.Writer) error { _, err := w.Write(largeCorpus); return err },
			Timeout:     30 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "Compress4MBVerify",
				Fn: func(act oracle.Actual) oracle.Result {
					if act.ExitCode != 0 {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("exit=%d stderr=%q", act.ExitCode, string(act.Stderr))}
					}
					gr, err := gzip.NewReader(bytes.NewReader(act.Stdout))
					if err != nil {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("Go gzip.NewReader: %v", err)}
					}
					defer gr.Close()
					h := sha256.New()
					n, err := io.Copy(h, gr)
					if err != nil {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("gzip decode read: %v", err)}
					}
					var got [32]byte
					copy(got[:], h.Sum(nil))
					if n != int64(len(largeCorpus)) || got != largeCorpusSHA {
						return oracle.Result{Passed: false, Message: fmt.Sprintf("4MB gzip mismatch: len=%d sha=%x", n, got)}
					}
					return oracle.Result{Passed: true, Message: fmt.Sprintf("4MB gzip ok (%dB compressed)", len(act.Stdout))}
				},
			},
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 24 << 20,
				Scaling: &ScalingSpec{
					SmallArgv:    []string{"compress", "--format", "gzip", "--level", "6"},
					SmallStdin:   smallCorpus,
					SmallTimeout: 30 * time.Second,
					SmallOracle: oracle.CustomFunc{
						Label: "Compress400KBVerify",
						Fn: func(act oracle.Actual) oracle.Result {
							if act.ExitCode != 0 {
								return oracle.Result{Passed: false, Message: fmt.Sprintf("exit=%d", act.ExitCode)}
							}
							dec, err := refDecompressByFormat("gzip", act.Stdout)
							if err != nil || sha256.Sum256(dec) != smallCorpusSHA {
								return oracle.Result{Passed: false, Message: fmt.Sprintf("400KB gzip mismatch: %v", err)}
							}
							return oracle.Result{Passed: true, Message: "400KB gzip ok"}
						},
					},
					MaxRatio: 25.0,
				},
			},
		},
	)

	return cases
}
