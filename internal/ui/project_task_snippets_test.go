package ui

// Operator request, 2026-12-13 (design 13, "the project page says what each
// task is"): the project overview's task table and Needs you rows showed
// only ids, so it was not clear what each task was. Regression test at:
// integration (the overview handler).

import (
	"context"
	"regexp"
	"strings"
	"testing"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/mocks"
)

func TestProjectOverviewShowsTaskSnippets(t *testing.T) {
	srv, _ := swarmEditServer(t, writeSwarmFixture(t))
	tasks := []*persistence.Task{
		{ID: "task_prompted", ProjectID: "p1", Status: persistence.TaskStatusAwaitingInput, Payload: []byte(`{"args":{"prompt":"Refresh the calendar feed and summarise it"}}`)},
		{ID: "task_bare", ProjectID: "p1", Status: persistence.TaskStatusCompleted},
	}
	srv.taskRepo = &mocks.MockTaskRepository{
		ListFunc: func(_ context.Context, f persistence.TaskFilter) ([]*persistence.Task, error) {
			return mocks.FilterTasks(tasks, f), nil
		},
		CountByStatusFunc: func(context.Context, string) (map[persistence.TaskStatus]int64, error) {
			return map[persistence.TaskStatus]int64{persistence.TaskStatusAwaitingInput: 1, persistence.TaskStatusCompleted: 1}, nil
		},
	}
	body := getProjectPage(t, srv, "/projects/p1")
	const snippet = "Refresh the calendar feed and summarise it"
	i := strings.Index(body, `data-section="tasks"`)
	if i < 0 {
		t.Fatal("no task table")
	}
	table := body[i:]
	if !strings.Contains(table, ">Summary</th>") || !regexp.MustCompile(`title="`+snippet+`"[^>]*>\s*`+snippet).MatchString(table) {
		t.Error("the task table does not show the task's prompt snippet with its full text in a title")
	}
	needs := body[strings.Index(body, `data-section="needs-you"`):i]
	if !strings.Contains(needs, snippet) {
		t.Error("the Needs you row does not show the task's prompt snippet")
	}
	if !strings.Contains(table, `<span class="text-ink-600">—</span>`) {
		t.Error("a task without a prompt does not show a dash")
	}
}
