package retention

import (
	"context"
	"regexp"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/rs/zerolog"
)

// expectDerivedCopiesAbsent queues the probes of the two derived-copy steps
// (GitHub #394) that close every global sweep, both answering "absent", so a
// sqlmock case about another step stays about that step.
func expectDerivedCopiesAbsent(mock sqlmock.Sqlmock) {
	mock.ExpectQuery(regexp.QuoteMeta("SELECT to_regclass('public.blackbox_trace_cache')")).
		WillReturnRows(sqlmock.NewRows([]string{"present"}).AddRow(false))
	mock.ExpectQuery(regexp.QuoteMeta("SELECT to_regclass('public.project_gists')")).
		WillReturnRows(sqlmock.NewRows([]string{"present"}).AddRow(false))
	expectOAuthTablesAbsent(mock)
}

// expectOAuthTablesAbsent declares the chat memory tables (GitHub #1430) and the
// companion OAuth tables absent: the
// three sweeps run last in runGlobal and always probe their tables (GitHub
// #673 slice 4a), then a2a_push_configs (GitHub #1127) and companion_events
// (GitHub #1115) and channel_sessions (GitHub #1445); these sqlmock cases are not about them.
func expectOAuthTablesAbsent(mock sqlmock.Sqlmock) {
	for _, table := range []string{"chat_memory_write_audit", "companion_oauth_codes", "companion_oauth_device_codes", "companion_oauth_tokens", "companion_oauth_clients", "companion_oauth_revoked_families", "companion_call_tickets", "chat_memory_write_confirmations", "a2a_push_configs", "companion_events"} {
		mock.ExpectQuery(regexp.QuoteMeta("SELECT to_regclass('public." + table + "')")).
			WillReturnRows(sqlmock.NewRows([]string{"present"}).AddRow(false))
	}
	// key_claim_attempts (GitHub #1641) sweeps between companion_events and
	// channel_sessions; absent keeps sqlmock cases about other steps about
	// those steps.
	mock.ExpectQuery(regexp.QuoteMeta("SELECT to_regclass('public.key_claim_attempts')")).
		WillReturnRows(sqlmock.NewRows([]string{"present"}).AddRow(false))
	mock.ExpectQuery(regexp.QuoteMeta("SELECT to_regclass('public.channel_sessions')")).
		WillReturnRows(sqlmock.NewRows([]string{"present"}).AddRow(false))
}

// The derived-copy steps run on their defaults when the policy is zero: zero
// is the default horizon, never "keep forever" (design §8.2.1, §8.2.2).
func TestSweepGlobal_DerivedCopiesZeroMeansTheDefault(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock.New: %v", err)
	}
	defer func() { _ = db.Close() }()
	s := New(db, zerolog.Nop())
	expectGlobalSweepThroughRatings(mock)
	mock.ExpectQuery(regexp.QuoteMeta("SELECT to_regclass('public.config_apply_journal')")).
		WillReturnRows(sqlmock.NewRows([]string{"present"}).AddRow(false))

	now := time.Now().UTC()
	mock.ExpectQuery(regexp.QuoteMeta("SELECT to_regclass('public.blackbox_trace_cache')")).
		WillReturnRows(sqlmock.NewRows([]string{"present"}).AddRow(true))
	mock.ExpectQuery(regexp.QuoteMeta("SELECT COUNT(*) FROM blackbox_trace_cache")).
		WillReturnRows(sqlmock.NewRows([]string{"n"}).AddRow(10))
	mock.ExpectExec(regexp.QuoteMeta("DELETE FROM blackbox_trace_cache WHERE assembled_at < $1")).
		WithArgs(withinOf{want: now.AddDate(0, 0, -DefaultBlackboxTraceCacheDays), tolerance: time.Minute}).
		WillReturnResult(sqlmock.NewResult(0, 3))

	mock.ExpectQuery(regexp.QuoteMeta("SELECT to_regclass('public.project_gists')")).
		WillReturnRows(sqlmock.NewRows([]string{"present"}).AddRow(true))
	mock.ExpectQuery(regexp.QuoteMeta("SELECT COUNT(*) FROM project_gists")).
		WillReturnRows(sqlmock.NewRows([]string{"n"}).AddRow(5))
	gistThreshold := withinOf{want: now.AddDate(0, 0, -DefaultProjectGistsDays), tolerance: time.Minute}
	mock.ExpectExec(regexp.QuoteMeta("UPDATE project_gists")).
		WithArgs(gistThreshold).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(regexp.QuoteMeta("DELETE FROM project_gists WHERE generated_at < $1")).
		WithArgs(gistThreshold).
		WillReturnResult(sqlmock.NewResult(0, 2))

	expectOAuthTablesAbsent(mock)
	g, err := s.SweepGlobal(context.Background(), GlobalPolicy{})
	if err != nil {
		t.Fatalf("SweepGlobal: %v", err)
	}
	if g.BlackboxTraceCache != 3 || g.BlackboxTraceCacheExamined != 10 ||
		g.ProjectGists != 2 || g.ProjectGistNarratives != 1 || g.ProjectGistsExamined != 5 {
		t.Fatalf("counts = %+v", g)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("zero days did not resolve to the default horizons: %v", err)
	}
}
