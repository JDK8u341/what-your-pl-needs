#ifdef _WIN32
#ifndef _CRT_SECURE_NO_WARNINGS
#define _CRT_SECURE_NO_WARNINGS 1
#endif
#endif

#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#ifdef _WIN32
#define WIN32_LEAN_AND_MEAN
#include <windows.h>
#else
#include <errno.h>
#include <fcntl.h>
#include <sys/file.h>
#include <sys/mman.h>
#include <sys/stat.h>
#include <unistd.h>
#endif

#define RING_MAGIC "WYPNRING"
#define RING_HEADER_SIZE 64U
#define RING_TOTAL_SIZE (1048576U)
#define RING_DEFAULT_CAP (RING_TOTAL_SIZE - RING_HEADER_SIZE)
#define RING_VERSION 1U
#define RING_FLAG_FILE_LOCK 1U
#define RING_MIN_CAP 64U

/* --- Little-endian helpers --- */
static uint32_t read_u32_le(const uint8_t* p) {
    return ((uint32_t)p[0]) |
           ((uint32_t)p[1] << 8) |
           ((uint32_t)p[2] << 16) |
           ((uint32_t)p[3] << 24);
}

static void write_u32_le(uint8_t* p, uint32_t v) {
    p[0] = (uint8_t)(v & 0xFFU);
    p[1] = (uint8_t)((v >> 8) & 0xFFU);
    p[2] = (uint8_t)((v >> 16) & 0xFFU);
    p[3] = (uint8_t)((v >> 24) & 0xFFU);
}

static uint64_t read_u64_le(const uint8_t* p) {
    uint64_t lo = (uint64_t)read_u32_le(p);
    uint64_t hi = (uint64_t)read_u32_le(p + 4);
    return lo | (hi << 32);
}

static void write_u64_le(uint8_t* p, uint64_t v) {
    write_u32_le(p, (uint32_t)(v & 0xFFFFFFFFULL));
    write_u32_le(p + 4, (uint32_t)((v >> 32) & 0xFFFFFFFFULL));
}

/* --- IEEE CRC-32 --- */
static uint32_t crc32_ieee(const uint8_t* data, size_t len) {
    uint32_t crc = 0xFFFFFFFFU;
    size_t i;
    int bit;
    for (i = 0; i < len; i++) {
        crc ^= (uint32_t)data[i];
        for (bit = 0; bit < 8; bit++) {
            if (crc & 1U) {
                crc = (crc >> 1) ^ 0xEDB88320U;
            } else {
                crc >>= 1;
            }
        }
    }
    return ~crc;
}

/* --- Minimal FIPS 180-4 SHA-256 --- */
typedef struct {
    uint32_t state[8];
    uint64_t bitlen;
    uint8_t data[64];
    size_t datalen;
} sha256_ctx;

static uint32_t rotr32(uint32_t x, uint32_t n) {
    return (x >> n) | (x << (32U - n));
}

static void sha256_transform(sha256_ctx* ctx, const uint8_t data[64]) {
    static const uint32_t k[64] = {
        0x428a2f98U, 0x71374491U, 0xb5c0fbcfU, 0xe9b5dba5U, 0x3956c25bU, 0x59f111f1U, 0x923f82a4U, 0xab1c5ed5U,
        0xd807aa98U, 0x12835b01U, 0x243185beU, 0x550c7dc3U, 0x72be5d74U, 0x80deb1feU, 0x9bdc06a7U, 0xc19bf174U,
        0xe49b69c1U, 0xefbe4786U, 0x0fc19dc6U, 0x240ca1ccU, 0x2de92c6fU, 0x4a7484aaU, 0x5cb0a9dcU, 0x76f988daU,
        0x983e5152U, 0xa831c66dU, 0xb00327c8U, 0xbf597fc7U, 0xc6e00bf3U, 0xd5a79147U, 0x06ca6351U, 0x14292967U,
        0x27b70a85U, 0x2e1b2138U, 0x4d2c6dfcU, 0x53380d13U, 0x650a7354U, 0x766a0abbU, 0x81c2c92eU, 0x92722c85U,
        0xa2bfe8a1U, 0xa81a664bU, 0xc24b8b70U, 0xc76c51a3U, 0xd192e819U, 0xd6990624U, 0xf40e3585U, 0x106aa070U,
        0x19a4c116U, 0x1e376c08U, 0x2748774cU, 0x34b0bcb5U, 0x391c0cb3U, 0x4ed8aa4aU, 0x5b9cca4fU, 0x682e6ff3U,
        0x748f82eeU, 0x78a5636fU, 0x84c87814U, 0x8cc70208U, 0x90befffaU, 0xa4506cebU, 0xbef9a3f7U, 0xc67178f2U
    };
    uint32_t m[64];
    uint32_t a, b, c, d, e, f, g, h, t1, t2;
    int i;
    for (i = 0; i < 16; i++) {
        m[i] = ((uint32_t)data[i * 4] << 24) |
               ((uint32_t)data[i * 4 + 1] << 16) |
               ((uint32_t)data[i * 4 + 2] << 8) |
               ((uint32_t)data[i * 4 + 3]);
    }
    for (i = 16; i < 64; i++) {
        uint32_t s0 = rotr32(m[i - 15], 7) ^ rotr32(m[i - 15], 18) ^ (m[i - 15] >> 3);
        uint32_t s1 = rotr32(m[i - 2], 17) ^ rotr32(m[i - 2], 19) ^ (m[i - 2] >> 10);
        m[i] = m[i - 16] + s0 + m[i - 7] + s1;
    }
    a = ctx->state[0]; b = ctx->state[1]; c = ctx->state[2]; d = ctx->state[3];
    e = ctx->state[4]; f = ctx->state[5]; g = ctx->state[6]; h = ctx->state[7];
    for (i = 0; i < 64; i++) {
        uint32_t S1 = rotr32(e, 6) ^ rotr32(e, 11) ^ rotr32(e, 25);
        uint32_t ch = (e & f) ^ ((~e) & g);
        uint32_t S0 = rotr32(a, 2) ^ rotr32(a, 13) ^ rotr32(a, 22);
        uint32_t maj = (a & b) ^ (a & c) ^ (b & c);
        t1 = h + S1 + ch + k[i] + m[i];
        t2 = S0 + maj;
        h = g; g = f; f = e; e = d + t1;
        d = c; c = b; b = a; a = t1 + t2;
    }
    ctx->state[0] += a; ctx->state[1] += b; ctx->state[2] += c; ctx->state[3] += d;
    ctx->state[4] += e; ctx->state[5] += f; ctx->state[6] += g; ctx->state[7] += h;
}

