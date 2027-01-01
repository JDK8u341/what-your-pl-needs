package ffix

import (
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"testing"
)

func compileDoubleFreeProbeDriver(t *testing.T) string {
	t.Helper()
	hPath := filepath.Join("..", "..", "..", "..", "runner", "internal", "fixtures", "csrc", "wypn_ffi_fixture.h")
	if _, err := os.Stat(hPath); err != nil {
		hPath = filepath.Join("..", "..", "..", "..", "runner", "internal", "fixtures", "wypn_ffi_fixture.h")
	}
	absH, _ := filepath.Abs(hPath)
	dir := t.TempDir()
	srcPath := filepath.Join(dir, "probe_driver.c")
	binName := "probe_driver"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	binPath := filepath.Join(dir, binName)

	src := `
#include "wypn_ffi_fixture.h"
#include <stdio.h>
#include <stdlib.h>

#ifdef _WIN32
#include <windows.h>
#define LOAD_LIB(p) LoadLibraryA(p)
#define LOAD_SYM(h, n) ((void*)GetProcAddress((HMODULE)(h), (n)))
#define CLOSE_LIB(h) FreeLibrary((HMODULE)(h))
#else
#include <dlfcn.h>
#define LOAD_LIB(p) dlopen((p), RTLD_NOW)
#define LOAD_SYM(h, n) dlsym((h), (n))
#define CLOSE_LIB(h) dlclose(h)
#endif

int main(int argc, char** argv) {
    if (argc < 2) return 2;
    void* lib = LOAD_LIB(argv[1]);
    if (!lib) return 3;

    uint8_t* (*fn_alloc)(size_t, uint8_t) = (uint8_t* (*)(size_t, uint8_t))LOAD_SYM(lib, "wypn_alloc_buf");
    void (*fn_free)(uint8_t*) = (void (*)(uint8_t*))LOAD_SYM(lib, "wypn_free_buf");
    int64_t (*fn_audit)(void) = (int64_t (*)(void))LOAD_SYM(lib, "ffi_audit_leaks");
    void (*fn_reset)(void) = (void (*)(void))LOAD_SYM(lib, "wypn_reset_audit");
    int32_t (*fn_cstr)(const char*, char*, size_t) = (int32_t (*)(const char*, char*, size_t))LOAD_SYM(lib, "wypn_cstr_upper_len");
    uint32_t (*fn_xor)(const uint8_t*, size_t, uint8_t, uint8_t*) = (uint32_t (*)(const uint8_t*, size_t, uint8_t, uint8_t*))LOAD_SYM(lib, "wypn_bytes_xor");
    int32_t (*fn_struct_ptr)(const WypnPaddedStruct*, WypnNestedStruct*) = (int32_t (*)(const WypnPaddedStruct*, WypnNestedStruct*))LOAD_SYM(lib, "wypn_struct_eval_ptr");
    int32_t (*fn_qsort)(WypnSortItem*, size_t, int32_t (*)(const WypnSortItem*, const WypnSortItem*, void*), void*) = (int32_t (*)(WypnSortItem*, size_t, int32_t (*)(const WypnSortItem*, const WypnSortItem*, void*), void*))LOAD_SYM(lib, "wypn_qsort_structs");
    int64_t (*fn_fold)(const int64_t*, size_t, int64_t, int64_t (*)(int64_t, int64_t, void*), void*) = (int64_t (*)(const int64_t*, size_t, int64_t, int64_t (*)(int64_t, int64_t, void*), void*))LOAD_SYM(lib, "wypn_fold_i64");
    int32_t (*fn_div)(int64_t, int64_t, int64_t*, int64_t*, int32_t*) = (int32_t (*)(int64_t, int64_t, int64_t*, int64_t*, int32_t*))LOAD_SYM(lib, "wypn_out_param_div");

    if (!fn_alloc || !fn_free || !fn_audit || !fn_reset || !fn_cstr || !fn_xor || !fn_struct_ptr || !fn_qsort || !fn_fold || !fn_div) {
        return 4;
    }

    fn_reset();
    /* 1. Null & zero-length buffer boundaries */
    if (fn_cstr(NULL, NULL, 0) != -1) return 10;
    char tmp[4];
    if (fn_cstr(NULL, tmp, sizeof(tmp)) != -1) return 11;
    if (fn_cstr("abc", tmp, 0) != -1) return 12;
    if (fn_cstr("abc", NULL, 4) != -1) return 13;
    if (fn_cstr("abc", NULL, 0) != 3) return 14;
    if (fn_cstr("", tmp, 1) != 0 || tmp[0] != '\0') return 15;

    if (fn_xor(NULL, 0, 0x55, NULL) != 2166136261U) return 16;
    if (fn_xor(NULL, 4, 0x55, (uint8_t*)tmp) != 0) return 17;
    if (fn_xor((const uint8_t*)"abcd", 4, 0x55, NULL) != 0) return 18;

    if (fn_struct_ptr(NULL, NULL) != -1) return 19;
    if (fn_qsort(NULL, 0, NULL, NULL) != -1) return 20;
    if (fn_qsort(NULL, 2, (int32_t (*)(const WypnSortItem*, const WypnSortItem*, void*))1, NULL) != -1) return 21;
    if (fn_fold(NULL, 3, 42, NULL, NULL) != 42) return 22;
    if (fn_fold(NULL, 3, 42, (int64_t (*)(int64_t, int64_t, void*))1, NULL) != 42) return 23;

    /* INT64_MIN / -1 overflow guard */
    int64_t q = 9, r = 9; int32_t err = 0;
    if (fn_div(INT64_MIN, -1, &q, &r, &err) != -1 || err != 1 || q != 0 || r != 0) return 24;

    /* 2. Zero-len alloc/free + NULL free + leak tracking + double-free detection */
    fn_free(NULL);
    if (fn_audit() != 0) return 25;

    uint8_t* z = fn_alloc(0, 0x77);
    if (!z || fn_audit() != 1) return 26;
    fn_free(z);
    if (fn_audit() != 0) return 27;

    /* 50,000 alloc/free cycle */
    for (int i = 0; i < 50000; i++) {
        uint8_t* p = fn_alloc((size_t)(i % 64), (uint8_t)(i & 0xFF));
        if (!p) return 28;
        fn_free(p);
    }
    if (fn_audit() != 0) return 29;

    /* Double-free detection */
    uint8_t* d = fn_alloc(16, 0xAA);
    fn_free(d);
    fn_free(d);
    if (fn_audit() == 0) return 30;
    fn_reset();
    if (fn_audit() != 0) return 31;

    CLOSE_LIB(lib);
    return 0;
}
`
	if err := os.WriteFile(srcPath, []byte(src), 0o644); err != nil {
		t.Fatalf("write probe_driver.c: %v", err)
	}
	cc := "gcc"
	if _, err := exec.LookPath("gcc"); err != nil {
		cc = "cc"
	}
	var args []string
	if runtime.GOOS == "windows" {
		args = []string{"-O2", "-static-libgcc", "-I", filepath.Dir(absH), "-o", binPath, srcPath}
	} else {
		args = []string{"-O2", "-I", filepath.Dir(absH), "-o", binPath, srcPath, "-ldl"}
	}
	if out, err := exec.Command(cc, args...).CombinedOutput(); err != nil {
		t.Fatalf("compile probe_driver: %v\n%s", err, string(out))
	}
	return binPath
}

