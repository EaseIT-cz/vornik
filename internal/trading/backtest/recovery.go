package backtest

import (
	"cmp"
	"fmt"
	"io"
	"math/rand"
	"slices"
	"strings"

	"vornik.io/vornik/internal/trading/rules"
)

// The recovery-gate test (GitHub #1158): choose one setting on the tuning
// history, judge it once on the holdout by a rule fixed beforehand. Design:
// trading-backtest-design.md, Amendment 2026-12-17.

// The pass/fail rule's numbers (design E and F).
const (
	minTrades   = 30
	minMonths   = 8
	minEdgeR    = 0.10
	maxDDFactor = 1.25
)

// RecoveryOptions set the test's resampling and identify its two files.
type RecoveryOptions struct {
	Bootstrap           int // resamples, 10,000 by default
	Seed                int64
	TuneSHA, HoldoutSHA string
}

// liveRule is the rule the live project runs: the default policy with longs
// blocked only at a regime score of -2 (#716).
func liveRule() Variant { return Variant{Name: "live", BlockLongAtScore: -2} }

// recoveryGrid lists the eight settings in the order that breaks ties.
func recoveryGrid() []Variant {
	var out []Variant
	for _, gate := range []string{rules.SPYGateRecovery20, rules.SPYGateRecovery50} {
		for _, trail := range []float64{0, 3} {
			for _, stop := range []float64{2, 1.5} {
				exit := "sma50"
				if trail > 0 {
					exit = "trail3"
				}
				out = append(out, Variant{Name: fmt.Sprintf("%s/%s/stop%g", gate, exit, stop),
					BlockLongAtScore: -2, SPYGate: gate, TrailATR: trail, StopATR: stop})
			}
		}
	}
	return out
}

func closed(ps []Position) []Position {
	return slices.DeleteFunc(slices.Clone(ps), func(p Position) bool { return !p.Closed() })
}

// recoveryEntries are the closed trades entered while SPY's close or its
// SMA50 was at or below its SMA200.
func recoveryEntries(h *History, res Result) []Position {
	return slices.DeleteFunc(closed(res.Positions), func(p Position) bool {
		spy := h.Scores[p.EntrySession]["SPY"]
		return spy.LastClose > spy.SMA200 && spy.SMA50 > spy.SMA200
	})
}

func totalR(ps []Position) float64 {
	sum := 0.0
	for _, p := range ps {
		sum += p.R
	}
	return sum
}

func mean(ps []Position) float64 {
	if len(ps) == 0 {
		return 0
	}
	return totalR(ps) / float64(len(ps))
}

// realizedDD is the maximum drawdown in R with trades summed in exit order.
func realizedDD(ps []Position) float64 {
	s := slices.Clone(ps)
	slices.SortStableFunc(s, func(a, b Position) int { return cmp.Compare(a.ExitSession, b.ExitSession) })
	rs := make([]float64, len(s))
	for i, p := range s {
		rs[i] = p.R
	}
	return MaxDrawdownR(rs)
}

func byPrefix(ps []Position, n int) map[string][]Position {
	out := map[string][]Position{}
	for _, p := range ps {
		out[p.EntrySession[:n]] = append(out[p.EntrySession[:n]], p)
	}
	return out
}

func byMonth(ps []Position) map[string][]Position { return byPrefix(ps, len("2006-01")) }
func byYear(ps []Position) map[string][]Position  { return byPrefix(ps, len("2006")) }

// MonthBootstrap resamples whole entry months and returns the 5th, 50th and
// 95th percentile of the trades' mean R. Each resample draws as many months
// as have trades; a month weighs by its trades.
func MonthBootstrap(ps []Position, n int, seed int64) [3]float64 {
	months := byMonth(ps)
	if len(months) == 0 || n <= 0 {
		return [3]float64{}
	}
	keys := sortedKeys(months)
	rng := rand.New(rand.NewSource(seed)) //nolint:gosec // a seeded statistical resample, not a secret
	means := make([]float64, n)
	for i := range means {
		sum, count := 0.0, 0
		for range keys {
			drawn := months[keys[rng.Intn(len(keys))]]
			sum += totalR(drawn)
			count += len(drawn)
		}
		means[i] = sum / float64(count)
	}
	return pct(means)
}

func withoutBestTrades(ps []Position, n int) []Position {
	s := slices.Clone(ps)
	slices.SortStableFunc(s, func(a, b Position) int { return cmp.Compare(b.R, a.R) })
	return s[min(n, len(s)):]
}

