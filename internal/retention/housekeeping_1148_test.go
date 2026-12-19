package retention

import (
	"context"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
)

// GitHub #1148 (found at review in the 2026.12.4 release prep, observed on a
// default install): with retention.enabled off no sweep ran, so the #1127
// push targets kept their bearer tokens and companion_events grew without
// bound. SweepHousekeeping runs the fixed-grace sweeps alone; the
// policy-driven ones (here execution_ratings) stay with retention.enabled.
// Design: tool-audit retention-floor design, amendment 2026-12-17.
func TestSweepHousekeeping_PrunesFixedGraceOnly_1148(t *testing.T) {
	db := sqlitetest.Open(t, ":memory:").DB
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	old := persistence.SQLiteTime(now.AddDate(0, 0, -1000))
	ctx := context.Background()
	for _, q := range []string{
		`INSERT INTO a2a_push_configs (task_id, url, token, created_at) VALUES ('gone-task', 'https://x', 'bearer', $1)`,
		`INSERT INTO companion_events (kind, subject_id, state, created_at) VALUES ('run', 's', 'done', $1)`,
		`INSERT INTO execution_ratings (execution_id, rater_id, verdict, created_at, updated_at) VALUES ('e', 'r', 'up', $1, $1)`,
	} {
		_, err := db.ExecContext(ctx, q, old)
		require.NoError(t, err, q)
	}
	s := New(db, zerolog.Nop(), WithClock(func() time.Time { return now }))

	counts, err := s.SweepHousekeeping(ctx)
	require.NoError(t, err)
	assert.Equal(t, 1, counts.A2APushConfigs, "a settled push target and its token go")
	assert.Equal(t, 1, counts.CompanionEvents, "an event past its 7-day grace goes")
	assert.Zero(t, counts.ExecutionRatings, "a policy-driven sweep does not run")

	for table, want := range map[string]int{"a2a_push_configs": 0, "companion_events": 0, "execution_ratings": 1} {
		var n int
		require.NoError(t, db.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+table).Scan(&n))
		assert.Equal(t, want, n, table)
	}
}
