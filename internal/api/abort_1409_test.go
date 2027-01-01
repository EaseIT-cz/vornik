package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/mocks"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
	"vornik.io/vornik/internal/slack"
)

// GitHub #1409: "abort" on a recovery question ran the job again. The REST
// answer is tested with the real executor in internal/executor.
const abortQuestion = `{"kind":"decision","options":[{"id":"again","label":"Try again"},{"id":"abort","label":"Abort with explanation","action":{"type":"abort"}}]}`

func TestAbort1409_CompanionReply(t *testing.T) {
	for text, want := range map[string]persistence.TaskStatus{"abort: wrong month": persistence.TaskStatusCancelled, "please do not abort": persistence.TaskStatusQueued} {
		r := newReplyRig1114(t)
		spy := &cancelTeardownSpy{}
		r.srv.executor = spy
		r.task(t, "t-ask", r.key.ID, persistence.TaskStatusAwaitingInput, true, abortQuestion)
		got, isErr := cmcpCallTool(t, r.srv, r.raw, "reply", map[string]any{"task_id": "t-ask", "text": text})
		require.False(t, isErr, got)
		var out map[string]any
		require.NoError(t, json.Unmarshal([]byte(got), &out))
		require.Equal(t, string(want), out["status"])
		require.Equal(t, want, r.status(t, "t-ask"))
		if want == persistence.TaskStatusCancelled {
			assertParkedTeardown(t, spy, "t-ask")
		} else {
			require.Empty(t, spy.calls)
		}
	}
}

type slackAbortQuestion struct{ slackCheckpointRepo }

func (slackAbortQuestion) GetOpenCheckpoint(context.Context, string) (*persistence.TaskMessage, error) {
	return &persistence.TaskMessage{ID: "cp-1", Metadata: []byte(abortQuestion)}, nil
}

func (slackAbortQuestion) List(context.Context, persistence.TaskMessageFilter) ([]*persistence.TaskMessage, error) {
	return nil, errors.New("gone") // the reason is then without words
}

func TestAbort1409_SlackButton(t *testing.T) {
	turn, cpID := "turn-1", "cp-1"
	db := sqlitetest.Memory(t).DB
	audit := sqlite.NewChatAuditRepository(db)
	require.NoError(t, audit.Insert(context.Background(), &persistence.ChatAuditEntry{ID: turn, ChatID: "T1/C1#1", UserID: "slack:U_alice", ProjectID: "p1"}))
	rec := &slackReplyRecorder{}
	old := slackReplyClient
	slackReplyClient = &http.Client{Transport: rec}
	t.Cleanup(func() { slackReplyClient = old })
	spy := &cancelTeardownSpy{}
	s := &Server{executor: spy, chatAuditRepo: audit, slackQuestions: persistence.NewRestrictedCheckpoints(slackAbortQuestion{}, db), taskRepo: &mocks.MockTaskRepository{
		GetFunc: func(_ context.Context, id string) (*persistence.Task, error) {
			return &persistence.Task{ID: id, ChatTurnID: &turn, OpenCheckpointID: &cpID, Status: persistence.TaskStatusAwaitingInput}, nil
		},
		TransitionConditionalFunc: cancelledTransition(t),
	}}
	s.resolveSlackInteraction(context.Background(), slack.Interaction{Admitted: func() bool { return true }, UserID: "U_alice", ActionValue: "steer:c:task:1:cp-1", ResponseURL: "https://hooks.slack.com/actions/x"})
	require.Len(t, rec.bodies, 1)
	require.Contains(t, rec.bodies[0], "The task is stopped.")
	assertParkedTeardown(t, spy, "task")
}

// A question that cannot be read could be one whose answer stops the task.
func TestAbort1409_AnUnreadableQuestionRecordsNothing(t *testing.T) {
	msgs := &tcStubMessageRepo{getOpenFn: func(context.Context, string) (*persistence.TaskMessage, error) {
		return nil, errors.New("database is locked")
	}}
	srv := tcServer(taintTaskRepo("cp1", cancelledTransition(t)), msgs)
	rec := httptest.NewRecorder()
	srv.AnswerCheckpoint(rec, httptest.NewRequest(http.MethodPost, tcURL("/messages/cp1/answer"), strings.NewReader(`{"choice":"abort"}`)))
	require.Equal(t, http.StatusInternalServerError, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), "nothing was recorded")
}
