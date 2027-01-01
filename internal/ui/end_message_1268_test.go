package ui

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/report"
)

// GitHub #1268: the task page shows a completed end's message. A model
// can write the workflow file, so the text is escaped, and a line with a
// secret is withheld from everyone but the operator.
func TestTaskPage1268_ShowsTheEndMessage(t *testing.T) {
	c := newUIChain466(t, true)
	ctx := context.Background()
	wf, step, now := "wf-466", "partial", time.Now().UTC()
	snapshot, err := json.Marshal(&registry.Workflow{ID: wf, Terminals: map[string]registry.WorkflowTerminal{
		step: {Status: "COMPLETED", Message: "<script>x</script> is missing\ntoken " + token466UI}}})
	require.NoError(t, err)
	require.NoError(t, c.srv.taskRepo.Create(ctx, &persistence.Task{ID: "t1268", ProjectID: "alpha", WorkflowID: &wf,
		Status: persistence.TaskStatusCompleted, Attempt: 1, MaxAttempts: 1, Payload: []byte(`{}`), CreatedAt: now, UpdatedAt: now}))
	require.NoError(t, c.srv.execRepo.Create(ctx, &persistence.Execution{ID: "e1268", TaskID: "t1268", ProjectID: "alpha", WorkflowID: wf,
		Status: persistence.ExecutionStatusCompleted, CurrentStepID: &step, WorkflowSnapshot: snapshot, CompletedAt: &now}))

	get := func(bearer string) string {
		req := httptest.NewRequest(http.MethodGet, "/ui/tasks/t1268", nil)
		req.Header.Set("Authorization", "Bearer "+bearer)
		rec := httptest.NewRecorder()
		c.handler.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code)
		return rec.Body.String()
	}
	member := get(c.projectKey)
	require.Contains(t, member, "How it ended")
	require.Contains(t, member, "&lt;script&gt;x&lt;/script&gt; is missing\n"+report.WithheldLine)
	require.NotContains(t, member, "<script>x</script>")
	require.NotContains(t, member, token466UI)
	require.Contains(t, get(adminKey466UI), "token "+token466UI)
}

// GitHub #1359, 2026-12-25: a mission's job read its own fix as the project's
// and completed. Its page has to say that the fix was not published.
func TestTaskPage1359_ShowsWorkThatWasNotPublished(t *testing.T) {
	c := newUIChain466(t, true)
	ctx, now := context.Background(), time.Now().UTC()
	require.NoError(t, c.srv.taskRepo.Create(ctx, &persistence.Task{ID: "t1359", ProjectID: "alpha",
		Status: persistence.TaskStatusCompleted, Attempt: 1, MaxAttempts: 1, Payload: []byte(`{}`), CreatedAt: now, UpdatedAt: now}))
	require.NoError(t, c.srv.execRepo.Create(ctx, &persistence.Execution{ID: "e1359", TaskID: "t1359", ProjectID: "alpha",
		Status: persistence.ExecutionStatusCompleted, CompletedAt: &now, Result: []byte(`{"message":"the defect is no longer present"}`),
		StateSnapshot: []byte(`{"unpublishedWork":{"commits":2,"base":"origin/main","ref":"refs/vornik/mission/t1359"}}`)}))
	req := httptest.NewRequest(http.MethodGet, "/ui/tasks/t1359", nil)
	req.Header.Set("Authorization", "Bearer "+c.projectKey)
	rec := httptest.NewRecorder()
	c.handler.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), "Work that was not published")
	require.Contains(t, rec.Body.String(), "2 commits that origin/main does not have")
}
