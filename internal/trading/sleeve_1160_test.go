package trading

import (
	"testing"
	"time"
)

// A sleeve's tick sees only its own positions: held set, position count and
// gross exposure (GitHub #1160). Without the sleeve the book is the whole
// account, as before.
func TestSleeveView_EngineCountsOnlyTheSleeve(t *testing.T) {
	account := `{"realised_pl_day_usd":-12,"positions":[{"symbol":"JPM","qty":2,"market_value":400},{"symbol":"AAPL","qty":5,"market_value":1000},{"symbol":"GOOG","qty":0,"market_value":0}]}`
	calls := []ToolCall{{Name: "mcp__broker__get_account_summary", Output: account, OK: true}, {Name: "mcp__broker__get_account_summary", Output: "not json", OK: true}}
	policy := EntryPolicy{Enabled: true, Sleeve: true, AllowedSymbols: []string{"JPM", "MSFT"}}
	now := time.Date(2026, 12, 17, 16, 0, 0, 0, time.UTC)

	whole := ShadowInputs(calls[:1], policy.AllowedSymbols, now, 0.01)
	if whole.Positions != 2 || whole.GrossExposureUSD != 1400 {
		t.Fatalf("whole account: positions %d, gross %.0f; want 2 and 1400", whole.Positions, whole.GrossExposureUSD)
	}
	view := SleeveView(calls, policy)
	if view[1].Output != "not json" {
		t.Fatalf("an unreadable snapshot must stay unreadable, got %q", view[1].Output)
	}
	in := ShadowInputs(view[:1], policy.AllowedSymbols, now, 0.01)
	if in.Positions != 1 || !in.Held["JPM"] || in.Held["AAPL"] || in.GrossExposureUSD != 400 || in.RealizedLossTodayUSD != 12 || !in.StateOK {
		t.Fatalf("sleeve: positions %d, held %v, gross %.0f, loss %.0f, state %v", in.Positions, in.Held, in.GrossExposureUSD, in.RealizedLossTodayUSD, in.StateOK)
	}
	if calls[0].Output != account {
		t.Fatal("SleeveView changed its input")
	}
	policy.Sleeve = false
	if got := SleeveView(calls, policy); got[0].Output != account {
		t.Fatal("without a sleeve the calls must be unchanged")
	}
}

// The evidence gate asks a sleeve for a holdings review of its own symbols
// only: a position of another sleeve needs no entry.
func TestSleeveView_EvidenceGateReviewsOnlyTheSleeve(t *testing.T) {
	account := `{"positions":[{"symbol":"AAPL","qty":5,"market_value":1000}]}`
	calls := []ToolCall{{Name: "mcp__broker__get_account_summary", Output: account, OK: true},
		{Name: "mcp__ta__scorecard", Input: `{"symbol":"SPY","region":"us"}`, Output: `{"symbol":"SPY","last_close":1,"sma50":1}`, OK: true},
		{Name: "mcp__ta__scorecard", Input: `{"symbol":"JPM","region":"us"}`, Output: `{"symbol":"JPM","last_close":1,"sma50":1}`, OK: true}}
	cfg := AnalysisEvidence{Enabled: true, BenchmarkSymbols: []string{"SPY"}}
	policy := EntryPolicy{Enabled: true, Sleeve: true, AllowedSymbols: []string{"JPM"}}
	result := []byte(`{"proposals":[],"holdings_review":[]}`)
	if r := CheckAnalysisEvidence(result, calls, cfg, policy.AllowedSymbols, nil); r == nil {
		t.Fatal("whole account: a held AAPL with no review entry must be refused")
	}
	if r := CheckAnalysisEvidence(result, SleeveView(calls, policy), cfg, policy.AllowedSymbols, nil); r != nil {
		t.Fatalf("sleeve: refused with %s: %s", r.Reason, r.Detail)
	}
}

// Review finding 2026-12-17: a snapshot the filter cannot read used to pass
// through whole, so the sleeve's readers saw the entire account. It is now
// a failed read.
func TestSleeveView_AnUnreadableSnapshotIsAFailedRead(t *testing.T) {
	policy := EntryPolicy{Enabled: true, Sleeve: true, AllowedSymbols: []string{"JPM"}}
	for name, output := range map[string]string{
		"not json":             "not json",
		"positions not a list": `{"positions":{"AAPL":5}}`,
		"row without a symbol": `{"positions":[{"symbol":"JPM","qty":1},{"qty":5}]}`,
	} {
		view := SleeveView([]ToolCall{{Name: "mcp__broker__get_account_summary", Output: output, OK: true}}, policy)
		if view[0].OK || view[0].Output != output {
			t.Errorf("%s: want a failed read with the output unchanged, got OK=%v %q", name, view[0].OK, view[0].Output)
		}
	}
	flat := SleeveView([]ToolCall{{Name: "mcp__broker__get_account_summary", Output: `{"equity_usd":1}`, OK: true}}, policy)
	if !flat[0].OK {
		t.Error("a snapshot with no positions key is a readable, flat book")
	}
}
