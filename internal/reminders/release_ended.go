package reminders

import (
	"context"
	"errors"
	"time"

	"vornik.io/vornik/internal/executor"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/report"
	"vornik.io/vornik/internal/taskcancel"
)

// EndedTaskReleaser releases reminders that wait for a task that has ended.
// *CompletionNotifier implements it.
type EndedTaskReleaser interface {
	ReleaseEnded(ctx context.Context, endedBefore time.Time, limit int)
}

// TaskReader reads the task a reminder waits for.
type TaskReader interface {
	Get(ctx context.Context, id string) (*persistence.Task, error)
}

// ExecutionReader reads a task's latest run, for the text of its result.
type ExecutionReader interface {
	GetByTaskID(ctx context.Context, taskID string) (*persistence.Execution, error)
}

// WithRunReaders lets ReleaseEnded read how a task ended. Without them it
// does nothing.
func WithRunReaders(tasks TaskReader, executions ExecutionReader) CompletionOption {
	return func(n *CompletionNotifier) { n.tasks, n.executions = tasks, executions }
}

// ReleaseEnded delivers the outcome of every reminder in awaiting_task whose
// task ended before endedBefore, through the path a completion notice takes.
// A notice is the only other way out of awaiting_task, and none comes when the
// watchdog fails the run or the daemon stops before the notice is sent: a
// repeating reminder then never fired again (GitHub #1258).
func (n *CompletionNotifier) ReleaseEnded(ctx context.Context, endedBefore time.Time, limit int) {
	if n == nil || n.repo == nil || n.tasks == nil || n.executions == nil {
		return
	}
	waiting, err := n.repo.ListAwaitingEnded(ctx, endedBefore, limit)
	if err != nil {
		n.logger.Error().Err(err).Msg("reminders: listing reminders whose task ended failed")
		return
	}
	for _, rem := range waiting {
		task, err := n.tasks.Get(ctx, rem.LastTaskID)
		if errors.Is(err, persistence.ErrNotFound) {
			task, err = &persistence.Task{ID: rem.LastTaskID}, nil // deleted
		}
		if err != nil {
			n.logger.Warn().Err(err).Str("reminder_id", rem.ID).Str("task_id", rem.LastTaskID).
				Msg("reminders: reading an ended task failed; its reminder is tried again at the next check")
			continue
		}
		o := n.outcomeOf(ctx, task)
		// The rows were read as a batch, and sending takes time: the claim
		// checks that the task is still as read, so one that was retried
		// meanwhile is not reported and its reminder keeps waiting.
		claimed, ok, err := n.repo.ClaimEnded(ctx, task.ID, task.Status, task.UpdatedAt)
		if err != nil {
			n.logger.Warn().Err(err).Str("reminder_id", rem.ID).Str("task_id", task.ID).
				Msg("reminders: claiming an ended task's outcome failed")
			continue
		}
		if !ok || !n.deliverOutcome(ctx, claimed, task, o) {
			continue // cancelled, retried or taken by another node; or not sent, which is logged there
		}
		metricAwaitingReleased.Inc()
		n.logger.Warn().Str("reminder_id", rem.ID).Str("task_id", task.ID).Str("task_status", string(task.Status)).
			Msg("reminders: the task ended without a notice; the reminder was released")
	}
}

// outcomeOf says how an ended task ended, close to the words of its notice. A
// closed or deleted task may have completed before; its row does not tell, so
// the text says neither that it did nor that it failed.
func (n *CompletionNotifier) outcomeOf(ctx context.Context, task *persistence.Task) outcome {
	failed := func(message string) outcome { return outcome{message: message, late: true} }
	lastError := ""
	if task.LastError != nil {
		lastError = *task.LastError
	}
	closedAfterCompletion := task.Status == persistence.TaskStatusClosed && task.ClosedBy != nil &&
		*task.ClosedBy == persistence.TaskClosedByGracePeriod
	switch {
	case task.Status == "":
		return outcome{message: "its task no longer exists.", unknown: true, late: true}
	case task.Status == persistence.TaskStatusCompleted, closedAfterCompletion:
		var result []byte
		endText := ""
		if exec, err := n.executions.GetByTaskID(ctx, task.ID); err == nil && exec != nil {
			result = exec.Result
			if end, _ := registry.CompletedEnd(exec.WorkflowSnapshot, exec.CurrentStepID); end.Recovery {
				endText, _ = report.ScrubLines(end.Message, n.taskTextScrub)
			}
		} else if err != nil {
			n.logger.Warn().Err(err).Str("task_id", task.ID).Msg("reminders: the result text of an ended task could not be read")
		}
		return outcome{success: true, message: executor.CompletionNotice(endText, result), late: true}
	case task.Status == persistence.TaskStatusClosed:
		return outcome{message: "its task was closed.", unknown: true, late: true}
	case task.Status == persistence.TaskStatusCancelled && taskcancel.WasAborted(lastError):
		return failed(lastError)
	case task.Status == persistence.TaskStatusCancelled && lastError != "":
		// The cancel's own reason, or what an earlier attempt left.
		return failed(taskcancel.CancelledNotice + "; last recorded error: " + lastError)
	case task.Status == persistence.TaskStatusCancelled:
		return failed(taskcancel.CancelledNotice)
	case task.LastErrorClass != nil && *task.LastErrorClass == persistence.TaskFailureClassStuckExecution:
		// The recorded text is for an operator; it stays on the task.
		return failed("The run stopped making progress and was ended")
	case lastError != "":
		return failed(lastError)
	}
	return failed("Task failed")
}

// lateNote says that the outcome is not fresh: the run it belongs to may be
// weeks old in an installation that was stuck before the upgrade.
func lateNote(task *persistence.Task) string {
	if task.CreatedAt.IsZero() {
		return "\n\n(This notice is late.)"
	}
	return "\n\n(This notice is late: the run started on " + task.CreatedAt.UTC().Format("2006-01-02 15:04 UTC") + ".)"
}
