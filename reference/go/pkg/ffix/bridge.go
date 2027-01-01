package ffix

/*
#cgo !windows LDFLAGS: -ldl
#include "ffi_c.h"
#include <stdlib.h>
*/
import "C"
import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"unsafe"

	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/elfx"
	"github.com/JDK8u341/what-your-pl-needs/reference/go/pkg/jsonx"
)

// SharedLib wraps a dynamically loaded native shared library handle.
type SharedLib struct {
	handle unsafe.Pointer
	Path   string
}

// OpenSharedLib dynamically loads a shared library via LoadLibraryW (Windows) or dlopen (POSIX).
func OpenSharedLib(path string) (*SharedLib, error) {
	if path == "" {
		return nil, errors.New("ffix: empty library path")
	}
	// Optional ELF64 audit awareness via #88 elfx when inspecting ELF shared libraries on POSIX.
	if raw, err := os.ReadFile(path); err == nil && len(raw) >= 64 && raw[0] == 0x7f && raw[1] == 'E' && raw[4] == 2 {
		if _, err := elfx.ParseELF64(raw); err != nil {
			return nil, fmt.Errorf("ffix: invalid ELF64 shared library %q: %w", path, err)
		}
	}

	cPath := C.CString(path)
	defer C.free(unsafe.Pointer(cPath))

	var errBuf [512]C.char
	h := C.ffix_open_lib(cPath, &errBuf[0], C.size_t(len(errBuf)))
	if h == nil {
		return nil, fmt.Errorf("ffix: open %q: %s", path, C.GoString(&errBuf[0]))
	}
	return &SharedLib{handle: h, Path: path}, nil
}

// Resolve looks up an exported C symbol by name.
func (l *SharedLib) Resolve(name string) (unsafe.Pointer, error) {
	if l == nil || l.handle == nil {
		return nil, errors.New("ffix: library not open")
	}
	cName := C.CString(name)
	defer C.free(unsafe.Pointer(cName))
	sym := C.ffix_resolve_sym(l.handle, cName)
	if sym == nil {
		return nil, fmt.Errorf("ffix: symbol %q not found in %q", name, l.Path)
	}
	return sym, nil
}

// Close unloads the shared library.
func (l *SharedLib) Close() error {
	if l != nil && l.handle != nil {
		C.ffix_close_lib(l.handle)
		l.handle = nil
	}
	return nil
}

// PaddedStruct mirrors C WypnPaddedStruct { uint8_t tag; double value; int32_t count; uint8_t flag; }.
type PaddedStruct struct {
	Tag   uint8
	Value float64
	Count int32
	Flag  uint8
}

// NestedStruct mirrors C WypnNestedStruct { uint64_t id; WypnPaddedStruct inner; double score; }.
type NestedStruct struct {
	ID    uint64
	Inner PaddedStruct
	Score float64
}

// FixtureBridge resolves all 12 fixture contracts + wypn_reset_audit and invokes them over C ABI.
type FixtureBridge struct {
	lib             *SharedLib
	fnScalarArith   unsafe.Pointer
	fnU64Mix        unsafe.Pointer
	fnStructEvalVal unsafe.Pointer
	fnStructEvalPtr unsafe.Pointer
	fnCStrUpperLen  unsafe.Pointer
	fnBytesXOR      unsafe.Pointer
	fnAllocBuf      unsafe.Pointer
	fnFreeBuf       unsafe.Pointer
	fnOutParamDiv   unsafe.Pointer
	fnQSortStructs  unsafe.Pointer
	fnFoldI64       unsafe.Pointer
	fnAuditLeaks    unsafe.Pointer
	fnResetAudit    unsafe.Pointer
}

