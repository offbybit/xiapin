package cabi

import (
	"context"
	"errors"
	"sync"
	"testing"

	"shuangpin/core/reranker"
)

func TestCABIOrStub(t *testing.T) {
	r, err := New(Config{})
	if errors.Is(err, ErrUnavailable) {
		// Non-cabi / CGO_ENABLED=0 build verification
		if r != nil {
			t.Fatalf("expected nil Reranker when unavailable")
		}
		var stub *Reranker
		if stub.Name() != "c_abi" {
			t.Fatalf("stub Name() = %q, want c_abi", stub.Name())
		}
		if _, err := stub.Rerank(context.Background(), reranker.RerankRequest{}, nil); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("stub Rerank err = %v, want ErrUnavailable", err)
		}
		if err := stub.Close(); err != nil {
			t.Fatalf("stub Close err = %v", err)
		}
		return
	}
	if err != nil {
		t.Fatalf("New() failed: %v", err)
	}
	defer r.Close()

	if r.Name() != "c_abi" {
		t.Fatalf("Name() = %q, want c_abi", r.Name())
	}

	req := reranker.RerankRequest{
		ContextPrefix: "我想用",
		RawInput:      "udpn",
		SyllableKey:   "shuang pin",
		Candidates: []reranker.RerankCandidate{
			{Index: 0, Text: "双频", BaseScore: -5.0},
			{Index: 1, Text: "双拼", BaseScore: -5.5},
			{Index: 2, Text: "水瓶", BaseScore: -6.0},
		},
		TopK: 16,
	}

	dst := make([]reranker.RerankScore, 0, 16)
	scores, err := r.Rerank(context.Background(), req, dst)
	if err != nil {
		t.Fatalf("Rerank failed: %v", err)
	}
	if len(scores) != 3 {
		t.Fatalf("len(scores) = %d, want 3", len(scores))
	}
	if scores[1].Score <= scores[0].Score {
		t.Fatalf("expected '双拼' (%.2f) > '双频' (%.2f) under prefix '我想用'", scores[1].Score, scores[0].Score)
	}

	// NUL-byte sanitization and non-sequential candidate indices
	reqNul := reranker.RerankRequest{
		ContextPrefix: "今天\x00天气",
		Candidates: []reranker.RerankCandidate{
			{Index: 10, Text: "正\x00好"},
			{Index: 20, Text: "真好"},
		},
	}
	scoresNul, err := r.Rerank(context.Background(), reqNul, dst[:0])
	if err != nil {
		t.Fatalf("Rerank with embedded NUL failed: %v", err)
	}
	if len(scoresNul) != 2 || scoresNul[0].Index != 10 || scoresNul[1].Index != 20 {
		t.Fatalf("unexpected scores/indices: %+v", scoresNul)
	}
}

func TestCABISingletonRefcountAndModelMismatch(t *testing.T) {
	r1, err := New(Config{ModelPath: "models/default.bin"})
	if errors.Is(err, ErrUnavailable) {
		t.Skip("cabi build tag not enabled")
	}
	if err != nil {
		t.Fatalf("New r1 failed: %v", err)
	}

	// Same normalized model path succeeds and increments refcount
	r2, err := New(Config{ModelPath: "./models/./default.bin"})
	if err != nil {
		_ = r1.Close()
		t.Fatalf("New r2 with equivalent normalized path failed: %v", err)
	}

	// Different model path while initRefs > 0 returns ErrModelMismatch
	if _, err := New(Config{ModelPath: "models/other.bin"}); !errors.Is(err, ErrModelMismatch) {
		_ = r2.Close()
		_ = r1.Close()
		t.Fatalf("expected ErrModelMismatch, got %v", err)
	}

	// Closing r1 keeps r2 functional
	if err := r1.Close(); err != nil {
		_ = r2.Close()
		t.Fatalf("r1.Close failed: %v", err)
	}
	// r1.Close is idempotent
	if err := r1.Close(); err != nil {
		_ = r2.Close()
		t.Fatalf("second r1.Close failed: %v", err)
	}
	if _, err := r1.Rerank(context.Background(), reranker.RerankRequest{
		Candidates: []reranker.RerankCandidate{{Index: 0, Text: "双拼"}},
	}, nil); !errors.Is(err, ErrClosed) {
		_ = r2.Close()
		t.Fatalf("expected ErrClosed on closed r1, got %v", err)
	}

	// r2 still works
	scores, err := r2.Rerank(context.Background(), reranker.RerankRequest{
		ContextPrefix: "我想用",
		Candidates:    []reranker.RerankCandidate{{Index: 0, Text: "双拼"}},
	}, nil)
	if err != nil || len(scores) != 1 || scores[0].Score <= 0 {
		_ = r2.Close()
		t.Fatalf("r2 failed while still open: scores=%+v err=%v", scores, err)
	}

	if err := r2.Close(); err != nil {
		t.Fatalf("r2.Close failed: %v", err)
	}

	// After all refs closed, a new model path can be initialized
	r3, err := New(Config{ModelPath: "models/other.bin"})
	if err != nil {
		t.Fatalf("New r3 after refcount zero failed: %v", err)
	}
	_ = r3.Close()
}

func TestCABISteadyStateZeroGoHeapAllocsAndArenaGrowth(t *testing.T) {
	r, err := New(Config{InitialCandidates: 4, InitialArenaBytes: 32})
	if errors.Is(err, ErrUnavailable) {
		t.Skip("cabi build tag not enabled")
	}
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	defer r.Close()

	// Exceed initial capacity (4 candidates, 32 arena bytes) to verify growth
	manyCands := make([]reranker.RerankCandidate, 20)
	for i := range manyCands {
		manyCands[i] = reranker.RerankCandidate{Index: i, Text: "人工智能模型测试候选词"}
	}
	req := reranker.RerankRequest{
		ContextPrefix: "正在配置一个较长的中文输入法上下文环境",
		Candidates:    manyCands,
	}
	dst := make([]reranker.RerankScore, 0, 32)
	var errRerank error
	dst, errRerank = r.Rerank(context.Background(), req, dst)
	if errRerank != nil || len(dst) != 20 {
		t.Fatalf("growth Rerank failed: len=%d err=%v", len(dst), errRerank)
	}

	// Steady-state zero Go heap allocations
	ctx := context.Background()
	allocs := testing.AllocsPerRun(200, func() {
		dst, errRerank = r.Rerank(ctx, req, dst[:0])
		if errRerank != nil {
			t.Fatalf("steady-state Rerank error: %v", errRerank)
		}
	})
	if allocs > 0 {
		t.Fatalf("steady-state cabi.Rerank allocated %.2f Go heap objects, want 0", allocs)
	}
}

func TestCABIConcurrentRerankAndClose(t *testing.T) {
	r, err := New(Config{})
	if errors.Is(err, ErrUnavailable) {
		t.Skip("cabi build tag not enabled")
	}
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}

	req := reranker.RerankRequest{
		ContextPrefix: "我想用",
		Candidates: []reranker.RerankCandidate{
			{Index: 0, Text: "双拼"},
			{Index: 1, Text: "双频"},
		},
	}

	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			dst := make([]reranker.RerankScore, 0, 4)
			for i := 0; i < 50; i++ {
				_, err := r.Rerank(context.Background(), req, dst[:0])
				if err != nil && !errors.Is(err, ErrClosed) {
					t.Errorf("unexpected error: %v", err)
					return
				}
			}
		}()
	}
	_ = r.Close()
	wg.Wait()
}
