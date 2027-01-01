package ui

import (
	"context"
	"errors"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/mocks"
)

const abortQuestion = `{"kind":"decision","options":[{"id":"again","label":"Try again"},{"id":"abort","label":"Abort with explanation","action":{"type":"abort"}}]}`

// GitHub #1409: the console's "abort" (task page, inbox and a mission's
// decision panel share this function) ran the job again.
func TestUIAbort1409(t *testing.T) {
	open, reason := "cp1", ""
	repo := &mocks.MockTaskRepository{TransitionConditionalFunc: func(_ context.Context, _ string, _ []persistence.TaskStatus, to persistence.TaskStatus, opts persistence.TransitionOpts) (bool, error) {
		if opts.LastError != nil {
			reason = *opts.LastError
		}
		return to == persistence.TaskStatusCancelled, nil
	}}
	msgs := readableAnswers{&uiTcStubMsgRepo{checkpoint: &persistence.TaskMessage{ID: open, Metadata: []byte(abortQuestion)}}}
	spy := &closeNotifySpy{}
	srv := NewServer(WithTaskRepository(repo), WithTaskMessageRepository(msgs), WithExecutor(spy))
	task := &persistence.Task{ID: "t1", Status: persistence.TaskStatusAwaitingInput, OpenCheckpointID: &open}
	form := url.Values{"checkpoint_id": {open}, "choice": {"abort"}, "content": {"wrong month"}}
	req := httptest.NewRequest("POST", "/", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if got := srv.uiAnswerCheckpoint(context.Background(), task, req); got != "task-aborted" {
		t.Fatalf("got %q, want task-aborted", got)
	}
	if reason != "Stopped by a person: wrong month" {
		t.Errorf("the reason is %q", reason)
	}
	assertUIParkedTeardown(t, spy, "t1")
	if n, ok := jobNotices["task-aborted"]; !ok || n.Bad {
		t.Error("the mission's panel has no words for it")
	}
}

type readableAnswers struct{ *uiTcStubMsgRepo }

func (r readableAnswers) List(context.Context, persistence.TaskMessageFilter) ([]*persistence.TaskMessage, error) {
	return r.inserts, nil
}

type unreadableQuestion struct{ *uiTcStubMsgRepo }

func (unreadableQuestion) GetOpenCheckpoint(context.Context, string) (*persistence.TaskMessage, error) {
	return nil, errors.New("database is locked")
}

// A question that cannot be read could be one whose answer stops the task.
func TestUIAbort1409_AnUnreadableQuestionRecordsNothing(t *testing.T) {
	open := "cp1"
	msgs := unreadableQuestion{&uiTcStubMsgRepo{}}
	srv := NewServer(WithTaskRepository(uiCancellingRepo()), WithTaskMessageRepository(msgs))
	if got := uiAnswer(t, srv, &persistence.Task{ID: "t1", Status: persistence.TaskStatusAwaitingInput, OpenCheckpointID: &open}, "abort"); got != "answer-failed" || len(msgs.inserts) != 0 {
		t.Errorf("got %q with %d messages, want answer-failed with none", got, len(msgs.inserts))
	}
}
