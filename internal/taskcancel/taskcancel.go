// Package taskcancel is the one cancel primitive: the conditional CANCELLED
// write, then — only when that write moved the row — tearing down the live
// execution, unblocking a waiting parent and cascading to children.
//
// Every surface that cancels a task on an operator's or a client's behalf
// calls Cancel: the REST handler, the companion MCP tool, the UI task and
// execution cancels, the chat cancel_task action, Telegram /cancel and the
// CPC timeout cascade. Before it existed each site carried its own copy of
// the sequence, and four of them dropped the teardown (GitHub #300,
// 2026-10-08: a companion cancel left the container running, the next step
// dispatched and the scheduler slot held). Design of record:
// https://docs.vornik.io §4.11.
//
// The package imports only persistence and taskstatus, so every caller can reach it: chat
// cannot import executor (executor imports chat).
package taskcancel

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/taskstatus"
)

// Teardown is what a cancel owes once the row moved. *executor.Executor
// implements it.
type Teardown interface {
	// CancelIfActive stops the live execution for taskID if the executor is
	// running one. (false, nil) is routine — nothing to stop; (true, err) is
	// a container still running that could not be stopped (§4.7).
	CancelIfActive(taskID string) (hadExecution bool, err error)
	// NotifyChildTerminal drives the parent-unblock sweep; a no-op for a task
	// with no parent.
	NotifyChildTerminal(ctx context.Context, childTaskID string)
	// CancelChildren cancels the task's non-terminal in-project children.
	CancelChildren(ctx context.Context, parentTaskID string)
	// ClaimEndNotice takes over telling people and webhooks that the task
	// ended, so a live execution that is ending too does not tell them again
	// (GitHub #1250). Call it before CancelIfActive. The result sends the
	// notice in the background; nil means there is nothing left to tell.
	ClaimEndNotice(taskID string) func(reason string)
}

// Repo is the write Cancel needs. TransitionToCancelled is also used, when
// the repository has it, for a nil from-set.
type Repo interface {
	TransitionConditional(ctx context.Context, id string, from []persistence.TaskStatus, to persistence.TaskStatus, opts persistence.TransitionOpts) (bool, error)
}

type cancelledTransitioner interface {
	TransitionToCancelled(ctx context.Context, id string) (bool, error)
}

// Outcome reports what one Cancel call did.
type Outcome struct {
	// Transitioned: THIS call moved the row to CANCELLED. When false nothing
	// else ran — the row was already finished, and its own terminal
	// transition owes the parent unblock (§4.10).
	Transitioned bool
	// TornDown: a live execution was found and stopped.
	TornDown bool
	// TeardownErr: a live execution was found and stopping it failed. The
	// container may still be running while the row says CANCELLED. Not an
	// error of Cancel itself — the row is canonical — so callers log it.
	TeardownErr error
}

// narrowStatuses is TransitionToCancelled's from-set, the one a nil from
// means (both drivers' SQL IN list). Used only to phrase a refusal.
var narrowStatuses = []persistence.TaskStatus{
	persistence.TaskStatusPending, persistence.TaskStatusQueued, persistence.TaskStatusLeased,
	persistence.TaskStatusRunning, persistence.TaskStatusPaused,
}

// RefusalReason phrases a cancel whose write did not move the row, from the
// row's CURRENT status — re-read after the refused write, never the snapshot
// taken before it (05-scheduler §4.10 F3; §4.11 "Amended 2026-10-12", GitHub
// #326: the companion reply said "already terminal" for a parked task the
// narrow set excludes). from is the set the caller passed to Cancel (nil =
// TransitionToCancelled's).
func RefusalReason(current persistence.TaskStatus, from []persistence.TaskStatus) string {
	return refusalReason(current, from, func(s persistence.TaskStatus) string { return string(s) })
}

// RefusalReasonInWords is RefusalReason for a chat reply: the same sentences
// with the console's words for each status (GitHub #1102). The API and the
// companion tools keep the constants.
func RefusalReasonInWords(current persistence.TaskStatus, from []persistence.TaskStatus) string {
	return refusalReason(current, from, taskstatus.Label[persistence.TaskStatus])
}

