package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"shuangpin/config"
	"shuangpin/core"
	"shuangpin/core/dict"
	"shuangpin/core/reranker"
	"shuangpin/core/reranker/cabi"
	"shuangpin/core/reranker/uds"
	"shuangpin/core/userdb"
)

type PoolCandidate struct {
	Text        string  `json:"text"`
	SyllableKey string  `json:"syllable_key"`
	BaseScore   float64 `json:"base_score"`
	LMScore     float64 `json:"lm_score"`
	UserScore   float64 `json:"user_score"`
}

type DatasetCase struct {
	ID         string          `json:"id"`
	Context    string          `json:"context"`
	Keys       string          `json:"keys"`
	Scheme     string          `json:"scheme,omitempty"`
	Expected   string          `json:"expected"`
	Acceptable []string        `json:"acceptable,omitempty"`
	Candidates []PoolCandidate `json:"candidates,omitempty"`
}

type EvalConfig struct {
	DictPath     string
	DatasetPath  string
	Scheme       string
	Mode         string // "all", "noop", "c_abi", "uds_http"
	ConfigPath   string
	UDSSocket    string
	HTTPEndpoint string
	ModelPath    string
	TimeoutMs    int
	RerankWeight float64 // < 0 means use config or default (2.0)
	Iters        int
	InjectDelay  time.Duration
	PoolOnly     bool
}

type LatencyStats struct {
	Samples int     `json:"samples"`
	MinUs   float64 `json:"min_us"`
	MeanUs  float64 `json:"mean_us"`
	P50Us   float64 `json:"p50_us"`
	P95Us   float64 `json:"p95_us"`
	P99Us   float64 `json:"p99_us"`
	MaxUs   float64 `json:"max_us"`
	MinMs   float64 `json:"min_ms"`
	MeanMs  float64 `json:"mean_ms"`
	P50Ms   float64 `json:"p50_ms"`
	P95Ms   float64 `json:"p95_ms"`
	P99Ms   float64 `json:"p99_ms"`
	MaxMs   float64 `json:"max_ms"`
}

type DegradationStats struct {
	TotalCalls         uint64  `json:"total_calls"`
	SuccessCalls       uint64  `json:"success_calls"`
	TimeoutCalls       uint64  `json:"timeout_calls"`
	ErrorCalls         uint64  `json:"error_calls"`
	FallbackCalls      uint64  `json:"fallback_calls"`
	DegradationRatePct float64 `json:"degradation_rate_pct"`
	CircuitOpenTrips   uint64  `json:"circuit_open_trips"`
	FinalFuseState     string  `json:"final_fuse_state"`
}

type ModeReport struct {
	Mode         string           `json:"mode"`
	Available    bool             `json:"available"`
	Note         string           `json:"note,omitempty"`
	TotalCases   int              `json:"total_cases"`
	Top1Hits     int              `json:"top1_hits"`
	Top3Hits     int              `json:"top3_hits"`
	Top1AccPct   float64          `json:"top1_acc_pct"`
	Top3AccPct   float64          `json:"top3_acc_pct"`
	Top1DeltaPct float64          `json:"top1_delta_pct"`
	Top3DeltaPct float64          `json:"top3_delta_pct"`
	Latency      LatencyStats     `json:"latency"`
	Degradation  DegradationStats `json:"degradation"`
	Misses       []string         `json:"misses,omitempty"`
}

type EvalReport struct {
	DatasetPath  string       `json:"dataset_path"`
	DictPath     string       `json:"dict_path,omitempty"`
	Scheme       string       `json:"scheme"`
	PoolOnly     bool         `json:"pool_only"`
	TimeoutMs    int          `json:"timeout_ms"`
	RerankWeight float64      `json:"rerank_weight"`
	Iters        int          `json:"iters"`
	InjectDelay  string       `json:"inject_delay"`
	CaseCount    int          `json:"case_count"`
	HasBaseline  bool         `json:"has_baseline"`
	Modes        []ModeReport `json:"modes"`
}

