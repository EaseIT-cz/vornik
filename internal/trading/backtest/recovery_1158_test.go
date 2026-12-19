package backtest

import (
	"bytes"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/trading/rules"
)

// GitHub #1158: the recovery gate and the same-day exit
// (trading-backtest-design.md, Amendment 2026-12-17).

// rebound is SPY below its SMA200 and above its SMA20 and SMA50.
func rebound() rules.Scorecard {
	return rules.Scorecard{LastClose: 90, SMA20: 85, SMA50: 88, SMA200: 100, RSI14: 60, ATR14: 1}
}

func reboundFixture() *History {
	h := fixture()
	for _, s := range sessions {
		h.Scores[s]["SPY"] = rebound()
	}
	return h
}

func TestRecoveryVariantEntersWhereLiveDoesNot_1158(t *testing.T) {
	h := reboundFixture()
	if n := run(h, Variant{}).Entries; n != 0 {
		t.Fatalf("live gate: %d entries below SMA200, want 0", n)
	}
	res := run(h, Variant{SPYGate: rules.SPYGateRecovery20})
	if res.Entries == 0 {
		t.Fatal("recovery20 must enter")
	}
}

func TestStopATRVariantMovesTheStop_1158(t *testing.T) {
	h := fixture()
	for _, s := range sessions {
		sc := good()
		sc.ATR14 = 2.5 // 1.5 and 2 ATR are both above the 3% minimum
		sc.LastClose = 100
		h.Scores[s]["AAPL"] = sc
	}
	dist := func(v Variant) float64 { p := run(h, v).Positions[0]; return p.Entry - p.InitialStop }
	two, oneHalf := dist(Variant{}), dist(Variant{StopATR: 1.5})
	if math.Abs(two-5) > 0.1 || math.Abs(oneHalf-3.75) > 0.1 {
		t.Fatalf("stop distances %.2f and %.2f, want 5 and 3.75", two, oneHalf)
	}
}

func TestSameDayExit_1158(t *testing.T) {
	h := fixture()
	h.Bars[sessions[0]]["AAPL"] = Bar{Open: 100, High: 102, Low: 99, Close: 101}
	h.Bars[sessions[1]]["AAPL"] = Bar{Open: 100, High: 101, Low: 90, Close: 100}
	res := run(h, Variant{SameDay: true})
	if len(res.Positions) != len(sessions) {
		t.Fatalf("%d trades, want one a session: no cooldown and no window", len(res.Positions))
	}
	first, second := res.Positions[0], res.Positions[1]
	if first.Exit != 101 || first.ExitSession != sessions[0] || first.Reason != "close" {
		t.Fatalf("first %+v, want out at the close 101", first)
	}
	if second.Exit != second.InitialStop || second.Reason != "stop" {
		t.Fatalf("second %+v, want out at the stop", second)
	}
}

func monthTrades(month string, rs ...float64) []Position {
	var out []Position
	for i, r := range rs {
		out = append(out, Position{EntrySession: fmt.Sprintf("%s-%02d", month, i+1), ExitSession: month + "-28", R: r})
	}
	return out
}

func TestMonthBootstrapDrawsWholeMonths_1158(t *testing.T) {
	// Two months: all +1 or all -1. Whole months can only average -1, 0, 1.
	ps := append(monthTrades("2024-01", 1, 1, 1, 1), monthTrades("2024-02", -1, -1, -1, -1)...)
	a, b := MonthBootstrap(ps, 2000, 1), MonthBootstrap(ps, 2000, 1)
	if a != b {
		t.Fatal("not seeded")
	}
	if a[0] != -1 || a[1] != 0 || a[2] != 1 {
		t.Fatalf("percentiles %v, want -1 0 1: a month's trades were split", a)
	}
	// Weighted by trades: drawing both months gives (4*1 - 1)/5, not 0.
	if m := MonthBootstrap(append(monthTrades("2024-01", 1, 1, 1, 1), monthTrades("2024-02", -1)...), 2000, 1)[1]; math.Abs(m-0.6) > 1e-9 {
		t.Fatalf("median %v, want 0.6: months weigh by their trades", m)
	}
	if MonthBootstrap(nil, 2000, 1) != ([3]float64{}) {
		t.Fatal("no trades must give zeros")
	}
}

