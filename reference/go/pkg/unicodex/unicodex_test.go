package unicodex

import (
	"testing"
)

func TestRangeTablesStrictlySorted(t *testing.T) {
	tables := map[string][]Range{
		"control":      controlRanges,
		"extend":       extendRanges,
		"spacingMark":  spacingMarkRanges,
		"prepend":      prependRanges,
		"extPic":       extendedPictographicRanges,
		"emojiPres":    emojiPresentationRanges,
		"eastAsianWid": eastAsianWideRanges,
	}
	for name, tbl := range tables {
		for i := range tbl {
			if tbl[i].Lo > tbl[i].Hi {
				t.Fatalf("table %s[%d]: Lo > Hi (%X > %X)", name, i, tbl[i].Lo, tbl[i].Hi)
			}
			if i > 0 && tbl[i-1].Hi >= tbl[i].Lo {
				t.Fatalf("table %s[%d]: overlap/unsorted (%X >= %X)", name, i, tbl[i-1].Hi, tbl[i].Lo)
			}
		}
	}
}

func TestUAX29AndWidthAndWrapTruncate(t *testing.T) {
	// Combining mark, Hangul L+V+T, RI flags (2+2 and 2+1), Emoji ZWJ family, VS16 vs VS15
	g1 := Graphemes("e\u0301\u1100\u1161\u11A8🇺🇸🇯🇵👨‍👩‍👧‍👦👍🏽❤\uFE0F❤\uFE0E\r\n")
	if len(g1) != 9 {
		t.Fatalf("expected 9 grapheme clusters, got %d: %q", len(g1), g1)
	}
	wantW := []int{1, 2, 2, 2, 2, 2, 2, 1, 0}
	for i, w := range wantW {
		if got := GraphemeWidth([]byte(g1[i])); got != w {
			t.Fatalf("cluster[%d] %q width = %d, want %d", i, g1[i], got, w)
		}
	}

	// 3 consecutive RIs split as 2 + 1 (width 2 + width 1)
	g3 := Graphemes("🇺🇸🇺")
	if len(g3) != 2 || GraphemeWidth([]byte(g3[0])) != 2 || GraphemeWidth([]byte(g3[1])) != 1 {
		t.Fatalf("3 RIs failed: %q", g3)
	}

	// Wrap CJK at cols=1 terminates cleanly
	lines := Wrap("中文", 1)
	if len(lines) != 2 || lines[0] != "中" || lines[1] != "文" {
		t.Fatalf("Wrap(\"中文\", 1) = %q", lines)
	}

	// Truncate with ellipsis
	if got := Truncate("中文hello", 5, "..."); got != "中..." {
		t.Fatalf("Truncate = %q, want 中...", got)
	}
}
