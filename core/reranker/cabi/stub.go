//go:build !cgo || !cabi

package cabi

import (
	"context"
	"errors"

	"shuangpin/core/reranker"
)

var (
	ErrUnavailable   = errors.New("cabi: c_abi backend unavailable (build with CGO_ENABLED=1 -tags cabi)")
	ErrClosed        = errors.New("cabi: reranker closed")
	ErrInvalidScore  = errors.New("cabi: invalid score returned by C backend")
	ErrModelMismatch = errors.New("c_abi backend already initialized with different model_path")
)

// Config configures the C99 ABI reranker backend.
type Config struct {
	ModelPath         string
	InitialCandidates int
	InitialArenaBytes int
}

// Reranker is a stub when built without CGO + -tags cabi.
type Reranker struct{}

var _ reranker.Reranker = (*Reranker)(nil)

func New(_ Config) (*Reranker, error) {
	return nil, ErrUnavailable
}

func (*Reranker) Name() string {
	return "c_abi"
}

func (*Reranker) Rerank(_ context.Context, _ reranker.RerankRequest, dst []reranker.RerankScore) ([]reranker.RerankScore, error) {
	return dst[:0], ErrUnavailable
}

func (*Reranker) Close() error {
	return nil
}
