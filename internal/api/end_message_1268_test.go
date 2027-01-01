package api

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/mocks"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/report"
)

func endedExec1268(t *testing.T, project, wf, message string) *persistence.Execution {
	t.Helper()
	snapshot, err := json.Marshal(&registry.Workflow{ID: wf, Terminals: map[string]registry.WorkflowTerminal{
		"partial": {Status: "COMPLETED", Message: message}}})
	require.NoError(t, err)
	step := "partial"
	return &persistence.Execution{ID: "e1268", TaskID: "t1268", ProjectID: project, WorkflowID: wf,
		Status: persistence.ExecutionStatusCompleted, CurrentStepID: &step, WorkflowSnapshot: snapshot}
}

// GitHub #1268: a model can write a workflow file (the UI wizard), so a terminal's
// message takes the view last_error takes: a line with a secret is withheld
// from a project or companion key, and only the operator reads it whole.
func TestEndMessage1268_SecretLineIsWithheld(t *testing.T) {
	h := newHarness466(t)
	ctx := context.Background()
	wf, now := "wf-466", time.Now().UTC()
	require.NoError(t, h.tasks.Create(ctx, &persistence.Task{ID: "t1268", ProjectID: "alpha", WorkflowID: &wf,
		Status: persistence.TaskStatusCompleted, Attempt: 1, MaxAttempts: 1, Payload: []byte(`{}`), CreatedAt: now, UpdatedAt: now}))
	require.NoError(t, h.srv.executionRepo.Create(ctx, endedExec1268(t, "alpha", wf, "one part is missing\ntoken "+plantedToken440)))

	read := func(body, key string) string {
		var out map[string]any
		require.NoError(t, json.Unmarshal([]byte(body), &out), body)
		s, _ := out[key].(string)
		return s
	}
	rest := func(bearer string) string {
		code, body := h.get(t, "/api/v1/projects/alpha/tasks/t1268", bearer)
		require.Equal(t, http.StatusOK, code, body)
		return read(body, "endMessage")
	}
	scrubbed := "one part is missing\n" + report.WithheldLine
	assert.Equal(t, scrubbed, read(h.companionTool(t, "result", map[string]any{"task_id": "t1268"}), "end_message"))
	assert.Equal(t, scrubbed, rest(h.projectKey))
	assert.Equal(t, "one part is missing\ntoken "+plantedToken440, rest(adminKey466))
}

// A broker task's result has a closed set of keys: which end a run reached
// depends on the content it read, so the message stays out.
func TestEndMessage1268_BrokerResultLeavesItOut(t *testing.T) {
	srv, keyRepo, taskRepo := newBrokerMCPServer(t)
	raw, _ := seedCompanionKey(t, keyRepo, "broker-acme", nil)
	wf := "doc-review"
	exec := endedExec1268(t, "broker-acme", wf, brokerSentinel)
	srv.executionRepo = &mocks.MockExecutionRepository{
		GetByTaskIDFunc: func(context.Context, string) (*persistence.Execution, error) { return exec, nil },
		ListFunc: func(context.Context, persistence.ExecutionFilter) ([]*persistence.Execution, error) {
			return []*persistence.Execution{exec}, nil
		},
	}
	taskRepo.GetFunc = func(context.Context, string) (*persistence.Task, error) {
		return &persistence.Task{ID: "t1268", ProjectID: "broker-acme", WorkflowID: &wf, Status: persistence.TaskStatusCompleted, UpdatedAt: time.Now()}, nil
	}
	for _, tool := range []string{"result", "status"} {
		text, isErr := callTool(t, srv, raw, tool, map[string]any{"task_id": "t1268"})
		require.False(t, isErr, text)
		assert.Contains(t, text, "COMPLETED")
		assert.NotContains(t, text, brokerSentinel, tool)
		assert.NotContains(t, text, "end_message", tool)
	}
}

// countingRuns1268 counts the reads of a task's newest run.
type countingRuns1268 struct {
	persistence.ExecutionRepository
	reads int
}

func (c *countingRuns1268) GetByTaskID(ctx context.Context, id string) (*persistence.Execution, error) {
	c.reads++
	return c.ExecutionRepository.GetByTaskID(ctx, id)
}

// Review of 0db19a676: a completed task's result read its newest run twice,
// and a failed or cancelled task's answers read a run that can add nothing.
func TestEndMessage1268_ReadsTheRunOnceAndOnlyWhenItCanSpeak(t *testing.T) {
	for status, want := range map[persistence.TaskStatus]int{
		persistence.TaskStatusCompleted: 1, persistence.TaskStatusFailed: 0, persistence.TaskStatusCancelled: 0,
	} {
		t.Run(string(status), func(t *testing.T) {
			h := newHarness466(t)
			ctx := context.Background()
			wf, now := "wf-466", time.Now().UTC()
			require.NoError(t, h.tasks.Create(ctx, &persistence.Task{ID: "t1268", ProjectID: "alpha", WorkflowID: &wf,
				Status: status, Attempt: 1, MaxAttempts: 1, Payload: []byte(`{}`), CreatedAt: now, UpdatedAt: now}))
			runs := &countingRuns1268{ExecutionRepository: h.srv.executionRepo}
			require.NoError(t, runs.Create(ctx, endedExec1268(t, "alpha", wf, "one part is missing")))
			h.srv.executionRepo = runs

			result := h.companionTool(t, "result", map[string]any{"task_id": "t1268"})
			assert.Equal(t, want, runs.reads, "companion result")
			runs.reads = 0
			code, rest := h.get(t, "/api/v1/projects/alpha/tasks/t1268", h.projectKey)
			require.Equal(t, http.StatusOK, code, rest)
			assert.Equal(t, want, runs.reads, "REST")
			if want == 1 {
				assert.Contains(t, result, `"execution_id": "e1268"`)
				assert.Contains(t, result, "one part is missing")
				assert.Contains(t, rest, "one part is missing")
			}
		})
	}
}
