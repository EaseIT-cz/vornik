package persistence

import "context"

// LLMCallFailureRepository stores one row per failed model call of an
// execution: its code and step, never the provider's text (GitHub #996,
// agent-quality benchmark design §12.46.6). The chat proxy writes it for
// every internal agent call, with no opt-in; the agent benchmark counts it
// per run to tell an upstream outage from the model's own failure.
type LLMCallFailureRepository interface {
	// Record inserts one failure. executionID and code are required; stepID
	// may be empty when the agent sent no step header.
	Record(ctx context.Context, executionID, stepID, code string) error
	// CountByExecution returns the execution's failures by code: an empty,
	// non-nil map when it has none.
	CountByExecution(ctx context.Context, executionID string) (map[string]int, error)
}
