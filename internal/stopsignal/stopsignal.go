// Package stopsignal is the one way a background worker tells a waiter that
// its Run has returned (GitHub #927, design
// https://docs.vornik.io).
//
// Nine workers created a stop channel lazily in both Run and Stopped with no
// synchronisation (a data race that failed a release gate), never closed it
// when Run returned early, and panicked on a second Run; IngestWorker made
// its channel in its constructor and panicked on a second Stop. A Signal
// fixes all of them: one channel whoever asks first, closed exactly once.
package stopsignal

import "sync"

// Signal is a channel closed once, when its owner's Run has returned. The
// zero value is ready to use, and C and Close are safe to call concurrently.
// A Signal must not be copied after first use (it holds sync.Once).
type Signal struct {
	createOnce sync.Once
	closeOnce  sync.Once
	ch         chan struct{}
}

// C returns the one channel, created on first use. After Close it is
// closed, so a waiter never blocks.
func (s *Signal) C() <-chan struct{} {
	s.createOnce.Do(s.create)
	return s.ch
}

// Close closes the channel once; later calls do nothing. It creates the
// channel first, so Close before any C does not close a nil channel.
func (s *Signal) Close() {
	s.createOnce.Do(s.create)
	s.closeOnce.Do(func() { close(s.ch) })
}

func (s *Signal) create() { s.ch = make(chan struct{}) }
