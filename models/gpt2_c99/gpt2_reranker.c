#define _POSIX_C_SOURCE 200809L

#include "../../include/ime_reranker.h"

#include <fcntl.h>
#include <math.h>
#include <pthread.h>
#include <stddef.h>
#include <stdint.h>
#include <stdlib.h>
#include <string.h>
#include <sys/mman.h>
#include <sys/stat.h>
#include <unistd.h>

#if defined(__AVX2__) && defined(__FMA__)
#include <immintrin.h>
#endif

#if defined(_OPENMP)
#include <omp.h>
#endif

#define GPT2_MAGIC "GPT2Q801"
#define GPT2_HEADER_SIZE 64u
#define MAX_CTX_CHARS 48
#define MAX_PREFIX_TOKS (MAX_CTX_CHARS + 1) /* [BOS] + <=48 chars = 49 */
#define MAX_CAND_CHARS 8
#define MAX_TREE_DEPTH (MAX_CAND_CHARS - 1)
#define MAX_SEQ_LEN (MAX_PREFIX_TOKS + MAX_CAND_CHARS)
#define MAX_BATCH 16
#define MAX_EVAL_CANDS 64
#define MAX_BRANCHES 16
#define PRED_BRANCHES 6
#ifndef GPT2_OMP_THREADS
#define GPT2_OMP_THREADS 8
#endif

typedef struct {
    uint32_t cp;
    uint32_t id;
} char_map_entry;

typedef struct {
    const float* scales;
    const int8_t* data;
    uint32_t rows;
    uint32_t cols;
} q8_mat;

typedef struct {
    const float* ln1_w;
    const float* ln1_b;
    const float* c_attn_b;
    q8_mat c_attn_w; /* [3*H, H] */
    const float* c_proj_b;
    q8_mat c_proj_w; /* [H, H] */
    const float* ln2_w;
    const float* ln2_b;
    const float* c_fc_b;
    q8_mat c_fc_w;   /* [I, H] */
    const float* c_mlp_b;
    q8_mat c_mlp_w;  /* [H, I] */
} gpt2_layer;

typedef struct {
    int initialized;
    int fd;
    void* map_base;
    size_t map_size;

    uint32_t vocab_size;
    uint32_t hidden_size;
    uint32_t inter_size;
    uint32_t num_layers;
    uint32_t num_heads;
    uint32_t head_dim;
    uint32_t max_pos;
    uint32_t bos_id;
    uint32_t unk_id;
    uint32_t char_map_count;

    const char_map_entry* char_map;
    uint32_t* id_to_cp; /* [vocab_size] reverse lookup for next-word prediction */
    q8_mat wte;
    const float* wpe;
    gpt2_layer* layers;
    const float* ln_f_w;
    const float* ln_f_b;

    /* Persistent incremental prefix KV-Cache */
    uint32_t cached_ids[MAX_PREFIX_TOKS];
    uint32_t cached_len;
    float* kv_k;           /* [L * MAX_SEQ_LEN * H] */
    float* kv_v;           /* [L * MAX_SEQ_LEN * H] */
    float* cached_last_h;  /* [H] final norm hidden state at cached_len-1 */
    float cached_lse0;
    int cached_lse0_valid;

    /* Pre-allocated scratch buffers (zero heap allocs during ime_rerank) */
    float* scratch_buf;
    int8_t* xq_buf;    /* [MAX_BATCH * max(I, H)] dynamically quantized activations */
    float xq_scales[MAX_BATCH * 32]; /* up to 32 quantization blocks per batch item */
    float* x;          /* [MAX_BATCH * H] */
    float* ln_buf;     /* [MAX_BATCH * H] */
    float* qkv;        /* [MAX_BATCH * 3 * H] */
    float* attn_out;   /* [MAX_BATCH * H] */
    float* proj;       /* [MAX_BATCH * H] */
    float* ff_mid;     /* [MAX_BATCH * I] */
    float* branch_h;   /* [MAX_BRANCHES * H] */
    float* tree_kv_k;  /* [L * MAX_TREE_DEPTH * MAX_BRANCHES * H] */
    float* tree_kv_v;  /* [L * MAX_TREE_DEPTH * MAX_BRANCHES * H] */
    float* att_scores; /* [MAX_SEQ_LEN] */
} gpt2_state;

static pthread_mutex_t g_mu = PTHREAD_MUTEX_INITIALIZER;
static gpt2_state g_st = { .initialized = 0, .fd = -1 };

static uint32_t read_u32_le(const uint8_t* p) {
    return (uint32_t)p[0] | ((uint32_t)p[1] << 8) | ((uint32_t)p[2] << 16) | ((uint32_t)p[3] << 24);
}

static size_t align64(size_t off) {
    return (off + 63u) & ~(size_t)63u;
}

static uint32_t next_utf8_cp(const char** ptr) {
    const unsigned char* s = (const unsigned char*)(*ptr);
    unsigned char c0 = s[0];
    if (c0 == 0) return 0;
    if (c0 < 0x80u) {
        *ptr += 1;
        return (uint32_t)c0;
    }
    if ((c0 & 0xE0u) == 0xC0u && s[1] != 0) {
        uint32_t cp = ((uint32_t)(c0 & 0x1Fu) << 6) | (uint32_t)(s[1] & 0x3Fu);
        *ptr += 2;
        return cp;
    }
    if ((c0 & 0xF0u) == 0xE0u && s[1] != 0 && s[2] != 0) {
        uint32_t cp = ((uint32_t)(c0 & 0x0Fu) << 12) |
                      ((uint32_t)(s[1] & 0x3Fu) << 6) |
                      (uint32_t)(s[2] & 0x3Fu);
        *ptr += 3;
        return cp;
    }
    if ((c0 & 0xF8u) == 0xF0u && s[1] != 0 && s[2] != 0 && s[3] != 0) {
        uint32_t cp = ((uint32_t)(c0 & 0x07u) << 18) |
                      ((uint32_t)(s[1] & 0x3Fu) << 12) |
                      ((uint32_t)(s[2] & 0x3Fu) << 6) |
                      (uint32_t)(s[3] & 0x3Fu);
        *ptr += 4;
        return cp;
    }
    *ptr += 1;
    return 0xFFFDu;
}

static uint32_t lookup_char_id(const gpt2_state* st, uint32_t cp) {
    if (cp >= 'A' && cp <= 'Z') {
        cp = cp - 'A' + 'a';
    }
    uint32_t lo = 0;
    uint32_t hi = st->char_map_count;
    while (lo < hi) {
        uint32_t mid = lo + ((hi - lo) >> 1);
        uint32_t mcp = st->char_map[mid].cp;
        if (mcp == cp) return st->char_map[mid].id;
        if (mcp < cp) lo = mid + 1;
        else hi = mid;
    }
    return st->unk_id;
}

#if defined(__AVX2__) && defined(__FMA__)
static inline float hsum256_ps(__m256 v) {
    __m128 hi = _mm256_extractf128_ps(v, 1);
    __m128 lo = _mm256_castps256_ps128(v);
    __m128 s = _mm_add_ps(lo, hi);
    s = _mm_hadd_ps(s, s);
    s = _mm_hadd_ps(s, s);
    return _mm_cvtss_f32(s);
}

static inline int32_t hsum256_epi32(__m256i v) {
    __m128i hi = _mm256_extracti128_si256(v, 1);
    __m128i lo = _mm256_castsi256_si128(v);
    __m128i s = _mm_add_epi32(lo, hi);
    s = _mm_add_epi32(s, _mm_srli_si128(s, 8));
    s = _mm_add_epi32(s, _mm_srli_si128(s, 4));
    return _mm_cvtsi128_si32(s);
}
#endif

static inline float dot_f32_f32(const float* a, const float* b, uint32_t n) {
#if defined(__AVX2__) && defined(__FMA__)
    __m256 acc0 = _mm256_setzero_ps();
    __m256 acc1 = _mm256_setzero_ps();
    uint32_t i = 0;
    for (; i + 16u <= n; i += 16u) {
        acc0 = _mm256_fmadd_ps(_mm256_loadu_ps(a + i),      _mm256_loadu_ps(b + i),      acc0);
        acc1 = _mm256_fmadd_ps(_mm256_loadu_ps(a + i + 8u), _mm256_loadu_ps(b + i + 8u), acc1);
    }
    acc0 = _mm256_add_ps(acc0, acc1);
    for (; i + 8u <= n; i += 8u) {
        acc0 = _mm256_fmadd_ps(_mm256_loadu_ps(a + i), _mm256_loadu_ps(b + i), acc0);
    }
    float sum = hsum256_ps(acc0);
    for (; i < n; i++) sum += a[i] * b[i];
    return sum;
#else
    float sum = 0.0f;
    for (uint32_t i = 0; i < n; i++) sum += a[i] * b[i];
    return sum;
#endif
}

static inline float dot_f32_i8(const float* x, const int8_t* w, uint32_t n) {
#if defined(__AVX2__) && defined(__FMA__)
    __m256 acc0 = _mm256_setzero_ps();
    __m256 acc1 = _mm256_setzero_ps();
    __m256 acc2 = _mm256_setzero_ps();
    __m256 acc3 = _mm256_setzero_ps();
    uint32_t i = 0;
    for (; i + 32u <= n; i += 32u) {
        __m128i b0 = _mm_loadl_epi64((const __m128i*)(w + i));
        __m128i b1 = _mm_loadl_epi64((const __m128i*)(w + i + 8u));
        __m128i b2 = _mm_loadl_epi64((const __m128i*)(w + i + 16u));
        __m128i b3 = _mm_loadl_epi64((const __m128i*)(w + i + 24u));
        __m256 w0 = _mm256_cvtepi32_ps(_mm256_cvtepi8_epi32(b0));
        __m256 w1 = _mm256_cvtepi32_ps(_mm256_cvtepi8_epi32(b1));
        __m256 w2 = _mm256_cvtepi32_ps(_mm256_cvtepi8_epi32(b2));
        __m256 w3 = _mm256_cvtepi32_ps(_mm256_cvtepi8_epi32(b3));
        acc0 = _mm256_fmadd_ps(_mm256_loadu_ps(x + i),       w0, acc0);
        acc1 = _mm256_fmadd_ps(_mm256_loadu_ps(x + i + 8u),  w1, acc1);
        acc2 = _mm256_fmadd_ps(_mm256_loadu_ps(x + i + 16u), w2, acc2);
        acc3 = _mm256_fmadd_ps(_mm256_loadu_ps(x + i + 24u), w3, acc3);
    }
    acc0 = _mm256_add_ps(_mm256_add_ps(acc0, acc1), _mm256_add_ps(acc2, acc3));
    for (; i + 8u <= n; i += 8u) {
        __m128i b0 = _mm_loadl_epi64((const __m128i*)(w + i));
        __m256 w0 = _mm256_cvtepi32_ps(_mm256_cvtepi8_epi32(b0));
        acc0 = _mm256_fmadd_ps(_mm256_loadu_ps(x + i), w0, acc0);
    }
    float sum = hsum256_ps(acc0);
    for (; i < n; i++) sum += x[i] * (float)w[i];
    return sum;
#else
    float sum = 0.0f;
    for (uint32_t i = 0; i < n; i++) sum += x[i] * (float)w[i];
    return sum;
#endif
}

