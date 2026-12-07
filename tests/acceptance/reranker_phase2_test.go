package acceptance_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"shuangpin/config"
	"shuangpin/core"
	"shuangpin/core/dict"
	"shuangpin/core/reranker"
	"shuangpin/core/reranker/cabi"
	"shuangpin/core/reranker/uds"
	"shuangpin/core/userdb"
)

func buildMockServerBinary(t *testing.T, root string) string {
	t.Helper()
	binPath := filepath.Join(t.TempDir(), "mock-server")
	cmd := exec.Command("go", "build", "-o", binPath, "./examples/mock_server")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GOPROXY=off", "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build examples/mock_server failed: %v\n%s", err, string(out))
	}
	return binPath
}

func startMockServerUDS(t *testing.T, binPath string, extraArgs ...string) string {
	t.Helper()
	sockPath := filepath.Join(t.TempDir(), "reranker.sock")
	args := append([]string{"-uds", sockPath}, extraArgs...)
	cmd := exec.Command(binPath, args...)
	var outBuf syncBuffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &outBuf
	if err := cmd.Start(); err != nil {
		t.Fatalf("start mock-server: %v", err)
	}

	t.Cleanup(func() {
		if cmd.Process != nil {
			_ = cmd.Process.Signal(os.Interrupt)
		}
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
			<-done
		}
	})

	waitForUDSHealthz(t, sockPath, &outBuf)
	return sockPath
}

type syncBuffer struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func newUDSHTTPClient(sockPath string) *http.Client {
	dialer := &net.Dialer{Timeout: 500 * time.Millisecond}
	return &http.Client{
		Timeout: 1 * time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return dialer.DialContext(ctx, "unix", sockPath)
			},
		},
	}
}

func waitForUDSHealthz(t *testing.T, sockPath string, logs *syncBuffer) {
	t.Helper()
	client := newUDSHTTPClient(sockPath)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := client.Get("http://localhost/healthz")
		if err == nil {
			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK && strings.Contains(string(body), `"ok"`) {
				return
			}
		}
		time.Sleep(15 * time.Millisecond)
	}
	logOut := ""
	if logs != nil {
		logOut = logs.String()
	}
	t.Fatalf("mock-server UDS /healthz did not become ready at %s; logs:\n%s", sockPath, logOut)
}

func writePhase2ConfigFile(t *testing.T, dir, name, dictPath, userDir string, rerankCfg config.RerankerConfig) string {
	t.Helper()
	cfg := config.DefaultConfig()
	cfg.Paths.DictPath = dictPath
	cfg.Paths.UserDBPath = userDir
	cfg.Paths.ConfigPath = filepath.Join(dir, name+".json")
	cfg.Paths.LogPath = filepath.Join(dir, name+".log")
	cfg.Reranker = rerankCfg

	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		t.Fatalf("marshal config %s: %v", name, err)
	}
	cfgPath := filepath.Join(dir, name+".json")
	if err := os.WriteFile(cfgPath, raw, 0o600); err != nil {
		t.Fatalf("write config %s: %v", cfgPath, err)
	}
	return cfgPath
}

func openEngineFromConfig(t *testing.T, cfg config.Config, depsOverride *core.EngineDeps) (core.Engine, *dict.MmapDict, *userdb.Store) {
	t.Helper()
	d, err := dict.Open(cfg.Paths.DictPath)
	if err != nil {
		t.Fatalf("dict.Open(%s): %v", cfg.Paths.DictPath, err)
	}
	u, err := userdb.Open(cfg.Paths.UserDBPath)
	if err != nil {
		_ = d.Close()
		t.Fatalf("userdb.Open(%s): %v", cfg.Paths.UserDBPath, err)
	}
	deps := core.EngineDeps{
		Dict: d,
		User: u,
	}
	if depsOverride != nil {
		deps.Reranker = depsOverride.Reranker
		deps.OnAsyncUpdate = depsOverride.OnAsyncUpdate
	}
	eng, err := core.NewEngine(cfg, deps)
	if err != nil {
		_ = u.Close()
		_ = d.Close()
		t.Fatalf("core.NewEngine(mode=%q): %v", cfg.Reranker.Mode, err)
	}
	t.Cleanup(func() {
		_ = eng.Close()
		_ = u.Close()
		_ = d.Close()
	})
	return eng, d, u
}

