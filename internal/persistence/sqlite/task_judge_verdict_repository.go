package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// TaskJudgeVerdictRepository persists Phase-3 judge verdicts.
type TaskJudgeVerdictRepository struct {
	db DBTX
}

func NewTaskJudgeVerdictRepository(db DBTX) *TaskJudgeVerdictRepository {
	return &TaskJudgeVerdictRepository{db: db}
}

// Record persists a verdict row; ErrDuplicateKey when the task already
// has one. The schema's task_id UNIQUE is the one enforcer, as Postgres's
// uq_task_judge_verdicts_task is (GitHub #1090); ON CONFLICT DO NOTHING
// turns a lost race into ErrDuplicateKey instead of a raw constraint error.
func (r *TaskJudgeVerdictRepository) Record(ctx context.Context, v *persistence.TaskJudgeVerdict) error {
	if v == nil {
		return fmt.Errorf("nil verdict")
	}
	if v.RecordedAt.IsZero() {
		v.RecordedAt = time.Now().UTC()
	}
	res, err := r.db.ExecContext(ctx, `
		INSERT INTO task_judge_verdicts (
			id, project_id, task_id, role, model, verdict,
			confidence, signals, summary, cost_usd, recorded_at, failure_class
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (task_id) DO NOTHING`,
		v.ID, v.ProjectID, v.TaskID, v.Role, v.Model, v.Verdict,
		v.Confidence, nullableBlob(v.Signals), v.Summary, v.CostUSD, sqliteTime(v.RecordedAt),
		nullableString(v.FailureClass),
	)
	if err != nil {
		return err
	}
	// Zero rows means the task_id conflict only while this statement has
	// one conflict target and no WHERE clause; a change to either must
	// revisit this mapping.
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return persistence.ErrDuplicateKey
	}
	return nil
}

// GetByTask returns the single verdict for a task, ErrNotFound otherwise.
func (r *TaskJudgeVerdictRepository) GetByTask(ctx context.Context, taskID string) (*persistence.TaskJudgeVerdict, error) {
	row := r.db.QueryRowContext(ctx, `
		SELECT id, project_id, task_id, role, model, verdict,
		       confidence, signals, summary, cost_usd, recorded_at, failure_class
		FROM task_judge_verdicts WHERE task_id = ?
		ORDER BY recorded_at DESC LIMIT 1`, taskID)
	return scanJudgeVerdict(row)
}

// ListRecent returns the newest verdicts (capped) for a project,
// or globally when projectID is empty.
// ListRecentSince is ListRecent bounded to recorded_at >= since (E1, audit
// 2026-07-03) so a windowed insight page filters in SQL, not in Go.
func (r *TaskJudgeVerdictRepository) ListRecentSince(ctx context.Context, projectID string, since time.Time, limit int) ([]*persistence.TaskJudgeVerdict, error) {
	if limit <= 0 {
		limit = 50
	}
	var b strings.Builder
	b.WriteString(`
		SELECT id, project_id, task_id, role, model, verdict,
		       confidence, signals, summary, cost_usd, recorded_at, failure_class
		FROM task_judge_verdicts
		WHERE recorded_at >= ?
		  AND ` + persistence.NotReplayTaskSQL("task_judge_verdicts.task_id"))
	args := []any{sqliteTime(since)}
	if projectID != "" {
		b.WriteString(" AND project_id = ?")
		args = append(args, projectID)
	}
	b.WriteString(" ORDER BY recorded_at DESC LIMIT ?")
	args = append(args, limit)

	rows, err := r.db.QueryContext(ctx, b.String(), args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []*persistence.TaskJudgeVerdict
	for rows.Next() {
		v, err := scanJudgeVerdict(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func (r *TaskJudgeVerdictRepository) ListRecent(ctx context.Context, projectID string, limit int) ([]*persistence.TaskJudgeVerdict, error) {
	if limit <= 0 {
		limit = 50
	}
	var (
		rows *sql.Rows
		err  error
	)
	if projectID != "" {
		rows, err = r.db.QueryContext(ctx, `
			SELECT id, project_id, task_id, role, model, verdict,
			       confidence, signals, summary, cost_usd, recorded_at, failure_class
			FROM task_judge_verdicts
			WHERE project_id = ?
			  AND `+persistence.NotReplayTaskSQL("task_judge_verdicts.task_id")+`
			ORDER BY recorded_at DESC
			LIMIT ?`, projectID, limit)
	} else {
		rows, err = r.db.QueryContext(ctx, `
			SELECT id, project_id, task_id, role, model, verdict,
			       confidence, signals, summary, cost_usd, recorded_at, failure_class
			FROM task_judge_verdicts
			WHERE `+persistence.NotReplayTaskSQL("task_judge_verdicts.task_id")+`
			ORDER BY recorded_at DESC
			LIMIT ?`, limit)
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []*persistence.TaskJudgeVerdict
	for rows.Next() {
		v, err := scanJudgeVerdict(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func scanJudgeVerdict(scanner interface{ Scan(dest ...any) error }) (*persistence.TaskJudgeVerdict, error) {
	v := &persistence.TaskJudgeVerdict{}
	var (
		signals      sql.NullString
		failureClass sql.NullString
		recordedAt   sqlTime
	)
	err := scanner.Scan(
		&v.ID, &v.ProjectID, &v.TaskID, &v.Role, &v.Model, &v.Verdict,
		&v.Confidence, &signals, &v.Summary, &v.CostUSD, &recordedAt, &failureClass,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, persistence.ErrNotFound
		}
		return nil, err
	}
	if signals.Valid {
		v.Signals = []byte(signals.String)
	}
	v.RecordedAt = recordedAt.Time
	v.FailureClass = failureClass.String
	return v, nil
}
