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
    const char* model_path = argc > 1 ? argv[1] : "../../data/models/gpt2_distil_zh_q8.bin";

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
        {"比如人的姓名，我先输入姓名然后",   {"再", "在", "载", NULL}, 3},
        {"比如人的姓名，我先输入姓名然后再", {"在", "再", "载", NULL}, 3},
        {"比如人的姓名，我先输入",           {"姓", "性", "行", "星"}, 4},
        {"帮我发一封",                       {"邮件", "右键", "右肩", "油煎"}, 4},
        {"我想喝一杯",                       {"奶茶", "乃查", "耐插", NULL}, 3},
        {"打开一个",                         {"文件", "稳健", "问卷", NULL}, 3},
        {"把这行代码",                       {"提交", "体教", "踢脚", NULL}, 3},
        {"今天天气",                         {"真好", "正好", "针号", NULL}, 3},
        {"服务器没有",                       {"响应", "响声", "香影", NULL}, 3},
        {"他的死穴也恰好藏在这三条",         {"公理", "公里", "功力", "公立"}, 4},
        {"今天跑了五",                       {"公里", "公理", "功力", NULL}, 3},
    };
    int ncases = (int)(sizeof(cases) / sizeof(cases[0]));

    g_track = 1;
    for (int i = 0; i < ncases; i++) {
        float scores[4];
        double s = now_ms();
        rc = ime_rerank(cases[i].ctx, cases[i].cands, cases[i].n, scores);
        double dt = now_ms() - s;
        if (rc != IME_RERANK_OK) {
            fprintf(stderr, "ime_rerank failed: %d\n", rc);
            return 1;
        }
        printf("  [%.2f ms] ctx=\"%s\" ->", dt, cases[i].ctx);
        for (int j = 0; j < cases[i].n; j++) {
            printf(" %s:%+.2f", cases[i].cands[j], scores[j]);
        }
        printf("\n");
        /* Assert candidates[0] wins strictly on every single regression case! */
        for (int j = 1; j < cases[i].n; j++) {
            if (scores[0] <= scores[j]) {
                fprintf(stderr, "ERROR: case %d expected %s (%.3f) > %s (%.3f)\n",
                        i, cases[i].cands[0], scores[0], cases[i].cands[j], scores[j]);
                return 3;
            }
        }
    }

    /* Benchmark 1: KV-Cache hit on 1-char candidates */
    const int iters = 100;
    double lats1[100], lats2[100], lats_inc[100];
    const char* c1[4] = {"姓", "性", "行", "星"};
    const char* c2[6] = {"邮件", "右键", "又见", "有间", "右肩", "油煎"};
    float sc[6];

    ime_rerank("比如人的姓名，我先输入", c1, 4, sc); /* warm cache */
    for (int i = 0; i < iters; i++) {
        double s = now_ms();
        ime_rerank("比如人的姓名，我先输入", c1, 4, sc);
        lats1[i] = now_ms() - s;
    }

    ime_rerank("帮我发一封", c2, 6, sc); /* warm cache */
    for (int i = 0; i < iters; i++) {
        double s = now_ms();
        ime_rerank("帮我发一封", c2, 6, sc);
        lats2[i] = now_ms() - s;
    }

    /* Benchmark 3: Incremental +2 char prefix extension (simulated new word) */
    for (int i = 0; i < iters; i++) {
        ime_rerank("比如人的姓名，我先输入", c1, 4, sc);
        double s = now_ms();
        ime_rerank("比如人的姓名，我先输入姓名", c1, 4, sc);
        lats_inc[i] = now_ms() - s;
    }
    g_track = 0;

    qsort(lats1, iters, sizeof(double), cmp_double);
    qsort(lats2, iters, sizeof(double), cmp_double);
    qsort(lats_inc, iters, sizeof(double), cmp_double);

    printf("\nGPT-2 INT8 C99 bench (alloc_calls=%ld, free_calls=%ld):\n", g_allocs, g_frees);
    printf("  1-char KV-hit:      p50=%.3f ms | p99=%.3f ms\n", lats1[iters/2], lats1[(iters*99)/100]);
    printf("  +2 char prefix inc: p50=%.3f ms | p99=%.3f ms\n", lats_inc[iters/2], lats_inc[(iters*99)/100]);
    printf("  2-char 6-branch:    p50=%.3f ms | p99=%.3f ms\n", lats2[iters/2], lats2[(iters*99)/100]);

    /* Test ime_predict_next (still tracking zero hot-path allocs!) */
    const char* pred_ctxs[] = {
        "非常",
        "不好",
        "帮我发一封",
        "今天天气",
        "他的死穴也恰好藏在这三条",
    };
    g_track = 1;
    printf("\nNext-word predictions (ime_predict_next):\n");
    for (int i = 0; i < (int)(sizeof(pred_ctxs) / sizeof(pred_ctxs[0])); i++) {
        char pbuf[512];
        float pscores[16];
        int pcnt = 0;
        double s = now_ms();
        rc = ime_predict_next(pred_ctxs[i], 12, pbuf, (int)sizeof(pbuf), pscores, &pcnt);
        double dt = now_ms() - s;
        if (rc != IME_RERANK_OK || pcnt <= 0) {
            fprintf(stderr, "ERROR: ime_predict_next(%s) failed rc=%d cnt=%d\n", pred_ctxs[i], rc, pcnt);
            return 4;
        }
        printf("  [%.2f ms] \"%s\" ->", dt, pred_ctxs[i]);
        const char* cur = pbuf;
        for (int k = 0; k < pcnt && k < 10; k++) {
            printf(" %s(%.2f)", cur, pscores[k]);
            while (*cur != '\0') cur++;
            cur++;
        }
        printf("\n");
    }
    g_track = 0;

    ime_rerank_free();
    if (g_allocs != 0 || g_frees != 0) {
        fprintf(stderr, "ERROR: hot-path heap allocations detected!\n");
        return 2;
    }
    return 0;
}
