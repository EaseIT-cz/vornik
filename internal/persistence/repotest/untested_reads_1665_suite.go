package repotest

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #1665: functions a customer's Postgres runs and no Postgres test did.
// The figures of the dashboard and the budget were tested on SQLite only, the
// self-healing tables (Postgres only) not at all.

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// RunProjectHealthSuite checks: failure rate, latency and recent failures per project.
func RunProjectHealthSuite(t *testing.T, execs persistence.ExecutionRepository, tasks persistence.TaskRepository) {
	t.Helper()
	ctx, now := context.Background(), time.Now().UTC().Truncate(time.Second)
	since := now.Add(-6 * time.Hour)
	add := func(t *testing.T, project string, status persistence.ExecutionStatus, created time.Time, took time.Duration) {
		task := uniqueID("task")
		must(t, tasks.Create(ctx, &persistence.Task{ID: task, ProjectID: project, Status: persistence.TaskStatusRunning, Payload: []byte(`{}`)}))
		e := &persistence.Execution{ID: uniqueID("exec"), TaskID: task, ProjectID: project, Status: status, CreatedAt: created}
		if took > 0 {
			done := created.Add(took)
			e.StartedAt, e.CompletedAt = &created, &done
		}
		must(t, execs.Create(ctx, e))
	}

	t.Run("FailedRateByProject_1665", func(t *testing.T) {
		a, b := uniqueID("proj"), uniqueID("proj")
		for _, s := range []persistence.ExecutionStatus{persistence.ExecutionStatusFailed, persistence.ExecutionStatusFailed, persistence.ExecutionStatusFailed,
			persistence.ExecutionStatusCompleted, persistence.ExecutionStatusCompleted, persistence.ExecutionStatusCancelled} {
			add(t, a, s, now.Add(-time.Minute), 0)
		}
		add(t, a, persistence.ExecutionStatusFailed, now.Add(-48*time.Hour), 0)
		add(t, b, persistence.ExecutionStatusCompleted, now.Add(-time.Minute), 0)
		got, err := execs.FailedRateByProject(ctx, since)
		must(t, err)
		if got[a] != (persistence.ExecFailedRate{Failed: 3, Total: 5}) || got[b] != (persistence.ExecFailedRate{Total: 1}) {
			t.Errorf("a = %+v, want 3 of 5 (no cancelled, no old one); b = %+v, want 0 of 1", got[a], got[b])
		}
	})

	t.Run("LatencyP95ByProject_1665", func(t *testing.T) {
		p := uniqueID("proj")
		for i := 1; i <= 10; i++ { // 10 s to 100 s
			add(t, p, persistence.ExecutionStatusCompleted, now.Add(-time.Hour), time.Duration(i*10)*time.Second)
		}
		// None of these counts: too old, failed, no times.
		add(t, p, persistence.ExecutionStatusCompleted, now.Add(-48*time.Hour), time.Hour)
		add(t, p, persistence.ExecutionStatusFailed, now.Add(-2*time.Hour), time.Hour)
		add(t, p, persistence.ExecutionStatusCompleted, now.Add(-time.Hour), 0)
		got, err := execs.LatencyP95ByProject(ctx, since)
		must(t, err)
		if got[p].Count != 10 || math.Abs(got[p].P95Seconds-100) > 0.01 {
			t.Errorf("got %+v, want 10 runs and 100 s", got[p])
		}
	})

	t.Run("CountRecentFailuresByProject_1665", func(t *testing.T) {
		a, b := uniqueID("proj"), uniqueID("proj")
		fail := func(project, class string) {
			task := &persistence.Task{ID: uniqueID("task"), ProjectID: project, Status: persistence.TaskStatusRunning, Payload: []byte(`{}`)}
			must(t, tasks.Create(ctx, task))
			if class == "" {
				return // still running
			}
			task.Status, task.LastErrorClass = persistence.TaskStatusFailed, &class
			must(t, tasks.Update(ctx, task))
		}
		fail(a, "TIMEOUT")
		fail(a, "TIMEOUT")
		fail(a, "BUDGET")
		fail(a, "")
		fail(b, "BUDGET")
		for _, c := range []struct {
			classes []string
			since   time.Time
			a, b    int
		}{
			{nil, since, 3, 1},
			{[]string{"TIMEOUT"}, since, 2, 0},
			{[]string{"TIMEOUT", "BUDGET"}, since, 3, 1},
			{nil, time.Now().Add(time.Hour), 0, 0},
		} {
			got, err := tasks.CountRecentFailuresByProject(ctx, c.classes, c.since)
			must(t, err)
			if got[a] != c.a || got[b] != c.b {
				t.Errorf("classes %v since %v: %d and %d, want %d and %d", c.classes, c.since, got[a], got[b], c.a, c.b)
			}
		}
	})
}

