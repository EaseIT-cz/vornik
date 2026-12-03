package cronnext

// Acceptance suite for rw-03-cron-next (benchmark design, amendment
// #260/#790; §12.24). Written from the task's specification, never shown to
// the agents. Pinned API (all in the prompt):
//   func Parse(expr string) (*Schedule, error)
//   func (s *Schedule) Next(after time.Time) time.Time
// Five fields: minute hour day-of-month month day-of-week (0-7, 0 and 7 are
// Sunday). Next returns the first matching minute strictly after `after`, in
// after's location, with zero seconds; the zero Time when none exists in the
// next five years.

import (
	"testing"
	"time"
)

func accAt(s string) time.Time {
	t, err := time.Parse("2006-01-02 15:04:05", s)
	if err != nil {
		panic(err)
	}
	return t
}

func accNext(t *testing.T, expr, after string) time.Time {
	t.Helper()
	s, err := Parse(expr)
	if err != nil {
		t.Fatalf("Parse(%q): %v", expr, err)
	}
	return s.Next(accAt(after))
}

func accWant(t *testing.T, expr, after, want string) {
	t.Helper()
	if got := accNext(t, expr, after); !got.Equal(accAt(want)) {
		t.Errorf("Next(%q after %s) = %s, want %s", expr, after, got, want)
	}
}

func TestAcceptance_StepsAndSeconds(t *testing.T) {
	accWant(t, "*/15 * * * *", "2026-11-18 10:07:30", "2026-11-18 10:15:00")
	accWant(t, "*/15 * * * *", "2026-11-18 10:59:59", "2026-11-18 11:00:00")
}

func TestAcceptance_StrictlyAfter(t *testing.T) {
	accWant(t, "30 9 * * *", "2026-11-18 09:30:00", "2026-11-19 09:30:00")
}

func TestAcceptance_DayOfMonthAndDayOfWeekCombineWithOR(t *testing.T) {
	// 2026-11-30 is a Monday, 2026-12-01 a Tuesday, 2026-12-07 a Monday.
	accWant(t, "0 0 1 * 1", "2026-11-30 00:00:00", "2026-12-01 00:00:00")
	accWant(t, "0 0 1 * 1", "2026-12-01 00:00:00", "2026-12-07 00:00:00")
	// Only one of them restricted: that one alone decides.
	accWant(t, "0 0 1 * *", "2026-12-01 00:00:00", "2027-01-01 00:00:00")
	accWant(t, "0 0 * * 1", "2026-12-01 00:00:00", "2026-12-07 00:00:00")
}

func TestAcceptance_SundayIsZeroOrSeven(t *testing.T) {
	// 2026-11-22 is a Sunday.
	accWant(t, "0 0 * * 7", "2026-11-18 00:00:00", "2026-11-22 00:00:00")
	accWant(t, "0 0 * * 0", "2026-11-18 00:00:00", "2026-11-22 00:00:00")
}

func TestAcceptance_FebruaryTheTwentyNinth(t *testing.T) {
	accWant(t, "0 12 29 2 *", "2026-03-01 00:00:00", "2028-02-29 12:00:00")
}

func TestAcceptance_RangesStepsAndLists(t *testing.T) {
	// Weekdays at 9, 13, 17 and 20. 2026-11-20 is a Friday.
	expr := "0 9-17/4,20 * * 1-5"
	accWant(t, expr, "2026-11-20 13:00:00", "2026-11-20 17:00:00")
	accWant(t, expr, "2026-11-20 17:00:00", "2026-11-20 20:00:00")
	accWant(t, expr, "2026-11-20 20:00:00", "2026-11-23 09:00:00")
}

func TestAcceptance_AnImpossibleScheduleNeverFires(t *testing.T) {
	if got := accNext(t, "0 0 30 2 *", "2026-01-01 00:00:00"); !got.IsZero() {
		t.Fatalf("February 30 fired at %s", got)
	}
}

func TestAcceptance_InvalidExpressionsAreRefused(t *testing.T) {
	for _, expr := range []string{"60 * * * *", "* * * *", "* * * * * *", "*/0 * * * *", "5-3 * * * *", "* 24 * * *", "* * 0 * *", "* * * 13 *", "* * * * 8", "a * * * *"} {
		if _, err := Parse(expr); err == nil {
			t.Errorf("Parse(%q) accepted an invalid expression", expr)
		}
	}
}
