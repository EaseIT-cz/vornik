package executor_test

import (
	"context"
	"testing"
	"time"

	"vornik.io/vornik/internal/executor"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/taintlineage"
)

// slowNotice is a chat service that is slow after the question is out: the
// task already waits for the answer, its run has not ended yet.
type slowNotice time.Duration

func (d slowNotice) NotifySteeringRequired(context.Context, *persistence.Task, string) {
	time.Sleep(time.Duration(d))
}

// An answer that comes while the question is still being sent to another chat
// must run the task on. The scheduler met the old run and counted "already
// being executed" as a failed attempt; on the last attempt the task ended
// FAILED. Found in CI (executor-e2e) on 2026-12-25, by a run that ended late.
func TestAnswerBeforeTheOldRunHasEnded_RunsTheTaskOn(t *testing.T) {
	w := newReviewWorld(t, taintlineage.ModeEnforce, same, executor.WithSteeringNotifier(slowNotice(500*time.Millisecond)))
	w.rested(w.settle(), parkedStatus, 1, 0)
	w.rested(w.allow(), doneStatus, 2, 1)
}
