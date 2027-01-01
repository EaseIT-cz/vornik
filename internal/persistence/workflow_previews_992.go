package persistence

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Previews of workflows that wait for approval (GitHub #992; agent-administered
// design part 09, correction 2026-12-25). A row says who started one, when, how
// it ended and what it cost. What it read and answered is never stored.

// States of a WorkflowPreview.
const (
	WorkflowPreviewRunning   = "running"
	WorkflowPreviewCompleted = "completed"
	WorkflowPreviewStopped   = "stopped" // by a limit, a decision or a shutdown
	WorkflowPreviewFailed    = "failed"
)

// WorkflowPreview is one preview run.
type WorkflowPreview struct {
	ID             string
	RequestID      string // the approval request; at most one preview each
	RenderedSHA256 string // of the request as the person saw it
	Namespace      string
	ProjectID      string
	WorkflowID     string
	DeviceID       string // who started it
	State          string
	CostUSD        float64
	StartedAt      time.Time
	FinishedAt     *time.Time
}

// Refusals of Start. Nothing was written.
var (
	ErrWorkflowPreviewExists  = errors.New("persistence: this request already had its preview")
	ErrWorkflowPreviewRunning = errors.New("persistence: a preview of this namespace is running")
	ErrWorkflowPreviewLimit   = errors.New("persistence: the namespace used its previews of the last 24 hours")
)

const (
	// WorkflowPreviewStale is after how long a row that still says running is
	// a preview whose daemon stopped: longer than any preview may run.
	WorkflowPreviewStale = 15 * time.Minute
	workflowPreviewDay   = 24 * time.Hour
	workflowPreviewKept  = 90 * 24 * time.Hour
)

// WorkflowPreviewRepository persists them.
type WorkflowPreviewRepository interface {
	// Start records a running preview at p.StartedAt, or returns one of the
	// refusals above. Every start counts against maxPerDay, however it ends.
	Start(ctx context.Context, p WorkflowPreview, maxPerDay int) error
	// Finish ends a running preview; a finished one is left as it is.
	Finish(ctx context.Context, id, state string, costUSD float64, now time.Time) error
	// Get returns ErrNotFound for an ID this database does not hold.
	Get(ctx context.Context, id string) (*WorkflowPreview, error)
	// GetByRequest returns ErrNotFound when the request had no preview.
	GetByRequest(ctx context.Context, requestID string) (*WorkflowPreview, error)
}

// SQLWorkflowPreviewRepository is the one implementation for both drivers.
type SQLWorkflowPreviewRepository struct {
	db DBTX
	at func(time.Time) any
	// lockNamespace serialises the starts of one namespace, so two cannot both
	// count themselves under a limit. nil on SQLite, where the transaction's
	// first write takes the only writer lock.
	lockNamespace func(ctx context.Context, q DBTX, namespace string) error
}

var _ WorkflowPreviewRepository = (*SQLWorkflowPreviewRepository)(nil)

// NewSQLWorkflowPreviewRepository builds the repository; at turns a time into
// the driver's argument.
func NewSQLWorkflowPreviewRepository(db DBTX, at func(time.Time) any, lockNamespace func(context.Context, DBTX, string) error) *SQLWorkflowPreviewRepository {
	return &SQLWorkflowPreviewRepository{db: db, at: at, lockNamespace: lockNamespace}
}

// Start implements WorkflowPreviewRepository. It writes first and counts after:
// a refusal rolls the transaction back.
func (r *SQLWorkflowPreviewRepository) Start(ctx context.Context, p WorkflowPreview, maxPerDay int) error {
	return RunInTx(ctx, r.db, func(q DBTX) error {
		if r.lockNamespace != nil {
			if err := r.lockNamespace(ctx, q, p.Namespace); err != nil {
				return err
			}
		}
		if _, err := q.ExecContext(ctx, `DELETE FROM agent_workflow_previews WHERE namespace = $1 AND started_at < $2`,
			p.Namespace, r.at(p.StartedAt.Add(-workflowPreviewKept))); err != nil {
			return err
		}
		res, err := q.ExecContext(ctx, `INSERT INTO agent_workflow_previews
			(id, request_id, rendered_sha256, namespace, project_id, workflow_id, device_id, state, started_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, 'running', $8) ON CONFLICT (request_id) DO NOTHING`,
			p.ID, p.RequestID, p.RenderedSHA256, p.Namespace, p.ProjectID, p.WorkflowID, p.DeviceID, r.at(p.StartedAt))
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			return ErrWorkflowPreviewExists
		}
		var running, today int
		if err := q.QueryRowContext(ctx, `SELECT
				COALESCE(SUM(CASE WHEN state = 'running' AND started_at > $1 THEN 1 ELSE 0 END), 0), COUNT(*)
			FROM agent_workflow_previews WHERE namespace = $2 AND started_at > $3`,
			r.at(p.StartedAt.Add(-WorkflowPreviewStale)), p.Namespace, r.at(p.StartedAt.Add(-workflowPreviewDay))).Scan(&running, &today); err != nil {
			return err
		}
		if running > 1 {
			return ErrWorkflowPreviewRunning
		}
		if today > maxPerDay {
			return ErrWorkflowPreviewLimit
		}
		return nil
	})
}

// Finish implements WorkflowPreviewRepository.
func (r *SQLWorkflowPreviewRepository) Finish(ctx context.Context, id, state string, costUSD float64, now time.Time) error {
	_, err := r.db.ExecContext(ctx, `UPDATE agent_workflow_previews SET state = $1, cost_usd = $2, finished_at = $3
		WHERE id = $4 AND state = 'running'`, state, costUSD, r.at(now), id)
	return err
}

// Get implements WorkflowPreviewRepository.
func (r *SQLWorkflowPreviewRepository) Get(ctx context.Context, id string) (*WorkflowPreview, error) {
	return r.get(ctx, "id", id)
}

// GetByRequest implements WorkflowPreviewRepository.
func (r *SQLWorkflowPreviewRepository) GetByRequest(ctx context.Context, requestID string) (*WorkflowPreview, error) {
	return r.get(ctx, "request_id", requestID)
}

func (r *SQLWorkflowPreviewRepository) get(ctx context.Context, column, value string) (*WorkflowPreview, error) {
	var p WorkflowPreview
	var started, finished missionTime
	err := r.db.QueryRowContext(ctx, `SELECT id, request_id, rendered_sha256, namespace, project_id, workflow_id, device_id,
			state, cost_usd, started_at, finished_at FROM agent_workflow_previews WHERE `+column+` = $1`, value).
		Scan(&p.ID, &p.RequestID, &p.RenderedSHA256, &p.Namespace, &p.ProjectID, &p.WorkflowID, &p.DeviceID,
			&p.State, &p.CostUSD, &started, &finished)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	p.StartedAt, p.FinishedAt = started.value(), finished.t
	return &p, nil
}
