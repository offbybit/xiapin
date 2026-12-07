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
 * Release resources held by the reranker backend. Idempotent.
 */
void ime_rerank_free(void);

#ifdef __cplusplus
}
#endif

#endif /* IME_RERANKER_H */