/* Dynamically quantize batch FP32 vectors to symmetric INT8 in [-127, 127]. */
static void quantize_f32_to_i8_vec(const float* src, int8_t* dst, float* out_scale, uint32_t dim) {
    float max_abs = 0.0f;
#if defined(__AVX2__) && defined(__FMA__)
    const __m256 sign_mask = _mm256_set1_ps(-0.0f);
    __m256 vmax = _mm256_setzero_ps();
    uint32_t i = 0;
    for (; i + 8u <= dim; i += 8u) {
        __m256 v = _mm256_andnot_ps(sign_mask, _mm256_loadu_ps(src + i));
        vmax = _mm256_max_ps(vmax, v);
    }
    __m128 hi = _mm256_extractf128_ps(vmax, 1);
    __m128 lo = _mm256_castps256_ps128(vmax);
    __m128 m = _mm_max_ps(lo, hi);
    m = _mm_max_ps(m, _mm_movehl_ps(m, m));
    m = _mm_max_ss(m, _mm_shuffle_ps(m, m, 1));
    max_abs = _mm_cvtss_f32(m);
    for (; i < dim; i++) {
        float a = fabsf(src[i]);
        if (a > max_abs) max_abs = a;
    }
#else
    for (uint32_t i = 0; i < dim; i++) {
        float a = fabsf(src[i]);
        if (a > max_abs) max_abs = a;
    }
#endif
    if (max_abs < 1e-12f) {
        *out_scale = 0.0f;
        memset(dst, 0, dim);
        return;
    }
    float scale = max_abs * (1.0f / 127.0f);
    float inv_scale = 127.0f / max_abs;
    *out_scale = scale;

#if defined(__AVX2__) && defined(__FMA__)
    const __m256 vinv = _mm256_set1_ps(inv_scale);
    const __m256 vlo = _mm256_set1_ps(-127.0f);
    const __m256 vhi = _mm256_set1_ps(127.0f);
    uint32_t j = 0;
    for (; j + 32u <= dim; j += 32u) {
        __m256i i0 = _mm256_cvtps_epi32(_mm256_max_ps(vlo, _mm256_min_ps(vhi, _mm256_mul_ps(_mm256_loadu_ps(src + j),        vinv))));
        __m256i i1 = _mm256_cvtps_epi32(_mm256_max_ps(vlo, _mm256_min_ps(vhi, _mm256_mul_ps(_mm256_loadu_ps(src + j + 8u),   vinv))));
        __m256i i2 = _mm256_cvtps_epi32(_mm256_max_ps(vlo, _mm256_min_ps(vhi, _mm256_mul_ps(_mm256_loadu_ps(src + j + 16u),  vinv))));
        __m256i i3 = _mm256_cvtps_epi32(_mm256_max_ps(vlo, _mm256_min_ps(vhi, _mm256_mul_ps(_mm256_loadu_ps(src + j + 24u),  vinv))));
        __m256i p01 = _mm256_packs_epi32(i0, i1);
        __m256i p23 = _mm256_packs_epi32(i2, i3);
        __m256i p0123 = _mm256_packs_epi16(p01, p23);
        /* Fix AVX2 lane-interleaved pack order:
           p01 has [i0_lo, i1_lo | i0_hi, i1_hi]
           p23 has [i2_lo, i3_lo | i2_hi, i3_hi]
           p0123 has [i0_lo, i1_lo, i2_lo, i3_lo | i0_hi, i1_hi, i2_hi, i3_hi] -> permute 32-bit lanes: (0,4,1,5,2,6,3,7) */
        const __m256i perm = _mm256_setr_epi32(0, 4, 1, 5, 2, 6, 3, 7);
        p0123 = _mm256_permutevar8x32_epi32(p0123, perm);
        _mm256_storeu_si256((__m256i*)(dst + j), p0123);
    }
    for (; j < dim; j++) {
        int v = (int)lrintf(src[j] * inv_scale);
        if (v > 127) v = 127;
        else if (v < -127) v = -127;
        dst[j] = (int8_t)v;
    }
#else
    for (uint32_t j = 0; j < dim; j++) {
        int v = (int)lrintf(src[j] * inv_scale);
        if (v > 127) v = 127;
        else if (v < -127) v = -127;
        dst[j] = (int8_t)v;
    }
#endif
}

/* Exact AVX2 INT8xINT8 dot product (assumes both a, b are in [-127, 127]). */
static inline int32_t dot_i8_i8(const int8_t* a, const int8_t* b, uint32_t n) {
#if defined(__AVX2__) && defined(__FMA__)
    const __m256i ones16 = _mm256_set1_epi16(1);
    __m256i acc0 = _mm256_setzero_si256();
    __m256i acc1 = _mm256_setzero_si256();
    uint32_t i = 0;
    for (; i + 64u <= n; i += 64u) {
        __m256i va0 = _mm256_loadu_si256((const __m256i*)(a + i));
        __m256i vb0 = _mm256_loadu_si256((const __m256i*)(b + i));
        __m256i va1 = _mm256_loadu_si256((const __m256i*)(a + i + 32u));
        __m256i vb1 = _mm256_loadu_si256((const __m256i*)(b + i + 32u));
        __m256i ax0 = _mm256_sign_epi8(va0, va0);
        __m256i sy0 = _mm256_sign_epi8(vb0, va0);
        __m256i ax1 = _mm256_sign_epi8(va1, va1);
        __m256i sy1 = _mm256_sign_epi8(vb1, va1);
        acc0 = _mm256_add_epi32(acc0, _mm256_madd_epi16(_mm256_maddubs_epi16(ax0, sy0), ones16));
        acc1 = _mm256_add_epi32(acc1, _mm256_madd_epi16(_mm256_maddubs_epi16(ax1, sy1), ones16));
    }
    acc0 = _mm256_add_epi32(acc0, acc1);
    for (; i + 32u <= n; i += 32u) {
        __m256i va0 = _mm256_loadu_si256((const __m256i*)(a + i));
        __m256i vb0 = _mm256_loadu_si256((const __m256i*)(b + i));
        __m256i ax0 = _mm256_sign_epi8(va0, va0);
        __m256i sy0 = _mm256_sign_epi8(vb0, va0);
        acc0 = _mm256_add_epi32(acc0, _mm256_madd_epi16(_mm256_maddubs_epi16(ax0, sy0), ones16));
    }
    int32_t sum = hsum256_epi32(acc0);
    for (; i < n; i++) sum += (int32_t)a[i] * (int32_t)b[i];
    return sum;
#else
    int32_t sum = 0;
    for (uint32_t i = 0; i < n; i++) sum += (int32_t)a[i] * (int32_t)b[i];
    return sum;
#endif
}

/* Compute 4 dot products against one shared weight row `wo` in a single pass. */
static inline void dot_i8_i8_x4(const int8_t* wo,
                                const int8_t* x0, const int8_t* x1,
                                const int8_t* x2, const int8_t* x3,
                                uint32_t n,
                                int32_t* s0, int32_t* s1, int32_t* s2, int32_t* s3) {
#if defined(__AVX2__) && defined(__FMA__)
    const __m256i ones16 = _mm256_set1_epi16(1);
    __m256i a0 = _mm256_setzero_si256();
    __m256i a1 = _mm256_setzero_si256();
    __m256i a2 = _mm256_setzero_si256();
    __m256i a3 = _mm256_setzero_si256();
    uint32_t i = 0;
    for (; i + 32u <= n; i += 32u) {
        __m256i vw = _mm256_loadu_si256((const __m256i*)(wo + i));
        __m256i aw = _mm256_sign_epi8(vw, vw);
        __m256i p0 = _mm256_maddubs_epi16(aw, _mm256_sign_epi8(_mm256_loadu_si256((const __m256i*)(x0 + i)), vw));
        __m256i p1 = _mm256_maddubs_epi16(aw, _mm256_sign_epi8(_mm256_loadu_si256((const __m256i*)(x1 + i)), vw));
        __m256i p2 = _mm256_maddubs_epi16(aw, _mm256_sign_epi8(_mm256_loadu_si256((const __m256i*)(x2 + i)), vw));
        __m256i p3 = _mm256_maddubs_epi16(aw, _mm256_sign_epi8(_mm256_loadu_si256((const __m256i*)(x3 + i)), vw));
        a0 = _mm256_add_epi32(a0, _mm256_madd_epi16(p0, ones16));
        a1 = _mm256_add_epi32(a1, _mm256_madd_epi16(p1, ones16));
        a2 = _mm256_add_epi32(a2, _mm256_madd_epi16(p2, ones16));
        a3 = _mm256_add_epi32(a3, _mm256_madd_epi16(p3, ones16));
    }
    int32_t r0 = hsum256_epi32(a0);
    int32_t r1 = hsum256_epi32(a1);
    int32_t r2 = hsum256_epi32(a2);
    int32_t r3 = hsum256_epi32(a3);
    for (; i < n; i++) {
        int32_t w = (int32_t)wo[i];
        r0 += w * (int32_t)x0[i];
        r1 += w * (int32_t)x1[i];
        r2 += w * (int32_t)x2[i];
        r3 += w * (int32_t)x3[i];
    }
    *s0 = r0; *s1 = r1; *s2 = r2; *s3 = r3;
#else
    *s0 = dot_i8_i8(wo, x0, n);
    *s1 = dot_i8_i8(wo, x1, n);
    *s2 = dot_i8_i8(wo, x2, n);
    *s3 = dot_i8_i8(wo, x3, n);
#endif
}

