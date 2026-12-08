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

#define ROBM_MAGIC "ROBM0001"
#define ROBM_HEADER_SIZE 64u
#define MAX_CTX_CHARS 24
#define MAX_CAND_CHARS 8
#define MAX_SEQ_LEN (MAX_CTX_CHARS + MAX_CAND_CHARS + 2) /* [CLS] + ctx + masks + [SEP] <= 34 */
#define MAX_EVAL_CANDS 64
#define MAX_LEN_GROUPS 1

typedef struct {
    uint32_t cp;
    uint32_t id;
} char_map_entry;

typedef struct {
    const float* q_w;
    const float* q_b;
    const float* k_w;
    const float* k_b;
    const float* v_w;
    const float* v_b;
    const float* o_w;
    const float* o_b;
    const float* attn_ln_w;
    const float* attn_ln_b;
    const float* ff1_w;
    const float* ff1_b;
    const float* ff2_w;
    const float* ff2_b;
    const float* ff_ln_w;
    const float* ff_ln_b;
} bert_layer_weights;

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
    uint32_t cls_id;
    uint32_t sep_id;
    uint32_t mask_id;
    uint32_t unk_id;
    uint32_t char_map_count;

    const char_map_entry* char_map;
    const float* word_emb;
    const float* pos_emb;
    const float* emb_ln_w;
    const float* emb_ln_b;
    bert_layer_weights* layers;
    const float* mlm_dense_w;
    const float* mlm_dense_b;
    const float* mlm_ln_w;
    const float* mlm_ln_b;
    const float* mlm_bias;

    /* Pre-allocated scratch buffers (zero heap allocs during ime_rerank) */
    float* scratch_buf;
    float* x;           /* [MAX_SEQ_LEN * H] */
    float* q;           /* [MAX_SEQ_LEN * H] */
    float* k;           /* [MAX_SEQ_LEN * H] */
    float* v;           /* [MAX_SEQ_LEN * H] */
    float* attn_out;    /* [MAX_SEQ_LEN * H] */
    float* proj;        /* [MAX_SEQ_LEN * H] */
    float* ff_mid;      /* [MAX_SEQ_LEN * I] */
    float* att_scores;  /* [MAX_SEQ_LEN * MAX_SEQ_LEN] */
    float* mlm_h;       /* [MAX_CAND_CHARS * H] */
} roberta_state;

static pthread_mutex_t g_mu = PTHREAD_MUTEX_INITIALIZER;
static roberta_state g_st = { .initialized = 0, .fd = -1 };

static uint32_t read_u32_le(const uint8_t* p) {
    return (uint32_t)p[0] | ((uint32_t)p[1] << 8) | ((uint32_t)p[2] << 16) | ((uint32_t)p[3] << 24);
}

