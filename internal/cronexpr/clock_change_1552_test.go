package cronexpr

import (
	"testing"
	"time"
)

// GitHub #1552: a schedule at a local time that the spring clock change skips
// did not run that day, and a weekly or monthly one waited for its next turn.
func TestNext_1552_ASkippedLocalTimeRunsAtTheChange(t *testing.T) {
	for _, tc := range []struct {
		name, zone, expr, after string
		want                    []string // local times, in order
	}{
		{"daily", "Europe/Prague", "30 2 * * *", "2027-03-27 12:00", []string{"2027-03-28 03:00", "2027-03-29 02:30"}},
		{"daily at the first skipped minute", "Europe/Prague", "0 2 * * *", "2027-03-27 12:00", []string{"2027-03-28 03:00", "2027-03-29 02:00"}},
		{"daily after the gap", "Europe/Prague", "0 3 * * *", "2027-03-27 12:00", []string{"2027-03-28 03:00", "2027-03-29 03:00"}},
		{"weekly", "Europe/Prague", "30 2 * * 0", "2027-03-22 12:00", []string{"2027-03-28 03:00", "2027-04-04 02:30"}},
		{"monthly", "Europe/Prague", "30 2 28 * *", "2027-03-01 12:00", []string{"2027-03-28 03:00", "2027-04-28 02:30"}},
		{"another day", "Europe/Prague", "30 2 * * 1", "2027-03-27 12:00", []string{"2027-03-29 02:30"}},
		{"hourly", "Europe/Prague", "30 * * * *", "2027-03-28 01:00", []string{"2027-03-28 01:30", "2027-03-28 03:30", "2027-03-28 04:30"}},
		{"every 15 minutes", "Europe/Prague", "*/15 * * * *", "2027-03-28 01:30", []string{"2027-03-28 01:45", "2027-03-28 03:00", "2027-03-28 03:15"}},
		{"twice in the gap, once at the change", "Europe/Prague", "10,40 2 * * *", "2027-03-27 12:00", []string{"2027-03-28 03:00", "2027-03-29 02:10"}},
		{"west of UTC", "America/New_York", "30 2 * * *", "2027-03-13 12:00", []string{"2027-03-14 03:00", "2027-03-15 02:30"}},
		{"half an hour", "Australia/Lord_Howe", "15 2 * * *", "2027-10-02 12:00", []string{"2027-10-03 02:30", "2027-10-04 02:15"}},
		{"a year later", "Europe/Prague", "30 2 * 3 0", "2026-04-01 00:00", []string{"2027-03-07 02:30", "2027-03-14 02:30", "2027-03-21 02:30", "2027-03-28 03:00"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			loc, err := time.LoadLocation(tc.zone)
			if err != nil {
				t.Skip("no zoneinfo")
			}
			at, err := time.ParseInLocation("2006-01-02 15:04", tc.after, loc)
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range tc.want {
				at, err = NextFireAtIn(tc.expr, at, loc)
				if err != nil {
					t.Fatal(err)
				}
				if got := at.In(loc).Format("2006-01-02 15:04"); got != want {
					t.Fatalf("got %s, want %s", got, want)
				}
			}
		})
	}
}

// The floor of one run an hour is checked on the parser's own times: 01:30 and
// 02:30 stay an hour apart, although the change is 30 minutes after 01:30.
func TestMinGap_1552_IgnoresTheRunAtTheChange(t *testing.T) {
	loc, err := time.LoadLocation("Europe/Prague")
	if err != nil {
		t.Skip("no zoneinfo")
	}
	got, err := MinGap("30 1,2 * * *", loc, 800)
	if err != nil || got != time.Hour {
		t.Fatalf("got %s, %v; want 1h", got, err)
	}
}