/* Compute 2 dot products against one shared weight row `wo` in a single pass. */
static inline void dot_i8_i8_x2(const int8_t* wo,
                                const int8_t* x0, const int8_t* x1,
                                uint32_t n,
                                int32_t* s0, int32_t* s1) {
#if defined(__AVX2__) && defined(__FMA__)
    const __m256i ones16 = _mm256_set1_epi16(1);
    __m256i a0 = _mm256_setzero_si256();
    __m256i a1 = _mm256_setzero_si256();
    uint32_t i = 0;
    for (; i + 32u <= n; i += 32u) {
        __m256i vw = _mm256_loadu_si256((const __m256i*)(wo + i));
        __m256i aw = _mm256_sign_epi8(vw, vw);
        __m256i p0 = _mm256_maddubs_epi16(aw, _mm256_sign_epi8(_mm256_loadu_si256((const __m256i*)(x0 + i)), vw));
        __m256i p1 = _mm256_maddubs_epi16(aw, _mm256_sign_epi8(_mm256_loadu_si256((const __m256i*)(x1 + i)), vw));
        a0 = _mm256_add_epi32(a0, _mm256_madd_epi16(p0, ones16));
        a1 = _mm256_add_epi32(a1, _mm256_madd_epi16(p1, ones16));
    }
    int32_t r0 = hsum256_epi32(a0);
    int32_t r1 = hsum256_epi32(a1);
    for (; i < n; i++) {
        int32_t w = (int32_t)wo[i];
        r0 += w * (int32_t)x0[i];
        r1 += w * (int32_t)x1[i];
    }
    *s0 = r0; *s1 = r1;
#else
    *s0 = dot_i8_i8(wo, x0, n);
    *s1 = dot_i8_i8(wo, x1, n);
#endif
}

/* Must be called inside an active #pragma omp parallel region!
   Quantizes x[0..batch-1] into st->xq_buf and executes batched INT8xINT8 linear layer. */
static void linear_q8_omp(gpt2_state* st, const float* x, const q8_mat* m, const float* bias,
                          float* y, uint32_t batch) {
    const uint32_t out_dim = m->rows;
    const uint32_t in_dim = m->cols;
    const float* scales = m->scales;
    const int8_t* wdata = m->data;
    int8_t* xq = st->xq_buf;
    float* xsc = st->xq_scales;

    #pragma omp for schedule(static)
    for (uint32_t b = 0; b < batch; b++) {
        quantize_f32_to_i8_vec(x + (size_t)b * in_dim, xq + (size_t)b * in_dim, &xsc[b], in_dim);
    }

    if (batch == 1u) {
        const float xs0 = xsc[0];
        #pragma omp for schedule(static)
        for (uint32_t o = 0; o < out_dim; o++) {
            float bv = bias ? bias[o] : 0.0f;
            int32_t acc = dot_i8_i8(xq, wdata + (size_t)o * in_dim, in_dim);
            y[o] = bv + (scales[o] * xs0) * (float)acc;
        }
        return;
    }

    #pragma omp for schedule(static)
    for (uint32_t o = 0; o < out_dim; o++) {
        const int8_t* wo = wdata + (size_t)o * in_dim;
        const float sc = scales[o];
        const float bv = bias ? bias[o] : 0.0f;

        uint32_t b = 0;
        for (; b + 4u <= batch; b += 4u) {
            int32_t s0, s1, s2, s3;
            dot_i8_i8_x4(wo,
                         xq + (size_t)(b + 0u) * in_dim,
                         xq + (size_t)(b + 1u) * in_dim,
                         xq + (size_t)(b + 2u) * in_dim,
                         xq + (size_t)(b + 3u) * in_dim,
                         in_dim, &s0, &s1, &s2, &s3);
            y[(size_t)(b + 0u) * out_dim + o] = bv + (sc * xsc[b + 0u]) * (float)s0;
            y[(size_t)(b + 1u) * out_dim + o] = bv + (sc * xsc[b + 1u]) * (float)s1;
            y[(size_t)(b + 2u) * out_dim + o] = bv + (sc * xsc[b + 2u]) * (float)s2;
            y[(size_t)(b + 3u) * out_dim + o] = bv + (sc * xsc[b + 3u]) * (float)s3;
        }
        for (; b + 2u <= batch; b += 2u) {
            int32_t s0, s1;
            dot_i8_i8_x2(wo,
                         xq + (size_t)(b + 0u) * in_dim,
                         xq + (size_t)(b + 1u) * in_dim,
                         in_dim, &s0, &s1);
            y[(size_t)(b + 0u) * out_dim + o] = bv + (sc * xsc[b + 0u]) * (float)s0;
            y[(size_t)(b + 1u) * out_dim + o] = bv + (sc * xsc[b + 1u]) * (float)s1;
        }
        for (; b < batch; b++) {
            int32_t s0 = dot_i8_i8(xq + (size_t)b * in_dim, wo, in_dim);
            y[(size_t)b * out_dim + o] = bv + (sc * xsc[b]) * (float)s0;
        }
    }
}

/* Block-wise quantized INT8 linear for outlier-prone activations (e.g. post-GELU ff_mid, block=256).
   Must be called inside an active #pragma omp parallel region! */
static void linear_q8_block_omp(gpt2_state* st, const float* x, const q8_mat* m, const float* bias,
                                float* y, uint32_t batch) {
    const uint32_t out_dim = m->rows;
    const uint32_t in_dim = m->cols;
    const uint32_t blk = 256u;
    const uint32_t nblk = (in_dim + blk - 1u) / blk;
    const float* scales = m->scales;
    const int8_t* wdata = m->data;
    int8_t* xq = st->xq_buf;
    float* xsc = st->xq_scales;

    #pragma omp for schedule(static)
    for (uint32_t bk = 0; bk < batch * nblk; bk++) {
        uint32_t b = bk / nblk;
        uint32_t k = bk % nblk;
        uint32_t off = k * blk;
        uint32_t len = (off + blk <= in_dim) ? blk : (in_dim - off);
        quantize_f32_to_i8_vec(x + (size_t)b * in_dim + off,
                               xq + (size_t)b * in_dim + off,
                               &xsc[b * nblk + k], len);
    }

    if (batch == 1u) {
        #pragma omp for schedule(static)
        for (uint32_t o = 0; o < out_dim; o++) {
            const int8_t* wo = wdata + (size_t)o * in_dim;
            float sum = 0.0f;
            for (uint32_t k = 0; k < nblk; k++) {
                uint32_t off = k * blk;
                uint32_t len = (off + blk <= in_dim) ? blk : (in_dim - off);
                sum += xsc[k] * (float)dot_i8_i8(xq + off, wo + off, len);
            }
            float bv = bias ? bias[o] : 0.0f;
            y[o] = bv + scales[o] * sum;
        }
        return;
    }

    #pragma omp for schedule(static)
    for (uint32_t o = 0; o < out_dim; o++) {
        const int8_t* wo = wdata + (size_t)o * in_dim;
        const float sc = scales[o];
        const float bv = bias ? bias[o] : 0.0f;

        uint32_t b = 0;
        for (; b + 4u <= batch; b += 4u) {
            float f0 = 0.0f, f1 = 0.0f, f2 = 0.0f, f3 = 0.0f;
            for (uint32_t k = 0; k < nblk; k++) {
                uint32_t off = k * blk;
                uint32_t len = (off + blk <= in_dim) ? blk : (in_dim - off);
                int32_t s0, s1, s2, s3;
                dot_i8_i8_x4(wo + off,
                             xq + (size_t)(b + 0u) * in_dim + off,
                             xq + (size_t)(b + 1u) * in_dim + off,
                             xq + (size_t)(b + 2u) * in_dim + off,
                             xq + (size_t)(b + 3u) * in_dim + off,
                             len, &s0, &s1, &s2, &s3);
                f0 += xsc[(b + 0u) * nblk + k] * (float)s0;
                f1 += xsc[(b + 1u) * nblk + k] * (float)s1;
                f2 += xsc[(b + 2u) * nblk + k] * (float)s2;
                f3 += xsc[(b + 3u) * nblk + k] * (float)s3;
            }
            y[(size_t)(b + 0u) * out_dim + o] = bv + sc * f0;
            y[(size_t)(b + 1u) * out_dim + o] = bv + sc * f1;
            y[(size_t)(b + 2u) * out_dim + o] = bv + sc * f2;
            y[(size_t)(b + 3u) * out_dim + o] = bv + sc * f3;
        }
        for (; b + 2u <= batch; b += 2u) {
            float f0 = 0.0f, f1 = 0.0f;
            for (uint32_t k = 0; k < nblk; k++) {
                uint32_t off = k * blk;
                uint32_t len = (off + blk <= in_dim) ? blk : (in_dim - off);
                int32_t s0, s1;
                dot_i8_i8_x2(wo + off,
                             xq + (size_t)(b + 0u) * in_dim + off,
                             xq + (size_t)(b + 1u) * in_dim + off,
                             len, &s0, &s1);
                f0 += xsc[(b + 0u) * nblk + k] * (float)s0;
                f1 += xsc[(b + 1u) * nblk + k] * (float)s1;
            }
            y[(size_t)(b + 0u) * out_dim + o] = bv + sc * f0;
            y[(size_t)(b + 1u) * out_dim + o] = bv + sc * f1;
        }
        for (; b < batch; b++) {
            float f0 = 0.0f;
            for (uint32_t k = 0; k < nblk; k++) {
                uint32_t off = k * blk;
                uint32_t len = (off + blk <= in_dim) ? blk : (in_dim - off);
                f0 += xsc[b * nblk + k] * (float)dot_i8_i8(xq + (size_t)b * in_dim + off, wo + off, len);
            }
            y[(size_t)b * out_dim + o] = bv + sc * f0;
        }
    }
}

static void layer_norm_vec(const float* xs, float* xd, const float* w, const float* b, uint32_t dim) {
    float mean = 0.0f;
#if defined(__AVX2__) && defined(__FMA__)
    __m256 vsum = _mm256_setzero_ps();
    uint32_t i = 0;
    for (; i + 8u <= dim; i += 8u) {
        vsum = _mm256_add_ps(vsum, _mm256_loadu_ps(xs + i));
    }
    mean = hsum256_ps(vsum);
    for (; i < dim; i++) mean += xs[i];
    mean /= (float)dim;

    __m256 vmean = _mm256_set1_ps(mean);
    __m256 vvar = _mm256_setzero_ps();
    i = 0;
    for (; i + 8u <= dim; i += 8u) {
        __m256 d = _mm256_sub_ps(_mm256_loadu_ps(xs + i), vmean);
        vvar = _mm256_fmadd_ps(d, d, vvar);
    }
    float var = hsum256_ps(vvar);
    for (; i < dim; i++) {
        float d = xs[i] - mean;
        var += d * d;
    }
    var /= (float)dim;
    float inv_std = 1.0f / sqrtf(var + 1e-5f);
    __m256 vinv = _mm256_set1_ps(inv_std);
    i = 0;
    for (; i + 8u <= dim; i += 8u) {
        __m256 norm = _mm256_mul_ps(_mm256_sub_ps(_mm256_loadu_ps(xs + i), vmean), vinv);
        __m256 out = _mm256_fmadd_ps(norm, _mm256_loadu_ps(w + i), _mm256_loadu_ps(b + i));
        _mm256_storeu_ps(xd + i, out);
    }
    for (; i < dim; i++) {
        xd[i] = (xs[i] - mean) * inv_std * w[i] + b[i];
    }
#else
    for (uint32_t i = 0; i < dim; i++) mean += xs[i];
    mean /= (float)dim;
    float var = 0.0f;
    for (uint32_t i = 0; i < dim; i++) {
        float d = xs[i] - mean;
        var += d * d;
    }
    var /= (float)dim;
    float inv_std = 1.0f / sqrtf(var + 1e-5f);
    for (uint32_t i = 0; i < dim; i++) {
        xd[i] = (xs[i] - mean) * inv_std * w[i] + b[i];
    }
#endif
}

