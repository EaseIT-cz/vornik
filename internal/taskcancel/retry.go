package taskcancel

import (
	"context"
	"slices"

	"vornik.io/vornik/internal/persistence"
)

// RetryRepo is what Retry reads and writes.
type RetryRepo interface {
	Get(ctx context.Context, id string) (*persistence.Task, error)
	OrphanChildren(ctx context.Context, parentTaskID string) (int, error)
	RequeueTerminalTask(ctx context.Context, id string, attempt, maxAttempts int) (bool, error)
}

// endedStatuses are the statuses whose children belong to an attempt that is
// over. A PENDING task can be put back in the queue too, but its attempt is
// not over, so it keeps its children.
var endedStatuses = []persistence.TaskStatus{
	persistence.TaskStatusFailed, persistence.TaskStatusCancelled, persistence.TaskStatusCompleted,
}

// Retry is the one retry primitive (05-scheduler §4.11 "Amended 2026-12-27",
// GitHub #1541): it ends and detaches the children of the attempt that is
// over, then puts the task back in the queue.
//
// Without the detach, a task that hands work to subtasks finds the FAILED ones
// of its last attempt when it runs again and fails at once, without starting
// any work. Only the REST handler did it; the console, chat, Telegram and the
// repair chat did not.
//
// moved is false when the task is not in a status that can be retried; its
// children are then left alone. A detach that fails does not stop the retry:
// it comes back as detachErr for the caller to log.
func Retry(ctx context.Context, repo RetryRepo, td Teardown, taskID string, attempt, maxAttempts int) (moved bool, detachErr, err error) {
	task, err := repo.Get(ctx, taskID)
	if err != nil || task == nil {
		return false, nil, err
	}
	if slices.Contains(endedStatuses, task.Status) {
		if td != nil {
			td.CancelChildren(ctx, taskID)
		}
		_, detachErr = repo.OrphanChildren(ctx, taskID)
	}
	moved, err = repo.RequeueTerminalTask(ctx, taskID, attempt, maxAttempts)
	return moved, detachErr, err
}

// Reopen puts an ended task back in the queue because a person wrote to it,
// with a fresh count of attempts. A FAILED or CANCELLED task is retried. A
// COMPLETED one goes on from what it has, so it keeps its children.
func Reopen(ctx context.Context, repo RetryRepo, td Teardown, task *persistence.Task) (moved bool, detachErr, err error) {
	if task.Status == persistence.TaskStatusCompleted {
		moved, err = repo.RequeueTerminalTask(ctx, task.ID, 1, task.MaxAttempts)
		return moved, nil, err
	}
	return Retry(ctx, repo, td, task.ID, 1, task.MaxAttempts)
}
