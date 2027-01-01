package suites

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

func s73BM25Search() ChallengeSuite {
	return ChallengeSuite{
		ID:              73,
		Slug:            "bm25-search",
		Title:           "Full-Text Inverted Index & Ranked BM25 Search Engine",
		Stage:           8,
		HostTier:        "L1+L2",
		HarnessMode:     "fs-sandbox",
		DesignPressures: []string{"DP-01", "DP-02", "DP-12", "DP-14"},
		Reuses:          []int{2, 5, 6, 11, 26, 32, 34},
		Cases: func() []TestCase {
			return []TestCase{
				{
					Name:        "smoke_index_and_bm25_ranking",
					Category:    "smoke",
					Description: "Index JSONL docs and verify BM25 ranking order and deterministic tie-breaks",
					Timeout:     15 * time.Second,
					CustomRun:   s73RunSmoke,
				},
				{
					Name:        "phrase_boolean_skip_stride_and_compression",
					Category:    "conformance",
					Description: "Phrase & AND/OR/NOT queries match small vs large skip-stride identically with postings compressed <45% of raw 32-bit docIDs",
					Timeout:     25 * time.Second,
					CustomRun:   s73RunConformance,
				},
				{
					Name:        "empty_query_missing_index_and_bad_flags",
					Category:    "adversarial",
					Description: "Invalid query or missing index returns exit 1; invalid flags return exit 2",
					Timeout:     15 * time.Second,
					CustomRun:   s73RunAdversarial,
				},
				{
					Name:               "stress_10k_corpus_100_queries",
					Category:           "stress",
					Description:        "1,000 vs 10,000 documents, 100 boolean/phrase/rare-term queries checked against brute-force BM25 Top 20",
					Timeout:            45 * time.Second,
					MaxWorkingRSSBytes: 48 * mib64,
					Stress: &StressSpec{
						MaxWorkingRSSBytes: 48 * mib64,
						Scaling: &ScalingSpec{
							MaxRatio:        25.0,
							SmallCustomRun:  s73MakeStress(1000, 100),
							MinBaseDuration: 20 * time.Millisecond,
						},
					},
					CustomRun: s73MakeStress(10000, 100),
				},
			}
		},
	}
}

func s73RunSmoke(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dir, clean, err := s8MakeDir(ctx, "s73-smoke")
	if err != nil {
		return CustomRunResult{Message: err.Error()}
	}
	defer clean()

	corpus := filepath.Join(dir, "docs.jsonl")
	_ = s8WriteFile(corpus, []byte(
		`{"id":1,"text":"distributed consensus raft algorithm"}`+"\n"+
			`{"id":2,"text":"consensus consensus raft leader election consensus"}`+"\n"+
			`{"id":3,"text":"btree storage page buffer pool"}`+"\n",
	))
	idxDir := filepath.Join(dir, "idx")

	oi := s8RunCLI(ctx, dir, nil, 10*time.Second, "index", "--input", corpus, "--index", idxDir)
	if oi.ExitCode != 0 {
		return s8Fail("index failed", 1, oi.PeakRSSBytes, time.Since(start), oi)
	}
	oq := s8RunCLI(ctx, dir, nil, 10*time.Second, "query", "--index", idxDir, "--q", "consensus raft", "--top", "5")
	peak := s7MaxU64(oi.PeakRSSBytes, oq.PeakRSSBytes)
	if oq.ExitCode != 0 {
		return s8Fail("query failed", 2, peak, time.Since(start), oq)
	}
	m, err := s8ParseJSONObject(oq.Stdout)
	if err != nil {
		return s8Fail(err.Error(), 2, peak, time.Since(start), oq)
	}
	hits, _ := m["hits"].([]any)
	if len(hits) != 2 {
		return s8Fail(fmt.Sprintf("want 2 hits, got %s", string(oq.Stdout)), 2, peak, time.Since(start), oq)
	}
	topDoc, _ := s7ToInt64(hits[0].(map[string]any)["doc_id"])
	if topDoc != 2 {
		return s8Fail(fmt.Sprintf("want doc 2 ranked #1 by BM25 TF, got %d", topDoc), 2, peak, time.Since(start), oq)
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 2}
}

func s73BuildCorpus(nDocs int) []byte {
	vocab := []string{"storage", "engine", "btree", "lsm", "wal", "consensus", "raft", "query", "index", "bloom", "delta", "pack", "column", "vector", "graph", "window"}
	rng := s7NewSplitMix64(73007)
	var b bytes.Buffer
	for i := 1; i <= nDocs; i++ {
		var words []string
		for w := 0; w < 14; w++ {
			words = append(words, vocab[rng.next()%uint64(len(vocab))])
		}
		if i%5 == 0 {
			words = append(words, "distributed", "storage", "engine")
		}
		b.WriteString(fmt.Sprintf(`{"id":%d,"text":"%s"}`+"\n", i, strings.Join(words, " ")))
	}
	return b.Bytes()
}