static void layer_norm_omp(const float* src, float* dst,
                           const float* w, const float* b,
                           uint32_t batch, uint32_t dim) {
    #pragma omp for schedule(static)
    for (uint32_t t = 0; t < batch; t++) {
        layer_norm_vec(src + (size_t)t * dim, dst + (size_t)t * dim, w, b, dim);
    }
}

/* Fast branchless Padé rational tanh approximation (max error < 2e-4 across all R, auto-vectorizes cleanly with AVX2). */
static inline float fast_tanhf(float x) {
    if (x > 4.5f) return 1.0f;
    if (x < -4.5f) return -1.0f;
    float x2 = x * x;
    float num = x * (135135.0f + x2 * (17325.0f + x2 * (378.0f + x2)));
    float den = 135135.0f + x2 * (62370.0f + x2 * (3150.0f + x2 * 28.0f));
    return num / den;
}

static void gelu_new_omp(float* x, size_t n) {
    const float k0 = 0.7978845608028654f;
    const float k1 = 0.044715f;
    #pragma omp for schedule(static)
    for (size_t i = 0; i < n; i++) {
        float v = x[i];
        x[i] = 0.5f * v * (1.0f + fast_tanhf(k0 * (v + k1 * v * v * v)));
    }
}

static void add_residual_omp(float* x, const float* p, size_t n) {
    #pragma omp for schedule(static)
    for (size_t i = 0; i < n; i++) {
        x[i] += p[i];
    }
}

static void embed_tokens(const gpt2_state* st, const uint32_t* tids, uint32_t count,
                         uint32_t start_pos, int same_pos, float* out) {
    const uint32_t H = st->hidden_size;
    for (uint32_t t = 0; t < count; t++) {
        uint32_t tid = tids[t] < st->vocab_size ? tids[t] : st->unk_id;
        uint32_t pos = same_pos ? start_pos : (start_pos + t);
        if (pos >= st->max_pos) pos = st->max_pos - 1u;
        const int8_t* wrow = st->wte.data + (size_t)tid * H;
        const float sc = st->wte.scales[tid];
        const float* prow = st->wpe + (size_t)pos * H;
        float* dst = out + (size_t)t * H;
        for (uint32_t j = 0; j < H; j++) {
            dst[j] = sc * (float)wrow[j] + prow[j];
        }
    }
}

/* Forward a contiguous chunk of prefix tokens [start_pos .. start_pos+count-1] into KV-Cache.
   Updates cached_last_h with final LayerNorm hidden state of the last token. */
static void forward_prefix_chunk(gpt2_state* st, const uint32_t* tids, uint32_t count, uint32_t start_pos) {
    const uint32_t H = st->hidden_size;
    const uint32_t I = st->inter_size;
    const uint32_t heads = st->num_heads;
    const uint32_t hd = st->head_dim;
    const float inv_sqrt_hd = 1.0f / sqrtf((float)hd);

    embed_tokens(st, tids, count, start_pos, 0, st->x);

    #pragma omp parallel num_threads(GPT2_OMP_THREADS)
    {
        for (uint32_t l = 0; l < st->num_layers; l++) {
            const gpt2_layer* lw = &st->layers[l];
            layer_norm_omp(st->x, st->ln_buf, lw->ln1_w, lw->ln1_b, count, H);
            linear_q8_omp(st, st->ln_buf, &lw->c_attn_w, lw->c_attn_b, st->qkv, count);

            float* lk = st->kv_k + (size_t)l * MAX_SEQ_LEN * H;
            float* lv = st->kv_v + (size_t)l * MAX_SEQ_LEN * H;

            /* Store K, V for new positions into persistent KV-Cache */
            #pragma omp for schedule(static)
            for (uint32_t t = 0; t < count; t++) {
                const float* qkv_t = st->qkv + (size_t)t * 3u * H;
                uint32_t pos = start_pos + t;
                memcpy(lk + (size_t)pos * H, qkv_t + H,      H * sizeof(float));
                memcpy(lv + (size_t)pos * H, qkv_t + 2u * H, H * sizeof(float));
            }

            /* Causal multi-head self-attention parallelized over (t, head) */
            const uint32_t total_th = count * heads;
            #pragma omp for schedule(static)
            for (uint32_t th = 0; th < total_th; th++) {
                uint32_t t = th / heads;
                uint32_t h = th % heads;
                const uint32_t pos = start_pos + t;
                const uint32_t kv_len = pos + 1u;
                const uint32_t off = h * hd;
                const float* qh = st->qkv + (size_t)t * 3u * H + off;
                float* oh = st->attn_out + (size_t)t * H + off;
                float att[MAX_SEQ_LEN];

                float max_s = -1e30f;
                for (uint32_t j = 0; j < kv_len; j++) {
                    const float* kj = lk + (size_t)j * H + off;
                    float s = dot_f32_f32(qh, kj, hd) * inv_sqrt_hd;
                    att[j] = s;
                    if (s > max_s) max_s = s;
                }
                float sum_e = 0.0f;
                for (uint32_t j = 0; j < kv_len; j++) {
                    float e = expf(att[j] - max_s);
                    att[j] = e;
                    sum_e += e;
                }
                float inv_sum = 1.0f / sum_e;
                memset(oh, 0, hd * sizeof(float));
                for (uint32_t j = 0; j < kv_len; j++) {
                    float p = att[j] * inv_sum;
                    const float* vj = lv + (size_t)j * H + off;
                    for (uint32_t d = 0; d < hd; d++) {
                        oh[d] += p * vj[d];
                    }
                }
            }

            linear_q8_omp(st, st->attn_out, &lw->c_proj_w, lw->c_proj_b, st->proj, count);
            add_residual_omp(st->x, st->proj, (size_t)count * H);

            layer_norm_omp(st->x, st->ln_buf, lw->ln2_w, lw->ln2_b, count, H);
            linear_q8_omp(st, st->ln_buf, &lw->c_fc_w, lw->c_fc_b, st->ff_mid, count);
            gelu_new_omp(st->ff_mid, (size_t)count * I);
            linear_q8_block_omp(st, st->ff_mid, &lw->c_mlp_w, lw->c_mlp_b, st->proj, count);
            add_residual_omp(st->x, st->proj, (size_t)count * H);
        }
    }

    layer_norm_vec(st->x + (size_t)(count - 1u) * H, st->cached_last_h, st->ln_f_w, st->ln_f_b, H);
}

/* Forward B tree nodes at tree depth `depth` (position `prefix_len + depth`),
   attending to persistent KV-Cache [0..prefix_len-1], ancestor tree KV slots [0..depth-1],
   and self, WITHOUT modifying the persistent prefix KV-Cache.
   When `save_kv != 0`, stores each node's K/V into tree_kv_{k,v}[layer][depth][b] for child steps.
   Writes final norm vectors to st->branch_h[0..B-1]. */
static void forward_tree_step(gpt2_state* st,
                              const uint32_t* step_tids,
                              const int32_t* branch_anc,
                              uint32_t depth,
                              uint32_t B,
                              uint32_t prefix_len,
                              int save_kv) {
    const uint32_t H = st->hidden_size;
    const uint32_t I = st->inter_size;
    const uint32_t heads = st->num_heads;
    const uint32_t hd = st->head_dim;
    const float inv_sqrt_hd = 1.0f / sqrtf((float)hd);
    const uint32_t pos = prefix_len + depth;

    embed_tokens(st, step_tids, B, pos, 1, st->x);

    #pragma omp parallel num_threads(GPT2_OMP_THREADS)
    {
        for (uint32_t l = 0; l < st->num_layers; l++) {
            const gpt2_layer* lw = &st->layers[l];
            layer_norm_omp(st->x, st->ln_buf, lw->ln1_w, lw->ln1_b, B, H);
            linear_q8_omp(st, st->ln_buf, &lw->c_attn_w, lw->c_attn_b, st->qkv, B);

            const float* lk = st->kv_k + (size_t)l * MAX_SEQ_LEN * H;
            const float* lv = st->kv_v + (size_t)l * MAX_SEQ_LEN * H;
            float* ltk = st->tree_kv_k + (size_t)l * MAX_TREE_DEPTH * MAX_BRANCHES * H;
            float* ltv = st->tree_kv_v + (size_t)l * MAX_TREE_DEPTH * MAX_BRANCHES * H;

            if (save_kv) {
                float* tk = ltk + (size_t)depth * MAX_BRANCHES * H;
                float* tv = ltv + (size_t)depth * MAX_BRANCHES * H;
                #pragma omp for schedule(static)
                for (uint32_t b = 0; b < B; b++) {
                    const float* qkv_b = st->qkv + (size_t)b * 3u * H;
                    memcpy(tk + (size_t)b * H, qkv_b + H,      H * sizeof(float));
                    memcpy(tv + (size_t)b * H, qkv_b + 2u * H, H * sizeof(float));
                }
            }

            const uint32_t total_bh = B * heads;
            #pragma omp for schedule(static)
            for (uint32_t bh = 0; bh < total_bh; bh++) {
                uint32_t b = bh / heads;
                uint32_t h = bh % heads;
                const float* qkv_b = st->qkv + (size_t)b * 3u * H;
                const float* q_b = qkv_b;
                const float* k_self = qkv_b + H;
                const float* v_self = qkv_b + 2u * H;
                const uint32_t off = h * hd;
                const float* qh = q_b + off;
                float* oh = st->attn_out + (size_t)b * H + off;
                float att[MAX_SEQ_LEN];

                float max_s = -1e30f;
                for (uint32_t j = 0; j < prefix_len; j++) {
                    float s = dot_f32_f32(qh, lk + (size_t)j * H + off, hd) * inv_sqrt_hd;
                    att[j] = s;
                    if (s > max_s) max_s = s;
                }
                for (uint32_t d = 0; d < depth; d++) {
                    uint32_t ab = (uint32_t)branch_anc[b * MAX_TREE_DEPTH + d];
                    const float* ak = ltk + ((size_t)d * MAX_BRANCHES + ab) * H + off;
                    float s = dot_f32_f32(qh, ak, hd) * inv_sqrt_hd;
                    att[prefix_len + d] = s;
                    if (s > max_s) max_s = s;
                }
                float s_self = dot_f32_f32(qh, k_self + off, hd) * inv_sqrt_hd;
                att[pos] = s_self;
                if (s_self > max_s) max_s = s_self;

                float sum_e = 0.0f;
                for (uint32_t j = 0; j <= pos; j++) {
                    float e = expf(att[j] - max_s);
                    att[j] = e;
                    sum_e += e;
                }
                float inv_sum = 1.0f / sum_e;
                memset(oh, 0, hd * sizeof(float));
                for (uint32_t j = 0; j < prefix_len; j++) {
                    float p = att[j] * inv_sum;
                    const float* vj = lv + (size_t)j * H + off;
                    for (uint32_t d = 0; d < hd; d++) oh[d] += p * vj[d];
                }
                for (uint32_t d = 0; d < depth; d++) {
                    uint32_t ab = (uint32_t)branch_anc[b * MAX_TREE_DEPTH + d];
                    float p = att[prefix_len + d] * inv_sum;
                    const float* av = ltv + ((size_t)d * MAX_BRANCHES + ab) * H + off;
                    for (uint32_t k = 0; k < hd; k++) oh[k] += p * av[k];
                }
                float p_self = att[pos] * inv_sum;
                const float* vs = v_self + off;
                for (uint32_t d = 0; d < hd; d++) oh[d] += p_self * vs[d];
            }

            linear_q8_omp(st, st->attn_out, &lw->c_proj_w, lw->c_proj_b, st->proj, B);
            add_residual_omp(st->x, st->proj, (size_t)B * H);

            layer_norm_omp(st->x, st->ln_buf, lw->ln2_w, lw->ln2_b, B, H);
            linear_q8_omp(st, st->ln_buf, &lw->c_fc_w, lw->c_fc_b, st->ff_mid, B);
            gelu_new_omp(st->ff_mid, (size_t)B * I);
            linear_q8_block_omp(st, st->ff_mid, &lw->c_mlp_w, lw->c_mlp_b, st->proj, B);
            add_residual_omp(st->x, st->proj, (size_t)B * H);
        }

        layer_norm_omp(st->x, st->branch_h, st->ln_f_w, st->ln_f_b, B, H);
    }
}

