package ui

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/auth"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/mocks"
)

// GitHub #1406: a project's member who types a task is not the operator, whose
// words may justify a held write. The mark follows the session's role, as the
// approval of a held write does, and nothing in the form sets it.
func TestCreateTaskForm1406_TheMarkFollowsTheSession(t *testing.T) {
	for role, want := range map[string]string{
		auth.RoleAdmin:       persistence.TaskGoalOriginUIOperator,
		auth.RoleUser:        persistence.TaskGoalOriginUI,
		auth.RoleTenantAdmin: persistence.TaskGoalOriginUI,
	} {
		t.Run(role, func(t *testing.T) {
			repo := &mocks.MockTaskRepository{}
			s := newTaskFormServer(t, testProjectCreateRegistry(t), repo)
			form := url.Values{"prompt": {"x"}, "workflowId": {"build"}, "goal_origin": {persistence.TaskGoalOriginUIOperator}}
			req := sessionRequest1212(http.MethodPost, "/projects/test-project/tasks/new", role, "test-project")
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Body = io.NopCloser(strings.NewReader(form.Encode()))
			rec := httptest.NewRecorder()
			s.Handler().ServeHTTP(rec, req)
			require.Equal(t, http.StatusSeeOther, rec.Code, rec.Body.String())
			require.Equal(t, want, repo.LastCall.Task.GoalOrigin)
		})
	}
}
