package stopsignal

import (
	"sync"
	"testing"
	"time"
)

// GitHub #927 (design https://docs.vornik.io):
// nine workers created their stop channel lazily in two places with no
// synchronisation; the CI VM gate for 2026.11.8 failed on it (2026-11-26).
//
// Found at: e2e-lane (the CI VM gate's go test lane)
// Regression test at: unit (these tests, under -race in make test)
// Lower because: the interleaving is driven deterministically instead of
// waiting for a loaded host.

func closedWithin(t *testing.T, ch <-chan struct{}, d time.Duration) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(d):
		t.Fatal("the signal was not closed")
	}
}

func TestSignal_OneChannelWhoeverCallsFirst(t *testing.T) {
	for round := 0; round < 50; round++ {
		var s Signal
		var wg sync.WaitGroup
		chans := make(chan (<-chan struct{}), 16)
		for i := 0; i < 16; i++ {
			wg.Add(1)
			go func() { defer wg.Done(); chans <- s.C() }()
		}
		go s.Close()
		wg.Wait()
		close(chans)
		for ch := range chans {
			closedWithin(t, ch, 5*time.Second)
		}
	}
}

func TestSignal_CloseTwiceDoesNotPanic(t *testing.T) {
	var s Signal
	s.Close()
	s.Close()
	closedWithin(t, s.C(), time.Second)
}

func TestSignal_CloseBeforeFirstC(t *testing.T) {
	var s Signal
	s.Close() // must not close a nil channel
	closedWithin(t, s.C(), time.Second)
}

func TestSignal_ZeroValueWorks(t *testing.T) {
	var s Signal
	ch := s.C()
	select {
	case <-ch:
		t.Fatal("a fresh signal must be open")
	default:
	}
	if s.C() != ch {
		t.Fatal("C must return the same channel every time")
	}
	s.Close()
	closedWithin(t, ch, time.Second)
}