/* Forward B independent branch tokens at position `prefix_len` without saving tree KV. */
static void forward_branches(gpt2_state* st, const uint32_t* branch_tids, uint32_t B, uint32_t prefix_len) {
    forward_tree_step(st, branch_tids, NULL, 0u, B, prefix_len, 0);
}

/* Compute log-sum-exp over vocabulary for B hidden vectors in ONE parallel batched INT8 pass over wte. */
static void compute_lse_batch(gpt2_state* st, const float* h_vecs, uint32_t B, float* out_lse) {
    const uint32_t V = st->vocab_size;
    const uint32_t H = st->hidden_size;
    const float* scales = st->wte.scales;
    const int8_t* wdata = st->wte.data;
    int8_t* hq = st->xq_buf;
    float* hsc = st->xq_scales;

    for (uint32_t b = 0; b < B; b++) {
        quantize_f32_to_i8_vec(h_vecs + (size_t)b * H, hq + (size_t)b * H, &hsc[b], H);
    }

    float t_max[GPT2_OMP_THREADS][MAX_BRANCHES];
    double t_sum[GPT2_OMP_THREADS][MAX_BRANCHES];
    for (int t = 0; t < GPT2_OMP_THREADS; t++) {
        for (uint32_t b = 0; b < B; b++) {
            t_max[t][b] = -1e30f;
            t_sum[t][b] = 0.0;
        }
    }

    #pragma omp parallel num_threads(GPT2_OMP_THREADS)
    {
        int tid = 0;
        int nthreads = 1;
#if defined(_OPENMP)
        tid = omp_get_thread_num();
        nthreads = omp_get_num_threads();
#endif
        uint32_t chunk = (V + (uint32_t)nthreads - 1u) / (uint32_t)nthreads;
        uint32_t v_start = (uint32_t)tid * chunk;
        uint32_t v_end = v_start + chunk;
        if (v_end > V) v_end = V;

        float lmax[MAX_BRANCHES];
        float lsum[MAX_BRANCHES];
        for (uint32_t b = 0; b < B; b++) {
            lmax[b] = -1e30f;
            lsum[b] = 0.0f;
        }

        for (uint32_t v = v_start; v < v_end; v++) {
            const int8_t* wv = wdata + (size_t)v * H;
            const float sc = scales[v];
            float logits[MAX_BRANCHES];

            uint32_t b = 0;
            for (; b + 4u <= B; b += 4u) {
                int32_t s0, s1, s2, s3;
                dot_i8_i8_x4(wv,
                             hq + (size_t)(b + 0u) * H,
                             hq + (size_t)(b + 1u) * H,
                             hq + (size_t)(b + 2u) * H,
                             hq + (size_t)(b + 3u) * H,
                             H, &s0, &s1, &s2, &s3);
                logits[b + 0u] = (sc * hsc[b + 0u]) * (float)s0;
                logits[b + 1u] = (sc * hsc[b + 1u]) * (float)s1;
                logits[b + 2u] = (sc * hsc[b + 2u]) * (float)s2;
                logits[b + 3u] = (sc * hsc[b + 3u]) * (float)s3;
            }
            for (; b + 2u <= B; b += 2u) {
                int32_t s0, s1;
                dot_i8_i8_x2(wv,
                             hq + (size_t)(b + 0u) * H,
                             hq + (size_t)(b + 1u) * H,
                             H, &s0, &s1);
                logits[b + 0u] = (sc * hsc[b + 0u]) * (float)s0;
                logits[b + 1u] = (sc * hsc[b + 1u]) * (float)s1;
            }
            for (; b < B; b++) {
                int32_t s0 = dot_i8_i8(hq + (size_t)b * H, wv, H);
                logits[b] = (sc * hsc[b]) * (float)s0;
            }

            for (uint32_t k = 0; k < B; k++) {
                float logit = logits[k];
                float diff = logit - lmax[k];
                if (diff > 0.0f) {
                    lsum[k] = (diff < 16.0f) ? (lsum[k] * expf(-diff) + 1.0f) : 1.0f;
                    lmax[k] = logit;
                } else if (diff > -14.0f) {
                    lsum[k] += expf(diff);
                }
            }
        }
        for (uint32_t b = 0; b < B; b++) {
            t_max[tid][b] = lmax[b];
            t_sum[tid][b] = (double)lsum[b];
        }
    }

    for (uint32_t b = 0; b < B; b++) {
        float gm = -1e30f;
        for (int t = 0; t < GPT2_OMP_THREADS; t++) {
            if (t_max[t][b] > gm) gm = t_max[t][b];
        }
        double gs = 0.0;
        for (int t = 0; t < GPT2_OMP_THREADS; t++) {
            if (t_sum[t][b] > 0.0) {
                gs += t_sum[t][b] * exp((double)(t_max[t][b] - gm));
            }
        }
        out_lse[b] = gm + (float)log(gs);
    }
}

static inline float token_logit(const gpt2_state* st, const float* h, uint32_t tid) {
    if (tid >= st->vocab_size) tid = st->unk_id;
    return st->wte.scales[tid] * dot_f32_i8(h, st->wte.data + (size_t)tid * st->hidden_size, st->hidden_size);
}

static int parse_f32_slice(const uint8_t* base, size_t fsize, size_t* off, size_t count, const float** out) {
    size_t p = align64(*off);
    size_t bytes = count * sizeof(float);
    if (p + bytes > fsize) return -1;
    *out = (const float*)(base + p);
    *off = p + bytes;
    return 0;
}

static int parse_q8_mat(const uint8_t* base, size_t fsize, size_t* off, uint32_t rows, uint32_t cols, q8_mat* out) {
    size_t p = align64(*off);
    size_t sbytes = (size_t)rows * sizeof(float);
    if (p + sbytes > fsize) return -1;
    out->scales = (const float*)(base + p);
    p = align64(p + sbytes);
    size_t dbytes = (size_t)rows * cols;
    if (p + dbytes > fsize) return -1;
    out->data = (const int8_t*)(base + p);
    out->rows = rows;
    out->cols = cols;
    *off = p + dbytes;
    return 0;
}

static void free_state_locked(void) {
    if (g_st.id_to_cp) { free(g_st.id_to_cp); g_st.id_to_cp = NULL; }
    if (g_st.xq_buf) { free(g_st.xq_buf); g_st.xq_buf = NULL; }
    if (g_st.scratch_buf) { free(g_st.scratch_buf); g_st.scratch_buf = NULL; }
    if (g_st.kv_k) { free(g_st.kv_k); g_st.kv_k = NULL; }
    if (g_st.layers) { free(g_st.layers); g_st.layers = NULL; }
    if (g_st.map_base && g_st.map_base != MAP_FAILED) {
        munmap(g_st.map_base, g_st.map_size);
        g_st.map_base = NULL;
    }
    if (g_st.fd >= 0) {
        close(g_st.fd);
        g_st.fd = -1;
    }
    g_st.cached_len = 0;
    g_st.cached_lse0_valid = 0;
    g_st.initialized = 0;
}

