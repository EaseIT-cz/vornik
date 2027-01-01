package reminders

import (
	"errors"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
)

func TestResumeAt1541(t *testing.T) {
	now := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	later := now.Add(2 * time.Hour)
	for _, tc := range []struct {
		name string
		rem  persistence.Reminder
		want time.Time
		err  error
	}{
		{"recurring", persistence.Reminder{CronExpr: "0 9 * * *", FireAt: now.Add(-time.Hour)}, time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC), nil},
		{"one-shot to come", persistence.Reminder{FireAt: later}, later, nil},
		{"one-shot passed", persistence.Reminder{FireAt: now}, time.Time{}, ErrTimePassed},
	} {
		got, err := ResumeAt(&tc.rem, now)
		if !got.Equal(tc.want) || !errors.Is(err, tc.err) {
			t.Errorf("%s: %v, %v", tc.name, got, err)
		}
	}
}
