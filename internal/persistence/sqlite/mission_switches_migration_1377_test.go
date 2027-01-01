package sqlite_test

import (
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
)

// GitHub #1377: on an existing database the reports of every mission start
// switched off, "needs you" is on, and a choice made later survives a restart.
func TestMigration298_ExistingMissionsSendOnlyWhatNeedsYou(t *testing.T) {
	ctx := t.Context()
	db := sqlitetest.Memory(t)
	exec := func(q string) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	repo := sqlite.NewMissionRepository(db.DB)
	if err := repo.Create(ctx, &persistence.Mission{ID: "m298", ProjectID: "p", Charter: "x", Status: persistence.MissionActive, DailyTokenLimit: 1,
		ReportMode: persistence.MissionReportsEach, NextWakeAt: new(time.Now().Add(-time.Minute)), CreatedBy: "user:u1", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	turn, err := repo.ClaimDue(ctx, time.Now(), time.Now().Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.AddReport(ctx, turn.TurnNo, persistence.MissionReport{MissionID: "m298", Hash: "h", Body: "old", MessageSeq: 1, CreatedAt: time.Now()}, 2); err != nil {
		t.Fatal(err)
	}
	// Back to the shape before 298.
	exec(`DROP INDEX idx_mission_events_waiting`)
	exec(`ALTER TABLE mission_events DROP COLUMN delivery`)
	for _, c := range []string{"notify_needs", "notify_jobs", "notify_status", "notice_type"} {
		exec(`ALTER TABLE missions DROP COLUMN ` + c)
	}
	if err := db.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	got, err := repo.Get(ctx, "m298")
	if err != nil || got.ReportMode != persistence.MissionReportsNone || !got.NotifyNeeds || got.NotifyJobs || got.NotifyStatus {
		t.Fatalf("%+v (%v)", got, err)
	}
	daily := persistence.MissionReportsDaily
	if err := repo.Edit(ctx, "m298", persistence.MissionEdit{ReportMode: &daily}, time.Now(), &persistence.AdminAuditEntry{
		ID: "a298", Principal: "user:u1", Source: "api", Action: "mission.edit", Target: "m298"}); err != nil {
		t.Fatal(err)
	}
	if rows, err := repo.WaitingReports(ctx, time.Now().Add(-time.Hour)); err != nil || len(rows) != 0 {
		t.Fatalf("switching reports on sends a text from before the switch: %+v (%v)", rows, err)
	}
	if err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if got, err = repo.Get(ctx, "m298"); err != nil || got.ReportMode != persistence.MissionReportsDaily {
		t.Fatalf("a restart took the choice back: %+v (%v)", got, err)
	}
}
