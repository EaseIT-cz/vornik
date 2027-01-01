package executor

import (
	"context"
	"errors"
	"maps"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// Who may run a task when several daemons share one database (05-scheduler,
// amendment 2026-12-27, GitHub #1539). The task's lease says it. A run that
// the scheduler dispatched has the dispatch's lease, which the dispatch
// renews. A run that goes on after a restart or an approval has no dispatch:
// it takes a lease itself and renews it here. A run whose task is under
// another lease has lost: it stops, and writes nothing more.

// errRunLost stops a run whose task another node has taken over.
var errRunLost = errors.New("another node has taken this task over")

// nodeSilence is how long a node's heartbeat (each 15 s) may stay away before
// its runs are taken for abandoned.
const nodeSilence = 50 * time.Second

// Node says which daemon this is, for the leases of its runs.
type Node struct {
	// ID is the holder written into the lease; the scheduler uses the same.
	ID string
	// LeaseSeconds is the length of a lease.
	LeaseSeconds int
	// Nodes returns the last heartbeat of every node of the cluster, by ID.
	// Nil: this daemon is alone, and every run it finds at its start is its own.
	Nodes func(ctx context.Context) (map[string]time.Time, error)
}

// WithNode makes the runs that go on outside a dispatch hold a lease.
func WithNode(leases persistence.TaskLeaseTaker, node Node) Option {
	return func(e *Executor) {
		if leases != nil && node.LeaseSeconds > 0 {
			e.runLeases, e.node = leases, node
		}
	}
}

// takeRunLease gives a run its own lease on the task, in place of the one that
// task was read with. ErrLeaseNotFound: another node was faster.
func (e *Executor) takeRunLease(ctx context.Context, task *persistence.Task) error {
	if e.runLeases == nil {
		return nil
	}
	id, err := e.runLeases.TakeLease(ctx, task.ID, leaseOf(task), e.node.ID, e.node.LeaseSeconds)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	expires := now.Add(time.Duration(e.node.LeaseSeconds) * time.Second)
	// handleFailure writes this struct back.
	task.LeaseID, task.LeasedBy, task.LeasedAt, task.LeaseExpiresAt = &id, &e.node.ID, &now, &expires
	return nil
}

// takeSoon is how often a resumed run tries to take its lease while the
// dispatch that watched it before the pause still has one to give back.
const takeSoon = 2 * time.Second

// keepRunLease renews the lease of a run that no dispatch watches until the
// run ends, and ends the run when the lease is lost. A resumed run has none
// yet and takes it here.
func (e *Executor) keepRunLease(ctx context.Context, handle *executionHandle) {
	if e.runLeases == nil {
		return
	}
	lease := time.Duration(e.node.LeaseSeconds) * time.Second
	every := max(lease/3, 10*time.Millisecond)
	soon := takeSoon
	if every < soon {
		soon = every
	}
	began := time.Now()
	for handle.leaseID == "" { // only this goroutine writes it now
		id, err := e.runLeases.TakeLease(ctx, handle.taskID, "", e.node.ID, e.node.LeaseSeconds)
		if err == nil {
			e.mu.Lock()
			handle.leaseID = id
			e.mu.Unlock()
			break
		}
		// The earlier dispatch gives its lease back within seconds. A lease that
		// another node still has after its whole length is renewed by a run there.
		if errors.Is(err, persistence.ErrLeaseNotFound) && time.Since(began) > lease {
			if row, err := e.taskRepo.Get(ctx, handle.taskID); err == nil && row != nil && leaseOf(row) != "" && !e.leasedHere(row) {
				_ = e.Abandon(handle.taskID)
				return
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(soon):
		}
	}
	tick := time.NewTicker(every)
	defer tick.Stop()
	until := time.Now().Add(lease)
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		asked := time.Now()
		askCtx, cancel := context.WithTimeout(ctx, every)
		err := e.runLeases.RenewLease(askCtx, handle.taskID, handle.leaseID, e.node.LeaseSeconds)
		cancel()
		switch {
		case err == nil:
			until = asked.Add(lease)
		case errors.Is(err, persistence.ErrLeaseNotFound):
			// Another lease, or a status that is not renewed: a pause, a
			// cancel or a hand-off, which end the run themselves.
			if e.runLost(ctx, handle.taskID) {
				_ = e.Abandon(handle.taskID)
				return
			}
		case time.Now().After(until) && ctx.Err() == nil:
			// The database did not answer for a whole lease, so another node
			// may have the task by now.
			e.logger.Warn().Err(err).Str("task_id", handle.taskID).
				Msg("executor: the task's lease could not be renewed before it ended; this run stops")
			_ = e.Abandon(handle.taskID)
			return
		}
	}
}

// leaseLost reports whether the row says that the run which holds lease is no
// longer the task's run. A row without a lease is not lost by that alone: the
// run clears it itself when it hands off. QUEUED with a later attempt is what
// lease recovery leaves.
func leaseLost(row *persistence.Task, lease string, attempt int) bool {
	if row == nil || lease == "" {
		return false
	}
	if now := leaseOf(row); now != "" {
		return now != lease
	}
	return row.Status == persistence.TaskStatusQueued && row.Attempt > attempt
}

// runLost reports whether this daemon's run of the task has lost it. A row
// that cannot be read is not lost.
func (e *Executor) runLost(ctx context.Context, taskID string) bool {
	e.mu.Lock()
	h := e.activeExecutions[taskID]
	known := h == nil || h.lost || h.leaseID == ""
	lost := h != nil && h.lost
	e.mu.Unlock()
	if known {
		return lost
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	row, err := e.taskRepo.Get(ctx, taskID)
	return err == nil && e.lostBy(row)
}

// lostBy is runLost for a row that was just read.
func (e *Executor) lostBy(row *persistence.Task) bool {
	if row == nil {
		return false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	h := e.activeExecutions[row.ID]
	return h != nil && (h.lost || leaseLost(row, h.leaseID, h.attempt))
}

// stoodDown logs the end of a run that lost its task.
func (e *Executor) stoodDown(task *persistence.Task, execution *persistence.Execution) {
	e.logger.Warn().Str("task_id", task.ID).Str("execution_id", execution.ID).
		Msg("executor: another node has the task; this run ended without writing its outcome")
}

// Abandon ends this daemon's run of a task without a word in the database: the
// task is another node's now, or will be. Cancel, which writes CANCELLED, would
// end the other node's run (GitHub #1539).
func (e *Executor) Abandon(taskID string) error {
	e.mu.Lock()
	h := e.activeExecutions[taskID]
	if h == nil {
		e.mu.Unlock()
		return ErrNoActiveExecution
	}
	h.lost = true
	h.cancel()
	container := h.containerID
	e.mu.Unlock()
	e.logger.Warn().Str("task_id", taskID).Str("container_id", container).
		Msg("executor: another node has taken the task over, or may have; this run stops and writes nothing more")
	if container == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return e.runtime.StopContainer(ctx, container, true)
}

// cancelLook is how often a node looks whether a task it runs was cancelled.
const cancelLook = 10 * time.Second

// watchCancels stops the runs here whose task was cancelled or closed on
// another node. That node writes the row, but only this one can stop the
// agent, which went on to the end of its step (GitHub #1539). A node without
// an executor also leaves the subtasks and the parent to this one.
func (e *Executor) watchCancels(ctx context.Context, every time.Duration) {
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		e.mu.Lock()
		ids := make([]string, 0, len(e.activeExecutions))
		for id := range e.activeExecutions {
			ids = append(ids, id)
		}
		e.mu.Unlock()
		for _, id := range ids {
			task, err := e.taskRepo.Get(ctx, id)
			if err != nil || task == nil ||
				(task.Status != persistence.TaskStatusCancelled && task.Status != persistence.TaskStatusClosed) {
				continue
			}
			if had, err := e.CancelIfActive(id); err != nil {
				e.logger.Warn().Err(err).Str("task_id", id).Msg("executor: the run of a task that was cancelled elsewhere could not be stopped")
			} else if had {
				e.logger.Info().Str("task_id", id).Msg("executor: stopped the run of a task that was cancelled elsewhere")
				e.NotifyChildTerminal(ctx, id)
				e.CancelChildren(ctx, id)
			}
		}
	}
}

// anyNode in the answer of otherNodes says that the nodes could not be read.
// Whoever holds a lease may be alive then, and heldBy says so.
const anyNode = "*"

// otherNodes is the last heartbeat of each other node, nil when alone.
func (e *Executor) otherNodes(ctx context.Context) map[string]time.Time {
	if e.node.Nodes == nil {
		return nil
	}
	nodes, err := e.node.Nodes(ctx)
	if err != nil {
		e.logger.Warn().Err(err).Msg("executor recovery: the cluster's nodes could not be read; a run whose task has a holder is left alone for now")
		return map[string]time.Time{anyNode: {}}
	}
	delete(nodes, e.node.ID)
	return nodes
}

// heldBy returns the node in nodes that holds the task, or "".
func heldBy(task *persistence.Task, nodes map[string]time.Time) string {
	if task == nil || task.LeaseID == nil || task.LeasedBy == nil {
		return ""
	}
	_, unread := nodes[anyNode]
	if _, ok := nodes[*task.LeasedBy]; !ok && !unread {
		return ""
	}
	return *task.LeasedBy
}

// leasedHere reports whether this process holds the task's lease.
func (e *Executor) leasedHere(task *persistence.Task) bool {
	return e.node.ID != "" && task != nil && task.LeaseID != nil && task.LeasedBy != nil && *task.LeasedBy == e.node.ID
}

// recoverSilent goes on with the runs of nodes that Recover left alone and
// that have not been heard since. The clocks of the nodes are not compared.
// A look that could not read the nodes is no look.
func (e *Executor) recoverSilent(ctx context.Context, seen map[string]time.Time, runs []*persistence.Execution, wait time.Duration) {
	var alive map[string]time.Time
	for looked := false; !looked; {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		alive = e.otherNodes(ctx)
		if _, unread := alive[anyNode]; unread {
			continue
		}
		if _, first := seen[anyNode]; first {
			seen = maps.Clone(alive) // the first look only now: one more
			continue
		}
		looked = true
	}
	for id, at := range alive {
		if was, ok := seen[id]; ok && was.Equal(at) {
			delete(alive, id)
		}
	}
	for _, run := range runs {
		exec, err := e.execRepo.Get(ctx, run.ID)
		if err != nil || exec == nil || exec.Status != run.Status {
			continue // it has ended, or somebody has moved it
		}
		if err := e.recoverOne(ctx, exec, alive); err != nil && !errors.Is(err, errHeldElsewhere) {
			e.logger.Warn().Err(err).Str("execution_id", exec.ID).Str("task_id", exec.TaskID).
				Msg("executor: failed to recover a run of a node that is gone")
		}
	}
}

// AdoptStopped goes on with runs that a node paused when it was stopped, when
// no node has gone on with them for a lease: the node did not come back. The
// scheduler calls it with its scan for expired leases.
func (e *Executor) AdoptStopped(ctx context.Context) {
	if e.runLeases == nil || e.node.Nodes == nil {
		return
	}
	paused := persistence.ExecutionStatusPaused
	runs, err := e.execRepo.List(ctx, persistence.ExecutionFilter{Status: &paused})
	if err != nil {
		e.logger.Warn().Err(err).Msg("executor: the paused runs could not be read")
		return
	}
	var alive map[string]time.Time
	for _, run := range runs {
		if run == nil || loadExecutionState(run).PausedReason != PauseReasonShutdown || e.IsExecuting(run.TaskID) ||
			time.Since(run.UpdatedAt) < max(time.Duration(e.node.LeaseSeconds)*time.Second, 2*time.Minute) {
			continue
		}
		if alive == nil {
			if alive = e.otherNodes(ctx); alive == nil {
				return // alone
			}
			if _, unread := alive[anyNode]; unread {
				return
			}
		}
		if err := e.recoverOne(ctx, run, alive); err != nil && !errors.Is(err, errHeldElsewhere) {
			e.logger.Warn().Err(err).Str("execution_id", run.ID).Str("task_id", run.TaskID).
				Msg("executor: failed to go on with a run of a stopped node")
		}
	}
}
