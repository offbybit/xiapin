package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"shuangpin/core/reranker"
	"shuangpin/core/reranker/uds"
)

func TestMockServerHealthzAndRerankDisambiguation(t *testing.T) {
	srv := httptest.NewServer(NewHandler(ServerOptions{}))
	defer srv.Close()

	// Health check
	resp, err := http.Get(srv.URL + "/healthz")
	if err != nil {
		t.Fatalf("GET /healthz failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("/healthz status = %d, want 200", resp.StatusCode)
	}

	// Disambiguation pairs via uds.Client
	client, err := uds.New(uds.Config{HTTPEndpoint: srv.URL + "/rerank"})
	if err != nil {
		t.Fatalf("uds.New failed: %v", err)
	}
	defer client.Close()

	cases := []struct {
		prefix string
		cands  []string
		want   int
	}{
		{"我想用", []string{"双频", "双拼", "水瓶"}, 1},
		{"今天天气", []string{"正好", "真好"}, 1},
		{"打开", []string{"稳健", "文件"}, 1},
		{"正在", []string{"贬义", "编译"}, 1},
		{"学习", []string{"边城", "编程"}, 1},
		{"服务器", []string{"响声", "响应"}, 1},
	}

	for _, tc := range cases {
		req := reranker.RerankRequest{
			ContextPrefix: tc.prefix,
			Candidates:    make([]reranker.RerankCandidate, len(tc.cands)),
		}
		for i, text := range tc.cands {
			req.Candidates[i] = reranker.RerankCandidate{Index: i, Text: text}
		}
		scores, err := client.Rerank(context.Background(), req, nil)
		if err != nil {
			t.Fatalf("Rerank(%q) error: %v", tc.prefix, err)
		}
		bestIdx := 0
		for i := 1; i < len(scores); i++ {
			if scores[i].Score > scores[bestIdx].Score {
				bestIdx = i
			}
		}
		if bestIdx != tc.want {
			t.Fatalf("prefix %q: bestIdx=%d (%s), want %d (%s); scores=%+v",
				tc.prefix, bestIdx, tc.cands[bestIdx], tc.want, tc.cands[tc.want], scores)
		}
	}
}

func TestMockServerUDSDelayFaultInjectionWithFuse(t *testing.T) {
	sockPath := filepath.Join(t.TempDir(), "mock.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("listen unix failed: %v", err)
	}
	defer ln.Close()

	httpSrv := &http.Server{
		Handler: NewHandler(ServerOptions{Delay: 50 * time.Millisecond}),
	}
	go func() { _ = httpSrv.Serve(ln) }()
	defer httpSrv.Close()

	client, err := uds.New(uds.Config{UDSSocket: sockPath})
	if err != nil {
		t.Fatalf("uds.New failed: %v", err)
	}
	fuse := reranker.NewFuseReranker(client, reranker.FuseConfig{
		Timeout:     10 * time.Millisecond,
		MaxFailures: 3,
		Cooldown:    500 * time.Millisecond,
		OwnsBackend: true,
	})
	defer fuse.Close()

	req := reranker.RerankRequest{
		ContextPrefix: "我想用",
		Candidates: []reranker.RerankCandidate{
			{Index: 0, Text: "双拼", BaseScore: -5.0},
			{Index: 1, Text: "双频", BaseScore: -6.0},
		},
	}

	start := time.Now()
	_, err = fuse.Rerank(context.Background(), req, nil)
	elapsed := time.Since(start)
	if !errors.Is(err, reranker.ErrTimeout) {
		t.Fatalf("expected ErrTimeout, got %v", err)
	}
	if elapsed > 20*time.Millisecond {
		t.Fatalf("elapsed=%v, expected <= 20ms", elapsed)
	}
}

func TestMockServerFailRateAndBadInputs(t *testing.T) {
	srv := httptest.NewServer(NewHandler(ServerOptions{
		FailRate:   1.0,
		FailStatus: http.StatusServiceUnavailable,
	}))
	defer srv.Close()

	resp, err := http.Post(srv.URL+"/rerank", "application/json", bytes.NewBufferString(`{"context_prefix":"我想用"}`))
	if err != nil {
		t.Fatalf("POST failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", resp.StatusCode)
	}

	// Malformed JSON and wrong methods on healthy handler
	healthySrv := httptest.NewServer(NewHandler(ServerOptions{}))
	defer healthySrv.Close()

	badResp, err := http.Post(healthySrv.URL+"/rerank", "application/json", bytes.NewBufferString(`{bad`))
	if err != nil {
		t.Fatalf("POST malformed failed: %v", err)
	}
	_ = badResp.Body.Close()
	if badResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", badResp.StatusCode)
	}

	getRerank, _ := http.Get(healthySrv.URL + "/rerank")
	_ = getRerank.Body.Close()
	if getRerank.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET /rerank status = %d, want 405", getRerank.StatusCode)
	}

	postHealth, _ := http.Post(healthySrv.URL+"/healthz", "application/json", bytes.NewBuffer(nil))
	_ = postHealth.Body.Close()
	if postHealth.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("POST /healthz status = %d, want 405", postHealth.StatusCode)
	}

	// Verify response JSON schema fields
	okResp, err := http.Post(healthySrv.URL+"/rerank", "application/json",
		bytes.NewBufferString(`{"context_prefix":"我想用","candidates":[{"index":0,"text":"双拼"}]}`))
	if err != nil {
		t.Fatalf("POST ok failed: %v", err)
	}
	defer okResp.Body.Close()
	var parsed wireResponse
	if err := json.NewDecoder(okResp.Body).Decode(&parsed); err != nil {
		t.Fatalf("decode response failed: %v", err)
	}
	if parsed.Model != "mock-reranker" || len(parsed.Scores) != 1 || parsed.Scores[0].Score <= 0 {
		t.Fatalf("unexpected response: %+v", parsed)
	}
}
