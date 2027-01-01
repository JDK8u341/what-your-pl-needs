#ifdef _WIN32
#ifndef _CRT_SECURE_NO_WARNINGS
#define _CRT_SECURE_NO_WARNINGS 1
#endif
#endif

#include "wypn_ffi_fixture.h"

#include <stdlib.h>
#include <string.h>

#ifdef _WIN32
#define WIN32_LEAN_AND_MEAN
#include <windows.h>
#endif

#define WYPN_ALLOC_MAGIC 0x5759504E414C4C4FULL
#define WYPN_FREED_MAGIC 0xDEADDEADDEADDEADULL

typedef struct WypnAllocHdr {
    uint64_t magic;
    uint64_t len;
} WypnAllocHdr;

#ifdef _WIN32
static volatile LONG64 g_active_allocs = 0;
static volatile LONG64 g_double_free_err = 0;

static int64_t atomic_inc_alloc(void) {
    return (int64_t)InterlockedIncrement64(&g_active_allocs);
}
static int64_t atomic_dec_alloc(void) {
    return (int64_t)InterlockedDecrement64(&g_active_allocs);
}
static int64_t atomic_load_allocs(void) {
    return (int64_t)InterlockedCompareExchange64(&g_active_allocs, 0, 0);
}
static void atomic_set_double_free(void) {
    InterlockedExchange64(&g_double_free_err, 1);
}
static int64_t atomic_load_double_free(void) {
    return (int64_t)InterlockedCompareExchange64(&g_double_free_err, 0, 0);
}
static void atomic_reset_all(void) {
    InterlockedExchange64(&g_active_allocs, 0);
    InterlockedExchange64(&g_double_free_err, 0);
}
#else
static int64_t g_active_allocs = 0;
static int64_t g_double_free_err = 0;

static int64_t atomic_inc_alloc(void) {
    return __atomic_add_fetch(&g_active_allocs, 1, __ATOMIC_SEQ_CST);
}
static int64_t atomic_dec_alloc(void) {
    return __atomic_sub_fetch(&g_active_allocs, 1, __ATOMIC_SEQ_CST);
}
static int64_t atomic_load_allocs(void) {
    return __atomic_load_n(&g_active_allocs, __ATOMIC_SEQ_CST);
}
static void atomic_set_double_free(void) {
    __atomic_store_n(&g_double_free_err, 1, __ATOMIC_SEQ_CST);
}
static int64_t atomic_load_double_free(void) {
    return __atomic_load_n(&g_double_free_err, __ATOMIC_SEQ_CST);
}
static void atomic_reset_all(void) {
    __atomic_store_n(&g_active_allocs, 0, __ATOMIC_SEQ_CST);
    __atomic_store_n(&g_double_free_err, 0, __ATOMIC_SEQ_CST);
}
#endif

WYPN_API double wypn_scalar_arith(int32_t a, uint64_t b, double c) {
    return (double)a * 1.5 + (double)(b & 0xFFFFFFFFULL) * 0.25 + c;
}

WYPN_API uint64_t wypn_u64_mix(uint64_t x, uint64_t y) {
    uint64_t z = x ^ (y * 0x9e3779b97f4a7c15ULL);
    z = (z ^ (z >> 30)) * 0xbf58476d1ce4e5b9ULL;
    z = (z ^ (z >> 27)) * 0x94d049bb133111ebULL;
    return z ^ (z >> 31);
}

WYPN_API double wypn_struct_eval_val(WypnPaddedStruct s) {
    double sign = s.flag ? 1.0 : -1.0;
    return sign * (s.value + (double)s.count * 0.5 + (double)s.tag);
}

WYPN_API int32_t wypn_struct_eval_ptr(const WypnPaddedStruct* s, WypnNestedStruct* out) {
    if (!s || !out) {
        return -1;
    }
    out->id = ((uint64_t)s->tag << 32) | (uint32_t)s->count;
    out->inner = *s;
    out->score = wypn_struct_eval_val(*s) * 2.0;
    return 0;
}

