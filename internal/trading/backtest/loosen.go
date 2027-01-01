package backtest

import (
	"cmp"
	"fmt"
	"io"
	"slices"
	"strings"

	"vornik.io/vornik/internal/trading/rules"
)

// The loosen test (GitHub #1694): more bullish settings against the live rule,
// judged by a pass rule written before the runs. Design:
// trading-backtest-design.md, Amendment 2026-12-30.

// The pass rule's numbers.
const (
	loosenMaxDropFactor = 1.5
	loosenBestTrades    = 3
	loosenMinNewTrades  = 5
)

// LoosenInput is what the command read: the live project's policy, caps and
// symbols, and the two history files.
type LoosenInput struct {
	Policy              rules.Policy
	Caps                rules.Caps
	Sleeve              []string
	Recent, Early       *History
	RecentSHA, EarlySHA string
	WindowFrom          string // first session of the short window, in Recent
}

// loosening is one setting: change edits the live policy and caps.
type loosening struct {
	name   string
	wider  bool // every symbol of the file may be entered; shown, never passes
	change func(*rules.Policy, *rules.Caps)
}

func noBuffer(p *rules.Policy, _ *rules.Caps) { p.MinSMA50BufferATR = 0 }
func noSPYDip(p *rules.Policy, _ *rules.Caps) { p.MinSPYReturn3 = -1 }
func noRSITop(p *rules.Policy, _ *rules.Caps) { p.DailyRSI.Max = 100 }
func faster(p *rules.Policy, _ *rules.Caps) {
	p.CooldownSessions = 1
	p.MaxEntriesPerWindow = p.MaxEntriesPerDay * p.EntryWindowSessions
}
func bigger(p *rules.Policy, c *rules.Caps) { p.MaxNotionalUSD, c.MaxRiskUSD = 2500, 100 }

// loosenings are the design's rows, the live rule first.
func loosenings() []loosening {
	none := func(*rules.Policy, *rules.Caps) {}
	return []loosening{
		{name: "live", change: none},
		{name: "no_buffer", change: noBuffer},
		{name: "total_2", change: func(p *rules.Policy, _ *rules.Caps) { p.MinTotal = 2 }},
		{name: "no_spy_dip", change: noSPYDip},
		{name: "no_rsi_top", change: noRSITop},
		{name: "faster", change: faster},
		{name: "bigger", change: bigger},
		{name: "bold", change: func(p *rules.Policy, c *rules.Caps) {
			for _, f := range []func(*rules.Policy, *rules.Caps){noBuffer, noSPYDip, noRSITop, faster, bigger} {
				f(p, c)
			}
		}},
		{name: "wider", wider: true, change: none},
	}
}

// loosenRun is one setting on one period.
type loosenRun struct {
	one, two   []Position // at 1x and 2x costs
	pnl1, pnl2 float64    // realised plus open, at the last close
	drop       float64    // at 1x
	trimmed    float64    // pnl1 without the best trades
	invested   float64    // mean cost of the positions held, per session
}

func (r loosenRun) ratio() float64 {
	if r.drop == 0 {
		return 0
	}
	return r.pnl1 / r.drop
}

// loosenPeriods are the design's three periods, in report order.
var loosenPeriods = []string{"window", "recent", "early"}

// LoosenReport runs every setting on the three periods and writes the report.
func LoosenReport(w io.Writer, in LoosenInput) error {
	from := slices.IndexFunc(in.Recent.Sessions, func(s string) bool { return s >= in.WindowFrom })
	if from < 0 || in.WindowFrom == "" {
		return fmt.Errorf("the recent history has no session on or after %q", in.WindowFrom)
	}
	window := *in.Recent
	window.Sessions = in.Recent.Sessions[from:]
	hist := map[string]*History{"window": &window, "recent": in.Recent, "early": in.Early}
	for _, name := range loosenPeriods {
		for _, s := range in.Sleeve {
			if _, ok := hist[name].Regions[strings.ToUpper(s)]; !ok {
				return fmt.Errorf("the %s history lacks %s, which the project trades", name, s)
			}
		}
	}
	f := func(format string, a ...any) { _, _ = fmt.Fprintf(w, format, a...) }
	f("# Looser settings against the live rule (GitHub #1694)\n\n")
	f("Recent file SHA-256 %s; early file SHA-256 %s. Dollars, net of costs; realised plus open positions at the last close.\n", in.RecentSHA, in.EarlySHA)
	all := loosenings()
	runs := map[string]map[string]loosenRun{}
	for _, period := range loosenPeriods {
		runs[period] = map[string]loosenRun{}
		h := hist[period]
		f("\n## %s: %s, %d sessions\n\n", period, span(h), len(h.Sessions))
		f("| setting | trades | mean R | P&L 1x | P&L 2x | largest drop | P&L / drop | without best %d | mean invested |\n|---|---|---|---|---|---|---|---|---|\n", loosenBestTrades)
		for _, l := range all {
			r := runLoosening(h, in, l)
			runs[period][l.name] = r
			f("| %s | %d | %.3f | $%.0f | $%.0f | $%.0f | %.2f | $%.0f | $%.0f |\n", l.name, len(r.one), mean(closed(r.one)), r.pnl1, r.pnl2, r.drop, r.ratio(), r.trimmed, r.invested)
		}
		if spy, ok := spyReturn(h); ok {
			f("\nSPY over the same sessions: %+.1f%%.\n", 100*spy)
		}
	}
	f("\n## Pass rule\n\n| setting | 1 window | 2 long periods | 3 drop | 4 without best trades | 5 new trades | verdict |\n|---|---|---|---|---|---|---|\n")
	for _, l := range all[1:] {
		c := loosenConditions(runs, l.name)
		pass := !l.wider && !slices.Contains(c[:], false)
		f("| %s | %s | %s | %s | %s | %s | %s |\n", l.name, yes(c[0]), yes(c[1]), yes(c[2]), yes(c[3]), yes(c[4]), map[bool]string{true: "PASS", false: "fail"}[pass])
	}
	f("\n`wider` cannot pass: its symbols were picked by people who knew how they had done.\n\nNot modelled, as in every replay: the hourly check, quotes, news, partial fills, and the baseline project's effect on the daily-loss pause.\n")
	return nil
}