func loadDataset(path string) ([]DatasetCase, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read dataset %q: %w", path, err)
	}
	var cases []DatasetCase
	if err := json.Unmarshal(data, &cases); err != nil {
		return nil, fmt.Errorf("parse dataset %q: %w", path, err)
	}
	if len(cases) == 0 {
		return nil, fmt.Errorf("dataset %q contains 0 cases", path)
	}
	for i, tc := range cases {
		if tc.ID == "" {
			return nil, fmt.Errorf("dataset case[%d] missing id", i)
		}
		if tc.Expected == "" {
			return nil, fmt.Errorf("dataset case %q missing expected", tc.ID)
		}
		if tc.Keys == "" && len(tc.Candidates) == 0 {
			return nil, fmt.Errorf("dataset case %q must provide keys or candidates", tc.ID)
		}
	}
	return cases, nil
}

func percentile(sorted []float64, p float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	if p <= 0 {
		return sorted[0]
	}
	if p >= 100 {
		return sorted[len(sorted)-1]
	}
	idx := (p / 100.0) * float64(len(sorted)-1)
	lo := int(math.Floor(idx))
	hi := int(math.Ceil(idx))
	if lo == hi {
		return sorted[lo]
	}
	frac := idx - float64(lo)
	return sorted[lo]*(1-frac) + sorted[hi]*frac
}

func computeLatencyStats(samples []float64) LatencyStats {
	if len(samples) == 0 {
		return LatencyStats{}
	}
	sorted := make([]float64, len(samples))
	copy(sorted, samples)
	sort.Float64s(sorted)

	var sum float64
	for _, v := range sorted {
		sum += v
	}
	mean := sum / float64(len(sorted))
	p50 := percentile(sorted, 50)
	p95 := percentile(sorted, 95)
	p99 := percentile(sorted, 99)
	minV := sorted[0]
	maxV := sorted[len(sorted)-1]

	return LatencyStats{
		Samples: len(sorted),
		MinUs:   minV,
		MeanUs:  mean,
		P50Us:   p50,
		P95Us:   p95,
		P99Us:   p99,
		MaxUs:   maxV,
		MinMs:   minV / 1000.0,
		MeanMs:  mean / 1000.0,
		P50Ms:   p50 / 1000.0,
		P95Ms:   p95 / 1000.0,
		P99Ms:   p99 / 1000.0,
		MaxMs:   maxV / 1000.0,
	}
}

func matchesExpected(text string, tc DatasetCase) bool {
	if text == tc.Expected {
		return true
	}
	for _, alt := range tc.Acceptable {
		if text == alt {
			return true
		}
	}
	return false
}

func degradationFromFuseStats(st reranker.FuseStats) DegradationStats {
	var rate float64
	if st.TotalCalls > 0 {
		rate = (float64(st.FallbackCalls) / float64(st.TotalCalls)) * 100.0
	}
	return DegradationStats{
		TotalCalls:         st.TotalCalls,
		SuccessCalls:       st.SuccessCalls,
		TimeoutCalls:       st.TimeoutCalls,
		ErrorCalls:         st.ErrorCalls,
		FallbackCalls:      st.FallbackCalls,
		DegradationRatePct: rate,
		CircuitOpenTrips:   st.CircuitOpenTrips,
		FinalFuseState:     st.State.String(),
	}
}

// Local mock HTTP/UDS handler mirroring examples/mock_server/handler.go.
type mockServerOptions struct {
	Delay     time.Duration
	ModelName string
}

type mockWireCandidate struct {
	Index       int     `json:"index"`
	Text        string  `json:"text"`
	SyllableKey string  `json:"syllable_key"`
	BaseScore   float64 `json:"base_score"`
	LMScore     float64 `json:"lm_score"`
	UserScore   float64 `json:"user_score"`
}

type mockWireRequest struct {
	ContextPrefix string              `json:"context_prefix"`
	RawInput      string              `json:"raw_input"`
	SyllableKey   string              `json:"syllable_key"`
	TopK          int                 `json:"top_k"`
	Candidates    []mockWireCandidate `json:"candidates"`
}

type mockWireScore struct {
	Index      int     `json:"index"`
	Score      float64 `json:"score"`
	Confidence float64 `json:"confidence"`
}

type mockWireResponse struct {
	Scores    []mockWireScore `json:"scores"`
	Model     string          `json:"model"`
	LatencyUs float64         `json:"latency_us"`
}

type mockContextRule struct {
	cue   string
	cand  string
	delta float64
}

