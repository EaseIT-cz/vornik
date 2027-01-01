//go:build integration

package postgres

import (
	"context"
	"testing"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #1232: Postgres migration 286 removes typed model keys from existing
// setup session rows and nothing else. The SQLite half is
// TestMigrate1232_RemovesKeysFromSetupSessions.
func TestIntegrationMigration286_RemovesKeysFromSetupSessions(t *testing.T) {
	ctx := context.Background()
	db := newIntegrationDB(t)
	if err := db.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	var up string
	for _, m := range persistence.DefaultMigrations {
		if m.Version == 286 {
			up = m.Up
		}
	}
	clear := func() {
		if _, err := db.ExecContext(ctx, `DELETE FROM installation_onboarding_sessions WHERE id LIKE 'm286-%'`); err != nil {
			t.Fatal(err)
		}
	}
	clear()
	t.Cleanup(clear)
	rows := map[string][2]any{
		"m286-chat":   {`{"endpoint":"http://m","api_key":"k-1232"}`, `{"endpoint": "http://m"}`},
		"m286-memory": {`{"enabled":true,"embedding_api_key":"k-1232"}`, `{"enabled": true}`},
		"m286-blank":  {`{"endpoint":"http://m","api_key":""}`, `{"endpoint": "http://m"}`},
		"m286-nullk":  {`{"endpoint":"http://m","api_key":null}`, `{"endpoint": "http://m"}`},
		"m286-other":  {`[1]`, `[1]`},
		"m286-null":   {nil, nil},
	}
	for id, r := range rows {
		if _, err := db.ExecContext(ctx, `INSERT INTO installation_onboarding_sessions (id, operator_id, current_step, selected_use_case, transcript, proposed_config)
			VALUES ($1, 'op', 'complete', 'generic-assistant', '[]', $2)`, id, r[0]); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if _, err := db.ExecContext(ctx, up); err != nil {
			t.Fatalf("migration 286 Up: %v", err)
		}
	}
	for id, r := range rows {
		var got *string
		if err := db.QueryRowContext(ctx, `SELECT proposed_config::text FROM installation_onboarding_sessions WHERE id = $1`, id).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if (got == nil) != (r[1] == nil) || (got != nil && *got != r[1]) {
			t.Errorf("%s: %v, want %v", id, got, r[1])
		}
	}
}
