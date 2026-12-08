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

// Prediction represents a single next-word/char contextual prediction from a generative LM.
type Prediction struct {
	Text  string
	Score float64 // log-probability from model
}

// NextWordPredictor is an optional interface implemented by generative reranker backends
// (such as C99 INT8 GPT-2) that can predict next characters/words purely from context.
type NextWordPredictor interface {
	PredictNext(ctx context.Context, prefix string, maxPreds int, dst []Prediction) ([]Prediction, error)
}
