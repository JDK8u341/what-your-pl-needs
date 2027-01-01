#include "ffi_c.h"
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#ifdef _WIN32
#define WIN32_LEAN_AND_MEAN
#include <windows.h>
#else
#include <dlfcn.h>
#endif

extern int32_t goSortCmpTrampoline(const WypnSortItem* a, const WypnSortItem* b, void* user_ctx);
extern int64_t goFoldStepTrampoline(int64_t acc, int64_t val, void* user_ctx);

static int32_t c_sort_cmp_bridge(const WypnSortItem* a, const WypnSortItem* b, void* user_ctx) {
    return goSortCmpTrampoline(a, b, user_ctx);
}

static int64_t c_fold_step_bridge(int64_t acc, int64_t val, void* user_ctx) {
    return goFoldStepTrampoline(acc, val, user_ctx);
}

void* ffix_open_lib(const char* path, char* errbuf, size_t errcap) {
    if (!path) {
        if (errbuf && errcap > 0) snprintf(errbuf, errcap, "null library path");
        return NULL;
    }
#ifdef _WIN32
    int wlen = MultiByteToWideChar(CP_UTF8, 0, path, -1, NULL, 0);
    if (wlen <= 0 || wlen > 32768) {
        if (errbuf && errcap > 0) snprintf(errbuf, errcap, "invalid UTF-8 library path");
        return NULL;
    }
    wchar_t wbuf[4096];
    wchar_t* wpath = wbuf;
    wchar_t* heap_w = NULL;
    if (wlen > (int)(sizeof(wbuf) / sizeof(wbuf[0]))) {
        heap_w = (wchar_t*)malloc((size_t)wlen * sizeof(wchar_t));
        if (!heap_w) return NULL;
        wpath = heap_w;
    }
    MultiByteToWideChar(CP_UTF8, 0, path, -1, wpath, wlen);
    HMODULE h = LoadLibraryW(wpath);
    if (heap_w) free(heap_w);
    if (!h) {
        DWORD code = GetLastError();
        if (errbuf && errcap > 0) snprintf(errbuf, errcap, "LoadLibraryW failed (error=%lu)", (unsigned long)code);
        return NULL;
    }
    return (void*)h;
#else
    dlerror();
    void* h = dlopen(path, RTLD_NOW);
    if (!h) {
        const char* msg = dlerror();
        if (errbuf && errcap > 0) snprintf(errbuf, errcap, "dlopen failed: %s", msg ? msg : "unknown error");
        return NULL;
    }
    return h;
#endif
}

void* ffix_resolve_sym(void* handle, const char* name) {
    if (!handle || !name) return NULL;
#ifdef _WIN32
    return (void*)GetProcAddress((HMODULE)handle, name);
#else
    return dlsym(handle, name);
#endif
}

void ffix_close_lib(void* handle) {
    if (!handle) return;
#ifdef _WIN32
    FreeLibrary((HMODULE)handle);
#else
    dlclose(handle);
#endif
}

double ffix_call_scalar_arith(void* fn, int32_t a, uint64_t b, double c) {
    typedef double (*fn_t)(int32_t, uint64_t, double);
    return ((fn_t)fn)(a, b, c);
}

uint64_t ffix_call_u64_mix(void* fn, uint64_t x, uint64_t y) {
    typedef uint64_t (*fn_t)(uint64_t, uint64_t);
    return ((fn_t)fn)(x, y);
}

double ffix_call_struct_eval_val(void* fn, WypnPaddedStruct s) {
    typedef double (*fn_t)(WypnPaddedStruct);
    return ((fn_t)fn)(s);
}

int32_t ffix_call_struct_eval_ptr(void* fn, const WypnPaddedStruct* s, WypnNestedStruct* out) {
    typedef int32_t (*fn_t)(const WypnPaddedStruct*, WypnNestedStruct*);
    return ((fn_t)fn)(s, out);
}

int32_t ffix_call_cstr_upper_len(void* fn, const char* in_cstr, char* out_buf, size_t out_cap) {
    typedef int32_t (*fn_t)(const char*, char*, size_t);
    return ((fn_t)fn)(in_cstr, out_buf, out_cap);
}

uint32_t ffix_call_bytes_xor(void* fn, const uint8_t* in_buf, size_t len, uint8_t key, uint8_t* out_buf) {
    typedef uint32_t (*fn_t)(const uint8_t*, size_t, uint8_t, uint8_t*);
    return ((fn_t)fn)(in_buf, len, key, out_buf);
}

uint8_t* ffix_call_alloc_buf(void* fn, size_t len, uint8_t fill) {
    typedef uint8_t* (*fn_t)(size_t, uint8_t);
    return ((fn_t)fn)(len, fill);
}

void ffix_call_free_buf(void* fn, uint8_t* ptr) {
    typedef void (*fn_t)(uint8_t*);
    ((fn_t)fn)(ptr);
}

int32_t ffix_call_out_param_div(void* fn, int64_t num, int64_t den, int64_t* out_quot, int64_t* out_rem, int32_t* out_err) {
    typedef int32_t (*fn_t)(int64_t, int64_t, int64_t*, int64_t*, int32_t*);
    return ((fn_t)fn)(num, den, out_quot, out_rem, out_err);
}

int32_t ffix_call_qsort_structs(void* fn, WypnSortItem* items, size_t count, uint64_t ctx_id) {
    typedef int32_t (*fn_t)(WypnSortItem*, size_t, int32_t (*)(const WypnSortItem*, const WypnSortItem*, void*), void*);
    return ((fn_t)fn)(items, count, c_sort_cmp_bridge, (void*)(uintptr_t)ctx_id);
}

int64_t ffix_call_fold_i64(void* fn, const int64_t* vals, size_t count, int64_t init, uint64_t ctx_id) {
    typedef int64_t (*fn_t)(const int64_t*, size_t, int64_t, int64_t (*)(int64_t, int64_t, void*), void*);
    return ((fn_t)fn)(vals, count, init, c_fold_step_bridge, (void*)(uintptr_t)ctx_id);
}

int64_t ffix_call_audit_leaks(void* fn) {
    typedef int64_t (*fn_t)(void);
    return ((fn_t)fn)();
}

void ffix_call_reset_audit(void* fn) {
    typedef void (*fn_t)(void);
    ((fn_t)fn)();
}
