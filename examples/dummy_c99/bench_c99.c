#define _POSIX_C_SOURCE 199309L

#include "../../include/ime_reranker.h"

#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <time.h>

/* Linker --wrap hooks to prove zero heap allocation during ime_rerank(). */
void* __real_malloc(size_t size);
void* __real_calloc(size_t nmemb, size_t size);
void* __real_realloc(void* ptr, size_t size);
void  __real_free(void* ptr);

static volatile unsigned long g_alloc_calls = 0;
static volatile unsigned long g_free_calls = 0;
static volatile int g_track_allocs = 0;

void* __wrap_malloc(size_t size) {
    if (g_track_allocs) {
        ++g_alloc_calls;
    }
    return __real_malloc(size);
}

void* __wrap_calloc(size_t nmemb, size_t size) {
    if (g_track_allocs) {
        ++g_alloc_calls;
    }
    return __real_calloc(nmemb, size);
}

void* __wrap_realloc(void* ptr, size_t size) {
    if (g_track_allocs) {
        ++g_alloc_calls;
    }
    return __real_realloc(ptr, size);
}

void __wrap_free(void* ptr) {
    if (g_track_allocs) {
        ++g_free_calls;
    }
    __real_free(ptr);
}

static int cmp_double(const void* a, const void* b) {
    double da = *(const double*)a;
    double db = *(const double*)b;
    if (da < db) return -1;
    if (da > db) return 1;
    return 0;
}

static double elapsed_us(const struct timespec* start, const struct timespec* end) {
    double s = (double)(end->tv_sec - start->tv_sec) * 1e6;
    double ns = (double)(end->tv_nsec - start->tv_nsec) * 1e-3;
    return s + ns;
}

static int verify_contracts(void) {
    float scores[8];
    const char* sample_cands[3] = {"双频", "双拼", "爽拼"};
    int rc;

    /* 1. Uninitialized check */
    ime_rerank_free();
    rc = ime_rerank("我想用", sample_cands, 3, scores);
    if (rc != IME_RERANK_ERR_UNINIT) {
        fprintf(stderr, "FAIL: expected IME_RERANK_ERR_UNINIT, got %d\n", rc);
        return 1;
    }

    /* 2. Init succeeds with NULL or path */
    rc = ime_rerank_init(NULL);
    if (rc != IME_RERANK_OK) {
        fprintf(stderr, "FAIL: ime_rerank_init(NULL) returned %d\n", rc);
        return 1;
    }

    /* 3. num_candidates == 0 returns IME_RERANK_OK immediately */
    rc = ime_rerank("我想用", NULL, 0, NULL);
    if (rc != IME_RERANK_OK) {
        fprintf(stderr, "FAIL: num_candidates == 0 returned %d\n", rc);
        return 1;
    }

    /* 4. Invalid args return IME_RERANK_ERR_INVALID */
    if (ime_rerank("我想用", sample_cands, -1, scores) != IME_RERANK_ERR_INVALID) {
        fprintf(stderr, "FAIL: negative num_candidates did not return ERR_INVALID\n");
        return 1;
    }
    if (ime_rerank("我想用", NULL, 2, scores) != IME_RERANK_ERR_INVALID) {
        fprintf(stderr, "FAIL: NULL candidates_utf8 did not return ERR_INVALID\n");
        return 1;
    }
    if (ime_rerank("我想用", sample_cands, 2, NULL) != IME_RERANK_ERR_INVALID) {
        fprintf(stderr, "FAIL: NULL out_scores did not return ERR_INVALID\n");
        return 1;
    }

    /* 5. prefix_utf8 == NULL treated as "" */
    rc = ime_rerank(NULL, sample_cands, 3, scores);
    if (rc != IME_RERANK_OK) {
        fprintf(stderr, "FAIL: prefix_utf8 == NULL returned %d\n", rc);
        return 1;
    }

    /* 6. Context-sensitive disambiguation cases */
    {
        struct {
            const char* prefix;
            const char* cands[4];
            int count;
            int expected_best_idx;
        } cases[] = {
            {"我想用", {"双频", "双拼", "水瓶"}, 3, 1},
            {"今天天气", {"正好", "真好", "阵豪"}, 3, 1},
            {"打开", {"稳健", "文件", "问卷"}, 3, 1},
            {"正在", {"贬义", "编译", "便宜"}, 3, 1},
            {"学习", {"边城", "编程", "编成"}, 3, 1},
            {"发送", {"右肩", "邮件", "有件"}, 3, 1},
            {"配置", {"幻景", "环境", "换镜"}, 3, 1},
            {"人工智能", {"模拟", "模型", "磨行"}, 3, 1},
            {"服务器", {"响声", "响应", "想应"}, 3, 1},
            {"测试", {"痛过", "通过", "同过"}, 3, 1},
        };
        size_t ncases = sizeof(cases) / sizeof(cases[0]);
        size_t c;
        for (c = 0; c < ncases; ++c) {
            int best = 0;
            int j;
            rc = ime_rerank(cases[c].prefix, cases[c].cands, cases[c].count, scores);
            if (rc != IME_RERANK_OK) {
                fprintf(stderr, "FAIL: case %zu returned %d\n", c, rc);
                return 1;
            }
            for (j = 1; j < cases[c].count; ++j) {
                if (scores[j] > scores[best]) {
                    best = j;
                }
            }
            if (best != cases[c].expected_best_idx) {
                fprintf(stderr, "FAIL: case %zu (%s): best=%d (%s, %.2f), want %d (%s, %.2f)\n",
                        c, cases[c].prefix,
                        best, cases[c].cands[best], scores[best],
                        cases[c].expected_best_idx,
                        cases[c].cands[cases[c].expected_best_idx],
                        scores[cases[c].expected_best_idx]);
                return 1;
            }
        }
    }

    return 0;
}