static void sha256_init(sha256_ctx* ctx) {
    ctx->datalen = 0;
    ctx->bitlen = 0;
    ctx->state[0] = 0x6a09e667U;
    ctx->state[1] = 0xbb67ae85U;
    ctx->state[2] = 0x3c6ef372U;
    ctx->state[3] = 0xa54ff53aU;
    ctx->state[4] = 0x510e527fU;
    ctx->state[5] = 0x9b05688cU;
    ctx->state[6] = 0x1f83d9abU;
    ctx->state[7] = 0x5be0cd19U;
}

static void sha256_update(sha256_ctx* ctx, const uint8_t* data, size_t len) {
    size_t i;
    for (i = 0; i < len; i++) {
        ctx->data[ctx->datalen++] = data[i];
        if (ctx->datalen == 64) {
            sha256_transform(ctx, ctx->data);
            ctx->bitlen += 512ULL;
            ctx->datalen = 0;
        }
    }
}

static void sha256_final(sha256_ctx* ctx, uint8_t hash[32]) {
    size_t i = ctx->datalen;
    if (ctx->datalen < 56) {
        ctx->data[i++] = 0x80;
        while (i < 56) ctx->data[i++] = 0x00;
    } else {
        ctx->data[i++] = 0x80;
        while (i < 64) ctx->data[i++] = 0x00;
        sha256_transform(ctx, ctx->data);
        memset(ctx->data, 0, 56);
    }
    ctx->bitlen += (uint64_t)ctx->datalen * 8ULL;
    ctx->data[63] = (uint8_t)(ctx->bitlen);
    ctx->data[62] = (uint8_t)(ctx->bitlen >> 8);
    ctx->data[61] = (uint8_t)(ctx->bitlen >> 16);
    ctx->data[60] = (uint8_t)(ctx->bitlen >> 24);
    ctx->data[59] = (uint8_t)(ctx->bitlen >> 32);
    ctx->data[58] = (uint8_t)(ctx->bitlen >> 40);
    ctx->data[57] = (uint8_t)(ctx->bitlen >> 48);
    ctx->data[56] = (uint8_t)(ctx->bitlen >> 56);
    sha256_transform(ctx, ctx->data);
    for (i = 0; i < 8; i++) {
        hash[i * 4] = (uint8_t)((ctx->state[i] >> 24) & 0xFFU);
        hash[i * 4 + 1] = (uint8_t)((ctx->state[i] >> 16) & 0xFFU);
        hash[i * 4 + 2] = (uint8_t)((ctx->state[i] >> 8) & 0xFFU);
        hash[i * 4 + 3] = (uint8_t)(ctx->state[i] & 0xFFU);
    }
}

/* --- Deterministic SplitMix64 --- */
static uint64_t splitmix64_next(uint64_t* state) {
    uint64_t z;
    *state += 0x9e3779b97f4a7c15ULL;
    z = *state;
    z = (z ^ (z >> 30)) * 0xbf58476d1ce4e5b9ULL;
    z = (z ^ (z >> 27)) * 0x94d049bb133111ebULL;
    return z ^ (z >> 31);
}

