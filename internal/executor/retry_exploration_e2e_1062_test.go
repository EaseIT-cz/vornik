package executor

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/runtime"
)

// GitHub #1062 A, end to end through Execute: a writer step fails its
// output schema, the container run records the failed attempt's outcome
// (class verify_claims_failed), and the shape retry finds that class,
// records the application before the retry starts, and shows the lesson on
// the shown arm only. A retry suppressed by the loop cap writes no row.
func exploreE2E(t *testing.T, outcomes *stubStepOutcomeRepo, prev *persistence.Execution) (*stubInstinctRepo, *MockRuntime, *[]string, *[]int, string) {
	t.Helper()
	rt := NewMockRuntime()
	rt.outputJSONSequence = []string{
		`{"status":"COMPLETED","message":"forgot the writing object"}`,
		`{"status":"COMPLETED","message":"second","writing":{"written":true,"path":"/out/note.md"}}`,
	}
	repo := &stubInstinctRepo{rows: []*persistence.Instinct{
		exploreLessonRow("lesson", "writer", "verify_claims_failed", "Write the writing object before you finish", persistence.InstinctStatusCandidate, 0.21, true),
	}}
	var mu sync.Mutex
	var prompts []string
	var rowsAtStart []int
	rt.onStart = func(c *runtime.ContainerConfig) {
		b, _ := os.ReadFile(filepath.Join(c.InputDir, "task.json"))
		mu.Lock()
		prompts = append(prompts, string(b))
		rowsAtStart = append(rowsAtStart, len(repo.applications))
		mu.Unlock()
	}
	er, ar, tr := NewMockExecRepo(), NewMockArtifactRepo(), NewMockTaskRepo()
	e := NewWithOptions(rt, er, ar, tr, nil, WithInstinctPlaybooks(repo, false), WithInstinctRetryExploration(true))
	e.outcomeRepo = outcomes
	e.config.RetryDelay = 0
	e.SetWorkflowResolver(&MockWorkflowResolver{
		projects: map[string]*registry.Project{"proj": {ID: "proj", SwarmID: "s1", DefaultWorkflowID: "single"}},
		swarms: map[string]*registry.Swarm{"s1": {ID: "s1", Roles: []registry.SwarmRole{{
			Name: "writer", Runtime: registry.SwarmRoleRuntime{Image: "test-image:latest"}, RequiredOutputKeys: []string{"message", "writing"},
		}}}},
		workflows: map[string]*registry.Workflow{"single": {
			ID: "single", Entrypoint: "go",
			Steps:     map[string]registry.WorkflowStep{"go": {Type: "agent", Role: "writer", OnSuccess: "done", OnFail: "failed"}},
			Terminals: map[string]registry.WorkflowTerminal{"done": {Status: "COMPLETED"}, "failed": {Status: "FAILED"}},
		}},
	})
	taskID := "t-explore-1062"
	if prev != nil {
		require.NoError(t, er.Create(context.Background(), prev))
	}
	tr.AddTask(&persistence.Task{ID: taskID, ProjectID: "proj", Status: persistence.TaskStatusLeased, Attempt: 1, MaxAttempts: 1,
		Payload: []byte(`{"taskType":"write","context":{"prompt":"write a note"}}`), CreatedAt: time.Now()})
	require.NoError(t, e.Execute(taskID))
	assert.Eventually(t, func() bool {
		task, _ := tr.Get(context.Background(), taskID)
		return task != nil && (task.Status == persistence.TaskStatusCompleted || task.Status == persistence.TaskStatusFailed)
	}, 5*time.Second, 10*time.Millisecond)
	execs, _ := er.List(context.Background(), persistence.ExecutionFilter{})
	for _, ex := range execs {
		if prev == nil || ex.ID != prev.ID {
			return repo, rt, &prompts, &rowsAtStart, ex.ID
		}
	}
	t.Fatal("no execution of this attempt")
	return nil, nil, nil, nil, ""
}

func TestRetryExploration_ShapeRetryEndToEnd_1062(t *testing.T) {
	repo, rt, prompts, rowsAtStart, execID := exploreE2E(t, newStubStepOutcomeRepo(), nil)
	require.Equal(t, 2, rt.startCalls, "the shape retry must run")
	require.Len(t, repo.applications, 1, "one application row for the one retry")
	app := repo.applications[0]
	assert.Equal(t, "go_shape_retry", app.StepID)
	assert.Equal(t, persistence.InstinctSurfaceStepRetry, app.Surface)
	assert.Equal(t, []int{0, 1}, *rowsAtStart, "the row is written before the retry container starts")
	shown := explorationShows(execID, "go_shape_retry")
	inRetry := strings.Contains((*prompts)[1], "Write the writing object before you finish")
	if shown {
		assert.Equal(t, persistence.InstinctResultIgnored, app.Result)
		assert.True(t, inRetry, "shown arm: the lesson is in the retry prompt")
	} else {
		assert.Equal(t, persistence.InstinctResultWithheld, app.Result)
		assert.False(t, inRetry, "withheld arm: the lesson is not in the retry prompt")
	}
	assert.NotContains(t, (*prompts)[0], "Write the writing object", "the first attempt never carries a lesson")
}

func TestRetryExploration_SuppressedRetryWritesNoRow_1062(t *testing.T) {
	outcomes := newStubStepOutcomeRepo()
	for i := 0; i < shapeRetryLoopCap; i++ { // the stub serves these for any execution
		outcomes.rows = append(outcomes.rows, &persistence.ExecutionStepOutcome{StepID: "earlier", Outcome: "schema_violation", ErrorClass: "verify_claims_failed", Role: "writer"})
	}
	repo, rt, _, _, _ := exploreE2E(t, outcomes, nil)
	assert.Equal(t, 1, rt.startCalls, "the loop cap suppresses the shape retry")
	assert.Empty(t, repo.applications, "a suppressed retry writes no application row")
}

// Review 6aa5 F2: the rerun surface through Execute. The task's previous
// execution failed step go with verify_claims_failed, so this attempt's
// step go gets a rerun row before its first container starts, and its
// shape retry gets a second row: one lesson, two surfaces, two rows.
func TestRetryExploration_RerunEndToEnd_1062(t *testing.T) {
	outcomes := newStubStepOutcomeRepo()
	outcomes.rows = append(outcomes.rows, &persistence.ExecutionStepOutcome{ExecutionID: "exec_prev_1062", StepID: "go",
		Outcome: "schema_violation", ErrorClass: "verify_claims_failed", Role: "writer", RecordedAt: time.Now().Add(-time.Hour)})
	prev := &persistence.Execution{ID: "exec_prev_1062", TaskID: "t-explore-1062", ProjectID: "proj",
		Status: persistence.ExecutionStatusFailed, CreatedAt: time.Now().Add(-time.Hour)}
	repo, rt, prompts, rowsAtStart, execID := exploreE2E(t, outcomes, prev)
	require.Equal(t, 2, rt.startCalls)
	require.Len(t, repo.applications, 2, "a rerun row and a shape-retry row")
	assert.Equal(t, "go", repo.applications[0].StepID, "the rerun row names the step itself")
	assert.Equal(t, "go_shape_retry", repo.applications[1].StepID)
	assert.Equal(t, []int{1, 2}, *rowsAtStart, "each row exists before its container starts")
	inFirst := strings.Contains((*prompts)[0], "Write the writing object before you finish")
	assert.Equal(t, explorationShows(execID, "go"), inFirst, "the first attempt carries the lesson only on the shown arm")
}