// OpenFixtureBridge opens libPath and resolves all 12 fixture symbols + wypn_reset_audit.
func OpenFixtureBridge(libPath string) (*FixtureBridge, error) {
	lib, err := OpenSharedLib(libPath)
	if err != nil {
		return nil, err
	}
	fb := &FixtureBridge{lib: lib}
	cleanup := true
	defer func() {
		if cleanup {
			_ = lib.Close()
		}
	}()

	req := []struct {
		name string
		dst  *unsafe.Pointer
	}{
		{"wypn_scalar_arith", &fb.fnScalarArith},
		{"wypn_u64_mix", &fb.fnU64Mix},
		{"wypn_struct_eval_val", &fb.fnStructEvalVal},
		{"wypn_struct_eval_ptr", &fb.fnStructEvalPtr},
		{"wypn_cstr_upper_len", &fb.fnCStrUpperLen},
		{"wypn_bytes_xor", &fb.fnBytesXOR},
		{"wypn_alloc_buf", &fb.fnAllocBuf},
		{"wypn_free_buf", &fb.fnFreeBuf},
		{"wypn_out_param_div", &fb.fnOutParamDiv},
		{"wypn_qsort_structs", &fb.fnQSortStructs},
		{"wypn_fold_i64", &fb.fnFoldI64},
		{"ffi_audit_leaks", &fb.fnAuditLeaks},
	}
	for _, r := range req {
		sym, err := lib.Resolve(r.name)
		if err != nil {
			return nil, err
		}
		*r.dst = sym
	}
	if sym, err := lib.Resolve("wypn_reset_audit"); err == nil {
		fb.fnResetAudit = sym
	}

	cleanup = false
	return fb, nil
}

// Close closes the underlying shared library.
func (fb *FixtureBridge) Close() error {
	if fb == nil || fb.lib == nil {
		return nil
	}
	return fb.lib.Close()
}

func (fb *FixtureBridge) ResetAudit() {
	if fb.fnResetAudit != nil {
		C.ffix_call_reset_audit(fb.fnResetAudit)
	}
}

func (fb *FixtureBridge) AuditLeaks() int64 {
	return int64(C.ffix_call_audit_leaks(fb.fnAuditLeaks))
}

func (fb *FixtureBridge) ScalarArith(a int32, b uint64, c float64) float64 {
	return float64(C.ffix_call_scalar_arith(fb.fnScalarArith, C.int32_t(a), C.uint64_t(b), C.double(c)))
}

func (fb *FixtureBridge) U64Mix(x, y uint64) uint64 {
	return uint64(C.ffix_call_u64_mix(fb.fnU64Mix, C.uint64_t(x), C.uint64_t(y)))
}

func (fb *FixtureBridge) StructEvalVal(s PaddedStruct) float64 {
	cs := C.WypnPaddedStruct{
		tag:   C.uint8_t(s.Tag),
		value: C.double(s.Value),
		count: C.int32_t(s.Count),
		flag:  C.uint8_t(s.Flag),
	}
	return float64(C.ffix_call_struct_eval_val(fb.fnStructEvalVal, cs))
}

func (fb *FixtureBridge) StructEvalPtr(s PaddedStruct) (int32, NestedStruct) {
	cs := C.WypnPaddedStruct{
		tag:   C.uint8_t(s.Tag),
		value: C.double(s.Value),
		count: C.int32_t(s.Count),
		flag:  C.uint8_t(s.Flag),
	}
	var cout C.WypnNestedStruct
	rc := int32(C.ffix_call_struct_eval_ptr(fb.fnStructEvalPtr, &cs, &cout))
	return rc, NestedStruct{
		ID: uint64(cout.id),
		Inner: PaddedStruct{
			Tag:   uint8(cout.inner.tag),
			Value: float64(cout.inner.value),
			Count: int32(cout.inner.count),
			Flag:  uint8(cout.inner.flag),
		},
		Score: float64(cout.score),
	}
}

func (fb *FixtureBridge) CStrUpperLen(in string, capBytes int) (int32, string) {
	cIn := C.CString(in)
	defer C.free(unsafe.Pointer(cIn))
	if capBytes <= 0 {
		rc := int32(C.ffix_call_cstr_upper_len(fb.fnCStrUpperLen, cIn, nil, 0))
		return rc, ""
	}
	buf := make([]byte, capBytes)
	rc := int32(C.ffix_call_cstr_upper_len(fb.fnCStrUpperLen, cIn, (*C.char)(unsafe.Pointer(&buf[0])), C.size_t(capBytes)))
	nul := 0
	for nul < len(buf) && buf[nul] != 0 {
		nul++
	}
	return rc, string(buf[:nul])
}

func (fb *FixtureBridge) BytesXOR(in []byte, key uint8) (uint32, []byte) {
	if len(in) == 0 {
		h := uint32(C.ffix_call_bytes_xor(fb.fnBytesXOR, nil, 0, C.uint8_t(key), nil))
		return h, nil
	}
	out := make([]byte, len(in))
	h := uint32(C.ffix_call_bytes_xor(
		fb.fnBytesXOR,
		(*C.uint8_t)(unsafe.Pointer(&in[0])),
		C.size_t(len(in)),
		C.uint8_t(key),
		(*C.uint8_t)(unsafe.Pointer(&out[0])),
	))
	return h, out
}

