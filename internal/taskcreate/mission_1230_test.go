package taskcreate

import (
	"errors"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
	"vornik.io/vornik/internal/registry"
)

// GitHub #1230: a mission's task carries the mission and its turn into the
// insert, a refusal by the mission reaches the caller by name and keeps no
// budget reservation, and AwaitApproval creates it waiting for approval.
func TestCreate1230_MissionTask(t *testing.T) {
	db := sqlitetest.Memory(t)
	missions, reservations := sqlite.NewMissionRepository(db.DB), sqlite.NewBudgetReservationRepository(db.DB)
	now := time.Now().UTC()
	m := &persistence.Mission{ID: "m1", ProjectID: "demo", Charter: "x", Status: persistence.MissionActive, DailyTokenLimit: 1000,
		NextWakeAt: &now, CreatedBy: "op", CreatedAt: now, UpdatedAt: now}
	if err := missions.Create(t.Context(), m); err != nil {
		t.Fatal(err)
	}
	held, err := missions.ClaimDue(t.Context(), now, now.Add(time.Minute))
	if err != nil || held == nil {
		t.Fatalf("claim: %v %v", held, err)
	}
	reg := registry.New()
	registry.SeedForTest(reg, map[string]*registry.Project{"demo": {ID: "demo", Budget: registry.ProjectBudget{DailyHardUSD: 100}}})
	c := New(WithTaskRepository(sqlite.NewTaskRepository(db.DB)), WithProjectRegistry(reg),
		WithLLMUsageRepository(sqlite.NewTaskLLMUsageRepository(db.DB)), WithBudgetReservationRepository(reservations))
	params := Params{ProjectID: "demo", TaskType: "research", Prompt: "p", MissionID: "m1", MissionTurn: held.TurnNo, AwaitApproval: true}
	task, err := c.Create(t.Context(), params)
	if err != nil {
		t.Fatal(err)
	}
	if task.MissionID == nil || *task.MissionID != "m1" || task.Status != persistence.TaskStatusAwaitingApproval {
		t.Fatalf("mission %v, status %s", task.MissionID, task.Status)
	}
	before, err := reservations.UnsettledSumByProject(t.Context(), "demo")
	if err != nil || before == 0 {
		t.Fatalf("the created task must hold a reservation: %v %v", before, err)
	}

	params.MissionTurn++ // not the turn that holds the mission
	_, err = c.Create(t.Context(), params)
	var refused *Error
	if !errors.As(err, &refused) || refused.Reason != ReasonMissionRefused || !errors.Is(err, persistence.ErrMissionFenced) {
		t.Fatalf("want %s, got %v", ReasonMissionRefused, err)
	}
	if after, err := reservations.UnsettledSumByProject(t.Context(), "demo"); err != nil || after != before {
		t.Fatalf("the refused task keeps a reservation: %v, before %v (%v)", after, before, err)
	}
}
