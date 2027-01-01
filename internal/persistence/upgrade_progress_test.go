package persistence

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"
)

// GitHub #1492: an upgrade tells that it starts, that it still runs and how it
// ended; a start with nothing to upgrade says nothing.
func TestUpgradeProgress_1492(t *testing.T) {
	run := func(every time.Duration, f func(p *UpgradeProgress, seen <-chan UpgradeEvent) error) []string {
		var got []string
		seen := make(chan UpgradeEvent, 1000)
		p := StartUpgradeProgress(WithUpgradeObserver(context.Background(), UpgradeObserver{Every: every, Notify: func(e UpgradeEvent) {
			got = append(got, e.Message+": "+e.Step)
			seen <- e
		}}))
		p.End(f(p, seen))
		return got
	}
	if got := run(0, func(p *UpgradeProgress, _ <-chan UpgradeEvent) error { p.Step("look", false); return nil }); len(got) != 0 {
		t.Errorf("nothing to upgrade, yet told: %q", got)
	}
	got := run(0, func(p *UpgradeProgress, _ <-chan UpgradeEvent) error {
		p.Step("one", true)
		p.Step("two", true)
		return nil
	})
	if want := []string{"started: one", "finished: two"}; !slices.Equal(got, want) {
		t.Errorf("told %q, want %q", got, want)
	}
	got = run(0, func(p *UpgradeProgress, _ <-chan UpgradeEvent) error {
		p.Step("one", true)
		return errors.New("disk full")
	})
	if want := []string{"started: one", "failed: one"}; !slices.Equal(got, want) {
		t.Errorf("told %q, want %q", got, want)
	}
	got = run(time.Millisecond, func(p *UpgradeProgress, seen <-chan UpgradeEvent) error {
		p.Step("wait", false)
		for e := range seen {
			if e.Step == "wait" {
				break
			}
		}
		return nil
	})
	if !slices.Contains(got, "still running: wait") || got[len(got)-1] != "finished: wait" {
		t.Errorf("a slow run told %q", got)
	}
	StartUpgradeProgress(context.Background()).End(nil) // no observer: no effect
}
