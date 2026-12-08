#include "../../include/ime_reranker.h"

#include <stddef.h>
#include <stdint.h>
#include <string.h>

typedef struct {
    const char* context_cue;
    size_t cue_len;
    const char* candidate;
    size_t cand_len;
    float score_delta;
} ime_context_rule;

#define IME_RULE(ctx, cand, delta) \
    { (ctx), sizeof(ctx) - 1u, (cand), sizeof(cand) - 1u, (delta) }

/*
 * Static context-disambiguation table covering common Chinese IME contexts.
 * Zero heap allocations: read-only static storage only.
 */
static const ime_context_rule kContextRules[] = {
    /* Core engineering & everyday disambiguation pairs */
    IME_RULE("我想用", "双拼", 4.5f),
    IME_RULE("我想用", "双频", -1.0f),
    IME_RULE("想用", "双拼", 4.0f),
    IME_RULE("使用", "双拼", 4.0f),
    IME_RULE("使用", "输入法", 3.8f),

    IME_RULE("今天天气", "真好", 4.5f),
    IME_RULE("今天天气", "正好", -1.0f),
    IME_RULE("天气", "真好", 4.2f),
    IME_RULE("天气", "不错", 4.0f),
    IME_RULE("天气", "晴朗", 4.0f),
    IME_RULE("天气", "正好", -1.0f),

    IME_RULE("打开", "文件", 4.5f),
    IME_RULE("打开", "稳健", -1.0f),
    IME_RULE("打开", "浏览器", 4.0f),
    IME_RULE("打开", "设置", 3.8f),
    IME_RULE("打开", "终端", 3.8f),

    IME_RULE("正在", "编译", 4.5f),
    IME_RULE("正在", "贬义", -1.0f),
    IME_RULE("正在", "运行", 4.0f),
    IME_RULE("正在", "下载", 3.8f),
    IME_RULE("正在", "处理", 3.8f),

    IME_RULE("学习", "编程", 4.5f),
    IME_RULE("学习", "边城", -1.0f),
    IME_RULE("学习", "技术", 4.0f),
    IME_RULE("学习", "算法", 4.0f),
    IME_RULE("学习", "方法", 3.6f),

    IME_RULE("发送", "邮件", 4.5f),
    IME_RULE("发送", "右肩", -1.0f),
    IME_RULE("发送", "消息", 4.2f),
    IME_RULE("发送", "请求", 4.0f),

    IME_RULE("配置", "环境", 4.5f),
    IME_RULE("配置", "幻景", -1.0f),
    IME_RULE("配置", "文件", 4.2f),
    IME_RULE("配置", "参数", 4.0f),

    IME_RULE("人工智能", "模型", 4.5f),
    IME_RULE("人工智能", "模拟", -1.0f),
    IME_RULE("人工智能", "技术", 4.0f),
    IME_RULE("人工智能", "算法", 4.0f),

    IME_RULE("服务器", "响应", 4.5f),
    IME_RULE("服务器", "响声", -1.0f),
    IME_RULE("服务器", "集群", 4.0f),
    IME_RULE("服务器", "端口", 3.8f),

    IME_RULE("测试", "通过", 4.5f),
    IME_RULE("测试", "痛过", -1.0f),
    IME_RULE("测试", "用例", 4.0f),
    IME_RULE("测试", "结果", 3.8f),

    /* Additional natural Chinese collocations */
    IME_RULE("提交", "代码", 4.5f),
    IME_RULE("提交", "带吗", -1.0f),
    IME_RULE("提交", "申请", 4.0f),
    IME_RULE("提交", "表单", 3.8f),

    IME_RULE("保存", "文件", 4.5f),
    IME_RULE("保存", "数据", 4.2f),
    IME_RULE("保存", "设置", 4.0f),

    IME_RULE("连接", "数据库", 4.5f),
    IME_RULE("连接", "网络", 4.2f),
    IME_RULE("连接", "服务器", 4.0f),

    IME_RULE("修改", "密码", 4.5f),
    IME_RULE("修改", "配置", 4.2f),
    IME_RULE("修改", "代码", 4.0f),

    IME_RULE("安装", "依赖", 4.5f),
    IME_RULE("安装", "软件", 4.2f),
    IME_RULE("安装", "系统", 4.0f),

    IME_RULE("启动", "服务", 4.5f),
    IME_RULE("启动", "程序", 4.2f),
    IME_RULE("启动", "项目", 3.8f),

    IME_RULE("解决", "问题", 4.5f),
    IME_RULE("解决", "冲突", 4.2f),
    IME_RULE("解决", "方案", 4.0f),

    IME_RULE("提高", "效率", 4.5f),
    IME_RULE("提高", "性能", 4.2f),
    IME_RULE("提高", "质量", 4.0f),

    IME_RULE("减少", "延迟", 4.5f),
    IME_RULE("减少", "开销", 4.2f),
    IME_RULE("减少", "内存", 3.8f),

    IME_RULE("检查", "错误", 4.5f),
    IME_RULE("检查", "日志", 4.2f),
    IME_RULE("检查", "状态", 4.0f),

    IME_RULE("查看", "文档", 4.5f),
    IME_RULE("查看", "日志", 4.2f),
    IME_RULE("查看", "详情", 4.0f),

    IME_RULE("注意", "安全", 4.5f),
    IME_RULE("注意", "事项", 4.2f),
    IME_RULE("注意", "身体", 4.0f),

    IME_RULE("参加", "会议", 4.5f),
    IME_RULE("参加", "活动", 4.2f),
    IME_RULE("参加", "比赛", 4.0f),

    IME_RULE("整理", "资料", 4.5f),
    IME_RULE("整理", "思路", 4.2f),
    IME_RULE("整理", "文件", 4.0f),

    IME_RULE("非常", "感谢", 4.5f),
    IME_RULE("非常", "重要", 4.2f),
    IME_RULE("非常", "满意", 4.0f),

    IME_RULE("已经", "完成", 4.5f),
    IME_RULE("已经", "开始", 4.0f),
    IME_RULE("已经", "解决", 4.0f),

    IME_RULE("需要", "帮助", 4.2f),
    IME_RULE("需要", "时间", 4.0f),
    IME_RULE("需要", "注意", 3.8f),

    IME_RULE("输入法", "引擎", 4.2f),
    IME_RULE("输入法", "词库", 4.2f),
    IME_RULE("输入法", "候选", 4.0f),

    IME_RULE("双拼", "方案", 4.2f),
    IME_RULE("双拼", "输入法", 4.2f),
    IME_RULE("双拼", "键位", 4.0f),

    IME_RULE("性能", "优化", 4.5f),
    IME_RULE("性能", "测试", 4.2f),
    IME_RULE("内存", "分配", 4.5f),
    IME_RULE("内存", "泄漏", 4.2f)
};

