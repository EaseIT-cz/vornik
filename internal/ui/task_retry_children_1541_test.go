package ui

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/mocks"
)

// GitHub #1541: Requeue in the console left the last attempt's FAILED subtasks
// on their parent, so the parent failed again at once. The API detached them.
func TestTaskRetry1541_DetachesTheLastAttemptsChildren(t *testing.T) {
	repo := &mocks.MockTaskRepository{
		GetFunc: func(_ context.Context, id string) (*persistence.Task, error) {
			return &persistence.Task{ID: id, ProjectID: "p1", Status: persistence.TaskStatusFailed, MaxAttempts: 3}, nil
		},
		OrphanChildrenFunc:      func(context.Context, string) (int, error) { return 1, nil },
		RequeueTerminalTaskFunc: func(context.Context, string, int, int) (bool, error) { return true, nil },
	}
	rec := httptest.NewRecorder()
	NewServer(WithTaskRepository(repo)).TaskRetry(rec, httptest.NewRequest(http.MethodPost, "/ui/tasks/t1/retry", nil), "t1")
	assert.Equal(t, http.StatusSeeOther, rec.Code)
	assert.Equal(t, 1, repo.CallCount.OrphanChildren)
}
