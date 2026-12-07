package acceptance_test

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"

	"shuangpin/config"
	"shuangpin/core/reranker"
	"shuangpin/core/reranker/cabi"
	"shuangpin/core/reranker/uds"
	"shuangpin/frontend/ibus"
)

type challengerStallBackend struct {
	delay     time.Duration
	inFlight  atomic.Int32
	closeRace atomic.Bool
	fn        func(ctx context.Context, req reranker.RerankRequest, dst []reranker.RerankScore) ([]reranker.RerankScore, error)
}

func (b *challengerStallBackend) Name() string { return "challenger-stall" }

func (b *challengerStallBackend) Rerank(ctx context.Context, req reranker.RerankRequest, dst []reranker.RerankScore) ([]reranker.RerankScore, error) {
	b.inFlight.Add(1)
	defer b.inFlight.Add(-1)
	if b.fn != nil {
		return b.fn(ctx, req, dst)
	}
	if b.delay > 0 {
		time.Sleep(b.delay)
	}
	for _, c := range req.Candidates {
		dst = append(dst, reranker.RerankScore{Index: c.Index, Score: 1.0, Confidence: 1.0})
	}
	return dst, nil
}

func (b *challengerStallBackend) Close() error {
	if b.inFlight.Load() > 0 {
		b.closeRace.Store(true)
	}
	return nil
}

// Regression test for Bug 1:
// In FuseReranker.handleTimeout, if Call 1 completed in workerLoop and Call 2 started
// before Call 1's handleTimeout acquired f.mu (activeCallID != callID), handleTimeout
// grabbed Call 2's f.activeCancel and canceled Call 2's healthy in-flight call while
// falsely recording a timeout failure on the circuit breaker.
func TestChallengerPhase2FuseHandleTimeoutCancelsNextCall(t *testing.T) {
	var callNum atomic.Int64
	var call2Canceled atomic.Bool
	var call1Returning chan struct{}
	var call2Started chan struct{}
	var call2Continue chan struct{}

	b := &challengerStallBackend{
		fn: func(ctx context.Context, req reranker.RerankRequest, dst []reranker.RerankScore) ([]reranker.RerankScore, error) {
			n := callNum.Add(1)
			if n == 1 {
				close(call1Returning)
				return append(dst[:0], reranker.RerankScore{Index: 0, Score: 1.0, Confidence: 1.0}), nil
			}
			close(call2Started)
			select {
			case <-ctx.Done():
				call2Canceled.Store(true)
				return dst[:0], ctx.Err()
			case <-call2Continue:
				return append(dst[:0], reranker.RerankScore{Index: 0, Score: 2.0, Confidence: 1.0}), nil
			}
		},
	}

	f := reranker.NewFuseReranker(b, reranker.FuseConfig{
		Timeout:     50 * time.Millisecond,
		MaxFailures: 1000,
		Cooldown:    500 * time.Millisecond,
	})
	defer f.Close()

	req := reranker.RerankRequest{Candidates: []reranker.RerankCandidate{{Index: 0, Text: "双拼"}}}
	var wantErrors uint64

	for iter := 0; iter < 200; iter++ {
		callNum.Store(0)
		call2Canceled.Store(false)
		call1Returning = make(chan struct{})
		call2Started = make(chan struct{})
		call2Continue = make(chan struct{})

		ctx1, cancel1 := context.WithCancel(context.Background())
		var err1, err2 error
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err1 = f.Rerank(ctx1, req, nil)
		}()

		<-call1Returning
		cancel1()

		wg.Add(1)
		go func() {
			defer wg.Done()
			for retries := 0; retries < 200; retries++ {
				_, err2 = f.Rerank(context.Background(), req, nil)
				if !errors.Is(err2, reranker.ErrBackendBusy) {
					return
				}
				runtime.Gosched()
			}
		}()

		select {
		case <-call2Started:
			time.Sleep(time.Millisecond)
			close(call2Continue)
		case <-time.After(500 * time.Millisecond):
			close(call2Continue)
			wg.Wait()
			t.Fatalf("iter %d: Call 2 did not start (err2=%v, stats=%+v)", iter, err2, f.Stats())
		}
		wg.Wait()

		if err1 != nil {
			wantErrors++
		}
		if call2Canceled.Load() {
			t.Fatalf("iter %d: Call 1's handleTimeout canceled Call 2's unrelated in-flight request (stats=%+v)", iter, f.Stats())
		}
		if err2 != nil {
			t.Fatalf("iter %d: Call 2 failed unexpectedly: %v (stats=%+v)", iter, err2, f.Stats())
		}
		if st := f.Stats(); st.TimeoutCalls != 0 || st.ErrorCalls != wantErrors || st.CircuitOpenTrips != 0 || st.State != reranker.FuseClosed {
			t.Fatalf("iter %d: unexpected breaker stats %+v (want ErrorCalls=%d, TimeoutCalls=0)", iter, st, wantErrors)
		}
	}
}

