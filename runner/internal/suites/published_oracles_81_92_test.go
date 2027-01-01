package suites

import (
	"fmt"
	"image"
	"strings"
	"testing"
)

func TestPublishedRenderingOracles(t *testing.T) {
	for _, c := range [][2]int{{82, 50}, {82, 500}, {83, 3000}, {83, 30000}} {
		id, n := c[0], c[1]
		raw, err := s9Golds.ReadFile(fmt.Sprintf("testdata/published-render/s%d-%d.png", id, n))
		if err != nil {
			t.Fatal(err)
		}
		gold, err := s9DecodePNGBytes(raw)
		if err != nil {
			t.Fatal(err)
		}
		if err := s9RenderQuality(id, n, gold); err != nil {
			t.Fatal(err)
		}
		if err := s9RenderQuality(id, n, image.NewNRGBA(gold.Bounds())); err == nil {
			t.Fatalf("#%d accepted blank output at scale %d", id, n)
		}
	}
}

func TestPublishedDirtyWarning(t *testing.T) {
	lines := make([]string, 24)
	lines[1] = "Xline2"
	lines[22] = "NORMAL orig.txt [+] Ln 1,Col 1"
	st := lines[22]
	for _, msg := range []string{"Unsaved changes", "尚未保存"} {
		lines[23] = msg
		if !s81DirtyWarning(lines, st, "") {
			t.Fatal(msg)
		}
	}
	for _, msg := range []string{"", ":", ":q"} {
		lines[23] = msg
		if s81DirtyWarning(lines, st, "") {
			t.Fatal(msg)
		}
	}
	lines[23] = "old message"
	if s81DirtyWarning(lines, st, "old message") {
		t.Fatal("stale warning accepted")
	}
}

func TestPublishedPrincipalTypes(t *testing.T) {
	for _, n := range []int{500, 5000} {
		src, expected := s92Program(n)
		if strings.Count(src, "\n") != n || expected["number"] != "int" {
			t.Fatalf("bad %d-line fixture", n)
		}
	}
	obj := map[string]any{"ok": true, "diagnostics": []any{}, "bindings": []any{map[string]any{"name": "two", "type": "bool"}, map[string]any{"name": "one", "type": "int"}}}
	want := map[string]string{"one": "int", "two": "bool"}
	if err := s92MatchTypes(obj, want); err != nil {
		t.Fatal(err)
	}
	obj["bindings"].([]any)[1].(map[string]any)["type"] = "bool"
	if s92MatchTypes(obj, want) == nil {
		t.Fatal("incorrect principal type accepted")
	}
}