func TestRecoveryGridAndLiveRule_1158(t *testing.T) {
	seen := map[string]bool{}
	for _, v := range recoveryGrid() {
		seen[v.Name] = true
		if v.BlockLongAtScore != -2 || v.SPYGate == "" {
			t.Errorf("%+v: want the live regime gate and a recovery gate", v)
		}
	}
	if len(seen) != 8 {
		t.Fatalf("%d settings, want 8", len(seen))
	}
	if live := liveRule(); live.BlockLongAtScore != -2 || live.SPYGate != "" || live.TrailATR != 0 || live.StopATR != 0 {
		t.Fatalf("live rule %+v", live)
	}
}

// passing is a judgement that meets all seven conditions.
func passing() recoveryJudgement {
	return recoveryJudgement{edge: edge{N: 40, Months: 12, Mean: 0.3, P5: 0.1, Mean2x: 0.2, MeanWithoutBest3: 0.05, MeanWithoutBestYear: 0.05},
		TotalR2x: 30, LiveTotalR2x: 20, MaxDD: 12, LiveMaxDD: 10}
}

func TestEachRecoveryConditionFailsAlone_1158(t *testing.T) {
	if v := verdict(passing().conditions()); v != "pass" {
		t.Fatalf("control: %s", v)
	}
	for name, tc := range map[string]struct {
		set  func(*recoveryJudgement)
		want string
	}{
		"1 trades":       {func(j *recoveryJudgement) { j.N = 29 }, "not enough trades"},
		"1 months":       {func(j *recoveryJudgement) { j.Months = 7 }, "not enough trades"},
		"2 p5":           {func(j *recoveryJudgement) { j.P5 = 0 }, "fail"},
		"2 edge":         {func(j *recoveryJudgement) { j.Mean = 0.099 }, "fail"},
		"3 costs":        {func(j *recoveryJudgement) { j.Mean2x = 0 }, "fail"},
		"4 best three":   {func(j *recoveryJudgement) { j.MeanWithoutBest3 = 0 }, "fail"},
		"5 best year":    {func(j *recoveryJudgement) { j.MeanWithoutBestYear = 0 }, "fail"},
		"6 total":        {func(j *recoveryJudgement) { j.TotalR2x = 19.9 }, "fail"},
		"7 drawdown":     {func(j *recoveryJudgement) { j.MaxDD = 12.6 }, "fail"},
		"NaN never pass": {func(j *recoveryJudgement) { j.P5 = math.NaN() }, "fail"},
	} {
		j := passing()
		tc.set(&j)
		if got := verdict(j.conditions()); got != tc.want {
			t.Errorf("%s: %s, want %s", name, got, tc.want)
		}
	}
}

func TestOnlyReboundEntriesAreJudged_1158(t *testing.T) {
	h := reboundFixture()
	inTrend := rebound()
	inTrend.SMA50, inTrend.SMA200 = 84, 80 // same close, so the three-session floor stays quiet
	h.Scores[sessions[0]]["SPY"] = inTrend
	for _, p := range recoveryEntries(h, run(h, Variant{SPYGate: rules.SPYGateRecovery20, SameDay: true})) {
		if p.EntrySession == sessions[0] {
			t.Fatal("an entry with SPY in trend is not a recovery entry")
		}
	}
	if len(recoveryEntries(h, run(h, Variant{SPYGate: rules.SPYGateRecovery20, SameDay: true}))) != len(sessions)-1 {
		t.Fatal("every entry below SMA200 is a recovery entry")
	}
}

// longRebound is 200 weekday sessions in a rebound. Every fourth session's
// low is the given one, so a low below the stop closes the open trade there.
func longRebound(low float64) *History {
	h := fixture()
	h.Sessions = nil
	for d := time.Date(2022, 1, 3, 0, 0, 0, 0, time.UTC); len(h.Sessions) < 200; d = d.AddDate(0, 0, 1) {
		if d.Weekday() == time.Saturday || d.Weekday() == time.Sunday {
			continue
		}
		s, bar := d.Format(time.DateOnly), Bar{Open: 100, High: 100.5, Low: 99.5, Close: 100}
		if len(h.Sessions)%4 == 0 {
			bar.Low = low
		}
		h.Sessions = append(h.Sessions, s)
		h.Bars[s] = map[string]Bar{"AAPL": bar}
		h.Scores[s] = map[string]rules.Scorecard{"AAPL": good(), "SPY": rebound()}
		h.Regimes[s] = map[string]rules.Regime{"us": {Label: "RISK_ON", Score: 1, Components: 6}}
	}
	h.Earnings["AAPL"] = []string{"2030-01-30"}
	return h
}

