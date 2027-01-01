package sqlite_test

import (
	"context"
	"testing"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
)

// GitHub #1232 (found at review, 2026-12-23): existing setup session rows hold
// typed model keys; Migrate removes them and keeps the rest of each row.
func TestMigrate1232_RemovesKeysFromSetupSessions(t *testing.T) {
	ctx := context.Background()
	db := sqlitetest.Memory(t)
	repo := sqlite.NewInstallationOnboardingSessionRepository(db.DB)
	rows := map[string][2]string{
		"chat":   {`{"endpoint":"http://m","api_key":"k-1232","model":"m"}`, `{"endpoint":"http://m","model":"m"}`},
		"memory": {`{"enabled":true,"embedding_api_key":"k-1232"}`, `{"enabled":true}`},
		"blank":  {`{"endpoint":"http://m","api_key":""}`, `{"endpoint":"http://m"}`},
		"null":   {`{"endpoint":"http://m","api_key":null}`, `{"endpoint":"http://m"}`},
		"clean":  {`{"endpoint":"http://m"}`, `{"endpoint":"http://m"}`},
	}
	for id, r := range rows {
		if err := repo.Insert(ctx, &persistence.InstallationOnboardingSession{ID: id, OperatorID: "op", CurrentStep: "complete",
			SelectedUseCase: "generic-assistant", Transcript: []byte("[]"), ProposedConfig: []byte(r[0])}); err != nil {
			t.Fatal(err)
		}
	}
	if err := repo.Insert(ctx, &persistence.InstallationOnboardingSession{ID: "none", OperatorID: "op", CurrentStep: "choose-purpose",
		SelectedUseCase: "generic-assistant", Transcript: []byte("[]")}); err != nil {
		t.Fatal(err)
	}
	for range 2 { // idempotent
		if err := db.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
	}
	for id, r := range rows {
		got, err := repo.Get(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if string(got.ProposedConfig) != r[1] {
			t.Errorf("%s: %s, want %s", id, got.ProposedConfig, r[1])
		}
	}
}
