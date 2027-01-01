package persistence

import (
	"context"
	"sync"
	"time"
)

// UpgradeEvent is one thing to tell about a database upgrade.
type UpgradeEvent struct {
	// Message is a fixed text: "started", "still running", "finished", "failed".
	Message string
	Step    string // what runs now, or ran last
	Elapsed time.Duration
	Err     error // for "failed"
}

// UpgradeObserver is told about an upgrade while it runs. Until GitHub #1492
// an upgrade was silent, on a large database for minutes.
type UpgradeObserver struct {
	Every  time.Duration // how often "still running" comes
	Notify func(UpgradeEvent)
}

type upgradeObserverKey struct{}

// WithUpgradeObserver returns a context whose migrations report to o.
func WithUpgradeObserver(ctx context.Context, o UpgradeObserver) context.Context {
	return context.WithValue(ctx, upgradeObserverKey{}, o)
}

// UpgradeProgress reports one run of the migrations. Both database drivers
// use it. Without an observer in the context it does nothing.
type UpgradeProgress struct {
	observer UpgradeObserver
	start    time.Time
	stop     chan struct{}
	stopped  sync.WaitGroup

	mu    sync.Mutex
	step  string
	spoke bool // an event went out, so the end is told too
}

// StartUpgradeProgress begins the reports. The caller must call End.
func StartUpgradeProgress(ctx context.Context) *UpgradeProgress {
	o, ok := ctx.Value(upgradeObserverKey{}).(UpgradeObserver)
	if !ok || o.Notify == nil {
		return nil
	}
	p := &UpgradeProgress{observer: o, start: time.Now(), stop: make(chan struct{})}
	if o.Every > 0 {
		p.stopped.Add(1)
		go p.tick()
	}
	return p
}

func (p *UpgradeProgress) tick() {
	defer p.stopped.Done()
	t := time.NewTicker(p.observer.Every)
	defer t.Stop()
	for {
		select {
		case <-p.stop:
			return
		case <-t.C:
			p.mu.Lock()
			p.tell("still running", nil)
			p.mu.Unlock()
		}
	}
}

// Step names what runs now. changes is true for a step that upgrades the
// database; the first of them is told as the start. A run without one is not
// told, unless it takes long.
func (p *UpgradeProgress) Step(name string, changes bool) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.step = name
	if changes && !p.spoke {
		p.tell("started", nil)
	}
}

// End tells how the run ended.
func (p *UpgradeProgress) End(err error) {
	if p == nil {
		return
	}
	close(p.stop)
	p.stopped.Wait()
	p.mu.Lock()
	defer p.mu.Unlock()
	switch {
	case err != nil:
		p.tell("failed", err)
	case p.spoke:
		p.tell("finished", nil)
	}
}

func (p *UpgradeProgress) tell(message string, err error) {
	p.spoke = true
	p.observer.Notify(UpgradeEvent{Message: message, Step: p.step, Elapsed: time.Since(p.start), Err: err})
}
