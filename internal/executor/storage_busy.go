package executor

import (
	"context"
	"errors"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/pgoutage"
	"vornik.io/vornik/internal/persistence/sqlite"
)

// A stalled disk can hold SQLite's write lock past busy_timeout; every other
// writer then gets SQLITE_BUSY. That is the storage's failure, not the task's
// (GitHub #1128, permanent-failure design, amendment 2026-12-24). Postgres
// never returns it. Its own failure of that kind is a lost connection
// (recordFinished, GitHub #1395).

// busyWriteTries is how often retryBusy makes one write. Each try has already
// waited out busy_timeout (5 s) in the driver, so no pause is added.
const busyWriteTries = 3

// maxStallsInARow bounds the attempts a task keeps after storage stalls: the
// third in a row is spent, as the scheduler's not-started count is.
const maxStallsInARow = 3

// retryBusy repeats write while the SQLite database is locked. It is for the
// writes that record work already done: repeating the write is free, repeating
// the work is not. The wake-up of a waiting parent uses it directly, reads
// included, because nothing else repeats that before the watchdog's sweep. Any
// other error is returned at once.
func retryBusy(ctx context.Context, write func() error) error {
	err := write()
	for i := 1; i < busyWriteTries && sqlite.IsBusy(err) && ctx.Err() == nil; i++ {
		err = write()
	}
	return err
}

// recordFinished is retryBusy that also waits while PostgreSQL is away: for a
// restart of the server, not longer, and not into a shutdown (GitHub #1395).
// The connection can break after the commit, so write must be safe to repeat;
// the design's table (amendment 2026-12-25) says why each one is.
func (e *Executor) recordFinished(ctx context.Context, write func() error) error {
	return pgoutage.Repeat(ctx, e.isShuttingDown, func() error { return retryBusy(ctx, write) })
}

// recordCompleted repeats the task's COMPLETED write and reports whether this
// run moved the task. A repeat that finds it COMPLETED after an answer was lost
// finds its own write.
func (e *Executor) recordCompleted(ctx context.Context, taskID string, write func() (bool, error)) (moved bool, err error) {
	lost := false
	err = e.recordFinished(ctx, func() (err error) {
		moved, err = write()
		if err == nil && !moved && lost {
			var task *persistence.Task
			if task, err = e.taskRepo.Get(ctx, taskID); err == nil {
				moved = task.Status == persistence.TaskStatusCompleted
			}
		}
		lost = lost || pgoutage.ConnectionLost(err)
		return err
	})
	return moved, err
}

// stallNotSpent reports whether the attempt err ended is kept because the
// database was locked, and counts it. The third stall in a row is spent. So is
// one of a task that allows a single attempt, unless nothing had run yet:
// such a task asked not to be run twice. CompletedSteps is the run's own list:
// saveExecutionState sets it before the write that may fail.
func (e *Executor) stallNotSpent(task *persistence.Task, execution *persistence.Execution, err error) bool {
	if !sqlite.IsBusy(err) {
		e.clearStalls(task.ID)
		return false
	}
	nothingRan := isContainerNotStarted(err) && len(execution.CompletedSteps) == 0
	if task.MaxAttempts <= 1 && !nothingRan {
		return false
	}
	e.retryHold.mu.Lock()
	defer e.retryHold.mu.Unlock()
	if e.retryHold.stalls == nil {
		e.retryHold.stalls = make(map[string]int)
	}
	e.retryHold.stalls[task.ID]++
	if e.retryHold.stalls[task.ID] >= maxStallsInARow {
		delete(e.retryHold.stalls, task.ID)
		return false
	}
	return true
}

// clearStalls forgets taskID's stalls: its run ended some other way.
func (e *Executor) clearStalls(taskID string) {
	e.retryHold.mu.Lock()
	defer e.retryHold.mu.Unlock()
	delete(e.retryHold.stalls, taskID)
}

// park writes the task status and the PAUSED execution of a run that stops to
// wait at stepID. A lost write leaves the row RUNNING, which the scheduler reads
// as a failed attempt, so both are repeated. After a lost connection the first
// write may have landed and a wake-up may have followed it, so from then on each
// try writes only over a RUNNING task: this run marked it so, and no other run
// of the task starts while this one is here. A LEASED one was woken and belongs
// to a new dispatch.
//
// A task that somebody has cancelled or closed meanwhile stays so (GitHub
// #1561): park cancels the subtasks that this run created and returns the error
// that ends the run, as the check before each step does.
func (e *Executor) park(ctx context.Context, task *persistence.Task, execution *persistence.Execution, stepID string, status persistence.TaskStatus) error {
	taskID, executionID := task.ID, execution.ID
	from := []persistence.TaskStatus{persistence.TaskStatusRunning, persistence.TaskStatusLeased, persistence.TaskStatusPending}
	moved := false
	taskErr := e.recordFinished(ctx, func() (err error) {
		moved, err = e.taskRepo.TransitionConditional(ctx, taskID, from, status, persistence.TransitionOpts{})
		if pgoutage.ConnectionLost(err) {
			from = []persistence.TaskStatus{persistence.TaskStatusRunning}
		}
		return err
	})
	if !moved {
		// The cancel may have ended ctx too.
		readCtx, done := finaliserContext(ctx)
		defer done()
		if ended, err := e.taskTerminalBeforeStep(readCtx, task, execution, stepID); ended {
			if !errors.Is(err, errRunLost) { // the other node's run may use them
				e.CancelChildren(readCtx, taskID)
			}
			return err
		}
	}
	lost := false
	execErr := e.recordFinished(ctx, func() (err error) {
		if lost {
			_, err = e.execRepo.TransitionStatusConditional(ctx, executionID, liveExecutionStatuses, persistence.ExecutionStatusPaused)
			return err
		}
		err = e.execRepo.UpdateStatus(ctx, executionID, persistence.ExecutionStatusPaused)
		lost = pgoutage.ConnectionLost(err)
		return err
	})
	if err := errors.Join(taskErr, execErr); err != nil {
		e.logger.Warn().Err(err).Str("task_id", taskID).Str("execution_id", executionID).Str("status", string(status)).
			Msg("park: the waiting status could not be written; the scheduler may count a failed attempt")
	}
	return nil
}
