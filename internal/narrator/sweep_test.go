package narrator

import (
	"sync/atomic"
	"testing"
	"time"

	"vornik.io/vornik/internal/executor/livepubsub"
	"vornik.io/vornik/internal/persistence"
)

// TestSweepIdle_TerminalCompletion — the idle-poll fallback (no bus
// event exists for execution completion, per design non-goal #1)
// detects a terminal execution once it's gone quiet and emits the
// completion line, then tears down the per-execution state.
func TestSweepIdle_TerminalCompletion(t *testing.T) {
	torndown := make(chan string, 4)
	h := newTestHarness(t, func(n *Narrator) {
		n.onTeardown = func(id string) { torndown <- id }
	})
	seedRunningExecution(h)

	h.Sub.push(testExecID, livepubsub.KindStepStarted, livepubsub.StepStartedPayload{StepID: "s1", Role: "worker"})
	h.awaitLine(2 * time.Second) // the step-started line; drains it so it doesn't get mistaken for completion

	// Flip to terminal AFTER the state already exists — the sweep
	// samples status on its own cadence, not on a bus signal.
	h.Executions.set(testExecID, "proj-1", "task-1", persistence.ExecutionStatusCompleted)

	row := h.awaitLine(2 * time.Second)
	if row.Kind != persistence.ExecutionNarrationKindCompletion {
		t.Fatalf("Kind = %q, want completion", row.Kind)
	}
	select {
	case id := <-torndown:
		if id != testExecID {
			t.Errorf("torn-down execution = %q, want %q", id, testExecID)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("state was never torn down after the completion line")
	}
}

// TestSweepIdle_Failed_RendersFailureCompletion — a FAILED terminal
// status renders the "didn't complete successfully" branch.
func TestSweepIdle_Failed_RendersFailureCompletion(t *testing.T) {
	h := newTestHarness(t)
	seedRunningExecution(h)

	h.Sub.push(testExecID, livepubsub.KindStepStarted, livepubsub.StepStartedPayload{StepID: "s1", Role: "worker"})
	h.awaitLine(2 * time.Second)

	h.Executions.set(testExecID, "proj-1", "task-1", persistence.ExecutionStatusFailed)

	row := h.awaitLine(2 * time.Second)
	if row.Kind != persistence.ExecutionNarrationKindCompletion {
		t.Fatalf("Kind = %q, want completion", row.Kind)
	}
	if row.Text != "The task didn't complete successfully." {
		t.Errorf("Text = %q, want the failure completion line", row.Text)
	}
}

// TestSweepIdle_StillRunning_NoLineNoTeardown — while the execution
// is merely quiet (not terminal), the sweep leaves the state alone.
func TestSweepIdle_StillRunning_NoLineNoTeardown(t *testing.T) {
	torndown := make(chan string, 4)
	h := newTestHarness(t, func(n *Narrator) {
		n.onTeardown = func(id string) { torndown <- id }
	})
	seedRunningExecution(h)

	h.Sub.push(testExecID, livepubsub.KindStepStarted, livepubsub.StepStartedPayload{StepID: "s1", Role: "worker"})
	h.awaitLine(2 * time.Second)

	// No further events, status stays RUNNING — several sweep ticks
	// pass with no line and no teardown.
	h.expectNoLine(150 * time.Millisecond)
	select {
	case id := <-torndown:
		t.Fatalf("state must survive while the execution is still running; got teardown of %q", id)
	default:
	}
}

// TestSweepIdle_ForceTeardown_WhenExecutionUnresolvable bounds memory
// for an execution the lookup can no longer resolve (e.g. purged) —
// the state is dropped after ForceTeardown even with no completion
// line, mirroring livepubsub's own idle-stream eviction philosophy.
//
// GitHub #923: this test timed out once in 60 VM gate runs waiting for the
// first step line. The line is debounced (onStepStarted arms a timer), and
// the idle sweep also tears down a RUNNING execution once it has been idle
// for ForceTeardown (40 ms here). A debounce delivered ~20 ms late, as on a
// loaded runner, found the state gone and dropped the line, so awaitLine
// waited out its floor. The clock is now frozen (nowFn) until the line has
// landed, so no sweep can see the execution idle early, and every debounce
// here fires 200 ms late on purpose: with a real clock that delay loses the
// line every time (reproduced 3/3 on the old body).
// Found at: e2e-lane (VM gate for 0f12b8c06, 2026-11-25).
func TestSweepIdle_ForceTeardown_WhenExecutionUnresolvable(t *testing.T) {
	torndown := make(chan string, 4)
	base := time.Now()
	var advanced atomic.Int64 // nanoseconds the test has moved the clock on
	h := newTestHarness(t, func(n *Narrator) {
		n.ForceTeardown = 40 * time.Millisecond
		n.onTeardown = func(id string) { torndown <- id }
		n.nowFn = func() time.Time { return base.Add(time.Duration(advanced.Load())) }
		n.afterFunc = func(d time.Duration, f func()) *time.Timer {
			return time.AfterFunc(d+200*time.Millisecond, f) // a late debounce, as on a loaded runner
		}
	})
	seedRunningExecution(h)

	h.Sub.push(testExecID, livepubsub.KindStepStarted, livepubsub.StepStartedPayload{StepID: "s1", Role: "worker"})
	h.awaitLine(2 * time.Second)

	h.Executions.unset(testExecID)     // Get now fails ⇒ unresolvable
	advanced.Store(int64(time.Minute)) // now the execution is idle far past ForceTeardown

	select {
	case id := <-torndown:
		if id != testExecID {
			t.Errorf("torn-down execution = %q, want %q", id, testExecID)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("state was never torn down after ForceTeardown elapsed on an unresolvable execution")
	}
}
