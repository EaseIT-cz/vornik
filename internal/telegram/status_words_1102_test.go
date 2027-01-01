package telegram

// GitHub #1102: Telegram uses the console's words for a task's status.
// Found at: production (the #1089 console audit read the bot's messages).
// Regression test at: integration (the command handlers and the notifier,
// against the fake Telegram API).

import (
	"context"
	"strings"
	"testing"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/mocks"
)

func TestTelegramStatusWords_1102(t *testing.T) {
	ctx := context.Background()
	words := map[persistence.TaskStatus]string{
		persistence.TaskStatusLeased:             "Starting",
		persistence.TaskStatusWaitingForChildren: "Waiting on subtasks",
		persistence.TaskStatusAwaitingExternal:   "Waiting on a reply",
		persistence.TaskStatusAwaitingApproval:   "Waiting for approval",
		persistence.TaskStatusRunning:            "Running",
	}
	for status, word := range words {
		repo := &mocks.MockTaskRepository{
			ListFunc: func(context.Context, persistence.TaskFilter) ([]*persistence.Task, error) {
				return []*persistence.Task{{ID: "task-1", ProjectID: "p", Status: status}}, nil
			},
			GetFunc: func(_ context.Context, id string) (*persistence.Task, error) {
				return &persistence.Task{ID: id, ProjectID: "p", Status: status}, nil
			},
			TransitionConditionalFunc: func(context.Context, string, []persistence.TaskStatus, persistence.TaskStatus, persistence.TransitionOpts) (bool, error) {
				return false, nil
			},
			RequeueTerminalTaskFunc: func(context.Context, string, int, int) (bool, error) { return false, nil },
		}
		bot := makeBotWithTaskRepo(t, repo)
		for name, out := range map[string]string{
			"/tasks":  bot.handleTasksCmd(ctx, 0, 0, []string{"/tasks"}),
			"/status": bot.handleStatusCmd(ctx, 0, 0, []string{"/status", "task-1"}),
			"/cancel": bot.handleCancelCmd(ctx, 0, []string{"/cancel", "task-1"}),
			"/retry":  bot.handleRetryCmd(ctx, 0, []string{"/retry", "task-1"}),
		} {
			if !strings.Contains(out, word) || strings.Contains(out, string(status)) {
				t.Errorf("%s for %s: want %q and not the constant; got %q", name, status, word, out)
			}
		}
	}
}

func TestTelegramCompletionWords_1102(t *testing.T) {
	for _, mode := range []string{"short", "full"} {
		for success, word := range map[bool]string{true: "Completed", false: "Failed"} {
			wrepo := newMemWatcherRepo()
			_ = wrepo.Watch(context.Background(), "task-3", 100)
			b, rec := newNotifyTestBot(t, nil)
			b.watcherRepo = wrepo
			b.setVerbosity(100, mode)
			b.NotifyTaskCompleted(context.Background(), &persistence.Task{ID: "task-3", ProjectID: "p"}, success, "")
			snap := rec.snapshot()
			if len(snap) == 0 {
				t.Fatalf("%s: nothing sent", mode)
			}
			if txt := snap[0].Text; !strings.Contains(txt, word) || strings.Contains(txt, strings.ToUpper(word)) {
				t.Errorf("%s: want %q; got %q", mode, word, txt)
			}
		}
	}
}

// The follow-up turn is composed from the executor's in-memory task, which
// can still read LEASED after the task failed.
func TestTelegramFollowupOmitsStaleStatus_1102(t *testing.T) {
	b, _ := newNotifyTestBot(t, nil)
	for status, want := range map[persistence.TaskStatus]string{
		persistence.TaskStatusLeased: "did NOT complete successfully.]",
		persistence.TaskStatusFailed: "did NOT complete successfully. Status: Failed.]",
	} {
		var sb strings.Builder
		b.appendOutcomeBlock(context.Background(), &sb, taskOutcome{task: &persistence.Task{ID: "task-3", Status: status}})
		if !strings.Contains(sb.String(), want) {
			t.Errorf("%s: want %q; got %q", status, want, sb.String())
		}
	}
}
