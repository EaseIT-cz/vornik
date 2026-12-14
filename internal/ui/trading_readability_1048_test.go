package ui

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/tradingpnl"
)

// sinceFunnelRepo records the lookback the dashboard asked for.
type sinceFunnelRepo struct {
	fakeFunnelRepo
	since time.Time
}

func (f *sinceFunnelRepo) Since(_ context.Context, _ string, t time.Time) ([]persistence.FunnelCandidate, error) {
	f.since = t
	return f.rows, nil
}

// GitHub #1048 (found 2026-12-06 in production: every 5-session outcome on
// the panel read "pending"): the entry signal used the page's 7-day window,
// in which a 5-session outcome can never be known. It now looks back at
// least 30 days, says so, and shows what each mean rests on.
func TestTradingEntrySignal_LookbackAndKnownCounts_1048(t *testing.T) {
	now := time.Now().UTC()
	r1, r3 := 0.01, -0.02
	funnel := &sinceFunnelRepo{fakeFunnelRepo: fakeFunnelRepo{rows: []persistence.FunnelCandidate{
		{Status: "rejected", Gate: "spy_regime", GateRaw: "spy_regime", ObservedAt: now.Add(-48 * time.Hour), Ret: [3]*float64{&r1, &r3}},
		{Status: "rejected", Gate: "spy_regime", GateRaw: "spy_regime", ObservedAt: now.Add(-24 * time.Hour), Ret: [3]*float64{&r1}},
	}}}
	body := renderTrading825(t, WithTradingFillRepository(&fakeFillRepo{}), WithTradingOrderRepository(&fakeOrderRepo{}),
		WithTradingFunnelRepository(funnel))
	if age := now.Sub(funnel.since); age < 29*24*time.Hour {
		t.Fatalf("the entry signal looked back %s on a 7-day page, want at least 30 days", age.Round(time.Hour))
	}
	for _, want := range []string{
		"last 30 days", "2 of 2", "1 of 2", "needs 4 more sessions", "2 candidates over 2 sessions",
	} {
		assert.Contains(t, body, want)
	}
}

// The headline answers first, from the sections' own figures (amendment
// 2026-12-06): the operator's week as the case.
func TestTradingHeadline_OperatorWeek(t *testing.T) {
	d := &TradingDashboardData{WindowLabel: "7 days", EntrySignalDays: 30, HasEntrySignal: true, JudgeMin: judgeMin, PerfTrades: 1}
	d.Panel.Mode, d.Panel.EquityUSD, d.Panel.OpenPositions, d.Panel.BrokerReachable = "paper", 1063203.12, 1, true
	d.Perf.NetRealizedUSD = 17.44
	d.EntrySignal = tradingpnl.FunnelSummary{Candidates: 1058, Groups: []tradingpnl.FunnelGroup{
		{Name: "rejected: spy_regime", N: 323}, {Name: "rejected: regime", N: 263}, {Name: "rejected: scorecard", N: 202},
	}}
	d.EventSummary = safetySummary{Drops: 7, Warnings: 6, NewestWarning: &SafetyEventRow{Kind: "pnl_drift", RecordedAt: time.Date(2026, 12, 2, 20, 0, 0, 0, time.UTC)}}
	lines := tradingHeadline(d)
	require.Len(t, lines, 4)
	want := []string{
		"Paper account: equity $1,063,203.12, 1 open position.",
		"Proposed 0 of 1058 candidates in the last 30 days; the most common first rejection: rejected by the SPY market regime, 31% (323 of 1058).",
		"1 closed trade in the last 7 days, net realised $17.44 (too few trades to judge: 1 of 20).",
		"broker online; feeds dropped 7 times, all recovered; 6 warnings unresolved, newest pnl_drift Dec 2 20:00 UTC.",
	}
	for i, w := range want {
		assert.Equal(t, w, lines[i].Text, "line %d (%s)", i, lines[i].Label)
	}
	assert.True(t, lines[1].Warn, "proposing nothing is a problem to see")
	assert.True(t, lines[3].Warn, "an unresolved warning is a problem to see")
}

// The page renders the headline, the event summary with the full list under
// a disclosure, "live data", and the health group after the fills.
func TestTradingDashboard_ReadabilityLayout(t *testing.T) {
	body := renderTrading825(t, WithTradingFillRepository(&fakeFillRepo{}), WithTradingOrderRepository(&fakeOrderRepo{}))
	for _, want := range []string{"data-headline", "data-section-health"} {
		assert.Contains(t, body, want)
	}
	fills, health := strings.Index(body, "Recent fills"), strings.Index(body, "data-section-health")
	assert.True(t, fills > 0 && health > fills, "Limits and health follow the fills (fills at %d, health at %d)", fills, health)
}
