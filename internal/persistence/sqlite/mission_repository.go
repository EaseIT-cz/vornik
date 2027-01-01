package sqlite

import (
	"time"

	"vornik.io/vornik/internal/persistence"
)

// NewMissionRepository builds the mission repository over db (GitHub #1230).
func NewMissionRepository(db DBTX) persistence.MissionRepository {
	return persistence.NewSQLMissionRepository(db, func(t time.Time) any { return sqliteTime(t) },
		func(x DBTX) persistence.AdminAuditRepository { return NewAdminAuditRepository(x) })
}
