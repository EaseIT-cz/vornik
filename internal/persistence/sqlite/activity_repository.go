package sqlite

import (
	"time"

	"vornik.io/vornik/internal/persistence"
)

// NewActivityRepository builds the reader of recent activity (GitHub #250).
func NewActivityRepository(db DBTX) *persistence.ActivityRepository {
	return persistence.NewActivityRepository(db, func(t time.Time) any { return sqliteTime(t) }, false)
}
