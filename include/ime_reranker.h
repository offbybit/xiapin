#ifndef IME_RERANKER_H
#define IME_RERANKER_H

#ifdef __cplusplus
extern "C" {
#endif

#define IME_RERANKER_ABI_VERSION 1

#define IME_RERANK_OK            0
#define IME_RERANK_ERR_INVALID  -1
#define IME_RERANK_ERR_UNINIT   -2
#define IME_RERANK_ERR_TIMEOUT  -3
#define IME_RERANK_ERR_INTERNAL -4

/*
 * Initialize the reranker backend with an optional UTF-8 model/config path.
 * model_path may be NULL or "" for built-in/stateless models.
 * Returns IME_RERANK_OK (0) on success, negative IME_RERANK_ERR_* on failure.
 */
int ime_rerank_init(const char* model_path);

/*
 * Score num_candidates UTF-8 candidate strings given prefix_utf8 context.
 * - prefix_utf8: NUL-terminated UTF-8 context string (NULL treated as "").
 * - candidates_utf8: array of num_candidates NUL-terminated UTF-8 strings.
 * - num_candidates: >= 0. If 0, returns IME_RERANK_OK immediately.
 * - out_scores: caller-allocated array of at least num_candidates floats.
 * Must perform zero heap allocations on the hot path.
 * Returns IME_RERANK_OK (0) on success, negative IME_RERANK_ERR_* on failure.
 */
int ime_rerank(const char* prefix_utf8,
               const char** candidates_utf8,
               int num_candidates,
               float* out_scores);

/*
 * Predict up to max_preds next UTF-8 characters/words given prefix_utf8 context.
 * Writes NUL-terminated UTF-8 strings sequentially into out_buf (capacity out_buf_cap),
 * writes their log-probabilities into out_scores[0..n-1], and sets *out_count = n.
 * Must perform zero heap allocations on the hot path.
 * Backends that do not support next-word prediction set *out_count = 0 and return IME_RERANK_OK.
 */
int ime_predict_next(const char* prefix_utf8,
                     int max_preds,
                     char* out_buf,
                     int out_buf_cap,
                     float* out_scores,
                     int* out_count);

/*
 * Release resources held by the reranker backend. Idempotent.
 */
void ime_rerank_free(void);

#ifdef __cplusplus
}
#endif

#endif /* IME_RERANKER_H */
