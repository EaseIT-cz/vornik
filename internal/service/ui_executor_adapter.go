package service

// Adapter that fits *executor.Executor into ui.ExecutorInterface.
// The two interfaces drift slightly: Pause returns
// (*executor.PauseStatus, error) on the executor side but the UI
// only needs the error — the status struct carries an execution
// id and a wall-clock timestamp the UI doesn't render. Discarding
// the value here keeps the UI's interface free of an
// internal/executor import.

import (
	"context"

	"vornik.io/vornik/internal/executor"
	"vornik.io/vornik/internal/persistence"
)

// uiExecutorAdapter implements ui.ExecutorInterface over the
// concrete *executor.Executor. Wire-site only — no behaviour
// beyond signature adaptation.
type uiExecutorAdapter struct {
	e *executor.Executor
}

func (a uiExecutorAdapter) Cancel(taskID string) error {
	return a.e.Cancel(taskID)
}

// Pause discards the *PauseStatus return so the UI's narrower
// interface signature compiles. The error is what matters: nil
// = paused successfully (or task wasn't RUNNING and the caller
// will fall through to the bare TransitionConditional); non-nil
// = container stop / DB write failed.
func (a uiExecutorAdapter) Pause(taskID string) error {
	_, err := a.e.Pause(taskID)
	return err
}

func (a uiExecutorAdapter) ResumePaused(execID string) error {
	return a.e.ResumePaused(execID)
}

// RetryFromStep forwards the UI's retry-from-step action to the executor's
// rewind — the ONE writer of the rewound state since 2026-09-04
// (2026-09-04-execution-pause-write-ownership-design.md §3.2).
func (a uiExecutorAdapter) RetryFromStep(ctx context.Context, executionID, stepID string) error {
	return a.e.RetryFromStep(ctx, executionID, stepID)
}

// ResumeTask keeps the one part of the result that the page shows: what the
// task became.
func (a uiExecutorAdapter) ResumeTask(taskID string) (persistence.TaskStatus, error) {
	st, err := a.e.ResumeTask(taskID)
	if err != nil {
		return "", err
	}
	return st.TaskStatus, nil
}

func (a uiExecutorAdapter) NotifyChildTerminal(ctx context.Context, childTaskID string) {
	a.e.NotifyChildTerminal(ctx, childTaskID)
}

// CancelIfActive forwards to the executor's live-map teardown — the
// authoritative answer to whether a cancelled task still has a container to
// stop (05-scheduler.md §4.7).
func (a uiExecutorAdapter) CancelIfActive(taskID string) (bool, error) {
	return a.e.CancelIfActive(taskID)
}

func (a uiExecutorAdapter) CancelChildren(ctx context.Context, parentTaskID string) {
	a.e.CancelChildren(ctx, parentTaskID)
}

func (a uiExecutorAdapter) ClaimEndNotice(taskID string) func(string) {
	return a.e.ClaimEndNotice(taskID)
}

// No TaskLogs forward (GitHub #294, 2026-10-08): it ran podman logs for
// the UI log panel. The panel reads api.HeldTaskLog, wired with
// ui.WithTaskLogSource in initHTTPServer.
