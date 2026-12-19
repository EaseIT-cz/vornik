package backtest

// GitHub #1169 (trading-backtest-design.md, Amendment 2026-12-18, part C):
// the hold-and-refresh replay follows the live handler on daily bars.

import (
	"math"
	"strings"
	"testing"

	"vornik.io/vornik/internal/trading"
)

var hrSessions = []string{"2026-01-02", "2026-01-05", "2026-01-06", "2026-01-07", "2026-04-01", "2026-04-02", "2026-04-06", "2026-04-07"}

// hrFixture: flat bars (A 10, B 20, C 30, SPY 50); refresh one on the first
// session names A and B (one empty slot, so SPY fills it), refresh two names
// A, B and C (no empty slot).
func hrFixture() *BaselineHistory {
	h := &BaselineHistory{Sessions: hrSessions, Bars: map[string]map[string]Bar{},
		Refreshes: []Refresh{
			{Session: hrSessions[0], Targets: []string{"A", "B"}},
			{Session: hrSessions[4], Targets: []string{"A", "B", "C"}},
		}}
	for _, s := range hrSessions {
		h.Bars[s] = map[string]Bar{}
		for sym, px := range map[string]float64{"A": 10, "B": 20, "C": 30, "SPY": 50} {
			h.Bars[s][sym] = Bar{Open: px, High: px, Low: px, Close: px}
		}
	}
	return h
}

func hrConfig() trading.HoldRefresh {
	return trading.HoldRefresh{Enabled: true, Slots: 3, CapitalUSD: 300, StopPct: 0.25, Filler: "SPY"}
}

func describe(ps []Position) string {
	var b strings.Builder
	for _, p := range ps {
		b.WriteString(p.Symbol + " " + p.EntrySession + "→" + p.ExitSession + " " + p.Reason + "; ")
	}
	return b.String()
}

func TestHoldRefreshFollowsTheHandler_1169(t *testing.T) {
	h := hrFixture()
	h.Bars[hrSessions[2]]["B"] = Bar{Open: 20, High: 20, Low: 14, Close: 16} // B stops at 15.01
	h.Bars[hrSessions[5]]["A"] = Bar{Open: 10, High: 10, Low: 7, Close: 8}   // A, held from refresh one, stops at 7.50
	h.Bars[hrSessions[6]]["C"] = Bar{Open: 20, High: 21, Low: 19, Close: 20} // C gaps through 22.51
	delete(h.Bars[hrSessions[6]], "B")                                       // B has no bar: kept
	res, err := RunHoldRefresh(h, hrConfig(), 0)
	if err != nil {
		t.Fatal(err)
	}
	type want struct {
		sym, in, out, reason   string
		entry, qty, stop, exit float64
	}
	wants := []want{
		{"A", hrSessions[0], hrSessions[5], "stop", 10, 10, 7.5, 7.5},
		{"B", hrSessions[0], hrSessions[2], "stop", 20, 4, 15.01, 15.01},
		{"SPY", hrSessions[0], hrSessions[4], "refresh", 50, 1, 37.53, 50},
		// B: stopped since refresh one, so not bought on sessions 3 and 4 of
		// that refresh; bought again at refresh two.
		{"B", hrSessions[4], "", "", 20, 4, 15.01, 0},
		{"C", hrSessions[4], hrSessions[6], "stop_gap", 30, 3, 22.51, 20},
		// A was bought before refresh two, so live buys it again at once.
		{"A", hrSessions[6], "", "", 10, 10, 7.5, 0},
	}
	if len(res.Positions) != len(wants) {
		t.Fatalf("positions: %s", describe(res.Positions))
	}
	for i, w := range wants {
		p := res.Positions[i]
		if p.Symbol != w.sym || p.EntrySession != w.in || p.ExitSession != w.out || p.Reason != w.reason ||
			p.Entry != w.entry || p.Qty != w.qty || p.Stop != w.stop || p.Exit != w.exit {
			t.Errorf("position %d: %+v, want %+v", i, p, w)
		}
	}
	for s, v := range map[string]float64{hrSessions[2]: 4 * (15.01 - 20), hrSessions[5]: 10 * (7.5 - 10), hrSessions[6]: 3 * (20.0 - 30)} {
		if math.Abs(res.RealisedBySession[s]-v) > 1e-9 {
			t.Errorf("realised on %s: %v, want %v", s, res.RealisedBySession[s], v)
		}
	}
	// The last session: cash plus A, B (marked at its last close, 20) and nothing else.
	last := res.EquityBySession[hrSessions[7]]
	wantEq := 300 + 4*(15.01-20) + 10*(7.5-10) + 3*(20.0-30)
	if math.Abs(last-wantEq) > 1e-9 {
		t.Errorf("final equity %v, want %v", last, wantEq)
	}
}

func TestHoldRefreshBuysNothingFromAStaleList_1169(t *testing.T) {
	h := hrFixture()
	h.Refreshes = h.Refreshes[:1]
	h.Refreshes[0].Session = "2025-09-01" // more than 100 days before 2026-01-02
	res, err := RunHoldRefresh(h, hrConfig(), 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Positions) != 0 {
		t.Fatalf("bought from a stale list: %s", describe(res.Positions))
	}
}

func TestHoldRefreshNeedsARefreshAtTheStart_1169(t *testing.T) {
	h := hrFixture()
	h.Refreshes = h.Refreshes[1:]
	if _, err := RunHoldRefresh(h, hrConfig(), 0); err == nil {
		t.Fatal("want an error: no refresh on or before the first session")
	}
}

func TestLoadBaseline_1169(t *testing.T) {
	in := `{"kind":"meta","start":"2026-01-02","end":"2026-01-05","members_sha256":"ab","exclude":["NVDA","TSLA"]}
{"kind":"refresh","session":"2026-01-02","targets":["A"],"members":503,"fetched":500,"missing":["X","Y","Z"]}
{"kind":"bar","session":"2026-01-02","symbol":"SPY","open":1,"high":2,"low":0.5,"close":1.5,"volume":10}
{"kind":"bar","session":"2026-01-02","symbol":"A","open":3,"high":4,"low":2,"close":3,"volume":10}
{"kind":"bar","session":"2026-01-05","symbol":"SPY","open":1,"high":2,"low":0.5,"close":1.5,"volume":10}
`
	h, err := LoadBaseline(strings.NewReader(in))
	if err != nil {
		t.Fatal(err)
	}
	if len(h.Sessions) != 2 || h.Sessions[1] != "2026-01-05" {
		t.Fatalf("sessions %v", h.Sessions)
	}
	if len(h.Refreshes) != 1 || h.Refreshes[0].Targets[0] != "A" || h.Refreshes[0].Members != 503 || len(h.Refreshes[0].Missing) != 3 {
		t.Fatalf("refreshes %+v", h.Refreshes)
	}
	if h.Bars["2026-01-02"]["A"].Close != 3 || h.MembersSHA != "ab" {
		t.Fatalf("bars or meta not read: %+v %q", h.Bars["2026-01-02"], h.MembersSHA)
	}
}
