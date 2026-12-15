package suites

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/JDK8u341/what-your-pl-needs/runner/internal/oracle"
)

func suite40AhoFuzzy() ChallengeSuite {
	return ChallengeSuite{
		ID:              40,
		Slug:            "aho-fuzzy",
		Title:           "Aho-Corasick Multi-Pattern Automaton, Radix Trie & Fuzzy Search",
		Stage:           4,
		HostTier:        "L1",
		HarnessMode:     "fs-sandbox",
		DesignPressures: []string{"DP-01", "DP-02", "DP-12"},
		Reuses:          []int{1, 2, 5, 6, 12},
		Cases:           buildCases40AhoFuzzy,
	}
}

// Minimal pure-Go reference Aho-Corasick & OSA helpers for runner-side exact stress expectation generation.
type refACNode struct {
	edges    map[byte]int
	fail     int
	dictLink int
	outputs  []int
}

func refACCount(patterns []string, text []byte) (totalMatches int, uniquePatterns int) {
	nodes := []refACNode{{edges: make(map[byte]int)}}
	for pid, pat := range patterns {
		u := 0
		for i := 0; i < len(pat); i++ {
			b := pat[i]
			nxt, ok := nodes[u].edges[b]
			if !ok {
				nxt = len(nodes)
				nodes = append(nodes, refACNode{edges: make(map[byte]int)})
				nodes[u].edges[b] = nxt
			}
			u = nxt
		}
		nodes[u].outputs = append(nodes[u].outputs, pid)
	}
	var q []int
	for _, child := range nodes[0].edges {
		q = append(q, child)
	}
	for head := 0; head < len(q); head++ {
		u := q[head]
		for b, v := range nodes[u].edges {
			f := nodes[u].fail
			for f != 0 {
				if _, ok := nodes[f].edges[b]; ok {
					break
				}
				f = nodes[f].fail
			}
			if tgt, ok := nodes[f].edges[b]; ok {
				nodes[v].fail = tgt
			}
			fl := nodes[v].fail
			if len(nodes[fl].outputs) > 0 {
				nodes[v].dictLink = fl
			} else {
				nodes[v].dictLink = nodes[fl].dictLink
			}
			q = append(q, v)
		}
	}

	seen := make([]bool, len(patterns))
	state := 0
	for _, b := range text {
		for state != 0 {
			if _, ok := nodes[state].edges[b]; ok {
				break
			}
			state = nodes[state].fail
		}
		if nxt, ok := nodes[state].edges[b]; ok {
			state = nxt
		} else {
			state = 0
		}
		curr := state
		if len(nodes[curr].outputs) == 0 {
			curr = nodes[curr].dictLink
		}
		for curr != 0 {
			for _, pid := range nodes[curr].outputs {
				totalMatches++
				if !seen[pid] {
					seen[pid] = true
					uniquePatterns++
				}
			}
			curr = nodes[curr].dictLink
		}
	}
	return totalMatches, uniquePatterns
}

func refOSADistance(a, b string, maxD int) int {
	ra := []rune(a)
	rb := []rune(b)
	n, m := len(ra), len(rb)
	diff := n - m
	if diff < 0 {
		diff = -diff
	}
	if diff > maxD {
		return maxD + 1
	}
	inf := maxD + 1
	prev2 := make([]int, m+1)
	prev1 := make([]int, m+1)
	curr := make([]int, m+1)
	for j := 0; j <= m; j++ {
		prev2[j] = inf
		if j <= maxD {
			prev1[j] = j
		} else {
			prev1[j] = inf
		}
	}
	for i := 1; i <= n; i++ {
		for j := 0; j <= m; j++ {
			curr[j] = inf
		}
		if i <= maxD {
			curr[0] = i
		}
		lo := i - maxD
		if lo < 1 {
			lo = 1
		}
		hi := i + maxD
		if hi > m {
			hi = m
		}
		rowMin := curr[0]
		for j := lo; j <= hi; j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			best := prev1[j] + 1
			if curr[j-1]+1 < best {
				best = curr[j-1] + 1
			}
			if prev1[j-1]+cost < best {
				best = prev1[j-1] + cost
			}
			if i > 1 && j > 1 && ra[i-1] == rb[j-2] && ra[i-2] == rb[j-1] {
				if prev2[j-2]+1 < best {
					best = prev2[j-2] + 1
				}
			}
			curr[j] = best
			if best < rowMin {
				rowMin = best
			}
		}
		if rowMin > maxD {
			return maxD + 1
		}
		prev2, prev1, curr = prev1, curr, prev2
	}
	return prev1[m]
}