// withoutBestYear drops the entry year with the highest total R.
func withoutBestYear(ps []Position) []Position {
	years := byYear(ps)
	best := ""
	for _, y := range sortedKeys(years) {
		if best == "" || totalR(years[y]) > totalR(years[best]) {
			best = y
		}
	}
	return slices.DeleteFunc(slices.Clone(ps), func(p Position) bool { return strings.HasPrefix(p.EntrySession, best) })
}

// edge holds the numbers conditions 1 to 5 read, for one set of trades.
type edge struct {
	N, Months                                               int
	Mean, P5, Mean2x, MeanWithoutBest3, MeanWithoutBestYear float64
}

func edgeOf(one, two []Position, o RecoveryOptions) edge {
	return edge{N: len(one), Months: len(byMonth(one)), Mean: mean(one), P5: MonthBootstrap(one, o.Bootstrap, o.Seed)[0],
		Mean2x: mean(two), MeanWithoutBest3: mean(withoutBestTrades(one, 3)), MeanWithoutBestYear: mean(withoutBestYear(one))}
}

// recoveryJudgement adds the whole setting's numbers conditions 6 and 7 read.
type recoveryJudgement struct {
	edge
	TotalR2x, LiveTotalR2x, MaxDD, LiveMaxDD float64
}

type condition struct {
	name string
	ok   bool
}

func (e edge) conditions() []condition {
	return []condition{
		{fmt.Sprintf("1. at least %d trades in at least %d months: %d in %d", minTrades, minMonths, e.N, e.Months), e.N >= minTrades && e.Months >= minMonths},
		{fmt.Sprintf("2. mean R at 1x at least %.2f with p5 above 0: %.3f, p5 %.3f", minEdgeR, e.Mean, e.P5), e.Mean >= minEdgeR && e.P5 > 0},
		{fmt.Sprintf("3. mean R at 2x above 0: %.3f", e.Mean2x), e.Mean2x > 0},
		{fmt.Sprintf("4. mean R without the three best trades above 0: %.3f", e.MeanWithoutBest3), e.MeanWithoutBest3 > 0},
		{fmt.Sprintf("5. mean R without the best year above 0: %.3f", e.MeanWithoutBestYear), e.MeanWithoutBestYear > 0},
	}
}

func (j recoveryJudgement) conditions() []condition {
	return append(j.edge.conditions(),
		condition{fmt.Sprintf("6. total R at 2x at least the live rule's: %.1f against %.1f", j.TotalR2x, j.LiveTotalR2x), j.TotalR2x >= j.LiveTotalR2x},
		condition{fmt.Sprintf("7. max drawdown at most %.2f times the live rule's: %.1f against %.1f", maxDDFactor, j.MaxDD, j.LiveMaxDD), j.MaxDD <= maxDDFactor*j.LiveMaxDD})
}

// verdict reads the conditions in order; the first is the sample size.
func verdict(cs []condition) string {
	if !cs[0].ok {
		return "not enough trades"
	}
	for _, c := range cs {
		if !c.ok {
			return "fail"
		}
	}
	return "pass"
}

// recoveryWriter writes the report's parts under one policy.
type recoveryWriter struct {
	strings.Builder
	p    rules.Policy
	caps rules.Caps
	o    RecoveryOptions
}

func (w *recoveryWriter) f(format string, a ...any) { _, _ = fmt.Fprintf(w, format, a...) }

func (w *recoveryWriter) run(h *History, v Variant, costMult float64) Result {
	return Run(h, v, w.p, w.caps, costMult)
}

const rowHeader = "| set | trades | months | mean R 1x | p5 / p95 | mean R 2x | total R 1x | max DD (R) 1x |\n|---|---|---|---|---|---|---|---|\n"

// row writes one set of trades, at 1x and 2x costs.
func (w *recoveryWriter) row(name string, one, two []Position) {
	m := MonthBootstrap(one, w.o.Bootstrap, w.o.Seed)
	w.f("| %s | %d | %d | %.3f | %.3f / %.3f | %.3f | %.1f | %.1f |\n", name, len(one), len(byMonth(one)),
		mean(one), m[0], m[2], mean(two), totalR(one), realizedDD(one))
}

func (w *recoveryWriter) judged(cs []condition) {
	w.f("\n")
	for _, c := range cs {
		w.f("- %s: %s\n", c.name, yes(c.ok))
	}
}

func span(h *History) string { return h.Sessions[0] + " to " + h.Sessions[len(h.Sessions)-1] }

