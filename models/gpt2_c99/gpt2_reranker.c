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
#define MAX_SEQ_LEN (MAX_PREFIX_TOKS + 2)
#define MAX_BATCH 16
#define MAX_EVAL_CANDS 64
#define MAX_CAND_CHARS 8
#define MAX_BRANCHES 6
#define GPT2_OMP_THREADS 4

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
    float* x;          /* [MAX_BATCH * H] */
    float* ln_buf;     /* [MAX_BATCH * H] */
    float* qkv;        /* [MAX_BATCH * 3 * H] */
    float* attn_out;   /* [MAX_BATCH * H] */
    float* proj;       /* [MAX_BATCH * H] */
    float* ff_mid;     /* [MAX_BATCH * I] */
    float* branch_h;   /* [MAX_BRANCHES * H] */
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

static inline float hsum256_ps(__m256 v) {
#if defined(__AVX2__) && defined(__FMA__)
    __m128 hi = _mm256_extractf128_ps(v, 1);
    __m128 lo = _mm256_castps256_ps128(v);
    __m128 s = _mm_add_ps(lo, hi);
    s = _mm_hadd_ps(s, s);
    s = _mm_hadd_ps(s, s);
    return _mm_cvtss_f32(s);
#else
    (void)v;
    return 0.0f;
#endif
}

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

/* Batched INT8 linear: y[b, o] = (bias ? bias[o] : 0) + scale[o] * dot(x[b, :], W_q8[o, :])
   Reads each weight row ONCE across all B tokens in parallel across OpenMP threads. */
static void linear_q8_batch(const float* x, const q8_mat* m, const float* bias,
                            float* y, uint32_t batch) {
    const uint32_t out_dim = m->rows;
    const uint32_t in_dim = m->cols;
    const float* scales = m->scales;
    const int8_t* wdata = m->data;

    if (batch == 1u) {
        #pragma omp parallel for schedule(static) num_threads(GPT2_OMP_THREADS)
        for (uint32_t o = 0; o < out_dim; o++) {
            float b = bias ? bias[o] : 0.0f;
            y[o] = b + scales[o] * dot_f32_i8(x, wdata + (size_t)o * in_dim, in_dim);
        }
        return;
    }

    #pragma omp parallel for schedule(static) num_threads(GPT2_OMP_THREADS)
    for (uint32_t o = 0; o < out_dim; o++) {
        const int8_t* wo = wdata + (size_t)o * in_dim;
        const float sc = scales[o];
        const float bv = bias ? bias[o] : 0.0f;

        uint32_t b = 0;
#if defined(__AVX2__) && defined(__FMA__)
        for (; b + 4u <= batch; b += 4u) {
            const float* x0 = x + (size_t)(b + 0u) * in_dim;
            const float* x1 = x + (size_t)(b + 1u) * in_dim;
            const float* x2 = x + (size_t)(b + 2u) * in_dim;
            const float* x3 = x + (size_t)(b + 3u) * in_dim;
            __m256 a0 = _mm256_setzero_ps();
            __m256 a1 = _mm256_setzero_ps();
            __m256 a2 = _mm256_setzero_ps();
            __m256 a3 = _mm256_setzero_ps();
            uint32_t i = 0;
            for (; i + 8u <= in_dim; i += 8u) {
                __m128i wb = _mm_loadl_epi64((const __m128i*)(wo + i));
                __m256 wv = _mm256_cvtepi32_ps(_mm256_cvtepi8_epi32(wb));
                a0 = _mm256_fmadd_ps(_mm256_loadu_ps(x0 + i), wv, a0);
                a1 = _mm256_fmadd_ps(_mm256_loadu_ps(x1 + i), wv, a1);
                a2 = _mm256_fmadd_ps(_mm256_loadu_ps(x2 + i), wv, a2);
                a3 = _mm256_fmadd_ps(_mm256_loadu_ps(x3 + i), wv, a3);
            }
            float s0 = hsum256_ps(a0);
            float s1 = hsum256_ps(a1);
            float s2 = hsum256_ps(a2);
            float s3 = hsum256_ps(a3);
            for (; i < in_dim; i++) {
                float wv = (float)wo[i];
                s0 += x0[i] * wv;
                s1 += x1[i] * wv;
                s2 += x2[i] * wv;
                s3 += x3[i] * wv;
            }
            y[(size_t)(b + 0u) * out_dim + o] = bv + sc * s0;
            y[(size_t)(b + 1u) * out_dim + o] = bv + sc * s1;
            y[(size_t)(b + 2u) * out_dim + o] = bv + sc * s2;
            y[(size_t)(b + 3u) * out_dim + o] = bv + sc * s3;
        }
#endif
        for (; b < batch; b++) {
            const float* xb = x + (size_t)b * in_dim;
            y[(size_t)b * out_dim + o] = bv + sc * dot_f32_i8(xb, wo, in_dim);
        }
    }
}

