package postgres

import (
	"context"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// NewBrokerKeyScheduleRepository builds the repository over db (GitHub #1155).
func NewBrokerKeyScheduleRepository(db DBTX) persistence.BrokerKeyScheduleRepository {
	return persistence.NewSQLBrokerKeyScheduleRepository(db, func(t time.Time) any { return t.UTC() },
		func(ctx context.Context, q persistence.DBTX, id string) error {
			_, err := q.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext('broker_key_schedules:' || api_key_id))
				FROM broker_key_schedules WHERE id = $1`, id)
			return err
		})
}