func buildStressAC2kPatterns() (pats []string, fileContent []byte) {
	var b bytes.Buffer
	pats = make([]string, 0, 2000)
	// 2,000 overlapping patterns with rich shared prefixes & suffixes!
	for i := 0; i < 1000; i++ {
		p1 := fmt.Sprintf("tok_%03d_end", i)
		p2 := fmt.Sprintf("_%03d_end", i)
		pats = append(pats, p1, p2)
		b.WriteString(p1 + "\n" + p2 + "\n")
	}
	return pats, b.Bytes()
}

func buildStressACCorpus(size int) []byte {
	var b bytes.Buffer
	b.Grow(size + 64)
	i := 0
	for b.Len() < size {
		if i%7 == 0 {
			fmt.Fprintf(&b, "log seq=%04d tok_%03d_end status=ok\n", i, (i*13)%1000)
		} else {
			fmt.Fprintf(&b, "log seq=%04d normal_payload_abcdef_%03d\n", i, i%997)
		}
		i++
	}
	return b.Bytes()[:size]
}

func buildStressWordDict(n int) (dictBytes []byte, wantPrefix string, wantFuzzy string) {
	words := make([]string, 0, n)
	var b bytes.Buffer
	for i := 0; i < n; i++ {
		w := fmt.Sprintf("mod_%d_v%d", i, i%10)
		if i == 1024 {
			w = "mod_1024_x"
		} else if i == 1025 {
			w = "mod_1024_y"
		} else if i == 1026 {
			w = "mod_1024_xy"
		}
		words = append(words, w)
		b.WriteString(w + "\n")
	}
	sort.Strings(words)

	// Expected `prefix --query "mod_1" --top 50`
	var prefBuf strings.Builder
	prefCount := 0
	for _, w := range words {
		if strings.HasPrefix(w, "mod_1") {
			prefBuf.WriteString(w + "\n")
			prefCount++
			if prefCount == 50 {
				break
			}
		}
	}

	// Expected `fuzzy --query "mod_1024_x" --max-dist 2 --top 20`
	type cand struct {
		d int
		w string
	}
	var hits []cand
	for _, w := range words {
		d := refOSADistance("mod_1024_x", w, 2)
		if d <= 2 {
			hits = append(hits, cand{d: d, w: w})
		}
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].d != hits[j].d {
			return hits[i].d < hits[j].d
		}
		return hits[i].w < hits[j].w
	})
	if len(hits) > 20 {
		hits = hits[:20]
	}
	var fuzBuf strings.Builder
	for _, h := range hits {
		fmt.Fprintf(&fuzBuf, "%d\t%s\n", h.d, h.w)
	}
	return b.Bytes(), prefBuf.String(), fuzBuf.String()
}