static size_t gen_payload(uint64_t seed, uint64_t idx, uint8_t* buf, size_t max_len) {
    uint64_t st = seed ^ (idx * 0x9e3779b97f4a7c15ULL) ^ 0x517cc1b727220a95ULL;
    size_t len = (size_t)(16 + (splitmix64_next(&st) % 240));
    size_t i = 0;
    if (len > max_len) len = max_len;
    while (i < len) {
        uint64_t v = splitmix64_next(&st);
        size_t j;
        for (j = 0; j < 8 && i < len; j++, i++) {
            buf[i] = (uint8_t)((v >> (j * 8)) & 0xFFU);
        }
    }
    return len;
}

static void sleep_brief(void) {
#ifdef _WIN32
    Sleep(1);
#else
    usleep(200);
#endif
}

/* --- Platform File / Lock / Mmap Abstraction --- */
#ifdef _WIN32
typedef HANDLE ring_fd_t;
#define INVALID_RING_FD INVALID_HANDLE_VALUE
#else
typedef int ring_fd_t;
#define INVALID_RING_FD (-1)
#endif

static void platform_close_fd(ring_fd_t fd) {
    if (fd == INVALID_RING_FD) return;
#ifdef _WIN32
    CloseHandle(fd);
#else
    close(fd);
#endif
}

static int platform_lock_ex(ring_fd_t fd) {
#ifdef _WIN32
    OVERLAPPED ov;
    memset(&ov, 0, sizeof(ov));
    return LockFileEx(fd, LOCKFILE_EXCLUSIVE_LOCK, 0, 0xFFFFFFFFU, 0xFFFFFFFFU, &ov) ? 0 : -1;
#else
    while (flock(fd, LOCK_EX) != 0) {
        if (errno != EINTR) return -1;
    }
    return 0;
#endif
}

static int platform_unlock(ring_fd_t fd) {
#ifdef _WIN32
    OVERLAPPED ov;
    memset(&ov, 0, sizeof(ov));
    return UnlockFileEx(fd, 0, 0xFFFFFFFFU, 0xFFFFFFFFU, &ov) ? 0 : -1;
#else
    while (flock(fd, LOCK_UN) != 0) {
        if (errno != EINTR) return -1;
    }
    return 0;
#endif
}

static int platform_pread_all(ring_fd_t fd, uint8_t* buf, size_t len, uint64_t off) {
#ifdef _WIN32
    size_t done = 0;
    while (done < len) {
        OVERLAPPED ov;
        DWORD nread = 0;
        uint64_t cur = off + (uint64_t)done;
        memset(&ov, 0, sizeof(ov));
        ov.Offset = (DWORD)(cur & 0xFFFFFFFFULL);
        ov.OffsetHigh = (DWORD)((cur >> 32) & 0xFFFFFFFFULL);
        if (!ReadFile(fd, buf + done, (DWORD)(len - done), &nread, &ov)) {
            return -1;
        }
        if (nread == 0) return -1;
        done += (size_t)nread;
    }
    return 0;
#else
    size_t done = 0;
    while (done < len) {
        ssize_t n = pread(fd, buf + done, len - done, (off_t)(off + (uint64_t)done));
        if (n < 0) {
            if (errno == EINTR) continue;
            return -1;
        }
        if (n == 0) return -1;
        done += (size_t)n;
    }
    return 0;
#endif
}

static int platform_pwrite_all(ring_fd_t fd, const uint8_t* buf, size_t len, uint64_t off) {
#ifdef _WIN32
    size_t done = 0;
    while (done < len) {
        OVERLAPPED ov;
        DWORD nwritten = 0;
        uint64_t cur = off + (uint64_t)done;
        memset(&ov, 0, sizeof(ov));
        ov.Offset = (DWORD)(cur & 0xFFFFFFFFULL);
        ov.OffsetHigh = (DWORD)((cur >> 32) & 0xFFFFFFFFULL);
        if (!WriteFile(fd, buf + done, (DWORD)(len - done), &nwritten, &ov)) {
            return -1;
        }
        done += (size_t)nwritten;
    }
    return 0;
#else
    size_t done = 0;
    while (done < len) {
        ssize_t n = pwrite(fd, buf + done, len - done, (off_t)(off + (uint64_t)done));
        if (n < 0) {
            if (errno == EINTR) continue;
            return -1;
        }
        done += (size_t)n;
    }
    return 0;
#endif
}

static int platform_get_size(ring_fd_t fd, uint64_t* out_sz) {
#ifdef _WIN32
    LARGE_INTEGER li;
    if (!GetFileSizeEx(fd, &li)) return -1;
    *out_sz = (uint64_t)li.QuadPart;
    return 0;
#else
    struct stat st;
    if (fstat(fd, &st) != 0) return -1;
    *out_sz = (uint64_t)st.st_size;
    return 0;
#endif
}