func (fb *FixtureBridge) AllocAndVerifyRoundtrip(count, length int, fill uint8) error {
	for i := 0; i < count; i++ {
		ptr := C.ffix_call_alloc_buf(fb.fnAllocBuf, C.size_t(length), C.uint8_t(fill))
		if ptr == nil {
			return fmt.Errorf("wypn_alloc_buf returned NULL at iter %d", i)
		}
		if length > 0 {
			slice := unsafe.Slice((*byte)(unsafe.Pointer(ptr)), length)
			if slice[0] != fill || slice[length-1] != fill {
				C.ffix_call_free_buf(fb.fnFreeBuf, ptr)
				return fmt.Errorf("allocated buffer fill mismatch at iter %d", i)
			}
		}
		C.ffix_call_free_buf(fb.fnFreeBuf, ptr)
	}
	return nil
}

func (fb *FixtureBridge) OutParamDiv(num, den int64) (rc int32, quot, rem int64, errFlag int32) {
	var q, r C.int64_t
	var e C.int32_t
	res := C.ffix_call_out_param_div(fb.fnOutParamDiv, C.int64_t(num), C.int64_t(den), &q, &r, &e)
	return int32(res), int64(q), int64(r), int32(e)
}

func (fb *FixtureBridge) QSortStructs(items []SortItem, cmp func(a, b SortItem) int32) int32 {
	if len(items) == 0 {
		id := registerSortCtx(cmp)
		defer unregisterSortCtx(id)
		return int32(C.ffix_call_qsort_structs(fb.fnQSortStructs, nil, 0, C.uint64_t(id)))
	}
	cItems := make([]C.WypnSortItem, len(items))
	for i, it := range items {
		cItems[i] = C.WypnSortItem{
			key:    C.int32_t(it.Key),
			flags:  C.uint32_t(it.Flags),
			weight: C.double(it.Weight),
		}
	}
	id := registerSortCtx(cmp)
	defer unregisterSortCtx(id)
	rc := int32(C.ffix_call_qsort_structs(fb.fnQSortStructs, &cItems[0], C.size_t(len(cItems)), C.uint64_t(id)))
	for i, ci := range cItems {
		items[i] = SortItem{Key: int32(ci.key), Flags: uint32(ci.flags), Weight: float64(ci.weight)}
	}
	return rc
}

func (fb *FixtureBridge) FoldI64(vals []int64, init int64, step func(acc, val int64) int64) int64 {
	id := registerFoldCtx(step)
	defer unregisterFoldCtx(id)
	if len(vals) == 0 {
		return int64(C.ffix_call_fold_i64(fb.fnFoldI64, nil, 0, C.int64_t(init), C.uint64_t(id)))
	}
	cVals := make([]C.int64_t, len(vals))
	for i, v := range vals {
		cVals[i] = C.int64_t(v)
	}
	return int64(C.ffix_call_fold_i64(fb.fnFoldI64, &cVals[0], C.size_t(len(cVals)), C.int64_t(init), C.uint64_t(id)))
}

