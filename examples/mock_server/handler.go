package main

import (
	"encoding/json"
	"io"
	"math/rand/v2"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"
)

// ServerOptions configures the mock reranker HTTP/UDS handler.
type ServerOptions struct {
	Delay      time.Duration
	FailRate   float64
	FailStatus int
	ModelName  string
}

type wireCandidate struct {
	Index       int     `json:"index"`
	Text        string  `json:"text"`
	SyllableKey string  `json:"syllable_key"`
	BaseScore   float64 `json:"base_score"`
	LMScore     float64 `json:"lm_score"`
	UserScore   float64 `json:"user_score"`
}

type wireRequest struct {
	ContextPrefix string          `json:"context_prefix"`
	RawInput      string          `json:"raw_input"`
	SyllableKey   string          `json:"syllable_key"`
	TopK          int             `json:"top_k"`
	Candidates    []wireCandidate `json:"candidates"`
}

type wireScore struct {
	Index      int     `json:"index"`
	Score      float64 `json:"score"`
	Confidence float64 `json:"confidence"`
}

type wireResponse struct {
	Scores    []wireScore `json:"scores"`
	Model     string      `json:"model"`
	LatencyUs float64     `json:"latency_us"`
}

type contextRule struct {
	cue   string
	cand  string
	delta float64
}

// Mirrors examples/dummy_c99/dummy_reranker.c context-disambiguation rules.
var contextRules = []contextRule{
	{"我想用", "双拼", 4.5},
	{"我想用", "双频", -1.0},
	{"想用", "双拼", 4.0},
	{"使用", "双拼", 4.0},
	{"使用", "输入法", 3.8},

	{"今天天气", "真好", 4.5},
	{"今天天气", "正好", -1.0},
	{"天气", "真好", 4.2},
	{"天气", "不错", 4.0},
	{"天气", "晴朗", 4.0},
	{"天气", "正好", -1.0},

	{"打开", "文件", 4.5},
	{"打开", "稳健", -1.0},
	{"打开", "浏览器", 4.0},
	{"打开", "设置", 3.8},
	{"打开", "终端", 3.8},

	{"正在", "编译", 4.5},
	{"正在", "贬义", -1.0},
	{"正在", "运行", 4.0},
	{"正在", "下载", 3.8},
	{"正在", "处理", 3.8},

	{"学习", "编程", 4.5},
	{"学习", "边城", -1.0},
	{"学习", "技术", 4.0},
	{"学习", "算法", 4.0},
	{"学习", "方法", 3.6},

	{"发送", "邮件", 4.5},
	{"发送", "右肩", -1.0},
	{"发送", "消息", 4.2},
	{"发送", "请求", 4.0},

	{"配置", "环境", 4.5},
	{"配置", "幻景", -1.0},
	{"配置", "文件", 4.2},
	{"配置", "参数", 4.0},

	{"人工智能", "模型", 4.5},
	{"人工智能", "模拟", -1.0},
	{"人工智能", "技术", 4.0},
	{"人工智能", "算法", 4.0},

	{"服务器", "响应", 4.5},
	{"服务器", "响声", -1.0},
	{"服务器", "集群", 4.0},
	{"服务器", "端口", 3.8},

	{"测试", "通过", 4.5},
	{"测试", "痛过", -1.0},
	{"测试", "用例", 4.0},
	{"测试", "结果", 3.8},

	{"提交", "代码", 4.5},
	{"提交", "带吗", -1.0},
	{"提交", "申请", 4.0},
	{"提交", "表单", 3.8},

	{"保存", "文件", 4.5},
	{"保存", "数据", 4.2},
	{"保存", "设置", 4.0},

	{"连接", "数据库", 4.5},
	{"连接", "网络", 4.2},
	{"连接", "服务器", 4.0},

	{"修改", "密码", 4.5},
	{"修改", "配置", 4.2},
	{"修改", "代码", 4.0},

	{"安装", "依赖", 4.5},
	{"安装", "软件", 4.2},
	{"安装", "系统", 4.0},

	{"启动", "服务", 4.5},
	{"启动", "程序", 4.2},
	{"启动", "项目", 3.8},

	{"解决", "问题", 4.5},
	{"解决", "冲突", 4.2},
	{"解决", "方案", 4.0},

	{"提高", "效率", 4.5},
	{"提高", "性能", 4.2},
	{"提高", "质量", 4.0},

	{"减少", "延迟", 4.5},
	{"减少", "开销", 4.2},
	{"减少", "内存", 3.8},

	{"检查", "错误", 4.5},
	{"检查", "日志", 4.2},
	{"检查", "状态", 4.0},

	{"查看", "文档", 4.5},
	{"查看", "日志", 4.2},
	{"查看", "详情", 4.0},

	{"注意", "安全", 4.5},
	{"注意", "事项", 4.2},
	{"注意", "身体", 4.0},

	{"参加", "会议", 4.5},
	{"参加", "活动", 4.2},
	{"参加", "比赛", 4.0},

	{"整理", "资料", 4.5},
	{"整理", "思路", 4.2},
	{"整理", "文件", 4.0},

	{"非常", "感谢", 4.5},
	{"非常", "重要", 4.2},
	{"非常", "满意", 4.0},

	{"已经", "完成", 4.5},
	{"已经", "开始", 4.0},
	{"已经", "解决", 4.0},

	{"需要", "帮助", 4.2},
	{"需要", "时间", 4.0},
	{"需要", "注意", 3.8},

	{"输入法", "引擎", 4.2},
	{"输入法", "词库", 4.2},
	{"输入法", "候选", 4.0},

	{"双拼", "方案", 4.2},
	{"双拼", "输入法", 4.2},
	{"双拼", "键位", 4.0},

	{"性能", "优化", 4.5},
	{"性能", "测试", 4.2},
	{"内存", "分配", 4.5},
	{"内存", "泄漏", 4.2},
}

