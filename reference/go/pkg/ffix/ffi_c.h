#ifndef WYPN_FFIX_C_H
#define WYPN_FFIX_C_H

#include <stddef.h>
#include <stdint.h>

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

void* ffix_open_lib(const char* path, char* errbuf, size_t errcap);
void* ffix_resolve_sym(void* handle, const char* name);
void  ffix_close_lib(void* handle);

double   ffix_call_scalar_arith(void* fn, int32_t a, uint64_t b, double c);
uint64_t ffix_call_u64_mix(void* fn, uint64_t x, uint64_t y);
double   ffix_call_struct_eval_val(void* fn, WypnPaddedStruct s);
int32_t  ffix_call_struct_eval_ptr(void* fn, const WypnPaddedStruct* s, WypnNestedStruct* out);
int32_t  ffix_call_cstr_upper_len(void* fn, const char* in_cstr, char* out_buf, size_t out_cap);
uint32_t ffix_call_bytes_xor(void* fn, const uint8_t* in_buf, size_t len, uint8_t key, uint8_t* out_buf);
uint8_t* ffix_call_alloc_buf(void* fn, size_t len, uint8_t fill);
void     ffix_call_free_buf(void* fn, uint8_t* ptr);
int32_t  ffix_call_out_param_div(void* fn, int64_t num, int64_t den, int64_t* out_quot, int64_t* out_rem, int32_t* out_err);
int32_t  ffix_call_qsort_structs(void* fn, WypnSortItem* items, size_t count, uint64_t ctx_id);
int64_t  ffix_call_fold_i64(void* fn, const int64_t* vals, size_t count, int64_t init, uint64_t ctx_id);
int64_t  ffix_call_audit_leaks(void* fn);
void     ffix_call_reset_audit(void* fn);

#endif
