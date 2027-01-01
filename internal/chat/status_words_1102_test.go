package chat

// GitHub #1102: the task tools' text gives the chat model the console's
// words, so its reply uses them, and keeps the constant list_tasks filters by.

import (
	"context"
	"strings"
	"testing"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/mocks"
)

func TestTaskToolsGiveStatusWords_1102(t *testing.T) {
	task := &persistence.Task{ID: "t1", ProjectID: "p", Status: persistence.TaskStatusWaitingForChildren}
	var asked persistence.TaskStatus
	repo := &mocks.MockTaskRepository{
		ListFunc: func(_ context.Context, f persistence.TaskFilter) ([]*persistence.Task, error) {
			asked = *f.Status
			return []*persistence.Task{task}, nil
		},
		GetFunc: func(context.Context, string) (*persistence.Task, error) { return task, nil },
	}
	for _, a := range []Action{
		{Type: ActionListTasks, Status: "waiting_for_children"},
		{Type: ActionGetStatus, TaskID: "t1"},
	} {
		res, err := ExecuteAction(context.Background(), a, repo, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(res.Message, "Waiting on subtasks (WAITING_FOR_CHILDREN)") {
			t.Errorf("%s: %q", a.Type, res.Message)
		}
	}
	if asked != persistence.TaskStatusWaitingForChildren {
		t.Errorf("the filter asked for %q; it must keep accepting the constant", asked)
	}
}