// runLoosening replays one setting at both cost levels.
func runLoosening(h *History, in LoosenInput, l loosening) loosenRun {
	p, caps := in.Policy, in.Caps
	l.change(&p, &caps)
	caps.MaxEntriesPerTick = p.MaxEntriesPerDay // one decision per session, as Caps()
	seen := *h
	if !l.wider {
		seen.Regions = map[string]string{}
		for _, s := range in.Sleeve {
			seen.Regions[strings.ToUpper(s)] = h.Regions[strings.ToUpper(s)]
		}
	}
	one, two := Run(&seen, Variant{Name: l.name}, p, caps, 1), Run(&seen, Variant{Name: l.name}, p, caps, 2)
	eq := traderEquity(one, h, h.Sessions, 0, 1, p)
	last := h.Sessions[len(h.Sessions)-1]
	r := loosenRun{one: one.Positions, two: two.Positions, pnl1: eq[last],
		pnl2: traderEquity(two, h, h.Sessions, 0, 2, p)[last], drop: maxDrop(eq, h.Sessions).USD}
	r.trimmed = r.pnl1
	best := closed(r.one)
	slices.SortFunc(best, func(a, b Position) int { return cmp.Compare(b.PnLUSD, a.PnLUSD) })
	for _, pos := range best[:min(loosenBestTrades, len(best))] {
		r.trimmed -= pos.PnLUSD
	}
	for _, pos := range r.one {
		for _, d := range h.Sessions {
			if pos.EntrySession <= d && (!pos.Closed() || d < pos.ExitSession) {
				r.invested += pos.Qty * pos.Entry / float64(len(h.Sessions))
			}
		}
	}
	return r
}

// loosenConditions are the design's five, for one setting against live.
func loosenConditions(runs map[string]map[string]loosenRun, name string) [5]bool {
	c := [5]bool{true, true, true, true, true}
	for _, period := range loosenPeriods {
		live, v := runs[period]["live"], runs[period][name]
		c[2] = c[2] && v.drop <= loosenMaxDropFactor*live.drop
		if period == "window" {
			c[0] = v.pnl1 > live.pnl1 && v.pnl2 >= live.pnl2
			c[4] = newTrades(live.one, v.one) >= loosenMinNewTrades
			continue
		}
		c[1] = c[1] && v.pnl1 > live.pnl1 && v.pnl2 > live.pnl2
		c[2] = c[2] && v.ratio() >= live.ratio()
		c[3] = c[3] && v.trimmed > live.trimmed
	}
	return c
}

// newTrades counts v's trades that live does not have: another symbol, day
// or size.
func newTrades(live, v []Position) int {
	key := func(p Position) string { return fmt.Sprint(p.Symbol, p.EntrySession, p.Qty) }
	have := map[string]bool{}
	for _, p := range live {
		have[key(p)] = true
	}
	n := 0
	for _, p := range v {
		if !have[key(p)] {
			n++
		}
	}
	return n
}

// spyReturn is SPY's return from the first open to the last close.
func spyReturn(h *History) (float64, bool) {
	a, ok1 := h.Bars[h.Sessions[0]][benchmark]
	b, ok2 := h.Bars[h.Sessions[len(h.Sessions)-1]][benchmark]
	if !ok1 || !ok2 || a.Open <= 0 {
		return 0, false
	}
	return b.Close/a.Open - 1, true
}