var mockContextRules = []mockContextRule{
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

func mockMatchCue(prefix, cue string) int {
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

func mockBoundaryRepeats(prefix, cand string) bool {
	if prefix == "" || cand == "" {
		return false
	}
	lastRune, _ := utf8.DecodeLastRuneInString(prefix)
	firstRune, _ := utf8.DecodeRuneInString(cand)
	return lastRune != utf8.RuneError && firstRune != utf8.RuneError && lastRune == firstRune
}

func mockScoreCandidate(prefix, cand string) (float64, float64) {
	cpLen := utf8.RuneCountInString(cand)
	score := 0.0
	confidence := 0.60

	if cpLen == 2 {
		score += 0.15
	} else if cpLen >= 3 && cpLen <= 4 {
		score += 0.25
	}

	if cpLen == 1 && mockBoundaryRepeats(prefix, cand) {
		score -= 0.10
	}

	if prefix != "" {
		matched := false
		for _, rule := range mockContextRules {
			if cand == rule.cand {
				switch mockMatchCue(prefix, rule.cue) {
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

func newLocalMockHandler(opts mockServerOptions) http.Handler {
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
		body, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
		if err != nil || len(body) == 0 {
			http.Error(w, "invalid request body", http.StatusBadRequest)
			return
		}
		var req mockWireRequest
		if err := json.Unmarshal(body, &req); err != nil {
			http.Error(w, "malformed json", http.StatusBadRequest)
			return
		}
		scores := make([]mockWireScore, len(req.Candidates))
		for i, c := range req.Candidates {
			sc, conf := mockScoreCandidate(req.ContextPrefix, c.Text)
			scores[i] = mockWireScore{
				Index:      c.Index,
				Score:      sc,
				Confidence: conf,
			}
		}
		resp := mockWireResponse{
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

type localUDSMockServer struct {
	sockPath string
	tmpDir   string
	ln       net.Listener
	srv      *http.Server
	wg       sync.WaitGroup
}

func startLocalUDSMockServer(delay time.Duration, modelName string) (*localUDSMockServer, error) {
	tmpDir, err := os.MkdirTemp("", "shuangpin-rerank-eval-uds-*")
	if err != nil {
		return nil, err
	}
	sockPath := filepath.Join(tmpDir, "rerank.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		_ = os.RemoveAll(tmpDir)
		return nil, err
	}
	srv := &http.Server{
		Handler: newLocalMockHandler(mockServerOptions{
			Delay:     delay,
			ModelName: modelName,
		}),
	}
	s := &localUDSMockServer{
		sockPath: sockPath,
		tmpDir:   tmpDir,
		ln:       ln,
		srv:      srv,
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		_ = srv.Serve(ln)
	}()
	return s, nil
}

func (s *localUDSMockServer) Close() {
	if s == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = s.srv.Shutdown(ctx)
	_ = s.ln.Close()
	s.wg.Wait()
	_ = os.RemoveAll(s.tmpDir)
}

func resolveBaseConfig(evalCfg EvalConfig) (config.Config, string, float64, error) {
	var cfg config.Config
	if evalCfg.ConfigPath != "" {
		loaded, err := config.LoadConfig(evalCfg.ConfigPath)
		if err != nil {
			return cfg, "", 0, fmt.Errorf("load config %q: %w", evalCfg.ConfigPath, err)
		}
		cfg = loaded
	} else {
		cfg = config.DefaultConfig()
	}

	schemeName := cfg.Scheme.Name
	if evalCfg.Scheme != "" {
		s, ok := config.GetScheme(evalCfg.Scheme)
		if !ok {
			return cfg, "", 0, fmt.Errorf("unknown scheme %q", evalCfg.Scheme)
		}
		cfg.Scheme = s
		schemeName = s.Name
	}
	if schemeName == "" {
		schemeName = "ziranma"
	}

	if evalCfg.TimeoutMs > 0 {
		cfg.Reranker.TimeoutMs = evalCfg.TimeoutMs
	} else if cfg.Reranker.TimeoutMs <= 0 {
		cfg.Reranker.TimeoutMs = 10
	}

	if evalCfg.ModelPath != "" {
		cfg.Reranker.ModelPath = evalCfg.ModelPath
	}
	if evalCfg.UDSSocket != "" {
		cfg.Reranker.UDSSocket = evalCfg.UDSSocket
	}
	if evalCfg.HTTPEndpoint != "" {
		cfg.Reranker.HTTPEndpoint = evalCfg.HTTPEndpoint
	}
	if cfg.Reranker.BaseWeight == 0 {
		cfg.Reranker.BaseWeight = 1.0
	}

	weight := 2.0
	if evalCfg.RerankWeight >= 0 {
		weight = evalCfg.RerankWeight
	} else if cfg.Reranker.RerankWeight > 0 {
		weight = cfg.Reranker.RerankWeight
	}
	cfg.Reranker.RerankWeight = weight

	return cfg, schemeName, weight, nil
}

func runEvaluation(evalCfg EvalConfig) (EvalReport, error) {
	if evalCfg.Iters <= 0 {
		evalCfg.Iters = 3
	}
	modeArg := strings.ToLower(strings.TrimSpace(evalCfg.Mode))
	if modeArg == "" {
		modeArg = "all"
	}

	var modesToRun []string
	switch modeArg {
	case "all":
		modesToRun = []string{"noop", "c_abi", "uds_http"}
	case "noop", "c_abi", "uds_http":
		modesToRun = []string{modeArg}
	default:
		return EvalReport{}, fmt.Errorf("invalid mode %q: must be all, noop, c_abi, or uds_http", evalCfg.Mode)
	}

	cases, err := loadDataset(evalCfg.DatasetPath)
	if err != nil {
		return EvalReport{}, err
	}

	cfg, schemeName, weight, err := resolveBaseConfig(evalCfg)
	if err != nil {
		return EvalReport{}, err
	}

	var d core.Dictionary
	if !evalCfg.PoolOnly {
		if evalCfg.DictPath == "" {
			return EvalReport{}, errors.New("dict path is required unless -pool-only is set")
		}
		d, err = dict.Open(evalCfg.DictPath)
		if err != nil {
			return EvalReport{}, fmt.Errorf("open dict %q: %w", evalCfg.DictPath, err)
		}
		defer d.Close()
	}

	report := EvalReport{
		DatasetPath:  evalCfg.DatasetPath,
		DictPath:     evalCfg.DictPath,
		Scheme:       schemeName,
		PoolOnly:     evalCfg.PoolOnly,
		TimeoutMs:    cfg.Reranker.TimeoutMs,
		RerankWeight: weight,
		Iters:        evalCfg.Iters,
		InjectDelay:  evalCfg.InjectDelay.String(),
		CaseCount:    len(cases),
		Modes:        make([]ModeReport, 0, len(modesToRun)),
	}

	for _, m := range modesToRun {
		mr, err := evalSingleMode(m, modeArg == "all", cfg, d, cases, evalCfg)
		if err != nil {
			return report, err
		}
		report.Modes = append(report.Modes, mr)
	}

	// Compute deltas relative to noop baseline if present.
	var hasNoop bool
	var baseTop1, baseTop3 float64
	for _, mr := range report.Modes {
		if mr.Mode == "noop" && mr.Available {
			hasNoop = true
			baseTop1 = mr.Top1AccPct
			baseTop3 = mr.Top3AccPct
			break
		}
	}
	if hasNoop {
		report.HasBaseline = true
		for i := range report.Modes {
			if report.Modes[i].Available && report.Modes[i].Mode != "noop" {
				report.Modes[i].Top1DeltaPct = report.Modes[i].Top1AccPct - baseTop1
				report.Modes[i].Top3DeltaPct = report.Modes[i].Top3AccPct - baseTop3
			}
		}
	}

	return report, nil
}

func evalSingleMode(
	mode string,
	allowUnavailable bool,
	baseCfg config.Config,
	d core.Dictionary,
	cases []DatasetCase,
	evalCfg EvalConfig,
) (ModeReport, error) {
	cfg := baseCfg
	cfg.Reranker.Mode = config.RerankerMode(mode)

	var (
		backend    reranker.Reranker
		fuse       *reranker.FuseReranker
		mockSrv    *localUDSMockServer
		cleanupFns []func()
	)
	defer func() {
		for i := len(cleanupFns) - 1; i >= 0; i-- {
			cleanupFns[i]()
		}
	}()

	switch mode {
	case "noop":
		cfg.Reranker.Enabled = false
		backend = reranker.NoopReranker{}

	case "c_abi":
		cfg.Reranker.Enabled = true
		cabiRR, err := cabi.New(cabi.Config{ModelPath: cfg.Reranker.ModelPath})
		if err != nil {
			if errors.Is(err, cabi.ErrUnavailable) && allowUnavailable {
				return ModeReport{
					Mode:       "c_abi",
					Available:  false,
					Note:       "built without -tags cabi (run with CGO_ENABLED=1 -tags cabi to evaluate c_abi)",
					TotalCases: len(cases),
				}, nil
			}
			return ModeReport{}, fmt.Errorf("init c_abi reranker: %w", err)
		}
		backend = cabiRR

	case "uds_http":
		cfg.Reranker.Enabled = true
		udsSocket := cfg.Reranker.UDSSocket
		httpEndpoint := cfg.Reranker.HTTPEndpoint
		if udsSocket == "" && httpEndpoint == "" {
			modelName := "mock-reranker"
			if evalCfg.ModelPath != "" {
				modelName = evalCfg.ModelPath
			}
			var err error
			mockSrv, err = startLocalUDSMockServer(evalCfg.InjectDelay, modelName)
			if err != nil {
				return ModeReport{}, fmt.Errorf("start local mock UDS server: %w", err)
			}
			cleanupFns = append(cleanupFns, mockSrv.Close)
			udsSocket = mockSrv.sockPath
		}
		udsClient, err := uds.New(uds.Config{
			UDSSocket:    udsSocket,
			HTTPEndpoint: httpEndpoint,
		})
		if err != nil {
			return ModeReport{}, fmt.Errorf("init uds_http client: %w", err)
		}
		backend = udsClient

	default:
		return ModeReport{}, fmt.Errorf("unknown mode %q", mode)
	}

	if mode != "noop" {
		// Warm up native/UDS connection cleanly before FuseReranker stats start,
		// unless delay fault injection is active.
		if evalCfg.InjectDelay == 0 {
			warmCtx, warmCancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
			_, _ = backend.Rerank(warmCtx, reranker.RerankRequest{
				ContextPrefix: "我想用",
				Candidates:    []reranker.RerankCandidate{{Index: 0, Text: "双拼"}},
				TopK:          1,
			}, nil)
			warmCancel()
		}

		maxFailures := cfg.Reranker.MaxFailures
		if maxFailures <= 0 {
			maxFailures = 3
		}
		cooldownMs := cfg.Reranker.CooldownMs
		if cooldownMs <= 0 {
			cooldownMs = 2000
		}
		fuse = reranker.NewFuseReranker(backend, reranker.FuseConfig{
			Timeout:     time.Duration(cfg.Reranker.TimeoutMs) * time.Millisecond,
			MaxFailures: maxFailures,
			Cooldown:    time.Duration(cooldownMs) * time.Millisecond,
			OwnsBackend: true,
		})
		cleanupFns = append(cleanupFns, func() { _ = fuse.Close() })
	} else {
		// Even if noop has no FuseReranker, no cleanup needed.
	}

	faultInjectionActive := evalCfg.InjectDelay > 0
	if evalCfg.PoolOnly {
		return evalPoolOnly(mode, cfg, backend, fuse, cases, evalCfg.Iters, faultInjectionActive)
	}
	return evalFullEngine(mode, cfg, d, fuse, cases, evalCfg.Iters, faultInjectionActive)
}

func evalPoolOnly(
	mode string,
	cfg config.Config,
	backend reranker.Reranker,
	fuse *reranker.FuseReranker,
	cases []DatasetCase,
	iters int,
	faultInjectionActive bool,
) (ModeReport, error) {
	mr := ModeReport{
		Mode:       mode,
		Available:  true,
		TotalCases: len(cases),
	}

	samples := make([]float64, 0, len(cases)*iters)
	weights := reranker.FusionWeights{
		BaseWeight:   cfg.Reranker.BaseWeight,
		RerankWeight: cfg.Reranker.RerankWeight,
	}
	timeout := time.Duration(cfg.Reranker.TimeoutMs) * time.Millisecond

	var activeRR reranker.Reranker = backend
	if fuse != nil {
		activeRR = fuse
	}

	scoresBuf := make([]reranker.RerankScore, 0, 32)
	fusedBuf := make([]reranker.RerankScore, 0, 32)
	order := make([]int, 0, 32)

	for it := 0; it < iters; it++ {
		for _, tc := range cases {
			if len(tc.Candidates) == 0 {
				return mr, fmt.Errorf("case %q has empty candidates pool in -pool-only mode", tc.ID)
			}
			reqCands := make([]reranker.RerankCandidate, len(tc.Candidates))
			for i, c := range tc.Candidates {
				reqCands[i] = reranker.RerankCandidate{
					Index:       i,
					Text:        c.Text,
					SyllableKey: c.SyllableKey,
					BaseScore:   c.BaseScore,
					LMScore:     c.LMScore,
					UserScore:   c.UserScore,
				}
			}
			topSyll := ""
			if len(reqCands) > 0 {
				topSyll = reqCands[0].SyllableKey
			}
			req := reranker.RerankRequest{
				ContextPrefix: tc.Context,
				RawInput:      tc.Keys,
				SyllableKey:   topSyll,
				Candidates:    reqCands,
				TopK:          len(reqCands),
			}

			t0 := time.Now()
			if mode != "noop" && activeRR != nil {
				ctx, cancel := context.WithTimeout(context.Background(), timeout)
				rScores, err := activeRR.Rerank(ctx, req, scoresBuf[:0])
				cancel()
				if err == nil {
					scoresBuf = rScores
					fusedBuf = reranker.FuseScores(reqCands, scoresBuf, weights, fusedBuf[:0])
				} else {
					fusedBuf = reranker.FuseScores(reqCands, nil, reranker.FusionWeights{BaseWeight: cfg.Reranker.BaseWeight, RerankWeight: 0}, fusedBuf[:0])
				}
			} else {
				fusedBuf = reranker.FuseScores(reqCands, nil, reranker.FusionWeights{BaseWeight: cfg.Reranker.BaseWeight, RerankWeight: 0}, fusedBuf[:0])
			}

			order = order[:0]
			for i := range reqCands {
				order = append(order, i)
			}
			slices.SortStableFunc(order, func(a, b int) int {
				if fusedBuf[a].Score > fusedBuf[b].Score {
					return -1
				}
				if fusedBuf[a].Score < fusedBuf[b].Score {
					return 1
				}
				return 0
			})
			elapsedUs := float64(time.Since(t0).Nanoseconds()) / 1000.0
			samples = append(samples, elapsedUs)

			if faultInjectionActive && fuse != nil && fuse.Stats().State != reranker.FuseOpen {
				// Pace inter-call dispatch outside latency timing so FuseReranker's workerLoop
				// finishes observing ctx.Done() and clears inFlight before the next probe.
				time.Sleep(2 * time.Millisecond)
			}

			if it == 0 {
				top1Hit, top3Hit := checkPoolHits(tc, order)
				if top1Hit {
					mr.Top1Hits++
				} else if !top3Hit {
					var top []string
					lim := len(order)
					if lim > 3 {
						lim = 3
					}
					for j := 0; j < lim; j++ {
						top = append(top, tc.Candidates[order[j]].Text)
					}
					mr.Misses = append(mr.Misses, fmt.Sprintf("%s: want=%s got=%s", tc.ID, tc.Expected, strings.Join(top, "/")))
				}
				if top3Hit {
					mr.Top3Hits++
				}
			}
		}
	}

	if mr.TotalCases > 0 {
		mr.Top1AccPct = float64(mr.Top1Hits) / float64(mr.TotalCases) * 100.0
		mr.Top3AccPct = float64(mr.Top3Hits) / float64(mr.TotalCases) * 100.0
	}
	mr.Latency = computeLatencyStats(samples)
	if fuse != nil {
		mr.Degradation = degradationFromFuseStats(fuse.Stats())
	} else {
		mr.Degradation = DegradationStats{FinalFuseState: "noop"}
	}
	return mr, nil
}

func checkPoolHits(tc DatasetCase, order []int) (bool, bool) {
	limit := len(order)
	if limit > 3 {
		limit = 3
	}
	var top1, top3 bool
	for i := 0; i < limit; i++ {
		if matchesExpected(tc.Candidates[order[i]].Text, tc) {
			if i == 0 {
				top1 = true
			}
			top3 = true
			break
		}
	}
	return top1, top3
}

func evalFullEngine(
	mode string,
	cfg config.Config,
	d core.Dictionary,
	fuse *reranker.FuseReranker,
	cases []DatasetCase,
	iters int,
	faultInjectionActive bool,
) (ModeReport, error) {
	mr := ModeReport{
		Mode:       mode,
		Available:  true,
		TotalCases: len(cases),
	}

	tmpUserDir, err := os.MkdirTemp("", "shuangpin-rerank-eval-userdb-*")
	if err != nil {
		return mr, err
	}
	defer os.RemoveAll(tmpUserDir)

	u, err := userdb.Open(tmpUserDir)
	if err != nil {
		return mr, fmt.Errorf("open temp userdb: %w", err)
	}
	defer u.Close()

	deps := core.EngineDeps{
		Dict: d,
		User: u,
	}
	if fuse != nil {
		deps.Reranker = fuse
	}
	eng, err := core.NewEngine(cfg, deps)
	if err != nil {
		return mr, fmt.Errorf("core.NewEngine(%s): %w", mode, err)
	}
	defer eng.Close()

	defaultScheme := cfg.Scheme.Name
	currentScheme := defaultScheme
	totalKeys := 0
	for _, tc := range cases {
		totalKeys += len(tc.Keys)
	}
	samples := make([]float64, 0, totalKeys*iters)

	for it := 0; it < iters; it++ {
		for _, tc := range cases {
			wantScheme := defaultScheme
			if tc.Scheme != "" {
				wantScheme = tc.Scheme
			}
			if wantScheme != "" && wantScheme != currentScheme {
				if err := eng.SetScheme(wantScheme); err != nil {
					return mr, fmt.Errorf("case %s SetScheme(%q): %w", tc.ID, wantScheme, err)
				}
				currentScheme = wantScheme
			}

			eng.Reset()
			if tc.Context != "" {
				n := len([]rune(tc.Context))
				eng.SetSurroundingText(tc.Context, n, n)
			}

			var last core.Action
			for i := 0; i < len(tc.Keys); i++ {
				b := tc.Keys[i]
				ev := core.KeyEvent{Keyval: uint32(b), Char: rune(b)}
				t0 := time.Now()
				last = eng.ProcessKey(ev)
				elapsedUs := float64(time.Since(t0).Nanoseconds()) / 1000.0
				samples = append(samples, elapsedUs)
				if faultInjectionActive && fuse != nil && fuse.Stats().State != reranker.FuseOpen {
					time.Sleep(2 * time.Millisecond)
				}
			}

			if it == 0 {
				limit := len(last.Candidates)
				if limit > 3 {
					limit = 3
				}
				top1, top3 := false, false
				for i := 0; i < limit; i++ {
					if matchesExpected(last.Candidates[i].Text, tc) {
						if i == 0 {
							top1 = true
						}
						top3 = true
						break
					}
				}
				if top1 {
					mr.Top1Hits++
				} else if !top3 {
					got := "(none)"
					if limit > 0 {
						var top []string
						for i := 0; i < limit; i++ {
							top = append(top, last.Candidates[i].Text)
						}
						got = strings.Join(top, "/")
					}
					mr.Misses = append(mr.Misses, fmt.Sprintf("%s(%s): want=%s got=%s", tc.ID, tc.Keys, tc.Expected, got))
				}
				if top3 {
					mr.Top3Hits++
				}
			}
		}
	}

	if mr.TotalCases > 0 {
		mr.Top1AccPct = float64(mr.Top1Hits) / float64(mr.TotalCases) * 100.0
		mr.Top3AccPct = float64(mr.Top3Hits) / float64(mr.TotalCases) * 100.0
	}
	mr.Latency = computeLatencyStats(samples)
	if fuse != nil {
		mr.Degradation = degradationFromFuseStats(fuse.Stats())
	} else {
		mr.Degradation = DegradationStats{FinalFuseState: "noop"}
	}
	return mr, nil
}

func formatEvalReport(r EvalReport) string {
	var b strings.Builder
	b.WriteString("=== Shuangpin Phase 2 AI Reranker Evaluation Report ===\n")
	evalType := "full-decoder"
	if r.PoolOnly {
		evalType = "pool-only"
	}
	fmt.Fprintf(&b, "Dataset: %s (%d cases) | EvalMode: %s | Scheme: %s\n",
		r.DatasetPath, r.CaseCount, evalType, r.Scheme)
	if r.DictPath != "" {
		fmt.Fprintf(&b, "Dict: %s\n", r.DictPath)
	}
	fmt.Fprintf(&b, "Timeout: %d ms | RerankWeight: %.2f | Iters: %d | InjectDelay: %s\n\n",
		r.TimeoutMs, r.RerankWeight, r.Iters, r.InjectDelay)

	b.WriteString("1. Accuracy Comparison (AI OFF vs AI ON):\n")
	fmt.Fprintf(&b, "   %-10s %-16s %-16s %-10s %-10s\n",
		"Mode", "Top-1", "Top-3", "Top-1 Δ", "Top-3 Δ")
	for _, m := range r.Modes {
		if !m.Available {
			fmt.Fprintf(&b, "   %-10s (unavailable: %s)\n", m.Mode, m.Note)
			continue
		}
		d1 := "-"
		d3 := "-"
		if r.HasBaseline && m.Mode != "noop" {
			d1 = fmt.Sprintf("%+.1f%%", m.Top1DeltaPct)
			d3 = fmt.Sprintf("%+.1f%%", m.Top3DeltaPct)
		}
		fmt.Fprintf(&b, "   %-10s %2d/%-2d (%5.1f%%)   %2d/%-2d (%5.1f%%)   %-10s %-10s\n",
			m.Mode,
			m.Top1Hits, m.TotalCases, m.Top1AccPct,
			m.Top3Hits, m.TotalCases, m.Top3AccPct,
			d1, d3)
	}
	b.WriteByte('\n')

	b.WriteString("2. End-to-End Latency:\n")
	fmt.Fprintf(&b, "   %-10s %-8s %-12s %-12s %-12s %-12s %-12s %-12s\n",
		"Mode", "Samples", "Min", "Mean", "P50", "P95", "P99", "Max")
	for _, m := range r.Modes {
		if !m.Available {
			continue
		}
		l := m.Latency
		fmt.Fprintf(&b, "   %-10s %-8d %-12s %-12s %-12s %-12s %-12s %-12s\n",
			m.Mode,
			l.Samples,
			formatLatency(l.MinUs),
			formatLatency(l.MeanUs),
			formatLatency(l.P50Us),
			formatLatency(l.P95Us),
			formatLatency(l.P99Us),
			formatLatency(l.MaxUs))
	}
	b.WriteByte('\n')

	b.WriteString("3. Timeout & Circuit Breaker Degradation:\n")
	fmt.Fprintf(&b, "   %-10s %-8s %-8s %-8s %-8s %-8s %-10s %-7s %-10s\n",
		"Mode", "Calls", "Success", "Timeout", "Error", "Fallback", "DegRate", "Trips", "FuseState")
	for _, m := range r.Modes {
		if !m.Available {
			continue
		}
		d := m.Degradation
		fmt.Fprintf(&b, "   %-10s %-8d %-8d %-8d %-8d %-8d %6.2f%%    %-7d %-10s\n",
			m.Mode,
			d.TotalCalls,
			d.SuccessCalls,
			d.TimeoutCalls,
			d.ErrorCalls,
			d.FallbackCalls,
			d.DegradationRatePct,
			d.CircuitOpenTrips,
			d.FinalFuseState)
	}

	for _, m := range r.Modes {
		if m.Available && len(m.Misses) > 0 {
			fmt.Fprintf(&b, "\n[%s] Top-3 misses (%d):\n", m.Mode, len(m.Misses))
			for _, miss := range m.Misses {
				fmt.Fprintf(&b, "  - %s\n", miss)
			}
		}
	}

	return b.String()
}

func formatLatency(us float64) string {
	if us >= 1000.0 {
		return fmt.Sprintf("%.3f ms", us/1000.0)
	}
	return fmt.Sprintf("%.1f µs", us)
}