static int platform_resize(ring_fd_t fd, uint64_t sz) {
#ifdef _WIN32
    LARGE_INTEGER li;
    li.QuadPart = (LONGLONG)sz;
    if (!SetFilePointerEx(fd, li, NULL, FILE_BEGIN)) return -1;
    if (!SetEndOfFile(fd)) return -1;
    return 0;
#else
    return ftruncate(fd, (off_t)sz) == 0 ? 0 : -1;
#endif
}

static uint64_t atomic_load_u64(const uint8_t* ptr) {
#ifdef _WIN32
    return (uint64_t)InterlockedCompareExchange64((volatile LONG64*)ptr, 0, 0);
#else
    return __atomic_load_n((const uint64_t*)ptr, __ATOMIC_ACQUIRE);
#endif
}

static void atomic_store_u64(uint8_t* ptr, uint64_t val) {
#ifdef _WIN32
    InterlockedExchange64((volatile LONG64*)ptr, (LONG64)val);
#else
    __atomic_store_n((uint64_t*)ptr, val, __ATOMIC_RELEASE);
#endif
}

static void ring_mem_write(uint8_t* data_base, uint64_t cap, uint64_t head, const uint8_t* src, size_t len) {
    uint64_t pos = head % cap;
    size_t first = (size_t)(cap - pos);
    if (first >= len) {
        memcpy(data_base + pos, src, len);
    } else {
        memcpy(data_base + pos, src, first);
        memcpy(data_base, src + first, len - first);
    }
}

static void ring_mem_read(const uint8_t* data_base, uint64_t cap, uint64_t tail, uint8_t* dst, size_t len) {
    uint64_t pos = tail % cap;
    size_t first = (size_t)(cap - pos);
    if (first >= len) {
        memcpy(dst, data_base + pos, len);
    } else {
        memcpy(dst, data_base + pos, first);
        memcpy(dst + first, data_base, len - first);
    }
}

static int ring_fd_write(ring_fd_t fd, uint64_t cap, uint64_t head, const uint8_t* src, size_t len) {
    uint64_t pos = head % cap;
    size_t first = (size_t)(cap - pos);
    if (first >= len) {
        return platform_pwrite_all(fd, src, len, RING_HEADER_SIZE + pos);
    }
    if (platform_pwrite_all(fd, src, first, RING_HEADER_SIZE + pos) != 0) return -1;
    return platform_pwrite_all(fd, src + first, len - first, RING_HEADER_SIZE);
}

static int ring_fd_read(ring_fd_t fd, uint64_t cap, uint64_t tail, uint8_t* dst, size_t len) {
    uint64_t pos = tail % cap;
    size_t first = (size_t)(cap - pos);
    if (first >= len) {
        return platform_pread_all(fd, dst, len, RING_HEADER_SIZE + pos);
    }
    if (platform_pread_all(fd, dst, first, RING_HEADER_SIZE + pos) != 0) return -1;
    return platform_pread_all(fd, dst + first, len - first, RING_HEADER_SIZE);
}

static void init_header_bytes(uint8_t hdr[RING_HEADER_SIZE], uint32_t flags, uint64_t cap) {
    memset(hdr, 0, RING_HEADER_SIZE);
    memcpy(hdr, RING_MAGIC, 8);
    write_u32_le(hdr + 8, RING_VERSION);
    write_u32_le(hdr + 12, flags);
    write_u64_le(hdr + 16, cap);
    write_u64_le(hdr + 24, 0);
    write_u64_le(hdr + 32, 0);
}

static int validate_ring_header(
    const uint8_t* hdr,
    uint64_t fsize,
    int is_file_lock,
    uint64_t head,
    uint64_t tail,
    uint64_t* out_cap
) {
    uint32_t ver;
    uint32_t flags;
    uint32_t expected_flag;
    uint64_t cap;

    if (fsize < RING_HEADER_SIZE + RING_MIN_CAP) {
        fprintf(stderr, "ring file too small (%llu bytes)\n", (unsigned long long)fsize);
        return -1;
    }
    if (memcmp(hdr, RING_MAGIC, 8) != 0) {
        fprintf(stderr, "invalid ring magic\n");
        return -1;
    }
    ver = read_u32_le(hdr + 8);
    if (ver != RING_VERSION) {
        fprintf(stderr, "unsupported ring version %u\n", ver);
        return -1;
    }
    flags = read_u32_le(hdr + 12);
    expected_flag = is_file_lock ? RING_FLAG_FILE_LOCK : 0U;
    if ((flags & RING_FLAG_FILE_LOCK) != expected_flag) {
        fprintf(stderr, "sync-mode flag mismatch (hdr flags=0x%x, expected bit0=%u)\n", flags, expected_flag);
        return -1;
    }
    cap = read_u64_le(hdr + 16);
    if (cap < RING_MIN_CAP || cap > fsize - RING_HEADER_SIZE) {
        fprintf(stderr, "invalid ring capacity %llu (fsize=%llu)\n",
                (unsigned long long)cap, (unsigned long long)fsize);
        return -1;
    }
    if (head < tail || (head - tail) > cap) {
        fprintf(stderr, "corrupt ring cursors: head=%llu tail=%llu cap=%llu\n",
                (unsigned long long)head, (unsigned long long)tail, (unsigned long long)cap);
        return -1;
    }
    if (out_cap) *out_cap = cap;
    return 0;
}