func topTexts(cands []core.Candidate, n int) []string {
	if n > len(cands) {
		n = len(cands)
	}
	out := make([]string, n)
	for i := 0; i < n; i++ {
		out[i] = cands[i].Text
	}
	return out
}

func TestPhase2ModeSwitchingAndUDSMockIntegration(t *testing.T) {
	root := repoRoot(t)
	dictPath := ensureDictPath(t)
	cfgDir := t.TempDir()

	mockBin := buildMockServerBinary(t, root)
	sockPath := startMockServerUDS(t, mockBin)

	// Verify GET /healthz returns 200 OK over UDS.
	httpClient := newUDSHTTPClient(sockPath)
	resp, err := httpClient.Get("http://localhost/healthz")
	if err != nil {
		t.Fatalf("GET /healthz over UDS: %v", err)
	}
	healthBody, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(healthBody), `"ok"`) {
		t.Fatalf("unexpected /healthz response: status=%d body=%s", resp.StatusCode, string(healthBody))
	}

	// 1. Mode "noop": loads cleanly, keeps baseline ranking ("变成" top-1 for "学习"+"bmig", zero rerank score).
	noopCfgPath := writePhase2ConfigFile(t, cfgDir, "noop", dictPath, t.TempDir(), config.RerankerConfig{
		Enabled:      false,
		Mode:         config.RerankerModeNoop,
		TriggerMode:  config.TriggerPerKey,
		TimeoutMs:    10,
		TopK:         16,
		BaseWeight:   1.0,
		RerankWeight: 0.0,
	})
	noopCfg, err := config.LoadConfig(noopCfgPath)
	if err != nil {
		t.Fatalf("LoadConfig(noop): %v", err)
	}
	noopEng, _, _ := openEngineFromConfig(t, noopCfg, nil)
	noopEng.SetSurroundingText("学习", 2, 2)
	noopAct := typeASCII(noopEng, "bmig")
	if len(noopAct.Candidates) == 0 {
		t.Fatalf("noop mode returned no candidates for bmig")
	}
	if noopAct.Candidates[0].Text != "变成" {
		t.Fatalf("expected baseline noop top-1 for 学习+bmig to be 变成, got %q (top=%v)",
			noopAct.Candidates[0].Text, topTexts(noopAct.Candidates, 5))
	}
	if noopAct.Candidates[0].Breakdown.RerankScore != 0 {
		t.Errorf("noop mode expected RerankScore == 0, got %v", noopAct.Candidates[0].Breakdown.RerankScore)
	}

	// 2. Mode "uds_http": loads config, connects to mock_server UDS, and flips context ranking.
	udsCfgPath := writePhase2ConfigFile(t, cfgDir, "uds_http", dictPath, t.TempDir(), config.RerankerConfig{
		Enabled:      true,
		Mode:         config.RerankerModeUDSHTTP,
		TriggerMode:  config.TriggerPerKey,
		TimeoutMs:    25,
		TopK:         16,
		BaseWeight:   1.0,
		RerankWeight: 2.0,
		UDSSocket:    sockPath,
		MaxFailures:  3,
		CooldownMs:   500,
	})
	udsCfg, err := config.LoadConfig(udsCfgPath)
	if err != nil {
		t.Fatalf("LoadConfig(uds_http): %v", err)
	}
	udsEng, _, _ := openEngineFromConfig(t, udsCfg, nil)

	// Verify "我想用" + "udpn" -> "双拼" top-1 with positive rerank boost.
	udsEng.SetSurroundingText("我想用", 3, 3)
	udpnAct := typeASCII(udsEng, "udpn")
	if len(udpnAct.Candidates) == 0 || udpnAct.Candidates[0].Text != "双拼" {
		t.Fatalf("uds_http mode expected 双拼 top-1 for 我想用+udpn, got %v", topTexts(udpnAct.Candidates, 5))
	}
	if udpnAct.Candidates[0].Breakdown.RerankScore <= 0 {
		t.Errorf("uds_http mode expected positive RerankScore for 双拼, got %v", udpnAct.Candidates[0].Breakdown.RerankScore)
	}

	// Verify "学习" + "bmig" flips from baseline "变成" to context-appropriate "编程".
	udsEng.Reset()
	udsEng.SetSurroundingText("学习", 2, 2)
	bmigAct := typeASCII(udsEng, "bmig")
	if len(bmigAct.Candidates) == 0 || bmigAct.Candidates[0].Text != "编程" {
		t.Fatalf("uds_http mode expected 编程 top-1 for 学习+bmig, got %v", topTexts(bmigAct.Candidates, 5))
	}
	if bmigAct.Candidates[0].Breakdown.RerankScore <= 0 {
		t.Errorf("uds_http mode expected positive RerankScore for 编程, got %v", bmigAct.Candidates[0].Breakdown.RerankScore)
	}

	// Verify dynamic ReloadConfig switching between noop and uds_http on a live engine.
	if err := udsEng.ReloadConfig(noopCfg); err != nil {
		t.Fatalf("ReloadConfig(noop): %v", err)
	}
	udsEng.Reset()
	udsEng.SetSurroundingText("学习", 2, 2)
	reloadedNoopAct := typeASCII(udsEng, "bmig")
	if len(reloadedNoopAct.Candidates) == 0 || reloadedNoopAct.Candidates[0].Text != "变成" {
		t.Fatalf("ReloadConfig(noop) expected 变成 top-1, got %v", topTexts(reloadedNoopAct.Candidates, 5))
	}
	if err := udsEng.ReloadConfig(udsCfg); err != nil {
		t.Fatalf("ReloadConfig(uds_http): %v", err)
	}
	udsEng.Reset()
	udsEng.SetSurroundingText("学习", 2, 2)
	reloadedUdsAct := typeASCII(udsEng, "bmig")
	if len(reloadedUdsAct.Candidates) == 0 || reloadedUdsAct.Candidates[0].Text != "编程" {
		t.Fatalf("ReloadConfig(uds_http) expected 编程 top-1, got %v", topTexts(reloadedUdsAct.Candidates, 5))
	}

	// Verify cmd/ime-cli black-box execution with uds_http config JSON.
	cliCmd := exec.Command("go", "run", "./cmd/ime-cli",
		"-config", udsCfgPath,
		"-dict", dictPath,
		"-userdb", t.TempDir(),
		"-context", "学习",
		"-keys", "bmig",
		"-json",
	)
	cliCmd.Dir = root
	cliCmd.Env = append(os.Environ(), "GOPROXY=off")
	cliOut, err := cliCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("ime-cli with uds_http config failed: %v\n%s", err, string(cliOut))
	}
	var cliRes struct {
		Candidates []struct {
			Rank int    `json:"rank"`
			Text string `json:"text"`
		} `json:"candidates"`
	}
	if err := json.Unmarshal(cliOut, &cliRes); err != nil {
		t.Fatalf("parse ime-cli json output failed: %v\n%s", err, string(cliOut))
	}
	if len(cliRes.Candidates) == 0 || cliRes.Candidates[0].Text != "编程" {
		t.Fatalf("ime-cli uds_http expected 编程 at rank 1, got %+v", cliRes.Candidates)
	}

	// 3. Mode "c_abi": verify !cabi returns cabi.ErrUnavailable, and -tags cabi reranks end-to-end.
	cabiCfgPath := writePhase2ConfigFile(t, cfgDir, "c_abi", dictPath, t.TempDir(), config.RerankerConfig{
		Enabled:      true,
		Mode:         config.RerankerModeCABI,
		TriggerMode:  config.TriggerPerKey,
		TimeoutMs:    10,
		TopK:         16,
		BaseWeight:   1.0,
		RerankWeight: 2.0,
	})
	cabiCfg, err := config.LoadConfig(cabiCfgPath)
	if err != nil {
		t.Fatalf("LoadConfig(c_abi): %v", err)
	}

	probe, probeErr := cabi.New(cabi.Config{})
	if probeErr != nil {
		if !errors.Is(probeErr, cabi.ErrUnavailable) {
			t.Fatalf("unexpected cabi.New probe error: %v", probeErr)
		}
		d, err := dict.Open(cabiCfg.Paths.DictPath)
		if err != nil {
			t.Fatalf("dict.Open: %v", err)
		}
		defer d.Close()
		u, err := userdb.Open(cabiCfg.Paths.UserDBPath)
		if err != nil {
			t.Fatalf("userdb.Open: %v", err)
		}
		defer u.Close()

		_, engErr := core.NewEngine(cabiCfg, core.EngineDeps{Dict: d, User: u})
		if !errors.Is(engErr, cabi.ErrUnavailable) {
			t.Fatalf("core.NewEngine(c_abi) in !cabi build: got err=%v, want errors.Is(_, cabi.ErrUnavailable)", engErr)
		}
		t.Logf("c_abi unavailable in !cabi build as expected (%v)", engErr)
		return
	}
	_ = probe.Close()

	// -tags cabi build active: verify full c_abi engine reranking + ime-cli -tags cabi.
	cabiEng, _, _ := openEngineFromConfig(t, cabiCfg, nil)
	cabiEng.SetSurroundingText("我想用", 3, 3)
	cabiUdpn := typeASCII(cabiEng, "udpn")
	if len(cabiUdpn.Candidates) == 0 || cabiUdpn.Candidates[0].Text != "双拼" {
		t.Fatalf("c_abi mode expected 双拼 top-1 for 我想用+udpn, got %v", topTexts(cabiUdpn.Candidates, 5))
	}
	cabiEng.Reset()
	cabiEng.SetSurroundingText("学习", 2, 2)
	cabiBmig := typeASCII(cabiEng, "bmig")
	if len(cabiBmig.Candidates) == 0 || cabiBmig.Candidates[0].Text != "编程" {
		t.Fatalf("c_abi mode expected 编程 top-1 for 学习+bmig, got %v", topTexts(cabiBmig.Candidates, 5))
	}
	if cabiBmig.Candidates[0].Breakdown.RerankScore <= 0 {
		t.Errorf("c_abi mode expected positive RerankScore for 编程, got %v", cabiBmig.Candidates[0].Breakdown.RerankScore)
	}

	cliCabiCmd := exec.Command("go", "run", "-tags", "cabi", "./cmd/ime-cli",
		"-config", cabiCfgPath,
		"-dict", dictPath,
		"-userdb", t.TempDir(),
		"-context", "学习",
		"-keys", "bmig",
		"-json",
	)
	cliCabiCmd.Dir = root
	cliCabiCmd.Env = append(os.Environ(), "GOPROXY=off", "CGO_ENABLED=1")
	cliCabiOut, err := cliCabiCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("ime-cli -tags cabi failed: %v\n%s", err, string(cliCabiOut))
	}
	var cliCabiRes struct {
		Candidates []struct {
			Rank int    `json:"rank"`
			Text string `json:"text"`
		} `json:"candidates"`
	}
	if err := json.Unmarshal(cliCabiOut, &cliCabiRes); err != nil {
		t.Fatalf("parse ime-cli cabi json failed: %v\n%s", err, string(cliCabiOut))
	}
	if len(cliCabiRes.Candidates) == 0 || cliCabiRes.Candidates[0].Text != "编程" {
		t.Fatalf("ime-cli c_abi expected 编程 at rank 1, got %+v", cliCabiRes.Candidates)
	}
}

