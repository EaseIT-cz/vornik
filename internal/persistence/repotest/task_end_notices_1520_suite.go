package repotest

import (
	"context"
	"slices"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// RunTaskEndNoticeSuite pins the TaskEndNoticeRepository contract (GitHub
// #1520). The integration database is shared, so it looks only for its own tasks.
func RunTaskEndNoticeSuite(t *testing.T, repo persistence.TaskEndNoticeRepository, tasks persistence.TaskRepository, hooks persistence.A2APushConfigRepository) {
	t.Helper()
	ctx := context.Background()
	create := func(turn, parent string) string {
		t.Helper()
		task := newQueuedTask(uniqueID("p1520"))
		if turn != "" {
			task.ChatTurnID = &turn
		}
		if parent != "" {
			task.ParentTaskID = &parent
		}
		if err := tasks.Create(ctx, task); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tasks.Delete(ctx, task.ID) })
		return task.ID
	}
	end := func(id string, s persistence.TaskStatus) {
		t.Helper()
		if err := tasks.UpdateStatus(ctx, id, s); err != nil {
			t.Fatal(err)
		}
	}
	want := func(what, id string, listed bool) {
		t.Helper()
		ids, err := repo.Untold(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if slices.Contains(ids, id) != listed {
			t.Errorf("%s: listed as untold = %v, want %v", what, !listed, listed)
		}
	}

	chat, hook, nobody := create("turn-1", ""), create("", ""), create("", "")
	child := create("turn-1", chat)
	if err := hooks.Set(ctx, persistence.A2APushConfig{TaskID: hook, URL: "https://example.com/hook"}); err != nil {
		t.Fatal(err)
	}
	want("a task that has not ended", chat, false)
	end(chat, persistence.TaskStatusFailed)
	end(hook, persistence.TaskStatusCancelled)
	end(nobody, persistence.TaskStatusFailed)
	end(child, persistence.TaskStatusCancelled)
	want("a chat's task", chat, true)
	want("a webhook's task", hook, true)
	want("a task nobody waits for", nobody, false)
	want("a child of a chat's task", child, false)

	for _, id := range []string{chat, chat, hook, nobody, "no-such-task"} {
		if err := repo.MarkTold(ctx, id); err != nil {
			t.Fatalf("mark %s: %v", id, err)
		}
	}
	want("a told task", chat, false)
	want("a told webhook", hook, false)

	retried := func(what string, expected bool) {
		t.Helper()
		if got, err := repo.RetriedSinceTold(ctx, chat); err != nil || got != expected {
			t.Errorf("%s: retried since told = %v (%v), want %v", what, got, err, expected)
		}
	}
	retried("a told task", false)

	// A retry has an end of its own.
	time.Sleep(5 * time.Millisecond)
	if ok, err := tasks.RequeueTerminalTask(ctx, chat, 1, 3); err != nil || !ok {
		t.Fatalf("retry: %v, %v", ok, err)
	}
	want("a retried task that has not ended", chat, false)
	end(chat, persistence.TaskStatusCompleted)
	want("the end of the retry", chat, true)
	retried("the end of the retry", true)
	if err := repo.MarkTold(ctx, chat); err != nil {
		t.Fatal(err)
	}
	want("the told end of the retry", chat, false)
	retried("the told end of the retry", false)
}