WYPN_API int32_t wypn_cstr_upper_len(const char* in_cstr, char* out_buf, size_t out_cap) {
    size_t len;
    size_t i;
    size_t limit;
    if (!in_cstr) {
        return -1;
    }
    len = strlen(in_cstr);
    if (!out_buf && out_cap == 0) {
        return (int32_t)len;
    }
    if (!out_buf || out_cap == 0) {
        return -1;
    }
    limit = len < (out_cap - 1) ? len : (out_cap - 1);
    for (i = 0; i < limit; i++) {
        unsigned char ch = (unsigned char)in_cstr[i];
        if (ch >= 'a' && ch <= 'z') {
            ch = (unsigned char)(ch - ('a' - 'A'));
        }
        out_buf[i] = (char)ch;
    }
    out_buf[limit] = '\0';
    if (out_cap <= len) {
        return -1;
    }
    return (int32_t)len;
}

WYPN_API uint32_t wypn_bytes_xor(const uint8_t* in_buf, size_t len, uint8_t key, uint8_t* out_buf) {
    uint32_t h = 2166136261U;
    size_t i;
    if (len > 0 && (!in_buf || !out_buf)) {
        return 0;
    }
    for (i = 0; i < len; i++) {
        uint8_t b = (uint8_t)(in_buf[i] ^ key);
        out_buf[i] = b;
        h ^= (uint32_t)b;
        h *= 16777619U;
    }
    return h;
}

WYPN_API uint8_t* wypn_alloc_buf(size_t len, uint8_t fill) {
    size_t body = len > 0 ? len : 1;
    WypnAllocHdr* hdr = (WypnAllocHdr*)malloc(sizeof(WypnAllocHdr) + body);
    uint8_t* user_ptr;
    if (!hdr) {
        return NULL;
    }
    hdr->magic = WYPN_ALLOC_MAGIC;
    hdr->len = (uint64_t)len;
    user_ptr = (uint8_t*)(hdr + 1);
    if (len > 0) {
        memset(user_ptr, fill, len);
    } else {
        user_ptr[0] = fill;
    }
    (void)atomic_inc_alloc();
    return user_ptr;
}

WYPN_API void wypn_free_buf(uint8_t* ptr) {
    WypnAllocHdr* hdr;
    if (!ptr) {
        return;
    }
    hdr = ((WypnAllocHdr*)ptr) - 1;
    if (hdr->magic != WYPN_ALLOC_MAGIC) {
        atomic_set_double_free();
        return;
    }
    hdr->magic = WYPN_FREED_MAGIC;
    (void)atomic_dec_alloc();
    free(hdr);
}

WYPN_API int32_t wypn_out_param_div(
    int64_t num,
    int64_t den,
    int64_t* out_quot,
    int64_t* out_rem,
    int32_t* out_err
) {
    if (den == 0 || (num == INT64_MIN && den == -1)) {
        if (out_quot) *out_quot = 0;
        if (out_rem) *out_rem = 0;
        if (out_err) *out_err = 1;
        return -1;
    }
    if (out_quot) *out_quot = num / den;
    if (out_rem) *out_rem = num % den;
    if (out_err) *out_err = 0;
    return 0;
}

WYPN_API int32_t wypn_qsort_structs(
    WypnSortItem* items,
    size_t count,
    int32_t (*cmp)(const WypnSortItem*, const WypnSortItem*, void*),
    void* user_ctx
) {
    size_t gap;
    size_t i;
    size_t j;
    if (!cmp) {
        return -1;
    }
    if (count > 0 && !items) {
        return -1;
    }
    if (count < 2) {
        return 0;
    }
    /* Deterministic O(n log^2 n) Shell/insertion sort without recursion */
    for (gap = count / 2; gap > 0; gap /= 2) {
        for (i = gap; i < count; i++) {
            WypnSortItem tmp = items[i];
            j = i;
            while (j >= gap && cmp(&items[j - gap], &tmp, user_ctx) > 0) {
                items[j] = items[j - gap];
                j -= gap;
            }
            items[j] = tmp;
        }
    }
    return 0;
}

WYPN_API int64_t wypn_fold_i64(
    const int64_t* vals,
    size_t count,
    int64_t init,
    int64_t (*step)(int64_t, int64_t, void*),
    void* user_ctx
) {
    int64_t acc = init;
    size_t i;
    if (!step) {
        return acc;
    }
    if (count > 0 && !vals) {
        return acc;
    }
    for (i = 0; i < count; i++) {
        acc = step(acc, vals[i], user_ctx);
    }
    return acc;
}

WYPN_API int64_t ffi_audit_leaks(void) {
    if (atomic_load_double_free() != 0) {
        int64_t leaks = atomic_load_allocs();
        return leaks > 0 ? leaks : -1;
    }
    return atomic_load_allocs();
}

WYPN_API void wypn_reset_audit(void) {
    atomic_reset_all();
}