// Regression test for Bug 2:
// Concurrent Engine.ReloadConfig calls that change reranker backend unlocked e.stateMu
// across buildReranker() and overwrote e.ownedReranker / e.fuseWrapper without closing
// a concurrently constructed FuseReranker, leaking its worker goroutine and backend.
func TestChallengerPhase2ConcurrentReloadConfigNoGoroutineLeak(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"scores":[{"index":0,"score":1.0,"confidence":1.0}]}`))
	}))
	defer srv.Close()

	dictPath := ensureDictPath(t)
	cfgNoop := config.DefaultConfig()
	cfgNoop.Paths.DictPath = dictPath
	cfgNoop.Paths.UserDBPath = t.TempDir()

	cfgUDS := cfgNoop
	cfgUDS.Reranker = config.RerankerConfig{
		Enabled:      true,
		Mode:         config.RerankerModeUDSHTTP,
		TriggerMode:  config.TriggerPerKey,
		TimeoutMs:    20,
		TopK:         16,
		BaseWeight:   1.0,
		RerankWeight: 2.0,
		HTTPEndpoint: srv.URL,
		MaxFailures:  3,
		CooldownMs:   500,
	}

	runtime.GC()
	baseG := runtime.NumGoroutine()

	eng, _, _ := openEngineFromConfig(t, cfgNoop, nil)

	var wg sync.WaitGroup
	for g := 0; g < 6; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 30; i++ {
				if (i+id)%2 == 0 {
					_ = eng.ReloadConfig(cfgUDS)
				} else {
					_ = eng.ReloadConfig(cfgNoop)
				}
			}
		}(g)
	}
	wg.Wait()
	_ = eng.Close()

	time.Sleep(60 * time.Millisecond)
	runtime.GC()
	afterG := runtime.NumGoroutine()
	if delta := afterG - baseG; delta > 2 {
		t.Fatalf("concurrent ReloadConfig leaked goroutines: base=%d after=%d delta=%d", baseG, afterG, delta)
	}
}

// Regression test for Bug 3:
// If Engine.ReloadConfig(badCfg) closed the old reranker and failed buildReranker(),
// e.cfg.Reranker still retained the previous config while e.activeReranker was reset
// to NoopReranker{}. Restoring the previous working config via ReloadConfig(goodCfg)
// then saw rerankerBackendChanged == false and remained stuck on NoopReranker{}.
func TestChallengerPhase2ReloadConfigFailurePreservesRecovery(t *testing.T) {
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"scores":[{"index":0,"score":0.1,"confidence":0.9},{"index":1,"score":5.0,"confidence":0.9}]}`))
	}))
	defer srv.Close()

	dictPath := ensureDictPath(t)
	goodCfg := config.DefaultConfig()
	goodCfg.Paths.DictPath = dictPath
	goodCfg.Paths.UserDBPath = t.TempDir()
	goodCfg.Reranker = config.RerankerConfig{
		Enabled:      true,
		Mode:         config.RerankerModeUDSHTTP,
		TriggerMode:  config.TriggerPerKey,
		TimeoutMs:    25,
		TopK:         16,
		BaseWeight:   1.0,
		RerankWeight: 2.0,
		HTTPEndpoint: srv.URL,
		MaxFailures:  3,
		CooldownMs:   500,
	}

	eng, _, _ := openEngineFromConfig(t, goodCfg, nil)

	badCfg := goodCfg
	badCfg.Reranker.HTTPEndpoint = ""
	badCfg.Reranker.UDSSocket = ""
	if err := eng.ReloadConfig(badCfg); err == nil {
		t.Fatalf("expected ReloadConfig(badCfg) to fail")
	}

	if err := eng.ReloadConfig(goodCfg); err != nil {
		t.Fatalf("restoring ReloadConfig(goodCfg) failed: %v", err)
	}

	_ = typeASCII(eng, "udpn")
	if hits.Load() == 0 {
		t.Fatalf("after failed ReloadConfig and restoring goodCfg, reranker remained stuck on Noop (hits=0)")
	}
}