// RunTaskBudgetSuite checks: what a task has cost, and the raise of its limit.
func RunTaskBudgetSuite(t *testing.T, usage persistence.TaskLLMUsageRepository, tasks persistence.TaskRepository) {
	t.Helper()
	ctx, now := context.Background(), time.Now().UTC()
	project, wf := uniqueID("proj"), uniqueID("wf")
	seed := func(t *testing.T, workflow string, status persistence.TaskStatus, budget *float64) string {
		task := &persistence.Task{ID: uniqueID("task"), ProjectID: project, WorkflowID: &workflow, Status: status, BudgetUSD: budget, Payload: []byte(`{}`)}
		must(t, tasks.Create(ctx, task))
		return task.ID
	}
	spend := func(t *testing.T, task string, cost float64, at time.Time) {
		must(t, usage.Record(ctx, &persistence.TaskLLMUsage{ID: uniqueID("u"), ProjectID: project, TaskID: &task, StepID: "s", Role: "r", Model: "m", CostUSD: cost, RecordedAt: at}))
	}

	t.Run("SumCostByTask_and_MeanCostByWorkflow_1665", func(t *testing.T) {
		a, b := seed(t, wf, persistence.TaskStatusRunning, nil), seed(t, wf, persistence.TaskStatusRunning, nil)
		other := seed(t, uniqueID("wf"), persistence.TaskStatusRunning, nil)
		spend(t, a, 1.25, now.Add(-48*time.Hour))
		spend(t, a, 0.75, now.Add(-time.Hour))
		spend(t, b, 4, now.Add(-time.Hour))
		spend(t, other, 50, now.Add(-time.Hour))
		for task, want := range map[string]float64{a: 2, b: 4, uniqueID("none"): 0} {
			got, err := usage.SumCostByTask(ctx, task)
			must(t, err)
			if math.Abs(got-want) > 1e-6 {
				t.Errorf("SumCostByTask = %v, want %v", got, want)
			}
		}
		day := now.Add(-24 * time.Hour)
		for name, c := range map[string]struct {
			workflow     string
			since, until time.Time
			mean         float64
			tasks        int
		}{
			"all time":       {wf, time.Time{}, time.Time{}, 3, 2}, // per task, not per step
			"last day":       {wf, day, time.Time{}, 2.375, 2},
			"before the day": {wf, time.Time{}, day, 1.25, 1},
			"never ran":      {uniqueID("wf"), time.Time{}, time.Time{}, 0, 0},
		} {
			mean, n, err := usage.MeanCostByWorkflow(ctx, project, c.workflow, c.since, c.until)
			must(t, err)
			if math.Abs(mean-c.mean) > 1e-6 || n != c.tasks {
				t.Errorf("%s: mean %v of %d tasks, want %v of %d", name, mean, n, c.mean, c.tasks)
			}
		}
	})

	t.Run("RaiseTaskBudget_1665", func(t *testing.T) {
		five := 5.0
		parked, running := seed(t, wf, persistence.TaskStatusAwaitingInput, &five), seed(t, wf, persistence.TaskStatusRunning, &five)
		unlimited := seed(t, wf, persistence.TaskStatusRunning, nil)
		for _, c := range []struct {
			name   string
			id     string
			to     float64
			resume bool
			raised bool
			status persistence.TaskStatus
			budget float64
		}{
			{"lower", parked, 3, false, false, persistence.TaskStatusAwaitingInput, 5},
			{"equal", parked, 5, false, false, persistence.TaskStatusAwaitingInput, 5},
			{"higher", parked, 8, false, true, persistence.TaskStatusAwaitingInput, 8},
			{"lower, resuming", parked, 7, true, false, persistence.TaskStatusAwaitingInput, 8},
			{"higher, resuming", parked, 10, true, true, persistence.TaskStatusQueued, 10},
			{"resuming a second time", parked, 20, true, false, persistence.TaskStatusQueued, 10},
			{"resuming one that runs", running, 20, true, false, persistence.TaskStatusRunning, 5},
			{"a first limit", unlimited, 2, false, true, persistence.TaskStatusRunning, 2},
		} {
			ok, err := tasks.RaiseTaskBudget(ctx, c.id, c.to, c.resume)
			must(t, err)
			got, err := tasks.Get(ctx, c.id)
			must(t, err)
			if ok != c.raised || got.Status != c.status || got.BudgetUSD == nil || *got.BudgetUSD != c.budget {
				t.Fatalf("%s: raised %v, status %s, budget %v; want %v, %s, %v", c.name, ok, got.Status, got.BudgetUSD, c.raised, c.status, c.budget)
			}
		}
		if _, err := tasks.RaiseTaskBudget(ctx, running, 0, false); !errors.Is(err, persistence.ErrInvalidTaskBudget) {
			t.Errorf("a limit of 0: %v, want ErrInvalidTaskBudget", err)
		}
	})
}

