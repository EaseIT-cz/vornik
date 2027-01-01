package missions

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
)

// A called task is COMPLETED a moment before its call is closed. A caller that
// parks in between wakes itself, finds the call open and parks again. When the
// call was closed between that look and that park, nobody woke the caller.
// Found as TestMissionCall_ALostWorktreeIsNotIgnored_1314 failing 2 of 25 runs
// on 2026-12-24.
func TestMissionCall_AResultJustAfterTheCallerLookedWakesIt_1338(t *testing.T) {
	w := newCallWorld(t)
	closing, looked := make(chan struct{}), make(chan struct{})
	callee, raced := "", atomic.Bool{}
	w.calls.at = func(point, task string) {
		switch point {
		case "dispatched": // the caller parks after the called task ended
			callee = task
			<-closing
		case "closing": // the call is closed after the caller looked
			close(closing)
			<-looked
		case "read":
			select {
			case <-closing:
			default:
				return
			}
			if !raced.CompareAndSwap(false, true) {
				return
			}
			close(looked)
			for w.exec.IsExecuting(callee) { // its wake-up finds a caller that runs
				time.Sleep(time.Millisecond)
			}
		}
	}
	m := w.start(StartParams{})
	w.model.then(create("review"))
	w.scan()
	own := w.only(m.ID)
	w.waitStatus(own.ID, persistence.TaskStatusCompleted)
	require.True(t, raced.Load())
}

// The scheduler gives the lease of a parked caller back after the caller
// parked. It wrote the status it had read before, so a wake-up in between was
// undone and the caller waited until the watchdog's next sweep. Found as
// TestMissionCall_AReviewInAnotherProject_1308 failing 3 of 36 loaded runs on
// 2026-12-25.
func TestMissionCall_GivingBackTheLeaseKeepsTheWakeUp_1338(t *testing.T) {
	w := newCallWorld(t)
	releasing := make(chan struct{})
	w.calls.at = func(point, _ string) {
		if point == "closing" {
			<-releasing
		}
	}
	raced := atomic.Bool{}
	w.mu.Lock()
	w.beforeRelease = func(id string) {
		if w.status(id) != persistence.TaskStatusWaitingForChildren || !raced.CompareAndSwap(false, true) {
			return
		}
		close(releasing)
		for w.status(id) == persistence.TaskStatusWaitingForChildren {
			time.Sleep(time.Millisecond)
		}
	}
	w.mu.Unlock()
	m := w.start(StartParams{})
	w.model.then(create("review"))
	w.scan()
	w.waitStatus(w.only(m.ID).ID, persistence.TaskStatusCompleted)
	require.True(t, raced.Load())
}
