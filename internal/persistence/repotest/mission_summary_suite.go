package repotest

import (
	"errors"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// missionSummary pins the stored part of a compaction (GitHub #1230; missions
// design 10.17): the summary, the number it covers and the failures change
// together, only for the turn that holds the mission, and the operator's words
// start the count again.
func missionSummary(t *testing.T, f *missionFixture) {
	f.mission(t)
	m := f.claim(t, f.now)
	want := func(when, summary string, seq int64, failures int) {
		t.Helper()
		got, err := f.Missions.Get(f.ctx, m.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.Summary != summary || got.SummarySeq != seq || got.SummaryFailures != failures {
			t.Fatalf("%s: summary %q to %d, %d failures; want %q to %d, %d", when, got.Summary, got.SummarySeq, got.SummaryFailures, summary, seq, failures)
		}
	}
	want("a new mission", "", 0, 0)
	for range 2 {
		if err := f.Missions.SummaryFailed(f.ctx, m.ID, m.TurnNo); err != nil {
			t.Fatal(err)
		}
	}
	want("after two failures", "", 0, 2)
	if err := f.Missions.StoreSummary(f.ctx, m.ID, m.TurnNo, "Done: one", 12); err != nil {
		t.Fatal(err)
	}
	want("after a summary", "Done: one", 12, 0)

	if err := f.Missions.SummaryFailed(f.ctx, m.ID, m.TurnNo); err != nil {
		t.Fatal(err)
	}
	want("after a later failure", "Done: one", 12, 1)
	if err := f.Missions.AddOperatorMessage(f.ctx, m.ID, "go on", f.now); err != nil {
		t.Fatal(err)
	}
	want("after the operator's words", "Done: one", 12, 0)

	if _, err := f.Missions.Pause(f.ctx, m.ID, f.now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	for name, err := range map[string]error{
		"StoreSummary":  f.Missions.StoreSummary(f.ctx, m.ID, m.TurnNo, "lost", 99),
		"SummaryFailed": f.Missions.SummaryFailed(f.ctx, m.ID, m.TurnNo),
	} {
		if !errors.Is(err, persistence.ErrMissionFenced) {
			t.Fatalf("%s of a turn that lost the mission: %v", name, err)
		}
	}
	want("after the lost turn", "Done: one", 12, 0)
}
