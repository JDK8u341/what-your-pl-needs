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

func suite01MiniNL() ChallengeSuite {
	return ChallengeSuite{
		ID:              1,
		Slug:            "mininl",
		Title:           "Minimal Streaming Line Numberer",
		Stage:           1,
		HostTier:        "L0",
		HarnessMode:     "cli-stdio",
		DesignPressures: []string{"DP-01", "DP-03", "DP-06"},
		Cases:           buildCases01MiniNL,
	}
}

func buildCases01MiniNL() []TestCase {
	// Conformance: 1,000 lines verifying 1->2->3->4 digit width alignment.
	var rolloverIn, rolloverOut bytes.Buffer
	for i := 1; i <= 1000; i++ {
		line := fmt.Sprintf("line-%d\n", i)
		rolloverIn.WriteString(line)
		fmt.Fprintf(&rolloverOut, "%6d\t%s", i, line)
	}

	// Adversarial: binary & embedded NUL bytes preserved verbatim.
	binIn := []byte{0x00, 'a', 0xff, 0xfe, '\n', 0x00, 0x00, 'b'}
	var binOut bytes.Buffer
	binOut.WriteString("     1\t")
	binOut.Write([]byte{0x00, 'a', 0xff, 0xfe, '\n'})
	binOut.WriteString("     2\t")
	binOut.Write([]byte{0x00, 0x00, 'b'})

	// Adversarial: single 2 MiB line with no trailing newline.
	const twoMiB = 2 * 1024 * 1024
	longIn := bytes.Repeat([]byte{'x'}, twoMiB)
	longOut := make([]byte, 0, len("     1\t")+twoMiB)
	longOut = append(longOut, "     1\t"...)
	longOut = append(longOut, longIn...)

	// Stress helper: deterministic 80-byte lines (500,000 * 80B = 40 MB).
	const stressPayload = "payload-0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456\n"
	genLines := func(n int) func(w io.Writer) error {
		return func(w io.Writer) error {
			bw := bufio.NewWriterSize(w, 64*1024)
			lineBytes := []byte(stressPayload)
			for i := 0; i < n; i++ {
				if _, err := bw.Write(lineBytes); err != nil {
					return err
				}
			}
			return bw.Flush()
		}
	}
	verifyLines := func(expectedLines int) func(r io.Reader) error {
		return func(r io.Reader) error {
			br := bufio.NewReaderSize(r, 64*1024)
			var numBuf [32]byte
			payloadBytes := []byte(stressPayload)
			for i := 1; i <= expectedLines; i++ {
				line, err := br.ReadSlice('\n')
				if err != nil {
					return fmt.Errorf("line %d: read error: %w", i, err)
				}
				// Format expected "%6d\t" without per-line heap allocation.
				digits := strconv.AppendInt(numBuf[:0], int64(i), 10)
				pad := 6 - len(digits)
				if pad < 0 {
					pad = 0
				}
				prefixLen := pad + len(digits) + 1
				if len(line) != prefixLen+len(payloadBytes) {
					return fmt.Errorf("line %d: length mismatch: got %d, want %d", i, len(line), prefixLen+len(payloadBytes))
				}
				for p := 0; p < pad; p++ {
					if line[p] != ' ' {
						return fmt.Errorf("line %d: expected space padding at col %d, got %q", i, p, line[p])
					}
				}
				if !bytes.Equal(line[pad:pad+len(digits)], digits) || line[prefixLen-1] != '\t' {
					return fmt.Errorf("line %d: bad prefix %q", i, line[:prefixLen])
				}
				if !bytes.Equal(line[prefixLen:], payloadBytes) {
					return fmt.Errorf("line %d: payload mismatch", i)
				}
			}
			// Verify EOF cleanly.
			extra, err := br.ReadByte()
			if err != io.EOF {
				return fmt.Errorf("expected EOF after %d lines, got extra byte 0x%02x (err=%v)", expectedLines, extra, err)
			}
			return nil
		}
	}

	return []TestCase{
		{
			Name:        "empty",
			Category:    CategorySmoke,
			Description: "Empty stdin emits 0 bytes stdout and 0 bytes stderr with exit 0",
			Stdin:       nil,
			Oracle:      oracle.ExactBytes{Expected: nil, WantExit: 0, RequireEmptyStderr: true},
		},
		{
			Name:        "basic_lines",
			Category:    CategorySmoke,
			Description: "Standard multi-line text numbering",
			Stdin:       []byte("alpha\nbeta\ngamma\n"),
			Oracle:      oracle.ExactBytes{Expected: []byte("     1\talpha\n     2\tbeta\n     3\tgamma\n"), WantExit: 0},
		},
		{
			Name:        "no_trailing_nl_single",
			Category:    CategoryConformance,
			Description: "Single line without trailing newline preserves exact tail",
			Stdin:       []byte("single"),
			Oracle:      oracle.ExactBytes{Expected: []byte("     1\tsingle"), WantExit: 0},
		},
		{
			Name:        "no_trailing_nl_multi",
			Category:    CategoryConformance,
			Description: "Multiple lines with no final newline",
			Stdin:       []byte("first\nsecond"),
			Oracle:      oracle.ExactBytes{Expected: []byte("     1\tfirst\n     2\tsecond"), WantExit: 0},
		},
		{
			Name:        "blank_and_crlf",
			Category:    CategoryConformance,
			Description: "Blank lines and mixed CRLF/LF preserved verbatim",
			Stdin:       []byte("\n\r\n\nfoo\r\nbar"),
			Oracle:      oracle.ExactBytes{Expected: []byte("     1\t\n     2\t\r\n     3\t\n     4\tfoo\r\n     5\tbar"), WantExit: 0},
		},
		{
			Name:        "width_rollover",
			Category:    CategoryConformance,
			Description: "1,000 lines verifying 1->2->3->4 digit right-alignment padding",
			Stdin:       rolloverIn.Bytes(),
			Oracle:      oracle.ExactBytes{Expected: rolloverOut.Bytes(), WantExit: 0},
		},
		{
			Name:        "binary_and_nul",
			Category:    CategoryAdversarial,
			Description: "Raw non-UTF-8 and NUL bytes preserved verbatim",
			Stdin:       binIn,
			Oracle:      oracle.ExactBytes{Expected: binOut.Bytes(), WantExit: 0},
		},
		{
			Name:        "long_single_line",
			Category:    CategoryAdversarial,
			Description: "Single 2 MiB line with no newline exceeds fixed chunk buffers",
			Stdin:       longIn,
			Oracle:      oracle.ExactBytes{Expected: longOut, WantExit: 0},
		},
		{
			Name:           "stress_rss_40mb",
			Category:       CategoryStress,
			Description:    "500,000 lines (~40 MB) streamed in bounded O(1) RAM",
			StdinGen:       genLines(500_000),
			StdoutConsumer: verifyLines(500_000),
			Timeout:        30 * time.Second,
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 24 * 1024 * 1024,
			},
		},
		{
			Name:           "stress_scaling",
			Category:       CategoryStress,
			Description:    "Linear scaling ratio between N=20,000 and 10N=200,000 lines",
			StdinGen:       genLines(200_000),
			StdoutConsumer: verifyLines(200_000),
			Timeout:        30 * time.Second,
			Stress: &StressSpec{
				Scaling: &ScalingSpec{
					SmallStdinGen:       genLines(20_000),
					SmallStdoutConsumer: verifyLines(20_000),
					SmallTimeout:        30 * time.Second,
					MaxRatio:            15.0,
				},
			},
		},
	}
}
