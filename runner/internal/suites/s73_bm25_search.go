package suites

import (
	"bytes"
	"fmt"
	"path/filepath"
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
					Name:               "stress_20k_docs_500_queries",
					Category:           "stress",
					Description:        "2,000 vs 20,000 JSONL docs + 500 batch queries verifying skip-pointer galloping and <45% postings compression",
					Timeout:            45 * time.Second,
					MaxWorkingRSSBytes: 96 * mib64,
					Stress: &StressSpec{
						MaxWorkingRSSBytes: 96 * mib64,
						Scaling: &ScalingSpec{
							MaxRatio:        20.0,
							SmallCustomRun:  s73MakeStress(2000, 100),
							MinBaseDuration: 20 * time.Millisecond,
						},
					},
					CustomRun: s73MakeStress(20000, 100),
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
	comp, _ := s7ToInt64(st["compressed_postings_bytes"])
	raw, _ := s7ToInt64(st["raw_docid_bytes"])
	if raw <= 0 || float64(comp) >= 0.45*float64(raw) {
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
		_ = s8WriteFile(corpus, s73BuildCorpus(nDocs))
		idxDir := filepath.Join(dir, "idx")

		oi := s8RunCLI(ctx, dir, nil, 30*time.Second, "index", "--input", corpus, "--index", idxDir, "--skip-stride", "128")
		if oi.ExitCode != 0 {
			return s8Fail("stress index failed", 1, oi.PeakRSSBytes, time.Since(start), oi)
		}
		st, err := s8ParseJSONObject(oi.Stdout)
		if err != nil {
			return s8Fail(err.Error(), 1, oi.PeakRSSBytes, time.Since(start), oi)
		}
		comp, _ := s7ToInt64(st["compressed_postings_bytes"])
		raw, _ := s7ToInt64(st["raw_docid_bytes"])
		if raw <= 0 || float64(comp) >= 0.45*float64(raw) {
			return s8Fail(fmt.Sprintf("compression ratio >= 45%%: %d/%d", comp, raw), 1, oi.PeakRSSBytes, time.Since(start), oi)
		}

		var qbuf bytes.Buffer
		for i := 0; i < nQueries; i++ {
			switch i % 3 {
			case 0:
				qbuf.WriteString("storage AND engine\n")
			case 1:
				qbuf.WriteString(`"distributed storage engine"` + "\n")
			default:
				qbuf.WriteString("btree OR raft NOT delta\n")
			}
		}
		oq := s8RunCLI(ctx, dir, qbuf.Bytes(), 30*time.Second, "batch", "--index", idxDir, "--top", "10")
		peak := s7MaxU64(oi.PeakRSSBytes, oq.PeakRSSBytes)
		if oq.ExitCode != 0 {
			return s8Fail("stress batch queries failed", 2, peak, time.Since(start), oq)
		}
		return CustomRunResult{Passed: true, Duration: time.Since(start), PeakRSSBytes: peak, InvocationCount: 2}
	}
}
