package agentbench

// GitHub #1062 E (agent-quality benchmark design, amendment 2026-12-10
// #1062 E): on a bench arm whose instinct worker is driven every N warm-up
// tasks, `bench agent learn` decides when to tick from the journals and its
// own learn.json, so the decision survives a restart of the reproduce script.

import "time"

// Learn event steps, journaled in learn.json.
const (
	LearnStepIntent = "intent" // written before calling the tick route
	LearnStepTick   = "tick"   // the route's answer, against the intent's runs
	LearnStepStop   = "stop"   // the freeze: no tick follows
)

// LearnEvent is one step `bench agent learn` took.
type LearnEvent struct {
	At         time.Time `json:"at"`
	Step       string    `json:"step"`
	Runs       int       `json:"runs"` // completed warm-up runs the tick is for
	Ran        bool      `json:"ran,omitempty"`
	Outcomes   int       `json:"outcomesScanned,omitempty"`
	Capped     bool      `json:"windowCapped,omitempty"`
	Applied    int       `json:"applied,omitempty"`
	Evidence   int       `json:"evidenceAdded,omitempty"`
	Distilled  int       `json:"distilled,omitempty"`
	DurationMS int64     `json:"durationMs,omitempty"`
	Detail     string    `json:"detail,omitempty"`
}

// LearnState is learn.json.
type LearnState struct {
	Events []LearnEvent `json:"events"`
}

// LearnDue reports whether a tick is due at runs completed warm-up runs, and
// the run count to record it against. An intent with no tick after it is a
// tick a crash interrupted: it is due again at the intent's run count
// (resume true). Ticks are idempotent, so a repeat is safe and a skip would
// lose a learning chance. After a stop, nothing is due.
func LearnDue(runs int, st LearnState, every int) (due bool, at int, resume bool) {
	if every <= 0 {
		return false, 0, false
	}
	last := 0
	for i, e := range st.Events {
		switch e.Step {
		case LearnStepStop:
			return false, 0, false
		case LearnStepTick:
			last = e.Runs
		case LearnStepIntent:
			if i == len(st.Events)-1 {
				return true, e.Runs, true
			}
		}
	}
	if runs-last >= every {
		return true, runs, false
	}
	return false, 0, false
}

// LearnTotals sums the ticks for the arm's report.
func LearnTotals(st LearnState) (ticks, distilled, capped int, seconds float64) {
	for _, e := range st.Events {
		if e.Step != LearnStepTick || !e.Ran {
			continue
		}
		ticks++
		distilled += e.Distilled
		if e.Capped {
			capped++
		}
		seconds += float64(e.DurationMS) / 1000
	}
	return ticks, distilled, capped, seconds
}