func TestChallengerFFIBoundariesLeaksAndUserCtxIsolation(t *testing.T) {
	libPath := compileTestFixtureLib(t)
	probeBin := compileDoubleFreeProbeDriver(t)
	if out, err := exec.Command(probeBin, libPath).CombinedOutput(); err != nil {
		t.Fatalf("C boundary/double-free probe failed: %v\n%s", err, string(out))
	}

	fb, err := OpenFixtureBridge(libPath)
	if err != nil {
		t.Fatalf("OpenFixtureBridge: %v", err)
	}
	defer fb.Close()
	fb.ResetAudit()

	// 1. Go-side zero-len and empty boundaries
	if rc, s := fb.CStrUpperLen("hello", 0); rc != 5 || s != "" {
		t.Fatalf("CStrUpperLen query mode = (%d, %q), want (5, \"\")", rc, s)
	}
	if rc, s := fb.CStrUpperLen("", 1); rc != 0 || s != "" {
		t.Fatalf("CStrUpperLen empty = (%d, %q), want (0, \"\")", rc, s)
	}
	if h, out := fb.BytesXOR(nil, 0x33); h != 2166136261 || len(out) != 0 {
		t.Fatalf("BytesXOR empty = (0x%x, %v)", h, out)
	}
	if err := fb.AllocAndVerifyRoundtrip(50000, 0, 0xAB); err != nil {
		t.Fatalf("AllocAndVerifyRoundtrip(50000, 0): %v", err)
	}
	if leaks := fb.AuditLeaks(); leaks != 0 {
		t.Fatalf("leaks after 50k zero-len allocs = %d", leaks)
	}
	if rc := fb.QSortStructs(nil, func(a, b SortItem) int32 { return 0 }); rc != 0 {
		t.Fatalf("QSortStructs(nil) rc=%d, want 0", rc)
	}
	if got := fb.FoldI64(nil, 99, func(acc, val int64) int64 { return acc + val }); got != 99 {
		t.Fatalf("FoldI64(nil, 99) = %d, want 99", got)
	}

	// 2. Concurrent QSortStructs and FoldI64 user_ctx isolation under -race
	const workers = 8
	var wg sync.WaitGroup
	errCh := make(chan string, workers)
	for w := 0; w < workers; w++ {
		w := w
		wg.Add(1)
		go func() {
			defer wg.Done()
			for iter := 0; iter < 50; iter++ {
				items := []SortItem{
					{Key: 3, Flags: 1, Weight: 1},
					{Key: 1, Flags: 2, Weight: 2},
					{Key: 2, Flags: 3, Weight: 3},
				}
				asc := (w+iter)%2 == 0
				rc := fb.QSortStructs(items, func(a, b SortItem) int32 {
					if asc {
						if a.Key < b.Key {
							return -1
						}
						if a.Key > b.Key {
							return 1
						}
						return 0
					}
					if a.Key > b.Key {
						return -1
					}
					if a.Key < b.Key {
						return 1
					}
					return 0
				})
				if rc != 0 {
					errCh <- fmt.Sprintf("worker %d QSortStructs rc=%d", w, rc)
					return
				}
				if asc && (items[0].Key != 1 || items[2].Key != 3) {
					errCh <- fmt.Sprintf("worker %d asc sort corrupted: %+v", w, items)
					return
				}
				if !asc && (items[0].Key != 3 || items[2].Key != 1) {
					errCh <- fmt.Sprintf("worker %d desc sort corrupted: %+v", w, items)
					return
				}

				mul := int64(w + 1)
				got := fb.FoldI64([]int64{1, 2, 3, 4}, int64(iter), func(acc, val int64) int64 {
					return acc + val*mul
				})
				want := int64(iter) + 10*mul
				if got != want {
					errCh <- fmt.Sprintf("worker %d FoldI64 got=%d want=%d", w, got, want)
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for msg := range errCh {
		t.Fatal(msg)
	}

	// 3. Re-entrant nested QSortStructs inside FoldI64 callback (tests cbMu is NOT held during Go callback!)
	nestedGot := fb.FoldI64([]int64{5, 10}, 0, func(acc, val int64) int64 {
		sub := []SortItem{{Key: 2}, {Key: 1}}
		fb.QSortStructs(sub, func(a, b SortItem) int32 {
			if a.Key < b.Key {
				return -1
			}
			if a.Key > b.Key {
				return 1
			}
			return 0
		})
		return acc + val + int64(sub[0].Key)
	})
	if nestedGot != 17 {
		t.Fatalf("nested FoldI64->QSortStructs got=%d, want 17", nestedGot)
	}

	// 4. ExecuteTasksJSON 64-bit integer precision (> 2^53) probe
	t.Run("execute_tasks_json_64bit_int_precision", func(t *testing.T) {
		const bigVal int64 = (1 << 60) + 7
		task := fmt.Sprintf(`{"ops":[{"op":"fold_i64","mode":"sum","init":%d,"vals":[1]}]}`, bigVal)
		rep, err := fb.ExecuteTasksJSON([]byte(task))
		if err != nil {
			t.Fatalf("ExecuteTasksJSON: %v", err)
		}
		resArr, _ := rep.ObjGet("results")
		gotV, _ := resArr.Arr[0].ObjGet("result")
		gotInt, err := strconv.ParseInt(gotV.NumRaw, 10, 64)
		if err != nil {
			t.Fatalf("parse result NumRaw %q: %v", gotV.NumRaw, err)
		}
		if gotInt != bigVal+1 {
			t.Fatalf("64-bit integer precision lost in ExecuteTasksJSON: got %d, want %d (float64 truncation)", gotInt, bigVal+1)
		}
	})

	_ = math.Abs(0)
}