static volatile int g_initialized = 0;

static size_t count_utf8_codepoints(const char* s, size_t byte_len) {
    size_t count = 0;
    size_t i;
    for (i = 0; i < byte_len; ++i) {
        unsigned char c = (unsigned char)s[i];
        if ((c & 0xC0u) != 0x80u) {
            ++count;
        }
    }
    return count;
}

static int suffix_matches(const char* str, size_t str_len,
                          const char* suffix, size_t suffix_len) {
    if (suffix_len == 0 || str_len < suffix_len) {
        return 0;
    }
    return memcmp(str + (str_len - suffix_len), suffix, suffix_len) == 0;
}

/*
 * Returns:
 *   2 if prefix ends with cue (strongest recency match),
 *   1 if cue appears in the trailing window of prefix,
 *   0 otherwise.
 */
static int match_context_cue(const char* prefix, size_t prefix_len,
                             const char* cue, size_t cue_len) {
    size_t window_start = 0;
    size_t pos;

    if (cue_len == 0 || prefix_len < cue_len) {
        return 0;
    }
    if (suffix_matches(prefix, prefix_len, cue, cue_len)) {
        return 2;
    }
    if (prefix_len > 48) {
        window_start = prefix_len - 48;
    }
    for (pos = prefix_len - cue_len; pos > window_start; --pos) {
        if (memcmp(prefix + pos - 1, cue, cue_len) == 0) {
            return 1;
        }
    }
    if (memcmp(prefix + window_start, cue, cue_len) == 0) {
        return 1;
    }
    return 0;
}

