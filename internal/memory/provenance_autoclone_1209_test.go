package memory

import (
	"context"
	"testing"
)

// GitHub #1209 (found at unit, 2026-12-20: CI full run 50664835039 on a
// 2-vCPU runner; locally 3 of 400 runs at -cpu 1,2): concurrent first
// ingests overshot MaxClones ("4 clones exist, limit 3"). Ensure used to
// release its reservation before writing the last-used marker, the only
// thing that makes a clone count (isClone). In that gap the clone was neither
// pending nor listed, so a concurrent reserve saw a free slot. This test
// drives that gap deterministically through the beforeCounted seam.
func TestAutoClones1209_ReservationHeldUntilTheCloneIsCounted(t *testing.T) {
	ctx := context.Background()
	r := &localCloneRunner{origin: newOrigin(t)}
	a := newAutoClones(t, r)
	a.MaxClones = 1
	var reservedDuringWindow, ran bool
	a.beforeCounted = func() {
		ran = true
		// The clone for scope a is complete but not yet countable. With
		// the limit at 1, its slot must still be held.
		if a.reserve("github.com/race/b|anonymous") {
			reservedDuringWindow = true
			a.release()
		}
	}
	if dir, reason := a.Ensure(ctx, "p", "github.com/race/a"); dir == "" {
		t.Fatalf("the first clone failed: %s", reason)
	}
	if !ran {
		t.Fatal("the seam never ran: the test does not reach the window")
	}
	if reservedDuringWindow {
		t.Fatal("a second clone was reserved while the first was complete but not yet counted: the limit can be overshot")
	}
	if n := len(a.List()); n != 1 {
		t.Fatalf("%d clones listed after the first Ensure, want 1", n)
	}
}

// A panic after the clone is made must not pin its reservation for the rest
// of the process (code review 6633 F1): the next clone still gets a slot.
func TestAutoClones1209_PanicDoesNotLeakTheReservation(t *testing.T) {
	ctx := context.Background()
	r := &localCloneRunner{origin: newOrigin(t)}
	a := newAutoClones(t, r)
	a.MaxClones = 1
	a.beforeCounted = func() { panic("injected") }
	func() {
		defer func() { _ = recover() }()
		a.Ensure(ctx, "p", "github.com/race/a")
	}()
	a.mu.Lock()
	pending := a.pending
	a.mu.Unlock()
	if pending != 0 {
		t.Fatalf("pending = %d after a panic in Ensure, want 0: the slot leaked", pending)
	}
}
