package repotest

import (
	"context"
	"testing"

	"vornik.io/vornik/internal/persistence"
)

// RunLLMCallFailureSuite pins persistence.LLMCallFailureRepository on both
// backends (GitHub #996, agent-quality benchmark design §12.46.6): a failed
// model call of an execution is one row holding its code and step, and a
// count is per execution, so one run's failures are never charged to another.
func RunLLMCallFailureSuite(t *testing.T, repo persistence.LLMCallFailureRepository, execs persistence.ExecutionRepository, tasks persistence.TaskRepository) {
	t.Helper()
	ctx := context.Background()
	project := uniqueID("proj")
	exec := seedTerminalExecution(ctx, t, execs, tasks, project, persistence.ExecutionStatusRunning)
	other := seedTerminalExecution(ctx, t, execs, tasks, project, persistence.ExecutionStatusRunning)

	t.Run("Record_refuses_a_missing_execution_or_code", func(t *testing.T) {
		if err := repo.Record(ctx, "", "plan", "PROVIDER_ERROR"); err == nil {
			t.Error("a failure needs an execution id")
		}
		if err := repo.Record(ctx, exec.ID, "plan", ""); err == nil {
			t.Error("a failure needs a code")
		}
	})
	t.Run("Counts_are_per_execution_and_code", func(t *testing.T) {
		for _, code := range []string{"PROVIDER_ERROR", "UPSTREAM_RATE_LIMITED", "PROVIDER_ERROR"} {
			if err := repo.Record(ctx, exec.ID, "code", code); err != nil {
				t.Fatalf("Record: %v", err)
			}
		}
		if err := repo.Record(ctx, other.ID, "", "MODEL_UNHEALTHY"); err != nil {
			t.Fatalf("Record with no step: %v", err)
		}
		got, err := repo.CountByExecution(ctx, exec.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 2 || got["PROVIDER_ERROR"] != 2 || got["UPSTREAM_RATE_LIMITED"] != 1 {
			t.Errorf("exec counts = %v, want PROVIDER_ERROR 2, UPSTREAM_RATE_LIMITED 1", got)
		}
		if o, _ := repo.CountByExecution(ctx, other.ID); len(o) != 1 || o["MODEL_UNHEALTHY"] != 1 {
			t.Errorf("other counts = %v: another execution's failures leaked in, or its own were lost", o)
		}
		if none, err := repo.CountByExecution(ctx, uniqueID("exec")); err != nil || none == nil || len(none) != 0 {
			t.Errorf("an execution with no failures = %v, %v; want an empty, non-nil map", none, err)
		}
	})
}
