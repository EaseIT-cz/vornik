package memory

import (
	"context"

	"vornik.io/vornik/internal/memoryfirewall"
)

// SufficiencyConfig governs scored-sufficiency iterative retrieval. The
// feature is doubly inert by default: Enabled defaults false, AND it only
// activates when the LLM reranker is wired (so the ScoreFloor is an absolute,
// calibrated [0,1] threshold rather than an un-normalized RRF value — see
// review-20260623-bd08 finding #1). When inactive, RecallSufficient performs
// exactly one search, identical to the single-shot path.
type SufficiencyConfig struct {
	Enabled    bool
	MinHighRel int     // "enough" = at least this many hits with Score >= ScoreFloor
	ScoreFloor float64 // absolute reranker relevance floor [0,1]
	MaxRounds  int     // hard cap; <=1 collapses to a single shot
}

// sufficiencyMaxRoundLimit caps the candidate pool a widening round may pull,
// bounding cost regardless of MaxRounds.
const sufficiencyMaxRoundLimit = 100

// SetSufficiency wires the scored-sufficiency config. Nil-safe.
func (s *Searcher) SetSufficiency(cfg SufficiencyConfig) {
	if s != nil {
		s.sufficiency = cfg
	}
}

// rerankerActive reports whether a real (non-Noop) reranker is wired. Only
// then are SearchResult.Score values calibrated [0,1] relevance scores, which
// the sufficiency predicate requires.
func (s *Searcher) rerankerActive() bool {
	if s == nil || s.reranker == nil {
		return false
	}
	if _, isNoop := s.reranker.(NoopReranker); isNoop {
		return false
	}
	return true
}

// RecallSufficient runs reranker-gated, round-isolated, bounded scored
// retrieval. The query string is identical across rounds (only the candidate
// pool widens), so the cached query embedding is reused — widening rounds add
// no embedding cost. When the feature is disabled or the reranker is inactive,
// it performs a single RecallWithContext call.
func (s *Searcher) RecallSufficient(
	ctx context.Context,
	projectID, query string,
	opts SearchOptions,
	reqCtx memoryfirewall.RequestContext,
) ([]SearchResult, error) {
	// Scored-sufficiency is the one path that opts into reranking — its
	// absolute score floor is only meaningful against calibrated reranker
	// scores. Setting it here (not on the interactive callers) is what scopes
	// the rerank latency to context assembly.
	opts.Rerank = true
	opts.reranked = &rerankMemo{}
	// Each round reports what it DID through its own observation bag, because
	// the absolute floor is meaningless on a round whose rerank degraded
	// (memory-benchmark-harness design, correction 2026-09-26).
	attempted, fused := false, false
	run := func(o SearchOptions) ([]SearchResult, bool, error) {
		obs := &RetrievalObservation{}
		// Same query string every round → embedding cache hit.
		res, err := s.RecallWithContext(WithRetrievalObservation(ctx, obs), projectID, query, o, reqCtx)
		if o.widenRound == 0 {
			fused = obs.Fused // an unreranked answer is always the first round's
		}
		attempted = attempted || obs.RerankAttempted
		return res, obs.Reranked, err
	}
	res, reranked, err := sufficiencyLoop(opts, s.sufficiency, s.rerankerActive(), run)
	if outer := RetrievalObservationFromContext(ctx); outer != nil {
		outer.RerankAttempted = outer.RerankAttempted || attempted
		outer.Reranked = reranked
		outer.Fused = fused
	}
	return res, err
}

// sufficiencyLoop is the pure, testable core. `run` executes one firewall-
// applied search round. It returns a SINGLE round's results (never a merge of
// rounds — RRF/rerank scores from different candidate pools are not comparable,
// review-20260623-bd08 finding #3): the first round that meets the predicate,
// else the round with the most high-relevance hits (round 1 wins ties). On a
// non-first-round error it returns the best round so far (finding #6).
func sufficiencyLoop(
	base SearchOptions,
	cfg SufficiencyConfig,
	rerankerActive bool,
	run func(SearchOptions) ([]SearchResult, bool, error),
) ([]SearchResult, bool, error) {
	first, firstReranked, err := run(base)
	if err != nil {
		return nil, false, err // round-1 error == the single-shot error
	}
	// An unreranked round 1 (the rerank degraded) collapses to the single
	// shot: its scores are RRF, not calibrated relevance, so the floor would
	// only drive widening rounds that degrade again.
	if !cfg.Enabled || !rerankerActive || cfg.MaxRounds <= 1 || !firstReranked {
		return truncateResults(first, base.Limit), firstReranked, nil
	}

	best, bestReranked := first, firstReranked
	bestCount := highRelCount(first, cfg.ScoreFloor)
	if bestCount >= cfg.MinHighRel {
		return truncateResults(first, base.Limit), firstReranked, nil
	}

	for round := 2; round <= cfg.MaxRounds; round++ {
		r, reranked, rerr := run(widenOptions(base, round))
		if rerr != nil || !reranked {
			break // return best so far — never a partial/merged set, never an unreranked round
		}
		c := highRelCount(r, cfg.ScoreFloor)
		if c >= cfg.MinHighRel {
			return truncateResults(r, base.Limit), reranked, nil // first sufficient round
		}
		if c > bestCount { // strictly greater only → round 1 wins ties
			best, bestCount, bestReranked = r, c, reranked
		}
	}
	return truncateResults(best, base.Limit), bestReranked, nil
}

// widenOptions grows the candidate pool for round N (N>=2) without touching
// the query string: a larger Limit (capped), nothing else. The caller's scope,
// strict_scope included, is kept: relaxing it handed a strict caller the
// NULL-scoped chunks it had excluded (GitHub #368, design 22 "Every search
// path honours repo_scope and strict_scope").
func widenOptions(base SearchOptions, round int) SearchOptions {
	o := base
	o.widenRound = round
	if o.Limit <= 0 {
		o.Limit = 10
	}
	o.Limit *= round
	if o.Limit > sufficiencyMaxRoundLimit {
		o.Limit = sufficiencyMaxRoundLimit
	}
	return o
}

// highRelCount counts hits at/above the absolute relevance floor.
func highRelCount(results []SearchResult, floor float64) int {
	n := 0
	for _, r := range results {
		if r.Score >= floor {
			n++
		}
	}
	return n
}

// truncateResults clips to the caller's requested limit (results are already
// score-ordered by the reranker, so the top-N retains the high-relevance hits).
func truncateResults(results []SearchResult, limit int) []SearchResult {
	if limit > 0 && len(results) > limit {
		return results[:limit]
	}
	return results
}