// RecoveryReport chooses a setting on tune, judges it on holdout and writes
// both. Unchosen settings never get a holdout result.
func RecoveryReport(out io.Writer, tune, holdout *History, o RecoveryOptions) error {
	if len(tune.Sessions) == 0 || len(holdout.Sessions) == 0 {
		return fmt.Errorf("a history has no sessions")
	}
	if o.Bootstrap == 0 {
		o.Bootstrap = 10000
	}
	w := &recoveryWriter{p: rules.DefaultPolicy(), caps: Caps(), o: o}
	w.f("# Recovery gate and same-day exit (GitHub #1158)\n\nIntervals resample entry months (%d resamples, seed %d). Survivorship, adjusted prices and the gates not modelled are as in the backtest report.\n\n", o.Bootstrap, o.Seed)
	chosen := w.tuning(tune)
	w.holdout(holdout, chosen)
	w.sameDay(tune, holdout)
	_, err := io.WriteString(out, w.String())
	return err
}

// tuning scores the grid and returns the chosen setting, or nil when no
// setting has enough recovery entries.
func (w *recoveryWriter) tuning(h *History) *Variant {
	w.f("## Tuning: %s\n\nSHA-256 %s. The score is the recovery entries' p5 of mean R at 2x costs.\n\n| setting | recovery entries (2x run) | mean R 1x | mean R 2x | score |\n|---|---|---|---|---|\n", span(h), w.o.TuneSHA)
	var chosen *Variant
	best := 0.0
	for _, v := range recoveryGrid() {
		one, two := recoveryEntries(h, w.run(h, v, 1)), recoveryEntries(h, w.run(h, v, 2))
		score := MonthBootstrap(two, w.o.Bootstrap, w.o.Seed)[0]
		w.f("| %s | %d | %.3f | %.3f | %.3f |\n", v.Name, len(two), mean(one), mean(two), score)
		if len(two) >= minTrades && (chosen == nil || score > best) {
			chosen, best = &v, score
		}
	}
	w.f("\n%s", rowHeader)
	w.row("live rule, all", closed(w.run(h, liveRule(), 1).Positions), closed(w.run(h, liveRule(), 2).Positions))
	if chosen == nil {
		w.f("\nNo setting has %d recovery entries; nothing is chosen and the holdout is not read for the gate.\n\nRecovery gate: not enough trades.\n", minTrades)
		return nil
	}
	w.row("chosen, all", closed(w.run(h, *chosen, 1).Positions), closed(w.run(h, *chosen, 2).Positions))
	w.f("\nChosen: %s.\n", chosen.Name)
	return chosen
}

// holdout judges the chosen setting against the live rule.
func (w *recoveryWriter) holdout(h *History, chosen *Variant) {
	w.f("\n## Holdout: %s\n\nSHA-256 %s.\n\n%s", span(h), w.o.HoldoutSHA, rowHeader)
	live1, live2 := w.run(h, liveRule(), 1), w.run(h, liveRule(), 2)
	w.row("live rule, all", closed(live1.Positions), closed(live2.Positions))
	if chosen == nil {
		return
	}
	one, two := w.run(h, *chosen, 1), w.run(h, *chosen, 2)
	rec1, rec2 := recoveryEntries(h, one), recoveryEntries(h, two)
	w.row("chosen, all", closed(one.Positions), closed(two.Positions))
	w.row("chosen, recovery entries", rec1, rec2)
	years := byYear(rec1)
	w.f("\nRecovery entries by year (n, total R at 1x):")
	for _, y := range sortedKeys(years) {
		w.f(" %s: %d, %+.1f;", y, len(years[y]), totalR(years[y]))
	}
	w.f("\n")
	cs := recoveryJudgement{edge: edgeOf(rec1, rec2, w.o),
		TotalR2x: totalR(closed(two.Positions)), LiveTotalR2x: totalR(closed(live2.Positions)),
		MaxDD: realizedDD(closed(one.Positions)), LiveMaxDD: realizedDD(closed(live1.Positions))}.conditions()
	w.judged(cs)
	w.f("\nRecovery gate: %s.\n", verdict(cs))
}

// sameDay judges the same-day exit on each file; both must pass.
func (w *recoveryWriter) sameDay(tune, holdout *History) {
	w.f("\n## Same-day exit\n\nThe live rule's entries, closed at the entry session's close. It must pass on both files.\n")
	v := liveRule()
	v.SameDay = true
	answer := "pass"
	for _, part := range []struct {
		name string
		h    *History
	}{{"tuning", tune}, {"holdout", holdout}} {
		one, two := closed(w.run(part.h, v, 1).Positions), closed(w.run(part.h, v, 2).Positions)
		w.f("\n%s", rowHeader)
		w.row(part.name, one, two)
		cs := edgeOf(one, two, w.o).conditions()
		w.judged(cs)
		if verdict(cs) != "pass" {
			answer = "fail"
		}
	}
	w.f("\nSame-day exit: %s.\n", answer)
}

func yes(ok bool) string {
	if ok {
		return "met"
	}
	return "NOT met"
}
