package backtest

// GitHub #1169 (trading-backtest-design.md, Amendment 2026-12-18, parts D
// and E): both sleeves on one account.

import (
	"bytes"
	"strings"
	"testing"

	"vornik.io/vornik/internal/trading/rules"
)

// traderOn is the trader fixture re-keyed onto the baseline fixture's sessions.
func traderOn(days []string) *History {
	src := fixture()
	h := &History{Regions: src.Regions, Earnings: src.Earnings,
		Bars: map[string]map[string]Bar{}, Scores: map[string]map[string]rules.Scorecard{}, Regimes: map[string]map[string]rules.Regime{}}
	for i, d := range days {
		s := sessions[i%len(sessions)]
		h.Sessions = append(h.Sessions, d)
		h.Bars[d], h.Scores[d], h.Regimes[d] = src.Bars[s], src.Scores[s], src.Regimes[s]
	}
	return h
}

func accountInput() AccountInput {
	pol := rules.DefaultPolicy()
	caps := Caps()
	return AccountInput{
		TraderID: "trader", BaselineID: "baseline",
		TraderPolicy: pol, TraderCaps: caps, TraderSleeve: []string{"AAPL", "SPY"},
		Baseline: hrConfig(), TraderHistory: traderOn(hrSessions), BaselineHistory: hrFixture(),
	}
}

func TestAccountReplayRefusesABaselinePause_1169(t *testing.T) {
	in := accountInput()
	in.BaselinePauseUSD = 100
	if err := AccountReport(&bytes.Buffer{}, in); err == nil || !strings.Contains(err.Error(), "daily_loss_pause_usd") {
		t.Fatalf("err %v, want a refusal naming daily_loss_pause_usd", err)
	}
}

func TestAccountReplayRefusesAHistoryOutsideTheSleeve_1169(t *testing.T) {
	in := accountInput()
	in.TraderSleeve = []string{"JPM", "SPY"}
	if err := AccountReport(&bytes.Buffer{}, in); err == nil || !strings.Contains(err.Error(), "sleeve") {
		t.Fatalf("err %v, want a refusal naming the sleeve", err)
	}
}

func TestPausesCausedByTheOtherSleeve_1169(t *testing.T) {
	own := map[string]float64{"d1": -100, "d2": -200, "d3": -100, "d4": 50}
	other := map[string]float64{"d1": -60, "d2": 100, "d3": -40, "d4": -300}
	caused, lifted := pausesCaused([]string{"d1", "d2", "d3", "d4", "d5"}, own, other, 150)
	// d1: own 100 < 150, net 160 >= 150: caused (pauses d2).
	// d2: own 200 pauses alone, net 100 does not: lifted (d3 trades).
	// d3: net 140: nothing. d4: own gain, net -250: caused (pauses d5).
	if strings.Join(caused, ",") != "d2,d5" || strings.Join(lifted, ",") != "d3" {
		t.Fatalf("caused %v lifted %v, want [d2 d5] and [d3]", caused, lifted)
	}
}

func TestAccountReportStatesWindowAndLimits_1169(t *testing.T) {
	var out bytes.Buffer
	if err := AccountReport(&out, accountInput()); err != nil {
		t.Fatal(err)
	}
	s := out.String()
	for _, want := range []string{
		"2026-01-02 to 2026-04-07", "## Per sleeve", "## Account", "## Coupling", "## Refreshes",
		"## Not modelled", "kill switch", "SPY bought", "| baseline |", "| trader |",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("report lacks %q", want)
		}
	}
}

// review-20261218-046a finding 2: an open position is marked net of its
// entry cost, as a closed one is net of both legs.
func TestTraderEquityChargesTheEntryCostOfAnOpenPosition_1169(t *testing.T) {
	pol := rules.DefaultPolicy()
	h := &History{Bars: map[string]map[string]Bar{"d1": {"X": {Close: 110}}}}
	res := Result{Positions: []Position{{Symbol: "X", EntrySession: "d1", Entry: 100, Qty: 10}}}
	got := traderEquity(res, h, []string{"d1"}, 1000, 2, pol)["d1"]
	want := 1000 + 10*(110-100) - 2*cost(10, 100, pol)
	if got != want {
		t.Fatalf("equity %v, want %v", got, want)
	}
}

// review-20261218-046a finding 6: a drop names its peak and trough sessions.
func TestMaxDropNamesItsPeakAndTrough_1169(t *testing.T) {
	eq := map[string]float64{"a": 100, "b": 120, "c": 90, "d": 115, "e": 95}
	d := maxDrop(eq, []string{"a", "b", "c", "d", "e"})
	if d.USD != 30 || d.Peak != "b" || d.Trough != "c" || d.Pct != 25 {
		t.Fatalf("drop %+v, want $30 (25%%) from b to c", d)
	}
}
