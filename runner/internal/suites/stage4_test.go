package suites

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestStage4SuitesStructuralIntegrity(t *testing.T) {
	all := DefaultRegistry().All()
	if len(all) != 40 {
		t.Fatalf("DefaultRegistry has %d suites, want 40 (#01-#40)", len(all))
	}

	stage4, err := DefaultRegistry().Select("31-40")
	if err != nil || len(stage4) != 10 {
		t.Fatalf("Select(31-40) = (%d, %v), want 10", len(stage4), err)
	}

	wantSlugs := []string{
		"glob-match",
		"thompson-re",
		"commonmark",
		"jsonpath-eval",
		"myers-diff",
		"chrono-tz",
		"doc-fmt",
		"depgraph",
		"peg-parse",
		"aho-fuzzy",
	}

	totalG1, totalG2 := 0, 0
	for i, s := range stage4 {
		wantID := 31 + i
		if s.ID != wantID {
			t.Fatalf("suite[%d].ID = %d, want %d", i, s.ID, wantID)
		}
		if s.Slug != wantSlugs[i] {
			t.Fatalf("suite #%02d slug = %q, want %q", s.ID, s.Slug, wantSlugs[i])
		}
		if s.Stage != 4 {
			t.Fatalf("suite #%02d stage = %d, want 4", s.ID, s.Stage)
		}
		wantTier := "L1"
		if s.ID == 36 {
			wantTier = "L2"
		}
		if s.HostTier != wantTier {
			t.Fatalf("suite #%02d host tier = %q, want %q", s.ID, s.HostTier, wantTier)
		}
		if len(s.DesignPressures) == 0 {
			t.Fatalf("suite #%02d missing DesignPressures", s.ID)
		}
		for _, dep := range s.Reuses {
			if dep >= s.ID || dep < 1 {
				t.Fatalf("suite #%02d has invalid forward/self dependency #%02d", s.ID, dep)
			}
		}
		if s.Cases == nil {
			t.Fatalf("suite #%02d has nil Cases func", s.ID)
		}

		cases := s.Cases()
		if len(cases) == 0 {
			t.Fatalf("suite #%02d returned 0 test cases", s.ID)
		}

		seenNames := make(map[string]bool)
		gate1Count, gate2Count := 0, 0
		for _, tc := range cases {
			if tc.Name == "" {
				t.Fatalf("suite #%02d has unnamed test case", s.ID)
			}
			if seenNames[tc.Name] {
				t.Fatalf("suite #%02d has duplicate test case name %q", s.ID, tc.Name)
			}
			seenNames[tc.Name] = true

			if tc.Category.Gate() == 1 {
				gate1Count++
			} else {
				gate2Count++
			}
			if tc.Oracle == nil && tc.StdoutConsumer == nil {
				t.Fatalf("suite #%02d/%s has neither Oracle nor StdoutConsumer", s.ID, tc.Name)
			}

			// Guard Windows CreateProcessW 32,767-char command-line limit.
			argvLen := len(strings.Join(tc.Argv, " "))
			if argvLen > 26000 {
				t.Fatalf("suite #%02d/%s argv length %d exceeds safe Windows command-line budget (26000)", s.ID, tc.Name, argvLen)
			}
			if tc.Stress != nil && tc.Stress.Scaling != nil {
				smallLen := len(strings.Join(tc.Stress.Scaling.SmallArgv, " "))
				if smallLen > 26000 {
					t.Fatalf("suite #%02d/%s small argv length %d exceeds safe Windows command-line budget (26000)", s.ID, tc.Name, smallLen)
				}
			}
		}
		if gate1Count == 0 {
			t.Fatalf("suite #%02d has 0 Gate 1 cases", s.ID)
		}
		if gate2Count == 0 {
			t.Fatalf("suite #%02d has 0 Gate 2 stress cases", s.ID)
		}
		totalG1 += gate1Count
		totalG2 += gate2Count
		t.Logf("#%02d %-14s tier=%s gate1=%2d gate2=%d total=%2d",
			s.ID, s.Slug, s.HostTier, gate1Count, gate2Count, len(cases))
	}
	t.Logf("Stage 4 totals: gate1=%d gate2=%d total=%d", totalG1, totalG2, totalG1+totalG2)

	// Verify hyphenated Stage 4 slugs resolve cleanly without range misparsing.
	sel, err := DefaultRegistry().Select("glob-match,thompson-re,jsonpath-eval,myers-diff,chrono-tz,doc-fmt,peg-parse,aho-fuzzy")
	if err != nil || len(sel) != 8 {
		t.Fatalf("Select hyphenated Stage 4 slugs = (%d, %v), want 8", len(sel), err)
	}
}

