package executor

import (
	"testing"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #1210: TestHeldRetries492_FailedAttemptReleaseRetried_1055's wait
// read the task's status, then its executions, as two reads: the initial
// QUEUED, then the execution the attempt created in between. So it saw
// "requeued" mid-attempt, then found no release error and its release seam
// unused (found at unit, 2026-12-20, CI full run 50673719448 on a 2-vCPU
// runner). This world moves one step per read, so the interleaving is
// deterministic: QUEUED with no execution, then LEASED with one, then QUEUED
// after the release. It assumes, as 04-queue-manager §6 states, that the
// lease is written before the execution row; if that order changed, this
// test would no longer guard the interleaving.
type stepWorld struct {
	step int
}

func (w *stepWorld) read() int { s := w.step; w.step++; return s }

func (w *stepWorld) executions() int {
	if w.read() == 0 {
		return 0
	}
	return 1
}

func (w *stepWorld) status() persistence.TaskStatus {
	switch w.read() {
	case 0:
		return persistence.TaskStatusQueued // created, not yet leased
	case 1:
		return persistence.TaskStatusLeased // the attempt is running
	default:
		return persistence.TaskStatusQueued // released after the attempt
	}
}

func TestRequeuedAfterAnAttempt_NeverTrueMidAttempt_1210(t *testing.T) {
	// The old order (status, then executions) is true on the initial QUEUED
	// paired with a count read after the attempt began.
	old := &stepWorld{}
	if old.status() != persistence.TaskStatusQueued || old.executions() < 1 {
		t.Fatal("the model does not reproduce the old false positive; the test proves nothing")
	}
	// The helper, polled as Eventually does, is true only once the world
	// has reached the post-release QUEUED.
	w := &stepWorld{}
	for poll := 0; poll < 5; poll++ {
		before := w.step
		if requeuedAfterAnAttempt(w.executions, w.status) {
			lastStep := w.step - 1 // the step this poll's reads stopped at
			if lastStep < 2 {
				t.Fatalf("poll %d: requeued reported at world step %d (before the release), from step %d", poll, lastStep, before)
			}
			return
		}
	}
	t.Fatal("the helper never saw the post-release QUEUED")
}