int main(void) {
    enum {
        WARMUP_ITERS = 1000,
        BENCH_ITERS = 20000,
        NUM_CANDS = 16
    };
    const char* prefix = "我最近在学习编程，今天我想用";
    const char* cands[NUM_CANDS] = {
        "双频", "双拼", "爽拼", "水瓶",
        "文件", "编译", "编程", "邮件",
        "环境", "模型", "响应", "通过",
        "方案", "输入法", "配置", "测试"
    };
    float scores[NUM_CANDS];
    static double latencies[BENCH_ITERS];
    double sum = 0.0;
    double min_us = 1e12;
    double p99_us;
    double mean_us;
    int i;

    if (verify_contracts() != 0) {
        return 1;
    }

    /* Warmup */
    for (i = 0; i < WARMUP_ITERS; ++i) {
        if (ime_rerank(prefix, cands, NUM_CANDS, scores) != IME_RERANK_OK) {
            fprintf(stderr, "FAIL: warmup ime_rerank failed\n");
            return 1;
        }
    }

    /* Benchmark with heap allocation tracking active */
    g_alloc_calls = 0;
    g_free_calls = 0;
    g_track_allocs = 1;

    for (i = 0; i < BENCH_ITERS; ++i) {
        struct timespec t0, t1;
        int rc;
        double dt;
        clock_gettime(CLOCK_MONOTONIC, &t0);
        rc = ime_rerank(prefix, cands, NUM_CANDS, scores);
        clock_gettime(CLOCK_MONOTONIC, &t1);
        if (rc != IME_RERANK_OK) {
            g_track_allocs = 0;
            fprintf(stderr, "FAIL: bench ime_rerank failed at iter %d\n", i);
            return 1;
        }
        dt = elapsed_us(&t0, &t1);
        latencies[i] = dt;
        sum += dt;
        if (dt < min_us) {
            min_us = dt;
        }
    }

    g_track_allocs = 0;

    if (g_alloc_calls != 0 || g_free_calls != 0) {
        fprintf(stderr, "FAIL: zero-alloc violated! alloc_calls=%lu free_calls=%lu\n",
                g_alloc_calls, g_free_calls);
        return 1;
    }

    qsort(latencies, BENCH_ITERS, sizeof(double), cmp_double);
    mean_us = sum / (double)BENCH_ITERS;
    p99_us = latencies[(size_t)((double)BENCH_ITERS * 0.99)];

    printf("dummy_c99 bench: iters=%d cands=%d alloc_calls=%lu free_calls=%lu\n",
           BENCH_ITERS, NUM_CANDS, g_alloc_calls, g_free_calls);
    printf("latency_us: min=%.3f mean=%.3f p99=%.3f max=%.3f\n",
           min_us, mean_us, p99_us, latencies[BENCH_ITERS - 1]);

    ime_rerank_free();
    ime_rerank_free(); /* idempotent check */
    return 0;
}
