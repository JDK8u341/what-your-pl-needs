package suites

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"strconv"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/runner/internal/oracle"
)

func suite02UTF8Check() ChallengeSuite {
	return ChallengeSuite{
		ID:              2,
		Slug:            "utf8check",
		Title:           "Strict RFC 3629 UTF-8 Validator & Sanitizer",
		Stage:           1,
		HostTier:        "L0",
		HarnessMode:     "cli-stdio",
		DesignPressures: []string{"DP-02", "DP-06"},
		Reuses:          []int{1},
		Cases:           buildCases02UTF8Check,
	}
}

func buildCases02UTF8Check() []TestCase {
	fffd := []byte{0xEF, 0xBF, 0xBD}
	repeatFFFD := func(n int) []byte {
		return bytes.Repeat(fffd, n)
	}
	utf8Oracle := func(wantStdout []byte, wantBytes, wantChars, wantLines, wantInvalid, wantExit int) oracle.Oracle {
		return oracle.AllOf{
			Oracles: []oracle.Oracle{
				oracle.ExactBytes{Expected: wantStdout, WantExit: wantExit},
				oracle.StderrKV{
					Expected: map[string]string{
						"bytes":   strconv.Itoa(wantBytes),
						"chars":   strconv.Itoa(wantChars),
						"lines":   strconv.Itoa(wantLines),
						"invalid": strconv.Itoa(wantInvalid),
					},
					WantExit:  wantExit,
					ExactKeys: true,
				},
			},
		}
	}

	// Smoke: ASCII + 2B Latin + 3B CJK + 4B Emoji + NUL + newline
	validMulti := []byte("A\u00e9\u6c49\u5b57\U0001F680\x00\n") // 1+2+3+3+4+1+1 = 15 bytes, 7 chars, 1 line

	// Conformance: exact min/max scalar boundaries of Table 3-7
	boundaries := []byte{
		0x00,                   // U+0000
		0x7F,                   // U+007F
		0xC2, 0x80,             // U+0080
		0xDF, 0xBF,             // U+07FF
		0xE0, 0xA0, 0x80,       // U+0800
		0xED, 0x9F, 0xBF,       // U+D7FF
		0xEE, 0x80, 0x80,       // U+E000
		0xEF, 0xBF, 0xBF,       // U+FFFF
		0xF0, 0x90, 0x80, 0x80, // U+10000
		0xF4, 0x8F, 0xBF, 0xBF, // U+10FFFF
	} // 26 bytes, 10 chars, 0 lines, 0 invalid

	// Conformance: Markus Kuhn §4 overlong vectors
	var overlongIn, overlongOut bytes.Buffer
	overlongSeqs := [][]byte{
		{0xC0, 0xAF},             // 2-byte overlong '/' -> 2 FFFD
		{0xE0, 0x80, 0xAF},       // 3-byte overlong '/' -> 3 FFFD
		{0xF0, 0x80, 0x80, 0xAF}, // 4-byte overlong '/' -> 4 FFFD
		{0xC1, 0xBF},             // max 2-byte overlong -> 2 FFFD
		{0xE0, 0x9F, 0xBF},       // max 3-byte overlong -> 3 FFFD
		{0xF0, 0x8F, 0xBF, 0xBF}, // max 4-byte overlong -> 4 FFFD
	}
	for _, seq := range overlongSeqs {
		overlongIn.Write(seq)
		overlongIn.WriteByte('\n')
		overlongOut.Write(repeatFFFD(len(seq)))
		overlongOut.WriteByte('\n')
	}
	// bytes=24, invalid=18, chars=24, lines=6

	// Conformance: Markus Kuhn §5 surrogates & out-of-range code points
	var surrIn, surrOut bytes.Buffer
	surrSeqs := [][]byte{
		{0xED, 0xA0, 0x80},                   // U+D800 -> 3 FFFD
		{0xED, 0xBF, 0xBF},                   // U+DFFF -> 3 FFFD
		{0xED, 0xA0, 0x80, 0xED, 0xB0, 0x80}, // paired surrogates -> 6 FFFD
		{0xF4, 0x90, 0x80, 0x80},             // U+110000 -> 4 FFFD
		{0xF5, 0x80, 0x80, 0x80},             // > U+10FFFF -> 4 FFFD
		{0xFE},                               // illegal byte -> 1 FFFD
		{0xFF},                               // illegal byte -> 1 FFFD
	}
	for _, seq := range surrSeqs {
		surrIn.Write(seq)
		surrIn.WriteByte('\n')
		surrOut.Write(repeatFFFD(len(seq)))
		surrOut.WriteByte('\n')
	}
	// bytes=29, invalid=22, chars=29, lines=7

	// Adversarial: truncated prefixes & maximal-subpart resynchronization
	var truncIn, truncOut bytes.Buffer
	// 1. F0 90 80 41 -> ONE FFFD + 'A'
	truncIn.Write([]byte{0xF0, 0x90, 0x80, 'A', '\n'})
	truncOut.Write(fffd)
	truncOut.Write([]byte{'A', '\n'})
	// 2. C2 42 -> ONE FFFD + 'B'
	truncIn.Write([]byte{0xC2, 'B', '\n'})
	truncOut.Write(fffd)
	truncOut.Write([]byte{'B', '\n'})
	// 3. E2 82 + 🚀 -> ONE FFFD + 🚀
	emoji := []byte{0xF0, 0x9F, 0x9A, 0x80}
	truncIn.Write([]byte{0xE2, 0x82})
	truncIn.Write(emoji)
	truncIn.WriteByte('\n')
	truncOut.Write(fffd)
	truncOut.Write(emoji)
	truncOut.WriteByte('\n')
	// 4. Lone continuation bytes 80 80 -> TWO FFFD
	truncIn.Write([]byte{0x80, 0x80, '\n'})
	truncOut.Write(repeatFFFD(2))
	truncOut.WriteByte('\n')
	// 5. Truncated 2-byte prefix of 3-byte sequence at EOF -> ONE FFFD
	truncIn.Write([]byte{0xE2, 0x82})
	truncOut.Write(fffd)
	// bytes=20, chars=13, lines=4, invalid=6

	// Adversarial: 4-byte emoji straddling 4096, 8192, 32768, 65536 chunk boundaries.
	var splitBuf bytes.Buffer
	splitChars := 0
	splitTargets := []int{4094, 8191, 32766, 65535}
	for _, target := range splitTargets {
		for splitBuf.Len() < target {
			splitBuf.WriteByte('a')
			splitChars++
		}
		splitBuf.Write(emoji)
		splitChars++
	}
	splitBuf.WriteByte('\n')
	splitChars++
	splitData := splitBuf.Bytes()

	// Stress generator: repeating 64-byte block mixing valid UTF-8 + injected invalid bytes.
	// Block (64 bytes):
	//   "hello-é-汉字-🚀-" (1+1+1+1+1+1 + 2 + 1 + 6 + 1 + 4 + 1 = 21 bytes, 13 chars)
	//   + F0 90 80 'A' (4 bytes -> FFFD 'A', 2 chars, 1 invalid)
	//   + C0 AF        (2 bytes -> FFFD FFFD, 2 chars, 2 invalid)
	//   + 36 bytes of 'z' + '\n' (37 bytes, 37 chars, 1 line)
	// Total input block = 21 + 4 + 2 + 37 = 64 bytes
	// Total output block = 21 + 4 + 6 + 37 = 68 bytes (chars=54, lines=1, invalid=3)
	inBlock := make([]byte, 0, 64)
	inBlock = append(inBlock, []byte("hello-\u00e9-\u6c49\u5b57-\U0001F680-")...) // 21 bytes
	inBlock = append(inBlock, 0xF0, 0x90, 0x80, 'A')                                // 4 bytes
	inBlock = append(inBlock, 0xC0, 0xAF)                                           // 2 bytes
	inBlock = append(inBlock, bytes.Repeat([]byte{'z'}, 36)...)                     // 36 bytes
	inBlock = append(inBlock, '\n')                                                 // 1 byte

	outBlock := make([]byte, 0, 68)
	outBlock = append(outBlock, []byte("hello-\u00e9-\u6c49\u5b57-\U0001F680-")...)
	outBlock = append(outBlock, fffd...)
	outBlock = append(outBlock, 'A')
	outBlock = append(outBlock, fffd...)
	outBlock = append(outBlock, fffd...)
	outBlock = append(outBlock, bytes.Repeat([]byte{'z'}, 36)...)
	outBlock = append(outBlock, '\n')

	genBlocks := func(count int) func(w io.Writer) error {
		return func(w io.Writer) error {
			bw := bufio.NewWriterSize(w, 64*1024)
			for i := 0; i < count; i++ {
				if _, err := bw.Write(inBlock); err != nil {
					return err
				}
			}
			return bw.Flush()
		}
	}
	verifyBlocks := func(count int) func(r io.Reader) error {
		return func(r io.Reader) error {
			br := bufio.NewReaderSize(r, 64*1024)
			buf := make([]byte, len(outBlock))
			for i := 0; i < count; i++ {
				if _, err := io.ReadFull(br, buf); err != nil {
					return fmt.Errorf("block %d: %w", i, err)
				}
				if !bytes.Equal(buf, outBlock) {
					return fmt.Errorf("block %d output mismatch", i)
				}
			}
			if _, err := br.ReadByte(); err != io.EOF {
				return fmt.Errorf("expected EOF after %d blocks, got err=%v", count, err)
			}
			return nil
		}
	}
	blocksStderrOracle := func(count int) oracle.Oracle {
		return oracle.StderrKV{
			Expected: map[string]string{
				"bytes":   strconv.Itoa(count * len(inBlock)),
				"chars":   strconv.Itoa(count * 54),
				"lines":   strconv.Itoa(count),
				"invalid": strconv.Itoa(count * 3),
			},
			WantExit:  1,
			ExactKeys: true,
		}
	}

	const (
		blocks32MB = (32 * 1024 * 1024) / 64 // 524,288 blocks = 32 MiB
		blocks1MB  = (1 * 1024 * 1024) / 64  // 16,384 blocks = 1 MiB
		blocks10MB = (10 * 1024 * 1024) / 64 // 163,840 blocks = 10 MiB
	)

	return []TestCase{
		{
			Name:        "empty",
			Category:    CategorySmoke,
			Description: "Empty stdin emits 0 bytes stdout and zeroed stderr KV, exit 0",
			Stdin:       nil,
			Oracle:      utf8Oracle(nil, 0, 0, 0, 0, 0),
		},
		{
			Name:        "valid_multibyte",
			Category:    CategorySmoke,
			Description: "Valid ASCII, 2B Latin, 3B CJK, 4B Emoji, and embedded NUL byte",
			Stdin:       validMulti,
			Oracle:      utf8Oracle(validMulti, 15, 7, 1, 0, 0),
		},
		{
			Name:        "boundary_scalars",
			Category:    CategoryConformance,
			Description: "Exact min/max scalar boundaries of Unicode Table 3-7",
			Stdin:       boundaries,
			Oracle:      utf8Oracle(boundaries, 26, 10, 0, 0, 0),
		},
		{
			Name:        "overlong_vectors",
			Category:    CategoryConformance,
			Description: "Markus Kuhn section 4 overlong encodings rejected with maximal-subpart FFFD",
			Stdin:       overlongIn.Bytes(),
			Oracle:      utf8Oracle(overlongOut.Bytes(), 24, 24, 6, 18, 1),
		},
		{
			Name:        "surrogates_and_oob",
			Category:    CategoryConformance,
			Description: "Markus Kuhn section 5 UTF-16 surrogates and >U+10FFFF out-of-range sequences",
			Stdin:       surrIn.Bytes(),
			Oracle:      utf8Oracle(surrOut.Bytes(), 29, 29, 7, 22, 1),
		},
		{
			Name:        "truncated_and_resync",
			Category:    CategoryAdversarial,
			Description: "Truncated 2/3/4-byte prefixes resynchronizing cleanly without swallowing following starter",
			Stdin:       truncIn.Bytes(),
			Oracle:      utf8Oracle(truncOut.Bytes(), 20, 13, 4, 6, 1),
		},
		{
			Name:        "chunk_boundary_split",
			Category:    CategoryAdversarial,
			Description: "4-byte emojis straddling 4096, 8192, 32768, and 65536 chunk boundaries",
			Stdin:       splitData,
			Oracle:      utf8Oracle(splitData, len(splitData), splitChars, 1, 0, 0),
		},
		{
			Name:           "stress_rss_32mb",
			Category:       CategoryStress,
			Description:    "32 MiB mixed valid + invalid UTF-8 stream in bounded streaming RAM",
			StdinGen:       genBlocks(blocks32MB),
			StdoutConsumer: verifyBlocks(blocks32MB),
			Oracle:         blocksStderrOracle(blocks32MB),
			Timeout:        30 * time.Second,
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 24 * 1024 * 1024,
			},
		},
		{
			Name:           "stress_scaling",
			Category:       CategoryStress,
			Description:    "Linear scaling ratio between N=1 MiB and 10N=10 MiB UTF-8 streams",
			StdinGen:       genBlocks(blocks10MB),
			StdoutConsumer: verifyBlocks(blocks10MB),
			Oracle:         blocksStderrOracle(blocks10MB),
			Timeout:        30 * time.Second,
			Stress: &StressSpec{
				Scaling: &ScalingSpec{
					SmallStdinGen:       genBlocks(blocks1MB),
					SmallStdoutConsumer: verifyBlocks(blocks1MB),
					SmallOracle:         blocksStderrOracle(blocks1MB),
					SmallTimeout:        30 * time.Second,
					MaxRatio:            15.0,
				},
			},
		},
	}
}
