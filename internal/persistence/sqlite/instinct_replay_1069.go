package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// Replay-verified lessons (#1069 §2.1, §2.2 step 6; claim: review eba3).

var (
	_ persistence.InstinctReplayRepository  = (*InstinctReplayRepository)(nil)
	_ persistence.ExecutionBaseCommitSetter = (*ExecutionRepository)(nil)
)

// SetBaseCommit records the commit an execution's worktree started at.
func (r *ExecutionRepository) SetBaseCommit(ctx context.Context, executionID, commit string) error {
	_, err := r.db.ExecContext(ctx, `UPDATE executions SET base_commit = ? WHERE id = ?`, commit, executionID)
	return err
}

// InstinctReplayRepository stores lesson judgments.
type InstinctReplayRepository struct {
	db DBTX
}

// NewInstinctReplayRepository returns the repository.
func NewInstinctReplayRepository(db DBTX) *InstinctReplayRepository {
	return &InstinctReplayRepository{db: db}
}

func runsJSON(runs []persistence.InstinctReplayRun) (string, error) {
	if runs == nil {
		return "[]", nil
	}
	b, err := json.Marshal(runs)
	return string(b), err
}

// Claim inserts a pending judgment; ok is false when the lesson has one.
func (r *InstinctReplayRepository) Claim(ctx context.Context, j *persistence.InstinctReplay) (bool, error) {
	runs, err := runsJSON(j.Runs)
	if err != nil {
		return false, err
	}
	claimed := persistence.InstinctReplayClaimTime()
	res, err := r.db.ExecContext(ctx, `INSERT INTO instinct_replays
		(instinct_id, project_id, source_task_id, source_execution_id, source_step_id, base_commit, runs, decision, claimed_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (instinct_id) DO NOTHING`,
		j.InstinctID, j.ProjectID, j.SourceTaskID, j.SourceExecutionID, j.SourceStepID, j.BaseCommit, runs, persistence.InstinctReplayPending, sqliteTime(claimed))
	if err != nil {
		return false, fmt.Errorf("claim instinct replay %s: %w", j.InstinctID, err)
	}
	n, err := res.RowsAffected()
	if err != nil || n != 1 {
		return false, err
	}
	j.ClaimedAt = claimed
	return true, nil
}

// SaveRuns records the replays started so far and renews the held claim.
func (r *InstinctReplayRepository) SaveRuns(ctx context.Context, j *persistence.InstinctReplay) error {
	js, err := runsJSON(j.Runs)
	if err != nil {
		return err
	}
	claimed := persistence.InstinctReplayClaimTime()
	res, err := r.db.ExecContext(ctx, `UPDATE instinct_replays SET runs = ?, claimed_at = ?
		WHERE instinct_id = ? AND decision = ? AND claimed_at = ?`,
		js, sqliteTime(claimed), j.InstinctID, persistence.InstinctReplayPending, sqliteTime(j.ClaimedAt))
	if err := heldClaim("save", j.InstinctID, res, err); err != nil {
		return err
	}
	j.ClaimedAt = claimed
	return nil
}

// heldClaim turns an update made under a claim into its error: no row means
// the claim is no longer this holder's.
func heldClaim(op, id string, res sql.Result, err error) error {
	if err == nil {
		var n int64
		if n, err = res.RowsAffected(); err == nil && n != 1 {
			err = persistence.ErrInstinctReplayClaimLost
		}
	}
	if err != nil {
		return fmt.Errorf("%s instinct replay %s: %w", op, id, err)
	}
	return nil
}

// Finish records a pending judgment's runs and decision.
func (r *InstinctReplayRepository) Finish(ctx context.Context, j *persistence.InstinctReplay) error {
	js, err := runsJSON(j.Runs)
	if err != nil {
		return err
	}
	res, err := r.db.ExecContext(ctx, `UPDATE instinct_replays SET runs = ?, decision = ?, decided_at = ?
		WHERE instinct_id = ? AND decision = ? AND claimed_at = ?`,
		js, j.Decision, sqliteTime(j.DecidedAt), j.InstinctID, persistence.InstinctReplayPending, sqliteTime(j.ClaimedAt))
	return heldClaim("finish", j.InstinctID, res, err)
}

// Pending lists a project's pending judgments, oldest claim first.
func (r *InstinctReplayRepository) Pending(ctx context.Context, projectID string, staleBefore time.Time) ([]*persistence.InstinctReplay, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT instinct_id, project_id, source_task_id, source_execution_id, source_step_id, base_commit, runs
		FROM instinct_replays WHERE project_id = ? AND decision = ? AND (claimed_at IS NULL OR claimed_at < ?)
		ORDER BY claimed_at, instinct_id`,
		projectID, persistence.InstinctReplayPending, sqliteTime(staleBefore))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []*persistence.InstinctReplay
	for rows.Next() {
		j := &persistence.InstinctReplay{Decision: persistence.InstinctReplayPending}
		var runs string
		if err := rows.Scan(&j.InstinctID, &j.ProjectID, &j.SourceTaskID, &j.SourceExecutionID, &j.SourceStepID, &j.BaseCommit, &runs); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(runs), &j.Runs); err != nil {
			return nil, fmt.Errorf("instinct replay %s runs: %w", j.InstinctID, err)
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// Reclaim renews an abandoned pending claim; only one caller wins.
func (r *InstinctReplayRepository) Reclaim(ctx context.Context, j *persistence.InstinctReplay, staleBefore time.Time) (bool, error) {
	claimed := persistence.InstinctReplayClaimTime()
	res, err := r.db.ExecContext(ctx, `UPDATE instinct_replays SET claimed_at = ?
		WHERE instinct_id = ? AND decision = ? AND (claimed_at IS NULL OR claimed_at < ?)`,
		sqliteTime(claimed), j.InstinctID, persistence.InstinctReplayPending, sqliteTime(staleBefore))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil || n != 1 {
		return false, err
	}
	j.ClaimedAt = claimed
	return true, nil
}

// Judged reports whether a lesson has a judgment, pending or decided.
func (r *InstinctReplayRepository) Judged(ctx context.Context, instinctID string) (bool, error) {
	var one int
	err := r.db.QueryRowContext(ctx, `SELECT 1 FROM instinct_replays WHERE instinct_id = ?`, instinctID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// Admitted returns the ids of a project's admitted lessons.
func (r *InstinctReplayRepository) Admitted(ctx context.Context, projectID string) (map[string]bool, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT instinct_id FROM instinct_replays WHERE project_id = ? AND decision = ?`,
		projectID, persistence.InstinctReplayAdmitted)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

// BaseCommit returns the commit an execution's worktree started at.
func (r *InstinctReplayRepository) BaseCommit(ctx context.Context, executionID string) (string, error) {
	var c sql.NullString
	err := r.db.QueryRowContext(ctx, `SELECT base_commit FROM executions WHERE id = ?`, executionID).Scan(&c)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return c.String, nil
}
