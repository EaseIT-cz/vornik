package telegram

import (
	"context"
	"testing"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/mocks"
)

// GitHub #1409: the button "abort" on a recovery question ran the job again.
func TestSteerCallback1409_AbortStopsTheTask(t *testing.T) {
	cpID := "cp1"
	var to persistence.TaskStatus
	repo := &mocks.MockTaskRepository{
		GetFunc: func(_ context.Context, id string) (*persistence.Task, error) {
			return &persistence.Task{ID: id, ProjectID: "p", Status: persistence.TaskStatusAwaitingInput, OpenCheckpointID: &cpID}, nil
		},
		TransitionConditionalFunc: func(_ context.Context, _ string, _ []persistence.TaskStatus, status persistence.TaskStatus, _ persistence.TransitionOpts) (bool, error) {
			to = status
			return true, nil
		},
	}
	msgs := &stubTaskMessageRepo{openByTask: map[string]*persistence.TaskMessage{"task_x": {ID: cpID,
		Metadata: []byte(`{"kind":"decision","options":[{"id":"again","label":"Again"},{"id":"abort","label":"abort with explanation","action":{"type":"abort"}}]}`)}}}
	b := steerBot(t, repo, msgs)
	td := &abortTeardown{}
	b.taskTeardown = td
	if err := b.handleSteerCallback(context.Background(), 555, 555, "cb", 10, "c", "task_x:1"); err != nil {
		t.Fatal(err)
	}
	if to != persistence.TaskStatusCancelled || len(msgs.inserts) != 1 || td.told != "task_x" {
		t.Errorf("moved to %s with %d answers, the parent of %q was told", to, len(msgs.inserts), td.told)
	}
}

type abortTeardown struct{ told string }

func (*abortTeardown) CancelIfActive(string) (bool, error)                { return false, nil }
func (t *abortTeardown) NotifyChildTerminal(_ context.Context, id string) { t.told = id }
func (*abortTeardown) CancelChildren(context.Context, string)             {}
func (*abortTeardown) ClaimEndNotice(string) func(string)                 { return nil }
