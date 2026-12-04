package postgres

import (
	"context"
	"fmt"
	"strings"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// LLMCallFailureRepository implements persistence.LLMCallFailureRepository
// over llm_call_failures (GitHub #996, migration 269).
type LLMCallFailureRepository struct {
	db persistence.DBTX
}

// NewLLMCallFailureRepository wires the repository.
func NewLLMCallFailureRepository(db persistence.DBTX) *LLMCallFailureRepository {
	return &LLMCallFailureRepository{db: db}
}

// Record inserts one failed call.
func (r *LLMCallFailureRepository) Record(ctx context.Context, executionID, stepID, code string) error {
	if strings.TrimSpace(executionID) == "" || strings.TrimSpace(code) == "" {
		return fmt.Errorf("postgres: llm_call_failures: execution_id and code required")
	}
	_, err := r.db.ExecContext(ctx,
		`INSERT INTO llm_call_failures (id, execution_id, step_id, error_code, recorded_at) VALUES ($1, $2, $3, $4, $5)`,
		persistence.GenerateID("llmf"), executionID, stepID, code, time.Now().UTC())
	if err != nil {
		return fmt.Errorf("postgres: llm_call_failures: insert: %w", err)
	}
	return nil
}

// CountByExecution returns the execution's failures by code.
func (r *LLMCallFailureRepository) CountByExecution(ctx context.Context, executionID string) (map[string]int, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT error_code, COUNT(*) FROM llm_call_failures WHERE execution_id = $1 GROUP BY error_code`, executionID)
	if err != nil {
		return nil, fmt.Errorf("postgres: llm_call_failures: count: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[string]int{}
	for rows.Next() {
		var code string
		var n int
		if err := rows.Scan(&code, &n); err != nil {
			return nil, fmt.Errorf("postgres: llm_call_failures: scan: %w", err)
		}
		out[code] = n
	}
	return out, rows.Err()
}
