package oracle

import (
	"math"
	"strings"
	"testing"
)

func TestExactBytes(t *testing.T) {
	o := ExactBytes{Expected: []byte("abc\x00\xff\n"), WantExit: 0}
	if res := o.Verify(Actual{Stdout: []byte("abc\x00\xff\n"), ExitCode: 0}); !res.Passed {
		t.Fatalf("expected pass, got fail: %s", res.Message)
	}
	res := o.Verify(Actual{Stdout: []byte("abc\x00\xfe\n"), ExitCode: 0})
	if res.Passed || !strings.Contains(res.Message, "offset 4") {
		t.Fatalf("expected offset 4 mismatch, got %+v", res)
	}
	res = o.Verify(Actual{Stdout: []byte("abc\x00\xff\n"), ExitCode: 1})
	if res.Passed || !strings.Contains(res.Message, "exit code") {
		t.Fatalf("expected exit code mismatch, got %+v", res)
	}
}

func TestExactTextLines(t *testing.T) {
	o := ExactTextLines{
		Expected:            []string{"beta", "alpha"},
		NormalizeCRLF:       true,
		TrimTrailingNewline: true,
		SortLines:           true,
	}
	res := o.Verify(Actual{Stdout: []byte("alpha\r\nbeta\r\n"), ExitCode: 0})
	if !res.Passed {
		t.Fatalf("expected pass, got %s", res.Message)
	}
	res = o.Verify(Actual{Stdout: []byte("alpha\ngamma\n"), ExitCode: 0})
	if res.Passed {
		t.Fatal("expected failure on differing line")
	}
}

func TestCanonicalJSON(t *testing.T) {
	o := CanonicalJSON{
		ExpectedJSON: `{"b": [1, 2.0, {"x": true, "big": 9007199254740993}], "a": "ok"}`,
	}
	// Different key order, whitespace, and equivalent numeric representation (2 vs 2.0)
	res := o.Verify(Actual{
		Stdout:   []byte(`{"a":"ok", "b":[1.0, 2, {"big": 9007199254740993, "x": true}]}`),
		ExitCode: 0,
	})
	if !res.Passed {
		t.Fatalf("expected canonical JSON equality, got %s", res.Message)
	}

	// Precision loss beyond float64 (53-bit) MUST fail!
	res = o.Verify(Actual{
		Stdout:   []byte(`{"a":"ok", "b":[1, 2, {"big": 9007199254740992, "x": true}]}`),
		ExitCode: 0,
	})
	if res.Passed {
		t.Fatal("expected mismatch for 64-bit integer precision difference")
	}

	// Trailing garbage MUST fail!
	res = o.Verify(Actual{
		Stdout:   []byte(`{"a":"ok","b":[1,2,{"big":9007199254740993,"x":true}]} trailing`),
		ExitCode: 0,
	})
	if res.Passed {
		t.Fatal("expected failure on trailing garbage")
	}

	// Huge exponents beyond int64 MUST compare accurately without overflow or OOM!
	hugeEq := CanonicalJSON{ExpectedJSON: `1e9223372036854775808`}
	if res := hugeEq.Verify(Actual{Stdout: []byte(`10e9223372036854775807`), ExitCode: 0}); !res.Passed {
		t.Fatalf("expected 1e9223372036854775808 == 10e9223372036854775807, got %s", res.Message)
	}
	if res := hugeEq.Verify(Actual{Stdout: []byte(`1`), ExitCode: 0}); res.Passed {
		t.Fatal("expected 1 != 1e9223372036854775808")
	}
}

func TestExitAndNonEmptyStderr(t *testing.T) {
	o := ExitAndNonEmptyStderr{
		WantExit:           2,
		StderrContains:     []string{"missing", "VAR"},
		RequireEmptyStdout: true,
	}
	res := o.Verify(Actual{ExitCode: 2, Stderr: []byte("error: missing VAR\n")})
	if !res.Passed {
		t.Fatalf("expected pass, got %s", res.Message)
	}
	if res := o.Verify(Actual{ExitCode: 2, Stderr: []byte("   \n")}); res.Passed {
		t.Fatal("expected failure on empty stderr")
	}
	if res := o.Verify(Actual{ExitCode: 2, Stderr: []byte("error: missing VAR"), Stdout: []byte("oops")}); res.Passed {
		t.Fatal("expected failure on non-empty stdout")
	}
}

func TestStderrKVAndAllOf(t *testing.T) {
	o := AllOf{
		Oracles: []Oracle{
			ExactBytes{Expected: []byte("hi\xef\xbf\xbd"), WantExit: 1},
			StderrKV{
				Expected:  map[string]string{"bytes": "3", "chars": "3", "invalid": "1"},
				WantExit:  1,
				ExactKeys: true,
			},
		},
	}
	res := o.Verify(Actual{
		Stdout:   []byte("hi\xef\xbf\xbd"),
		Stderr:   []byte("bytes=3 chars=3 invalid=1\n"),
		ExitCode: 1,
	})
	if !res.Passed {
		t.Fatalf("expected pass, got %s", res.Message)
	}
	res = o.Verify(Actual{
		Stdout:   []byte("hi\xef\xbf\xbd"),
		Stderr:   []byte("bytes=3 chars=3 invalid=1 extra=9\n"),
		ExitCode: 1,
	})
	if res.Passed {
		t.Fatal("expected failure on extra key when ExactKeys=true")
	}
}

func TestNumericTol(t *testing.T) {
	o := NumericTol{
		ExpectedValues: []float64{3.14159, math.NaN(), math.Inf(1), math.Inf(-1)},
		AbsTol:         1e-4,
		RelTol:         1e-5,
	}
	res := o.Verify(Actual{Stdout: []byte("3.14155 NaN +Inf -Inf\n")})
	if !res.Passed {
		t.Fatalf("expected pass, got %s", res.Message)
	}
	res = o.Verify(Actual{Stdout: []byte("3.15 NaN +Inf -Inf\n")})
	if res.Passed {
		t.Fatal("expected tolerance failure")
	}

	kv := NumericTol{
		ExpectedKV: map[string]float64{"mean": 1000000.5, "var": 0.25},
		AbsTol:     1e-6,
		RelTol:     1e-6,
	}
	if res := kv.Verify(Actual{Stdout: []byte("mean=1000000.5000001 var=0.2500001\n")}); !res.Passed {
		t.Fatalf("expected KV pass, got %s", res.Message)
	}
}

func TestCustomFunc(t *testing.T) {
	o := CustomFunc{
		Label: "non-empty",
		Fn: func(act Actual) Result {
			if len(act.Stdout) > 0 {
				return Result{Passed: true, Message: "ok"}
			}
			return Result{Passed: false, Message: "empty"}
		},
	}
	if o.Name() != "Custom(non-empty)" {
		t.Fatalf("unexpected name %q", o.Name())
	}
	if !o.Verify(Actual{Stdout: []byte("x")}).Passed {
		t.Fatal("expected pass")
	}
	if o.Verify(Actual{}).Passed {
		t.Fatal("expected fail")
	}
}
