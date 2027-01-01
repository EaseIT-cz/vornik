package postgres

import (
	"context"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// NewWorkflowPreviewRepository builds the repository over db (GitHub #992).
func NewWorkflowPreviewRepository(db DBTX) persistence.WorkflowPreviewRepository {
	return persistence.NewSQLWorkflowPreviewRepository(db, func(t time.Time) any { return t.UTC() },
		func(ctx context.Context, q persistence.DBTX, namespace string) error {
			_, err := q.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext('agent_workflow_previews:' || $1::text))`, namespace)
			return err
		})
}
