package tapx

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/coreio"
)

func TestParserSpecExampleAndJSON(t *testing.T) {
	tap := `TAP version 14
1..3
ok 1 - arithmetic
    # Subtest: parser
    1..2
    ok 1 - lex
    ok 2 - ast
ok 2 - parser
not ok 3 - edge case # TODO fix later
  ---
  severity: low
  ...
`
	p := NewParser()
	if err := p.ParseStream(coreio.NewBufReader(strings.NewReader(tap))); err != nil {
		t.Fatal(err)
	}
	s := p.Summary
	if s.Files != 1 || s.Total != 3 || s.Passed != 2 || s.Failed != 0 || s.Skipped != 0 ||
		s.TodoFail != 1 || s.TodoPass != 0 || s.Subtests != 1 || !s.PlanOK || s.BailedOut || s.Status() != "PASS" {
		t.Fatalf("unexpected summary: %+v", s)
	}

	var sumBuf, jsonBuf bytes.Buffer
	if err := WriteSummary(coreio.NewBufWriter(&sumBuf), s); err != nil {
		t.Fatal(err)
	}
	wantSummary := "files=1\ntotal=3\npassed=2\nfailed=0\nskipped=0\ntodo_fail=1\ntodo_pass=0\nsubtests=1\nplan_ok=true\nbailed_out=false\nstatus=PASS\n"
	if sumBuf.String() != wantSummary {
		t.Fatalf("summary mismatch:\ngot:\n%s\nwant:\n%s", sumBuf.String(), wantSummary)
	}

	if err := WriteJSON(coreio.NewBufWriter(&jsonBuf), s); err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(jsonBuf.Bytes(), &decoded); err != nil {
		t.Fatalf("WriteJSON invalid JSON: %v (%s)", err, jsonBuf.String())
	}
	if decoded["status"] != "PASS" || decoded["plan_ok"] != true || decoded["todo_fail"] != float64(1) {
		t.Fatalf("unexpected JSON fields: %#v", decoded)
	}
}

func TestEmitterRoundtripAndNestedSubtests(t *testing.T) {
	var buf bytes.Buffer
	em := NewEmitter(coreio.NewBufWriter(&buf))
	em.Version14()
	em.Plan(4, "")
	em.Ok("top 1")
	em.Skip("skipped test", "os unsupported")
	em.Todo(true, "unexpected pass", "work in progress")
	em.Subtest("level1", true, func(sub1 *Emitter) {
		sub1.Plan(1, "")
		sub1.Subtest("level2", true, func(sub2 *Emitter) {
			sub2.Plan(1, "")
			sub2.Subtest("level3", true, func(sub3 *Emitter) {
				sub3.Plan(1, "")
				sub3.Ok("deep leaf")
				sub3.DiagYAML([][2]string{{"info", "deep"}})
			})
		})
	})
	if err := em.Flush(); err != nil {
		t.Fatal(err)
	}

	p := NewParser()
	if err := p.ParseStream(coreio.NewBufReader(bytes.NewReader(buf.Bytes()))); err != nil {
		t.Fatal(err)
	}
	s := p.Summary
	if s.Total != 4 || s.Passed != 2 || s.Skipped != 1 || s.TodoPass != 1 || s.Subtests != 3 || !s.PlanOK || !s.PassedSuite() {
		t.Fatalf("roundtrip summary unexpected: %+v\nTAP:\n%s", s, buf.String())
	}
}

func TestAdversarialPlanBailoutYAMLAndVersion(t *testing.T) {
	cases := []struct {
		name      string
		tap       string
		wantPlan  bool
		wantBail  bool
		wantPass  bool
	}{
		{"skip_zero_plan", "TAP version 14\n1..0 # SKIP disabled\n", true, false, true},
		{"trailing_plan_ok", "ok 1\nok 2\n1..2\n", true, false, true},
		{"missing_plan", "TAP version 14\nok 1\n", false, false, false},
		{"plan_mismatch", "1..5\nok 1\nok 2\n", false, false, false},
		{"duplicate_plan", "1..1\nok 1\n1..1\n", false, false, false},
		{"mid_plan", "ok 1\n1..2\nok 2\n", false, false, false},
		{"out_of_order_num", "1..2\nok 1\nok 5\n", false, false, false},
		{"child_plan_mismatch", "1..1\n    1..2\n    ok 1\nok 1 - child\n", false, false, false},
		{"unclosed_yaml", "1..1\nok 1\n  ---\n  key: val\n", false, false, false},
		{"bad_version", "TAP version 99\n1..1\nok 1\n", false, false, false},
		{"bail_out", "TAP version 14\n1..5\nok 1\nBail out! db crashed\n", true, true, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := NewParser()
			if err := p.ParseStream(coreio.NewBufReader(strings.NewReader(tc.tap))); err != nil {
				t.Fatal(err)
			}
			s := p.Summary
			if s.PlanOK != tc.wantPlan || s.BailedOut != tc.wantBail || s.PassedSuite() != tc.wantPass {
				t.Fatalf("got plan_ok=%v bailed=%v pass=%v, want plan_ok=%v bailed=%v pass=%v",
					s.PlanOK, s.BailedOut, s.PassedSuite(), tc.wantPlan, tc.wantBail, tc.wantPass)
			}
		})
	}
}
