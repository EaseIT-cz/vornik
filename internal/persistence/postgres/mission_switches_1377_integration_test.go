//go:build integration

package postgres

import (
	"context"
	"testing"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #1377: Postgres migration 298, down and up again over an existing
// mission, in a transaction that is not kept. The SQLite half is
// TestMigration298_ExistingMissionsSendOnlyWhatNeedsYou.
func TestIntegrationMigration298_ExistingMissionsSendOnlyWhatNeedsYou(t *testing.T) {
	ctx := context.Background()
	db := newIntegrationDB(t)
	if err := db.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	exec := func(q string) {
		t.Helper()
		if _, err := tx.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	var m298 persistence.Migration
	for _, m := range persistence.DefaultMigrations {
		if m.Version == 298 {
			m298 = m
		}
	}
	exec(m298.Down)
	exec(`INSERT INTO missions (id, project_id, charter, status, daily_token_limit, created_by, created_at, updated_at, report_mode)
		VALUES ('m298', 'p', 'x', 'ACTIVE', 1, 'user:u1', now(), now(), 'each')`)
	exec(m298.Up)
	var reports, notice string
	var needs, jobs, status bool
	if err := tx.QueryRowContext(ctx, `SELECT report_mode, notify_needs, notify_jobs, notify_status, notice_type FROM missions WHERE id = 'm298'`).
		Scan(&reports, &needs, &jobs, &status, &notice); err != nil {
		t.Fatal(err)
	}
	if reports != "none" || !needs || jobs || status || notice != "needs" {
		t.Fatalf("reports %s, needs %t, jobs %t, status %t, notice %s", reports, needs, jobs, status, notice)
	}
}
