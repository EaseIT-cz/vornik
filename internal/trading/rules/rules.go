// Package rules evaluates the ibkr-trader v2.1 entry and exit rules
// deterministically (GitHub #598; trading entry-policy design, Amendment
// 2026-10-31). Step 1 runs it in shadow beside the strategist; it changes no
// trade. Each rule is one small function returning "" when it passes, or the
// gate name that failed.
package rules

import "math"

// Scorecard is the TA scorecard of one symbol, as mcp__ta__scorecard returns
// it.
type Scorecard struct {
	Total, Trend, Momentum, Macro   int
	LastClose, SMA20, SMA50, SMA200 float64
	RSI14, ATR14                    float64
}

// Hourly is the last completed 1h bar's close with its SMA20 and RSI14.
type Hourly struct {
	Close, SMA20, RSI14 float64
}

// Quote is a fresh bid and ask.
type Quote struct {
	Bid, Ask float64
	Delayed  bool
}

// Window is an inclusive range.
type Window struct{ Min, Max float64 }

func (w Window) has(v float64) bool { return v >= w.Min && v <= w.Max }

// Policy holds the setup numbers of v2.1; DefaultPolicy has its values. The
// caps shared with the broker stay in trading.EntryPolicy.
type Policy struct {
	DailyRSI               Window
	HourlyRSI              Window
	MinTotal               int
	StopATRMultiple        float64
	StopMinPct, StopMaxPct float64
	MaxSpreadRatio         float64
	MaxChasePct            float64
	MaxNotionalUSD         float64
	MinNotionalUSD         float64
	EarningsWindowSessions int
	CooldownSessions       int
	MaxEntriesPerDay       int
	// MaxEntriesPerWindow entries (opens and adds) in EntryWindowSessions
	// sessions, today included (#826).
	MaxEntriesPerWindow int
	EntryWindowSessions int
	// MinSPYReturn3 is the lowest SPY return over the last three completed
	// sessions at which longs may enter (#826).
	MinSPYReturn3 float64
	// MinSMA50BufferATR: an open's close is at least this many ATR above
	// its SMA50, the exit line (#826).
	MinSMA50BufferATR float64
	// SPYGate selects the trend part of the market brake: "" is SPYTrendOK;
	// the recovery gates drop its SMA200 conditions (#1158).
	SPYGate string
	// Recovery sizes the opens only a recovery gate admits (#1158). Its zero
	// value sizes them like any other open.
	Recovery              RecoverySizing
	MaxPositionsPerRegion int
	CorrelatedGroups      [][]string
	// BlockLongAtScore: a RISK_OFF region blocks longs at this score or
	// below; -1 is every RISK_OFF read, -2 only a strong one (GitHub #716).
	BlockLongAtScore int
	// RegimePanel is the component count each region's regime needs; nil
	// means v2.1's us 6, eu 5, apac 4 (GitHub #717: the floor's own
	// min_component_count).
	RegimePanel map[string]int
}

// DefaultPolicy is v2.1 as the strategist prompt states it.
func DefaultPolicy() Policy {
	return Policy{
		DailyRSI: Window{40, 75}, HourlyRSI: Window{35, 75}, MinTotal: 3,
		StopATRMultiple: 2, StopMinPct: 0.03, StopMaxPct: 0.08,
		MaxSpreadRatio: 0.002, MaxChasePct: 0.02,
		MaxNotionalUSD: 2000, MinNotionalUSD: 250,
		EarningsWindowSessions: 2, CooldownSessions: 3,
		MaxEntriesPerDay: 4, MaxPositionsPerRegion: 4,
		MaxEntriesPerWindow: 3, EntryWindowSessions: 3,
		MinSPYReturn3: -0.015, MinSMA50BufferATR: 0.5,
		CorrelatedGroups: [][]string{{"ASML", "TSM", "NVDA"}},
		BlockLongAtScore: -1,
	}
}

// RiskOffBlocksLong is the one implementation of block_long_at_score
// (GitHub #716), used by the floor and the engine. At -1 (or any value but
// -2, the zero value included) it is the label check and the score is not
// read. At -2 a RISK_OFF long is blocked when its score is -2, missing, or
// above -1: the regime tool labels RISK_OFF only at -1 or below, so a
// RISK_OFF score above that is malformed and fails closed.
func RiskOffBlocksLong(label string, score *int, blockAt int) bool {
	if label != "RISK_OFF" {
		return false
	}
	if blockAt != -2 {
		return true
	}
	return score == nil || *score <= blockAt || *score > -1
}

