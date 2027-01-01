#ifndef WYPN_FFI_FIXTURE_H
#define WYPN_FFI_FIXTURE_H

#include <stddef.h>
#include <stdint.h>

#ifdef _WIN32
#define WYPN_API __declspec(dllexport)
#else
#define WYPN_API __attribute__((visibility("default")))
#endif

#ifdef __cplusplus
extern "C" {
#endif

typedef struct WypnPaddedStruct {
    uint8_t tag;
    double value;
    int32_t count;
    uint8_t flag;
} WypnPaddedStruct;

typedef struct WypnNestedStruct {
    uint64_t id;
    WypnPaddedStruct inner;
    double score;
} WypnNestedStruct;

typedef struct WypnSortItem {
    int32_t key;
    uint32_t flags;
    double weight;
} WypnSortItem;

WYPN_API double wypn_scalar_arith(int32_t a, uint64_t b, double c);
WYPN_API uint64_t wypn_u64_mix(uint64_t x, uint64_t y);
WYPN_API double wypn_struct_eval_val(WypnPaddedStruct s);
WYPN_API int32_t wypn_struct_eval_ptr(const WypnPaddedStruct* s, WypnNestedStruct* out);
WYPN_API int32_t wypn_cstr_upper_len(const char* in_cstr, char* out_buf, size_t out_cap);
WYPN_API uint32_t wypn_bytes_xor(const uint8_t* in_buf, size_t len, uint8_t key, uint8_t* out_buf);
WYPN_API uint8_t* wypn_alloc_buf(size_t len, uint8_t fill);
WYPN_API void wypn_free_buf(uint8_t* ptr);
WYPN_API int32_t wypn_out_param_div(int64_t num, int64_t den, int64_t* out_quot, int64_t* out_rem, int32_t* out_err);
WYPN_API int32_t wypn_qsort_structs(
    WypnSortItem* items,
    size_t count,
    int32_t (*cmp)(const WypnSortItem*, const WypnSortItem*, void*),
    void* user_ctx
);
WYPN_API int64_t wypn_fold_i64(
    const int64_t* vals,
    size_t count,
    int64_t init,
    int64_t (*step)(int64_t, int64_t, void*),
    void* user_ctx
);
WYPN_API int64_t ffi_audit_leaks(void);
WYPN_API void wypn_reset_audit(void);

#ifdef __cplusplus
}
#endif

#endif /* WYPN_FFI_FIXTURE_H */