func buildCases40AhoFuzzy() []TestCase {
	// Chunk-boundary streaming test: place "BOUNDARY_TOKEN" crossing the 65,536-byte boundary!
	chunkText := make([]byte, 70_000)
	for i := range chunkText {
		chunkText[i] = '.'
	}
	copy(chunkText[65530:], "BOUNDARY_TOKEN")

	// Radix Trie dictionary exercising all edge split cases + duplicates + blank lines
	radixDict := strings.Join([]string{
		"romane",
		"romanus",
		"romulus",
		"rubens",
		"ruber",
		"rubicon",
		"rubicundus",
		"",
		"romane", // duplicate -> must deduplicate!
		"roman",  // prefix of existing "romane"/"romanus" edge -> splits!
		"中文前缀a",
		"中文前缀b",
	}, "\n") + "\n"

	// Fuzzy dictionary exercising OSA transpositions, multi-byte UTF-8, OSA("ca","abc")==3, tie-breaking
	fuzzyDict := strings.Join([]string{
		"the",
		"tea",
		"ten",
		"hte",
		"caéf",
		"café",
		"東京",
		"京東",
		"abc",
		"cat",
		"bat",
		"hat",
	}, "\n") + "\n"

	// Gate 2 Stress A: 2,000 patterns streaming across 200 KB vs 2 MB
	acPats, acPatsBytes := buildStressAC2kPatterns()
	acSmallText := buildStressACCorpus(200 * 1024)
	acLargeText := buildStressACCorpus(2 * 1024 * 1024)
	smallM, smallU := refACCount(acPats, acSmallText)
	largeM, largeU := refACCount(acPats, acLargeText)
	wantACSmall := fmt.Sprintf("matches=%d unique_patterns=%d\n", smallM, smallU)
	wantACLarge := fmt.Sprintf("matches=%d unique_patterns=%d\n", largeM, largeU)

	// Gate 2 Stress B: N=2,000 vs 10N=20,000 word Radix prefix + OSA fuzzy (symmetric 2 invocations at both N & 10N!)
	dict2k, pref2kWant, fuz2kWant := buildStressWordDict(2_000)
	dict20k, pref20kWant, fuz20kWant := buildStressWordDict(20_000)
	pref2kSHA := sha256.Sum256([]byte(pref2kWant))
	fuz2kSHA := sha256.Sum256([]byte(fuz2kWant))
	pref20kSHA := sha256.Sum256([]byte(pref20kWant))
	fuz20kSHA := sha256.Sum256([]byte(fuz20kWant))

	verifyRadixAndFuzzy := func(label string, prefLen int, prefSHA [32]byte, fuzLen int, fuzSHA [32]byte) oracle.Oracle {
		return oracle.CustomFunc{
			Label: label,
			Fn: func(act oracle.Actual) oracle.Result {
				if act.ExitCode != 0 || len(act.Stdout) != prefLen || sha256.Sum256(act.Stdout) != prefSHA {
					return oracle.Result{Passed: false, Message: fmt.Sprintf("%s prefix mismatch: exit=%d len=%d/%d", label, act.ExitCode, len(act.Stdout), prefLen)}
				}
				if act.Invoke == nil {
					return oracle.Result{Passed: false, Message: "missing Invoke callback"}
				}
				r, err := act.Invoke([]string{"fuzzy", "--dict", "dict.txt", "--query", "mod_1024_x", "--max-dist", "2", "--top", "20"}, nil)
				if err != nil || r.ExitCode != 0 || len(r.Stdout) != fuzLen || sha256.Sum256(r.Stdout) != fuzSHA {
					return oracle.Result{Passed: false, Message: fmt.Sprintf("%s fuzzy mismatch: exit=%d err=%v len=%d/%d", label, r.ExitCode, err, len(r.Stdout), fuzLen)}
				}
				return oracle.Result{Passed: true, Message: label + " prefix+fuzzy exact"}
			},
		}
	}

	return []TestCase{
		// ---- Gate 1: Smoke ----
		{
			Name:        "aho_corasick_ushers_and_overlap",
			Category:    CategorySmoke,
			Description: "Classic 'ushers' AC example (+ --count-only), overlapping ['a','aa','aaa'] on 'aaaa' (9 matches), and duplicate patterns",
			Argv:        []string{"scan", "--patterns", "ushers.pat"},
			Fixtures: []FixtureFile{
				{RelPath: "ushers.pat", Content: []byte("he\nshe\nhis\nhers\n")},
				{RelPath: "overlap.pat", Content: []byte("a\naa\naaa\n")},
				{RelPath: "dup.pat", Content: []byte("ab\nab\n")},
			},
			Stdin:   []byte("ushers"),
			Timeout: 10 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "ACUshersOverlapDup",
				Fn: func(act oracle.Actual) oracle.Result {
					wantUshers := "1\t4\t1\tshe\n2\t4\t0\the\n2\t6\t3\thers\n"
					if res := (oracle.ExactBytes{Expected: []byte(wantUshers)}).Verify(act); !res.Passed {
						res.Message = "ushers: " + res.Message
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					// --count-only on ushers
					rCnt, err := act.Invoke([]string{"scan", "--patterns", "ushers.pat", "--count-only"}, []byte("ushers"))
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					if res := (oracle.ExactBytes{Expected: []byte("matches=3 unique_patterns=3\n")}).Verify(rCnt); !res.Passed {
						res.Message = "ushers --count-only: " + res.Message
						return res
					}
					// Overlapping ["a","aa","aaa"] on "aaaa" -> 9 matches in exact (end ASC, start ASC, pid ASC) order!
					rOv, err := act.Invoke([]string{"scan", "--patterns", "overlap.pat"}, []byte("aaaa"))
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					wantOv := strings.Join([]string{
						"0\t1\t0\ta",
						"0\t2\t1\taa",
						"1\t2\t0\ta",
						"0\t3\t2\taaa",
						"1\t3\t1\taa",
						"2\t3\t0\ta",
						"1\t4\t2\taaa",
						"2\t4\t1\taa",
						"3\t4\t0\ta",
					}, "\n") + "\n"
					if res := (oracle.ExactBytes{Expected: []byte(wantOv)}).Verify(rOv); !res.Passed {
						res.Message = "overlapping a/aa/aaa: " + res.Message
						return res
					}
					// Duplicate pattern lines preserve both pattern IDs in ascending order!
					rDup, err := act.Invoke([]string{"scan", "--patterns", "dup.pat"}, []byte("xab"))
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					return (oracle.ExactBytes{Expected: []byte("1\t3\t0\tab\n1\t3\t1\tab\n")}).Verify(rDup)
				},
			},
		},

		// ---- Gate 1: Conformance ----
		{
			Name:        "aho_corasick_suffix_chain_and_empty",
			Category:    CategoryConformance,
			Description: "Deep nested suffix chain (abcde..e), UTF-8 byte offsets, empty 0-pattern file, and match spanning 64 KB streaming chunk boundary",
			Argv:        []string{"scan", "--patterns", "chain.pat"},
			Fixtures: []FixtureFile{
				{RelPath: "chain.pat", Content: []byte("abcde\nbcde\ncde\nde\ne\n")},
				{RelPath: "utf8.pat", Content: []byte("世界\n界!\n")},
				{RelPath: "empty.pat", Content: []byte{}},
				{RelPath: "chunk.pat", Content: []byte("BOUNDARY_TOKEN\n")},
			},
			Stdin:   []byte("abcde"),
			Timeout: 10 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "ACSuffixChainUTF8Chunk",
				Fn: func(act oracle.Actual) oracle.Result {
					wantChain := "0\t5\t0\tabcde\n1\t5\t1\tbcde\n2\t5\t2\tcde\n3\t5\t3\tde\n4\t5\t4\te\n"
					if res := (oracle.ExactBytes{Expected: []byte(wantChain)}).Verify(act); !res.Passed {
						res.Message = "suffix chain: " + res.Message
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					// UTF-8 byte offsets: "你好世界!" -> 你(0..3) 好(3..6) 世(6..9) 界(9..12) !(12..13)
					rUTF8, err := act.Invoke([]string{"scan", "--patterns", "utf8.pat"}, []byte("你好世界!"))
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					if res := (oracle.ExactBytes{Expected: []byte("6\t12\t0\t世界\n9\t13\t1\t界!\n")}).Verify(rUTF8); !res.Passed {
						res.Message = "UTF-8 byte offsets: " + res.Message
						return res
					}
					// Empty 0-pattern file -> 0 matches, exit 0
					rEmpty, err := act.Invoke([]string{"scan", "--patterns", "empty.pat", "--count-only"}, []byte("anything"))
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					if res := (oracle.ExactBytes{Expected: []byte("matches=0 unique_patterns=0\n")}).Verify(rEmpty); !res.Passed {
						res.Message = "empty pattern file: " + res.Message
						return res
					}
					// Match crossing 65,536-byte streaming chunk boundary (offset 65530..65544)
					rChunk, err := act.Invoke([]string{"scan", "--patterns", "chunk.pat"}, chunkText)
					if err != nil {
						return oracle.Result{Passed: false, Message: err.Error()}
					}
					return (oracle.ExactBytes{Expected: []byte("65530\t65544\t0\tBOUNDARY_TOKEN\n")}).Verify(rChunk)
				},
			},
		},
		{
			Name:        "radix_trie_prefix_and_edge_splits",
			Category:    CategoryConformance,
			Description: "Compressed Radix Trie edge splits, deduplication, empty query, --top 0 (all), --top 3 truncation, UTF-8 ordering, and non-match",
			Argv:        []string{"prefix", "--dict", "words.txt", "--query", "rom", "--top", "0"},
			Fixtures:    []FixtureFile{{RelPath: "words.txt", Content: []byte(radixDict)}},
			Timeout:     10 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "RadixTrieEdgeSplits",
				Fn: func(act oracle.Actual) oracle.Result {
					wantRom := "roman\nromane\nromanus\nromulus\n"
					if res := (oracle.ExactBytes{Expected: []byte(wantRom)}).Verify(act); !res.Passed {
						res.Message = "prefix rom: " + res.Message
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					checks := []struct {
						label string
						argv  []string
						want  string
					}{
						{"top3_rub", []string{"prefix", "--dict", "words.txt", "--query", "rub", "--top", "3"}, "rubens\nruber\nrubicon\n"},
						{"utf8_prefix", []string{"prefix", "--dict", "words.txt", "--query", "中文前缀"}, "中文前缀a\n中文前缀b\n"},
						{"empty_query_top3", []string{"prefix", "--dict", "words.txt", "--query", "", "--top", "3"}, "roman\nromane\nromanus\n"},
						{"no_match", []string{"prefix", "--dict", "words.txt", "--query", "zzz"}, ""},
					}
					for _, c := range checks {
						r, err := act.Invoke(c.argv, nil)
						if err != nil {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("%s invoke: %v", c.label, err)}
						}
						if res := (oracle.ExactBytes{Expected: []byte(c.want)}).Verify(r); !res.Passed {
							res.Message = fmt.Sprintf("%s: %s", c.label, res.Message)
							return res
						}
					}
					return oracle.Result{Passed: true, Message: "Radix Trie edge splits, dedup, UTF-8 & top-K verified"}
				},
			},
		},
		{
			Name:        "fuzzy_osa_unicode_and_transposition",
			Category:    CategoryConformance,
			Description: "OSA transposition cost 1 (hte->the, café->caéf, 東京->京東), OSA('ca','abc')==3 excluded at --max-dist 2, tie-break (dist ASC, word ASC), --max-dist 0",
			Argv:        []string{"fuzzy", "--dict", "dict.txt", "--query", "hte", "--max-dist", "1", "--top", "0"},
			Fixtures:    []FixtureFile{{RelPath: "dict.txt", Content: []byte(fuzzyDict)}},
			Timeout:     10 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "FuzzyOSAUnicode",
				Fn: func(act oracle.Actual) oracle.Result {
					// "hte" exact (0), "the" transposition (1)
					if res := (oracle.ExactBytes{Expected: []byte("0\thte\n1\tthe\n")}).Verify(act); !res.Passed {
						res.Message = "hte dist<=1: " + res.Message
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					checks := []struct {
						label string
						argv  []string
						want  string
					}{
						{"utf8_cafe_transpose", []string{"fuzzy", "--dict", "dict.txt", "--query", "café", "--max-dist", "1"}, "0\tcafé\n1\tcaéf\n"},
						{"utf8_cjk_transpose", []string{"fuzzy", "--dict", "dict.txt", "--query", "東京", "--max-dist", "1"}, "0\t東京\n1\t京東\n"},
						// OSA("ca", "abc") == 3 (NOT 2 like true Damerau-Levenshtein!), while cat=1 and bat/café/caéf/hat/tea/京東/東京=2 in UTF-8 byte order
						{"osa_vs_dl_and_ties", []string{"fuzzy", "--dict", "dict.txt", "--query", "ca", "--max-dist", "2", "--top", "0"}, "1\tcat\n2\tbat\n2\tcafé\n2\tcaéf\n2\that\n2\ttea\n2\t京東\n2\t東京\n"},
						{"max_dist_0_exact", []string{"fuzzy", "--dict", "dict.txt", "--query", "ten", "--max-dist", "0"}, "0\tten\n"},
					}
					for _, c := range checks {
						r, err := act.Invoke(c.argv, nil)
						if err != nil {
							return oracle.Result{Passed: false, Message: fmt.Sprintf("%s invoke: %v", c.label, err)}
						}
						if res := (oracle.ExactBytes{Expected: []byte(c.want)}).Verify(r); !res.Passed {
							res.Message = fmt.Sprintf("%s: %s", c.label, res.Message)
							return res
						}
					}
					return oracle.Result{Passed: true, Message: "OSA transpositions, UTF-8 scalars, and tie-breaking verified"}
				},
			},
		},

		// ---- Gate 1: Adversarial ----
		{
			Name:        "blank_pattern_utf8_and_cli_errors",
			Category:    CategoryAdversarial,
			Description: "Rejects blank pattern line in --patterns, invalid UTF-8 in prefix/fuzzy, missing files (exit 1) and invalid --max-dist/--top/missing flags (exit 2)",
			Argv:        []string{"scan", "--patterns", "blank.pat"},
			Fixtures: []FixtureFile{
				{RelPath: "blank.pat", Content: []byte("abc\n\ndef\n")},
				{RelPath: "badutf8.txt", Content: []byte{0xFF, 0xFE, '\n'}},
				{RelPath: "ok.txt", Content: []byte("ok\n")},
			},
			Stdin:   []byte("abcdef"),
			Timeout: 10 * time.Second,
			Oracle: oracle.CustomFunc{
				Label: "BlankPatternUTF8CLI",
				Fn: func(act oracle.Actual) oracle.Result {
					reject1 := oracle.ExitAndNonEmptyStderr{WantExit: 1}
					reject2 := oracle.ExitAndNonEmptyStderr{WantExit: 2}
					if res := reject1.Verify(act); !res.Passed {
						res.Message = "blank pattern line: " + res.Message
						return res
					}
					if act.Invoke == nil {
						return oracle.Result{Passed: false, Message: "missing Invoke callback"}
					}
					bad1 := [][]string{
						{"prefix", "--dict", "badutf8.txt", "--query", "a"},
						{"fuzzy", "--dict", "badutf8.txt", "--query", "a"},
						{"scan", "--patterns", "missing.pat"},
						{"prefix", "--dict", "missing.txt", "--query", "a"},
					}
					for _, argv := range bad1 {
						r, err := act.Invoke(argv, nil)
						if err != nil {
							return oracle.Result{Passed: false, Message: err.Error()}
						}
						if res := reject1.Verify(r); !res.Passed {
							res.Message = fmt.Sprintf("argv=%v: %s", argv, res.Message)
							return res
						}
					}
					bad2 := [][]string{
						{"fuzzy", "--dict", "ok.txt", "--query", "a", "--max-dist", "5"},
						{"fuzzy", "--dict", "ok.txt", "--query", "a", "--max-dist", "-1"},
						{"prefix", "--dict", "ok.txt", "--query", "a", "--top", "-1"},
						{"scan"},
						{"bogus"},
					}
					for _, argv := range bad2 {
						r, err := act.Invoke(argv, nil)
						if err != nil {
							return oracle.Result{Passed: false, Message: err.Error()}
						}
						if res := reject2.Verify(r); !res.Passed {
							res.Message = fmt.Sprintf("argv=%v: %s", argv, res.Message)
							return res
						}
					}
					return oracle.Result{Passed: true, Message: "all 10 blank-pattern, UTF-8, file, and CLI errors rejected"}
				},
			},
		},

		// ---- Gate 2: Stress ----
		{
			Name:        "stress_aho_corasick_2k_patterns_2mb",
			Category:    CategoryStress,
			Description: "Single-pass streaming Aho-Corasick with 2,000 overlapping patterns over N=200 KB vs 10N=2 MB (exact matches/unique counts, PeakRSS <= M_base + 48 MiB, ratio <= 25)",
			Argv:        []string{"scan", "--patterns", "pats2k.txt", "--count-only"},
			Fixtures:    []FixtureFile{{RelPath: "pats2k.txt", Content: acPatsBytes}},
			StdinGen:    func(w io.Writer) error { _, err := w.Write(acLargeText); return err },
			Timeout:     30 * time.Second,
			Oracle:      oracle.ExactBytes{Expected: []byte(wantACLarge)},
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 48 << 20,
				Scaling: &ScalingSpec{
					SmallArgv:     []string{"scan", "--patterns", "pats2k.txt", "--count-only"},
					SmallFixtures: []FixtureFile{{RelPath: "pats2k.txt", Content: acPatsBytes}},
					SmallStdinGen: func(w io.Writer) error { _, err := w.Write(acSmallText); return err },
					SmallTimeout:  15 * time.Second,
					SmallOracle:   oracle.ExactBytes{Expected: []byte(wantACSmall)},
					MaxRatio:      25.0,
				},
			},
		},
		{
			Name:        "stress_radix_and_fuzzy_20k_words",
			Category:    CategoryStress,
			Description: "Radix Trie prefix + OSA fuzzy search scaling over N=2,000 vs 10N=20,000 words (exact SHA-256, PeakRSS <= M_base + 48 MiB, ratio <= 25)",
			Argv:        []string{"prefix", "--dict", "dict.txt", "--query", "mod_1", "--top", "50"},
			Fixtures:    []FixtureFile{{RelPath: "dict.txt", Content: dict20k}},
			Timeout:     30 * time.Second,
			Oracle:      verifyRadixAndFuzzy("Dict20k", len(pref20kWant), pref20kSHA, len(fuz20kWant), fuz20kSHA),
			Stress: &StressSpec{
				MaxWorkingRSSBytes: 48 << 20,
				Scaling: &ScalingSpec{
					SmallArgv:     []string{"prefix", "--dict", "dict.txt", "--query", "mod_1", "--top", "50"},
					SmallFixtures: []FixtureFile{{RelPath: "dict.txt", Content: dict2k}},
					SmallTimeout:  15 * time.Second,
					SmallOracle:   verifyRadixAndFuzzy("Dict2k", len(pref2kWant), pref2kSHA, len(fuz2kWant), fuz2kSHA),
					MaxRatio:      25.0,
				},
			},
		},
	}
}
