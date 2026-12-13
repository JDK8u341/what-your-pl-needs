package logx

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
)

func TestUUIDv7AppendixA6AndMonotonicity(t *testing.T) {
	// RFC 9562 Appendix A.6 exact vector
	raw10 := [10]byte{0x0c, 0xc3, 0x18, 0xc4, 0xdc, 0x0c, 0x0c, 0x07, 0x39, 0x8f}
	got := FormatUUIDv7Direct(1645557742000, raw10)
	want := "017f22e2-79b0-7cc3-98c4-dc0c0c07398f"
	if got != want {
		t.Fatalf("Appendix A.6 vector = %q, want %q", got, want)
	}

	// UTC ISO-8601 check for 1645557742000 -> 2022-02-22T19:22:22.000Z
	if ts := FormatUTCISO8601(1645557742000); ts != "2022-02-22T19:22:22.000Z" {
		t.Fatalf("FormatUTCISO8601 = %q, want 2022-02-22T19:22:22.000Z", ts)
	}

	// 5,000 same-ms UUIDv7s stay strictly monotonically increasing across seq rollover
	clk := &FixedClock{NowMs: 1700000000000, StepMs: 0}
	gen := NewUUIDv7Generator(clk, NewSplitMix64(0x1234))
	prev := ""
	for i := 0; i < 5000; i++ {
		u, _, err := gen.Next()
		if err != nil {
			t.Fatal(err)
		}
		if prev != "" && u <= prev {
			t.Fatalf("non-monotonic at %d: %q <= %q", i, u, prev)
		}
		prev = u
	}

	// Backward clock jump monotonicity
	clkBack := &FixedClock{NowMs: 1700000000000, StepMs: -5}
	genBack := NewUUIDv7Generator(clkBack, NewSplitMix64(0x5678))
	prev = ""
	for i := 0; i < 100; i++ {
		u, _, err := genBack.Next()
		if err != nil {
			t.Fatal(err)
		}
		if prev != "" && u <= prev {
			t.Fatalf("backward clock non-monotonic at %d: %q <= %q", i, u, prev)
		}
		prev = u
		clkBack.Step()
	}
}

func TestFilterRedactAndRotation(t *testing.T) {
	f, err := ParseFilter("app::db=debug,app=info,warn")
	if err != nil {
		t.Fatal(err)
	}
	if !f.Enabled("app::db::pool", LevelDebug) || f.Enabled("app::http", LevelDebug) || !f.Enabled("app::http", LevelInfo) || f.Enabled("other", LevelInfo) || !f.Enabled("other", LevelWarn) {
		t.Fatalf("hierarchical filter mismatch")
	}

	red := NewRedactor([]string{"password", "token"})
	in, _ := jsonx.Parse([]byte(`{"User":"alice","Password":"secret","nested":[{"TOKEN":123}]}`), jsonx.DefaultMaxDepth)
	out := red.RedactValue(in)
	enc, _ := jsonx.EncodeCompact(out)
	want := `{"Password":"[REDACTED]","User":"alice","nested":[{"TOKEN":"[REDACTED]"}]}`
	if string(enc) != want {
		t.Fatalf("redaction got %s, want %s", string(enc), want)
	}

	// Rotation test
	dir := t.TempDir()
	logPath := filepath.Join(dir, "app.log")
	sink, err := NewRotatingFileSink(logPath, 50, 2)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 20; i++ {
		if err := sink.WriteLine([]byte("{\"msg\":\"0123456789abcdef\"}\n")); err != nil {
			t.Fatal(err)
		}
	}
	if err := sink.Close(); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"app.log", "app.log.1", "app.log.2"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Fatalf("expected rotated file %s to exist: %v", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "app.log.3")); !os.IsNotExist(err) {
		t.Fatalf("expected app.log.3 NOT to exist")
	}
}
