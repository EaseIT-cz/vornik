package backtest

// The account replay (GitHub #1169; trading-backtest-design.md, Amendment
// 2026-12-18, parts D and E): the trader and the baseline sleeves on one
// paper account. The baseline runs first (nothing of the trader reaches
// it); the trader then runs twice, once pausing on the account's net
// realised P&L (live today) and once on its own (#1167).

import (
	"errors"
	"fmt"
	"io"
	"math"
	"sort"
	"strings"

	"vornik.io/vornik/internal/trading"
	"vornik.io/vornik/internal/trading/rules"
)

// benchmark is the symbol both files carry for comparison.
const benchmark = "SPY"

// AccountInput is everything the replay reads. The CLI fills it from the
// live project files (registry.ProjectTrading.EnginePolicy and EngineCaps).
type AccountInput struct {
	TraderID, BaselineID   string
	TraderPolicy           rules.Policy
	TraderCaps             rules.Caps
	TraderSleeve           []string // the trader's allowed_symbols
	Baseline               trading.HoldRefresh
	BaselinePauseUSD       float64
	TraderHistory          *History
	BaselineHistory        *BaselineHistory
	TraderSHA, BaselineSHA string
}

// accountRun is one cost level's runs.
type accountRun struct {
	base                   HoldResult
	sleevePause, acctPause Result
}

// AccountReport runs the replay at 1x and 2x costs and writes the report.
func AccountReport(w io.Writer, in AccountInput) error {
	if in.BaselinePauseUSD > 0 {
		return fmt.Errorf("%s: daily_loss_pause_usd is %g; the account replay models a one-way coupling only (a baseline pause would read the account's net P&L and couple the trader back)", in.BaselineID, in.BaselinePauseUSD)
	}
	if err := sameSymbols(in.TraderHistory, in.TraderSleeve); err != nil {
		return err
	}
	days := overlap(in.TraderHistory.Sessions, in.BaselineHistory.Sessions)
	if len(days) < 2 {
		return errors.New("the two history files share fewer than two sessions")
	}
	th, bh := *in.TraderHistory, *in.BaselineHistory
	th.Sessions, bh.Sessions = days, days
	caps := in.TraderCaps
	// One decision per session: the per-tick cap is the day's (as Caps()).
	caps.MaxEntriesPerTick = in.TraderPolicy.MaxEntriesPerDay

	runs := map[float64]accountRun{}
	for _, c := range []float64{1, 2} {
		base, err := RunHoldRefresh(&bh, in.Baseline, c)
		if err != nil {
			return err
		}
		runs[c] = accountRun{
			base:        base,
			sleevePause: Run(&th, Variant{Name: "sleeve pause"}, in.TraderPolicy, caps, c),
			acctPause:   Run(&th, Variant{Name: "account pause", OtherPnL: base.RealisedBySession}, in.TraderPolicy, caps, c),
		}
	}
	writeAccount(w, in, &th, &bh, days, caps, runs)
	return nil
}

// sameSymbols refuses a trader history whose symbols are not the sleeve's:
// the replay takes candidates from every symbol in the file.
func sameSymbols(h *History, sleeve []string) error {
	want := map[string]bool{}
	for _, s := range sleeve {
		if s = strings.ToUpper(strings.TrimSpace(s)); s != benchmark {
			want[s] = true
		}
	}
	got := map[string]bool{}
	for s := range h.Regions {
		got[s] = true
	}
	if len(got) != len(want) {
		return fmt.Errorf("the trader history holds %s, the sleeve %s; build the history for exactly the sleeve's symbols", keys(got), keys(want))
	}
	for s := range want {
		if !got[s] {
			return fmt.Errorf("the trader history holds %s, the sleeve %s; build the history for exactly the sleeve's symbols", keys(got), keys(want))
		}
	}
	return nil
}

func keys(m map[string]bool) string { return strings.Join(sortedKeys(m), ",") }

