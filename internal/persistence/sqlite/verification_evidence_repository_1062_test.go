package sqlite_test

import (
	"context"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/repotest"
	"vornik.io/vornik/internal/persistence/sqlite"
)

// sqliteVerificationSeeder writes the rows the verification evidence suite
// reads, in the one SQLite time layout (persistence.SQLiteTime), so string
// order is time order (GitHub #1062).
type sqliteVerificationSeeder struct{ db *sqlite.DB }

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func (s sqliteVerificationSeeder) SeedTask(ctx context.Context, id, projectID, workflowID string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO tasks (id, project_id, workflow_id, status, created_at, updated_at)
		VALUES (?, ?, ?, 'COMPLETED', ?, ?)`, id, projectID, nullable(workflowID), persistence.SQLiteTime(at), persistence.SQLiteTime(at))
	return err
}

func (s sqliteVerificationSeeder) SeedExecution(ctx context.Context, id, taskID, projectID, workflowID string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO executions (id, task_id, project_id, workflow_id, workflow_revision, status, created_at, updated_at)
		VALUES (?, ?, ?, ?, '1', 'COMPLETED', ?, ?)`, id, taskID, projectID, workflowID, persistence.SQLiteTime(at), persistence.SQLiteTime(at))
	return err
}

func (s sqliteVerificationSeeder) SeedJudgeVerdict(ctx context.Context, id, taskID, projectID, role, verdict string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO task_judge_verdicts (id, project_id, task_id, role, model, verdict, recorded_at)
		VALUES (?, ?, ?, ?, 'm', ?, ?)`, id, projectID, taskID, role, verdict, persistence.SQLiteTime(at))
	return err
}

func (s sqliteVerificationSeeder) SeedTestVerdict(ctx context.Context, id, executionID, taskID, projectID, workflowID, verdict string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO execution_step_outcomes (id, project_id, task_id, execution_id, step_id, role, outcome, recorded_at, test_verdict, workflow_id)
		VALUES (?, ?, ?, ?, 'test', 'tester', 'ok', ?, ?, ?)`, id, projectID, taskID, executionID, persistence.SQLiteTime(at), verdict, workflowID)
	return err
}

func (s sqliteVerificationSeeder) SeedRating(ctx context.Context, executionID, raterID, verdict string, created, updated time.Time) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO execution_ratings (execution_id, rater_id, verdict, reason, created_at, updated_at)
		VALUES (?, ?, ?, '', ?, ?)`, executionID, raterID, verdict, persistence.SQLiteTime(created), persistence.SQLiteTime(updated))
	return err
}

// The SQLite half of the shared verification-evidence contract (#1062). The
// Postgres half runs the identical suite under -tags=integration.
func TestVerificationEvidenceRepository_SQLite_1062(t *testing.T) {
	db := newTestDB(t)
	repotest.RunVerificationEvidenceSuite(t, sqlite.NewVerificationEvidenceRepository(db), sqliteVerificationSeeder{db: db})
}
