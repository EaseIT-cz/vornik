package repotest

import (
	"context"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #1077 (autonomy black box design, amendment 2026-12-11): a
// counterfactual replay teaches nothing. Every learning read drops a replay
// task's rows and keeps an ordinary task's, and a row with no task.

// ReplayExclusionRepos are the repositories the #1077 filters live in.
type ReplayExclusionRepos struct {
	Tasks     persistence.TaskRepository
	Outcomes  persistence.ExecutionStepOutcomeRepository
	Retrieval persistence.MemoryRetrievalAuditRepository
	Instincts persistence.InstinctRepository
	Lift      persistence.InstinctLiftRepository
	Verdicts  persistence.TaskJudgeVerdictRepository
}

// RunReplayExclusionSuite runs the #1077 cases against one driver.
func RunReplayExclusionSuite(t *testing.T, r ReplayExclusionRepos) {
	t.Helper()
	t.Run("OutcomeList", func(t *testing.T) { testReplayExclusionOutcomes(t, r) })
	t.Run("RetrievalAudit", func(t *testing.T) { testReplayExclusionRetrieval(t, r) })
	t.Run("LiftRecovery", func(t *testing.T) { testReplayExclusionLiftRecovery(t, r) })
	t.Run("LiftBudget", func(t *testing.T) { testReplayExclusionLiftBudget(t, r) })
	t.Run("JudgeVerdicts", func(t *testing.T) { testReplayExclusionVerdicts(t, r) })
}

// seedOriginTask creates a COMPLETED task with the given goal origin.
func seedOriginTask(t *testing.T, tasks persistence.TaskRepository, projectID, goalOrigin string) string {
	t.Helper()
	task := &persistence.Task{ID: uniqueID("task"), ProjectID: projectID, Priority: 50,
		Payload: []byte(`{}`), Status: persistence.TaskStatusCompleted, GoalOrigin: goalOrigin}
	if err := tasks.Create(context.Background(), task); err != nil {
		t.Fatalf("seedOriginTask: Create: %v", err)
	}
	return task.ID
}

func replayAndOrdinary(t *testing.T, tasks persistence.TaskRepository, projectID string) (replay, ordinary string) {
	t.Helper()
	return seedOriginTask(t, tasks, projectID, persistence.TaskGoalOriginCounterfactual),
		seedOriginTask(t, tasks, projectID, persistence.TaskGoalOriginREST)
}

func testReplayExclusionOutcomes(t *testing.T, r ReplayExclusionRepos) {
	ctx := context.Background()
	p := uniqueID("proj")
	since := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	replay, ordinary := replayAndOrdinary(t, r.Tasks, p)
	for _, task := range []string{replay, ordinary, ""} {
		recordLiftStepOutcome(t, r.Outcomes, p, task, uniqueID("exec"), "s", "timeout", "failed", since.Add(time.Minute))
	}
	count := func(exclude bool) map[string]int {
		rows, err := r.Outcomes.List(ctx, persistence.ExecutionStepOutcomeFilter{ProjectID: &p, Since: &since, PageSize: 50, ExcludeReplays: exclude})
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		got := map[string]int{}
		for _, o := range rows {
			got[o.TaskID]++
		}
		return got
	}
	all, filtered := count(false), count(true)
	if all[replay] != 1 {
		t.Errorf("without the filter the replay's outcome is listed: %v", all)
	}
	if filtered[replay] != 0 || filtered[ordinary] != 1 || filtered[""] != 1 {
		t.Errorf("ExcludeReplays: got %v, want the ordinary and the task-less row only", filtered)
	}
}

func testReplayExclusionRetrieval(t *testing.T, r ReplayExclusionRepos) {
	ctx := context.Background()
	p := uniqueID("proj")
	since := time.Now().UTC().Add(-time.Hour)
	replay, ordinary := replayAndOrdinary(t, r.Tasks, p)
	for _, task := range []string{replay, ordinary, ""} {
		a := &persistence.MemoryRetrievalAudit{ID: uniqueID("ra"), ProjectID: p, Query: "q",
			ChunkIDs: []string{"c-" + task}, RetrievedAt: time.Now().UTC()}
		if task != "" {
			id := task
			a.TaskID = &id
		}
		if err := r.Retrieval.Record(ctx, a); err != nil {
			t.Fatalf("Record: %v", err)
		}
	}
	rows, err := r.Retrieval.List(ctx, persistence.MemoryRetrievalAuditFilter{ProjectID: p, Since: since, PageSize: 50, ExcludeReplays: true})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	got := map[string]int{}
	for _, a := range rows {
		k := ""
		if a.TaskID != nil {
			k = *a.TaskID
		}
		got[k]++
	}
	if got[replay] != 0 || got[ordinary] != 1 || got[""] != 1 {
		t.Errorf("ExcludeReplays: got %v, want the ordinary and the task-less audit only", got)
	}
}

// A replay's application and failed outcome count in neither recovery
// cohort; the ordinary task's still do.
func testReplayExclusionLiftRecovery(t *testing.T, r ReplayExclusionRepos) {
	ctx := context.Background()
	inst := seedLiftInstinct(t, r.Instincts)
	p := uniqueID("proj")
	since := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	replay, ordinary := replayAndOrdinary(t, r.Tasks, p)
	for _, task := range []string{replay, ordinary} {
		recordLiftApplication(t, r.Instincts, inst, task, "lead_recovery", "succeeded", uniqueID("exec"), "s", since.Add(time.Minute))
		recordLiftStepOutcome(t, r.Outcomes, p, task, uniqueID("exec"), "s", "timeout", "failed", since.Add(time.Minute))
	}
	applied, err := r.Lift.RecoveryAppliedOutcomes(ctx, inst, since)
	if err != nil {
		t.Fatalf("RecoveryAppliedOutcomes: %v", err)
	}
	assertLiftOutcomes(t, "RecoveryAppliedOutcomes", applied, 1, 1)
	comp, err := r.Lift.RecoveryComplementOutcomes(ctx, inst, p, liftStepOutcomeRole, "timeout", since)
	if err != nil {
		t.Fatalf("RecoveryComplementOutcomes: %v", err)
	}
	assertLiftOutcomes(t, "RecoveryComplementOutcomes", comp, 1, 0)
}

func testReplayExclusionLiftBudget(t *testing.T, r ReplayExclusionRepos) {
	ctx := context.Background()
	inst := seedLiftInstinct(t, r.Instincts)
	p := uniqueID("proj")
	since := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	appReplay, appOrdinary := replayAndOrdinary(t, r.Tasks, p)
	recordLiftApplication(t, r.Instincts, inst, appReplay, "tool_budget", "accepted", "", "", since.Add(time.Minute))
	recordLiftApplication(t, r.Instincts, inst, appOrdinary, "tool_budget", "accepted", "", "", since.Add(time.Minute))
	applied, err := r.Lift.BudgetAppliedOutcomes(ctx, inst, since)
	if err != nil {
		t.Fatalf("BudgetAppliedOutcomes: %v", err)
	}
	assertLiftOutcomes(t, "BudgetAppliedOutcomes", applied, 1, 1)

	q := uniqueID("proj")
	cReplay, cOrdinary := replayAndOrdinary(t, r.Tasks, q)
	recordLiftStepOutcome(t, r.Outcomes, q, cReplay, uniqueID("exec"), "s", "", "ok", since.Add(time.Minute))
	recordLiftStepOutcome(t, r.Outcomes, q, cOrdinary, uniqueID("exec"), "s", "", "ok", since.Add(time.Minute))
	comp, err := r.Lift.BudgetComplementOutcomes(ctx, inst, q, liftStepOutcomeRole, since)
	if err != nil {
		t.Fatalf("BudgetComplementOutcomes: %v", err)
	}
	assertLiftOutcomes(t, "BudgetComplementOutcomes", comp, 1, 1)
}

// The aggregates skip a replay's verdict; GetByTask still returns it, for
// the Black Box trace.
func testReplayExclusionVerdicts(t *testing.T, r ReplayExclusionRepos) {
	ctx := context.Background()
	p := uniqueID("proj")
	replay, ordinary := replayAndOrdinary(t, r.Tasks, p)
	for _, task := range []string{replay, ordinary} {
		if err := r.Verdicts.Record(ctx, &persistence.TaskJudgeVerdict{ID: uniqueID("v"), ProjectID: p, TaskID: task,
			Role: "dev", Model: "m", Verdict: "pass", Confidence: 0.9, RecordedAt: time.Now().UTC()}); err != nil {
			t.Fatalf("Record: %v", err)
		}
	}
	ids := func(rows []*persistence.TaskJudgeVerdict) map[string]bool {
		m := map[string]bool{}
		for _, v := range rows {
			m[v.TaskID] = true
		}
		return m
	}
	recent, err := r.Verdicts.ListRecent(ctx, p, 50)
	if err != nil {
		t.Fatalf("ListRecent: %v", err)
	}
	if got := ids(recent); got[replay] || !got[ordinary] {
		t.Errorf("ListRecent: got %v, want the ordinary task's verdict only", got)
	}
	since, err := r.Verdicts.ListRecentSince(ctx, p, time.Now().UTC().Add(-time.Hour), 50)
	if err != nil {
		t.Fatalf("ListRecentSince: %v", err)
	}
	if got := ids(since); got[replay] || !got[ordinary] {
		t.Errorf("ListRecentSince: got %v, want the ordinary task's verdict only", got)
	}
	v, err := r.Verdicts.GetByTask(ctx, replay)
	if err != nil || v == nil {
		t.Errorf("GetByTask(replay) = %v, %v: the trace must still read a replay's verdict", v, err)
	}
}
