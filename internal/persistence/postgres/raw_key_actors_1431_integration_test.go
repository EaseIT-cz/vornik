//go:build integration

package postgres

import (
	"context"
	"fmt"
	"testing"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/repotest"
)

// GitHub #1431: migration 301 removes the API keys, and parts of them, that
// older versions stored as the name of who acted, and keeps every value that
// holds none. The SQLite half is TestMigrate1431_RemovesKeysFromRecords.
func TestIntegrationMigration301_RemovesKeysFromRecords(t *testing.T) {
	ctx := context.Background()
	db := newIntegrationDB(t)
	if err := db.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	var up string
	for _, m := range persistence.DefaultMigrations {
		if m.Version == 301 {
			up = m.Up
		}
	}
	if up == "" {
		t.Fatal("no migration 301")
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	clear := func() {
		exec(`DELETE FROM workflow_proposals WHERE id LIKE 'm301-%'`)
		exec(`DELETE FROM workflow_healing_overrides WHERE project_id LIKE 'm301-%'`)
		exec(`DELETE FROM execution_live_events WHERE execution_id LIKE 'm301-%'`)
	}
	clear()
	t.Cleanup(clear)
	hashed := func(key string) string { return "api_key_sha256:" + config.KeyHashID(key) }
	const akey = "akey_20260601000000_0011223344556677"

	// Proposals and limits stored the key as it was, and a static key can have
	// any form: what is not a value the code writes is a key.
	who := map[string]string{
		"session:usr_1":      "session:usr_1",
		"session:admin":      "session:admin",
		"auth-disabled":      "auth-disabled",
		"unknown":            "unknown",
		"":                   "",
		hashed("old"):        hashed("old"),
		"api_key_id:" + akey: "api_key_id:" + akey,
		"sk-vornik-acme.abcDEF_-0123456789abcdefghijkl": hashed("sk-vornik-acme.abcDEF_-0123456789abcdefghijkl"),
		"sk-admin":      hashed("sk-admin"),
		"correct horse": hashed("correct horse"),
		"adminadminadm": hashed("adminadminadm"),
	}
	by := map[string]string{
		"api_key:sk-swarmd-acme.abc": hashed("sk-swarmd-acme.abc"),
		"api_key:" + akey:            "api_key:" + akey,
		"telegram:42":                "telegram:42",
	}
	id := func(v string) string { return "m301-" + config.KeyHashID(v) }
	for v := range who {
		exec(`INSERT INTO workflow_proposals (id, workflow_id, status, proposal_yaml, motivation, evidence_run_ids, confidence, architect_model, decided_by)
			VALUES ($1, $1, 'rejected', 'y', 'm', '{}', 0.9, 'x', $2)`, id(v), v)
		exec(`INSERT INTO workflow_healing_overrides (project_id, workflow_id, trigger_class, created_by) VALUES ($1, 'w', 'failure_rate_spike', $2)`, id(v), v)
	}
	exec(`INSERT INTO workflow_proposals (id, workflow_id, status, proposal_yaml, motivation, evidence_run_ids, confidence, architect_model)
		VALUES ('m301-open', 'm301-open', 'pending', 'y', 'm', '{}', 0.9, 'x')`)
	for v := range by {
		exec(`INSERT INTO execution_live_events (execution_id, seq, kind, payload) VALUES ($1, 0, 'paused', jsonb_build_object('pause_kind', 'operator', 'by', $2::text))`, id(v), v)
	}

	repotest.RunRawKeyActors1431(t, db.DB, func(n int) string { return fmt.Sprintf("$%d", n) },
		NewCompanionOIDCTrustRepository(db.DB), NewAPIKeyRepository(db.DB),
		func() error { _, err := db.ExecContext(ctx, up); return err })

	check := func(q string, rows map[string]string) {
		t.Helper()
		for v, want := range rows {
			var got string
			if err := db.QueryRowContext(ctx, q, id(v)).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got != want {
				t.Errorf("%s\n%q became %q, want %q", q, v, got, want)
			}
		}
	}
	check(`SELECT decided_by FROM workflow_proposals WHERE id = $1`, who)
	check(`SELECT created_by FROM workflow_healing_overrides WHERE project_id = $1`, who)
	check(`SELECT payload->>'by' FROM execution_live_events WHERE execution_id = $1 AND payload->>'pause_kind' = 'operator'`, by)
	var open *string
	if err := db.QueryRowContext(ctx, `SELECT decided_by FROM workflow_proposals WHERE id = 'm301-open'`).Scan(&open); err != nil || open != nil {
		t.Errorf("an undecided proposal got a decider: %v %v", open, err)
	}
}
