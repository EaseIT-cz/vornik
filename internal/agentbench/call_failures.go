package agentbench

import (
	"context"
	"fmt"
)

// upstreamCallCodes are the failed-call codes that mean the endpoint, not
// the model, failed (GitHub #996, agent-quality benchmark design §12.46.6):
// a rate limit, the proxy's catch-all provider error, and an open circuit,
// which follows repeated upstream failures. A measured run with any of them
// is re-run as a named fault.
var upstreamCallCodes = map[string]bool{
	"UPSTREAM_RATE_LIMITED": true,
	"PROVIDER_ERROR":        true,
	"MODEL_UNHEALTHY":       true,
}

// ClassifyCallFailures splits a run's failed-call counts into upstream codes
// and the rest (CONTEXT_OVERFLOW, ROUTE_OVERFLOW, and any code this build
// does not know, which is reported rather than dropped). Empty input gives
// nil maps, so a clean run journals neither field.
func ClassifyCallFailures(counts map[string]int) (upstream, other map[string]int) {
	for code, n := range counts {
		if n <= 0 {
			continue
		}
		if upstreamCallCodes[code] {
			if upstream == nil {
				upstream = map[string]int{}
			}
			upstream[code] += n
			continue
		}
		if other == nil {
			other = map[string]int{}
		}
		other[code] += n
	}
	return upstream, other
}

// CallFailures counts the failed model calls of the given executions by code,
// from the chat proxy's llm_call_failures record. A database without the
// table (a bench daemon older than the record) is an error, so the caller
// records the run as not examined rather than as having no failures.
func (s *SQLTraceStore) CallFailures(ctx context.Context, executionIDs []string) (map[string]int, error) {
	if s == nil || s.DB == nil {
		return nil, fmt.Errorf("trace store has no database")
	}
	out := map[string]int{}
	for _, execID := range executionIDs {
		rows, err := s.DB.QueryContext(ctx, fmt.Sprintf(
			`SELECT error_code, COUNT(*) FROM llm_call_failures WHERE execution_id = %s GROUP BY error_code`,
			s.Dialect.arg(1)), execID)
		if err != nil {
			return nil, fmt.Errorf("read call failures for %s: %w", execID, err)
		}
		for rows.Next() {
			var code string
			var n int
			if err := rows.Scan(&code, &n); err != nil {
				_ = rows.Close()
				return nil, fmt.Errorf("scan call failure: %w", err)
			}
			out[code] += n
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, err
		}
		_ = rows.Close()
	}
	return out, nil
}
