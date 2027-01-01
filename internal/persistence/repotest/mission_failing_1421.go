package repotest

import (
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #1421, production, 2026-12-26: a mission whose model was gone paused
// for half an hour, and the operator's message did not end the pause.
func missionFailurePause(t *testing.T, f *missionFixture) {
	m := f.mission(t)
	later := f.now.Add(30 * time.Minute)
	why := persistence.MissionModelSilent + "\n\nMore: connection refused"
	pause := func(failed int, notice string) {
		t.Helper()
		if err := f.Missions.AddOperatorMessage(f.ctx, m.ID, "go", f.now); err != nil {
			t.Fatal(err)
		}
		turn := f.claim(t, f.now)
		var ids []int64
		for _, e := range f.events(t, m.ID) {
			ids = append(ids, e.ID)
		}
		if err := f.Missions.Append(f.ctx, m.ID, turn.TurnNo, []persistence.MissionMessage{
			{Kind: persistence.MissionMessageOperator, Content: "go", CreatedAt: f.now}}, ids); err != nil {
			t.Fatal(err)
		}
		f.endTurn(t, turn, persistence.MissionTurnEnd{Status: persistence.MissionActive, NextWakeAt: &later, NotBefore: &later, FailedTurns: failed, Notice: notice})
	}
	get := func() *persistence.Mission {
		t.Helper()
		got, err := f.Missions.Get(f.ctx, m.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	on := true
	f.switches(t, m.ID, persistence.MissionNotify{Status: &on})
	pause(2, why)
	if got := get(); got.Notice != why || got.NoticeType != persistence.MissionNoticeOff || got.State(f.now).Until == nil {
		t.Fatalf("a failure is stored and never sent: %+v", got)
	}

	if err := f.Missions.AddOperatorMessage(f.ctx, m.ID, "carry on", f.now); err != nil {
		t.Fatal(err)
	}
	if got := get(); got.NotBefore != nil || got.FailedTurns != 2 || got.Notice != why {
		t.Fatalf("a message ends the pause and keeps the count: %+v", got)
	}
	turn := f.claim(t, f.now)
	f.endTurn(t, turn, persistence.MissionTurnEnd{Status: persistence.MissionActive})
	if got := get(); got.Notice != "" || got.FailedTurns != 0 {
		t.Fatalf("the reason stays after the failure: %+v", got)
	}

	// A sleep at a limit has no failed turns.
	pause(0, "")
	if err := f.Missions.AddOperatorMessage(f.ctx, m.ID, "carry on", f.now); err != nil {
		t.Fatal(err)
	}
	if got := get(); got.NotBefore == nil || !got.NotBefore.Equal(later) {
		t.Fatalf("a message ended the sleep at a limit: %+v", got)
	}
	if err := f.Missions.EndLimitSleep(f.ctx, m.ID, f.now); err != nil {
		t.Fatal(err)
	}
	if got := get(); got.NotBefore != nil || got.NextWakeAt == nil || !got.NextWakeAt.Equal(f.now) {
		t.Fatalf("the sleep at a limit did not end: %+v", got)
	}
	f.endTurn(t, f.claim(t, f.now), persistence.MissionTurnEnd{Status: persistence.MissionActive, NextWakeAt: &later, NotBefore: &later})

	// A resume forgets the failure with its reason.
	other := f.mission(t)
	m = other
	pause(1, why)
	if err := f.Missions.EndLimitSleep(f.ctx, m.ID, f.now); err != nil {
		t.Fatal(err)
	}
	if got := get(); got.NotBefore == nil {
		t.Fatalf("a pause after a failure is no sleep at a limit: %+v", got)
	}
	if _, err := f.Missions.Pause(f.ctx, m.ID, f.now); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Missions.Resume(f.ctx, m.ID, f.now); err != nil {
		t.Fatal(err)
	}
	if got := get(); got.Notice != "" || got.FailedTurns != 0 || got.NotBefore != nil {
		t.Fatalf("%+v", got)
	}
}

// GitHub #1421: a job that lacks the project's dependencies needs a person, so
// it goes by that switch; once, until a job of the mission succeeds.
func missionLacksDependencies(t *testing.T, f *missionFixture) {
	m := f.mission(t)
	fails := func(class string) string {
		t.Helper()
		task := f.create(t, f.newTask(m.ID, ""))
		got, err := f.tasks.Get(f.ctx, task.ID)
		if err != nil {
			t.Fatal(err)
		}
		got.Status, got.LastErrorClass = persistence.TaskStatusFailed, &class
		if err := f.tasks.Update(f.ctx, got); err != nil {
			t.Fatal(err)
		}
		return task.ID
	}
	waits := func(want string) {
		t.Helper()
		rows, err := f.Missions.WaitingJobResults(f.ctx, time.Now().Add(-24*time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		got := ""
		for _, e := range rows {
			if e.MissionID == m.ID { // the integration database is shared
				got += e.TaskID
			}
		}
		if got != want {
			t.Fatalf("waiting %q, want %q", got, want)
		}
	}
	off, on := false, true
	fails(persistence.TaskFailureClassTimeout)
	waits("")
	first := fails(persistence.TaskFailureClassDependenciesMissing)
	waits(first)
	fails(persistence.TaskFailureClassDependenciesMissing)
	waits(first)
	f.switches(t, m.ID, persistence.MissionNotify{Status: &on}) // another switch takes nothing back
	waits(first)
	done := f.create(t, f.newTask(m.ID, ""))
	f.move(t, done.ID, persistence.TaskStatusCompleted)
	again := fails(persistence.TaskFailureClassDependenciesMissing)
	waits(first + again)
	f.switches(t, m.ID, persistence.MissionNotify{NeedsYou: &off})
	waits("")
}