// TestStage4ReferenceHelpersSelfCheck cross-validates runner-side reference helpers and crafted fixtures
// (#31 gitignore, #34 JSONPath escaping, #36 RFC 9636 TZif v2/v3 binaries & exact calendar/DST/epoch math,
// #37 Wadler-Lindig reference renderer, and #40 Aho-Corasick / OSA edit distance).
func TestStage4ReferenceHelpersSelfCheck(t *testing.T) {
	// 1. #31 refCompileGitignore / refEvalGitignorePath on anchoring & parent-dir-ignored semantics
	rules, err := refCompileGitignore("*.log\n!important.log\n/root.txt\nbuild/\n!build/keep.txt\nlogs/*\n!logs/keep.txt\n")
	if err != nil {
		t.Fatalf("refCompileGitignore: %v", err)
	}
	gitChecks := []struct {
		path string
		want bool
	}{
		{"a/b.log", true},
		{"a/important.log", false},
		{"root.txt", true},
		{"sub/root.txt", false},
		{"build", false},            // build/ is dir-only, file "build" not ignored
		{"build/", true},            // directory "build/" is ignored
		{"build/keep.txt", true},    // Parent-Directory-Ignored invariant: cannot re-include under ignored build/!
		{"logs/app.txt", true},      // logs/* ignores children, NOT logs/ directory itself
		{"logs/keep.txt", false},    // so !logs/keep.txt CAN re-include!
	}
	for _, c := range gitChecks {
		if got := refEvalGitignorePath(rules, c.path); got != c.want {
			t.Fatalf("#31 refEvalGitignorePath(%q) = %v, want %v", c.path, got, c.want)
		}
	}

	// 2. #34 RFC 9535 normalized path JSON escaping parses cleanly as valid JSON
	var normPaths []string
	rawNorm := `["$['a\\'b']","$['c\\\\d']","$['e\\nf']","$['中文']"]`
	if err := json.Unmarshal([]byte(rawNorm), &normPaths); err != nil {
		t.Fatalf("#34 rawNorm JSON unmarshal failed: %v", err)
	}
	wantNorm := []string{`$['a\'b']`, `$['c\\d']`, `$['e\nf']`, `$['中文']`}
	for i := range wantNorm {
		if normPaths[i] != wantNorm[i] {
			t.Fatalf("#34 normPaths[%d] = %q, want %q", i, normPaths[i], wantNorm[i])
		}
	}

	// 3. #36 Cross-validate ALL embedded RFC 9636 TZif v2/v3 binaries against Go stdlib time.LoadLocationFromTZData
	nyTZ, utcTZ, lhTZ, kolTZ, v3TZ := buildEmbeddedTZifFixtures()
	tzChecks := []struct {
		name string
		data []byte
	}{
		{"America/New_York", nyTZ},
		{"UTC", utcTZ},
		{"Australia/Lord_Howe", lhTZ},
		{"Asia/Kolkata", kolTZ},
		{"Synthetic/V3_ExtHour", v3TZ},
		{"Synthetic/500", buildSyntheticLargeTZif(500)},
		{"Synthetic/5000", buildSyntheticLargeTZif(5000)},
	}
	locs := make(map[string]*time.Location, len(tzChecks))
	for _, tc := range tzChecks {
		loc, err := time.LoadLocationFromTZData(tc.name, tc.data)
		if err != nil {
			t.Fatalf("#36 Go time.LoadLocationFromTZData(%s) failed: %v", tc.name, err)
		}
		locs[tc.name] = loc
	}

	// Verify exact epoch & zone conversions used in s36_chrono_tz.go against Go time!
	epochChecks := []struct {
		label     string
		locName   string
		epoch     int64
		wantRFC   string
		wantOff   int
		wantAbbr  string
	}{
		{"neg_utc", "UTC", -1, "1969-12-31T23:59:59+00:00", 0, "UTC"},
		{"neg_ny", "America/New_York", -1, "1969-12-31T18:59:59-05:00", -18000, "EST"},
		{"kolkata", "Asia/Kolkata", 1718445600, "2024-06-15T15:30:00+05:30", 19800, "IST"},
		{"ny_2100", "America/New_York", 4118400000, "2100-07-04T12:00:00-04:00", -14400, "EDT"},
		{"v3_before", "Synthetic/V3_ExtHour", 1711670399, "2024-03-29T01:59:59+02:00", 7200, "IST"},
		{"v3_after", "Synthetic/V3_ExtHour", 1711670400, "2024-03-29T03:00:00+03:00", 10800, "IDT"},
		{"ny_gap_shift", "America/New_York", 1710055800, "2024-03-10T03:30:00-04:00", -14400, "EDT"},
		{"ny_fold_early", "America/New_York", 1730611800, "2024-11-03T01:30:00-04:00", -14400, "EDT"},
		{"ny_fold_late", "America/New_York", 1730615400, "2024-11-03T01:30:00-05:00", -18000, "EST"},
		{"lh_gap_shift", "Australia/Lord_Howe", 1728143100, "2024-10-06T02:45:00+11:00", 39600, "+11"},
	}
	for _, c := range epochChecks {
		tm := time.Unix(c.epoch, 0).In(locs[c.locName])
		gotAbbr, gotOff := tm.Zone()
		gotRFC := tm.Format("2006-01-02T15:04:05-07:00")
		if gotRFC != c.wantRFC || gotOff != c.wantOff || gotAbbr != c.wantAbbr {
			t.Fatalf("#36 %s: got (%s, off=%d, abbr=%q), want (%s, off=%d, abbr=%q)",
				c.label, gotRFC, gotOff, gotAbbr, c.wantRFC, c.wantOff, c.wantAbbr)
		}
	}

	// Verify exact Hinnant calendar math, ISO week dates, diff_days, added_date, and --now-ms in s36_chrono_tz.go
	type calExpect struct {
		y, m, d   int
		epochDays int64
		doy       int
		isoWday   int
		isoY      int
		isoW      int
	}
	calChecks := []calExpect{
		{2024, 2, 29, 19782, 60, 4, 2024, 9},
		{1969, 12, 31, -1, 365, 3, 1970, 1},
		{1970, 1, 1, 0, 1, 4, 1970, 1},
		{2000, 2, 29, 11016, 60, 2, 2000, 9},
		{2019, 12, 30, 18260, 364, 1, 2020, 1},
		{2021, 1, 1, 18628, 1, 5, 2020, 53},
	}
	for _, c := range calChecks {
		dt := time.Date(c.y, time.Month(c.m), c.d, 0, 0, 0, 0, time.UTC)
		gotDays := dt.Unix() / 86400
		if dt.Unix() < 0 && dt.Unix()%86400 != 0 {
			gotDays--
		}
		gotWday := int(dt.Weekday())
		if gotWday == 0 {
			gotWday = 7
		}
		gotIY, gotIW := dt.ISOWeek()
		if gotDays != c.epochDays || dt.YearDay() != c.doy || gotWday != c.isoWday || gotIY != c.isoY || gotIW != c.isoW {
			t.Fatalf("#36 calendar %04d-%02d-%02d: got (days=%d doy=%d wd=%d iso=%d-W%02d), want (days=%d doy=%d wd=%d iso=%d-W%02d)",
				c.y, c.m, c.d, gotDays, dt.YearDay(), gotWday, gotIY, gotIW,
				c.epochDays, c.doy, c.isoWday, c.isoY, c.isoW)
		}
	}
	// Verify diff_days(2024-02-29, 2104-02-29) == 29219 & add_days(2024-02-29, -60) == 2023-12-31
	d2024 := time.Date(2024, 2, 29, 0, 0, 0, 0, time.UTC)
	d2104 := time.Date(2104, 2, 29, 0, 0, 0, 0, time.UTC)
	if diff := (d2104.Unix() - d2024.Unix()) / 86400; diff != 29219 {
		t.Fatalf("#36 diff_days(2024-02-29, 2104-02-29) = %d, want 29219", diff)
	}
	if added := d2024.AddDate(0, 0, -60).Format("2006-01-02"); added != "2023-12-31" {
		t.Fatalf("#36 2024-02-29 - 60d = %s, want 2023-12-31", added)
	}
	if got := time.UnixMilli(1704585600000).UTC().Format(time.RFC3339); got != "2024-01-07T00:00:00Z" {
		t.Fatalf("#36 now-ms 1704585600000 = %s, want 2024-01-07T00:00:00Z", got)
	}
	// Verify expectedLeapDayCronLines skips 2100 and 2200!
	leapLines := strings.Split(strings.TrimSuffix(expectedLeapDayCronLines(50), "\n"), "\n")
	if len(leapLines) != 50 {
		t.Fatalf("#36 leapLines len = %d, want 50", len(leapLines))
	}
	for _, l := range leapLines {
		if strings.HasPrefix(l, "2100-") || strings.HasPrefix(l, "2200-") {
			t.Fatalf("#36 leapLines erroneously included non-leap century year: %s", l)
		}
	}

	// 4. #37 refPrettyRender & refVisualWidth sanity check
	if w := refVisualWidth("日本語 e\u0301ab"); w != 10 {
		t.Fatalf("#37 refVisualWidth(CJK+combining) = %d, want 10", w)
	}
	_, nested500Want := buildNestedGroupStressIR(500)
	if !strings.Contains(nested500Want, "\n") || !strings.HasSuffix(nested500Want, " x END") {
		t.Fatalf("#37 nested500Want unexpected shape: len=%d suffix=%q", len(nested500Want), nested500Want[len(nested500Want)-15:])
	}

	// 5. #40 refACCount & refOSADistance sanity check against SPEC worked vectors
	if m, u := refACCount([]string{"he", "she", "his", "hers"}, []byte("ushers")); m != 3 || u != 3 {
		t.Fatalf("#40 refACCount(ushers) = (%d, %d), want (3, 3)", m, u)
	}
	if m, u := refACCount([]string{"a", "aa", "aaa"}, []byte("aaaa")); m != 9 || u != 3 {
		t.Fatalf("#40 refACCount(aaaa) = (%d, %d), want (9, 3)", m, u)
	}
	if d := refOSADistance("ca", "abc", 3); d != 3 {
		t.Fatalf("#40 refOSADistance(ca, abc) = %d, want 3 (OSA != unrestricted DL 2)", d)
	}
	if d := refOSADistance("café", "caéf", 2); d != 1 {
		t.Fatalf("#40 refOSADistance(café, caéf) = %d, want 1", d)
	}
	// Cross-check all fuzzyDict distances for query "ca" (max-dist 2)
	fuzzyDictWords := []string{"the", "tea", "ten", "hte", "caéf", "café", "東京", "京東", "abc", "cat", "bat", "hat"}
	wantCAHits := map[string]int{"cat": 1, "bat": 2, "café": 2, "caéf": 2, "hat": 2, "tea": 2, "京東": 2, "東京": 2}
	for _, w := range fuzzyDictWords {
		d := refOSADistance("ca", w, 2)
		wantD, ok := wantCAHits[w]
		if ok && d != wantD {
			t.Fatalf("#40 refOSADistance(ca, %q, 2) = %d, want %d", w, d, wantD)
		}
		if !ok && d <= 2 {
			t.Fatalf("#40 refOSADistance(ca, %q, 2) = %d, want >2", w, d)
		}
	}
}