int ime_rerank_init(const char* model_path) {
    if (model_path == NULL || model_path[0] == '\0') {
        return IME_RERANK_ERR_INVALID;
    }

    pthread_mutex_lock(&g_mu);
    free_state_locked();

    int fd = open(model_path, O_RDONLY);
    if (fd < 0) {
        pthread_mutex_unlock(&g_mu);
        return IME_RERANK_ERR_INTERNAL;
    }
    struct stat sb;
    if (fstat(fd, &sb) != 0 || sb.st_size < (off_t)GPT2_HEADER_SIZE) {
        close(fd);
        pthread_mutex_unlock(&g_mu);
        return IME_RERANK_ERR_INVALID;
    }
    size_t fsize = (size_t)sb.st_size;
    void* base = mmap(NULL, fsize, PROT_READ, MAP_PRIVATE, fd, 0);
    if (base == MAP_FAILED) {
        close(fd);
        pthread_mutex_unlock(&g_mu);
        return IME_RERANK_ERR_INTERNAL;
    }
    (void)posix_madvise(base, fsize, POSIX_MADV_WILLNEED);

    const uint8_t* bytes = (const uint8_t*)base;
    if (memcmp(bytes, GPT2_MAGIC, 8) != 0) {
        munmap(base, fsize);
        close(fd);
        pthread_mutex_unlock(&g_mu);
        return IME_RERANK_ERR_INVALID;
    }

    g_st.fd = fd;
    g_st.map_base = base;
    g_st.map_size = fsize;
    g_st.vocab_size = read_u32_le(bytes + 8);
    g_st.hidden_size = read_u32_le(bytes + 12);
    g_st.inter_size = read_u32_le(bytes + 16);
    g_st.num_layers = read_u32_le(bytes + 20);
    g_st.num_heads = read_u32_le(bytes + 24);
    g_st.max_pos = read_u32_le(bytes + 28);
    g_st.bos_id = read_u32_le(bytes + 32);
    g_st.unk_id = read_u32_le(bytes + 36);
    g_st.char_map_count = read_u32_le(bytes + 40);

    if (g_st.vocab_size == 0 || g_st.hidden_size == 0 || g_st.num_layers == 0 ||
        g_st.num_heads == 0 || (g_st.hidden_size % g_st.num_heads) != 0) {
        free_state_locked();
        pthread_mutex_unlock(&g_mu);
        return IME_RERANK_ERR_INVALID;
    }
    g_st.head_dim = g_st.hidden_size / g_st.num_heads;

    size_t off = GPT2_HEADER_SIZE;
    size_t cm_bytes = (size_t)g_st.char_map_count * sizeof(char_map_entry);
    if (off + cm_bytes > fsize) {
        free_state_locked();
        pthread_mutex_unlock(&g_mu);
        return IME_RERANK_ERR_INVALID;
    }
    g_st.char_map = (const char_map_entry*)(bytes + off);
    off += cm_bytes;

    const uint32_t H = g_st.hidden_size;
    const uint32_t I = g_st.inter_size;
    const uint32_t V = g_st.vocab_size;
    const uint32_t L = g_st.num_layers;

    if (parse_q8_mat(bytes, fsize, &off, V, H, &g_st.wte) != 0 ||
        parse_f32_slice(bytes, fsize, &off, (size_t)g_st.max_pos * H, &g_st.wpe) != 0) {
        free_state_locked();
        pthread_mutex_unlock(&g_mu);
        return IME_RERANK_ERR_INVALID;
    }

    g_st.layers = (gpt2_layer*)calloc(L, sizeof(gpt2_layer));
    if (!g_st.layers) {
        free_state_locked();
        pthread_mutex_unlock(&g_mu);
        return IME_RERANK_ERR_INTERNAL;
    }
    for (uint32_t l = 0; l < L; l++) {
        gpt2_layer* lw = &g_st.layers[l];
        const float* blk = NULL;
        if (parse_f32_slice(bytes, fsize, &off, (size_t)5u * H, &blk) != 0) {
            free_state_locked();
            pthread_mutex_unlock(&g_mu);
            return IME_RERANK_ERR_INVALID;
        }
        lw->ln1_w = blk;
        lw->ln1_b = blk + H;
        lw->c_attn_b = blk + 2u * H;

        if (parse_q8_mat(bytes, fsize, &off, 3u * H, H, &lw->c_attn_w) != 0 ||
            parse_f32_slice(bytes, fsize, &off, H, &lw->c_proj_b) != 0 ||
            parse_q8_mat(bytes, fsize, &off, H, H, &lw->c_proj_w) != 0) {
            free_state_locked();
            pthread_mutex_unlock(&g_mu);
            return IME_RERANK_ERR_INVALID;
        }
        const float* blk2 = NULL;
        if (parse_f32_slice(bytes, fsize, &off, (size_t)2u * H + I, &blk2) != 0) {
            free_state_locked();
            pthread_mutex_unlock(&g_mu);
            return IME_RERANK_ERR_INVALID;
        }
        lw->ln2_w = blk2;
        lw->ln2_b = blk2 + H;
        lw->c_fc_b = blk2 + 2u * H;

        if (parse_q8_mat(bytes, fsize, &off, I, H, &lw->c_fc_w) != 0 ||
            parse_f32_slice(bytes, fsize, &off, H, &lw->c_mlp_b) != 0 ||
            parse_q8_mat(bytes, fsize, &off, H, I, &lw->c_mlp_w) != 0) {
            free_state_locked();
            pthread_mutex_unlock(&g_mu);
            return IME_RERANK_ERR_INVALID;
        }
    }
    const float* lnf = NULL;
    if (parse_f32_slice(bytes, fsize, &off, (size_t)2u * H, &lnf) != 0) {
        free_state_locked();
        pthread_mutex_unlock(&g_mu);
        return IME_RERANK_ERR_INVALID;
    }
    g_st.ln_f_w = lnf;
    g_st.ln_f_b = lnf + H;

    /* Allocate persistent KV-Cache + scratch buffers once */
    size_t kv_floats = 2u * (size_t)L * MAX_SEQ_LEN * H + H;
    g_st.kv_k = (float*)malloc(kv_floats * sizeof(float));
    if (!g_st.kv_k) {
        free_state_locked();
        pthread_mutex_unlock(&g_mu);
        return IME_RERANK_ERR_INTERNAL;
    }
    g_st.kv_v = g_st.kv_k + (size_t)L * MAX_SEQ_LEN * H;
    g_st.cached_last_h = g_st.kv_v + (size_t)L * MAX_SEQ_LEN * H;

    size_t tree_kv_floats = (size_t)L * MAX_TREE_DEPTH * MAX_BRANCHES * H;
    size_t sc_floats =
        (size_t)MAX_BATCH * (7u * H + I) +
        (size_t)MAX_BRANCHES * H +
        2u * tree_kv_floats +
        MAX_SEQ_LEN;
    g_st.scratch_buf = (float*)malloc(sc_floats * sizeof(float));
    if (!g_st.scratch_buf) {
        free_state_locked();
        pthread_mutex_unlock(&g_mu);
        return IME_RERANK_ERR_INTERNAL;
    }
    float* sp = g_st.scratch_buf;
    g_st.x          = sp; sp += (size_t)MAX_BATCH * H;
    g_st.ln_buf     = sp; sp += (size_t)MAX_BATCH * H;
    g_st.qkv        = sp; sp += (size_t)MAX_BATCH * 3u * H;
    g_st.attn_out   = sp; sp += (size_t)MAX_BATCH * H;
    g_st.proj       = sp; sp += (size_t)MAX_BATCH * H;
    g_st.ff_mid     = sp; sp += (size_t)MAX_BATCH * I;
    g_st.branch_h   = sp; sp += (size_t)MAX_BRANCHES * H;
    g_st.tree_kv_k  = sp; sp += tree_kv_floats;
    g_st.tree_kv_v  = sp; sp += tree_kv_floats;
    g_st.att_scores = sp;

    uint32_t max_dim = I > H ? I : H;
    g_st.xq_buf = (int8_t*)malloc((size_t)MAX_BATCH * max_dim);
    if (!g_st.xq_buf) {
        free_state_locked();
        pthread_mutex_unlock(&g_mu);
        return IME_RERANK_ERR_INTERNAL;
    }

    g_st.id_to_cp = (uint32_t*)calloc(V, sizeof(uint32_t));
    if (!g_st.id_to_cp) {
        free_state_locked();
        pthread_mutex_unlock(&g_mu);
        return IME_RERANK_ERR_INTERNAL;
    }
    for (uint32_t i = 0; i < g_st.char_map_count; i++) {
        uint32_t id = g_st.char_map[i].id;
        if (id < V && g_st.id_to_cp[id] == 0u) {
            g_st.id_to_cp[id] = g_st.char_map[i].cp;
        }
    }

    g_st.initialized = 1;
    g_st.cached_len = 0;
    g_st.cached_lse0_valid = 0;

    /* Pre-warm BOS token into KV-Cache + OpenMP thread pool */
    g_st.cached_ids[0] = g_st.bos_id;
    forward_prefix_chunk(&g_st, &g_st.bos_id, 1u, 0u);
    g_st.cached_len = 1u;

    pthread_mutex_unlock(&g_mu);
    return IME_RERANK_OK;
}

static inline int is_cjk_hanzi(uint32_t cp) {
    return (cp >= 0x4E00u && cp <= 0x9FFFu);
}

static inline int encode_utf8(uint32_t cp, char* dst) {
    if (cp < 0x80u) {
        dst[0] = (char)cp;
        return 1;
    }
    if (cp < 0x800u) {
        dst[0] = (char)(0xC0u | (cp >> 6));
        dst[1] = (char)(0x80u | (cp & 0x3Fu));
        return 2;
    }
    if (cp < 0x10000u) {
        dst[0] = (char)(0xE0u | (cp >> 12));
        dst[1] = (char)(0x80u | ((cp >> 6) & 0x3Fu));
        dst[2] = (char)(0x80u | (cp & 0x3Fu));
        return 3;
    }
    dst[0] = (char)(0xF0u | (cp >> 18));
    dst[1] = (char)(0x80u | ((cp >> 12) & 0x3Fu));
    dst[2] = (char)(0x80u | ((cp >> 6) & 0x3Fu));
    dst[3] = (char)(0x80u | (cp & 0x3Fu));
    return 4;
}

/* Update persistent incremental KV-Cache for prefix_utf8. Returns >0 if non-empty context updated, 0 if empty. */
static int update_prefix_cache_locked(const char* prefix_utf8) {
    if (prefix_utf8 == NULL || prefix_utf8[0] == '\0') {
        return 0;
    }
    uint32_t ctx_ring[MAX_CTX_CHARS];
    uint32_t ctx_total = 0;
    const char* p = prefix_utf8;
    while (*p != '\0') {
        uint32_t cp = next_utf8_cp(&p);
        if (cp == 0 || cp == ' ' || cp == '\t' || cp == '\n' || cp == '\r') continue;
        ctx_ring[ctx_total % MAX_CTX_CHARS] = lookup_char_id(&g_st, cp);
        ctx_total++;
    }
    if (ctx_total == 0) {
        return 0;
    }

    uint32_t cur_ids[MAX_PREFIX_TOKS];
    cur_ids[0] = g_st.bos_id;
    uint32_t ctx_len = ctx_total < MAX_CTX_CHARS ? ctx_total : MAX_CTX_CHARS;
    uint32_t start_idx = ctx_total > MAX_CTX_CHARS ? (ctx_total - MAX_CTX_CHARS) : 0;
    for (uint32_t i = 0; i < ctx_len; i++) {
        cur_ids[1u + i] = ctx_ring[(start_idx + i) % MAX_CTX_CHARS];
    }
    uint32_t cur_len = 1u + ctx_len;

    uint32_t lcp = 0;
    uint32_t min_l = cur_len < g_st.cached_len ? cur_len : g_st.cached_len;
    while (lcp < min_l && cur_ids[lcp] == g_st.cached_ids[lcp]) {
        lcp++;
    }
    if (lcp < cur_len) {
        uint32_t pos = lcp;
        while (pos < cur_len) {
            uint32_t chunk = cur_len - pos;
            if (chunk > MAX_BATCH) chunk = MAX_BATCH;
            forward_prefix_chunk(&g_st, cur_ids + pos, chunk, pos);
            pos += chunk;
        }
        memcpy(g_st.cached_ids, cur_ids, (size_t)cur_len * sizeof(uint32_t));
        g_st.cached_len = cur_len;
        g_st.cached_lse0_valid = 0;
    } else if (cur_len < g_st.cached_len) {
        uint32_t last_pos = cur_len - 1u;
        forward_prefix_chunk(&g_st, cur_ids + last_pos, 1u, last_pos);
        g_st.cached_len = cur_len;
        g_st.cached_lse0_valid = 0;
    }
    return 1;
}

