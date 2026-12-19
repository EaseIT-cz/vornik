package rules

import "testing"

// GitHub #1158 (trading-backtest-design.md, Amendment 2026-12-17 A): the
// market brake's trend part is selectable; the default keeps SPYTrendOK.

func TestSPYGateValues_1158(t *testing.T) {
	up := Scorecard{LastClose: 110, SMA20: 105, SMA50: 104, SMA200: 100}
	rebound := Scorecard{LastClose: 90, SMA20: 85, SMA50: 88, SMA200: 100}
	earlyRebound := Scorecard{LastClose: 87, SMA20: 85, SMA50: 88, SMA200: 100}
	falling := Scorecard{LastClose: 80, SMA20: 85, SMA50: 88, SMA200: 100}
	nan20, nan50 := rebound, rebound
	nan20.SMA20, nan50.SMA50 = nanF(), nanF()
	for _, tc := range []struct {
		name, gate string
		spy        Scorecard
		want       bool
	}{
		{"live up", "", up, true},
		{"live rebound", "", rebound, false},
		{"recovery20 up", SPYGateRecovery20, up, true},
		{"recovery20 rebound", SPYGateRecovery20, rebound, true},
		{"recovery20 early", SPYGateRecovery20, earlyRebound, true},
		{"recovery20 falling", SPYGateRecovery20, falling, false},
		{"recovery20 NaN", SPYGateRecovery20, nan20, false},
		{"recovery50 rebound", SPYGateRecovery50, rebound, true},
		{"recovery50 early", SPYGateRecovery50, earlyRebound, false},
		{"recovery50 NaN", SPYGateRecovery50, nan50, false},
		{"unknown value", "recovery", up, false},
	} {
		zero := 0.0
		spy := tc.spy
		got := spyGate(Inputs{SPY: &spy, SPYReturn3: &zero}, Policy{MinSPYReturn3: -0.015, SPYGate: tc.gate}) == ""
		if got != tc.want {
			t.Errorf("%s: admitted=%v, want %v", tc.name, got, tc.want)
		}
		if tc.gate == "" && got != SPYTrendOK(spy) {
			t.Errorf("%s: the default gate differs from SPYTrendOK", tc.name)
		}
	}
	if DefaultPolicy().SPYGate != "" {
		t.Error("the default policy must keep the default gate")
	}
}

func TestRecoveryGateKeepsTheThreeSessionFloor_1158(t *testing.T) {
	spy, drop := Scorecard{LastClose: 90, SMA20: 85, SMA50: 88, SMA200: 100}, -0.02
	for _, gate := range []string{SPYGateRecovery20, SPYGateRecovery50} {
		if got := spyGate(Inputs{SPY: &spy, SPYReturn3: &drop}, Policy{MinSPYReturn3: -0.015, SPYGate: gate}); got != "spy_regime" {
			t.Errorf("%s: gate %q, want spy_regime", gate, got)
		}
	}
}

// Only an open that SPYTrendOK refuses takes the recovery stop and risk.
func TestRecoverySizingAppliesToRecoveryOpensOnly_1158(t *testing.T) {
	zero, ten := 0.0, 10
	decide := func(spy Scorecard) Entry {
		p := DefaultPolicy()
		p.SPYGate, p.Recovery = SPYGateRecovery20, RecoverySizing{StopATRMultiple: 1.5, RiskFraction: 0.5}
		d := Decide(Inputs{InSession: true, StateOK: true, SPY: &spy, SPYReturn3: &zero,
			Regimes: map[string]Regime{"us": {Label: "RISK_ON", Score: 1, Components: 6}},
			Candidates: []Candidate{{Symbol: "AAPL", Region: "us", Tick: 0.01, EarningsInSessions: &ten,
				Score:  &Scorecard{Total: 5, LastClose: 100, SMA20: 95, SMA50: 92, SMA200: 90, RSI14: 60, ATR14: 3},
				Hourly: &Hourly{Close: 100, SMA20: 99, RSI14: 55}, Quote: &Quote{Bid: 100, Ask: 100.02}}}},
			p, Caps{MaxRiskUSD: 75, MaxEntriesPerTick: 2, MaxPositions: 8, MaxGrossExposureUSD: 15000})
		if len(d.Entries) != 1 {
			t.Fatalf("want one entry, got %+v", d)
		}
		return d.Entries[0]
	}
	for _, tc := range []struct {
		name          string
		spy           Scorecard
		recovery      bool
		dist, maxRisk float64
	}{
		{"uptrend", Scorecard{LastClose: 110, SMA20: 105, SMA50: 104, SMA200: 100}, false, 6, 75},
		{"rebound", Scorecard{LastClose: 90, SMA20: 85, SMA50: 88, SMA200: 100}, true, 4.5, 37.5},
	} {
		e := decide(tc.spy)
		dist := e.Size.Entry - e.Size.Stop
		if e.Recovery != tc.recovery || dist < tc.dist-0.02 || dist > tc.dist+0.02 || e.Size.Qty*dist > tc.maxRisk {
			t.Errorf("%s: %+v, stop distance %.2f", tc.name, e, dist)
		}
	}
}
