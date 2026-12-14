//go:build integration

package postgres

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence/repotest"
)

// pgVerificationSeeder writes the rows the verification evidence suite reads
// (GitHub #1062). Every id is unique to the run, so the persistent integration
// database needs no ON CONFLICT here.
type pgVerificationSeeder struct{ db *sql.DB }

func pgNullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func (s pgVerificationSeeder) SeedTask(ctx context.Context, id, projectID, workflowID string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO tasks (id, project_id, workflow_id, status, created_at, updated_at)
		VALUES ($1, $2, $3, 'COMPLETED', $4, $4)`, id, projectID, pgNullable(workflowID), at)
	return err
}

func (s pgVerificationSeeder) SeedExecution(ctx context.Context, id, taskID, projectID, workflowID string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO executions (id, task_id, project_id, workflow_id, workflow_revision, status, created_at, updated_at)
		VALUES ($1, $2, $3, $4, '1', 'COMPLETED', $5, $5)`, id, taskID, projectID, workflowID, at)
	return err
}

func (s pgVerificationSeeder) SeedJudgeVerdict(ctx context.Context, id, taskID, projectID, role, verdict string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO task_judge_verdicts (id, project_id, task_id, role, model, verdict, recorded_at)
		VALUES ($1, $2, $3, $4, 'm', $5, $6)`, id, projectID, taskID, role, verdict, at)
	return err
}

func (s pgVerificationSeeder) SeedTestVerdict(ctx context.Context, id, executionID, taskID, projectID, workflowID, verdict string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO execution_step_outcomes (id, project_id, task_id, execution_id, step_id, role, outcome, recorded_at, test_verdict, workflow_id)
		VALUES ($1, $2, $3, $4, 'test', 'tester', 'ok', $5, $6, $7)`, id, projectID, taskID, executionID, at, verdict, workflowID)
	return err
}

func (s pgVerificationSeeder) SeedRating(ctx context.Context, executionID, raterID, verdict string, created, updated time.Time) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO execution_ratings (execution_id, rater_id, verdict, reason, created_at, updated_at)
		VALUES ($1, $2, $3, '', $4, $5)`, executionID, raterID, verdict, created, updated)
	return err
}

// TestVerificationEvidenceRepository_PostgresContract_1062 runs the suite the
// SQLite side runs: the shared queries must pick the same row on both.
func TestVerificationEvidenceRepository_PostgresContract_1062(t *testing.T) {
	db := newIntegrationDB(t)
	repotest.RunVerificationEvidenceSuite(t, NewVerificationEvidenceRepository(db.DB), pgVerificationSeeder{db: db.DB})
}
