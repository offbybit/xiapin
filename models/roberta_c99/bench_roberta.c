#define _POSIX_C_SOURCE 200809L

#include "../../include/ime_reranker.h"

#include <stdio.h>
#include <stdlib.h>
#include <time.h>

static int g_track = 0;
static long g_allocs = 0;
static long g_frees = 0;

void* __real_malloc(size_t size);
void* __real_calloc(size_t nmemb, size_t size);
void* __real_realloc(void* ptr, size_t size);
void  __real_free(void* ptr);

void* __wrap_malloc(size_t size) {
    if (g_track) g_allocs++;
    return __real_malloc(size);
}
void* __wrap_calloc(size_t nmemb, size_t size) {
    if (g_track) g_allocs++;
    return __real_calloc(nmemb, size);
}
void* __wrap_realloc(void* ptr, size_t size) {
    if (g_track) g_allocs++;
    return __real_realloc(ptr, size);
}
void __wrap_free(void* ptr) {
    if (g_track && ptr != NULL) g_frees++;
    __real_free(ptr);
}

static double now_ms(void) {
    struct timespec ts;
    clock_gettime(CLOCK_MONOTONIC, &ts);
    return (double)ts.tv_sec * 1e3 + (double)ts.tv_nsec * 1e-6;
}

static int cmp_double(const void* a, const void* b) {
    double da = *(const double*)a;
    double db = *(const double*)b;
    return (da > db) - (da < db);
}

int main(int argc, char** argv) {
    const char* model_path = argc > 1 ? argv[1] : "../../data/models/roberta_zh_l4_h256.bin";

    double t0 = now_ms();
    int rc = ime_rerank_init(model_path);
    double init_ms = now_ms() - t0;
    if (rc != IME_RERANK_OK) {
        fprintf(stderr, "ime_rerank_init(%s) failed: %d\n", model_path, rc);
        return 1;
    }
    printf("Init (%s): %.3f ms\n", model_path, init_ms);

    struct {
        const char* ctx;
        const char* cands[4];
        int n;
    } cases[] = {
        {"我想喝一杯", {"奶茶", "乃查", "耐插", NULL}, 3},
        {"帮我发一封", {"邮件", "右肩", "油煎", NULL}, 3},
        {"打开一个",   {"文件", "稳健", "温件", NULL}, 3},
        {"这个系统出现", {"问题", "温题", "文体", NULL}, 3},
        {"明天去北京", {"出差", "除茶", "初查", NULL}, 3},
        {"人工智能",   {"模型", "模拟", "魔性", NULL}, 3},
        {"今天天气",   {"真好", "针号", "珍豪", NULL}, 3},
        {"服务器没有", {"响应", "响声", "香影", NULL}, 3},
        {"比如人的姓名，我先输入", {"姓", "性", "行", "星"}, 4},
    };
    int ncases = (int)(sizeof(cases) / sizeof(cases[0]));

    g_track = 1;
    for (int i = 0; i < ncases; i++) {
        float scores[4];
        rc = ime_rerank(cases[i].ctx, cases[i].cands, cases[i].n, scores);
        if (rc != IME_RERANK_OK) {
            fprintf(stderr, "ime_rerank failed: %d\n", rc);
            return 1;
        }
        printf("  ctx=\"%s\" ->", cases[i].ctx);
        for (int j = 0; j < cases[i].n; j++) {
            printf(" %s:%+.2f", cases[i].cands[j], scores[j]);
        }
        printf("\n");
        if (i == ncases - 1) {
            /* Regression: after "比如人的姓名，我先输入", "姓" must outscore 性/行/星 */
            for (int j = 1; j < cases[i].n; j++) {
                if (scores[0] <= scores[j]) {
                    fprintf(stderr, "ERROR: expected 姓 (%.3f) > %s (%.3f)\n",
                            scores[0], cases[i].cands[j], scores[j]);
                    return 3;
                }
            }
        }
    }

    const int iters = 200;
    double lats[200];
    const char* bench_cands[16] = {
        "文件", "稳健", "温件", "文简", "闻见", "问件", "纹件", "吻见",
        "文建", "稳建", "问建", "纹建", "闻建", "文健", "稳见", "温健"
    };
    float bscores[16];
    for (int i = 0; i < iters; i++) {
        double s = now_ms();
        rc = ime_rerank("请帮我打开桌面上的那个", bench_cands, 16, bscores);
        lats[i] = now_ms() - s;
        if (rc != IME_RERANK_OK) return 1;
    }
    g_track = 0;

    qsort(lats, iters, sizeof(double), cmp_double);
    double sum = 0;
    for (int i = 0; i < iters; i++) sum += lats[i];
    printf("\nRoBERTa C99 bench (iters=%d, 16 cands, alloc_calls=%ld, free_calls=%ld):\n",
           iters, g_allocs, g_frees);
    printf("  min=%.3f ms | p50=%.3f ms | mean=%.3f ms | p99=%.3f ms | max=%.3f ms\n",
           lats[0], lats[iters/2], sum / iters, lats[(iters * 99) / 100], lats[iters - 1]);

    ime_rerank_free();
    if (g_allocs != 0 || g_frees != 0) {
        fprintf(stderr, "ERROR: hot-path heap allocations detected!\n");
        return 2;
    }
    return 0;
}
