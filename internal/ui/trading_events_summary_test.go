package ui

import (
	"strings"
	"testing"
	"time"
)

// Trading dashboard design, amendment 2026-12-06 (review 6d82): the week's
// 7 reconcile drops collapse to one line with the count derived from the
// events (the design's first draft said 6); the unresolved P&L drift
// warnings lead with their newest event; a gap over 30 minutes or a drop not
// yet recovered is flagged.
func TestSummarizeSafetyEvents(t *testing.T) {
	at := func(d int, hm string) time.Time {
		tm, _ := time.Parse("2006-01-02 15:04", "2026-12-0"+string(rune('0'+d))+" "+hm)
		return tm
	}
	var ev []SafetyEventRow
	for _, d := range []int{1, 2, 3, 4, 5} {
		ev = append(ev, SafetyEventRow{Kind: "reconcile_degraded", Severity: "warn", RecordedAt: at(d, "23:45")},
			SafetyEventRow{Kind: "reconcile_recovered", Severity: "info", RecordedAt: at(d, "23:46")})
	}
	ev = append(ev, SafetyEventRow{Kind: "reconcile_degraded", Severity: "warn", RecordedAt: at(3, "05:17")},
		SafetyEventRow{Kind: "reconcile_recovered", Severity: "info", RecordedAt: at(3, "05:18")},
		SafetyEventRow{Kind: "reconcile_degraded", Severity: "warn", RecordedAt: at(5, "06:21")},
		SafetyEventRow{Kind: "reconcile_recovered", Severity: "info", RecordedAt: at(5, "06:22")})
	for h := 15; h <= 20; h++ {
		ev = append(ev, SafetyEventRow{Kind: "pnl_drift", Severity: "warn", SeverityClass: "warn", RecordedAt: at(2, string(rune('0'+h/10))+string(rune('0'+h%10))+":00"),
			Detail: map[string]any{"diff_usd": 17.4367343, "tolerance_usd": 10}})
	}
	s := summarizeSafetyEvents(ev)
	if s.Drops != 7 || s.Unrecovered != 0 || s.Warnings != 6 {
		t.Fatalf("drops %d unrecovered %d warnings %d, want 7, 0, 6", s.Drops, s.Unrecovered, s.Warnings)
	}
	if len(s.Lines) != 2 || !strings.HasPrefix(s.Lines[0].Text, "pnl_drift: 6 events, newest Dec 2 20:00 UTC (diff_usd 17.4367343, tolerance_usd 10)") || !s.Lines[0].Alert {
		t.Fatalf("lines %+v, want the drift warning first with its newest detail", s.Lines)
	}
	if !strings.Contains(s.Lines[1].Text, "reconcile: dropped 7 times (Dec 1 to Dec 5), all recovered; longest gap 1m0s") || s.Lines[1].Alert {
		t.Fatalf("reconcile line %+v", s.Lines[1])
	}
	// A long gap and a drop still open are flagged.
	open := summarizeSafetyEvents([]SafetyEventRow{
		{Kind: "reconcile_degraded", RecordedAt: at(1, "10:00")}, {Kind: "reconcile_recovered", RecordedAt: at(1, "11:00")},
		{Kind: "reconcile_degraded", RecordedAt: at(2, "10:00")},
	})
	if open.Unrecovered != 1 || !open.Lines[0].Alert || !strings.Contains(open.Lines[0].Text, "not recovered yet") || !strings.Contains(open.Lines[0].Text, "1h0m0s") {
		t.Fatalf("open drop: %+v", open)
	}
	// Two drops before one recovery: the gap runs from the first (review 88fc F4).
	twice := summarizeSafetyEvents([]SafetyEventRow{
		{Kind: "reconcile_degraded", RecordedAt: at(1, "10:00")}, {Kind: "reconcile_degraded", RecordedAt: at(1, "10:20")},
		{Kind: "reconcile_recovered", RecordedAt: at(1, "10:45")},
	})
	if twice.Drops != 2 || !strings.Contains(twice.Lines[0].Text, "longest gap 45m0s") || !twice.Lines[0].Alert {
		t.Fatalf("interleaved drops: %+v", twice)
	}
	// A recovery whose drop was before the window says so, not "dropped 0 times".
	late := summarizeSafetyEvents([]SafetyEventRow{{Kind: "reconcile_recovered", RecordedAt: at(1, "00:01")}})
	if len(late.Lines) != 1 || !strings.Contains(late.Lines[0].Text, "the drop was before this window") || late.Drops != 0 {
		t.Fatalf("recovery without a drop: %+v", late)
	}
}