func TestChallengerPhase2Fuse50BurstAndCloseMidStall(t *testing.T) {
	runtime.GC()
	baseG := runtime.NumGoroutine()

	b := &challengerStallBackend{delay: 50 * time.Millisecond}
	f := reranker.NewFuseReranker(b, reranker.FuseConfig{
		Timeout:     10 * time.Millisecond,
		MaxFailures: 3,
		Cooldown:    500 * time.Millisecond,
		OwnsBackend: true,
	})

	req := reranker.RerankRequest{
		ContextPrefix: "我想用",
		Candidates:    []reranker.RerankCandidate{{Index: 0, Text: "双拼"}},
	}

	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := f.Rerank(context.Background(), req, nil)
			if err != nil &&
				!errors.Is(err, reranker.ErrTimeout) &&
				!errors.Is(err, reranker.ErrBackendBusy) &&
				!errors.Is(err, reranker.ErrCircuitOpen) &&
				!errors.Is(err, reranker.ErrClosed) {
				t.Errorf("unexpected error: %v", err)
			}
		}()
	}
	wg.Wait()

	if err := f.Close(); err != nil {
		t.Fatalf("Close error: %v", err)
	}
	time.Sleep(80 * time.Millisecond)
	if b.closeRace.Load() {
		t.Fatalf("Close raced with active Rerank")
	}

	runtime.GC()
	if delta := runtime.NumGoroutine() - baseG; delta > 2 {
		t.Fatalf("goroutine leak after burst + Close: delta=%d", delta)
	}
}

func TestChallengerPhase2UDSMalformedAndDropSafety(t *testing.T) {
	req := reranker.RerankRequest{
		ContextPrefix: "我想用",
		Candidates: []reranker.RerankCandidate{
			{Index: 0, Text: "双拼", BaseScore: -5.0},
			{Index: 1, Text: "双频", BaseScore: -6.0},
		},
	}

	cases := []struct {
		name    string
		handler http.HandlerFunc
		wantErr bool
	}{
		{
			name:    "http_500",
			handler: func(w http.ResponseWriter, r *http.Request) { http.Error(w, "err", http.StatusInternalServerError) },
			wantErr: true,
		},
		{
			name:    "http_404",
			handler: func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) },
			wantErr: true,
		},
		{
			name:    "invalid_json",
			handler: func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("{bad")) },
			wantErr: true,
		},
		{
			name:    "truncated_body",
			handler: func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(`{"scores":[{"index":0,"score":`)) },
			wantErr: true,
		},
		{
			name:    "nan_in_json",
			handler: func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(`{"scores":[{"index":0,"score":NaN}]}`)) },
			wantErr: true,
		},
		{
			name:    "huge_out_of_range_index",
			handler: func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(`{"scores":[{"index":2147483647,"score":99.0},{"index":-99,"score":99.0},{"index":0,"score":3.0}]}`)) },
			wantErr: false,
		},
		{
			name: "oversized_response_over_4mib",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"scores":[{"index":0,"score":1.0}],"pad":"`))
				chunk := strings.Repeat("x", 64*1024)
				for i := 0; i < 80; i++ {
					if _, err := w.Write([]byte(chunk)); err != nil {
						return
					}
				}
				_, _ = w.Write([]byte(`"}`))
			},
			wantErr: true,
		},
		{
			name: "close_mid_request",
			handler: func(w http.ResponseWriter, r *http.Request) {
				if hj, ok := w.(http.Hijacker); ok {
					conn, _, err := hj.Hijack()
					if err == nil {
						_ = conn.Close()
						return
					}
				}
			},
			wantErr: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(tc.handler)
			defer srv.Close()

			c, err := uds.New(uds.Config{HTTPEndpoint: srv.URL, RequestTimeout: 200 * time.Millisecond})
			if err != nil {
				t.Fatalf("uds.New: %v", err)
			}
			f := reranker.NewFuseReranker(c, reranker.FuseConfig{
				Timeout:     200 * time.Millisecond,
				MaxFailures: 3,
				Cooldown:    time.Second,
				OwnsBackend: true,
			})
			defer f.Close()

			scores, err := f.Rerank(context.Background(), req, nil)
			if tc.wantErr && err == nil {
				t.Fatalf("%s: expected error, got nil (scores=%+v)", tc.name, scores)
			}
			if !tc.wantErr && (err != nil || len(scores) != 1 || scores[0].Index != 0) {
				t.Fatalf("%s: unexpected result: scores=%+v err=%v", tc.name, scores, err)
			}
		})
	}

	// Unix socket abrupt drop
	sock := filepath.Join(t.TempDir(), "drop.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()
	defer ln.Close()

	uc, err := uds.New(uds.Config{UDSSocket: sock, RequestTimeout: 50 * time.Millisecond})
	if err != nil {
		t.Fatalf("uds.New unix: %v", err)
	}
	defer uc.Close()
	if _, err := uc.Rerank(context.Background(), req, nil); err == nil {
		t.Fatalf("expected error on closed UDS connection")
	}
}