static void layer_norm_batch(const float* src, float* dst,
                             const float* w, const float* b,
                             uint32_t batch, uint32_t dim) {
    for (uint32_t t = 0; t < batch; t++) {
        const float* xs = src + (size_t)t * dim;
        float* xd = dst + (size_t)t * dim;
        float mean = 0.0f;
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
    }
}

static void gelu_new_inplace(float* x, size_t n) {
    const float k0 = 0.7978845608028654f;
    const float k1 = 0.044715f;
    for (size_t i = 0; i < n; i++) {
        float v = x[i];
        x[i] = 0.5f * v * (1.0f + tanhf(k0 * (v + k1 * v * v * v)));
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

    for (uint32_t l = 0; l < st->num_layers; l++) {
        const gpt2_layer* lw = &st->layers[l];
        layer_norm_batch(st->x, st->ln_buf, lw->ln1_w, lw->ln1_b, count, H);
        linear_q8_batch(st->ln_buf, &lw->c_attn_w, lw->c_attn_b, st->qkv, count);

        float* lk = st->kv_k + (size_t)l * MAX_SEQ_LEN * H;
        float* lv = st->kv_v + (size_t)l * MAX_SEQ_LEN * H;

        /* Store K, V for new positions into persistent KV-Cache */
        for (uint32_t t = 0; t < count; t++) {
            const float* qkv_t = st->qkv + (size_t)t * 3u * H;
            uint32_t pos = start_pos + t;
            memcpy(lk + (size_t)pos * H, qkv_t + H,      H * sizeof(float));
            memcpy(lv + (size_t)pos * H, qkv_t + 2u * H, H * sizeof(float));
        }

        /* Causal multi-head self-attention for each new position */
        for (uint32_t t = 0; t < count; t++) {
            const uint32_t pos = start_pos + t;
            const uint32_t kv_len = pos + 1u;
            const float* q_t = st->qkv + (size_t)t * 3u * H;
            float* out_t = st->attn_out + (size_t)t * H;

            for (uint32_t h = 0; h < heads; h++) {
                const uint32_t off = h * hd;
                const float* qh = q_t + off;
                float max_s = -1e30f;
                for (uint32_t j = 0; j < kv_len; j++) {
                    const float* kj = lk + (size_t)j * H + off;
                    float s = dot_f32_f32(qh, kj, hd) * inv_sqrt_hd;
                    st->att_scores[j] = s;
                    if (s > max_s) max_s = s;
                }
                float sum_e = 0.0f;
                for (uint32_t j = 0; j < kv_len; j++) {
                    float e = expf(st->att_scores[j] - max_s);
                    st->att_scores[j] = e;
                    sum_e += e;
                }
                float inv_sum = 1.0f / sum_e;
                float* oh = out_t + off;
                memset(oh, 0, hd * sizeof(float));
                for (uint32_t j = 0; j < kv_len; j++) {
                    float p = st->att_scores[j] * inv_sum;
                    const float* vj = lv + (size_t)j * H + off;
                    for (uint32_t d = 0; d < hd; d++) {
                        oh[d] += p * vj[d];
                    }
                }
            }
        }

        linear_q8_batch(st->attn_out, &lw->c_proj_w, lw->c_proj_b, st->proj, count);
        for (size_t i = 0; i < (size_t)count * H; i++) st->x[i] += st->proj[i];

        layer_norm_batch(st->x, st->ln_buf, lw->ln2_w, lw->ln2_b, count, H);
        linear_q8_batch(st->ln_buf, &lw->c_fc_w, lw->c_fc_b, st->ff_mid, count);
        gelu_new_inplace(st->ff_mid, (size_t)count * I);
        linear_q8_batch(st->ff_mid, &lw->c_mlp_w, lw->c_mlp_b, st->proj, count);
        for (size_t i = 0; i < (size_t)count * H; i++) st->x[i] += st->proj[i];
    }

    layer_norm_batch(st->x + (size_t)(count - 1u) * H, st->cached_last_h, st->ln_f_w, st->ln_f_b, 1u, H);
}

/* Forward B independent branch tokens (e.g., unique first chars of 2-char candidates)
   at the SAME position `prefix_len`, attending to persistent KV-Cache [0..prefix_len-1] + self,
   WITHOUT modifying the persistent prefix KV-Cache. Writes final norm vectors to st->branch_h[0..B-1]. */
static void forward_branches(gpt2_state* st, const uint32_t* branch_tids, uint32_t B, uint32_t prefix_len) {
    const uint32_t H = st->hidden_size;
    const uint32_t I = st->inter_size;
    const uint32_t heads = st->num_heads;
    const uint32_t hd = st->head_dim;
    const float inv_sqrt_hd = 1.0f / sqrtf((float)hd);

    embed_tokens(st, branch_tids, B, prefix_len, 1, st->x);

    for (uint32_t l = 0; l < st->num_layers; l++) {
        const gpt2_layer* lw = &st->layers[l];
        layer_norm_batch(st->x, st->ln_buf, lw->ln1_w, lw->ln1_b, B, H);
        linear_q8_batch(st->ln_buf, &lw->c_attn_w, lw->c_attn_b, st->qkv, B);

        const float* lk = st->kv_k + (size_t)l * MAX_SEQ_LEN * H;
        const float* lv = st->kv_v + (size_t)l * MAX_SEQ_LEN * H;

        for (uint32_t b = 0; b < B; b++) {
            const float* qkv_b = st->qkv + (size_t)b * 3u * H;
            const float* q_b = qkv_b;
            const float* k_self = qkv_b + H;
            const float* v_self = qkv_b + 2u * H;
            float* out_b = st->attn_out + (size_t)b * H;

            for (uint32_t h = 0; h < heads; h++) {
                const uint32_t off = h * hd;
                const float* qh = q_b + off;
                float max_s = -1e30f;
                for (uint32_t j = 0; j < prefix_len; j++) {
                    float s = dot_f32_f32(qh, lk + (size_t)j * H + off, hd) * inv_sqrt_hd;
                    st->att_scores[j] = s;
                    if (s > max_s) max_s = s;
                }
                float s_self = dot_f32_f32(qh, k_self + off, hd) * inv_sqrt_hd;
                st->att_scores[prefix_len] = s_self;
                if (s_self > max_s) max_s = s_self;

                float sum_e = 0.0f;
                for (uint32_t j = 0; j <= prefix_len; j++) {
                    float e = expf(st->att_scores[j] - max_s);
                    st->att_scores[j] = e;
                    sum_e += e;
                }
                float inv_sum = 1.0f / sum_e;
                float* oh = out_b + off;
                memset(oh, 0, hd * sizeof(float));
                for (uint32_t j = 0; j < prefix_len; j++) {
                    float p = st->att_scores[j] * inv_sum;
                    const float* vj = lv + (size_t)j * H + off;
                    for (uint32_t d = 0; d < hd; d++) oh[d] += p * vj[d];
                }
                float p_self = st->att_scores[prefix_len] * inv_sum;
                const float* vs = v_self + off;
                for (uint32_t d = 0; d < hd; d++) oh[d] += p_self * vs[d];
            }
        }

        linear_q8_batch(st->attn_out, &lw->c_proj_w, lw->c_proj_b, st->proj, B);
        for (size_t i = 0; i < (size_t)B * H; i++) st->x[i] += st->proj[i];

        layer_norm_batch(st->x, st->ln_buf, lw->ln2_w, lw->ln2_b, B, H);
        linear_q8_batch(st->ln_buf, &lw->c_fc_w, lw->c_fc_b, st->ff_mid, B);
        gelu_new_inplace(st->ff_mid, (size_t)B * I);
        linear_q8_batch(st->ff_mid, &lw->c_mlp_w, lw->c_mlp_b, st->proj, B);
        for (size_t i = 0; i < (size_t)B * H; i++) st->x[i] += st->proj[i];
    }

    layer_norm_batch(st->x, st->branch_h, st->ln_f_w, st->ln_f_b, B, H);
}

/* Compute exact log-sum-exp over vocabulary for B hidden vectors in ONE parallel pass over wte. */
static void compute_lse_batch(const gpt2_state* st, const float* h_vecs, uint32_t B, float* out_lse) {
    const uint32_t V = st->vocab_size;
    const uint32_t H = st->hidden_size;
    const float* scales = st->wte.scales;
    const int8_t* wdata = st->wte.data;

    /* Streaming online log-sum-exp per thread, then exact merge */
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
        double lsum[MAX_BRANCHES];
        for (uint32_t b = 0; b < B; b++) {
            lmax[b] = -1e30f;
            lsum[b] = 0.0;
        }

        for (uint32_t v = v_start; v < v_end; v++) {
            const int8_t* wv = wdata + (size_t)v * H;
            const float sc = scales[v];
            for (uint32_t b = 0; b < B; b++) {
                float logit = sc * dot_f32_i8(h_vecs + (size_t)b * H, wv, H);
                if (logit > lmax[b]) {
                    lsum[b] = lsum[b] * exp((double)(lmax[b] - logit)) + 1.0;
                    lmax[b] = logit;
                } else {
                    lsum[b] += exp((double)(logit - lmax[b]));
                }
            }
        }
        for (uint32_t b = 0; b < B; b++) {
            t_max[tid][b] = lmax[b];
            t_sum[tid][b] = lsum[b];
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

    size_t sc_floats =
        (size_t)MAX_BATCH * (7u * H + I) +
        (size_t)MAX_BRANCHES * H +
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
    g_st.att_scores = sp;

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

    if (prefix_utf8 == NULL || prefix_utf8[0] == '\0') {
        pthread_mutex_unlock(&g_mu);
        return IME_RERANK_OK;
    }

    /* Extract last MAX_CTX_CHARS non-whitespace codepoints into ring buffer */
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
        pthread_mutex_unlock(&g_mu);
        return IME_RERANK_OK;
    }

    uint32_t cur_ids[MAX_PREFIX_TOKS];
    cur_ids[0] = g_st.bos_id;
    uint32_t ctx_len = ctx_total < MAX_CTX_CHARS ? ctx_total : MAX_CTX_CHARS;
    uint32_t start_idx = ctx_total > MAX_CTX_CHARS ? (ctx_total - MAX_CTX_CHARS) : 0;
    for (uint32_t i = 0; i < ctx_len; i++) {
        cur_ids[1u + i] = ctx_ring[(start_idx + i) % MAX_CTX_CHARS];
    }
    uint32_t cur_len = 1u + ctx_len;

    /* Incremental longest-common-prefix KV-Cache reuse */
    uint32_t lcp = 0;
    uint32_t min_l = cur_len < g_st.cached_len ? cur_len : g_st.cached_len;
    while (lcp < min_l && cur_ids[lcp] == g_st.cached_ids[lcp]) {
        lcp++;
    }
    if (lcp < cur_len) {
        /* Process newly added suffix in chunks of up to MAX_BATCH */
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
        /* Prefix shrank (e.g. backspace); recompute last token to refresh cached_last_h */
        uint32_t last_pos = cur_len - 1u;
        forward_prefix_chunk(&g_st, cur_ids + last_pos, 1u, last_pos);
        g_st.cached_len = cur_len;
        g_st.cached_lse0_valid = 0;
    }

    /* Tokenize candidates and find primary length group (matches candidates[0]) */
    int eval_n = num_candidates < MAX_EVAL_CANDS ? num_candidates : MAX_EVAL_CANDS;
    uint32_t cand_ids[MAX_EVAL_CANDS][MAX_CAND_CHARS];
    uint8_t cand_lens[MAX_EVAL_CANDS];
    uint8_t primary_len = 0;

    for (int i = 0; i < eval_n; i++) {
        const char* cs = candidates_utf8[i];
        uint8_t len = 0;
        if (cs != NULL) {
            const char* cp_ptr = cs;
            while (*cp_ptr != '\0') {
                uint32_t cp = next_utf8_cp(&cp_ptr);
                if (cp == 0) break;
                if (len < MAX_CAND_CHARS) {
                    cand_ids[i][len] = lookup_char_id(&g_st, cp);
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

    /* Step 1: exact logit for first char of every candidate in primary length group (0 forward passes!) */
    float raw_scores[MAX_EVAL_CANDS];
    uint8_t scored_mask[MAX_EVAL_CANDS];
    memset(scored_mask, 0, (size_t)eval_n);

    if (primary_len == 1u) {
        /* All 1-char candidates share the exact same normalizer lse0, which cancels in zero-centering! */
        for (int i = 0; i < eval_n; i++) {
            if (cand_lens[i] != 1u) continue;
            raw_scores[i] = token_logit(&g_st, g_st.cached_last_h, cand_ids[i][0]);
            scored_mask[i] = 1;
        }
    } else {
        /* Multi-char candidates: exact log P(c0|prefix) + log P(c1|prefix,c0) via batched KV-Cache branches */
        if (!g_st.cached_lse0_valid) {
            compute_lse_batch(&g_st, g_st.cached_last_h, 1u, &g_st.cached_lse0);
            g_st.cached_lse0_valid = 1;
        }

        uint32_t branch_tids[MAX_BRANCHES];
        uint32_t num_branches = 0;
        for (int i = 0; i < eval_n; i++) {
            if (cand_lens[i] != primary_len) continue;
            uint32_t t0 = cand_ids[i][0];
            int found = 0;
            for (uint32_t b = 0; b < num_branches; b++) {
                if (branch_tids[b] == t0) { found = 1; break; }
            }
            if (!found && num_branches < MAX_BRANCHES) {
                branch_tids[num_branches++] = t0;
            }
        }

        float branch_lse1[MAX_BRANCHES];
        if (num_branches > 0) {
            forward_branches(&g_st, branch_tids, num_branches, g_st.cached_len);
            compute_lse_batch(&g_st, g_st.branch_h, num_branches, branch_lse1);
        }

        const uint32_t H = g_st.hidden_size;
        for (int i = 0; i < eval_n; i++) {
            if (cand_lens[i] != primary_len) continue;
            uint32_t t0 = cand_ids[i][0];
            uint32_t t1 = cand_ids[i][1];
            float lp0 = token_logit(&g_st, g_st.cached_last_h, t0) - g_st.cached_lse0;

            int bidx = -1;
            for (uint32_t b = 0; b < num_branches; b++) {
                if (branch_tids[b] == t0) { bidx = (int)b; break; }
            }
            if (bidx >= 0) {
                const float* hb = g_st.branch_h + (size_t)bidx * H;
                float lp1 = token_logit(&g_st, hb, t1) - branch_lse1[bidx];
                raw_scores[i] = 0.5f * (lp0 + lp1);
            } else {
                /* Tail candidate outside top-6 branches: fallback to step-0 log prob */
                raw_scores[i] = lp0 - 2.0f;
            }
            scored_mask[i] = 1;
        }
    }

    /* Zero-center within primary group */
    float sum = 0.0f;
    int cnt = 0;
    for (int i = 0; i < eval_n; i++) {
        if (scored_mask[i]) {
            sum += raw_scores[i];
            cnt++;
        }
    }
    if (cnt > 1) {
        float mean = sum / (float)cnt;
        for (int i = 0; i < eval_n; i++) {
            if (scored_mask[i]) {
                float delta = raw_scores[i] - mean;
                if (delta > 8.0f) delta = 8.0f;
                if (delta < -8.0f) delta = -8.0f;
                out_scores[i] = delta;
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
