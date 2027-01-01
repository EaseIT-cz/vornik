package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// StepPromptRepository implements persistence.StepPromptRepository over
// step_prompts (migration 175 parity in schema.go).
type StepPromptRepository struct {
	db *sql.DB
}

// NewStepPromptRepository wires the repository.
func NewStepPromptRepository(db *sql.DB) *StepPromptRepository {
	return &StepPromptRepository{db: db}
}

// Save stores a part under the sha256 of its bytes; a second Save of the
// same bytes returns the same hash and renews an old created_at.
func (r *StepPromptRepository) Save(ctx context.Context, part persistence.StepPromptPart, body string) (string, error) {
	if r == nil || r.db == nil {
		return "", fmt.Errorf("sqlite: step_prompts: no database handle")
	}
	if part == "" {
		return "", fmt.Errorf("sqlite: step_prompts: part required")
	}
	hash := persistence.HashStepPrompt(body)
	now := time.Now()
	_, err := r.db.ExecContext(ctx, persistence.SaveTextSQL("step_prompts", "part", "body", "bytes"),
		hash, string(part), body, len(body), sqliteTime(now), sqliteTime(now.Add(-persistence.StepPromptRenewAfter)))
	if err != nil {
		return "", fmt.Errorf("sqlite: step_prompts save: %w", err)
	}
	return hash, nil
}

// Get fetches one part by hash.
func (r *StepPromptRepository) Get(ctx context.Context, hash string) (*persistence.StepPrompt, error) {
	if r == nil || r.db == nil {
		return nil, fmt.Errorf("sqlite: step_prompts: no database handle")
	}
	var p persistence.StepPrompt
	var part string
	err := r.db.QueryRowContext(ctx, `SELECT hash, part, body FROM step_prompts WHERE hash = ?`, hash).
		Scan(&p.Hash, &part, &p.Body)
	if err == sql.ErrNoRows {
		return nil, persistence.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("sqlite: step_prompts get: %w", err)
	}
	p.Part = persistence.StepPromptPart(part)
	return &p, nil
}

var _ persistence.StepPromptRepository = (*StepPromptRepository)(nil)