func matchContextCue(prefix, cue string) int {
	if cue == "" || len(prefix) < len(cue) {
		return 0
	}
	if strings.HasSuffix(prefix, cue) {
		return 2
	}
	window := prefix
	if len(window) > 48 {
		window = window[len(window)-48:]
	}
	if strings.Contains(window, cue) {
		return 1
	}
	return 0
}

func boundaryCharRepeats(prefix, cand string) bool {
	if prefix == "" || cand == "" {
		return false
	}
	lastRune, _ := utf8.DecodeLastRuneInString(prefix)
	firstRune, _ := utf8.DecodeRuneInString(cand)
	return lastRune != utf8.RuneError && firstRune != utf8.RuneError && lastRune == firstRune
}

func scoreCandidate(prefix, cand string) (float64, float64) {
	cpLen := utf8.RuneCountInString(cand)
	score := 0.0
	confidence := 0.60

	if cpLen == 2 {
		score += 0.15
	} else if cpLen >= 3 && cpLen <= 4 {
		score += 0.25
	}

	if cpLen == 1 && boundaryCharRepeats(prefix, cand) {
		score -= 0.10
	}

	if prefix != "" {
		matched := false
		for _, rule := range contextRules {
			if cand == rule.cand {
				switch matchContextCue(prefix, rule.cue) {
				case 2:
					score += rule.delta
					matched = true
				case 1:
					score += rule.delta * 0.65
					matched = true
				}
			}
		}
		if matched {
			confidence = 0.95
		}
	}

	return score, confidence
}

// NewHandler creates the HTTP mux serving GET /healthz and POST /rerank.
func NewHandler(opts ServerOptions) http.Handler {
	if opts.FailStatus == 0 {
		opts.FailStatus = http.StatusInternalServerError
	}
	if opts.ModelName == "" {
		opts.ModelName = "mock-reranker"
	}

	mux := http.NewServeMux()

	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})

	mux.HandleFunc("/rerank", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}

		start := time.Now()

		if opts.Delay > 0 {
			timer := time.NewTimer(opts.Delay)
			select {
			case <-timer.C:
			case <-r.Context().Done():
				timer.Stop()
				return
			}
		}

		if opts.FailRate > 0 {
			if opts.FailRate >= 1.0 || rand.Float64() < opts.FailRate {
				http.Error(w, "injected failure", opts.FailStatus)
				return
			}
		}

		body, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
		if err != nil || len(body) == 0 {
			http.Error(w, "invalid request body", http.StatusBadRequest)
			return
		}

		var req wireRequest
		if err := json.Unmarshal(body, &req); err != nil {
			http.Error(w, "malformed json", http.StatusBadRequest)
			return
		}

		scores := make([]wireScore, len(req.Candidates))
		for i, c := range req.Candidates {
			sc, conf := scoreCandidate(req.ContextPrefix, c.Text)
			scores[i] = wireScore{
				Index:      c.Index,
				Score:      sc,
				Confidence: conf,
			}
		}

		resp := wireResponse{
			Scores:    scores,
			Model:     opts.ModelName,
			LatencyUs: float64(time.Since(start).Microseconds()),
		}

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(resp)
	})

	return mux
}
