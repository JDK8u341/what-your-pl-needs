package ffix

import (
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
)

func compileTestFixtureLib(t *testing.T) string {
	t.Helper()
	hPath := filepath.Join("..", "..", "..", "..", "runner", "internal", "fixtures", "csrc", "wypn_ffi_fixture.h")
	cPath := filepath.Join("..", "..", "..", "..", "runner", "internal", "fixtures", "csrc", "wypn_ffi_fixture.c")
	if _, err := os.Stat(cPath); err != nil {
		hPath = filepath.Join("..", "..", "..", "..", "runner", "internal", "fixtures", "wypn_ffi_fixture.h")
		cPath = filepath.Join("..", "..", "..", "..", "runner", "internal", "fixtures", "wypn_ffi_fixture.c")
	}
	absH, _ := filepath.Abs(hPath)
	absC, _ := filepath.Abs(cPath)

	ext := ".so"
	if runtime.GOOS == "windows" {
		ext = ".dll"
	} else if runtime.GOOS == "darwin" {
		ext = ".dylib"
	}
	outLib := filepath.Join(t.TempDir(), "wypn_ffi_fixture"+ext)

	cc := "gcc"
	if _, err := exec.LookPath("gcc"); err != nil {
		cc = "cc"
	}
	var args []string
	if runtime.GOOS == "windows" {
		args = []string{"-shared", "-O2", "-static-libgcc", "-I", filepath.Dir(absH), "-o", outLib, absC}
	} else if runtime.GOOS == "darwin" {
		args = []string{"-dynamiclib", "-fPIC", "-O2", "-I", filepath.Dir(absH), "-o", outLib, absC}
	} else {
		args = []string{"-shared", "-fPIC", "-O2", "-I", filepath.Dir(absH), "-o", outLib, absC}
	}
	cmd := exec.Command(cc, args...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("compile fixture lib failed: %v\n%s", err, string(out))
	}
	return outLib
}

func TestAll12ContractsAnd50kAudit(t *testing.T) {
	libPath := compileTestFixtureLib(t)
	fb, err := OpenFixtureBridge(libPath)
	if err != nil {
		t.Fatalf("OpenFixtureBridge: %v", err)
	}
	defer fb.Close()

	fb.ResetAudit()
	if got := fb.ScalarArith(4, 8, 1.25); math.Abs(got-9.25) > 1e-9 {
		t.Fatalf("ScalarArith = %g, want 9.25", got)
	}
	if got := fb.U64Mix(123, 456); got == 0 {
		t.Fatalf("U64Mix returned 0")
	}
	ps := PaddedStruct{Tag: 3, Value: 10.0, Count: 4, Flag: 1}
	if got := fb.StructEvalVal(ps); math.Abs(got-15.0) > 1e-9 {
		t.Fatalf("StructEvalVal = %g, want 15.0", got)
	}
	rc, ns := fb.StructEvalPtr(ps)
	if rc != 0 || math.Abs(ns.Score-30.0) > 1e-9 || ns.ID != ((3<<32)|4) {
		t.Fatalf("StructEvalPtr = rc=%d ns=%+v", rc, ns)
	}
	rc, upper := fb.CStrUpperLen("Hello, FFI!", 32)
	if rc != 11 || upper != "HELLO, FFI!" {
		t.Fatalf("CStrUpperLen = rc=%d %q", rc, upper)
	}
	_, xored := fb.BytesXOR([]byte{1, 2, 3, 255}, 0xAA)
	if len(xored) != 4 || xored[0] != (1^0xAA) {
		t.Fatalf("BytesXOR = %v", xored)
	}
	rc, q, r, e := fb.OutParamDiv(-17, 5)
	if rc != 0 || q != -3 || r != -2 || e != 0 {
		t.Fatalf("OutParamDiv = rc=%d q=%d r=%d e=%d", rc, q, r, e)
	}
	rc, _, _, e = fb.OutParamDiv(5, 0)
	if rc != -1 || e != 1 {
		t.Fatalf("OutParamDiv/0 = rc=%d e=%d", rc, e)
	}

	items := []SortItem{{Key: 30, Flags: 1}, {Key: 10, Flags: 5}, {Key: 10, Flags: 9}, {Key: 20, Flags: 2}}
	rc = fb.QSortStructs(items, func(a, b SortItem) int32 {
		if a.Key < b.Key {
			return -1
		}
		if a.Key > b.Key {
			return 1
		}
		if a.Flags > b.Flags {
			return -1
		}
		if a.Flags < b.Flags {
			return 1
		}
		return 0
	})
	if rc != 0 || items[0].Key != 10 || items[0].Flags != 9 || items[3].Key != 30 {
		t.Fatalf("QSortStructs = rc=%d items=%+v", rc, items)
	}

	folded := fb.FoldI64([]int64{1, 2, 3, 4}, 10, func(acc, val int64) int64 {
		return acc + val*3
	})
	if folded != 40 {
		t.Fatalf("FoldI64 = %d, want 40", folded)
	}

	if err := fb.AllocAndVerifyRoundtrip(50000, 64, 0x41); err != nil {
		t.Fatalf("AllocAndVerifyRoundtrip: %v", err)
	}
	if leaks := fb.AuditLeaks(); leaks != 0 {
		t.Fatalf("ffi_audit_leaks() = %d, want 0", leaks)
	}
}

func TestJsonInt64Precision(t *testing.T) {
	// 2^53 + 1 = 9007199254740993 and math.MaxInt64-1 = 9223372036854775806 lose precision under float64.
	raw := `{"a":9007199254740993,"b":-9223372036854775807,"c":9223372036854775807}`
	v, err := jsonx.Parse([]byte(raw), jsonx.DefaultMaxDepth)
	if err != nil {
		t.Fatal(err)
	}
	a, err := jsonInt64(v, "a")
	if err != nil || a != 9007199254740993 {
		t.Fatalf("jsonInt64(a) = %d err=%v, want 9007199254740993", a, err)
	}
	b, err := jsonInt64(v, "b")
	if err != nil || b != -9223372036854775807 {
		t.Fatalf("jsonInt64(b) = %d err=%v, want -9223372036854775807", b, err)
	}
	c, err := jsonInt64(v, "c")
	if err != nil || c != 9223372036854775807 {
		t.Fatalf("jsonInt64(c) = %d err=%v, want 9223372036854775807", c, err)
	}
}
