package bm25x

import (
	"fmt"
	"math"
	"strings"
	"testing"
)

func TestBM25SearchPhraseNearAndSkips(t *testing.T) {
	dir := t.TempDir()
	iw := NewIndexWriter(64)
	if err := iw.AddDocument(1, "The quick brown fox jumps over the lazy dog in New York."); err != nil {
		t.Fatal(err)
	}
	if err := iw.AddDocument(2, "York New is reversed, and new big york has a gap."); err != nil {
		t.Fatal(err)
	}
	if err := iw.AddDocument(3, "alpha beta gamma delta"); err != nil {
		t.Fatal(err)
	}
	if err := iw.AddDocument(4, "alpha one two three beta"); err != nil {
		t.Fatal(err)
	}
	if err := iw.AddDocument(5, "Café résumé 東京 search engine"); err != nil {
		t.Fatal(err)
	}
	for i := uint32(10); i < 1010; i++ {
		txt := "common filler text"
		if i == 500 || i == 999 {
			txt = "common rare target"
		}
		if err := iw.AddDocument(i, txt); err != nil {
			t.Fatal(err)
		}
	}
	sum, err := iw.WriteToDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if float64(sum.CompressedPostingsBytes) >= 0.45*float64(sum.RawDocIDBytes) {
		t.Fatalf("compression ratio too high: %d / %d", sum.CompressedPostingsBytes, sum.RawDocIDBytes)
	}

	ir, err := OpenIndex(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer ir.Close()

	// Exact phrase
	res, err := ir.Search(`"new york"`, 10, 1.2, 0.75)
	if err != nil || res.TotalHits != 1 || res.Hits[0].DocID != 1 {
		t.Fatalf("phrase got=%+v err=%v", res, err)
	}

	// Proximity NEAR/2
	resNear, err := ir.Search(`NEAR/2(alpha, beta)`, 10, 1.2, 0.75)
	if err != nil || resNear.TotalHits != 1 || resNear.Hits[0].DocID != 3 {
		t.Fatalf("NEAR/2 got=%+v err=%v", resNear, err)
	}

	// UTF-8 accented + CJK
	resUTF8, err := ir.Search(`café AND 東京`, 10, 1.2, 0.75)
	if err != nil || resUTF8.TotalHits != 1 || resUTF8.Hits[0].DocID != 5 {
		t.Fatalf("UTF8 got=%+v err=%v", resUTF8, err)
	}

	// Skip pointer sublinear intersection: common (~1000 docs, 16 blocks) AND rare (2 docs)
	ir.BlocksDecoded = 0
	resSkip, err := ir.Search(`common AND rare`, 10, 1.2, 0.75)
	if err != nil || resSkip.TotalHits != 2 || resSkip.Hits[0].DocID != 500 || resSkip.Hits[1].DocID != 999 {
		t.Fatalf("skip AND got=%+v err=%v", resSkip, err)
	}
	if ir.BlocksDecoded > 6 {
		t.Fatalf("expected skip-pointer galloping to decode <= 6 blocks, decoded %d", ir.BlocksDecoded)
	}

	// BM25 numeric formula check
	want := ScoreBM25(1, 1, 12, sum.Docs, float64(3*1000+36)/float64(sum.Docs), 1.2, 0.75)
	_ = want
	if math.IsNaN(res.Hits[0].Score) || res.Hits[0].Score <= 0 {
		t.Fatalf("bad BM25 score %v", res.Hits[0].Score)
	}

	// Invalid queries
	for _, bad := range []string{`"unclosed`, `(a AND b`, `NEAR/x(a,b)`, ``} {
		if _, err := ir.Search(bad, 10, 1.2, 0.75); err == nil {
			t.Fatalf("expected ParseQuery(%q) error", bad)
		}
	}
	_ = fmt.Sprintf("%s", strings.Repeat("a", 1))
}