static int write_sha_file(const char* path, const uint8_t hash[32]) {
    static const char hex[] = "0123456789abcdef";
    char out[66];
    int i;
    FILE* f;
    for (i = 0; i < 32; i++) {
        out[i * 2] = hex[(hash[i] >> 4) & 0xF];
        out[i * 2 + 1] = hex[hash[i] & 0xF];
    }
    out[64] = '\n';
    out[65] = '\0';
    f = fopen(path, "wb");
    if (!f) return -1;
    fwrite(out, 1, 65, f);
    fclose(f);
    return 0;
}

int main(int argc, char** argv) {
    const char* ring_file = NULL;
    const char* mode = NULL;
    const char* sync_mode = "mmap-atomic";
    const char* out_sha = NULL;
    uint64_t count = 0;
    uint64_t seed = 1;
    int has_count = 0;
    int i;

    for (i = 1; i < argc; i++) {
        const char* a = argv[i];
        if (strcmp(a, "--ring-file") == 0 && i + 1 < argc) {
            ring_file = argv[++i];
        } else if (strcmp(a, "--mode") == 0 && i + 1 < argc) {
            mode = argv[++i];
        } else if (strcmp(a, "--sync-mode") == 0 && i + 1 < argc) {
            sync_mode = argv[++i];
        } else if (strcmp(a, "--count") == 0 && i + 1 < argc) {
            count = strtoull(argv[++i], NULL, 10);
            has_count = 1;
        } else if (strcmp(a, "--seed") == 0 && i + 1 < argc) {
            seed = strtoull(argv[++i], NULL, 10);
        } else if (strcmp(a, "--out-sha") == 0 && i + 1 < argc) {
            out_sha = argv[++i];
        } else {
            fprintf(stderr, "unknown or incomplete argument: %s\n", a);
            return 2;
        }
    }

    if (!ring_file || !mode || !has_count || !out_sha) {
        fprintf(stderr, "usage: ringbuf_c_helper --ring-file <path> --mode produce|consume --sync-mode mmap-atomic|file-lock --count <N> --seed <S> --out-sha <path>\n");
        return 2;
    }

    int is_produce = (strcmp(mode, "produce") == 0);
    int is_consume = (strcmp(mode, "consume") == 0);
    if (!is_produce && !is_consume) {
        fprintf(stderr, "invalid --mode: %s\n", mode);
        return 2;
    }
    int is_file_lock = (strcmp(sync_mode, "file-lock") == 0);
    int is_mmap = (strcmp(sync_mode, "mmap-atomic") == 0);
    if (!is_file_lock && !is_mmap) {
        fprintf(stderr, "invalid --sync-mode: %s\n", sync_mode);
        return 2;
    }

    ring_fd_t fd = INVALID_RING_FD;
    int retries = 0;
    for (;;) {
#ifdef _WIN32
        DWORD disp = is_produce ? OPEN_ALWAYS : OPEN_EXISTING;
        fd = CreateFileA(
            ring_file,
            GENERIC_READ | GENERIC_WRITE,
            FILE_SHARE_READ | FILE_SHARE_WRITE,
            NULL,
            disp,
            FILE_ATTRIBUTE_NORMAL,
            NULL
        );
#else
        int oflags = O_RDWR | (is_produce ? O_CREAT : 0);
        fd = open(ring_file, oflags, 0644);
#endif
        if (fd != INVALID_RING_FD) break;
        if (is_produce || retries++ > 5000) {
            fprintf(stderr, "failed to open ring file %s\n", ring_file);
            return 1;
        }
        sleep_brief();
    }

    uint64_t fsize = 0;
    if (is_produce) {
        if (is_file_lock) (void)platform_lock_ex(fd);
        if (platform_get_size(fd, &fsize) != 0) {
            if (is_file_lock) (void)platform_unlock(fd);
            platform_close_fd(fd);
            fprintf(stderr, "failed to stat ring file\n");
            return 1;
        }
        if (fsize < RING_TOTAL_SIZE) {
            uint8_t hdr[RING_HEADER_SIZE];
            if (platform_resize(fd, RING_TOTAL_SIZE) != 0) {
                if (is_file_lock) (void)platform_unlock(fd);
                platform_close_fd(fd);
                fprintf(stderr, "failed to resize ring file\n");
                return 1;
            }
            init_header_bytes(hdr, is_file_lock ? RING_FLAG_FILE_LOCK : 0U, RING_DEFAULT_CAP);
            if (platform_pwrite_all(fd, hdr, RING_HEADER_SIZE, 0) != 0) {
                if (is_file_lock) (void)platform_unlock(fd);
                platform_close_fd(fd);
                fprintf(stderr, "failed to write ring header\n");
                return 1;
            }
            fsize = RING_TOTAL_SIZE;
        } else {
            uint8_t hdr[RING_HEADER_SIZE];
            if (platform_pread_all(fd, hdr, RING_HEADER_SIZE, 0) != 0) {
                if (is_file_lock) (void)platform_unlock(fd);
                platform_close_fd(fd);
                fprintf(stderr, "failed to read ring header\n");
                return 1;
            }
            if (memcmp(hdr, RING_MAGIC, 8) != 0) {
                init_header_bytes(hdr, is_file_lock ? RING_FLAG_FILE_LOCK : 0U, fsize - RING_HEADER_SIZE);
                if (platform_pwrite_all(fd, hdr, RING_HEADER_SIZE, 0) != 0) {
                    if (is_file_lock) (void)platform_unlock(fd);
                    platform_close_fd(fd);
                    fprintf(stderr, "failed to initialize ring header\n");
                    return 1;
                }
            } else {
                uint64_t h0 = read_u64_le(hdr + 24);
                uint64_t t0 = read_u64_le(hdr + 32);
                if (validate_ring_header(hdr, fsize, is_file_lock, h0, t0, NULL) != 0) {
                    if (is_file_lock) (void)platform_unlock(fd);
                    platform_close_fd(fd);
                    return 1;
                }
            }
        }
        if (is_file_lock) (void)platform_unlock(fd);
    } else {
        retries = 0;
        for (;;) {
            if (platform_get_size(fd, &fsize) == 0 && fsize >= RING_HEADER_SIZE + RING_MIN_CAP) {
                uint8_t hdr[RING_HEADER_SIZE];
                if (platform_pread_all(fd, hdr, RING_HEADER_SIZE, 0) == 0 && memcmp(hdr, RING_MAGIC, 8) == 0) {
                    uint64_t h0 = read_u64_le(hdr + 24);
                    uint64_t t0 = read_u64_le(hdr + 32);
                    if (validate_ring_header(hdr, fsize, is_file_lock, h0, t0, NULL) != 0) {
                        platform_close_fd(fd);
                        return 1;
                    }
                    break;
                }
            }
            if (retries++ > 5000) {
                platform_close_fd(fd);
                fprintf(stderr, "timed out waiting for valid ring header\n");
                return 1;
            }
            sleep_brief();
        }
    }

    sha256_ctx sctx;
    sha256_init(&sctx);

    if (is_mmap) {
        uint8_t* map_base = NULL;
        int rc = 0;
#ifdef _WIN32
        HANDLE hMap = CreateFileMappingA(fd, NULL, PAGE_READWRITE, 0, 0, NULL);
        if (!hMap) {
            fprintf(stderr, "CreateFileMappingA failed\n");
            CloseHandle(fd);
            return 1;
        }
        map_base = (uint8_t*)MapViewOfFile(hMap, FILE_MAP_ALL_ACCESS, 0, 0, (SIZE_T)fsize);
        if (!map_base) {
            fprintf(stderr, "MapViewOfFile failed\n");
            CloseHandle(hMap);
            CloseHandle(fd);
            return 1;
        }
#else
        map_base = (uint8_t*)mmap(NULL, (size_t)fsize, PROT_READ | PROT_WRITE, MAP_SHARED, fd, 0);
        if (map_base == MAP_FAILED) {
            fprintf(stderr, "mmap failed\n");
            close(fd);
            return 1;
        }
#endif
        uint64_t cap = 0;
        uint64_t init_head = atomic_load_u64(map_base + 24);
        uint64_t init_tail = atomic_load_u64(map_base + 32);
        if (validate_ring_header(map_base, fsize, 0, init_head, init_tail, &cap) != 0) {
            rc = 1;
        } else {
            uint8_t* data_base = map_base + RING_HEADER_SIZE;
            uint8_t payload[512];
            uint8_t frame_hdr[8];
            uint64_t idx;

            if (is_produce) {
                uint64_t head = init_head;
                for (idx = 0; idx < count; idx++) {
                    size_t plen = gen_payload(seed, idx, payload, sizeof(payload));
                    uint32_t crc = crc32_ieee(payload, plen);
                    size_t need = 8U + plen;
                    int wait_iters = 0;
                    write_u32_le(frame_hdr, (uint32_t)plen);
                    write_u32_le(frame_hdr + 4, crc);
                    for (;;) {
                        uint64_t tail = atomic_load_u64(map_base + 32);
                        if (head < tail || (head - tail) > cap) {
                            fprintf(stderr, "corrupt ring cursors during produce: head=%llu tail=%llu cap=%llu\n",
                                    (unsigned long long)head, (unsigned long long)tail, (unsigned long long)cap);
                            rc = 1;
                            break;
                        }
                        if (cap - (head - tail) >= need) break;
                        if (++wait_iters > 100000) {
                            fprintf(stderr, "producer timed out waiting for ring space\n");
                            rc = 1;
                            break;
                        }
                        sleep_brief();
                    }
                    if (rc != 0) break;
                    ring_mem_write(data_base, cap, head, frame_hdr, 8U);
                    ring_mem_write(data_base, cap, head + 8U, payload, plen);
                    head += (uint64_t)need;
                    atomic_store_u64(map_base + 24, head);
                    sha256_update(&sctx, payload, plen);
                }
            } else {
                uint64_t tail = init_tail;
                for (idx = 0; idx < count; idx++) {
                    int wait_iters = 0;
                    uint32_t plen;
                    uint32_t expected_crc;
                    uint32_t got_crc;
                    uint8_t* dyn_buf = NULL;
                    uint8_t* pbuf = payload;
                    for (;;) {
                        uint64_t head = atomic_load_u64(map_base + 24);
                        if (head < tail || (head - tail) > cap) {
                            fprintf(stderr, "corrupt ring cursors during consume: head=%llu tail=%llu cap=%llu\n",
                                    (unsigned long long)head, (unsigned long long)tail, (unsigned long long)cap);
                            rc = 1;
                            break;
                        }
                        if (head - tail >= 8U) break;
                        if (++wait_iters > 100000) {
                            fprintf(stderr, "consumer timed out waiting for frame header\n");
                            rc = 1;
                            break;
                        }
                        sleep_brief();
                    }
                    if (rc != 0) break;
                    ring_mem_read(data_base, cap, tail, frame_hdr, 8U);
                    plen = read_u32_le(frame_hdr);
                    expected_crc = read_u32_le(frame_hdr + 4);
                    if (plen > cap - 8U) {
                        fprintf(stderr, "invalid frame len %u\n", plen);
                        rc = 1;
                        break;
                    }
                    wait_iters = 0;
                    for (;;) {
                        uint64_t head = atomic_load_u64(map_base + 24);
                        if (head < tail || (head - tail) > cap) {
                            fprintf(stderr, "corrupt ring cursors waiting for payload: head=%llu tail=%llu cap=%llu\n",
                                    (unsigned long long)head, (unsigned long long)tail, (unsigned long long)cap);
                            rc = 1;
                            break;
                        }
                        if (head - tail >= 8U + (uint64_t)plen) break;
                        if (++wait_iters > 100000) {
                            fprintf(stderr, "consumer timed out waiting for frame payload\n");
                            rc = 1;
                            break;
                        }
                        sleep_brief();
                    }
                    if (rc != 0) break;
                    if (plen > sizeof(payload)) {
                        dyn_buf = (uint8_t*)malloc(plen);
                        if (!dyn_buf) {
                            rc = 1;
                            break;
                        }
                        pbuf = dyn_buf;
                    }
                    ring_mem_read(data_base, cap, tail + 8U, pbuf, plen);
                    got_crc = crc32_ieee(pbuf, plen);
                    if (got_crc != expected_crc) {
                        fprintf(stderr, "crc32 mismatch at frame %llu: got 0x%08x want 0x%08x\n",
                                (unsigned long long)idx, got_crc, expected_crc);
                        free(dyn_buf);
                        rc = 1;
                        break;
                    }
                    tail += 8U + (uint64_t)plen;
                    atomic_store_u64(map_base + 32, tail);
                    sha256_update(&sctx, pbuf, plen);
                    free(dyn_buf);
                }
            }
        }

#ifdef _WIN32
        if (rc == 0) FlushViewOfFile(map_base, 0);
        UnmapViewOfFile(map_base);
        CloseHandle(hMap);
        CloseHandle(fd);
#else
        if (rc == 0) msync(map_base, (size_t)fsize, MS_SYNC);
        munmap(map_base, (size_t)fsize);
        close(fd);
#endif
        if (rc != 0) return rc;
    } else {
        /* file-lock mode */
        uint8_t hdr[RING_HEADER_SIZE];
        uint8_t payload[512];
        uint8_t frame_hdr[8];
        uint64_t idx;
        int rc = 0;

        for (idx = 0; idx < count && rc == 0; idx++) {
            if (is_produce) {
                size_t plen = gen_payload(seed, idx, payload, sizeof(payload));
                uint32_t crc = crc32_ieee(payload, plen);
                size_t need = 8U + plen;
                int wait_iters = 0;
                write_u32_le(frame_hdr, (uint32_t)plen);
                write_u32_le(frame_hdr + 4, crc);
                for (;;) {
                    uint64_t cap, head, tail;
                    if (platform_lock_ex(fd) != 0) { rc = 1; break; }
                    if (platform_get_size(fd, &fsize) != 0 ||
                        platform_pread_all(fd, hdr, RING_HEADER_SIZE, 0) != 0) {
                        platform_unlock(fd);
                        rc = 1;
                        break;
                    }
                    head = read_u64_le(hdr + 24);
                    tail = read_u64_le(hdr + 32);
                    if (validate_ring_header(hdr, fsize, 1, head, tail, &cap) != 0) {
                        platform_unlock(fd);
                        rc = 1;
                        break;
                    }
                    if (cap - (head - tail) >= need) {
                        if (ring_fd_write(fd, cap, head, frame_hdr, 8U) != 0 ||
                            ring_fd_write(fd, cap, head + 8U, payload, plen) != 0) {
                            platform_unlock(fd);
                            rc = 1;
                            break;
                        }
                        write_u64_le(hdr + 24, head + (uint64_t)need);
                        if (platform_pwrite_all(fd, hdr + 24, 8U, 24) != 0) {
                            platform_unlock(fd);
                            rc = 1;
                            break;
                        }
                        platform_unlock(fd);
                        break;
                    }
                    platform_unlock(fd);
                    if (++wait_iters > 100000) {
                        fprintf(stderr, "file-lock producer timed out\n");
                        rc = 1;
                        break;
                    }
                    sleep_brief();
                }
                if (rc == 0) sha256_update(&sctx, payload, plen);
            } else {
                int wait_iters = 0;
                uint32_t plen = 0;
                uint8_t* dyn_buf = NULL;
                uint8_t* pbuf = payload;
                for (;;) {
                    uint64_t cap, head, tail;
                    if (platform_lock_ex(fd) != 0) { rc = 1; break; }
                    if (platform_get_size(fd, &fsize) != 0 ||
                        platform_pread_all(fd, hdr, RING_HEADER_SIZE, 0) != 0) {
                        platform_unlock(fd);
                        rc = 1;
                        break;
                    }
                    head = read_u64_le(hdr + 24);
                    tail = read_u64_le(hdr + 32);
                    if (validate_ring_header(hdr, fsize, 1, head, tail, &cap) != 0) {
                        platform_unlock(fd);
                        rc = 1;
                        break;
                    }
                    if (head - tail >= 8U) {
                        uint32_t expected_crc, got_crc;
                        if (ring_fd_read(fd, cap, tail, frame_hdr, 8U) != 0) {
                            platform_unlock(fd);
                            rc = 1;
                            break;
                        }
                        plen = read_u32_le(frame_hdr);
                        expected_crc = read_u32_le(frame_hdr + 4);
                        if (plen > cap - 8U) {
                            platform_unlock(fd);
                            fprintf(stderr, "invalid frame len %u\n", plen);
                            rc = 1;
                            break;
                        }
                        if (head - tail >= 8U + (uint64_t)plen) {
                            if (plen > sizeof(payload)) {
                                dyn_buf = (uint8_t*)malloc(plen);
                                if (!dyn_buf) {
                                    platform_unlock(fd);
                                    rc = 1;
                                    break;
                                }
                                pbuf = dyn_buf;
                            }
                            if (ring_fd_read(fd, cap, tail + 8U, pbuf, plen) != 0) {
                                free(dyn_buf);
                                platform_unlock(fd);
                                rc = 1;
                                break;
                            }
                            got_crc = crc32_ieee(pbuf, plen);
                            if (got_crc != expected_crc) {
                                fprintf(stderr, "crc32 mismatch at frame %llu\n", (unsigned long long)idx);
                                free(dyn_buf);
                                platform_unlock(fd);
                                rc = 1;
                                break;
                            }
                            write_u64_le(hdr + 32, tail + 8U + (uint64_t)plen);
                            if (platform_pwrite_all(fd, hdr + 32, 8U, 32) != 0) {
                                free(dyn_buf);
                                platform_unlock(fd);
                                rc = 1;
                                break;
                            }
                            platform_unlock(fd);
                            break;
                        }
                    }
                    platform_unlock(fd);
                    if (++wait_iters > 100000) {
                        fprintf(stderr, "file-lock consumer timed out\n");
                        rc = 1;
                        break;
                    }
                    sleep_brief();
                }
                if (rc == 0) {
                    sha256_update(&sctx, pbuf, plen);
                }
                free(dyn_buf);
            }
        }
        platform_close_fd(fd);
        if (rc != 0) return rc;
    }

    uint8_t digest[32];
    sha256_final(&sctx, digest);
    if (write_sha_file(out_sha, digest) != 0) {
        fprintf(stderr, "failed to write --out-sha %s\n", out_sha);
        return 1;
    }
    return 0;
}