// ExecuteTasksJSON runs the #90 CLI JSON task spec against fb and returns canonical report JSON.
func (fb *FixtureBridge) ExecuteTasksJSON(taskBytes []byte) (*jsonx.Value, error) {
	root, err := jsonx.Parse(taskBytes, jsonx.DefaultMaxDepth)
	if err != nil {
		return nil, fmt.Errorf("task json: %w", err)
	}
	if root == nil || root.Kind != jsonx.KindObject {
		return nil, errors.New("task json: root must be object")
	}
	opsV, ok := root.ObjGet("ops")
	if !ok || opsV.Kind != jsonx.KindArray {
		return nil, errors.New("task json: missing ops array")
	}

	fb.ResetAudit()
	results := make([]*jsonx.Value, 0, len(opsV.Arr))

	for i, opObj := range opsV.Arr {
		if opObj.Kind != jsonx.KindObject {
			return nil, fmt.Errorf("op[%d] must be object", i)
		}
		opV, ok := opObj.ObjGet("op")
		if !ok || opV.Kind != jsonx.KindString {
			return nil, fmt.Errorf("op[%d] missing op", i)
		}
		switch opV.Str {
		case "scalar_arith":
			a, err1 := jsonInt64(opObj, "a")
			b, err2 := jsonUint64(opObj, "b")
			c, err3 := jsonFloat64(opObj, "c")
			if err1 != nil || err2 != nil || err3 != nil {
				return nil, fmt.Errorf("op[%d] scalar_arith args invalid", i)
			}
			val := fb.ScalarArith(int32(a), b, c)
			r := jsonx.ObjectVal()
			r.ObjSet("op", jsonx.StringVal("scalar_arith"))
			r.ObjSet("result", jsonx.FloatVal(val))
			results = append(results, r)

		case "u64_mix":
			x, err1 := jsonUint64(opObj, "x")
			y, err2 := jsonUint64(opObj, "y")
			if err1 != nil || err2 != nil {
				return nil, fmt.Errorf("op[%d] u64_mix args invalid", i)
			}
			val := fb.U64Mix(x, y)
			r := jsonx.ObjectVal()
			r.ObjSet("op", jsonx.StringVal("u64_mix"))
			r.ObjSet("result", jsonx.UintVal(val))
			results = append(results, r)

		case "struct_eval_val":
			ps, err := parsePaddedStruct(opObj)
			if err != nil {
				return nil, fmt.Errorf("op[%d] struct_eval_val: %w", i, err)
			}
			val := fb.StructEvalVal(ps)
			r := jsonx.ObjectVal()
			r.ObjSet("op", jsonx.StringVal("struct_eval_val"))
			r.ObjSet("result", jsonx.FloatVal(val))
			results = append(results, r)

		case "struct_eval_ptr":
			innerV, ok := opObj.ObjGet("inner")
			if !ok || innerV.Kind != jsonx.KindObject {
				return nil, fmt.Errorf("op[%d] struct_eval_ptr missing inner", i)
			}
			ps, err := parsePaddedStruct(innerV)
			if err != nil {
				return nil, fmt.Errorf("op[%d] struct_eval_ptr: %w", i, err)
			}
			rc, ns := fb.StructEvalPtr(ps)
			r := jsonx.ObjectVal()
			r.ObjSet("op", jsonx.StringVal("struct_eval_ptr"))
			r.ObjSet("rc", jsonx.IntVal(int64(rc)))
			r.ObjSet("id", jsonx.UintVal(ns.ID))
			r.ObjSet("score", jsonx.FloatVal(ns.Score))
			inObj := jsonx.ObjectVal()
			inObj.ObjSet("tag", jsonx.UintVal(uint64(ns.Inner.Tag)))
			inObj.ObjSet("value", jsonx.FloatVal(ns.Inner.Value))
			inObj.ObjSet("count", jsonx.IntVal(int64(ns.Inner.Count)))
			inObj.ObjSet("flag", jsonx.UintVal(uint64(ns.Inner.Flag)))
			r.ObjSet("inner", inObj)
			results = append(results, r)

		case "cstr_upper_len":
			inV, ok := opObj.ObjGet("in")
			if !ok || inV.Kind != jsonx.KindString {
				return nil, fmt.Errorf("op[%d] cstr_upper_len missing in", i)
			}
			capVal, err := jsonInt64(opObj, "cap")
			if err != nil || capVal < 0 {
				return nil, fmt.Errorf("op[%d] cstr_upper_len invalid cap", i)
			}
			rc, outStr := fb.CStrUpperLen(inV.Str, int(capVal))
			r := jsonx.ObjectVal()
			r.ObjSet("op", jsonx.StringVal("cstr_upper_len"))
			r.ObjSet("rc", jsonx.IntVal(int64(rc)))
			r.ObjSet("out", jsonx.StringVal(outStr))
			results = append(results, r)

		case "bytes_xor":
			bv, ok := opObj.ObjGet("bytes")
			if !ok || bv.Kind != jsonx.KindArray {
				return nil, fmt.Errorf("op[%d] bytes_xor missing bytes", i)
			}
			inBytes := make([]byte, len(bv.Arr))
			for j, elem := range bv.Arr {
				f, err := elem.Float64()
				if err != nil {
					return nil, fmt.Errorf("op[%d] bytes_xor invalid byte", i)
				}
				inBytes[j] = byte(int(f))
			}
			key, err := jsonInt64(opObj, "key")
			if err != nil {
				return nil, fmt.Errorf("op[%d] bytes_xor missing key", i)
			}
			h, outBytes := fb.BytesXOR(inBytes, uint8(key))
			outArr := make([]*jsonx.Value, len(outBytes))
			for j, b := range outBytes {
				outArr[j] = jsonx.UintVal(uint64(b))
			}
			r := jsonx.ObjectVal()
			r.ObjSet("op", jsonx.StringVal("bytes_xor"))
			r.ObjSet("hash", jsonx.UintVal(uint64(h)))
			r.ObjSet("bytes", jsonx.ArrayVal(outArr))
			results = append(results, r)

		case "alloc_roundtrip":
			cnt, err1 := jsonInt64(opObj, "count")
			ln, err2 := jsonInt64(opObj, "len")
			fill, err3 := jsonInt64(opObj, "fill")
			if err1 != nil || err2 != nil || err3 != nil || cnt < 0 || ln < 0 {
				return nil, fmt.Errorf("op[%d] alloc_roundtrip invalid args", i)
			}
			if err := fb.AllocAndVerifyRoundtrip(int(cnt), int(ln), uint8(fill)); err != nil {
				return nil, err
			}
			r := jsonx.ObjectVal()
			r.ObjSet("op", jsonx.StringVal("alloc_roundtrip"))
			r.ObjSet("verified", jsonx.IntVal(cnt))
			results = append(results, r)

		case "out_param_div":
			num, err1 := jsonInt64(opObj, "num")
			den, err2 := jsonInt64(opObj, "den")
			if err1 != nil || err2 != nil {
				return nil, fmt.Errorf("op[%d] out_param_div invalid args", i)
			}
			rc, q, rem, errFlag := fb.OutParamDiv(num, den)
			r := jsonx.ObjectVal()
			r.ObjSet("op", jsonx.StringVal("out_param_div"))
			r.ObjSet("rc", jsonx.IntVal(int64(rc)))
			r.ObjSet("quot", jsonx.IntVal(q))
			r.ObjSet("rem", jsonx.IntVal(rem))
			r.ObjSet("err", jsonx.IntVal(int64(errFlag)))
			results = append(results, r)

		case "qsort_structs":
			order := "asc_key_desc_flags"
			if ov, ok := opObj.ObjGet("order"); ok && ov.Kind == jsonx.KindString {
				order = ov.Str
			}
			iv, ok := opObj.ObjGet("items")
			if !ok || iv.Kind != jsonx.KindArray {
				return nil, fmt.Errorf("op[%d] qsort_structs missing items", i)
			}
			items := make([]SortItem, len(iv.Arr))
			for j, itObj := range iv.Arr {
				k, err := jsonInt64(itObj, "key")
				if err != nil {
					return nil, fmt.Errorf("op[%d] item %d invalid key", i, j)
				}
				flags, errF := jsonInt64(itObj, "flags")
				if errF != nil {
					flags, _ = jsonInt64(itObj, "seq")
				}
				w, errW := jsonFloat64(itObj, "weight")
				if errW != nil {
					tag, _ := jsonInt64(itObj, "tag")
					w = float64(tag)
				}
				items[j] = SortItem{Key: int32(k), Flags: uint32(flags), Weight: w}
			}
			rc := fb.QSortStructs(items, func(a, b SortItem) int32 {
				switch order {
				case "desc_key":
					if a.Key > b.Key {
						return -1
					}
					if a.Key < b.Key {
						return 1
					}
					if a.Flags < b.Flags {
						return -1
					}
					if a.Flags > b.Flags {
						return 1
					}
					return 0
				case "asc_key":
					if a.Key < b.Key {
						return -1
					}
					if a.Key > b.Key {
						return 1
					}
					return 0
				default: // asc_key_desc_flags / asc_key_desc_seq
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
				}
			})
			outItems := make([]*jsonx.Value, len(items))
			for j, it := range items {
				io := jsonx.ObjectVal()
				io.ObjSet("key", jsonx.IntVal(int64(it.Key)))
				io.ObjSet("flags", jsonx.UintVal(uint64(it.Flags)))
				io.ObjSet("weight", jsonx.FloatVal(it.Weight))
				outItems[j] = io
			}
			r := jsonx.ObjectVal()
			r.ObjSet("op", jsonx.StringVal("qsort_structs"))
			r.ObjSet("rc", jsonx.IntVal(int64(rc)))
			r.ObjSet("items", jsonx.ArrayVal(outItems))
			results = append(results, r)

		case "fold_i64":
			mode := "weighted_sum"
			if mv, ok := opObj.ObjGet("mode"); ok && mv.Kind == jsonx.KindString {
				mode = mv.Str
			}
			mul, _ := jsonInt64(opObj, "mul")
			if mul == 0 && mode == "weighted_sum" {
				if _, ok := opObj.ObjGet("mul"); !ok {
					mul = 1
				}
			}
			initV, _ := jsonInt64(opObj, "init")
			vv, ok := opObj.ObjGet("vals")
			if !ok || vv.Kind != jsonx.KindArray {
				return nil, fmt.Errorf("op[%d] fold_i64 missing vals", i)
			}
			vals := make([]int64, len(vv.Arr))
			for j, elem := range vv.Arr {
				f, err := elem.Float64()
				if err != nil {
					return nil, fmt.Errorf("op[%d] fold_i64 invalid val", i)
				}
				vals[j] = int64(f)
			}
			res := fb.FoldI64(vals, initV, func(acc, val int64) int64 {
				switch mode {
				case "sum":
					return acc + val
				case "xor":
					return acc ^ (val * mul)
				default:
					return acc + val*mul
				}
			})
			r := jsonx.ObjectVal()
			r.ObjSet("op", jsonx.StringVal("fold_i64"))
			r.ObjSet("result", jsonx.IntVal(res))
			results = append(results, r)

		default:
			return nil, fmt.Errorf("op[%d] unknown op %q", i, opV.Str)
		}
	}

	leaks := fb.AuditLeaks()
	rep := jsonx.ObjectVal()
	rep.ObjSet("results", jsonx.ArrayVal(results))
	rep.ObjSet("active_allocs", jsonx.IntVal(leaks))
	return rep, nil
}

