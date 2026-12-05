package executor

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
