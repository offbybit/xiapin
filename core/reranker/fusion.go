package reranker

// FuseScores combines base candidate scores with reranker scores using weights
// and writes one fused RerankScore per candidate into dst (preserving candidate order).
// This package never imports shuangpin/core to avoid import cycles.
func FuseScores(candidates []RerankCandidate, scores []RerankScore, weights FusionWeights, dst []RerankScore) []RerankScore {
	n := len(candidates)
	if n == 0 {
		return dst[:0]
	}
	if cap(dst) >= n {
		dst = dst[:n]
	} else {
		dst = make([]RerankScore, n)
	}

	for i := 0; i < n; i++ {
		dst[i] = RerankScore{
			Index:      candidates[i].Index,
			Score:      weights.BaseWeight * candidates[i].BaseScore,
			Confidence: 0,
		}
	}

	for _, s := range scores {
		pos := -1
		if s.Index >= 0 && s.Index < n && candidates[s.Index].Index == s.Index {
			pos = s.Index
		} else {
			for j := 0; j < n; j++ {
				if candidates[j].Index == s.Index {
					pos = j
					break
				}
			}
		}
		if pos >= 0 {
			dst[pos].Score = weights.BaseWeight*candidates[pos].BaseScore + weights.RerankWeight*s.Score
			dst[pos].Confidence = s.Confidence
		}
	}
	return dst
}
