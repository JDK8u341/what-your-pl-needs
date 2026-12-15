package triex

import (
	"bytes"
	"fmt"
	"testing"
)

func TestAhoCorasickExactOrderAndStreaming(t *testing.T) {
	ac, err := Build([][]byte{[]byte("he"), []byte("she"), []byte("his"), []byte("hers")})
	if err != nil {
		t.Fatal(err)
	}
	var got []Match
	err = ac.ScanStream(bytes.NewReader([]byte("ushers")), func(m Match) error {
		got = append(got, m)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []struct {
		s, e int64
		pid  int
		pat  string
	}{
		{1, 4, 1, "she"},
		{2, 4, 0, "he"},
		{2, 6, 3, "hers"},
	}
	if len(got) != len(want) {
		t.Fatalf("ushers got %d matches, want %d: %+v", len(got), len(want), got)
	}
	for i, w := range want {
		if got[i].Start != w.s || got[i].End != w.e || got[i].PatternID != w.pid || string(got[i].Pattern) != w.pat {
			t.Errorf("match[%d] = %+v, want %+v", i, got[i], w)
		}
	}

	total, uniq, err := ac.ScanCountStream(bytes.NewReader([]byte("ushers")))
	if err != nil || total != 3 || uniq != 3 {
		t.Fatalf("ScanCountStream got (%d,%d,%v)", total, uniq, err)
	}

	// Overlapping ["a","aa","aaa"] on "aaaa" -> 9 matches in (end ASC, start ASC, pid ASC).
	acOv, _ := Build([][]byte{[]byte("a"), []byte("aa"), []byte("aaa")})
	var ov []Match
	_ = acOv.ScanStream(bytes.NewReader([]byte("aaaa")), func(m Match) error {
		ov = append(ov, m)
		return nil
	})
	if len(ov) != 9 {
		t.Fatalf("overlap got %d matches, want 9", len(ov))
	}
	for i := 1; i < len(ov); i++ {
		prev, cur := ov[i-1], ov[i]
		if cur.End < prev.End || (cur.End == prev.End && cur.Start < prev.Start) ||
			(cur.End == prev.End && cur.Start == prev.Start && cur.PatternID <= prev.PatternID) {
			t.Fatalf("ordering violated at %d: prev=%+v cur=%+v", i, prev, cur)
		}
	}

	// Duplicate patterns preserve ascending PatternIDs.
	acDup, _ := Build([][]byte{[]byte("ab"), []byte("ab")})
	var dup []Match
	_ = acDup.ScanStream(bytes.NewReader([]byte("xab")), func(m Match) error {
		dup = append(dup, m)
		return nil
	})
	if len(dup) != 2 || dup[0].PatternID != 0 || dup[1].PatternID != 1 {
		t.Fatalf("duplicate patterns got %+v", dup)
	}

	// Match crossing 64 KiB streaming chunk boundary.
	chunkText := make([]byte, 70000)
	for i := range chunkText {
		chunkText[i] = '.'
	}
	copy(chunkText[65530:], "BOUNDARY_TOKEN")
	acChunk, _ := Build([][]byte{[]byte("BOUNDARY_TOKEN")})
	var cm []Match
	_ = acChunk.ScanStream(bytes.NewReader(chunkText), func(m Match) error {
		cm = append(cm, m)
		return nil
	})
	if len(cm) != 1 || cm[0].Start != 65530 || cm[0].End != 65544 {
		t.Fatalf("chunk boundary match got %+v", cm)
	}

	// Empty pattern rejected; 0-pattern automaton valid.
	if _, err := Build([][]byte{[]byte("ok"), []byte("")}); err == nil {
		t.Errorf("expected empty pattern to fail")
	}
	acEmpty, err := Build(nil)
	if err != nil {
		t.Fatalf("empty automaton failed: %v", err)
	}
	if tot, unq, err := acEmpty.ScanCountStream(bytes.NewReader([]byte("abc"))); err != nil || tot != 0 || unq != 0 {
		t.Fatalf("empty automaton scan got (%d,%d,%v)", tot, unq, err)
	}
}

func TestRadixTrieSplitsAndPrefixSearch(t *testing.T) {
	rt := NewRadixTrie()
	words := []string{
		"romane", "romanus", "romulus", "rubens", "ruber",
		"rubicon", "rubicundus", "romane", "roman", "中文前缀a", "中文前缀b",
	}
	for _, w := range words {
		rt.Insert(w)
	}
	if rt.Len() != 10 {
		t.Fatalf("Len() = %d, want 10", rt.Len())
	}
	for _, w := range words {
		if !rt.Lookup(w) {
			t.Errorf("Lookup(%q) = false", w)
		}
	}
	if rt.Lookup("rom") || rt.Lookup("roma") || rt.Lookup("romanes") {
		t.Errorf("Lookup returned true for non-words")
	}

	rom := rt.PrefixSearch("rom", 0)
	wantRom := []string{"roman", "romane", "romanus", "romulus"}
	if fmt.Sprint(rom) != fmt.Sprint(wantRom) {
		t.Fatalf("PrefixSearch(rom) = %v, want %v", rom, wantRom)
	}

	rub := rt.PrefixSearch("rub", 3)
	wantRub := []string{"rubens", "ruber", "rubicon"}
	if fmt.Sprint(rub) != fmt.Sprint(wantRub) {
		t.Fatalf("PrefixSearch(rub, 3) = %v, want %v", rub, wantRub)
	}

	zh := rt.PrefixSearch("中文前缀", 0)
	if fmt.Sprint(zh) != "[中文前缀a 中文前缀b]" {
		t.Fatalf("UTF-8 prefix got %v", zh)
	}

	if none := rt.PrefixSearch("zzz", 10); len(none) != 0 {
		t.Fatalf("expected 0 matches for zzz, got %v", none)
	}
}

func TestOSAAndFuzzySearch(t *testing.T) {
	if d := OSADistance("hte", "the", 2); d != 1 {
		t.Errorf("OSA(hte, the) = %d, want 1", d)
	}
	if d := OSADistance("café", "caéf", 2); d != 1 {
		t.Errorf("OSA(café, caéf) = %d, want 1", d)
	}
	if d := OSADistance("東京", "京東", 2); d != 1 {
		t.Errorf("OSA(東京, 京東) = %d, want 1", d)
	}
	// OSA("ca", "abc") == 3 (NOT 2 like unrestricted Damerau-Levenshtein!).
	if d := OSADistance("ca", "abc", 2); d <= 2 {
		t.Errorf("OSA(ca, abc) with maxDist=2 got %d, want >2", d)
	}
	if d := OSADistance("ca", "abc", 4); d != 3 {
		t.Errorf("OSA(ca, abc) with maxDist=4 got %d, want 3", d)
	}

	dict := []string{"the", "tea", "ten", "hte", "caéf", "café", "東京", "京東", "abc", "cat", "bat", "hat", "cat"}
	hits := FuzzySearch(dict, "ca", 2, 0)
	// OSA("ca", "abc") == 3 (excluded), while cat(1), bat(2), café(2), caéf(2), hat(2), tea(2), 京東(2), 東京(2) are <= 2.
	want := []FuzzyMatch{
		{1, "cat"},
		{2, "bat"},
		{2, "café"},
		{2, "caéf"},
		{2, "hat"},
		{2, "tea"},
		{2, "京東"},
		{2, "東京"},
	}
	if fmt.Sprint(hits) != fmt.Sprint(want) {
		t.Fatalf("FuzzySearch(ca) = %v, want %v", hits, want)
	}

	exact := FuzzySearch(dict, "ten", 0, 10)
	if len(exact) != 1 || exact[0].Dist != 0 || exact[0].Word != "ten" {
		t.Fatalf("FuzzySearch exact got %v", exact)
	}
}

func TestScale2kPatternsAnd20kWords(t *testing.T) {
	// 2,000 overlapping patterns over 200 KB text.
	pats := make([][]byte, 0, 2000)
	for i := 0; i < 1000; i++ {
		pats = append(pats, []byte(fmt.Sprintf("tok_%03d_end", i)), []byte(fmt.Sprintf("_%03d_end", i)))
	}
	ac, err := Build(pats)
	if err != nil {
		t.Fatal(err)
	}
	var corpus bytes.Buffer
	for i := 0; corpus.Len() < 200*1024; i++ {
		fmt.Fprintf(&corpus, "log seq=%04d tok_%03d_end status=ok\n", i, (i*13)%1000)
	}
	tot, uniq, err := ac.ScanCountStream(bytes.NewReader(corpus.Bytes()))
	if err != nil || tot == 0 || uniq == 0 {
		t.Fatalf("2k AC scale got (%d,%d,%v)", tot, uniq, err)
	}

	// 20,000 words in RadixTrie + FuzzySearch.
	words := make([]string, 20000)
	rt := NewRadixTrie()
	for i := 0; i < 20000; i++ {
		w := fmt.Sprintf("mod_%d_v%d", i, i%10)
		if i == 1024 {
			w = "mod_1024_x"
		}
		words[i] = w
		rt.Insert(w)
	}
	if rt.Len() != 20000 {
		t.Fatalf("20k RadixTrie Len() = %d", rt.Len())
	}
	pref := rt.PrefixSearch("mod_1", 50)
	if len(pref) != 50 {
		t.Fatalf("20k PrefixSearch len = %d", len(pref))
	}
	fuz := FuzzySearch(words, "mod_1024_x", 2, 20)
	if len(fuz) == 0 || fuz[0].Word != "mod_1024_x" || fuz[0].Dist != 0 {
		t.Fatalf("20k FuzzySearch got %v", fuz)
	}
}
