package api

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/mocks"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
	"vornik.io/vornik/internal/slack"
)

type slackReplyRecorder struct{ bodies []string }

func (r *slackReplyRecorder) RoundTrip(req *http.Request) (*http.Response, error) {
	b, _ := io.ReadAll(req.Body)
	r.bodies = append(r.bodies, string(b))
	return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Request: req}, nil
}

// GitHub #1321 (found by review, 2026-12-24): a child task's question is sent
// to the person whose message started the parent, and their click was refused as
// an unknown task, because only the task's own chat turn was looked at.
func TestSlackInteraction_1321_AChildTasksQuestionIsAnswered(t *testing.T) {
	turn, parent, cpID := "turn-1", "parent", "cp-1"
	db := sqlitetest.Memory(t).DB
	audit := sqlite.NewChatAuditRepository(db)
	if err := audit.Insert(context.Background(), &persistence.ChatAuditEntry{ID: turn, ChatID: "T1/C1#1", UserID: "slack:U_alice", ProjectID: "p1"}); err != nil {
		t.Fatal(err)
	}
	for clicker, want := range map[string]string{"U_alice": "Recorded: Roman", "U_bob": refusalText} {
		t.Run(clicker, func(t *testing.T) {
			rec := &slackReplyRecorder{}
			old := slackReplyClient
			slackReplyClient = &http.Client{Transport: rec}
			t.Cleanup(func() { slackReplyClient = old })
			moved := false
			s := &Server{
				chatAuditRepo: audit,
				taskRepo: &mocks.MockTaskRepository{
					GetFunc: func(_ context.Context, id string) (*persistence.Task, error) {
						if id == parent {
							return &persistence.Task{ID: id, ChatTurnID: &turn}, nil
						}
						return &persistence.Task{ID: id, ParentTaskID: &parent, OpenCheckpointID: &cpID, Status: persistence.TaskStatusAwaitingInput}, nil
					},
					TransitionConditionalFunc: func(context.Context, string, []persistence.TaskStatus, persistence.TaskStatus, persistence.TransitionOpts) (bool, error) {
						moved = true
						return true, nil
					},
				},
				slackQuestions: persistence.NewRestrictedCheckpoints(slackCheckpointRepo{}, db),
			}
			s.resolveSlackInteraction(context.Background(), slack.Interaction{
				Admitted: func() bool { return true },
				UserID:   clicker, ActionValue: "steer:c:child:0", ResponseURL: "https://hooks.slack.com/actions/x",
			})
			if len(rec.bodies) != 1 || !strings.Contains(rec.bodies[0], want) {
				t.Errorf("reply %q, want %q", rec.bodies, want)
			}
			if moved != (clicker == "U_alice") {
				t.Errorf("task moved = %v for %s", moved, clicker)
			}
		})
	}
}

type slackCheckpointRepo struct {
	persistence.TaskMessageRepository
}

func (slackCheckpointRepo) GetOpenCheckpoint(context.Context, string) (*persistence.TaskMessage, error) {
	return &persistence.TaskMessage{ID: "cp-1", Metadata: []byte(`{"kind":"decision","options":[{"id":"a","label":"Roman"}]}`)}, nil
}
func (slackCheckpointRepo) Insert(context.Context, *persistence.TaskMessage) error { return nil }
func (slackCheckpointRepo) MarkCheckpointResolved(context.Context, string, string) error {
	return nil
}

// GitHub #1326 (found by review, 2026-12-24): a click on an older question's
// button answered the question open now.
func TestSlackInteraction_1326_AClickOnAnOlderQuestion(t *testing.T) {
	turn, cpID := "turn-1", "cp-1"
	db := sqlitetest.Memory(t).DB
	audit := sqlite.NewChatAuditRepository(db)
	if err := audit.Insert(context.Background(), &persistence.ChatAuditEntry{ID: turn, ChatID: "T1/C1#1", UserID: "slack:U_alice", ProjectID: "p1"}); err != nil {
		t.Fatal(err)
	}
	for action, want := range map[string]string{"steer:c:task:0:cp-0": "newer question", "steer:c:task:0:cp-1": "Recorded: Roman"} {
		t.Run(action, func(t *testing.T) {
			rec := &slackReplyRecorder{}
			old := slackReplyClient
			slackReplyClient = &http.Client{Transport: rec}
			t.Cleanup(func() { slackReplyClient = old })
			moved := false
			s := &Server{chatAuditRepo: audit, slackQuestions: persistence.NewRestrictedCheckpoints(slackCheckpointRepo{}, db), taskRepo: &mocks.MockTaskRepository{
				GetFunc: func(_ context.Context, id string) (*persistence.Task, error) {
					return &persistence.Task{ID: id, ChatTurnID: &turn, OpenCheckpointID: &cpID, Status: persistence.TaskStatusAwaitingInput}, nil
				},
				TransitionConditionalFunc: func(context.Context, string, []persistence.TaskStatus, persistence.TaskStatus, persistence.TransitionOpts) (bool, error) {
					moved = true
					return true, nil
				},
			}}
			s.resolveSlackInteraction(context.Background(), slack.Interaction{Admitted: func() bool { return true }, UserID: "U_alice", ActionValue: action, ResponseURL: "https://hooks.slack.com/actions/x"})
			if len(rec.bodies) != 1 || !strings.Contains(rec.bodies[0], want) || moved != strings.HasPrefix(want, "Recorded") {
				t.Errorf("reply %q, moved %v, want %q", rec.bodies, moved, want)
			}
		})
	}
}

// Found by review, 2026-12-25: a button that was sent before a question came
// under an Art 18 restriction still answered it from Slack.
func TestSlackInteraction_1382_ARestrictedQuestion(t *testing.T) {
	turn, cpID := "turn-1", "cp-1"
	db := sqlitetest.Memory(t).DB
	audit := sqlite.NewChatAuditRepository(db)
	if err := audit.Insert(context.Background(), &persistence.ChatAuditEntry{ID: turn, ChatID: "T1/C1#1", UserID: "slack:U_alice", ProjectID: "p1"}); err != nil {
		t.Fatal(err)
	}
	sqlitetest.RestrictRow(t, db, "task_messages", cpID, "p1")
	rec := &slackReplyRecorder{}
	old := slackReplyClient
	slackReplyClient = &http.Client{Transport: rec}
	t.Cleanup(func() { slackReplyClient = old })
	moved := false
	s := NewServer(WithSlackQuestions(persistence.NewRestrictedCheckpoints(slackCheckpointRepo{}, db)))
	s.chatAuditRepo = audit
	s.taskRepo = &mocks.MockTaskRepository{
		GetFunc: func(_ context.Context, id string) (*persistence.Task, error) {
			return &persistence.Task{ID: id, ChatTurnID: &turn, OpenCheckpointID: &cpID, Status: persistence.TaskStatusAwaitingInput}, nil
		},
		TransitionConditionalFunc: func(context.Context, string, []persistence.TaskStatus, persistence.TaskStatus, persistence.TransitionOpts) (bool, error) {
			moved = true
			return true, nil
		},
	}
	s.resolveSlackInteraction(context.Background(), slack.Interaction{Admitted: func() bool { return true }, UserID: "U_alice", ActionValue: "steer:c:task:0:cp-1", ResponseURL: "https://hooks.slack.com/actions/x"})
	if moved || len(rec.bodies) != 1 || !strings.Contains(rec.bodies[0], "has to be made in the web UI") {
		t.Errorf("moved %v, reply %q", moved, rec.bodies)
	}
}
