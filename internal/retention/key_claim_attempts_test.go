package retention

import (
	"context"
	"regexp"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
)

// GitHub #1641: key_claim_attempts rows only count for an hour, but nothing
// pruned them, so every claim attempt (including guesses against a key id
// that does not exist) added a row forever. The global sweep must delete
// rows at or past the window and keep rows inside it, counting deletions
// like the other global tables.
func TestSweepGlobal_PruneKeyClaimAttemptsPastWindow(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	s := New(db, zerolog.Nop())
	expectGlobalSweepThroughRatings(mock)
	mock.ExpectQuery(regexp.QuoteMeta("SELECT to_regclass('public.config_apply_journal')")).
		WillReturnRows(sqlmock.NewRows([]string{"present"}).AddRow(false))
	mock.ExpectQuery(regexp.QuoteMeta("SELECT to_regclass('public.blackbox_trace_cache')")).
		WillReturnRows(sqlmock.NewRows([]string{"present"}).AddRow(false))
	mock.ExpectQuery(regexp.QuoteMeta("SELECT to_regclass('public.project_gists')")).
		WillReturnRows(sqlmock.NewRows([]string{"present"}).AddRow(false))
	expectOAuthTablesAbsentButClaimsPresent(mock)
	want := time.Now().UTC().Add(-time.Hour)
	mock.ExpectExec(regexp.QuoteMeta("DELETE FROM key_claim_attempts WHERE attempted_at <= $1")).
		WithArgs(withinOf{want: want, tolerance: time.Minute}).
		WillReturnResult(sqlmock.NewResult(0, 3))
	mock.ExpectQuery(regexp.QuoteMeta("SELECT to_regclass('public.channel_sessions')")).
		WillReturnRows(sqlmock.NewRows([]string{"present"}).AddRow(false))

	counts, err := s.SweepGlobal(context.Background(), GlobalPolicy{})
	require.NoError(t, err)
	assert.Equal(t, 3, counts.KeyClaimAttempts)
	require.NoError(t, mock.ExpectationsWereMet())
}

// expectOAuthTablesAbsentButClaimsPresent queues the post-gists sweeps with
// key_claim_attempts present and every other table absent.
func expectOAuthTablesAbsentButClaimsPresent(mock sqlmock.Sqlmock) {
	for _, table := range []string{"chat_memory_write_audit", "companion_oauth_codes", "companion_oauth_device_codes", "companion_oauth_tokens", "companion_oauth_clients", "companion_oauth_revoked_families", "companion_call_tickets", "chat_memory_write_confirmations", "a2a_push_configs", "companion_events"} {
		mock.ExpectQuery(regexp.QuoteMeta("SELECT to_regclass('public." + table + "')")).
			WillReturnRows(sqlmock.NewRows([]string{"present"}).AddRow(false))
	}
	mock.ExpectQuery(regexp.QuoteMeta("SELECT to_regclass('public.key_claim_attempts')")).
		WillReturnRows(sqlmock.NewRows([]string{"present"}).AddRow(true))
}

// TestSQLite_PruneKeyClaimAttemptsPastWindow runs the same sweep against a
// real SQLite database: one attempt older than the window goes, one inside
// it stays, and the preview counts without deleting.
func TestSQLite_PruneKeyClaimAttemptsPastWindow(t *testing.T) {
	db := sqlitetest.Open(t, ":memory:").DB
	now := time.Date(2026, 12, 29, 21, 12, 0, 0, time.UTC)
	s := New(db, zerolog.Nop(), WithClock(func() time.Time { return now }))
	ctx := context.Background()
	for _, row := range []struct {
		id, keyID string
		at        time.Time
	}{
		{"old", "akey_guess", now.Add(-2 * time.Hour)},
		{"boundary", "akey_guess", now.Add(-time.Hour)},
		{"fresh", "akey_guess", now.Add(-time.Minute)},
	} {
		_, err := db.ExecContext(ctx,
			`INSERT INTO key_claim_attempts (id, key_id, attempted_at) VALUES ($1, $2, $3)`,
			row.id, row.keyID, persistence.SQLiteTime(row.at))
		require.NoError(t, err)
	}

	preview, err := s.PreviewGlobal(ctx, GlobalPolicy{})
	require.NoError(t, err)
	assert.Equal(t, 2, preview.KeyClaimAttempts, "preview must count old and boundary rows")
	var remaining int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT COUNT(*) FROM key_claim_attempts`).Scan(&remaining))
	assert.Equal(t, 3, remaining, "preview must not delete")

	counts, err := New(db, zerolog.Nop(), WithClock(func() time.Time { return now })).SweepGlobal(ctx, GlobalPolicy{})
	require.NoError(t, err)
	assert.Equal(t, 2, counts.KeyClaimAttempts)
	require.NoError(t, db.QueryRowContext(ctx, `SELECT COUNT(*) FROM key_claim_attempts`).Scan(&remaining))
	assert.Equal(t, 1, remaining, "only the in-window attempt stays")
	var kept string
	require.NoError(t, db.QueryRowContext(ctx, `SELECT id FROM key_claim_attempts`).Scan(&kept))
	assert.Equal(t, "fresh", kept)
}
