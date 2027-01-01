package ui

import (
	"fmt"
	"strings"
)

// The headline answers "is it doing anything, and is it working" before the
// sections (trading dashboard design, amendment 2026-12-06). Every number
// comes from the figures the sections render, never a second count (review
// 6d82: the draft miscounted the feed drops).

// headlineLine is one sentence of the headline; Warn styles it as a problem.
type headlineLine struct {
	Label string
	Text  string
	Warn  bool
}

func tradingHeadline(d *TradingDashboardData) []headlineLine {
	var out []headlineLine
	// The account.
	mode := d.Panel.Mode
	if mode == "" {
		mode = "unknown-mode"
	}
	account := fmt.Sprintf("%s%s account: equity %s, %s", strings.ToUpper(mode[:1]), mode[1:],
		fmtMoney(d.Panel.EquityUSD), plural(d.Panel.OpenPositions, "open position", "open positions"))
	if d.AccountFromSnapshot { // the section badges it; the headline says it too (review 88fc F6)
		account += fmt.Sprintf(" (stored snapshot as of %s)", d.SnapshotAsOf.UTC().Format("Jan 2 15:04 UTC"))
	}
	out = append(out, headlineLine{Label: "Account", Text: account + "."})
	// What the strategy did.
	if d.HasEntrySignal {
		sum := d.EntrySignal
		proposed, top, topN := 0, "", 0
		for _, g := range sum.Groups {
			if g.Name == "proposed" {
				proposed = g.N
				continue
			}
			if g.N > topN {
				top, topN = funnelGroupTitle(g.Name), g.N
			}
		}
		text := fmt.Sprintf("No candidates recorded in the last %d days.", d.EntrySignalDays)
		if sum.Candidates > 0 {
			text = fmt.Sprintf("Proposed %d of %d candidates in the last %d days", proposed, sum.Candidates, d.EntrySignalDays)
			if topN > 0 {
				text += fmt.Sprintf("; the most common first rejection: %s, %.0f%% (%d of %d)", strings.ToLower(top[:1])+top[1:],
					100*float64(topN)/float64(sum.Candidates), topN, sum.Candidates)
			}
			text += "."
		}
		out = append(out, headlineLine{Label: "Strategy", Text: text, Warn: sum.Candidates > 0 && proposed == 0})
	}
	// The results.
	res := fmt.Sprintf("%s in the last %s, net realised %s", plural(d.PerfTrades, "closed trade", "closed trades"), d.WindowLabel, fmtMoney(d.Perf.NetRealizedUSD))
	if !d.PerfJudgeable {
		res += fmt.Sprintf(" (too few trades to judge: %d of %d)", d.PerfTrades, d.JudgeMin)
	}
	out = append(out, headlineLine{Label: "Results", Text: res + "."})
	// Health.
	var parts []string
	warn := false
	if d.Panel.BrokerReachable {
		parts = append(parts, "broker online")
	} else {
		parts, warn = append(parts, "broker offline"), true
	}
	if d.Panel.KillSwitch {
		parts, warn = append(parts, "kill switch on"), true
	}
	es := d.EventSummary
	if es.Drops > 0 {
		state := "all recovered"
		if es.Unrecovered > 0 {
			state, warn = "the last one not recovered yet", true
		}
		parts = append(parts, fmt.Sprintf("feeds dropped %d %s, %s", es.Drops, timesWord(es.Drops), state))
	}
	if es.NewestWarning != nil {
		warn = true
		parts = append(parts, fmt.Sprintf("%s unresolved, newest %s %s", plural(es.Warnings, "warning", "warnings"),
			es.NewestWarning.Kind, es.NewestWarning.RecordedAt.UTC().Format("Jan 2 15:04 UTC")))
	}
	out = append(out, headlineLine{Label: "Health", Text: strings.Join(parts, "; ") + ".", Warn: warn})
	return out
}