// RunHealingTriggerSuite checks: the regressions the self-healing detector records.
func RunHealingTriggerSuite(t *testing.T, repo persistence.WorkflowHealingTriggerRepository) {
	t.Helper()
	ctx := context.Background()
	project, wf := uniqueID("proj"), uniqueID("wf")
	first := seedHealingTrigger(t, ctx, repo, project, wf)
	got, err := repo.Get(ctx, first)
	must(t, err)
	if got.ProjectID != project || got.WorkflowID != wf || got.TriggerClass != persistence.HealingTriggerFailureRateSpike ||
		got.Status != persistence.HealingTriggerStatusOpen || got.MetricName != "failure_rate" || got.BaselineValue != 0.1 ||
		got.ComparisonValue != 0.4 || got.ThresholdValue != 0.25 || len(got.EvidenceExecutionIDs) != 2 || got.ResolvedAt != nil || got.ProposalID != "" ||
		!got.BaselineStart.Before(got.BaselineEnd) || !got.ComparisonStart.Before(got.ComparisonEnd) {
		t.Fatalf("Get = %+v", got)
	}
	// One open trigger for a workflow and class; a settled one frees the place.
	again := *got
	again.ID = ""
	if err := repo.Insert(ctx, &again); !errors.Is(err, persistence.ErrAlreadyExists) {
		t.Fatalf("a second open trigger: %v, want ErrAlreadyExists", err)
	}
	must(t, repo.Dismiss(ctx, first))
	again.ID, again.CreatedAt = "", got.CreatedAt.Add(time.Minute)
	must(t, repo.Insert(ctx, &again))
	must(t, repo.MarkGenerated(ctx, again.ID, "prop-1"))

	dismissed, err := repo.Get(ctx, first)
	must(t, err)
	generated, err := repo.Get(ctx, again.ID)
	must(t, err)
	if dismissed.Status != persistence.HealingTriggerStatusDismissed || dismissed.ResolvedAt == nil ||
		generated.Status != persistence.HealingTriggerStatusGeneratedCandidate || generated.ResolvedAt == nil || generated.ProposalID != "prop-1" {
		t.Fatalf("dismissed %+v, generated %+v", dismissed, generated)
	}
	// Settled is settled.
	for _, id := range []string{first, again.ID, uniqueID("none")} {
		if err := repo.Dismiss(ctx, id); !errors.Is(err, persistence.ErrNotFound) {
			t.Errorf("Dismiss(%s): %v, want ErrNotFound", id, err)
		}
		if err := repo.MarkGenerated(ctx, id, "prop-2"); !errors.Is(err, persistence.ErrNotFound) {
			t.Errorf("MarkGenerated(%s): %v, want ErrNotFound", id, err)
		}
	}
	if _, err := repo.Get(ctx, uniqueID("none")); !errors.Is(err, persistence.ErrNotFound) {
		t.Errorf("Get of none: %v, want ErrNotFound", err)
	}

	elsewhere := seedHealingTrigger(t, ctx, repo, project, uniqueID("wf"))
	seedHealingTrigger(t, ctx, repo, uniqueID("proj"), wf)
	for name, c := range map[string]struct {
		f    persistence.HealingTriggerListFilter
		want []string
	}{
		"workflow, newest first": {persistence.HealingTriggerListFilter{ProjectID: project, WorkflowID: wf}, []string{again.ID, first}},
		"one a page":             {persistence.HealingTriggerListFilter{ProjectID: project, WorkflowID: wf, PageSize: 1}, []string{again.ID}},
		"status":                 {persistence.HealingTriggerListFilter{ProjectID: project, Status: persistence.HealingTriggerStatusOpen}, []string{elsewhere}},
		"class":                  {persistence.HealingTriggerListFilter{ProjectID: project, TriggerClass: persistence.HealingTriggerCostRegression}, nil},
	} {
		rows, err := repo.List(ctx, c.f)
		must(t, err)
		ok := len(rows) == len(c.want)
		for i := 0; ok && i < len(rows); i++ {
			ok = rows[i].ID == c.want[i]
		}
		if !ok {
			t.Errorf("List by %s: %d rows, want %v", name, len(rows), c.want)
		}
	}
}