func TestPhase2DummyC99ZeroHeapAllocation(t *testing.T) {
	root := repoRoot(t)
	cmd := exec.Command("make", "-C", filepath.Join(root, "examples", "dummy_c99"), "test")
	cmd.Dir = root
	outBytes, err := cmd.CombinedOutput()
	out := string(outBytes)
	if err != nil {
		t.Fatalf("make -C examples/dummy_c99 test failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "alloc_calls=0") || !strings.Contains(out, "free_calls=0") {
		t.Fatalf("expected alloc_calls=0 and free_calls=0 in dummy_c99 output, got:\n%s", out)
	}
	if !strings.Contains(out, "latency_us:") {
		t.Fatalf("expected latency_us stats in dummy_c99 output, got:\n%s", out)
	}
}

func TestPhase2FaultInjection50msAndCircuitBreaker(t *testing.T) {
	root := repoRoot(t)
	dictPath := ensureDictPath(t)
	mockBin := buildMockServerBinary(t, root)
	slowSock := startMockServerUDS(t, mockBin, "-delay", "50ms")

	// 1. Engine-level 50ms fault injection with TimeoutMs=10, per_key, MaxFailures=3.
	cfg := config.DefaultConfig()
	cfg.Paths.DictPath = dictPath
	cfg.Paths.UserDBPath = t.TempDir()
	cfg.Reranker = config.RerankerConfig{
		Enabled:      true,
		Mode:         config.RerankerModeUDSHTTP,
		TriggerMode:  config.TriggerPerKey,
		TimeoutMs:    10,
		TopK:         16,
		BaseWeight:   1.0,
		RerankWeight: 2.0,
		UDSSocket:    slowSock,
		MaxFailures:  3,
		CooldownMs:   200,
	}

	eng, _, _ := openEngineFromConfig(t, cfg, nil)
	eng.SetSurroundingText("我想用", 3, 3)

	keys := "udpn"
	maxLatency := time.Duration(0)
	for i := 0; i < len(keys); i++ {
		ch := rune(keys[i])
		start := time.Now()
		act := eng.ProcessKey(core.KeyEvent{Keyval: uint32(ch), Char: ch})
		elapsed := time.Since(start)
		if elapsed > maxLatency {
			maxLatency = elapsed
		}

		if elapsed > 25*time.Millisecond {
			t.Errorf("key %q ProcessKey took %v (> 25ms budget under 50ms fault injection)", string(ch), elapsed)
		}
		if !act.Handled || act.Type != core.ActionUpdate {
			t.Errorf("key %q returned unexpected action: handled=%v type=%v", string(ch), act.Handled, act.Type)
		}
		if len(act.Candidates) == 0 {
			t.Fatalf("key %q returned empty candidates on timeout fallback", string(ch))
		}
		if i == len(keys)-1 {
			if candidateIndex(act.Candidates, "双拼") < 0 || candidateIndex(act.Candidates, "双频") < 0 {
				t.Errorf("final base candidates missing expected words on fallback: %v", topTexts(act.Candidates, 5))
			}
			if act.Candidates[0].Breakdown.RerankScore != 0 {
				t.Errorf("expected RerankScore == 0 on fallback, got %v", act.Candidates[0].Breakdown.RerankScore)
			}
		}
		// Give the single worker goroutine a tiny moment to observe context cancellation between probes.
		time.Sleep(2 * time.Millisecond)
	}
	t.Logf("max ProcessKey latency under 50ms UDS fault injection: %v", maxLatency)

	// 2. Direct FuseReranker + UDS client verification of MaxFailures -> FuseOpen (<200µs) -> CooldownMs recovery.
	toggleSock := filepath.Join(t.TempDir(), "toggle.sock")
	var injectDelay atomic.Bool
	injectDelay.Store(true)

	ln, err := net.Listen("unix", toggleSock)
	if err != nil {
		t.Fatalf("listen unix %s: %v", toggleSock, err)
	}
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			if injectDelay.Load() {
				timer := time.NewTimer(50 * time.Millisecond)
				select {
				case <-timer.C:
				case <-r.Context().Done():
					timer.Stop()
					return
				}
			}
			var req struct {
				Candidates []struct {
					Index int    `json:"index"`
					Text  string `json:"text"`
				} `json:"candidates"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, "bad json", http.StatusBadRequest)
				return
			}
			type score struct {
				Index      int     `json:"index"`
				Score      float64 `json:"score"`
				Confidence float64 `json:"confidence"`
			}
			resp := struct {
				Scores []score `json:"scores"`
			}{
				Scores: make([]score, len(req.Candidates)),
			}
			for i, c := range req.Candidates {
				sc := 0.1
				if c.Text == "双拼" {
					sc = 4.5
				}
				resp.Scores[i] = score{Index: c.Index, Score: sc, Confidence: 0.95}
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(resp)
		}),
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	})

	udsClient, err := uds.New(uds.Config{UDSSocket: toggleSock})
	if err != nil {
		t.Fatalf("uds.New: %v", err)
	}
	fuse := reranker.NewFuseReranker(udsClient, reranker.FuseConfig{
		Timeout:     10 * time.Millisecond,
		MaxFailures: 3,
		Cooldown:    80 * time.Millisecond,
		OwnsBackend: true,
	})
	defer fuse.Close()

	req := reranker.RerankRequest{
		ContextPrefix: "我想用",
		RawInput:      "udpn",
		SyllableKey:   "shuang pin",
		TopK:          2,
		Candidates: []reranker.RerankCandidate{
			{Index: 0, Text: "双频", BaseScore: -22.0},
			{Index: 1, Text: "双拼", BaseScore: -22.5},
		},
	}

	// 3 consecutive timeouts trip circuit breaker.
	for i := 0; i < 3; i++ {
		start := time.Now()
		_, err := fuse.Rerank(context.Background(), req, nil)
		dt := time.Since(start)
		if !errors.Is(err, reranker.ErrTimeout) {
			t.Fatalf("probe %d: expected ErrTimeout, got %v", i, err)
		}
		if dt > 25*time.Millisecond {
			t.Errorf("probe %d: timeout took %v (> 25ms)", i, dt)
		}
		time.Sleep(3 * time.Millisecond)
	}

	st := fuse.Stats()
	if st.State != reranker.FuseOpen || st.CircuitOpenTrips != 1 || st.TimeoutCalls != 3 {
		t.Fatalf("unexpected stats after 3 timeouts: %+v", st)
	}

	// Subsequent calls while FuseOpen MUST fast-fail in < 200µs.
	for i := 0; i < 5; i++ {
		start := time.Now()
		_, err := fuse.Rerank(context.Background(), req, nil)
		dt := time.Since(start)
		if !errors.Is(err, reranker.ErrCircuitOpen) {
			t.Fatalf("open call %d: expected ErrCircuitOpen, got %v", i, err)
		}
		if dt >= 200*time.Microsecond {
			t.Errorf("open call %d took %v (>= 200µs)", i, dt)
		}
	}

	// Recover backend (disable 50ms fault), wait past CooldownMs, verify HalfOpen probe closes circuit.
	injectDelay.Store(false)
	time.Sleep(95 * time.Millisecond)

	scores, err := fuse.Rerank(context.Background(), req, nil)
	if err != nil {
		t.Fatalf("recovery probe after cooldown failed: %v", err)
	}
	if len(scores) != 2 || scores[1].Score <= scores[0].Score {
		t.Fatalf("unexpected recovery scores: %+v", scores)
	}
	if gotState := fuse.Stats().State; gotState != reranker.FuseClosed {
		t.Fatalf("expected circuit state FuseClosed after recovery, got %v", gotState)
	}
}

func TestPhase2PauseTriggerModeDebounceAndReset(t *testing.T) {
	root := repoRoot(t)
	dictPath := ensureDictPath(t)
	mockBin := buildMockServerBinary(t, root)
	fastSock := startMockServerUDS(t, mockBin)
	slowSock := startMockServerUDS(t, mockBin, "-delay", "50ms")

	// 1. Pause mode with fast server: immediate base return (<5ms) + async rerank after PauseDelayMs.
	asyncCh := make(chan core.Action, 16)
	cfg := config.DefaultConfig()
	cfg.Paths.DictPath = dictPath
	cfg.Paths.UserDBPath = t.TempDir()
	cfg.Reranker = config.RerankerConfig{
		Enabled:      true,
		Mode:         config.RerankerModeUDSHTTP,
		TriggerMode:  config.TriggerPause,
		PauseDelayMs: 60,
		TimeoutMs:    25,
		TopK:         16,
		BaseWeight:   1.0,
		RerankWeight: 2.0,
		UDSSocket:    fastSock,
		MaxFailures:  3,
		CooldownMs:   500,
	}

	eng, _, _ := openEngineFromConfig(t, cfg, &core.EngineDeps{
		OnAsyncUpdate: func(act core.Action) {
			asyncCh <- act
		},
	})
	genProvider, ok := eng.(core.ComposeGenProvider)
	if !ok {
		t.Fatalf("engine does not implement core.ComposeGenProvider")
	}

	eng.SetSurroundingText("学习", 2, 2)
	keys := "bmig"
	var lastSyncAct core.Action
	for i := 0; i < len(keys); i++ {
		ch := rune(keys[i])
		start := time.Now()
		lastSyncAct = eng.ProcessKey(core.KeyEvent{Keyval: uint32(ch), Char: ch})
		elapsed := time.Since(start)
		if elapsed > 15*time.Millisecond {
			t.Errorf("pause mode key %q took %v (> 15ms)", string(ch), elapsed)
		}
		time.Sleep(5 * time.Millisecond) // rapid typing well below PauseDelayMs=60ms
	}

	if len(lastSyncAct.Candidates) == 0 || lastSyncAct.Candidates[0].Text != "变成" {
		t.Fatalf("pause mode immediate ProcessKey expected baseline 变成 top-1, got %v", topTexts(lastSyncAct.Candidates, 5))
	}
	if lastSyncAct.Candidates[0].Breakdown.RerankScore != 0 {
		t.Errorf("pause mode immediate ProcessKey expected RerankScore == 0, got %v", lastSyncAct.Candidates[0].Breakdown.RerankScore)
	}

	// Wait for debounced OnAsyncUpdate: only the final preedit ("bmig") should fire, with "编程" top-1.
	var asyncAct core.Action
	select {
	case asyncAct = <-asyncCh:
	case <-time.After(500 * time.Millisecond):
		t.Fatalf("timed out waiting for pause-mode OnAsyncUpdate")
	}
	if asyncAct.Preedit.RawASCII != "bmig" {
		t.Fatalf("expected OnAsyncUpdate for final preedit \"bmig\", got %q (stale intermediate timer was not cancelled)", asyncAct.Preedit.RawASCII)
	}
	if asyncAct.ComposeGen != genProvider.ComposeGen() {
		t.Errorf("async ComposeGen mismatch: got %d, want %d", asyncAct.ComposeGen, genProvider.ComposeGen())
	}
	if len(asyncAct.Candidates) == 0 || asyncAct.Candidates[0].Text != "编程" {
		t.Fatalf("pause mode async update expected 编程 top-1, got %v", topTexts(asyncAct.Candidates, 5))
	}
	if asyncAct.Candidates[0].Breakdown.RerankScore <= 0 {
		t.Errorf("pause mode async update expected positive RerankScore, got %v", asyncAct.Candidates[0].Breakdown.RerankScore)
	}

	// Ensure no extra stale updates arrive.
	select {
	case extra := <-asyncCh:
		t.Fatalf("unexpected extra async update after pause settled: preedit=%q", extra.Preedit.RawASCII)
	case <-time.After(90 * time.Millisecond):
	}

	// 2. Reset() before PauseDelayMs expires cancels timer cleanly.
	eng.Reset()
	eng.SetSurroundingText("学习", 2, 2)
	_ = typeASCII(eng, "bmig")
	eng.Reset()
	select {
	case stale := <-asyncCh:
		t.Fatalf("expected Reset() to cancel pending pause update, but got preedit=%q", stale.Preedit.RawASCII)
	case <-time.After(100 * time.Millisecond):
	}

	// 3. Reset() while an async pause rerank is already in-flight against a 50ms server discards stale result.
	slowAsyncCh := make(chan core.Action, 8)
	slowCfg := config.DefaultConfig()
	slowCfg.Paths.DictPath = dictPath
	slowCfg.Paths.UserDBPath = t.TempDir()
	slowCfg.Reranker = config.RerankerConfig{
		Enabled:      true,
		Mode:         config.RerankerModeUDSHTTP,
		TriggerMode:  config.TriggerPause,
		PauseDelayMs: 20,
		TimeoutMs:    120,
		TopK:         16,
		BaseWeight:   1.0,
		RerankWeight: 2.0,
		UDSSocket:    slowSock,
		MaxFailures:  3,
		CooldownMs:   500,
	}
	slowEng, _, _ := openEngineFromConfig(t, slowCfg, &core.EngineDeps{
		OnAsyncUpdate: func(act core.Action) {
			slowAsyncCh <- act
		},
	})
	slowEng.SetSurroundingText("学习", 2, 2)
	for _, ch := range "bmig" {
		start := time.Now()
		_ = slowEng.ProcessKey(core.KeyEvent{Keyval: uint32(ch), Char: ch})
		if dt := time.Since(start); dt > 15*time.Millisecond {
			t.Errorf("pause mode ProcessKey blocked (%v > 15ms) despite 50ms slow server", dt)
		}
	}
	// Wait until pause timer has fired and in-flight 50ms request is underway, then Reset() before 50ms completes.
	time.Sleep(35 * time.Millisecond)
	slowEng.Reset()

	select {
	case stale := <-slowAsyncCh:
		t.Fatalf("expected Reset() during in-flight pause rerank to discard stale update, got preedit=%q", stale.Preedit.RawASCII)
	case <-time.After(110 * time.Millisecond):
	}
}

func TestPhase2HostIsolationReadOnly(t *testing.T) {
	home, _ := os.UserHomeDir()
	candidates := []string{
		"/usr/share/fcitx/pinyin/sp.dat",
		"/usr/share/pyzy/db/android.db",
		"/usr/share/ibus/component/pinyin.xml",
	}
	if home != "" {
		candidates = append(candidates,
			filepath.Join(home, ".xinputrc"),
			filepath.Join(home, ".config", "ibus"),
			filepath.Join(home, ".config", "fcitx"),
			filepath.Join(home, ".config", "shuangpin"),
			filepath.Join(home, ".local", "share", "ibus"),
			filepath.Join(home, ".local", "share", "shuangpin"),
		)
	}

	type pathSnap struct {
		path    string
		existed bool
		isDir   bool
		fp      fileFingerprint
		modTime time.Time
		entries int
	}

	snapshot := func(p string) pathSnap {
		info, err := os.Stat(p)
		if err != nil {
			return pathSnap{path: p, existed: false}
		}
		if info.IsDir() {
			ents, _ := os.ReadDir(p)
			return pathSnap{
				path:    p,
				existed: true,
				isDir:   true,
				modTime: info.ModTime(),
				entries: len(ents),
			}
		}
		return pathSnap{
			path:    p,
			existed: true,
			isDir:   false,
			fp:      fingerprintFile(t, p),
		}
	}

	before := make([]pathSnap, 0, len(candidates))
	for _, p := range candidates {
		before = append(before, snapshot(p))
	}

	// Run a representative Phase 2 config + engine + mock_server cycle strictly inside t.TempDir().
	root := repoRoot(t)
	dictPath := ensureDictPath(t)
	mockBin := buildMockServerBinary(t, root)
	sockPath := startMockServerUDS(t, mockBin)

	cfgDir := t.TempDir()
	cfgPath := writePhase2ConfigFile(t, cfgDir, "isolation", dictPath, t.TempDir(), config.RerankerConfig{
		Enabled:      true,
		Mode:         config.RerankerModeUDSHTTP,
		TriggerMode:  config.TriggerPerKey,
		TimeoutMs:    15,
		TopK:         16,
		BaseWeight:   1.0,
		RerankWeight: 2.0,
		UDSSocket:    sockPath,
	})
	cfg, err := config.LoadConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	eng, _, _ := openEngineFromConfig(t, cfg, nil)
	eng.SetSurroundingText("我想用", 3, 3)
	_ = typeASCII(eng, "udpn")
	_ = eng.SelectCandidate(0)

	for _, b := range before {
		after := snapshot(b.path)
		if b.existed != after.existed {
			t.Fatalf("host path existence changed for %s: before=%v after=%v", b.path, b.existed, after.existed)
		}
		if !b.existed {
			continue
		}
		if b.isDir {
			if !b.modTime.Equal(after.modTime) || b.entries != after.entries {
				t.Fatalf("host directory %s was modified: before=(mod=%v entries=%d) after=(mod=%v entries=%d)",
					b.path, b.modTime, b.entries, after.modTime, after.entries)
			}
		} else {
			if b.fp.sha256 != after.fp.sha256 || b.fp.size != after.fp.size || !b.fp.modTime.Equal(after.fp.modTime) {
				t.Fatalf("host file %s was modified: before=%+v after=%+v", b.path, b.fp, after.fp)
			}
		}
	}
}