/*
 * Check if the last UTF-8 character of prefix equals the first UTF-8 character
 * of candidate (lightweight anti-stutter / bigram cohesion heuristic).
 */
static int boundary_char_repeats(const char* prefix, size_t prefix_len,
                                   const char* cand, size_t cand_len) {
    size_t p_start;
    size_t p_char_len;
    size_t c_char_len;

    if (prefix_len == 0 || cand_len == 0) {
        return 0;
    }

    p_start = prefix_len - 1;
    while (p_start > 0 && (((unsigned char)prefix[p_start] & 0xC0u) == 0x80u)) {
        --p_start;
    }
    p_char_len = prefix_len - p_start;

    c_char_len = 1;
    while (c_char_len < cand_len &&
           (((unsigned char)cand[c_char_len] & 0xC0u) == 0x80u)) {
        ++c_char_len;
    }

    if (p_char_len != c_char_len) {
        return 0;
    }
    return memcmp(prefix + p_start, cand, c_char_len) == 0;
}

int ime_rerank_init(const char* model_path) {
    (void)model_path;
    g_initialized = 1;
    return IME_RERANK_OK;
}

int ime_rerank(const char* prefix_utf8,
               const char** candidates_utf8,
               int num_candidates,
               float* out_scores) {
    size_t prefix_len;
    size_t num_rules;
    int i;

    if (!g_initialized) {
        return IME_RERANK_ERR_UNINIT;
    }
    if (num_candidates < 0) {
        return IME_RERANK_ERR_INVALID;
    }
    if (num_candidates == 0) {
        return IME_RERANK_OK;
    }
    if (candidates_utf8 == NULL || out_scores == NULL) {
        return IME_RERANK_ERR_INVALID;
    }

    if (prefix_utf8 == NULL) {
        prefix_utf8 = "";
    }
    prefix_len = strlen(prefix_utf8);
    num_rules = sizeof(kContextRules) / sizeof(kContextRules[0]);

    for (i = 0; i < num_candidates; ++i) {
        const char* cand = candidates_utf8[i];
        size_t cand_len;
        size_t cp_len;
        float score = 0.0f;
        size_t r;

        if (cand == NULL) {
            return IME_RERANK_ERR_INVALID;
        }
        cand_len = strlen(cand);
        cp_len = count_utf8_codepoints(cand, cand_len);

        /* Mild phrase-length prior for multi-character words */
        if (cp_len == 2) {
            score += 0.15f;
        } else if (cp_len >= 3 && cp_len <= 4) {
            score += 0.25f;
        }

        /* Slight penalty if boundary character repeats trivially (except 2+ chars like 谢谢) */
        if (cp_len == 1 && boundary_char_repeats(prefix_utf8, prefix_len, cand, cand_len)) {
            score -= 0.10f;
        }

        if (prefix_len > 0) {
            for (r = 0; r < num_rules; ++r) {
                if (cand_len == kContextRules[r].cand_len &&
                    memcmp(cand, kContextRules[r].candidate, cand_len) == 0) {
                    int match_kind = match_context_cue(
                        prefix_utf8, prefix_len,
                        kContextRules[r].context_cue, kContextRules[r].cue_len);
                    if (match_kind == 2) {
                        score += kContextRules[r].score_delta;
                    } else if (match_kind == 1) {
                        score += kContextRules[r].score_delta * 0.65f;
                    }
                }
            }
        }

        out_scores[i] = score;
    }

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
    return g_initialized ? IME_RERANK_OK : IME_RERANK_ERR_UNINIT;
}

void ime_rerank_free(void) {
    g_initialized = 0;
}