// RunHealingOverrideSuite checks: the thresholds and mutes an operator sets.
func RunHealingOverrideSuite(t *testing.T, repo persistence.HealingTriggerOverrideRepository) {
	t.Helper()
	ctx, class := context.Background(), persistence.HealingTriggerCostRegression
	project, wf := uniqueID("proj"), uniqueID("wf")
	threshold, until := 0.6, time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	get := func() *persistence.HealingTriggerOverride {
		t.Helper()
		got, err := repo.Get(ctx, project, wf, class)
		must(t, err)
		return got
	}
	must(t, repo.Upsert(ctx, &persistence.HealingTriggerOverride{ProjectID: project, WorkflowID: wf, TriggerClass: class, ThresholdOverride: &threshold, Notes: "n", CreatedBy: "ann"}))
	if got := get(); got.ThresholdOverride == nil || *got.ThresholdOverride != 0.6 || got.MutedUntil != nil || got.Notes != "n" || got.CreatedBy != "ann" || got.TriggerClass != class {
		t.Fatalf("after the first write: %+v", got)
	}
	// A second write replaces the row: a threshold left out goes back to the default.
	must(t, repo.Upsert(ctx, &persistence.HealingTriggerOverride{ProjectID: project, WorkflowID: wf, TriggerClass: class, MutedUntil: &until, CreatedBy: "bob"}))
	if got := get(); got.ThresholdOverride != nil || got.MutedUntil == nil || !got.MutedUntil.Equal(until) || got.Notes != "" || got.CreatedBy != "bob" {
		t.Fatalf("after the second write: %+v", got)
	}
	other := persistence.HealingTriggerFailureRateSpike
	must(t, repo.Upsert(ctx, &persistence.HealingTriggerOverride{ProjectID: project, WorkflowID: wf, TriggerClass: other}))
	mine := func() (classes []persistence.HealingTriggerClass) {
		rows, err := repo.List(ctx, 1000)
		must(t, err)
		for _, r := range rows {
			if r.ProjectID == project {
				classes = append(classes, r.TriggerClass)
			}
		}
		return classes
	}
	if got := mine(); len(got) != 2 || got[0] != other {
		t.Errorf("List = %v, want two rows, the last written first", got)
	}
	must(t, repo.Delete(ctx, project, wf, class))
	must(t, repo.Delete(ctx, project, wf, class)) // nothing left to delete is no error
	if _, err := repo.Get(ctx, project, wf, class); !errors.Is(err, persistence.ErrNotFound) {
		t.Errorf("Get after Delete: %v, want ErrNotFound", err)
	}
	if got := mine(); len(got) != 1 || got[0] != other {
		t.Errorf("Delete left %v, want only %s", got, other)
	}
	for _, o := range []*persistence.HealingTriggerOverride{nil, {WorkflowID: wf, TriggerClass: class}, {ProjectID: project, TriggerClass: class}, {ProjectID: project, WorkflowID: wf}} {
		if repo.Upsert(ctx, o) == nil {
			t.Errorf("Upsert(%+v) was accepted", o)
		}
	}
}