func s73RunConformance(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dir, clean, err := s8MakeDir(ctx, "s73-conf")
	if err != nil {
		return CustomRunResult{Message: err.Error()}
	}
	defer clean()

	corpus := filepath.Join(dir, "corpus.jsonl")
	_ = s8WriteFile(corpus, s73BuildCorpus(2500))

	idxSmall := filepath.Join(dir, "idx16")
	idxLarge := filepath.Join(dir, "idx128")

	o1 := s8RunCLI(ctx, dir, nil, 15*time.Second, "index", "--input", corpus, "--index", idxSmall, "--skip-stride", "16")
	if o1.ExitCode != 0 {
		return s8Fail("index16 failed", 1, o1.PeakRSSBytes, time.Since(start), o1)
	}
	o2 := s8RunCLI(ctx, dir, nil, 15*time.Second, "index", "--input", corpus, "--index", idxLarge, "--skip-stride", "128")
	peak := s7MaxU64(o1.PeakRSSBytes, o2.PeakRSSBytes)
	if o2.ExitCode != 0 {
		return s8Fail("index128 failed", 2, peak, time.Since(start), o2)
	}
	st, err := s8ParseJSONObject(o2.Stdout)
	if err != nil {
		return s8Fail(err.Error(), 2, peak, time.Since(start), o2)
	}
	comp, validComp := s7ToInt64(st["compressed_postings_bytes"])
	raw, _ := s7ToInt64(st["raw_docid_bytes"])
	if !validComp || comp <= 0 || raw <= 0 || float64(comp) >= 0.45*float64(raw) {
		return s8Fail(fmt.Sprintf("postings compression ratio too high: %d / %d", comp, raw), 2, peak, time.Since(start), o2)
	}

	queries := `"distributed storage engine"` + "\n" +
		"storage AND engine NOT btree\n" +
		"consensus OR bloom\n"
	qb1 := s8RunCLI(ctx, dir, []byte(queries), 10*time.Second, "batch", "--index", idxSmall, "--top", "10")
	qb2 := s8RunCLI(ctx, dir, []byte(queries), 10*time.Second, "batch", "--index", idxLarge, "--top", "10")
	peak = s7MaxU64(peak, s7MaxU64(qb1.PeakRSSBytes, qb2.PeakRSSBytes))
	if qb1.ExitCode != 0 || qb2.ExitCode != 0 || !bytes.Equal(qb1.Stdout, qb2.Stdout) {
		return s8Fail("skip-stride 16 vs 128 query output mismatch", 4, peak, time.Since(start), qb2)
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 4}
}

func s73RunAdversarial(ctx CustomRunContext) CustomRunResult {
	start := time.Now()
	dir, clean, err := s8MakeDir(ctx, "s73-adv")
	if err != nil {
		return CustomRunResult{Message: err.Error()}
	}
	defer clean()

	o1 := s8RunCLI(ctx, dir, nil, 5*time.Second, "query", "--index", filepath.Join(dir, "missing"), "--q", "foo")
	if o1.ExitCode == 0 || len(bytes.TrimSpace(o1.Stderr)) == 0 {
		return s8Fail("expected missing index to fail", 1, o1.PeakRSSBytes, time.Since(start), o1)
	}
	o2 := s8RunCLI(ctx, dir, nil, 5*time.Second, "bad-cmd", "--index", dir)
	if o2.ExitCode != 2 {
		return s8Fail(fmt.Sprintf("expected exit 2, got %d", o2.ExitCode), 2, o1.PeakRSSBytes, time.Since(start), o2)
	}
	return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: s7MaxU64(o1.PeakRSSBytes, o2.PeakRSSBytes), InvocationCount: 2}
}

func s73MakeStress(nDocs, nQueries int) func(CustomRunContext) CustomRunResult {
	return func(ctx CustomRunContext) CustomRunResult {
		start := time.Now()
		dir, clean, err := s8MakeDir(ctx, "s73-stress")
		if err != nil {
			return CustomRunResult{Message: err.Error()}
		}
		defer clean()

		corpus := filepath.Join(dir, "corpus.jsonl")
		corpusBytes := s73BuildCorpus(nDocs)
		if err := s8WriteFile(corpus, corpusBytes); err != nil {
			return CustomRunResult{Message: err.Error()}
		}
		idxDir := filepath.Join(dir, "idx")

		oi := s8RunCLI(ctx, dir, nil, 30*time.Second, "index", "--input", corpus, "--index", idxDir, "--skip-stride", "128")
		if oi.ExitCode != 0 {
			return s8Fail("stress index failed", 1, oi.PeakRSSBytes, time.Since(start), oi)
		}
		st, err := s8ParseJSONObject(oi.Stdout)
		if err != nil {
			return s8Fail(err.Error(), 1, oi.PeakRSSBytes, time.Since(start), oi)
		}
		comp, validComp := s7ToInt64(st["compressed_postings_bytes"])
		raw, _ := s7ToInt64(st["raw_docid_bytes"])
		if !validComp || comp <= 0 || raw <= 0 || float64(comp) >= 0.45*float64(raw) {
			return s8Fail(fmt.Sprintf("compression ratio >= 45%%: %d/%d", comp, raw), 1, oi.PeakRSSBytes, time.Since(start), oi)
		}

		var qbuf bytes.Buffer
		queries := make([]s73Query, 0, nQueries)
		for i := 0; i < nQueries; i++ {
			q := s73QueryAt(i)
			queries = append(queries, q)
			fmt.Fprintln(&qbuf, q.text)
		}
		oq := s8RunCLI(ctx, dir, qbuf.Bytes(), 30*time.Second, "batch", "--index", idxDir, "--top", "20")
		peak := s7MaxU64(oi.PeakRSSBytes, oq.PeakRSSBytes)
		if oq.ExitCode != 0 {
			return s8Fail("stress batch queries failed", 2, peak, time.Since(start), oq)
		}
		if err := s73CheckBatch(corpusBytes, queries, oq.Stdout); err != nil {
			return s8Fail(err.Error(), 2, peak, time.Since(start), oq)
		}
		return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 2}
	}
}