// SPYTrendOK is the market filter: SPY's close and SMA50 both above its
// SMA200, and its close above its SMA20 (#826: no entries into a pullback
// of the market). A NaN fails every comparison, so it blocks.
func SPYTrendOK(spy Scorecard) bool {
	return spy.LastClose > spy.SMA200 && spy.SMA50 > spy.SMA200 && spy.LastClose > spy.SMA20
}

// RecoverySizing is the stop and the share of the planned risk a recovery
// open takes. A field at 0 keeps the ordinary value.
type RecoverySizing struct {
	StopATRMultiple float64
	RiskFraction    float64
}

// The recovery gates drop SPYTrendOK's SMA200 conditions (GitHub #1158).
const (
	SPYGateRecovery20 = "recovery20" // close above SMA20
	SPYGateRecovery50 = "recovery50" // close above SMA20 and SMA50
)

// spyTrend applies the policy's gate. An unknown value blocks, and so does a
// NaN, which fails every comparison.
func spyTrend(spy Scorecard, gate string) bool {
	switch gate {
	case "":
		return SPYTrendOK(spy)
	case SPYGateRecovery20:
		return spy.LastClose > spy.SMA20
	case SPYGateRecovery50:
		return spy.LastClose > spy.SMA20 && spy.LastClose > spy.SMA50
	}
	return false
}

// DailyWindow checks close above SMA20 and at least MinSMA50BufferATR x
// ATR14 above SMA50 (#826), RSI14 inside the daily window. Written so a NaN
// fails.
func DailyWindow(sc Scorecard, p Policy) string {
	if !(sc.LastClose > sc.SMA20 && sc.LastClose > sc.SMA50 && sc.LastClose >= sc.SMA50+p.MinSMA50BufferATR*sc.ATR14) || !p.DailyRSI.has(sc.RSI14) {
		return "daily_trend"
	}
	return ""
}

// HourlyWindow checks the last 1h close above its SMA20, RSI14 inside the
// hourly window.
func HourlyWindow(h Hourly, p Policy) string {
	if h.Close <= h.SMA20 || !p.HourlyRSI.has(h.RSI14) {
		return "hourly_trend"
	}
	return ""
}

// QuoteCheck requires a positive, uncrossed, narrow, real-time quote, not
// chasing more than MaxChasePct above the last completed daily close.
func QuoteCheck(q Quote, lastClose float64, p Policy) string {
	mid := (q.Bid + q.Ask) / 2
	switch {
	case q.Bid <= 0 || q.Ask <= 0 || q.Bid > q.Ask || q.Delayed:
		return "quote"
	case (q.Ask-q.Bid)/mid > p.MaxSpreadRatio:
		return "quote"
	case q.Ask > lastClose*(1+p.MaxChasePct):
		return "chase"
	}
	return ""
}

// Sizing is one entry's order: limit, stop and whole-share quantity.
type Sizing struct {
	Qty         float64
	Entry, Stop float64
}

// Size applies the prompt's planned-dollar-loss sizing. Prices round to the
// tick; the quantity is recomputed after rounding.
func Size(ask, atr, tick, maxRiskUSD float64, p Policy) (Sizing, string) {
	entry := roundTick(ask*1.0005, tick)
	dist := math.Max(p.StopATRMultiple*atr, entry*p.StopMinPct)
	if dist/entry > p.StopMaxPct {
		return Sizing{}, "stop_too_wide"
	}
	stop := roundTick(entry-dist, tick)
	risk := entry - stop
	if risk <= 0 {
		return Sizing{}, "stop_too_wide"
	}
	qty := math.Floor(math.Min(p.MaxNotionalUSD/entry, maxRiskUSD/risk))
	switch {
	case qty < 1:
		return Sizing{}, "size_zero"
	case qty*entry < p.MinNotionalUSD:
		return Sizing{}, "size_below_min_notional"
	}
	return Sizing{Qty: qty, Entry: entry, Stop: stop}, ""
}

func roundTick(v, tick float64) float64 {
	if tick <= 0 {
		return v
	}
	return math.Round(v/tick) * tick
}