func refusalReason(current persistence.TaskStatus, from []persistence.TaskStatus, name func(persistence.TaskStatus) string) string {
	switch current {
	case persistence.TaskStatusCompleted, persistence.TaskStatusFailed,
		persistence.TaskStatusCancelled, persistence.TaskStatusClosed:
		return fmt.Sprintf("the task is already %s; there is nothing to cancel", name(current))
	}
	if from == nil {
		from = narrowStatuses
	}
	if slices.Contains(from, current) {
		return fmt.Sprintf("the task's status changed while cancelling (now %s); it was left unchanged — try again", name(current))
	}
	if current == persistence.TaskStatusAwaitingApproval {
		// Refused on purpose by the client surfaces (operator decision
		// 2026-10-13, GitHub #326, §4.11 "Amended 2026-10-13").
		return fmt.Sprintf("the task is %s, which this cancel does not act on: an approval is answered (approve or reject), not cancelled from here; it was left unchanged", name(current))
	}
	names := make([]string, len(from))
	for i, s := range from {
		names[i] = name(s)
	}
	list := names[0]
	if n := len(names); n > 1 {
		list = strings.Join(names[:n-1], ", ") + " or " + names[n-1]
	}
	return fmt.Sprintf("the task is %s, which this cancel does not act on (it cancels only %s tasks); it was left unchanged", name(current), list)
}

// postWriteTimeout bounds the work done after the write on the detached
// context, so a wedged repository cannot hold a caller forever.
const postWriteTimeout = 30 * time.Second

// ErrNoCancelledTransition reports a nil from-set on a repository that has no
// TransitionToCancelled — a wiring error, reported rather than guessed at.
var ErrNoCancelledTransition = errors.New("taskcancel: a nil from-set needs a repository with TransitionToCancelled")

// The reasons an end notice carries when somebody asked for the end. A cancel
// with its own reason (TransitionOpts.LastError) carries that one instead. A
// channel that continues the conversation when a task ends does not do so
// after these (AskedFor): the person has just said that they do not want the
// work.
const (
	CancelledNotice = "Task cancelled"
	ClosedNotice    = "Task closed before it finished"
	abortedNotice   = "Stopped by a person"
)

// AbortedReason is the reason of a task that a person ended with the abort
// option of its question (GitHub #1409). It is stored as the task's last error.
func AbortedReason(why string) string {
	if why == "" {
		return abortedNotice
	}
	return abortedNotice + ": " + why
}

// WasAborted reports whether a cancelled task's last error is an AbortedReason.
func WasAborted(reason string) bool {
	return reason == abortedNotice || strings.HasPrefix(reason, abortedNotice+": ")
}

// AskedFor reports whether an end notice's reason says that somebody asked for
// the end.
func AskedFor(reason string) bool {
	return reason == CancelledNotice || reason == ClosedNotice || WasAborted(reason)
}

// Cancel performs the conditional CANCELLED write and, only when it moved the
// row, CancelIfActive, NotifyChildTerminal and CancelChildren, in that order,
// and then tells whoever waits for the task that it ended (GitHub #1250).
//
// from is the set of statuses the caller is willing to cancel. nil keeps
// TransitionToCancelled's own list (QUEUED, LEASED, RUNNING, PENDING, PAUSED);
// no production site passes nil since 2026-10-13, when the REST, companion and
// Telegram surfaces moved to persistence.ClientCancellableTaskStatuses (GitHub
// #326). Otherwise the write is TransitionConditional(from).
//
// td may be nil (no executor wired): the write still happens, and the
// executor's step guard is what then stops further work.
//
// The post-write calls run on a context detached from ctx: a client that hangs
// up after the row moved must not abandon the teardown.
func Cancel(ctx context.Context, repo Repo, td Teardown, taskID string, from []persistence.TaskStatus) (Outcome, error) {
	return CancelWith(ctx, repo, td, taskID, from, persistence.TransitionOpts{})
}

// ErrOptsNeedFromSet reports options passed with a nil from-set: the narrow
// TransitionToCancelled write takes none, and dropping them silently would
// lose the reason the caller meant to record.
var ErrOptsNeedFromSet = errors.New("taskcancel: transition options need an explicit from-set")

