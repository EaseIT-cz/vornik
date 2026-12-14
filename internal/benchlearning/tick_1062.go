package benchlearning

// GitHub #1062 E (agent-quality benchmark design, amendment 2026-12-10
// #1062 E): on a bench arm with bench.learning.instinct_every > 0 the harness
// drives the instinct worker every N warm-up tasks. These are the types the
// API route and the enterprise instinct subsystem share, so neither imports
// the other.

import (
	"context"
	"errors"
)

// TickReport is what one driven instinct tick did. Ran is false when the
// freeze skipped it.
type TickReport struct {
	Ran             bool  `json:"ran"`
	OutcomesScanned int   `json:"outcomes_scanned"`
	WindowCapped    bool  `json:"window_capped"`
	Extractions     int   `json:"extractions"`
	Applied         int   `json:"applied"`
	EvidenceAdded   int   `json:"evidence_added"`
	Distilled       int   `json:"distilled"`
	DurationMS      int64 `json:"duration_ms"`
}

// Ticker runs one driven instinct tick and waits for it.
type Ticker func(context.Context) (TickReport, error)

// ErrWorkerNotRunning means the instinct worker has stopped, so no tick can run.
var ErrWorkerNotRunning = errors.New("instinct worker is not running")

// ErrNotLeader means another replica runs the instinct worker.
var ErrNotLeader = errors.New("instinct worker is not the leader")
