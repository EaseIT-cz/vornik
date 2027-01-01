package sqlite

import (
	"time"

	"vornik.io/vornik/internal/persistence"
)

// NewWorkflowPreviewRepository builds the repository over db (GitHub #992).
func NewWorkflowPreviewRepository(db DBTX) persistence.WorkflowPreviewRepository {
	return persistence.NewSQLWorkflowPreviewRepository(db, func(t time.Time) any { return sqliteTime(t) }, nil)
}
