package memory

import (
	"context"
	"errors"
	"sort"
	"time"
)

// rerankMemo keeps the scores the rounds of one recall already paid for, so a
// widened round whose candidates were all scored before costs no model call
// (GitHub #1318; scored-sufficiency-retrieval-design, "Amendment 2026-12-24").
type rerankMemo struct {
	scores map[string]float64
}

// apply reorders the head by the stored scores. ok is false when a candidate
// was never scored: the whole head then needs a rerank, because scores of two
// calls are not comparable.
func (m *rerankMemo) apply(results []SearchResult, window int) (out []SearchResult, ok bool) {
	if m == nil {
		return nil, false
	}
	out = append([]SearchResult(nil), results...)
	head := out[:min(window, len(out))]
	for i := range head {
		score, seen := m.scores[head[i].ChunkID]
		if !seen {
			return nil, false
		}
		head[i].Score = score
	}
	sort.SliceStable(head, func(a, b int) bool { return head[a].Score > head[b].Score })
	return out, true
}

// keep replaces the stored scores with those of one successful rerank.
func (m *rerankMemo) keep(reranked []SearchResult, window int) {
	if m == nil {
		return
	}
	m.scores = make(map[string]float64, window)
	for _, r := range reranked[:min(window, len(reranked))] {
		m.scores[r.ChunkID] = r.Score
	}
}

// rerankResults orders results by the reranker, or keeps their order when it
// degrades. Only a successful rerank marks the observation Reranked: the
// 2026-08-14 baseline lost 45 of 400 reranks to the deadline.
func (s *Searcher) rerankResults(ctx context.Context, projectID, query string, results []SearchResult, opts SearchOptions) []SearchResult {
	obs := RetrievalObservationFromContext(ctx)
	if obs == nil {
		obs = &RetrievalObservation{}
	}
	obs.RerankAttempted = true

	window, rerank := len(results), s.reranker.Rerank
	if llm, ok := s.reranker.(*LLMReranker); ok {
		window = llm.window()
		// With the arms raised, a widened round has new candidates below the
		// first window: score a longer head. At the default it must not, or
		// today's rounds would return other chunks.
		if s.repo.widenedArms() && opts.widenRound > 1 {
			window *= opts.widenRound
		}
		rerank = func(ctx context.Context, query string, results []SearchResult) ([]SearchResult, error) {
			return llm.rerankTop(ctx, query, results, window)
		}
	}
	if out, ok := opts.reranked.apply(results, window); ok {
		obs.Reranked = true
		return out
	}

	start := time.Now()
	out, err := rerank(ctx, query, results)
	if s.metrics != nil {
		s.metrics.SearchRerankDuration.Observe(time.Since(start).Seconds())
	}
	if err != nil {
		s.noteRerankFailure(projectID, err)
		return results
	}
	opts.reranked.keep(out, window)
	obs.Reranked = true
	return out
}

// noteRerankFailure counts a lost rerank by cause (GitHub #369, §S8.11 7d). A
// degrade was already logged by the reranker; the optional-work switch is a
// state, not a failure.
func (s *Searcher) noteRerankFailure(projectID string, err error) {
	var degraded *RerankDegradedError
	switch {
	case errors.As(err, &degraded):
		if degraded.Cause != RerankCauseOptionalWorkDisabled {
			s.metrics.RecordSkipped(skipSiteRerank, degraded.Cause)
		}
	case !errors.Is(err, ErrRerankDegraded):
		s.logger.Warn().Err(err).
			Str("project_id", projectID).
			Msg("memory: reranker error — keeping RRF order")
		s.metrics.RecordSkipped(skipSiteRerank, "error")
	}
}
