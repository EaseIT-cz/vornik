package backtest

// GitHub #1169 (trading-backtest-design.md, Amendment 2026-12-18): the
// trader's daily-loss pause reads the account's net realised P&L, so the
// other sleeve's P&L on session i-1 joins the trader's own.

import (
	"testing"

	"vornik.io/vornik/internal/trading/rules"
)

// firstEntry is the session of the first entry, or "" when none.
func firstEntry(res Result) string {
	if len(res.Positions) == 0 {
		return ""
	}
	return res.Positions[0].EntrySession
}

func TestOtherSleeveLossPausesTheNextSession_1169(t *testing.T) {
	h := fixture()
	// No entry on session 0: its open is 2.5% above the last close.
	h.Bars[sessions[0]]["AAPL"] = Bar{Open: 102.5, High: 103, Low: 102, Close: 102.5}
	runOther := func(other map[string]float64) string {
		return firstEntry(Run(h, Variant{OtherPnL: other}, rules.DefaultPolicy(), Caps(), 0))
	}
	if got := runOther(nil); got != sessions[1] {
		t.Fatalf("no other sleeve: first entry %q, want %s", got, sessions[1])
	}
	for _, tc := range []struct {
		name  string
		other float64
		want  string
	}{
		{"a loss at the pause blocks the next session", -150, sessions[2]},
		{"a loss above it blocks", -400, sessions[2]},
		{"a loss below it does not", -149.99, sessions[1]},
		{"a gain does not", 500, sessions[1]},
	} {
		if got := runOther(map[string]float64{sessions[0]: tc.other}); got != tc.want {
			t.Errorf("%s: first entry %q, want %s", tc.name, got, tc.want)
		}
	}
}

func TestAnEmptyOtherSleeveChangesNothing_1169(t *testing.T) {
	h := fixture()
	h.Bars[sessions[1]]["AAPL"] = Bar{Open: 99, High: 99.5, Low: 90, Close: 95}
	a := Run(h, Variant{}, rules.DefaultPolicy(), Caps(), 1)
	b := Run(h, Variant{OtherPnL: map[string]float64{}}, rules.DefaultPolicy(), Caps(), 1)
	if len(a.Positions) != len(b.Positions) || a.Entries != b.Entries {
		t.Fatalf("alone %d entries, with an empty other sleeve %d", a.Entries, b.Entries)
	}
	for i := range a.Positions {
		if a.Positions[i] != b.Positions[i] {
			t.Fatalf("position %d differs: %+v vs %+v", i, a.Positions[i], b.Positions[i])
		}
	}
}
