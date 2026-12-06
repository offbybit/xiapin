package reranker

import "context"

type RerankCandidate struct {
	Index       int
	Text        string
	SyllableKey string
	BaseScore   float64
	LMScore     float64
	UserScore   float64
}

type RerankRequest struct {
	ContextPrefix string
	RawInput      string
	SyllableKey   string
	Candidates    []RerankCandidate
	TopK          int
}

type RerankScore struct {
	Index      int
	Score      float64
	Confidence float64
}

type FusionWeights struct {
	BaseWeight   float64
	RerankWeight float64
}

type Reranker interface {
	Name() string
	// Rerank scores request candidates and appends results into dst (reusable for zero-alloc noop).
	Rerank(ctx context.Context, req RerankRequest, dst []RerankScore) ([]RerankScore, error)
}