typedef struct {
    uint32_t vid;
    float logit;
} top_tok_t;

static inline void insert_top_tok(top_tok_t* arr, int cap, uint32_t vid, float logit) {
    if (logit <= arr[cap - 1].logit) return;
    int pos = cap - 1;
    while (pos > 0 && logit > arr[pos - 1].logit) {
        arr[pos] = arr[pos - 1];
        pos--;
    }
    arr[pos].vid = vid;
    arr[pos].logit = logit;
}

typedef struct {
    uint32_t cp0;
    uint32_t cp1; /* 0 for 1-char prediction */
    float score;  /* lp0 for 1-char, lp0+lp1 for 2-char */
} pred_item_t;

int ime_predict_next(const char* prefix_utf8,
                     int max_preds,
                     char* out_buf,
                     int out_buf_cap,
                     float* out_scores,
                     int* out_count) {
    if (out_count == NULL) return IME_RERANK_ERR_INVALID;
    *out_count = 0;
    if (max_preds <= 0) return IME_RERANK_OK;
    if (out_buf == NULL || out_buf_cap <= 0 || out_scores == NULL) return IME_RERANK_ERR_INVALID;

    pthread_mutex_lock(&g_mu);
    if (!g_st.initialized) {
        pthread_mutex_unlock(&g_mu);
        return IME_RERANK_ERR_UNINIT;
    }
    if (!update_prefix_cache_locked(prefix_utf8)) {
        pthread_mutex_unlock(&g_mu);
        return IME_RERANK_OK;
    }

    const uint32_t V = g_st.vocab_size;
    const uint32_t H = g_st.hidden_size;
    const float* scales = g_st.wte.scales;
    const int8_t* wdata = g_st.wte.data;
    const uint32_t* id_to_cp = g_st.id_to_cp;

    /* Pass 1: single parallel INT8 scan over wte -> lse0 + Top-12 CJK first chars */
    #define PRED_TOP0 12
    #define PRED_TOP1 4
    int8_t* hq = g_st.xq_buf;
    float* hsc = g_st.xq_scales;
    quantize_f32_to_i8_vec(g_st.cached_last_h, hq, &hsc[0], H);

    float t_max0[GPT2_OMP_THREADS];
    double t_sum0[GPT2_OMP_THREADS];
    top_tok_t t_top0[GPT2_OMP_THREADS][PRED_TOP0];
    for (int t = 0; t < GPT2_OMP_THREADS; t++) {
        t_max0[t] = -1e30f;
        t_sum0[t] = 0.0;
        for (int k = 0; k < PRED_TOP0; k++) {
            t_top0[t][k].vid = 0;
            t_top0[t][k].logit = -1e30f;
        }
    }

    #pragma omp parallel num_threads(GPT2_OMP_THREADS)
    {
        int tid = 0, nthreads = 1;
#if defined(_OPENMP)
        tid = omp_get_thread_num();
        nthreads = omp_get_num_threads();
#endif
        uint32_t chunk = (V + (uint32_t)nthreads - 1u) / (uint32_t)nthreads;
        uint32_t v_start = (uint32_t)tid * chunk;
        uint32_t v_end = v_start + chunk;
        if (v_end > V) v_end = V;

        float lmax = -1e30f;
        float lsum = 0.0f;
        top_tok_t ltop[PRED_TOP0];
        for (int k = 0; k < PRED_TOP0; k++) { ltop[k].vid = 0; ltop[k].logit = -1e30f; }

        const float s0 = hsc[0];
        for (uint32_t v = v_start; v < v_end; v++) {
            const int8_t* wv = wdata + (size_t)v * H;
            float logit = (scales[v] * s0) * (float)dot_i8_i8(hq, wv, H);
            float diff = logit - lmax;
            if (diff > 0.0f) {
                lsum = (diff < 16.0f) ? (lsum * expf(-diff) + 1.0f) : 1.0f;
                lmax = logit;
            } else if (diff > -14.0f) {
                lsum += expf(diff);
            }
            if (is_cjk_hanzi(id_to_cp[v]) && logit > ltop[PRED_TOP0 - 1].logit) {
                insert_top_tok(ltop, PRED_TOP0, v, logit);
            }
        }
        t_max0[tid] = lmax;
        t_sum0[tid] = (double)lsum;
        memcpy(t_top0[tid], ltop, sizeof(ltop));
    }

    float gm0 = -1e30f;
    for (int t = 0; t < GPT2_OMP_THREADS; t++) {
        if (t_max0[t] > gm0) gm0 = t_max0[t];
    }
    double gs0 = 0.0;
    top_tok_t top0[PRED_TOP0];
    for (int k = 0; k < PRED_TOP0; k++) { top0[k].vid = 0; top0[k].logit = -1e30f; }
    for (int t = 0; t < GPT2_OMP_THREADS; t++) {
        if (t_sum0[t] > 0.0) {
            gs0 += t_sum0[t] * exp((double)(t_max0[t] - gm0));
        }
        for (int k = 0; k < PRED_TOP0; k++) {
            if (t_top0[t][k].logit > -1e20f) {
                insert_top_tok(top0, PRED_TOP0, t_top0[t][k].vid, t_top0[t][k].logit);
            }
        }
    }
    float lse0 = gm0 + (float)log(gs0);
    g_st.cached_lse0 = lse0;
    g_st.cached_lse0_valid = 1;

    int num_top0 = 0;
    for (int k = 0; k < PRED_TOP0; k++) {
        if (top0[k].logit > -1e20f && is_cjk_hanzi(id_to_cp[top0[k].vid])) {
            num_top0++;
        }
    }
    if (num_top0 == 0) {
        pthread_mutex_unlock(&g_mu);
        return IME_RERANK_OK;
    }

    /* Pass 2: 6-branch 2nd-char expansion (single batched forward + single wte pass) */
    uint32_t B = (uint32_t)(num_top0 < PRED_BRANCHES ? num_top0 : PRED_BRANCHES);
    uint32_t branch_tids[PRED_BRANCHES];
    for (uint32_t b = 0; b < B; b++) {
        branch_tids[b] = top0[b].vid;
    }
    forward_branches(&g_st, branch_tids, B, g_st.cached_len);

    for (uint32_t b = 0; b < B; b++) {
        quantize_f32_to_i8_vec(g_st.branch_h + (size_t)b * H, hq + (size_t)b * H, &hsc[b], H);
    }

    float t_max1[GPT2_OMP_THREADS][MAX_BRANCHES];
    double t_sum1[GPT2_OMP_THREADS][MAX_BRANCHES];
    top_tok_t t_top1[GPT2_OMP_THREADS][MAX_BRANCHES][PRED_TOP1];
    for (int t = 0; t < GPT2_OMP_THREADS; t++) {
        for (uint32_t b = 0; b < B; b++) {
            t_max1[t][b] = -1e30f;
            t_sum1[t][b] = 0.0;
            for (int k = 0; k < PRED_TOP1; k++) {
                t_top1[t][b][k].vid = 0;
                t_top1[t][b][k].logit = -1e30f;
            }
        }
    }

    #pragma omp parallel num_threads(GPT2_OMP_THREADS)
    {
        int tid = 0, nthreads = 1;
#if defined(_OPENMP)
        tid = omp_get_thread_num();
        nthreads = omp_get_num_threads();
#endif
        uint32_t chunk = (V + (uint32_t)nthreads - 1u) / (uint32_t)nthreads;
        uint32_t v_start = (uint32_t)tid * chunk;
        uint32_t v_end = v_start + chunk;
        if (v_end > V) v_end = V;

        float lmax[MAX_BRANCHES];
        float lsum[MAX_BRANCHES];
        top_tok_t ltop[MAX_BRANCHES][PRED_TOP1];
        for (uint32_t b = 0; b < B; b++) {
            lmax[b] = -1e30f;
            lsum[b] = 0.0f;
            for (int k = 0; k < PRED_TOP1; k++) { ltop[b][k].vid = 0; ltop[b][k].logit = -1e30f; }
        }

        for (uint32_t v = v_start; v < v_end; v++) {
            const int8_t* wv = wdata + (size_t)v * H;
            const float sc = scales[v];
            const int is_han = is_cjk_hanzi(id_to_cp[v]);
            float logits[MAX_BRANCHES];

            uint32_t b = 0;
            for (; b + 4u <= B; b += 4u) {
                int32_t s0, s1, s2, s3;
                dot_i8_i8_x4(wv,
                             hq + (size_t)(b + 0u) * H,
                             hq + (size_t)(b + 1u) * H,
                             hq + (size_t)(b + 2u) * H,
                             hq + (size_t)(b + 3u) * H,
                             H, &s0, &s1, &s2, &s3);
                logits[b + 0u] = (sc * hsc[b + 0u]) * (float)s0;
                logits[b + 1u] = (sc * hsc[b + 1u]) * (float)s1;
                logits[b + 2u] = (sc * hsc[b + 2u]) * (float)s2;
                logits[b + 3u] = (sc * hsc[b + 3u]) * (float)s3;
            }
            for (; b + 2u <= B; b += 2u) {
                int32_t s0, s1;
                dot_i8_i8_x2(wv,
                             hq + (size_t)(b + 0u) * H,
                             hq + (size_t)(b + 1u) * H,
                             H, &s0, &s1);
                logits[b + 0u] = (sc * hsc[b + 0u]) * (float)s0;
                logits[b + 1u] = (sc * hsc[b + 1u]) * (float)s1;
            }
            for (; b < B; b++) {
                int32_t s0 = dot_i8_i8(hq + (size_t)b * H, wv, H);
                logits[b] = (sc * hsc[b]) * (float)s0;
            }

            for (uint32_t k = 0; k < B; k++) {
                float logit = logits[k];
                float diff = logit - lmax[k];
                if (diff > 0.0f) {
                    lsum[k] = (diff < 16.0f) ? (lsum[k] * expf(-diff) + 1.0f) : 1.0f;
                    lmax[k] = logit;
                } else if (diff > -14.0f) {
                    lsum[k] += expf(diff);
                }
                if (is_han && logit > ltop[k][PRED_TOP1 - 1].logit) {
                    insert_top_tok(ltop[k], PRED_TOP1, v, logit);
                }
            }
        }
        for (uint32_t b = 0; b < B; b++) {
            t_max1[tid][b] = lmax[b];
            t_sum1[tid][b] = (double)lsum[b];
            memcpy(t_top1[tid][b], ltop[b], sizeof(ltop[b]));
        }
    }

    pred_item_t items[PRED_TOP0 + MAX_BRANCHES * PRED_TOP1];
    int nitems = 0;

    /* Add 1-char candidates with exact lp0 = log P(c0 | prefix) */
    for (int k = 0; k < num_top0; k++) {
        uint32_t cp0 = id_to_cp[top0[k].vid];
        if (!is_cjk_hanzi(cp0)) continue;
        items[nitems].cp0 = cp0;
        items[nitems].cp1 = 0;
        items[nitems].score = top0[k].logit - lse0;
        nitems++;
    }

    /* Add 2-char candidates with exact lp0 + lp1 = log P(c0, c1 | prefix) */
    for (uint32_t b = 0; b < B; b++) {
        float gm = -1e30f;
        for (int t = 0; t < GPT2_OMP_THREADS; t++) {
            if (t_max1[t][b] > gm) gm = t_max1[t][b];
        }
        double gs = 0.0;
        top_tok_t top1[PRED_TOP1];
        for (int k = 0; k < PRED_TOP1; k++) { top1[k].vid = 0; top1[k].logit = -1e30f; }
        for (int t = 0; t < GPT2_OMP_THREADS; t++) {
            if (t_sum1[t][b] > 0.0) {
                gs += t_sum1[t][b] * exp((double)(t_max1[t][b] - gm));
            }
            for (int k = 0; k < PRED_TOP1; k++) {
                if (t_top1[t][b][k].logit > -1e20f) {
                    insert_top_tok(top1, PRED_TOP1, t_top1[t][b][k].vid, t_top1[t][b][k].logit);
                }
            }
        }
        float lse1 = gm + (float)log(gs);
        float lp0 = top0[b].logit - lse0;
        uint32_t cp0 = id_to_cp[top0[b].vid];
        for (int k = 0; k < PRED_TOP1; k++) {
            if (top1[k].logit <= -1e20f) continue;
            uint32_t cp1 = id_to_cp[top1[k].vid];
            if (!is_cjk_hanzi(cp1)) continue;
            float lp1 = top1[k].logit - lse1;
            items[nitems].cp0 = cp0;
            items[nitems].cp1 = cp1;
            items[nitems].score = lp0 + lp1;
            nitems++;
        }
    }

    /* Insertion sort descending by score */
    for (int i = 1; i < nitems; i++) {
        pred_item_t cur = items[i];
        int j = i - 1;
        while (j >= 0 && items[j].score < cur.score) {
            items[j + 1] = items[j];
            j--;
        }
        items[j + 1] = cur;
    }

    int written = 0;
    int boff = 0;
    for (int i = 0; i < nitems && written < max_preds; i++) {
        char tmp[10];
        int len = encode_utf8(items[i].cp0, tmp);
        if (items[i].cp1 != 0) {
            len += encode_utf8(items[i].cp1, tmp + len);
        }
        if (boff + len + 1 > out_buf_cap) {
            break;
        }
        memcpy(out_buf + boff, tmp, (size_t)len);
        out_buf[boff + len] = '\0';
        boff += len + 1;
        out_scores[written] = items[i].score;
        written++;
    }
    *out_count = written;

    pthread_mutex_unlock(&g_mu);
    return IME_RERANK_OK;
    #undef PRED_TOP0
    #undef PRED_TOP1
}

