package agentbench

import "testing"

// GitHub #1062 E (agent-quality benchmark design, amendment 2026-12-10
// #1062 E): `bench agent learn` decides from the journals and learn.json, so
// a restarted script neither skips a tick nor repeats more than the one a
// crash interrupted.
func TestLearnDue_1062(t *testing.T) {
	tick := func(runs int) LearnEvent { return LearnEvent{Step: LearnStepTick, Runs: runs} }
	intent := func(runs int) LearnEvent { return LearnEvent{Step: LearnStepIntent, Runs: runs} }
	cases := []struct {
		name   string
		runs   int
		events []LearnEvent
		due    bool
		at     int
	}{
		{"fewer than N runs, no tick yet", 4, nil, false, 0},
		{"N runs, first tick", 5, nil, true, 5},
		{"9 runs after a tick at 5", 9, []LearnEvent{intent(5), tick(5)}, false, 0},
		{"10 runs after a tick at 5", 10, []LearnEvent{intent(5), tick(5)}, true, 10},
		{"12 runs after a tick at 5 (a batch overshot)", 12, []LearnEvent{intent(5), tick(5)}, true, 12},
		{"a crash after the intent: re-tick at its runs", 7, []LearnEvent{intent(5), tick(5), intent(10)}, true, 10},
		{"a stop at the freeze ends it", 40, []LearnEvent{intent(5), tick(5), {Step: LearnStepStop}}, false, 0},
	}
	for _, c := range cases {
		due, at, resume := LearnDue(c.runs, LearnState{Events: c.events}, 5)
		if due != c.due || (due && at != c.at) {
			t.Errorf("%s: due %v at %d, want %v at %d", c.name, due, at, c.due, c.at)
		}
		if c.name == "a crash after the intent: re-tick at its runs" && !resume {
			t.Errorf("%s: want resume of the pending intent", c.name)
		}
	}
}
