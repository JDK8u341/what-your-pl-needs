package suites

import (
	"encoding/json"
	"testing"
	"time"
)

func stage9StaticReply(t *testing.T, body any) CustomRunContext {
	t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return CustomRunContext{WorkDir: t.TempDir(), RunProcess: func([]string, string, map[string]string, []byte, time.Duration) SubprocessOutcome {
		return SubprocessOutcome{Stdout: b}
	}}
}

func TestPhysicsRejectsLostAndEscapedBodies(t *testing.T) {
	var bodies []map[string]any
	for i := 0; i < 6; i++ {
		x, y := 0., 1.
		if i == 2 {
			x, y = 33, 44.5-9.81/2
		}
		bodies = append(bodies, map[string]any{"id": i, "pos": []float64{x, y}, "vel": []float64{0, 0}, "angle": 0, "ang_vel": 0})
	}
	doc := map[string]any{"steps": 60, "total_ke": 0, "bodies": bodies}
	if got := s86MakeStress(2)(stage9StaticReply(t, doc)); !got.Passed {
		t.Fatal(got.Message)
	}
	bodies[1]["pos"] = []float64{-34, 1}
	if s86MakeStress(2)(stage9StaticReply(t, doc)).Passed {
		t.Fatal("accepted circle outside arena")
	}
	bodies[1]["pos"] = []float64{0, 1}
	doc["bodies"] = bodies[:5]
	if s86MakeStress(2)(stage9StaticReply(t, doc)).Passed {
		t.Fatal("accepted missing body")
	}
}
func TestELFRejectsWrongValuesWithCorrectCounts(t *testing.T) {
	sy := map[string]any{"name": "sym_00000", "bind": "GLOBAL", "type": "FUNC", "value": 0x1000, "size": 4}
	first := map[string]any{"symbol": "__libc_start_main", "section": ".rela.dyn", "offset": 0x3000, "type": 8, "addend": 0}
	rel := map[string]any{"symbol": "sym_00000", "section": ".rela.dyn", "offset": 0x4000, "type": 8, "addend": 0}
	imp := func(n string) map[string]any {
		return map[string]any{"name": n, "bind": "GLOBAL", "type": "FUNC", "value": 0, "size": 0}
	}
	doc := map[string]any{"symbols": []any{sy, imp("__libc_start_main"), imp("__stack_chk_fail")}, "relocations": []any{first, rel}}
	if got := s88MakeStress(1)(stage9StaticReply(t, doc)); !got.Passed {
		t.Fatal(got.Message)
	}
	sy["size"] = 5
	if s88MakeStress(1)(stage9StaticReply(t, doc)).Passed {
		t.Fatal("accepted incorrect symbol size")
	}
	sy["size"] = 4
	rel["symbol"] = "__libc_start_main"
	if s88MakeStress(1)(stage9StaticReply(t, doc)).Passed {
		t.Fatal("accepted wrong symbol on a relocation")
	}
}