/* Decode one UTF-8 codepoint from *ptr, advancing *ptr. Returns 0 on NUL/end. */
static uint32_t next_utf8_cp(const char** ptr) {
    const unsigned char* s = (const unsigned char*)(*ptr);
    unsigned char c0 = s[0];
    if (c0 == 0) {
        return 0;
    }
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

static uint32_t lookup_char_id(const roberta_state* st, uint32_t cp) {
    if (cp >= 'A' && cp <= 'Z') {
        cp = cp - 'A' + 'a';
    }
    uint32_t lo = 0;
    uint32_t hi = st->char_map_count;
    while (lo < hi) {
        uint32_t mid = lo + ((hi - lo) >> 1);
        uint32_t mcp = st->char_map[mid].cp;
        if (mcp == cp) {
            return st->char_map[mid].id;
        }
        if (mcp < cp) {
            lo = mid + 1;
        } else {
            hi = mid;
        }
    }
    return st->unk_id;
}

static inline float dot_f32(const float* a, const float* b, uint32_t n) {
#if defined(__AVX2__) && defined(__FMA__)
    __m256 acc0 = _mm256_setzero_ps();
    __m256 acc1 = _mm256_setzero_ps();
    __m256 acc2 = _mm256_setzero_ps();
    __m256 acc3 = _mm256_setzero_ps();
    uint32_t i = 0;
    for (; i + 32u <= n; i += 32u) {
        acc0 = _mm256_fmadd_ps(_mm256_loadu_ps(a + i),      _mm256_loadu_ps(b + i),      acc0);
        acc1 = _mm256_fmadd_ps(_mm256_loadu_ps(a + i + 8u), _mm256_loadu_ps(b + i + 8u), acc1);
        acc2 = _mm256_fmadd_ps(_mm256_loadu_ps(a + i + 16u),_mm256_loadu_ps(b + i + 16u),acc2);
        acc3 = _mm256_fmadd_ps(_mm256_loadu_ps(a + i + 24u),_mm256_loadu_ps(b + i + 24u),acc3);
    }
    acc0 = _mm256_add_ps(_mm256_add_ps(acc0, acc1), _mm256_add_ps(acc2, acc3));
    for (; i + 8u <= n; i += 8u) {
        acc0 = _mm256_fmadd_ps(_mm256_loadu_ps(a + i), _mm256_loadu_ps(b + i), acc0);
    }
    __m128 hi128 = _mm256_extractf128_ps(acc0, 1);
    __m128 lo128 = _mm256_castps256_ps128(acc0);
    __m128 sum4 = _mm_add_ps(lo128, hi128);
    sum4 = _mm_hadd_ps(sum4, sum4);
    sum4 = _mm_hadd_ps(sum4, sum4);
    float sum = _mm_cvtss_f32(sum4);
    for (; i < n; i++) {
        sum += a[i] * b[i];
    }
    return sum;
#else
    float sum = 0.0f;
    for (uint32_t i = 0; i < n; i++) {
        sum += a[i] * b[i];
    }
    return sum;
#endif
}

/* Cache-blocked 4-token GEMM: reuses each weight row w[o] across 4 tokens in registers. */
static void linear_2d(const float* x, const float* w, const float* bias,
                      float* y, uint32_t seq, uint32_t in_dim, uint32_t out_dim) {
    uint32_t t = 0;
    for (; t + 4u <= seq; t += 4u) {
        const float* x0 = x + (size_t)(t + 0u) * in_dim;
        const float* x1 = x + (size_t)(t + 1u) * in_dim;
        const float* x2 = x + (size_t)(t + 2u) * in_dim;
        const float* x3 = x + (size_t)(t + 3u) * in_dim;
        float* y0 = y + (size_t)(t + 0u) * out_dim;
        float* y1 = y + (size_t)(t + 1u) * out_dim;
        float* y2 = y + (size_t)(t + 2u) * out_dim;
        float* y3 = y + (size_t)(t + 3u) * out_dim;
        for (uint32_t o = 0; o < out_dim; o++) {
            const float* wo = w + (size_t)o * in_dim;
            float b = bias[o];
#if defined(__AVX2__) && defined(__FMA__)
            __m256 a0 = _mm256_setzero_ps();
            __m256 a1 = _mm256_setzero_ps();
            __m256 a2 = _mm256_setzero_ps();
            __m256 a3 = _mm256_setzero_ps();
            uint32_t i = 0;
            for (; i + 8u <= in_dim; i += 8u) {
                __m256 wv = _mm256_loadu_ps(wo + i);
                a0 = _mm256_fmadd_ps(_mm256_loadu_ps(x0 + i), wv, a0);
                a1 = _mm256_fmadd_ps(_mm256_loadu_ps(x1 + i), wv, a1);
                a2 = _mm256_fmadd_ps(_mm256_loadu_ps(x2 + i), wv, a2);
                a3 = _mm256_fmadd_ps(_mm256_loadu_ps(x3 + i), wv, a3);
            }
            /* Horizontal reduce 4 ymm registers */
            __m128 s0 = _mm_add_ps(_mm256_castps256_ps128(a0), _mm256_extractf128_ps(a0, 1));
            __m128 s1 = _mm_add_ps(_mm256_castps256_ps128(a1), _mm256_extractf128_ps(a1, 1));
            __m128 s2 = _mm_add_ps(_mm256_castps256_ps128(a2), _mm256_extractf128_ps(a2, 1));
            __m128 s3 = _mm_add_ps(_mm256_castps256_ps128(a3), _mm256_extractf128_ps(a3, 1));
            __m128 h01 = _mm_hadd_ps(s0, s1);
            __m128 h23 = _mm_hadd_ps(s2, s3);
            __m128 sum = _mm_hadd_ps(h01, h23);
            float res[4];
            _mm_storeu_ps(res, sum);
            for (; i < in_dim; i++) {
                float wv = wo[i];
                res[0] += x0[i] * wv;
                res[1] += x1[i] * wv;
                res[2] += x2[i] * wv;
                res[3] += x3[i] * wv;
            }
            y0[o] = b + res[0];
            y1[o] = b + res[1];
            y2[o] = b + res[2];
            y3[o] = b + res[3];
#else
            y0[o] = b + dot_f32(x0, wo, in_dim);
            y1[o] = b + dot_f32(x1, wo, in_dim);
            y2[o] = b + dot_f32(x2, wo, in_dim);
            y3[o] = b + dot_f32(x3, wo, in_dim);
#endif
        }
    }
    for (; t < seq; t++) {
        const float* xt = x + (size_t)t * in_dim;
        float* yt = y + (size_t)t * out_dim;
        for (uint32_t o = 0; o < out_dim; o++) {
            yt[o] = bias[o] + dot_f32(xt, w + (size_t)o * in_dim, in_dim);
        }
    }
}

static void layer_norm_inplace(float* x, const float* w, const float* b, uint32_t seq, uint32_t dim) {
    for (uint32_t t = 0; t < seq; t++) {
        float* xt = x + (size_t)t * dim;
        float mean = 0.0f;
        for (uint32_t i = 0; i < dim; i++) {
            mean += xt[i];
        }
        mean /= (float)dim;
        float var = 0.0f;
        for (uint32_t i = 0; i < dim; i++) {
            float d = xt[i] - mean;
            var += d * d;
        }
        var /= (float)dim;
        float inv_std = 1.0f / sqrtf(var + 1e-12f);
        for (uint32_t i = 0; i < dim; i++) {
            xt[i] = (xt[i] - mean) * inv_std * w[i] + b[i];
        }
    }
}

static void gelu_inplace(float* x, size_t n) {
    /* Fast tanh approximation accurate to <1e-4 for BERT GELU */
    const float k0 = 0.7978845608f; /* sqrt(2/pi) */
    const float k1 = 0.044715f;
    for (size_t i = 0; i < n; i++) {
        float v = x[i];
        float inner = k0 * (v + k1 * v * v * v);
        x[i] = 0.5f * v * (1.0f + tanhf(inner));
    }
}

static void add_residual_inplace(float* dst, const float* src, size_t n) {
    for (size_t i = 0; i < n; i++) {
        dst[i] += src[i];
    }
}

static void run_masked_lm_hidden(roberta_state* st,
                                 const uint32_t* ctx_ids, uint32_t ctx_len,
                                 uint32_t mask_count) {
    const uint32_t H = st->hidden_size;
    const uint32_t I = st->inter_size;
    const uint32_t heads = st->num_heads;
    const uint32_t hd = st->head_dim;
    const float inv_sqrt_hd = 1.0f / sqrtf((float)hd);

    uint32_t ids[MAX_SEQ_LEN];
    uint32_t seq = 0;
    ids[seq++] = st->cls_id;
    for (uint32_t i = 0; i < ctx_len; i++) {
        ids[seq++] = ctx_ids[i];
    }
    const uint32_t mask_start = seq;
    for (uint32_t i = 0; i < mask_count; i++) {
        ids[seq++] = st->mask_id;
    }
    ids[seq++] = st->sep_id;

    /* 1. Embeddings: word_emb[id] + pos_emb[pos] (token_type[0] pre-folded) */
    for (uint32_t t = 0; t < seq; t++) {
        const float* we = st->word_emb + (size_t)ids[t] * H;
        const float* pe = st->pos_emb + (size_t)t * H;
        float* xt = st->x + (size_t)t * H;
        for (uint32_t j = 0; j < H; j++) {
            xt[j] = we[j] + pe[j];
        }
    }
    layer_norm_inplace(st->x, st->emb_ln_w, st->emb_ln_b, seq, H);

    /* 2. Transformer Encoder Layers */
    for (uint32_t l = 0; l < st->num_layers; l++) {
        const bert_layer_weights* lw = &st->layers[l];
        linear_2d(st->x, lw->q_w, lw->q_b, st->q, seq, H, H);
        linear_2d(st->x, lw->k_w, lw->k_b, st->k, seq, H, H);
        linear_2d(st->x, lw->v_w, lw->v_b, st->v, seq, H, H);

        /* Multi-head self-attention */
        for (uint32_t h = 0; h < heads; h++) {
            const uint32_t off = h * hd;
            for (uint32_t i = 0; i < seq; i++) {
                const float* qi = st->q + (size_t)i * H + off;
                float* row = st->att_scores + (size_t)i * seq;
                float max_s = -1e30f;
                for (uint32_t j = 0; j < seq; j++) {
                    const float* kj = st->k + (size_t)j * H + off;
                    float s = dot_f32(qi, kj, hd) * inv_sqrt_hd;
                    row[j] = s;
                    if (s > max_s) {
                        max_s = s;
                    }
                }
                float sum_e = 0.0f;
                for (uint32_t j = 0; j < seq; j++) {
                    float e = expf(row[j] - max_s);
                    row[j] = e;
                    sum_e += e;
                }
                float inv_sum = 1.0f / sum_e;
                for (uint32_t j = 0; j < seq; j++) {
                    row[j] *= inv_sum;
                }

                float* out_ih = st->attn_out + (size_t)i * H + off;
                memset(out_ih, 0, hd * sizeof(float));
                for (uint32_t j = 0; j < seq; j++) {
                    float p = row[j];
                    const float* vj = st->v + (size_t)j * H + off;
                    for (uint32_t d = 0; d < hd; d++) {
                        out_ih[d] += p * vj[d];
                    }
                }
            }
        }

        linear_2d(st->attn_out, lw->o_w, lw->o_b, st->proj, seq, H, H);
        add_residual_inplace(st->x, st->proj, (size_t)seq * H);
        layer_norm_inplace(st->x, lw->attn_ln_w, lw->attn_ln_b, seq, H);

        /* Feed-forward network */
        linear_2d(st->x, lw->ff1_w, lw->ff1_b, st->ff_mid, seq, H, I);
        gelu_inplace(st->ff_mid, (size_t)seq * I);
        linear_2d(st->ff_mid, lw->ff2_w, lw->ff2_b, st->proj, seq, I, H);
        add_residual_inplace(st->x, st->proj, (size_t)seq * H);
        layer_norm_inplace(st->x, lw->ff_ln_w, lw->ff_ln_b, seq, H);
    }

    /* 3. MLM Transform Head ONLY at the mask_count masked positions.
       Since within-group zero-centering cancels the per-position log-softmax normalizer
       identically, we project only the candidate token IDs directly against word_emb! */
    const float* x_masks = st->x + (size_t)mask_start * H;
    linear_2d(x_masks, st->mlm_dense_w, st->mlm_dense_b, st->mlm_h, mask_count, H, H);
    gelu_inplace(st->mlm_h, (size_t)mask_count * H);
    layer_norm_inplace(st->mlm_h, st->mlm_ln_w, st->mlm_ln_b, mask_count, H);
}

static void free_state_locked(void) {
    if (g_st.scratch_buf != NULL) {
        free(g_st.scratch_buf);
        g_st.scratch_buf = NULL;
    }
    if (g_st.layers != NULL) {
        free(g_st.layers);
        g_st.layers = NULL;
    }
    if (g_st.map_base != NULL && g_st.map_base != MAP_FAILED) {
        munmap(g_st.map_base, g_st.map_size);
        g_st.map_base = NULL;
    }
    if (g_st.fd >= 0) {
        close(g_st.fd);
        g_st.fd = -1;
    }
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
    if (fstat(fd, &sb) != 0 || sb.st_size < (off_t)ROBM_HEADER_SIZE) {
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
    if (memcmp(bytes, ROBM_MAGIC, 8) != 0) {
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
    g_st.cls_id = read_u32_le(bytes + 32);
    g_st.sep_id = read_u32_le(bytes + 36);
    g_st.mask_id = read_u32_le(bytes + 40);
    g_st.unk_id = read_u32_le(bytes + 44);
    g_st.char_map_count = read_u32_le(bytes + 48);

    if (g_st.vocab_size == 0 || g_st.hidden_size == 0 || g_st.num_layers == 0 ||
        g_st.num_heads == 0 || (g_st.hidden_size % g_st.num_heads) != 0) {
        free_state_locked();
        pthread_mutex_unlock(&g_mu);
        return IME_RERANK_ERR_INVALID;
    }
    g_st.head_dim = g_st.hidden_size / g_st.num_heads;

    size_t off = ROBM_HEADER_SIZE;
    size_t cm_bytes = (size_t)g_st.char_map_count * sizeof(char_map_entry);
    if (off + cm_bytes > fsize) {
        free_state_locked();
        pthread_mutex_unlock(&g_mu);
        return IME_RERANK_ERR_INVALID;
    }
    g_st.char_map = (const char_map_entry*)(bytes + off);
    off += cm_bytes;
    off = (off + 63u) & ~(size_t)63u;

    const size_t H = g_st.hidden_size;
    const size_t I = g_st.inter_size;
    const size_t V = g_st.vocab_size;
    const size_t P = g_st.max_pos;
    const size_t L = g_st.num_layers;

    size_t need_floats = V * H + P * H + H + H
        + L * (4 * H * H + 4 * H + 2 * H + I * H + I + H * I + H + 2 * H)
        + H * H + H + 2 * H + V;
    if (off + need_floats * sizeof(float) > fsize) {
        free_state_locked();
        pthread_mutex_unlock(&g_mu);
        return IME_RERANK_ERR_INVALID;
    }

    g_st.layers = (bert_layer_weights*)calloc(L, sizeof(bert_layer_weights));
    if (g_st.layers == NULL) {
        free_state_locked();
        pthread_mutex_unlock(&g_mu);
        return IME_RERANK_ERR_INTERNAL;
    }

    const float* cur = (const float*)(bytes + off);
    g_st.word_emb = cur; cur += V * H;
    g_st.pos_emb  = cur; cur += P * H;
    g_st.emb_ln_w = cur; cur += H;
    g_st.emb_ln_b = cur; cur += H;

    for (size_t l = 0; l < L; l++) {
        bert_layer_weights* lw = &g_st.layers[l];
        lw->q_w = cur; cur += H * H;
        lw->q_b = cur; cur += H;
        lw->k_w = cur; cur += H * H;
        lw->k_b = cur; cur += H;
        lw->v_w = cur; cur += H * H;
        lw->v_b = cur; cur += H;
        lw->o_w = cur; cur += H * H;
        lw->o_b = cur; cur += H;
        lw->attn_ln_w = cur; cur += H;
        lw->attn_ln_b = cur; cur += H;
        lw->ff1_w = cur; cur += I * H;
        lw->ff1_b = cur; cur += I;
        lw->ff2_w = cur; cur += H * I;
        lw->ff2_b = cur; cur += H;
        lw->ff_ln_w = cur; cur += H;
        lw->ff_ln_b = cur; cur += H;
    }
    g_st.mlm_dense_w = cur; cur += H * H;
    g_st.mlm_dense_b = cur; cur += H;
    g_st.mlm_ln_w    = cur; cur += H;
    g_st.mlm_ln_b    = cur; cur += H;
    g_st.mlm_bias    = cur; cur += V;

    /* Pre-allocate scratch arena so ime_rerank() performs ZERO heap allocations */
    size_t scratch_floats =
        6u * MAX_SEQ_LEN * H +
        MAX_SEQ_LEN * I +
        MAX_SEQ_LEN * MAX_SEQ_LEN +
        MAX_CAND_CHARS * H;
    g_st.scratch_buf = (float*)malloc(scratch_floats * sizeof(float));
    if (g_st.scratch_buf == NULL) {
        free_state_locked();
        pthread_mutex_unlock(&g_mu);
        return IME_RERANK_ERR_INTERNAL;
    }

    float* sp = g_st.scratch_buf;
    g_st.x          = sp; sp += MAX_SEQ_LEN * H;
    g_st.q          = sp; sp += MAX_SEQ_LEN * H;
    g_st.k          = sp; sp += MAX_SEQ_LEN * H;
    g_st.v          = sp; sp += MAX_SEQ_LEN * H;
    g_st.attn_out   = sp; sp += MAX_SEQ_LEN * H;
    g_st.proj       = sp; sp += MAX_SEQ_LEN * H;
    g_st.ff_mid     = sp; sp += MAX_SEQ_LEN * I;
    g_st.att_scores = sp; sp += MAX_SEQ_LEN * MAX_SEQ_LEN;
    g_st.mlm_h      = sp;

    g_st.initialized = 1;
    /* One-shot warmup pass to pre-fault Transformer weight pages before first keystroke */
    {
        uint32_t warm_ctx[1] = { g_st.cls_id };
        run_masked_lm_hidden(&g_st, warm_ctx, 1u, 1u);
    }
    pthread_mutex_unlock(&g_mu);
    return IME_RERANK_OK;
}

int ime_rerank(const char* prefix_utf8,
               const char** candidates_utf8,
               int num_candidates,
               float* out_scores) {
    if (num_candidates < 0) {
        return IME_RERANK_ERR_INVALID;
    }
    if (num_candidates == 0) {
        return IME_RERANK_OK;
    }
    if (candidates_utf8 == NULL || out_scores == NULL) {
        return IME_RERANK_ERR_INVALID;
    }

    for (int i = 0; i < num_candidates; i++) {
        out_scores[i] = 0.0f;
    }

    pthread_mutex_lock(&g_mu);
    if (!g_st.initialized) {
        pthread_mutex_unlock(&g_mu);
        return IME_RERANK_ERR_UNINIT;
    }

    /* If there is no prior context, leave base dictionary/userdb ranking untouched. */
    if (prefix_utf8 == NULL || prefix_utf8[0] == '\0') {
        pthread_mutex_unlock(&g_mu);
        return IME_RERANK_OK;
    }

    /* Extract last MAX_CTX_CHARS non-whitespace codepoints from prefix_utf8 (zero-alloc ring). */
    uint32_t ctx_ring[MAX_CTX_CHARS];
    uint32_t ctx_total = 0;
    const char* p = prefix_utf8;
    while (*p != '\0') {
        uint32_t cp = next_utf8_cp(&p);
        if (cp == 0 || cp == ' ' || cp == '\t' || cp == '\n' || cp == '\r') {
            continue;
        }
        ctx_ring[ctx_total % MAX_CTX_CHARS] = lookup_char_id(&g_st, cp);
        ctx_total++;
    }
    if (ctx_total == 0) {
        pthread_mutex_unlock(&g_mu);
        return IME_RERANK_OK;
    }

    uint32_t ctx_ids[MAX_CTX_CHARS];
    uint32_t ctx_len = ctx_total < MAX_CTX_CHARS ? ctx_total : MAX_CTX_CHARS;
    uint32_t start_idx = ctx_total > MAX_CTX_CHARS ? (ctx_total - MAX_CTX_CHARS) : 0;
    for (uint32_t i = 0; i < ctx_len; i++) {
        ctx_ids[i] = ctx_ring[(start_idx + i) % MAX_CTX_CHARS];
    }

    int eval_n = num_candidates < MAX_EVAL_CANDS ? num_candidates : MAX_EVAL_CANDS;
    uint32_t cand_ids[MAX_EVAL_CANDS][MAX_CAND_CHARS];
    uint8_t cand_lens[MAX_EVAL_CANDS];
    uint8_t cand_has_unk[MAX_EVAL_CANDS];
    memset(cand_has_unk, 0, (size_t)eval_n);

    /* Tokenize candidates and find up to MAX_LEN_GROUPS distinct lengths to score. */
    uint8_t group_lens[MAX_LEN_GROUPS] = {0};
    int group_counts[MAX_LEN_GROUPS] = {0};
    int num_groups = 0;

    for (int i = 0; i < eval_n; i++) {
        const char* cs = candidates_utf8[i];
        uint8_t len = 0;
        if (cs != NULL) {
            const char* cp_ptr = cs;
            while (*cp_ptr != '\0') {
                uint32_t cp = next_utf8_cp(&cp_ptr);
                if (cp == 0) {
                    break;
                }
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

        int found = -1;
        for (int g = 0; g < num_groups; g++) {
            if (group_lens[g] == len) {
                found = g;
                group_counts[g]++;
                break;
            }
        }
        if (found < 0 && num_groups < MAX_LEN_GROUPS) {
            group_lens[num_groups] = len;
            group_counts[num_groups] = 1;
            num_groups++;
        }
    }

    float raw_scores[MAX_EVAL_CANDS];
    uint8_t scored_mask[MAX_EVAL_CANDS];
    memset(scored_mask, 0, (size_t)eval_n);

    for (int g = 0; g < num_groups; g++) {
        /* Skip singleton secondary lengths to save latency when only 1 candidate has that length. */
        if (g > 0 && group_counts[g] < 2) {
            continue;
        }
        uint32_t mlen = group_lens[g];
        run_masked_lm_hidden(&g_st, ctx_ids, ctx_len, mlen);

        const uint32_t V = g_st.vocab_size;
        const uint32_t H = g_st.hidden_size;
        for (int i = 0; i < eval_n; i++) {
            if (cand_lens[i] != mlen || cand_has_unk[i]) {
                continue;
            }
            float sum_logit = 0.0f;
            for (uint32_t m = 0; m < mlen; m++) {
                uint32_t tid = cand_ids[i][m];
                if (tid >= V) {
                    tid = g_st.unk_id;
                }
                const float* hm = g_st.mlm_h + (size_t)m * H;
                const float* emb = g_st.word_emb + (size_t)tid * H;
                sum_logit += g_st.mlm_bias[tid] + dot_f32(hm, emb, H);
            }
            raw_scores[i] = sum_logit / (float)mlen;
            scored_mask[i] = 1;
        }
    }

    /* Zero-center within each in-vocab scored group; keep OOV candidates below in-vocab. */
    for (int g = 0; g < num_groups; g++) {
        uint8_t mlen = group_lens[g];
        float sum = 0.0f;
        int cnt = 0;
        for (int i = 0; i < eval_n; i++) {
            if (scored_mask[i] && cand_lens[i] == mlen) {
                sum += raw_scores[i];
                cnt++;
            }
        }
        float min_delta = 0.0f;
        if (cnt > 1) {
            float mean = sum / (float)cnt;
            int first_delta = 1;
            for (int i = 0; i < eval_n; i++) {
                if (scored_mask[i] && cand_lens[i] == mlen) {
                    float delta = raw_scores[i] - mean;
                    if (delta > 6.0f) delta = 6.0f;
                    if (delta < -6.0f) delta = -6.0f;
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
            if (oov_delta < -6.0f) oov_delta = -6.0f;
            for (int i = 0; i < eval_n; i++) {
                if (cand_lens[i] == mlen && cand_has_unk[i]) {
                    out_scores[i] = oov_delta;
                }
            }
        }
    }

    pthread_mutex_unlock(&g_mu);
    return IME_RERANK_OK;
}

int ime_predict_next(const char* prefix_utf8,
                     int max_preds,
                     char* out_buf,
                     int out_buf_cap,
                     float* out_scores,
                     int* out_count) {
    (void)prefix_utf8;
    (void)max_preds;
    (void)out_buf;
    (void)out_buf_cap;
    (void)out_scores;
    if (out_count != NULL) {
        *out_count = 0;
    }
    return IME_RERANK_OK;
}

void ime_rerank_free(void) {
    pthread_mutex_lock(&g_mu);
    free_state_locked();
    pthread_mutex_unlock(&g_mu);
}