func TestChoiceReadsTheTuningFileOnly_1158(t *testing.T) {
	report := func(holdout *History) string {
		var b bytes.Buffer
		if err := RecoveryReport(&b, longRebound(90), holdout, RecoveryOptions{Bootstrap: 200, Seed: 1, TuneSHA: "aa", HoldoutSHA: "bb"}); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	a, b := report(longRebound(90)), report(longRebound(99))
	tuneA, holdA, ok := strings.Cut(a, "## Holdout")
	tuneB, holdB, _ := strings.Cut(b, "## Holdout")
	if holdA == holdB {
		t.Fatal("control: the two holdouts must give different results")
	}
	if !ok || tuneA != tuneB {
		t.Fatal("the tuning section and the choice must not depend on the holdout")
	}
	chosen := ""
	for _, line := range strings.Split(tuneA, "\n") {
		if rest, found := strings.CutPrefix(line, "Chosen: "); found {
			chosen = strings.TrimSuffix(rest, ".")
		}
	}
	if chosen == "" {
		t.Fatalf("no choice printed:\n%s", tuneA)
	}
	for _, v := range recoveryGrid() {
		if v.Name != chosen && strings.Contains(holdA, v.Name) {
			t.Errorf("the holdout section names the unchosen setting %s", v.Name)
		}
	}
	if !strings.Contains(a, "SHA-256 aa") || !strings.Contains(a, "SHA-256 bb") {
		t.Error("the report must print both files' hashes")
	}
}

func TestWithoutBest_1158(t *testing.T) {
	ps := []Position{{EntrySession: "2009-04-01", R: 9}, {EntrySession: "2009-05-01", R: 3},
		{EntrySession: "2011-11-01", R: 4}, {EntrySession: "2011-12-01", R: -2}, {EntrySession: "2016-04-01", R: -1}}
	if got := mean(withoutBestTrades(ps, 3)); got != -1.5 {
		t.Errorf("without the three best: %v, want -1.5", got)
	}
	if got := mean(withoutBestYear(ps)); math.Abs(got-1.0/3) > 1e-9 {
		t.Errorf("without 2009: %v, want 1/3", got)
	}
	if ps[0].R != 9 {
		t.Error("the caller's order changed")
	}
}

func TestRealizedDrawdownFollowsExits_1158(t *testing.T) {
	// Entry order +2 -1 +2 -1 falls by 1; by exit both losses come together.
	ps := []Position{{ExitSession: "2020-01-02", R: 2}, {ExitSession: "2020-01-05", R: -1},
		{ExitSession: "2020-01-03", R: 2}, {ExitSession: "2020-01-06", R: -1}}
	if got := realizedDD(ps); got != 2 {
		t.Fatalf("drawdown %v, want 2", got)
	}
}

// The live broker trails the stop (found 2026-12-17 on the running broker):
// the replay must be able to say what that exit does.
func TestBrokerTrailFollowsThePeak_1158(t *testing.T) {
	h := longRebound(99)
	for i, s := range h.Sessions {
		c := 100 + float64(min(i, 40))
		bar := Bar{Open: c, High: c + 0.5, Low: c - 0.5, Close: c}
		if i > 41 {
			bar = Bar{Open: 125, High: 125.5, Low: 124.5, Close: 125} // 11 percent under the peak, above SMA50
		}
		sc := good()
		sc.LastClose, sc.SMA20, sc.SMA50 = bar.Open, bar.Open-2, bar.Open-5
		h.Bars[s] = map[string]Bar{"AAPL": bar}
		h.Scores[s]["AAPL"] = sc
		spy := good()
		h.Scores[s]["SPY"] = spy
	}
	p := rules.DefaultPolicy()
	fixed, trail := Run(h, Variant{}, p, Caps(), 0), Run(h, Variant{BrokerTrail: true}, p, Caps(), 0)
	if len(fixed.Positions) != 1 || fixed.Positions[0].Closed() {
		t.Fatalf("control: the fixed stop holds through the pullback: %+v", fixed.Positions)
	}
	if got := trail.Positions[0]; got.Reason != "trail_gap" && got.Reason != "trail" {
		t.Fatalf("the trail must close the trade under its peak, got %+v", got)
	}
}
