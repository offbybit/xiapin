package uds

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"shuangpin/core/reranker"
)

func TestNewValidation(t *testing.T) {
	if _, err := New(Config{}); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("expected ErrInvalidConfig, got %v", err)
	}
	if _, err := New(Config{HTTPEndpoint: "ftp://invalid"}); err == nil {
		t.Fatalf("expected error for non-http scheme")
	}
}

func TestHTTPClientSuccessOutOfRangeAndPool(t *testing.T) {
	var seenReq wireRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/rerank" || r.Method != http.MethodPost {
			http.Error(w, "bad path/method", http.StatusNotFound)
			return
		}
		if err := json.NewDecoder(r.Body).Decode(&seenReq); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"scores": [
				{"index": 0, "score": 4.2, "confidence": 0.95},
				{"index": 1, "score": -1.0, "confidence": 0.90},
				{"index": 999, "score": 50.0, "confidence": 1.0},
				{"index": -5, "score": 50.0, "confidence": 1.0}
			],
			"model": "mock-reranker",
			"latency_us": 12.5
		}`))
	}))
	defer srv.Close()

	// Base URL without /rerank path -> automatically appends /rerank
	c, err := New(Config{HTTPEndpoint: srv.URL})
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	defer c.Close()

	if c.Name() != "uds_http" {
		t.Fatalf("Name() = %q, want uds_http", c.Name())
	}

	req := reranker.RerankRequest{
		ContextPrefix: "我想用",
		RawInput:      "udpn",
		SyllableKey:   "shuang pin",
		TopK:          16,
		Candidates: []reranker.RerankCandidate{
			{Index: 0, Text: "双拼", SyllableKey: "shuang pin", BaseScore: -5.0},
			{Index: 1, Text: "双频", SyllableKey: "shuang pin", BaseScore: -4.8},
		},
	}

	dst := make([]reranker.RerankScore, 0, 4)
	scores, err := c.Rerank(context.Background(), req, dst)
	if err != nil {
		t.Fatalf("Rerank failed: %v", err)
	}
	if len(scores) != 2 {
		t.Fatalf("expected out-of-range indices ignored, got %d scores: %+v", len(scores), scores)
	}
	if scores[0].Score != 4.2 || scores[1].Score != -1.0 {
		t.Fatalf("unexpected scores: %+v", scores)
	}
	if seenReq.ContextPrefix != "我想用" || seenReq.RawInput != "udpn" || len(seenReq.Candidates) != 2 {
		t.Fatalf("unexpected wire request: %+v", seenReq)
	}
}

func TestUDSClientRoundTripAndTimeout(t *testing.T) {
	sockPath := filepath.Join(t.TempDir(), "rerank.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("listen unix failed: %v", err)
	}
	defer ln.Close()

	var delay atomicDuration
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if d := delay.Load(); d > 0 {
				select {
				case <-time.After(d):
				case <-r.Context().Done():
					return
				}
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"scores":[{"index":0,"score":3.5,"confidence":0.9}]}`))
		}),
	}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()

	c, err := New(Config{
		UDSSocket:   sockPath,
		DialTimeout: 200 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("New UDS client failed: %v", err)
	}
	defer c.Close()

	req := reranker.RerankRequest{
		ContextPrefix: "我想用",
		Candidates:    []reranker.RerankCandidate{{Index: 0, Text: "双拼"}},
	}

	scores, err := c.Rerank(context.Background(), req, nil)
	if err != nil || len(scores) != 1 || scores[0].Score != 3.5 {
		t.Fatalf("UDS round-trip failed: scores=%+v err=%v", scores, err)
	}

	// Timeout test with 50ms delay and 10ms deadline
	delay.Store(50 * time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	_, err = c.Rerank(ctx, req, nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context.DeadlineExceeded, got %v", err)
	}
}

func TestClientErrorCases(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
	}{
		{"non-200", http.StatusServiceUnavailable, "busy"},
		{"empty-body", http.StatusOK, ""},
		{"malformed-json", http.StatusOK, `{"scores": [`},
		{"missing-scores", http.StatusOK, `{"model": "x"}`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			c, err := New(Config{HTTPEndpoint: srv.URL})
			if err != nil {
				t.Fatalf("New failed: %v", err)
			}
			defer c.Close()

			req := reranker.RerankRequest{
				Candidates: []reranker.RerankCandidate{{Index: 0, Text: "双拼"}},
			}
			if _, err := c.Rerank(context.Background(), req, nil); err == nil {
				t.Fatalf("expected error for case %s, got nil", tc.name)
			}
		})
	}

	// Close causes ErrClosed
	c, _ := New(Config{HTTPEndpoint: "http://127.0.0.1:1"})
	_ = c.Close()
	if _, err := c.Rerank(context.Background(), reranker.RerankRequest{
		Candidates: []reranker.RerankCandidate{{Index: 0, Text: "双拼"}},
	}, nil); !errors.Is(err, ErrClosed) {
		t.Fatalf("expected ErrClosed, got %v", err)
	}
}

type atomicDuration struct {
	ns atomic.Int64
}

func (a *atomicDuration) Store(d time.Duration) {
	a.ns.Store(int64(d))
}

func (a *atomicDuration) Load() time.Duration {
	return time.Duration(a.ns.Load())
}