type challengerEmitter struct {
	mu      sync.Mutex
	signals []string
}

func (e *challengerEmitter) Emit(_ dbus.ObjectPath, name string, _ ...interface{}) error {
	e.mu.Lock()
	e.signals = append(e.signals, name)
	e.mu.Unlock()
	return nil
}

func TestChallengerPhase2IBusPauseConcurrencyStorm(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"scores":[{"index":0,"score":0.1},{"index":1,"score":5.0}]}`))
	}))
	defer srv.Close()

	dictPath := ensureDictPath(t)
	cfg := config.DefaultConfig()
	cfg.Paths.DictPath = dictPath
	cfg.Paths.UserDBPath = t.TempDir()
	cfg.Reranker = config.RerankerConfig{
		Enabled:      true,
		Mode:         config.RerankerModeUDSHTTP,
		TriggerMode:  config.TriggerPause,
		PauseDelayMs: 5,
		TimeoutMs:    20,
		TopK:         16,
		BaseWeight:   1.0,
		RerankWeight: 2.0,
		HTTPEndpoint: srv.URL,
	}

	eng, _, _ := openEngineFromConfig(t, cfg, nil)
	em := &challengerEmitter{}
	svc := ibus.NewEngineService("/org/freedesktop/IBus/Engine/42", em, eng, false, nil)
	_ = svc.Enable()

	var wg sync.WaitGroup
	stop := make(chan struct{})
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 25; i++ {
			for _, ch := range "udpn" {
				_, _ = svc.ProcessKeyEvent(uint32(ch), 0, 0)
			}
			time.Sleep(6 * time.Millisecond)
			_ = svc.Reset()
		}
		close(stop)
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
				_ = svc.FocusOutId("c1")
				_ = svc.FocusInId("c1", "gedit")
				time.Sleep(3 * time.Millisecond)
			}
		}
	}()

	wg.Wait()
	_ = svc.Destroy()

	em.mu.Lock()
	before := len(em.signals)
	em.mu.Unlock()
	time.Sleep(30 * time.Millisecond)
	em.mu.Lock()
	after := len(em.signals)
	em.mu.Unlock()
	if after != before {
		t.Fatalf("stale IBus signals emitted after Destroy: before=%d after=%d", before, after)
	}
}

func TestChallengerPhase2CABIEdgeCasesWhenEnabled(t *testing.T) {
	r, err := cabi.New(cabi.Config{ModelPath: "m1", InitialCandidates: 4, InitialArenaBytes: 32})
	if errors.Is(err, cabi.ErrUnavailable) {
		t.Skip("cabi build tag not enabled")
	}
	if err != nil {
		t.Fatalf("cabi.New: %v", err)
	}

	// Long >4KB UTF-8 prefix + 128 candidates + embedded NUL
	cands := make([]reranker.RerankCandidate, 128)
	for i := range cands {
		if i%2 == 0 {
			cands[i] = reranker.RerankCandidate{Index: i * 2, Text: "双\x00拼"}
		} else {
			cands[i] = reranker.RerankCandidate{Index: i * 2, Text: "双拼"}
		}
	}
	scores, err := r.Rerank(context.Background(), reranker.RerankRequest{
		ContextPrefix: strings.Repeat("中", 2000) + "我想用",
		Candidates:    cands,
	}, nil)
	if err != nil || len(scores) != 128 {
		_ = r.Close()
		t.Fatalf("large cabi rerank failed: len=%d err=%v", len(scores), err)
	}
	if scores[1].Score <= scores[0].Score {
		_ = r.Close()
		t.Fatalf("expected 双拼 (%v) > sanitized 双 拼 (%v)", scores[1].Score, scores[0].Score)
	}
	_ = r.Close()
}