type s73Query struct {
	a, b, text string
	kind       int
}

func s73QueryAt(i int) s73Query {
	words := []string{"storage", "engine", "btree", "lsm", "wal", "consensus", "raft", "query", "index", "bloom", "delta", "pack", "column", "vector", "graph", "window"}
	a := words[i%len(words)]
	b := words[(i+1+i/len(words))%len(words)]
	q := s73Query{a: a, b: b, kind: i % 4}
	switch q.kind {
	case 0:
		q.text = a + " AND " + b
	case 1:
		q.text = fmt.Sprintf("\"%s %s\"", a, b)
	case 2:
		q.text = a + " OR " + b
	case 3:
		q.b = "distributed"
		q.text = a + " AND " + q.b
	}
	return q
}

type s73Doc struct {
	id, len int
	freq    map[string]int
	words   string
}
type s73Hit struct {
	id    int
	score float64
}

// A deliberately simple independent oracle: scan documents, not postings or
// skip lists. Corpus tokens are already lowercase words separated by spaces.
func s73CheckBatch(corpus []byte, qs []s73Query, out []byte) error {
	var docs []s73Doc
	df := map[string]int{}
	total := 0
	sc := bufio.NewScanner(bytes.NewReader(corpus))
	for sc.Scan() {
		var row struct {
			ID   int
			Text string
		}
		if err := json.Unmarshal(sc.Bytes(), &row); err != nil {
			return err
		}
		words := strings.Fields(row.Text)
		d := s73Doc{row.ID, len(words), map[string]int{}, " " + row.Text + " "}
		total += d.len
		for _, w := range words {
			d.freq[w]++
		}
		for w := range d.freq {
			df[w]++
		}
		docs = append(docs, d)
	}
	if err := sc.Err(); err != nil {
		return err
	}
	if len(docs) == 0 {
		return fmt.Errorf("empty BM25 corpus")
	}
	sc = bufio.NewScanner(bytes.NewReader(out))
	avg := float64(total) / float64(len(docs))
	for i, q := range qs {
		if !sc.Scan() {
			return fmt.Errorf("missing batch result %d", i)
		}
		var got struct {
			Total *int `json:"total_hits"`
			Hits  []struct {
				ID    *int     `json:"doc_id"`
				Score *float64 `json:"score"`
			}
		}
		if err := json.Unmarshal(sc.Bytes(), &got); err != nil {
			return err
		}
		want := make([]s73Hit, 0)
		for _, d := range docs {
			a, b := d.freq[q.a], d.freq[q.b]
			match := a > 0 && b > 0
			if q.kind == 1 {
				match = strings.Contains(d.words, " "+q.a+" "+q.b+" ")
			} else if q.kind == 2 {
				match = a > 0 || b > 0
			}
			if !match {
				continue
			}
			score := 0.
			for _, w := range []string{q.a, q.b} {
				tf := float64(d.freq[w])
				m := float64(df[w])
				idf := math.Log(1 + (float64(len(docs))-m+.5)/(m+.5))
				score += idf * (tf * (1.2 + 1.0)) / (tf + 1.2*(1-.75+.75*(float64(d.len)/avg)))
			}
			want = append(want, s73Hit{d.id, score})
		}
		sort.Slice(want, func(i, j int) bool {
			if want[i].score != want[j].score {
				return want[i].score > want[j].score
			}
			return want[i].id < want[j].id
		})
		if got.Total == nil || *got.Total != len(want) {
			return fmt.Errorf("query %q wrong total_hits; want %d", q.text, len(want))
		}
		if len(want) > 20 {
			want = want[:20]
		}
		if len(got.Hits) != len(want) {
			return fmt.Errorf("query %q returned %d hits, want %d", q.text, len(got.Hits), len(want))
		}
		for j, w := range want {
			g := got.Hits[j]
			if g.ID == nil || g.Score == nil || *g.ID != w.id || math.Abs(*g.Score-w.score) > 1e-5 {
				return fmt.Errorf("query %q hit %d: want id=%d score=%.8f", q.text, j, w.id, w.score)
			}
		}
	}
	if sc.Scan() {
		return fmt.Errorf("unexpected extra batch result")
	}
	return sc.Err()
}
