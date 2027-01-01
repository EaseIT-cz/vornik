package sqlite

import (
	"context"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// brokerKeyScheduleRepository is the shared repository with a Stop that a power
// loss cannot undo (GitHub #1155, #1349).
type brokerKeyScheduleRepository struct {
	persistence.BrokerKeyScheduleRepository
	db DBTX
}

// NewBrokerKeyScheduleRepository builds the repository over db (GitHub #1155).
func NewBrokerKeyScheduleRepository(db DBTX) persistence.BrokerKeyScheduleRepository {
	return &brokerKeyScheduleRepository{db: db,
		BrokerKeyScheduleRepository: persistence.NewSQLBrokerKeyScheduleRepository(db, func(t time.Time) any { return sqliteTime(t) }, nil)}
}

// Stop implements persistence.BrokerKeyScheduleRepository.
func (r *brokerKeyScheduleRepository) Stop(ctx context.Context, id, by string, now time.Time) (bool, error) {
	stopped, err := r.BrokerKeyScheduleRepository.Stop(ctx, id, by, now)
	return stopped, flushed(ctx, r.db, err)
}