// TestStage4StressVerifiersRejectBogusOutputs proves every custom Stage 4 stress verifier
// accepts valid exact outputs and strictly rejects truncated, mutated, wrong-type,
// non-minimal, and trailing-garbage outputs.
func TestStage4StressVerifiersRejectBogusOutputs(t *testing.T) {
	// 1. #31 verifyGitignoreStream
	rules, err := refCompileGitignore(buildStressGitignoreRules())
	if err != nil {
		t.Fatalf("refCompileGitignore: %v", err)
	}
	const n31 = 50
	var cand31 bytes.Buffer
	_ = writeStressGitignoreCandidates(&cand31, n31)
	var valid31 bytes.Buffer
	sc := bufio.NewScanner(&cand31)
	for sc.Scan() {
		line := sc.Text()
		status := "KEPT"
		if refEvalGitignorePath(rules, line) {
			status = "IGNORED"
		}
		valid31.WriteString(status + "\t" + line + "\n")
	}
	v31 := verifyGitignoreStream(rules, n31)
	if err := v31(bytes.NewReader(valid31.Bytes())); err != nil {
		t.Fatalf("#31 verifyGitignoreStream rejected valid output: %v", err)
	}
	if err := v31(bytes.NewReader(valid31.Bytes()[:valid31.Len()-10])); err == nil {
		t.Fatal("#31 verifyGitignoreStream accepted truncated output!")
	}
	mut31 := strings.Replace(valid31.String(), "IGNORED\t", "KEPT\t", 1)
	if err := v31(strings.NewReader(mut31)); err == nil {
		t.Fatal("#31 verifyGitignoreStream accepted flipped verdict!")
	}
	if err := v31(strings.NewReader(valid31.String() + "KEPT\textra\n")); err == nil {
		t.Fatal("#31 verifyGitignoreStream accepted trailing line!")
	}

	// 2. #32 verifyStressGrepStream
	const n32 = 50
	var valid32 bytes.Buffer
	for i := 0; i < n32; i++ {
		if i%5 == 0 {
			fmt.Fprintf(&valid32, "2026-12-15T10:00:%02dZ ERROR  [auth_svc_%02d]: token expired for user_%06d\n", i%60, i%16, i)
		} else if i%5 == 2 {
			fmt.Fprintf(&valid32, "2026-12-15T10:00:%02dZ WARN   [db_pool_%02d]: slow query duration=%dms table=events\n", i%60, i%16, 100+(i%900))
		}
	}
	v32 := verifyStressGrepStream(n32)
	if err := v32(bytes.NewReader(valid32.Bytes())); err != nil {
		t.Fatalf("#32 verifyStressGrepStream rejected valid output: %v", err)
	}
	mut32 := append([]byte(nil), valid32.Bytes()...)
	mut32[len(mut32)/2] ^= 0x01
	if err := v32(bytes.NewReader(mut32)); err == nil {
		t.Fatal("#32 verifyStressGrepStream accepted mid-stream byte mutation!")
	}
	if err := v32(bytes.NewReader(valid32.Bytes()[:len(valid32.Bytes())-1])); err == nil {
		t.Fatal("#32 verifyStressGrepStream accepted truncated output!")
	}

	// 3. #33 verifyStressMarkdownHTML
	const n33 = 10
	var valid33 bytes.Buffer
	for i := 0; i < n33; i++ {
		fmt.Fprintf(&valid33, "<h2>Section %d</h2>\n<p>Paragraph with <em>emph %d</em>, <strong>strong</strong>, and <code>code_%d</code> plus <a href=\"https://example.com/%d\">link</a>.</p>\n<ul>\n<li>item A%d</li>\n<li>item B%d</li>\n</ul>\n", i, i, i, i, i, i)
	}
	v33 := verifyStressMarkdownHTML(n33)
	if err := v33(bytes.NewReader(valid33.Bytes())); err != nil {
		t.Fatalf("#33 verifyStressMarkdownHTML rejected valid output: %v", err)
	}
	mut33 := strings.Replace(valid33.String(), "<em>emph 5</em>", "<i>emph 5</i>", 1)
	if err := v33(strings.NewReader(mut33)); err == nil {
		t.Fatal("#33 verifyStressMarkdownHTML accepted corrupted HTML tag!")
	}
	if err := v33(strings.NewReader(valid33.String() + "\n")); err == nil {
		t.Fatal("#33 verifyStressMarkdownHTML accepted trailing extra newline!")
	}

	// 4. #34 verifyJSONPathIntArrayStream
	ids34 := expectedStressJSONPathIDs(200)
	if len(ids34) == 0 {
		t.Fatal("#34 expectedStressJSONPathIDs(200) unexpectedly empty")
	}
	valid34, _ := json.Marshal(ids34)
	v34 := verifyJSONPathIntArrayStream(ids34)
	if err := v34(bytes.NewReader(valid34)); err != nil {
		t.Fatalf("#34 verifyJSONPathIntArrayStream rejected valid output: %v", err)
	}
	// Truncated array
	trunc34, _ := json.Marshal(ids34[:len(ids34)-1])
	if err := v34(bytes.NewReader(trunc34)); err == nil {
		t.Fatal("#34 verifyJSONPathIntArrayStream accepted truncated array!")
	}
	// Mid-stream mutated element
	badIDs := append([]int(nil), ids34...)
	badIDs[len(badIDs)/2] += 1
	mut34, _ := json.Marshal(badIDs)
	if err := v34(bytes.NewReader(mut34)); err == nil {
		t.Fatal("#34 verifyJSONPathIntArrayStream accepted mutated element!")
	}
	// Wrong type (string instead of int)
	wrongType34 := strings.Replace(string(valid34), fmt.Sprintf("%d", ids34[0]), fmt.Sprintf("%q", fmt.Sprintf("%d", ids34[0])), 1)
	if err := v34(strings.NewReader(wrongType34)); err == nil {
		t.Fatal("#34 verifyJSONPathIntArrayStream accepted string element!")
	}
	// Trailing garbage token
	if err := v34(strings.NewReader(string(valid34) + " 123\n")); err == nil {
		t.Fatal("#34 verifyJSONPathIntArrayStream accepted trailing token!")
	}

	// 5. #35 verifyUnifiedDiffStructure
	_, _, validDiff := buildLowEditPair(200, 3)
	if err := verifyUnifiedDiffStructure(validDiff, "a.txt", "b.txt", 4); err != nil {
		t.Fatalf("#35 verifyUnifiedDiffStructure rejected valid diff: %v", err)
	}
	// Wrong header
	if err := verifyUnifiedDiffStructure(bytes.Replace(validDiff, []byte("--- a.txt"), []byte("--- x.txt"), 1), "a.txt", "b.txt", 4); err == nil {
		t.Fatal("#35 verifyUnifiedDiffStructure accepted wrong header!")
	}
	// Non-minimal edit budget exceeded (maxEditLines=2 when 4 edit lines exist)
	if err := verifyUnifiedDiffStructure(validDiff, "a.txt", "b.txt", 2); err == nil {
		t.Fatal("#35 verifyUnifiedDiffStructure accepted edit count exceeding maxEditLines!")
	}
	// Corrupted hunk line count
	badHunk := bytes.Replace(validDiff, []byte(",7 @@"), []byte(",99 @@"), 1)
	if err := verifyUnifiedDiffStructure(badHunk, "a.txt", "b.txt", 100); err == nil {
		t.Fatal("#35 verifyUnifiedDiffStructure accepted mismatched hunk counts!")
	}

	// 6. #38 verifySingletonSCCs / verifyLinearTopoOrder / verifyLinearCriticalPath
	const n38 = 5
	nodes38 := make([]string, n38)
	sccs38 := make([][]string, n38)
	for i := 0; i < n38; i++ {
		nodes38[i] = fmt.Sprintf("n%05d", i)
		sccs38[i] = []string{nodes38[i]}
	}
	sccValid, _ := json.Marshal(map[string]any{"sccs": sccs38, "cyclic_count": 0, "is_dag": true})
	if err := verifySingletonSCCs(sccValid, n38); err != nil {
		t.Fatalf("#38 verifySingletonSCCs rejected valid output: %v", err)
	}
	sccBadOrder := bytes.Replace(sccValid, []byte(`["n00001"],["n00002"]`), []byte(`["n00002"],["n00001"]`), 1)
	if err := verifySingletonSCCs(sccBadOrder, n38); err == nil {
		t.Fatal("#38 verifySingletonSCCs accepted misordered SCCs!")
	}
	topoValid, _ := json.Marshal(map[string]any{"is_dag": true, "order": nodes38})
	if err := verifyLinearTopoOrder(topoValid, n38); err != nil {
		t.Fatalf("#38 verifyLinearTopoOrder rejected valid output: %v", err)
	}
	if err := verifyLinearTopoOrder(bytes.Replace(topoValid, []byte(`"n00003"`), []byte(`"n00004"`), 1), n38); err == nil {
		t.Fatal("#38 verifyLinearTopoOrder accepted mutated node!")
	}
	cpValid, _ := json.Marshal(map[string]any{"total_weight": 15, "path": nodes38})
	if err := verifyLinearCriticalPath(cpValid, n38, 15); err != nil {
		t.Fatalf("#38 verifyLinearCriticalPath rejected valid output: %v", err)
	}
	if err := verifyLinearCriticalPath(cpValid, n38, 16); err == nil {
		t.Fatal("#38 verifyLinearCriticalPath accepted wrong total_weight!")
	}

	// 7. #39 verifyPEGListAST
	in39, texts39, starts39, ends39 := buildPEGListInput(5)
	children := make([]pegASTNode, len(texts39))
	for i := range texts39 {
		children[i] = pegASTNode{Rule: "Item", Start: starts39[i], End: ends39[i], Text: texts39[i], Children: []pegASTNode{}}
	}
	astValid, _ := json.Marshal(pegASTNode{Rule: "List", Start: 0, End: len(in39), Text: string(in39), Children: children})
	if err := verifyPEGListAST(astValid, in39, texts39, starts39, ends39); err != nil {
		t.Fatalf("#39 verifyPEGListAST rejected valid AST: %v", err)
	}
	// Mutated span offset
	if err := verifyPEGListAST(bytes.Replace(astValid, []byte(`"k=2"`), []byte(`"k=9"`), 1), in39, texts39, starts39, ends39); err == nil {
		t.Fatal("#39 verifyPEGListAST accepted mutated child text!")
	}
	// Truncated children
	astTrunc, _ := json.Marshal(pegASTNode{Rule: "List", Start: 0, End: len(in39), Text: string(in39), Children: children[:4]})
	if err := verifyPEGListAST(astTrunc, in39, texts39, starts39, ends39); err == nil {
		t.Fatal("#39 verifyPEGListAST accepted truncated children!")
	}
}