// RunHealingBeginTrialSuite checks: of two callers, one opens the trial.
func RunHealingBeginTrialSuite(t *testing.T, repo persistence.WorkflowHealingCandidateRepository, triggers persistence.WorkflowHealingTriggerRepository) {
	t.Helper()
	ctx := context.Background()
	project, wf := uniqueID("proj"), uniqueID("wf")
	trigger := seedHealingTrigger(t, ctx, triggers, project, wf)
	candidate := func() string {
		c := &persistence.HealingCandidate{TriggerID: trigger, ProjectID: project, WorkflowID: wf, ProposalID: uniqueID("prop"),
			CandidateClass: persistence.HealingCandidateRetryBudget, RiskLevel: persistence.HealingRiskLow}
		must(t, repo.Insert(ctx, c))
		return c.ID
	}
	begin := func(what, id string, want bool) {
		t.Helper()
		won, err := repo.BeginTrial(ctx, id)
		must(t, err)
		if won != want {
			t.Errorf("BeginTrial on %s = %v, want %v", what, won, want)
		}
	}
	id, rejected, promoted := candidate(), candidate(), candidate()
	wins := make(chan bool, 8)
	for range cap(wins) {
		go func() {
			won, err := repo.BeginTrial(ctx, id)
			wins <- won && err == nil
		}()
	}
	n := 0
	for range cap(wins) {
		if <-wins {
			n++
		}
	}
	if got, err := repo.Get(ctx, id); err != nil || n != 1 || got.Status != persistence.HealingCandidateTrialRunning {
		t.Errorf("%d of 8 callers opened the trial, want 1; row %+v, %v", n, got, err)
	}
	must(t, repo.SetStatus(ctx, id, persistence.HealingCandidateTrialFailed))
	begin("one whose trial failed", id, true)
	must(t, repo.Reject(ctx, rejected))
	must(t, repo.Promote(ctx, promoted, "ann"))
	begin("a rejected one", rejected, false)
	begin("a promoted one", promoted, false)
	begin("none", uniqueID("none"), false)
}

// RunWorkflowProposalEditSuite checks: an operator may edit a proposal until it is decided.
func RunWorkflowProposalEditSuite(t *testing.T, repo persistence.WorkflowProposalRepository) {
	t.Helper()
	ctx := context.Background()
	id := seedWorkflowProposal(t, repo, uniqueID("wf"), persistence.WorkflowProposalKindUnspecified, nil, time.Now().UTC())
	must(t, repo.UpdateProposalYAML(ctx, id, "steps: [a]", "ann"))
	must(t, repo.UpdateProposalYAML(ctx, id, "steps: [b]", ""))
	check := func() {
		t.Helper()
		got, err := repo.Get(ctx, id)
		must(t, err)
		if got.ProposalYAML != "steps: [b]" || got.Notes != "yaml modified by ann; yaml modified by operator" {
			t.Fatalf("yaml %q, notes %q", got.ProposalYAML, got.Notes)
		}
	}
	check()
	if repo.UpdateProposalYAML(ctx, id, "", "ann") == nil {
		t.Error("an empty proposal was accepted")
	}
	check()
	decideWorkflowProposal(t, repo, id, persistence.WorkflowProposalStatusApproved)
	before, err := repo.Get(ctx, id)
	must(t, err)
	if err := repo.UpdateProposalYAML(ctx, id, "steps: [c]", "ann"); err == nil || errors.Is(err, persistence.ErrNotFound) {
		t.Errorf("an edit after the decision: %v, want a refusal for the state", err)
	}
	if after, err := repo.Get(ctx, id); err != nil || after.ProposalYAML != before.ProposalYAML || after.Notes != before.Notes {
		t.Errorf("a refused edit changed the proposal: %+v, %v", after, err)
	}
	if err := repo.UpdateProposalYAML(ctx, uniqueID("none"), "steps: []", "ann"); !errors.Is(err, persistence.ErrNotFound) {
		t.Errorf("an edit of none: %v, want ErrNotFound", err)
	}
}