// overlap is the sessions both files hold, oldest first.
func overlap(a, b []string) []string {
	in := map[string]bool{}
	for _, s := range b {
		in[s] = true
	}
	var out []string
	for _, s := range a {
		if in[s] {
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}

// realisedBySession sums a trader result's exits by session.
func realisedBySession(res Result) map[string]float64 {
	out := map[string]float64{}
	for _, p := range res.Positions {
		if p.Closed() {
			out[p.ExitSession] += p.PnLUSD
		}
	}
	return out
}

// pausesCaused lists the sessions the other sleeve paused (its loss took
// the account's net realised loss on the session before to the pause when
// the trader's own did not) and the sessions it un-paused (its gain took
// the net below the pause when the trader's own loss reached it).
func pausesCaused(days []string, own, other map[string]float64, pause float64) (caused, lifted []string) {
	if pause <= 0 {
		return nil, nil
	}
	for i := 1; i < len(days); i++ {
		d := days[i-1]
		alone := math.Max(0, -own[d]) >= pause
		net := math.Max(0, -(own[d]+other[d])) >= pause
		switch {
		case net && !alone:
			caused = append(caused, days[i])
		case alone && !net:
			lifted = append(lifted, days[i])
		}
	}
	return caused, lifted
}

// traderEquity marks the trader to each session's close: realised P&L to
// date plus each open position at that close (or its last one), less that
// position's entry cost, as a closed one carries both legs' costs.
// date plus each open position at that close (or its last one).
func traderEquity(res Result, h *History, days []string, start, costMult float64, pol rules.Policy) map[string]float64 {
	out := map[string]float64{}
	last := map[string]float64{}
	realised := 0.0
	for _, d := range days {
		for sym, bar := range h.Bars[d] {
			last[sym] = bar.Close
		}
		open := 0.0
		for _, p := range res.Positions {
			if p.ExitSession == d {
				realised += p.PnLUSD
			}
			if p.EntrySession <= d && (!p.Closed() || p.ExitSession > d) {
				px, ok := last[p.Symbol]
				if !ok {
					px = p.Entry
				}
				open += p.Qty*(px-p.Entry) - costMult*cost(p.Qty, p.Entry, pol)
			}
		}
		out[d] = start + realised + open
	}
	return out
}

// spyEquity is start dollars of SPY bought at the first session's open.
func spyEquity(h *BaselineHistory, days []string, start float64) map[string]float64 {
	out := map[string]float64{}
	first := h.Bars[days[0]][benchmark].Open
	for _, d := range days {
		out[d] = start * h.Bars[d][benchmark].Close / first
	}
	return out
}

// drop is the largest fall from a running peak.
type drop struct {
	USD, Pct     float64
	Peak, Trough string
}

// maxDrop is the largest fall from a running peak, with the sessions of
// that peak and its trough.
func maxDrop(eq map[string]float64, days []string) drop {
	var d drop
	peak, peakDay := math.Inf(-1), ""
	for _, day := range days {
		if eq[day] > peak {
			peak, peakDay = eq[day], day
		}
		if fall := peak - eq[day]; fall > d.USD {
			d = drop{USD: fall, Pct: 100 * fall / peak, Peak: peakDay, Trough: day}
		}
	}
	return d
}

func (d drop) String() string {
	if d.Peak == "" {
		return "$0"
	}
	return fmt.Sprintf("$%.0f (%.1f%%, %s to %s)", d.USD, d.Pct, d.Peak, d.Trough)
}

func daily(eq map[string]float64, days []string) []float64 {
	out := make([]float64, 0, len(days))
	for i := 1; i < len(days); i++ {
		out = append(out, eq[days[i]]-eq[days[i-1]])
	}
	return out
}

func correlation(a, b []float64) float64 {
	n := float64(len(a))
	if n < 2 {
		return math.NaN()
	}
	var ma, mb float64
	for i := range a {
		ma, mb = ma+a[i]/n, mb+b[i]/n
	}
	var cov, va, vb float64
	for i := range a {
		cov += (a[i] - ma) * (b[i] - mb)
		va += (a[i] - ma) * (a[i] - ma)
		vb += (b[i] - mb) * (b[i] - mb)
	}
	return cov / math.Sqrt(va*vb)
}

func sum(eq map[string]float64, plus map[string]float64, days []string) map[string]float64 {
	out := map[string]float64{}
	for _, d := range days {
		out[d] = eq[d] + plus[d]
	}
	return out
}

// accountReport is what the report's sections share.
type accountReport struct {
	f                   func(format string, a ...any)
	in                  AccountInput
	bh                  *BaselineHistory
	days                []string
	first, end          string
	caps                rules.Caps
	runs                map[float64]accountRun
	start, tStart       float64            // the baseline's capital, the trader's gross cap
	tEq, bEq, acct, spy map[string]float64 // at 1x, the live (account) pause
}

func writeAccount(w io.Writer, in AccountInput, th *History, bh *BaselineHistory, days []string, caps rules.Caps, runs map[float64]accountRun) {
	r := &accountReport{
		f:  func(format string, a ...any) { _, _ = fmt.Fprintf(w, format, a...) },
		in: in, bh: bh, days: days, first: days[0], end: days[len(days)-1], caps: caps, runs: runs,
		start: in.Baseline.CapitalUSD, tStart: in.TraderCaps.MaxGrossExposureUSD,
	}
	one := runs[1]
	r.tEq = traderEquity(one.acctPause, th, days, r.tStart, 1, in.TraderPolicy)
	r.bEq = one.base.EquityBySession
	r.acct = sum(r.tEq, r.bEq, days)
	r.spy = spyEquity(bh, days, r.start)
	r.header()
	r.sleeves(th)
	r.account()
	r.coupling(th)
	r.refreshes()
}

func (r *accountReport) header() {
	in, f, caps := r.in, r.f, r.caps
	f("# Account replay: %s and %s on one account (GitHub #1169)\n\n", in.TraderID, in.BaselineID)
	f("Window: %s to %s, %d sessions. Trader history SHA-256 %s; baseline history SHA-256 %s; S&P 500 members file SHA-256 %s.\n\n",
		r.first, r.end, len(r.days), in.TraderSHA, in.BaselineSHA, r.bh.MembersSHA)
	f("Measured against $%.0f per sleeve: the baseline's capital_usd and the trader's max_gross_exposure_usd. Dollar figures at 1x costs unless a column says 2x.\n\n", r.start)
	f("Trader policy as read: min total %d, regime block at %d, SPY gate %q, recovery stop %.1f ATR at %.0f%% risk; caps: risk $%.0f, %d entries a session, %d positions, $%.0f gross, daily-loss pause $%.0f.\n",
		in.TraderPolicy.MinTotal, in.TraderPolicy.BlockLongAtScore, in.TraderPolicy.SPYGate, in.TraderPolicy.Recovery.StopATRMultiple,
		100*in.TraderPolicy.Recovery.RiskFraction, caps.MaxRiskUSD, caps.MaxEntriesPerTick, caps.MaxPositions, caps.MaxGrossExposureUSD, caps.DailyLossPauseUSD)
	f("Baseline as read: %d slots of $%.0f, %.0f%% stop, filler %s, exclusions %s; each refresh below replaces the targets.\n\n",
		in.Baseline.Slots, in.Baseline.SlotUSD(), 100*in.Baseline.StopPct, in.Baseline.Filler, strings.Join(r.bh.Exclude, ","))
}

func (r *accountReport) sleeves(th *History) {
	f, end, days := r.f, r.end, r.days
	one, two := r.runs[1], r.runs[2]
	f("## Per sleeve\n\n")
	f("| sleeve | trades | open at end | wins | stops | realised | P&L at end | P&L 2x | largest drop |\n|---|---|---|---|---|---|---|---|---|\n")
	row := func(name string, ps []Position, eq map[string]float64, base, pnl2 float64) {
		closed, wins, stops, realised := tally(ps)
		f("| %s | %d | %d | %d | %d | $%.0f | $%.0f (%.1f%%) | $%.0f | %s |\n",
			name, closed, len(ps)-closed, wins, stops, realised, eq[end]-base, 100*(eq[end]-base)/base, pnl2, maxDrop(eq, days))
	}
	row("trader", one.acctPause.Positions, r.tEq, r.tStart, traderEquity(two.acctPause, th, days, r.tStart, 2, r.in.TraderPolicy)[end]-r.tStart)
	row("baseline", one.base.Positions, r.bEq, r.start, two.base.EquityBySession[end]-r.start)
	f("| SPY bought with $%.0f | 1 | 1 | - | - | - | $%.0f (%.1f%%) | - | %s |\n\n",
		r.start, r.spy[end]-r.start, 100*(r.spy[end]-r.start)/r.start, maxDrop(r.spy, days))
	if one.base.SlotTooSmall > 0 {
		f("Baseline buys skipped because one share cost more than the slot: %d.\n\n", one.base.SlotTooSmall)
	}
}

// tally counts closed positions, winners and stop exits, and sums their P&L.
func tally(ps []Position) (closed, wins, stops int, realised float64) {
	for _, p := range ps {
		if !p.Closed() {
			continue
		}
		closed++
		realised += p.PnLUSD
		if p.PnLUSD > 0 {
			wins++
		}
		if strings.HasPrefix(p.Reason, "stop") {
			stops++
		}
	}
	return closed, wins, stops, realised
}

func (r *accountReport) account() {
	f, end, days := r.f, r.end, r.days
	f("## Account\n\n")
	base := r.tStart + r.start
	f("Both sleeves: P&L $%.0f (%.1f%% of $%.0f), largest drop %s. Correlation of the two sleeves' daily P&L: %.2f.\n\n",
		r.acct[end]-base, 100*(r.acct[end]-base)/base, base, maxDrop(r.acct, days), correlation(daily(r.tEq, days), daily(r.bEq, days)))
	f("| month | trader | baseline | account | SPY ($%.0f) |\n|---|---|---|---|---|\n", r.start)
	prevT, prevB, prevS := r.tStart, r.start, r.start
	for _, d := range monthEnds(days) {
		f("| %s | $%.0f | $%.0f | $%.0f | $%.0f |\n", d[:7], r.tEq[d]-prevT, r.bEq[d]-prevB, r.tEq[d]-prevT+r.bEq[d]-prevB, r.spy[d]-prevS)
		prevT, prevB, prevS = r.tEq[d], r.bEq[d], r.spy[d]
	}
	f("\n")
}

// monthEnds is each month's last session, oldest first.
func monthEnds(days []string) []string {
	var out []string
	for i, d := range days {
		if i+1 == len(days) || days[i+1][:7] != d[:7] {
			out = append(out, d)
		}
	}
	return out
}

func (r *accountReport) coupling(th *History) {
	f, one := r.f, r.runs[1]
	f("## Coupling\n\n")
	caused, lifted := pausesCaused(r.days, realisedBySession(one.acctPause), one.base.RealisedBySession, r.caps.DailyLossPauseUSD)
	sEq := traderEquity(one.sleevePause, th, r.days, r.tStart, 1, r.in.TraderPolicy)
	f("The trader's daily-loss pause ($%.0f) reads the account's net realised P&L (live today). Sessions the baseline's losses paused: %d%s. Sessions the baseline's gains un-paused: %d%s.\n\n",
		r.caps.DailyLossPauseUSD, len(caused), list(caused), len(lifted), list(lifted))
	f("| trader run | entries | P&L at end |\n|---|---|---|\n")
	f("| account pause (live) | %d | $%.0f |\n| sleeve pause (#1167) | %d | $%.0f |\n\n",
		one.acctPause.Entries, r.tEq[r.end]-r.tStart, one.sleevePause.Entries, sEq[r.end]-r.tStart)
	f("This counts the one-session-later effect a daily replay can see; same-day pauses are not modelled.\n\n")
}

func (r *accountReport) refreshes() {
	f := r.f
	f("## Refreshes\n\n| session | targets | members | with bars | missing |\n|---|---|---|---|---|\n")
	for _, x := range r.bh.Refreshes {
		f("| %s | %s | %d | %d | %d |\n", x.Session, strings.Join(x.Targets, ", "), x.Members, x.Fetched, len(x.Missing))
	}
	f("\n## Not modelled\n\n")
	for _, s := range notModelled {
		f("- %s\n", s)
	}
}

var notModelled = []string{
	"The account kill switch: its thresholds (5% drawdown, 3% daily loss on about $1.06M paper equity) sit far above both sleeves' combined $30k gross.",
	"Intraday order between the sleeves: a baseline loss pauses the trader from the next session, not the same afternoon.",
	"The trader's hourly window, quotes and news gates (they pass in every replay, design §2 B), and the trader model's review step (the engine decides).",
	"Partial fills, and marketable limit buys that go unfilled: every order fills at the open, or at the stop.",
	"Live baseline buys wait one hourly run for the sells; here both happen at the same open.",
	"Delisted S&P 500 members with no Yahoo bars (counted as missing per refresh), and survivorship generally.",
	"Prices adjusted after the fact (auto_adjust), so dollar P&L is on today's adjusted basis for both sleeves.",
}

func list(days []string) string {
	if len(days) == 0 {
		return ""
	}
	return " (" + strings.Join(days, ", ") + ")"
}
