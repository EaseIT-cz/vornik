package ui

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// Security events, summarised (trading dashboard design, amendment
// 2026-12-06): a week of reconcile_degraded/reconcile_recovered pairs was
// 755 of the page's ~1,600 words, and the one unresolved warning (P&L drift)
// sat among them. Paired kinds collapse to counts and the longest gap;
// any other warn-or-worse kind keeps its newest event in view. The full list
// stays under a disclosure.

// eventGapAlert is the gap after which a feed drop gets a line of its own.
const eventGapAlert = 30 * time.Minute

// safetySummaryLine is one summary line of the security-events block.
type safetySummaryLine struct {
	Text          string
	SeverityClass string // warn and alert lines are styled as such
	Alert         bool   // a feed gap over eventGapAlert, or an unpaired warning
}

// safetySummary is the block's summary and the figures the headline reuses.
type safetySummary struct {
	Lines []safetySummaryLine
	// Drops and Unrecovered count degraded/recovered pairs; Warnings counts
	// unpaired warn-or-worse events; NewestWarning is the newest of those.
	Drops, Unrecovered, Warnings int
	NewestWarning                *SafetyEventRow
}

// pairAcc accumulates one degraded/recovered pair kind (e.g. reconcile).
type pairAcc struct {
	drops, recovered int
	open             *time.Time
	longest          time.Duration
	first, last      time.Time
}

// kindAcc accumulates one unpaired event kind.
type kindAcc struct {
	n      int
	newest SafetyEventRow
}

func summarizeSafetyEvents(events []SafetyEventRow) safetySummary {
	pairs, kinds, order := collectSafetyEvents(events)
	var s safetySummary
	s.Lines = append(s.Lines, warningLines(&s, kinds, order)...) // unresolved first
	s.Lines = append(s.Lines, pairLines(&s, pairs)...)
	s.Lines = append(s.Lines, infoLines(kinds, order)...)
	return s
}

// collectSafetyEvents walks the events oldest first: *_degraded and
// *_recovered kinds pair up by their prefix; every other kind is counted,
// keeping its newest event. order is the unpaired kinds' first-seen order.
func collectSafetyEvents(events []SafetyEventRow) (map[string]*pairAcc, map[string]*kindAcc, []string) {
	sorted := append([]SafetyEventRow(nil), events...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].RecordedAt.Before(sorted[j].RecordedAt) })
	pairs, kinds := map[string]*pairAcc{}, map[string]*kindAcc{}
	var order []string
	pairFor := func(base string, at time.Time) *pairAcc {
		p := pairs[base]
		if p == nil {
			p = &pairAcc{first: at}
			pairs[base] = p
		}
		p.last = at
		return p
	}
	for _, e := range sorted {
		if base, ok := strings.CutSuffix(e.Kind, "_degraded"); ok {
			p := pairFor(base, e.RecordedAt)
			p.drops++
			if p.open == nil { // a second drop before a recovery keeps the first start (review 88fc F4)
				t := e.RecordedAt
				p.open = &t
			}
			continue
		}
		if base, ok := strings.CutSuffix(e.Kind, "_recovered"); ok {
			p := pairFor(base, e.RecordedAt)
			p.recovered++
			if p.open != nil {
				if gap := e.RecordedAt.Sub(*p.open); gap > p.longest {
					p.longest = gap
				}
				p.open = nil
			}
			continue
		}
		k := kinds[e.Kind]
		if k == nil {
			k = &kindAcc{}
			kinds[e.Kind] = k
			order = append(order, e.Kind)
		}
		k.n++
		k.newest = e
	}
	return pairs, kinds, order
}

func isWarning(e SafetyEventRow) bool { return e.Severity == "warn" || e.Severity == "critical" }

// warningLines is one line per unpaired warn-or-worse kind, with its newest
// event: these are the ones nobody resolved.
func warningLines(s *safetySummary, kinds map[string]*kindAcc, order []string) []safetySummaryLine {
	var out []safetySummaryLine
	for _, kind := range order {
		k := kinds[kind]
		if !isWarning(k.newest) {
			continue
		}
		newest := k.newest
		s.Warnings += k.n
		if s.NewestWarning == nil || newest.RecordedAt.After(s.NewestWarning.RecordedAt) {
			s.NewestWarning = &newest
		}
		out = append(out, safetySummaryLine{
			Text:          fmt.Sprintf("%s: %s, newest %s%s", kind, plural(k.n, "event", "events"), newest.RecordedAt.UTC().Format("Jan 2 15:04 UTC"), detailSuffix(newest.Detail)),
			SeverityClass: newest.SeverityClass, Alert: true,
		})
	}
	return out
}

// pairLines is one line per pair kind: drops, span, recovery and the
// longest gap; a gap over eventGapAlert or an open drop is an alert.
func pairLines(s *safetySummary, pairs map[string]*pairAcc) []safetySummaryLine {
	bases := make([]string, 0, len(pairs))
	for b := range pairs {
		bases = append(bases, b)
	}
	sort.Strings(bases)
	var out []safetySummaryLine
	for _, b := range bases {
		p := pairs[b]
		s.Drops += p.drops
		state := "all recovered"
		if p.open != nil {
			s.Unrecovered++
			state = "the last one not recovered yet"
		}
		if p.drops == 0 { // its drop was before this window (review 88fc F4)
			out = append(out, safetySummaryLine{Text: fmt.Sprintf("%s: recovered %d %s; the drop was before this window", b, p.recovered, timesWord(p.recovered))})
			continue
		}
		line := safetySummaryLine{Text: fmt.Sprintf("%s: dropped %d %s (%s to %s), %s; longest gap %s",
			b, p.drops, timesWord(p.drops), p.first.Format("Jan 2"), p.last.Format("Jan 2"), state, p.longest.Round(time.Second))}
		if p.longest > eventGapAlert || p.open != nil {
			line.Alert, line.SeverityClass = true, "warn"
		}
		out = append(out, line)
	}
	return out
}

// infoLines is a count line per remaining informational kind.
func infoLines(kinds map[string]*kindAcc, order []string) []safetySummaryLine {
	var out []safetySummaryLine
	for _, kind := range order {
		if k := kinds[kind]; !isWarning(k.newest) {
			out = append(out, safetySummaryLine{Text: fmt.Sprintf("%s: %d", kind, k.n), SeverityClass: k.newest.SeverityClass})
		}
	}
	return out
}

// detailSuffix renders an event's detail fields compactly, sorted by key.
func detailSuffix(d map[string]any) string {
	if len(d) == 0 {
		return ""
	}
	keys := make([]string, 0, len(d))
	for k := range d {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		v := []rune(fmt.Sprint(d[k]))
		if len(v) > 80 { // the full text stays in the disclosure below; cut on a rune (review 88fc F7)
			v = append(v[:77], []rune("...")...)
		}
		parts = append(parts, k+" "+string(v))
	}
	return " (" + strings.Join(parts, ", ") + ")"
}

func timesWord(n int) string {
	if n == 1 {
		return "time"
	}
	return "times"
}
