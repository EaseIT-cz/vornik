package executor

import "fmt"

// NotStartedError is ExecuteWithContext's error for a dispatch whose
// execution never started: the executor was stopping, the task could not be
// read, or the execution record could not be written (05-scheduler, amendment
// 2026-12-05, GitHub #1011). No container started and no model was called, so
// the scheduler releases the task with its attempt kept, three times in a row
// at most. "Already being executed" is not one: another goroutine owns that
// task's run.
type NotStartedError struct{ Err error }

func (e *NotStartedError) Error() string { return e.Err.Error() }

func (e *NotStartedError) Unwrap() error { return e.Err }

// DispatchNotStarted marks the error for the scheduler, which matches it by
// this method because it cannot import this package.
func (e *NotStartedError) DispatchNotStarted() bool { return true }

// AlreadyExecutingError refuses a start because an earlier run of the task has
// not ended. The scheduler waits for that run and tries again (05-scheduler.md,
// 2026-12-25). Its text is the one callers have matched since the beginning.
type AlreadyExecutingError struct{ TaskID string }

func (e *AlreadyExecutingError) Error() string {
	return fmt.Sprintf("task %s is already being executed", e.TaskID)
}

// AlreadyExecuting marks the error for the scheduler, which does not import
// this package.
func (e *AlreadyExecutingError) AlreadyExecuting() bool { return true }
