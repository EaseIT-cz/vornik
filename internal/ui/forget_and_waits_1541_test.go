package ui

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/mocks"
)

// A task whose run waits at an approval step reads "Pending", and its page said
// nothing else (GitHub #1541: the inbox does not list such a task either).
func TestTaskPage1541_SaysThatAnApprovalStepWaits(t *testing.T) {
	page := func(taskStatus persistence.TaskStatus, exec persistence.ExecutionStatus) string {
		srv := NewServer(WithTaskRepository(&mocks.MockTaskRepository{
			GetFunc: func(context.Context, string) (*persistence.Task, error) {
				return &persistence.Task{ID: "t1", ProjectID: "p1", Status: taskStatus}, nil
			},
			ListFunc: func(context.Context, persistence.TaskFilter) ([]*persistence.Task, error) { return nil, nil },
		}), WithExecutionRepository(&mocks.MockExecutionRepository{
			ListFunc: func(context.Context, persistence.ExecutionFilter) ([]*persistence.Execution, error) {
				return []*persistence.Execution{{ID: "x1", TaskID: "t1", ProjectID: "p1", Status: exec,
					StateSnapshot: []byte(`{"pausedReason":"awaiting_approval","approvalPendingStep":"review"}`)}}, nil
			},
		}))
		rec := httptest.NewRecorder()
		srv.TaskDetail(rec, httptest.NewRequest(http.MethodGet, "/tasks/t1", nil))
		require.Equal(t, http.StatusOK, rec.Code)
		return rec.Body.String()
	}
	waiting := page(persistence.TaskStatusPending, persistence.ExecutionStatusPaused)
	assert.Contains(t, waiting, "waits for your approval at step “review”")
	assert.Contains(t, waiting, `href="/ui/tasks/t1/live" class="underline"`)
	assert.NotContains(t, page(persistence.TaskStatusCancelled, persistence.ExecutionStatusPaused), `id="task-approval"`)
	assert.NotContains(t, page(persistence.TaskStatusPending, persistence.ExecutionStatusRunning), `id="task-approval"`)
}

type failingReminders1541 struct{ uiReminderRepo }

func (failingReminders1541) List(context.Context, persistence.ReminderListFilter) ([]*persistence.Reminder, error) {
	return nil, errors.New("connection refused")
}

// GitHub #1541: a store that could not be read was shown as an empty list.
func TestUIReminders1541_AFailedReadIsNotAnEmptyList(t *testing.T) {
	for name, scope := range map[string][]string{"all projects": nil, "one project": {"project-a"}} {
		t.Run(name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/reminders", nil)
			if scope != nil {
				req = scopedUIRequest(http.MethodGet, "/reminders", scope)
			}
			rec := httptest.NewRecorder()
			NewServer(WithReminderRepository(&failingReminders1541{})).Reminders(rec, req)
			assert.Contains(t, rec.Body.String(), "could not be read")
			assert.NotContains(t, rec.Body.String(), "No reminders match")
			assert.NotContains(t, rec.Body.String(), "You have no reminders")
		})
	}
}

// links1541 records whose links were deleted.
type links1541 struct {
	persistence.OperatorIdentityLinkRepository
	deleted []string
	err     error
}

func (l *links1541) DeleteAllForOperator(_ context.Context, id string) error {
	l.deleted = append(l.deleted, id)
	return l.err
}

// GitHub #1541 (privacy): the console's forget deleted the profile and kept every
// channel identity linked to it, and its audit row named the forgotten person as
// the one who acted.
func TestOperatorForget1541_DeletesTheLinksAndNamesWhoDidIt(t *testing.T) {
	forget := func(links *links1541, audit *stubAdminAuditRepo) *httptest.ResponseRecorder {
		srv := NewServer(WithOperatorProfileSource(&stubOperatorProfiles{rows: []*persistence.OperatorProfile{{OperatorID: "telegram:42"}}}),
			WithOperatorIdentityLinks(links), WithAdminAuditRepository(audit))
		req := withAdminUI(httptest.NewRequest(http.MethodPost, "/memory/operators/telegram:42",
			strings.NewReader(url.Values{"action": {"forget"}, "rationale": {"asked"}}.Encode())))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		srv.MemoryOperatorAction(rec, req, "telegram:42")
		return rec
	}
	audit := &stubAdminAuditRepo{}
	links := &links1541{}
	assert.Equal(t, http.StatusSeeOther, forget(links, audit).Code)
	assert.Equal(t, []string{"telegram:42"}, links.deleted)
	require.Len(t, audit.rows, 1)
	assert.Equal(t, "telegram:42", audit.rows[0].Target)
	assert.Equal(t, "api_key_sha256:test", audit.rows[0].Principal)

	assert.Equal(t, http.StatusInternalServerError, forget(&links1541{err: errors.New("down")}, audit).Code)
	assert.Len(t, audit.rows, 1, "nothing was forgotten, so nothing is recorded")
}
