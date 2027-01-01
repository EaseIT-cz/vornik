package repotest

import (
	"context"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/quality"
)

// QualityReader is the whole of the quality read model: the aggregates and the
// percentiles of the cost-tuning detector.
type QualityReader interface {
	quality.Repo
	RolePercentiles(ctx context.Context, since time.Time, projectIDs, swarmIDs []string) ([]quality.SwarmRolePercentile, error)
}

// QualityHarness is the quality reader and the repositories that fill it.
type QualityHarness struct {
	Quality  QualityReader
	Tasks    persistence.TaskRepository
	Outcomes persistence.ExecutionStepOutcomeRepository
	Usage    persistence.TaskLLMUsageRepository
}

// RunQualitySuite holds both drivers to the same quality aggregates. GitHub
// #1349: the daemon ran the Postgres queries on SQLite, where DISTINCT ON is a
// syntax error, so the quality metrics failed every 30 seconds and showed
// nothing.
//
// The rules it pins: a step counts once, by its latest row that says how it
// ended; its tokens are the sum of its usage rows; a role is required for the
// role view only; the window is [from, to).
func RunQualitySuite(t *testing.T, h QualityHarness) {
	ctx := context.Background()
	project, other := uniqueID("p1349"), uniqueID("p1349b")
	at := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)

	task := func(proj, status string) string {
		wf := "answer"
		tk := &persistence.Task{ID: uniqueID("task1349"), ProjectID: proj, WorkflowID: &wf, Status: persistence.TaskStatus(status), Payload: []byte("{}")}
		if err := h.Tasks.Create(ctx, tk); err != nil {
			t.Fatalf("create task: %v", err)
		}
		return tk.ID
	}
	step := func(proj, taskID, stepID, role, outcome string, when time.Time, tokens ...int64) {
		t.Helper()
		if err := h.Outcomes.Record(ctx, &persistence.ExecutionStepOutcome{ID: uniqueID("out1349"), ProjectID: proj, TaskID: taskID,
			ExecutionID: "exec-" + taskID, StepID: stepID, Role: role, Model: "m", Outcome: outcome, RecordedAt: when}); err != nil {
			t.Fatalf("record outcome: %v", err)
		}
		exec := "exec-" + taskID
		for _, n := range tokens {
			if err := h.Usage.Record(ctx, &persistence.TaskLLMUsage{ID: uniqueID("llm1349"), ProjectID: proj, TaskID: &taskID,
				ExecutionID: &exec, StepID: stepID, Role: role, Model: "m", PromptTokens: n, RecordedAt: when}); err != nil {
				t.Fatalf("record usage: %v", err)
			}
		}
	}

	good, bad := task(project, "COMPLETED"), task(project, "FAILED")
	step(project, good, "a", "writer", "failed", at)                        // a first try ...
	step(project, good, "a", "writer", "ok", at.Add(time.Minute), 100, 20)  // ... then this one, with two usage rows
	step(project, good, "a", "writer", "superseded", at.Add(2*time.Minute)) // says nothing about the outcome
	step(project, good, "b", "", "ok", at.Add(time.Minute), 5)              // no role: in the task view only
	step(project, bad, "a", "writer", "schema_violation", at.Add(3*time.Minute), 40)
	step(other, task(other, "COMPLETED"), "a", "writer", "ok", at.Add(time.Minute), 1000)

	roleOf := func(rows []quality.RoleAggregate, err error) quality.RoleAggregate {
		t.Helper()
		if got := roleRowsOf(rows, project); err == nil && len(got) == 1 {
			return got[0]
		}
		t.Fatalf("want one role row of the project, got %+v (%v)", rows, err)
		return quality.RoleAggregate{}
	}
	taskOf := func(rows []quality.TaskAggregate, err error) (got quality.TaskAggregate) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			if r.ProjectID == project {
				got = r
			}
		}
		return got
	}
	wantRole := quality.RoleAggregate{ProjectID: project, Role: "writer"}
	wantRole.Total, wantRole.Passing, wantRole.PromptTokens = 2, 1, 120
	if got := roleOf(h.Quality.RoleQualityAggregates(ctx, at)); got != wantRole {
		t.Errorf("roles: %+v, want %+v", got, wantRole)
	}
	qualityWindows(t, h, at, project, other)
	wantTask := quality.TaskAggregate{ProjectID: project, WorkflowID: "answer"}
	wantTask.Total, wantTask.Passing, wantTask.PromptTokens = 2, 1, 125
	if got := taskOf(h.Quality.TaskQualityAggregates(ctx, at)); got != wantTask {
		t.Errorf("tasks: %+v, want %+v", got, wantTask)
	}

	// [at, at+3m) leaves out the failed task's step, recorded at its end.
	wantRole.Total, wantTask.Total = 1, 1
	if got := roleOf(h.Quality.RoleQualityAggregatesBetween(ctx, at, at.Add(3*time.Minute))); got != wantRole {
		t.Errorf("roles in the window: %+v, want %+v", got, wantRole)
	}
	if got := taskOf(h.Quality.TaskQualityAggregatesBetween(ctx, at, at.Add(3*time.Minute))); got != wantTask {
		t.Errorf("tasks in the window: %+v, want %+v", got, wantTask)
	}

	// Twenty more steps of 1 to 20 tokens in one swarm with the two above (40
	// and 120): p95 is the 21st of 22 values, p99 the last. The other project
	// is not mapped, so its 1000 tokens are not in it.
	for i := range int64(20) {
		step(project, good, uniqueID("s"), "writer", "ok", at.Add(time.Minute), i+1)
	}
	got, err := h.Quality.RolePercentiles(ctx, at, []string{project}, []string{"swarm"})
	want := quality.SwarmRolePercentile{Swarm: "swarm", Role: "writer", N: 22, P95: 40, P99: 120}
	if err != nil || len(got) != 1 || got[0] != want {
		t.Errorf("percentiles: %+v (%v), want %+v", got, err, want)
	}
}

func roleRowsOf(rows []quality.RoleAggregate, project string) (out []quality.RoleAggregate) {
	for _, r := range rows {
		if r.ProjectID == project {
			out = append(out, r)
		}
	}
	return out
}

// qualityWindows: an empty window has no rows, and another project's rows are
// its own.
func qualityWindows(t *testing.T, h QualityHarness, at time.Time, project, other string) {
	t.Helper()
	ctx := context.Background()
	if rows, err := h.Quality.RoleQualityAggregates(ctx, at.Add(time.Hour)); err != nil || len(roleRowsOf(rows, project)) != 0 {
		t.Errorf("roles of an empty window: %+v (%v)", rows, err)
	}
	if rows, err := h.Quality.RoleQualityAggregates(ctx, at); err != nil || len(roleRowsOf(rows, other)) != 1 || roleRowsOf(rows, other)[0].PromptTokens != 1000 {
		t.Errorf("the other project's roles: %+v (%v), want one row with 1000 tokens", roleRowsOf(rows, other), err)
	}
}