int ime_rerank(const char* prefix_utf8,
               const char** candidates_utf8,
               int num_candidates,
               float* out_scores) {
    if (num_candidates < 0) return IME_RERANK_ERR_INVALID;
    if (num_candidates == 0) return IME_RERANK_OK;
    if (candidates_utf8 == NULL || out_scores == NULL) return IME_RERANK_ERR_INVALID;

    for (int i = 0; i < num_candidates; i++) out_scores[i] = 0.0f;

    pthread_mutex_lock(&g_mu);
    if (!g_st.initialized) {
        pthread_mutex_unlock(&g_mu);
        return IME_RERANK_ERR_UNINIT;
    }

    if (!update_prefix_cache_locked(prefix_utf8)) {
        pthread_mutex_unlock(&g_mu);
        return IME_RERANK_OK;
    }

    /* Tokenize candidates and find primary length group (matches candidates[0]) */
    int eval_n = num_candidates < MAX_EVAL_CANDS ? num_candidates : MAX_EVAL_CANDS;
    uint32_t cand_ids[MAX_EVAL_CANDS][MAX_CAND_CHARS];
    uint8_t cand_lens[MAX_EVAL_CANDS];
    uint8_t cand_has_unk[MAX_EVAL_CANDS];
    memset(cand_has_unk, 0, (size_t)eval_n);
    uint8_t primary_len = 0;

    for (int i = 0; i < eval_n; i++) {
        const char* cs = candidates_utf8[i];
        uint8_t len = 0;
        if (cs != NULL) {
            const char* cp_ptr = cs;
            while (*cp_ptr != '\0') {
                uint32_t cp = next_utf8_cp(&cp_ptr);
                if (cp == 0) break;
                uint32_t tid = lookup_char_id(&g_st, cp);
                if (tid == g_st.unk_id) {
                    cand_has_unk[i] = 1;
                }
                if (len < MAX_CAND_CHARS) {
                    cand_ids[i][len] = tid;
                }
                len++;
            }
        }
        if (len == 0 || len > MAX_CAND_CHARS) {
            cand_lens[i] = 0;
            continue;
        }
        cand_lens[i] = len;
        if (primary_len == 0) {
            primary_len = len;
        }
    }
    if (primary_len == 0) {
        pthread_mutex_unlock(&g_mu);
        return IME_RERANK_OK;
    }

    /* Step 1: exact logit for first char of every in-vocab candidate in primary length group.
       OOV candidates (containing unk_id) are excluded because [UNK] aggregates all unseen
       tokens in pretraining and would otherwise receive an artificially huge logit. */
    float raw_scores[MAX_EVAL_CANDS];
    uint8_t scored_mask[MAX_EVAL_CANDS];
    memset(scored_mask, 0, (size_t)eval_n);

    if (primary_len == 1u) {
        /* All 1-char candidates share the exact same normalizer lse0, which cancels in zero-centering! */
        for (int i = 0; i < eval_n; i++) {
            if (cand_lens[i] != 1u || cand_has_unk[i]) continue;
            raw_scores[i] = token_logit(&g_st, g_st.cached_last_h, cand_ids[i][0]);
            scored_mask[i] = 1;
        }
    } else {
        /* Multi-char candidates (2..MAX_CAND_CHARS): exact joint log-prob across ALL characters
           sum_{s=0}^{L-1} log P(c_s | prefix, c_0..c_{s-1}) via batched prefix-tree KV-cache.
           lse0 is identical for every candidate at step 0 and cancels cleanly during zero-centering. */
        uint8_t active_mask[MAX_EVAL_CANDS];
        int32_t cand_anc[MAX_EVAL_CANDS][MAX_TREE_DEPTH];
        memset(active_mask, 0, (size_t)eval_n);

        for (int i = 0; i < eval_n; i++) {
            if (cand_lens[i] != primary_len || cand_has_unk[i]) continue;
            raw_scores[i] = token_logit(&g_st, g_st.cached_last_h, cand_ids[i][0]);
            active_mask[i] = 1;
        }

        const uint32_t H = g_st.hidden_size;
        for (uint32_t step = 1u; step < primary_len; step++) {
            uint32_t depth = step - 1u;
            uint32_t branch_tids[MAX_BRANCHES];
            int32_t branch_parent[MAX_BRANCHES];
            int32_t branch_anc[MAX_BRANCHES * MAX_TREE_DEPTH];
            uint32_t num_branches = 0;

            for (int i = 0; i < eval_n; i++) {
                if (!active_mask[i]) continue;
                uint32_t tok = cand_ids[i][depth];
                int32_t par = (depth > 0u) ? cand_anc[i][depth - 1u] : -1;
                int found = -1;
                for (uint32_t b = 0; b < num_branches; b++) {
                    if (branch_tids[b] == tok && branch_parent[b] == par) {
                        found = (int)b;
                        break;
                    }
                }
                if (found >= 0) {
                    cand_anc[i][depth] = found;
                } else if (num_branches < MAX_BRANCHES) {
                    uint32_t b = num_branches++;
                    branch_tids[b] = tok;
                    branch_parent[b] = par;
                    for (uint32_t d = 0; d < depth; d++) {
                        branch_anc[b * MAX_TREE_DEPTH + d] = cand_anc[i][d];
                    }
                    cand_anc[i][depth] = (int32_t)b;
                } else {
                    /* Exceeded MAX_BRANCHES unique prefixes: leave unscored rather than fabricating a bonus. */
                    active_mask[i] = 0;
                }
            }

            if (num_branches == 0) break;

            float branch_lse[MAX_BRANCHES];
            int save_kv = (step + 1u < primary_len) ? 1 : 0;
            forward_tree_step(&g_st, branch_tids, branch_anc, depth, num_branches, g_st.cached_len, save_kv);
            compute_lse_batch(&g_st, g_st.branch_h, num_branches, branch_lse);

            for (int i = 0; i < eval_n; i++) {
                if (!active_mask[i]) continue;
                uint32_t b = (uint32_t)cand_anc[i][depth];
                const float* hb = g_st.branch_h + (size_t)b * H;
                raw_scores[i] += token_logit(&g_st, hb, cand_ids[i][step]) - branch_lse[b];
            }
        }

        for (int i = 0; i < eval_n; i++) {
            if (active_mask[i]) {
                scored_mask[i] = 1;
            }
        }
    }

    /* Zero-center within in-vocab primary group; keep OOV candidates strictly below in-vocab. */
    float sum = 0.0f;
    int cnt = 0;
    for (int i = 0; i < eval_n; i++) {
        if (scored_mask[i]) {
            sum += raw_scores[i];
            cnt++;
        }
    }
    float clamp_lim = (primary_len > 1u) ? 14.0f : 8.0f;
    float min_delta = 0.0f;
    if (cnt > 1) {
        float mean = sum / (float)cnt;
        int first_delta = 1;
        for (int i = 0; i < eval_n; i++) {
            if (scored_mask[i]) {
                float delta = raw_scores[i] - mean;
                if (delta > clamp_lim) delta = clamp_lim;
                if (delta < -clamp_lim) delta = -clamp_lim;
                out_scores[i] = delta;
                if (first_delta || delta < min_delta) {
                    min_delta = delta;
                    first_delta = 0;
                }
            }
        }
    }
    if (cnt >= 1) {
        float oov_delta = (min_delta < 0.0f ? min_delta : 0.0f) - 1.0f;
        if (oov_delta < -clamp_lim) oov_delta = -clamp_lim;
        for (int i = 0; i < eval_n; i++) {
            if (cand_lens[i] == primary_len && cand_has_unk[i]) {
                out_scores[i] = oov_delta;
            }
        }
    }

    pthread_mutex_unlock(&g_mu);
    return IME_RERANK_OK;
}

void ime_rerank_free(void) {
    pthread_mutex_lock(&g_mu);
    free_state_locked();
    pthread_mutex_unlock(&g_mu);
}