func parsePaddedStruct(obj *jsonx.Value) (PaddedStruct, error) {
	tag, err1 := jsonInt64(obj, "tag")
	val, err2 := jsonFloat64(obj, "value")
	cnt, err3 := jsonInt64(obj, "count")
	flg, err4 := jsonInt64(obj, "flag")
	if err1 != nil || err2 != nil || err3 != nil || err4 != nil {
		return PaddedStruct{}, errors.New("missing or invalid WypnPaddedStruct fields")
	}
	return PaddedStruct{
		Tag:   uint8(tag),
		Value: val,
		Count: int32(cnt),
		Flag:  uint8(flg),
	}, nil
}

func jsonInt64(obj *jsonx.Value, key string) (int64, error) {
	v, ok := obj.ObjGet(key)
	if !ok {
		return 0, fmt.Errorf("missing %s", key)
	}
	if v.Kind != jsonx.KindNumber {
		return 0, fmt.Errorf("%s must be a number", key)
	}
	if v.NumRaw != "" {
		n, err := strconv.ParseInt(v.NumRaw, 10, 64)
		if err == nil {
			return n, nil
		}
		if !strings.ContainsAny(v.NumRaw, ".eE") {
			return 0, err
		}
	}
	f, err := v.Float64()
	if err != nil {
		return 0, err
	}
	return int64(f), nil
}

func jsonUint64(obj *jsonx.Value, key string) (uint64, error) {
	v, ok := obj.ObjGet(key)
	if !ok {
		return 0, fmt.Errorf("missing %s", key)
	}
	if v.NumRaw != "" {
		var u uint64
		for i := 0; i < len(v.NumRaw); i++ {
			c := v.NumRaw[i]
			if c < '0' || c > '9' {
				f, err := v.Float64()
				if err != nil || f < 0 {
					return 0, errors.New("invalid uint64")
				}
				return uint64(f), nil
			}
			u = u*10 + uint64(c-'0')
		}
		return u, nil
	}
	f, err := v.Float64()
	if err != nil || f < 0 {
		return 0, errors.New("invalid uint64")
	}
	return uint64(f), nil
}

func jsonFloat64(obj *jsonx.Value, key string) (float64, error) {
	v, ok := obj.ObjGet(key)
	if !ok {
		return 0, fmt.Errorf("missing %s", key)
	}
	return v.Float64()
}
