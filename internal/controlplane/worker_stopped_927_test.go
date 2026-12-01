package controlplane

import (
	"context"
	"testing"
	"time"
)

// GitHub #927 (design https://docs.vornik.io):
// a worker whose Run returned early (a missing dependency or disabled by
// config) never closed its Stopped channel, so a waiter blocked forever; the
// lazily created channel also raced between Run and Stopped (the 2026.11.8
// CI VM gate failure). A zero-value worker takes the missing-dependency
// return, the path the old code never signalled.
//
// Found at: e2e-lane (the CI VM gate's go test lane, 2026-11-26)
// Regression test at: unit (these tests, under -race in make test)
// Lower because: the interleaving is driven deterministically instead of
// waiting for a loaded host.
func TestWorkers_StoppedClosesOnEveryReturn_927(t *testing.T) {
	sh, tu, ca, cg := &SelfHealWorker{Interval: time.Hour}, &TuneWorker{Interval: time.Hour}, &CostAutoApplyWorker{Interval: time.Hour}, &CanaryGuardWorker{Interval: time.Hour}
	cases := []struct {
		name    string
		run     func(context.Context)
		stopped func() <-chan struct{}
	}{
		{"SelfHealWorker", sh.Run, sh.Stopped},
		{"TuneWorker", tu.Run, tu.Stopped},
		{"CostAutoApplyWorker", ca.Run, ca.Stopped},
		{"CanaryGuardWorker", cg.Run, cg.Stopped},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Stopped before Run: the waiter must get the channel Run closes.
			early := tc.stopped()
			done := make(chan struct{})
			go func() { tc.run(context.Background()); close(done) }()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("Run did not return for a worker with no dependencies")
			}
			for _, ch := range []<-chan struct{}{early, tc.stopped()} {
				select {
				case <-ch:
				case <-time.After(100 * time.Millisecond):
					t.Fatal("Stopped() was not closed after Run returned early")
				}
			}
		})
	}
}