// CancelWith is Cancel with options for the CANCELLED write — a caller that
// cancels on the system's own initiative records why on the row (LastError,
// LastErrorClass), so the task does not read like an operator's cancel. The
// watchdog's approval timeout is the first such caller (outcome-quality LLD
// §S5 #17, GitHub #142). Options need a non-nil from; see ErrOptsNeedFromSet.
func CancelWith(ctx context.Context, repo Repo, td Teardown, taskID string, from []persistence.TaskStatus, opts persistence.TransitionOpts) (Outcome, error) {
	if from == nil && opts != (persistence.TransitionOpts{}) {
		return Outcome{}, ErrOptsNeedFromSet
	}
	var (
		moved bool
		err   error
	)
	if from == nil {
		tc, ok := repo.(cancelledTransitioner)
		if !ok {
			return Outcome{}, ErrNoCancelledTransition
		}
		moved, err = tc.TransitionToCancelled(ctx, taskID)
	} else {
		moved, err = repo.TransitionConditional(ctx, taskID, from,
			persistence.TaskStatusCancelled, opts)
	}
	if err != nil || !moved {
		return Outcome{}, err
	}
	reason := CancelledNotice
	if opts.LastError != nil && *opts.LastError != "" {
		reason = *opts.LastError
	}
	tell := claimEndNotice(td, taskID)
	out := AfterTerminal(ctx, td, taskID, true)
	out.Transitioned = true
	tell(reason)
	return out, nil
}

// claimEndNotice is ClaimEndNotice for a td that may be nil or have nothing
// to tell. The caller sends the notice after AfterTerminal: Telegram hands a
// task's watchers to a descendant that still runs, and the cascade must have
// ended those first.
func claimEndNotice(td Teardown, taskID string) func(reason string) {
	if td != nil {
		if tell := td.ClaimEndNotice(taskID); tell != nil {
			return tell
		}
	}
	return func(string) {}
}

// ClosableStatuses are the statuses a person may close a task from, on every
// surface (scheduler.ValidateTransition, TriggerOperatorClose). The REST
// handler's own list left out FAILED, so each API and vornikctl close of a
// failed task answered 409 (GitHub #1541). Fresh slice per call.
func ClosableStatuses() []persistence.TaskStatus {
	return []persistence.TaskStatus{
		persistence.TaskStatusCompleted,
		persistence.TaskStatusAwaitingInput,
		persistence.TaskStatusAwaitingExternal,
		persistence.TaskStatusFailed,
	}
}

// Close performs the conditional CLOSED write from one of the statuses in
// from, then drives the parent unblock. A task that still waited ends here, so
// its end is told as a cancel's is; a COMPLETED or FAILED one was told when it
// finished (GitHub #1250). The two are separate writes, so the row and not an
// earlier read decides which it was.
func Close(ctx context.Context, repo Repo, td Teardown, taskID string, from []persistence.TaskStatus, opts persistence.TransitionOpts) (bool, error) {
	var waiting, finished []persistence.TaskStatus
	for _, s := range from {
		if s == persistence.TaskStatusCompleted || s == persistence.TaskStatusFailed {
			finished = append(finished, s)
		} else {
			waiting = append(waiting, s)
		}
	}
	var ended, moved bool
	var err error
	if len(waiting) > 0 {
		moved, err = repo.TransitionConditional(ctx, taskID, waiting, persistence.TaskStatusClosed, opts)
		ended = moved
	}
	if err == nil && !moved && len(finished) > 0 {
		moved, err = repo.TransitionConditional(ctx, taskID, finished, persistence.TaskStatusClosed, opts)
	}
	if err != nil || !moved || td == nil {
		return moved, err
	}
	tell := func(string) {}
	if ended {
		tell = claimEndNotice(td, taskID)
	}
	postCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), postWriteTimeout)
	defer cancel()
	td.NotifyChildTerminal(postCtx, taskID)
	tell(ClosedNotice)
	return true, nil
}

// AfterTerminal is what a terminal write owes once it moved the row: stop the
// live execution (CancelIfActive), drive the parent unblock
// (NotifyChildTerminal) and, when cascadeChildren is set, cancel the task's
// children. Cancel calls it after its CANCELLED write; the watchdog calls it,
// without the cascade, after its stuck-execution FAILED write (05-scheduler
// §4.12 C3, GitHub #142), so there is one teardown sequence, not two.
//
// Call it only when the caller's own write moved the row. The post-write
// calls run on a context detached from ctx, bounded by postWriteTimeout. td
// nil does nothing. The returned Outcome's Transitioned is false; the caller
// knows whether it transitioned.
func AfterTerminal(ctx context.Context, td Teardown, taskID string, cascadeChildren bool) Outcome {
	var out Outcome
	if td == nil {
		return out
	}
	had, terr := td.CancelIfActive(taskID)
	out.TornDown = had && terr == nil
	if had && terr != nil {
		out.TeardownErr = terr
	}
	postCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), postWriteTimeout)
	defer cancel()
	td.NotifyChildTerminal(postCtx, taskID)
	if cascadeChildren {
		td.CancelChildren(postCtx, taskID)
	}
	return out
}
