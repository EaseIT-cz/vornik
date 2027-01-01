package persistence

// IsTerminal reports whether the task has ended: completed, failed, cancelled or
// closed. Copies of this rule drifted apart on closed (GitHub #1614).
// scheduler.IsTerminalTaskStatus answers another question: it leaves out
// completed, because a completed task can go on.
func (s TaskStatus) IsTerminal() bool {
	switch s {
	case TaskStatusCompleted, TaskStatusFailed, TaskStatusCancelled, TaskStatusClosed:
		return true
	}
	return false
}

// IsTerminal reports whether the execution has ended: completed, failed or
// cancelled.
func (s ExecutionStatus) IsTerminal() bool {
	switch s {
	case ExecutionStatusCompleted, ExecutionStatusFailed, ExecutionStatusCancelled:
		return true
	}
	return false
}

// RunEnd is what the end of a run means for its task.
type RunEnd int

const (
	// RunUnfinished means that the run left the task to be tried again, or failed.
	RunUnfinished RunEnd = iota
	// RunWaits means that the task waits for something, or was woken already. Only the
	// run's lease is given back.
	RunWaits
	// RunSettled means that the task has ended.
	RunSettled
)

// AfterRun reads the end of a run from the status it left on its task. paused
// says that the task's newest execution is PAUSED. The scheduler uses it for the
// runs it started and the executor for those a restart resumed; two rules drifted
// apart and ran waiting tasks again from the start (GitHub #1418).
func AfterRun(status TaskStatus, paused bool) RunEnd {
	if status.IsTerminal() {
		return RunSettled
	}
	switch status {
	case TaskStatusPending, TaskStatusLeased, TaskStatusRunning:
		// An approval step waits as PENDING, and so does a run that was
		// refused before it began: the execution tells them apart.
		if !paused {
			return RunUnfinished
		}
	}
	return RunWaits
}
