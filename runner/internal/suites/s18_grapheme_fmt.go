package suites

import (
	"bufio"
	"fmt"
	"io"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/runner/internal/oracle"
)

func suite18GraphemeFmt() ChallengeSuite {
	return ChallengeSuite{
		ID:              18,
		Slug:            "grapheme-fmt",
		Title:           "Unicode UAX #29 Grapheme Segmenter & East-Asian Width Formatter",
		Stage:           2,
		HostTier:        "L1",
		HarnessMode:     "cli-stdio",
		DesignPressures: []string{"DP-01", "DP-02"},
		Reuses:          []int{1, 2, 12},
		Cases:           buildCases18GraphemeFmt,
	}
}

func buildCases18GraphemeFmt() []TestCase {
	// Smoke: A + e\u0301 + 中文 + Ａ + 😀 + \r\n
	mixedInput := []byte("Ae\u0301中文Ａ\U0001F600\r\n")
	mixedSegmentWant := []byte(
		"0041\tw=1\tb=0..1\n" +
			"0065 0301\tw=1\tb=1..4\n" +
			"4E2D\tw=2\tb=4..7\n" +
			"6587\tw=2\tb=7..10\n" +
			"FF21\tw=2\tb=10..13\n" +
			"1F600\tw=2\tb=13..17\n" +
			"000D 000A\tw=0\tb=17..19\n",
	)

	// Conformance 1: Hangul L+V+T, LV+T, 4 RIs (2+2), space, 3 RIs (2+1)
	hangulRIInput := []byte("\u1100\u1161\u11A8\uAC00\u11A8\U0001F1FA\U0001F1F8\U0001F1EF\U0001F1F5 \U0001F1FA\U0001F1F8\U0001F1FA")
	hangulRIWant := []byte(
		"1100 1161 11A8\tw=2\tb=0..9\n" +
			"AC00 11A8\tw=2\tb=9..15\n" +
			"1F1FA 1F1F8\tw=2\tb=15..23\n" +
			"1F1EF 1F1F5\tw=2\tb=23..31\n" +
			"0020\tw=1\tb=31..32\n" +
			"1F1FA 1F1F8\tw=2\tb=32..40\n" +
			"1F1FA\tw=1\tb=40..44\n",
	)

	// Conformance 2: Emoji ZWJ family, skin-tone modifier, VS16 vs VS15 vs bare text pictograph, Prepend+KA+SpacingMark
	emojiVSInput := []byte("\U0001F468\u200D\U0001F469\u200D\U0001F467\u200D\U0001F466\U0001F44D\U0001F3FD\u2764\uFE0F\u2764\uFE0E\u2764\u0600\u0915\u093E")
	emojiVSWant := []byte(
		"1F468 200D 1F469 200D 1F467 200D 1F466\tw=2\tb=0..25\n" +
			"1F44D 1F3FD\tw=2\tb=25..33\n" +
			"2764 FE0F\tw=2\tb=33..39\n" +
			"2764 FE0E\tw=1\tb=39..45\n" +
			"2764\tw=1\tb=45..48\n" +
			"0600 0915 093E\tw=1\tb=48..56\n",
	)

	// Stress generator: each line has 20 grapheme clusters (w=26, g=20, cp=28, b=61).
	const stressLine = "abcdee\u0301中文世界\U0001F468\u200D\U0001F469\u200D\U0001F467\u200D\U0001F466\U0001F1FA\U0001F1F8fghijklm\n"
	const stressWantLine = "26\t20\t28\t61\n"
	genGraphemeLines := func(lines int) func(w io.Writer) error {
		return func(w io.Writer) error {
			bw := bufio.NewWriterSize(w, 64*1024)
			b := []byte(stressLine)
			for i := 0; i < lines; i++ {
				if _, err := bw.Write(b); err != nil {
					return err
				}
			}
			return bw.Flush()
		}
	}
	verifyWidthLines := func(lines int) func(r io.Reader) error {
		return func(r io.Reader) error {
			br := bufio.NewReaderSize(r, 64*1024)
			for i := 0; i < lines; i++ {
				got, err := br.ReadString('\n')
				if err != nil {
					return fmt.Errorf("line %d: %w", i+1, err)
				}
				if got != stressWantLine {
					return fmt.Errorf("line %d = %q, want %q", i+1, got, stressWantLine)
				}
			}
			if _, err := br.ReadByte(); err != io.EOF {
				return fmt.Errorf("expected EOF after %d lines", lines)
			}
			return nil
		}
	}

	return []TestCase{
		{
			Name:        "smoke_segment_mixed",
			Category:    CategorySmoke,
			Description: "segment splits ASCII, combining e+U+0301, CJK, fullwidth, emoji, and CRLF with exact widths & offsets",
			Argv:        []string{"segment"},
			Stdin:       mixedInput,
			Oracle:      oracle.ExactBytes{Expected: mixedSegmentWant, WantExit: 0},
		},
		{
			Name:        "smoke_width_mixed",
			Category:    CategorySmoke,
			Description: "width outputs display_width, grapheme_count, codepoint_count, and byte_count",
			Argv:        []string{"width"},
			Stdin:       mixedInput,
			Oracle:      oracle.ExactBytes{Expected: []byte("10\t6\t7\t17\n"), WantExit: 0},
		},
		{
			Name:        "uax29_hangul_and_ri_flags",
			Category:    CategoryConformance,
			Description: "UAX #29 Hangul L+V+T, LV+T, and GB12/GB13 Regional Indicator flag pairing (2+2 and 2+1)",
			Argv:        []string{"segment"},
			Stdin:       hangulRIInput,
			Oracle:      oracle.ExactBytes{Expected: hangulRIWant, WantExit: 0},
		},
		{
			Name:        "uax29_emoji_zwj_and_vs",
			Category:    CategoryConformance,
			Description: "UAX #29 Emoji ZWJ family, skin tone, VS16/VS15 width toggle, and Prepend+SpacingMark",
			Argv:        []string{"segment"},
			Stdin:       emojiVSInput,
			Oracle:      oracle.ExactBytes{Expected: emojiVSWant, WantExit: 0},
		},
		{
			Name:        "wrap_cjk_and_empty",
			Category:    CategoryConformance,
			Description: "wrap breaks words cleanly, hard-breaks oversized CJK strictly on grapheme boundaries, preserves empty lines",
			Argv:        []string{"wrap", "--cols", "5"},
			Stdin:       []byte("hello 中文 ok\n\n中文世界\n"),
			Oracle:      oracle.ExactBytes{Expected: []byte("hello\n中文\nok\n\n中文\n世界\n"), WantExit: 0},
		},
		{
			Name:        "wrap_cols_1_wide_termination",
			Category:    CategoryConformance,
			Description: "wrap --cols 1 emits width-2 CJK cluster alone on its own line without infinite loop",
			Argv:        []string{"wrap", "--cols", "1"},
			Stdin:       []byte("中a\n"),
			Oracle:      oracle.ExactBytes{Expected: []byte("中\na\n"), WantExit: 0},
		},
		{
			Name:        "truncate_cjk_and_zwj",
			Category:    CategoryConformance,
			Description: "truncate respects grapheme boundaries and custom/default ellipsis widths",
			Argv:        []string{"truncate", "--cols", "5", "--ellipsis", "..."},
			Stdin:       []byte("中文世界\nhello\n\U0001F468\u200D\U0001F469\u200D\U0001F467\u200D\U0001F466abcd\n"),
			Oracle:      oracle.ExactBytes{Expected: []byte("中...\nhello\n\U0001F468\u200D\U0001F469\u200D\U0001F467\u200D\U0001F466...\n"), WantExit: 0},
		},
		{
			Name:        "truncate_default_ellipsis",
			Category:    CategoryConformance,
			Description: "truncate with default single-column '…' ellipsis on double-width CJK",
			Argv:        []string{"truncate", "--cols", "4"},
			Stdin:       []byte("中文世界\n"),
			Oracle:      oracle.ExactBytes{Expected: []byte("中…\n"), WantExit: 0},
		},
		{
			Name:        "aligned_table_multilingual",
			Category:    CategoryConformance,
			Description: "table --pad 2 aligns ASCII, CJK, combining mark, and Emoji ZWJ to exact display columns",
			Argv:        []string{"table", "--pad", "2"},
			Stdin:       []byte("Name\tIcon\tTag\n中文\t\U0001F468\u200D\U0001F469\u200D\U0001F467\u200D\U0001F466\ta\ne\u0301\tHi\tb\n"),
			Oracle:      oracle.ExactBytes{Expected: []byte("Name  Icon  Tag\n中文  \U0001F468\u200D\U0001F469\u200D\U0001F467\u200D\U0001F466    a\ne\u0301     Hi    b\n"), WantExit: 0},
		},
		{
			Name:        "empty_input",
			Category:    CategoryAdversarial,
			Description: "Empty 0-byte input emits 0 bytes and exits 0",
			Argv:        []string{"width"},
			Stdin:       nil,
			Oracle:      oracle.ExactBytes{Expected: nil, WantExit: 0},
		},
		{
			Name:        "invalid_utf8_rejected",
			Category:    CategoryAdversarial,
			Description: "Invalid UTF-8 bytes exit 1 with stderr diagnostic",
			Argv:        []string{"segment"},
			Stdin:       []byte{0xFF, 0xFE},
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 1},
		},
		{
			Name:        "bad_cli_cols_zero",
			Category:    CategoryAdversarial,
			Description: "wrap --cols 0 exits 2",
			Argv:        []string{"wrap", "--cols", "0"},
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 2},
		},
		{
			Name:        "bad_cli_pad_zero",
			Category:    CategoryAdversarial,
			Description: "table --pad 0 exits 2",
			Argv:        []string{"table", "--pad", "0"},
			Oracle:      oracle.ExitAndNonEmptyStderr{WantExit: 2},
		},
		{
			Name:           "stress_200k_graphemes",
			Category:       CategoryStress,
			Description:    "Width computation scaling from N=20,000 to 10N=200,000 mixed ASCII/CJK/combining/ZWJ clusters",
			Argv:           []string{"width"},
			StdinGen:       genGraphemeLines(10_000), // 200,000 clusters
			StdoutConsumer: verifyWidthLines(10_000),
			Timeout:        30 * time.Second,
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 32 * 1024 * 1024,
				Scaling: &ScalingSpec{
					SmallArgv:           []string{"width"},
					SmallStdinGen:       genGraphemeLines(1_000), // 20,000 clusters
					SmallStdoutConsumer: verifyWidthLines(1_000),
					SmallTimeout:        30 * time.Second,
					MaxRatio:            25.0,
				},
			},
		},
	}
}
