package reranker

import "context"

// NoopReranker is the Phase 1 zero-allocation default Reranker.
type NoopReranker struct{}

var _ Reranker = NoopReranker{}

func (NoopReranker) Name() string {
	return "noop"
}

func (NoopReranker) Rerank(_ context.Context, _ RerankRequest, dst []RerankScore) ([]RerankScore, error) {
	return dst[:0], nil
}
