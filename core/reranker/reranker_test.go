package reranker

import (
	"context"
	"math"
	"testing"
)

func TestNoopRerankerZeroAllocs(t *testing.T) {
	var r NoopReranker
	if r.Name() != "noop" {
		t.Fatalf("Name() = %q, want %q", r.Name(), "noop")
	}
	req := RerankRequest{
		ContextPrefix: "我想",
		RawInput:      "udpn",
		SyllableKey:   "shuang pin",
		Candidates: []RerankCandidate{
			{Index: 0, Text: "双拼", BaseScore: -5.0},
			{Index: 1, Text: "双频", BaseScore: -7.0},
		},
		TopK: 16,
	}
	dst := make([]RerankScore, 0, 16)
	ctx := context.Background()

	allocs := testing.AllocsPerRun(200, func() {
		var err error
		dst, err = r.Rerank(ctx, req, dst[:0])
		if err != nil {
			t.Fatalf("Rerank error: %v", err)
		}
		if len(dst) != 0 {
			t.Fatalf("expected 0 scores from noop, got %d", len(dst))
		}
	})
	if allocs > 0 {
		t.Fatalf("NoopReranker.Rerank allocated %.2f, want 0", allocs)
	}
}

func TestFuseScoresWeightedAndEdgeCases(t *testing.T) {
	cands := []RerankCandidate{
		{Index: 0, Text: "双拼", BaseScore: -5.0},
		{Index: 1, Text: "双频", BaseScore: -6.0},
		{Index: 2, Text: "爽品", BaseScore: -8.0},
	}
	scores := []RerankScore{
		{Index: 1, Score: 4.0, Confidence: 0.9},
		{Index: 0, Score: 1.0, Confidence: 0.7},
		{Index: 99, Score: 100.0, Confidence: 1.0}, // out-of-range index ignored safely
	}
	weights := FusionWeights{
		BaseWeight:   1.0,
		RerankWeight: 2.0,
	}
	dst := make([]RerankScore, 0, 8)
	got := FuseScores(cands, scores, weights, dst)
	if len(got) != 3 {
		t.Fatalf("len = %d, want 3", len(got))
	}

	want := []float64{
		1.0*(-5.0) + 2.0*1.0, // -3.0
		1.0*(-6.0) + 2.0*4.0, // +2.0
		1.0 * (-8.0),         // -8.0 (unscored candidate)
	}
	for i := range want {
		if math.Abs(got[i].Score-want[i]) > 1e-9 {
			t.Errorf("got[%d].Score = %v, want %v", i, got[i].Score, want[i])
		}
	}
	if got[1].Confidence != 0.9 || got[2].Confidence != 0 {
		t.Errorf("unexpected confidences: %+v", got)
	}

	// Non-sequential candidate Index values
	nonSeq := []RerankCandidate{
		{Index: 10, Text: "A", BaseScore: -2.0},
		{Index: 20, Text: "B", BaseScore: -3.0},
	}
	got2 := FuseScores(nonSeq, []RerankScore{{Index: 20, Score: 5.0, Confidence: 0.8}}, weights, dst[:0])
	if math.Abs(got2[0].Score-(-2.0)) > 1e-9 || math.Abs(got2[1].Score-7.0) > 1e-9 {
		t.Fatalf("non-sequential index mismatch: %+v", got2)
	}

	// Empty candidates
	if empty := FuseScores(nil, scores, weights, dst); len(empty) != 0 {
		t.Fatalf("expected empty result for nil candidates, got %d", len(empty))
	}

	// Zero-alloc reuse of dst
	allocs := testing.AllocsPerRun(200, func() {
		dst = FuseScores(cands, scores, weights, dst[:0])
	})
	if allocs > 0 {
		t.Fatalf("FuseScores allocated %.2f, want 0", allocs)
	}
}
