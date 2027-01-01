package missions

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// GitHub #1361: on Friday 2026-12-25 a mission that looks "every Monday"
// went to sleep until "Monday 2026-12-29", a Tuesday: the state it reads named
// no weekday. It now names today's and the coming ones, and the answer to
// mission_wait says which day was chosen.
func TestWeekday1361_TheStateNamesTheDays(t *testing.T) {
	w := newWorld(t)
	m := w.start(StartParams{})
	friday := time.Date(2099, 12, 25, 6, 56, 0, 0, time.UTC)
	w.pass(friday.Sub(w.now()))
	w.model.then(call("mission_wait", map[string]any{"until": "2099-12-28T06:00:00Z", "reason": "the next look"}))
	w.scan()
	seen := w.model.seen()
	require.Contains(t, seen, "State now, Friday 2099-12-25T06:56")
	require.Contains(t, seen, "Sat 2099-12-26, Sun 2099-12-27, Mon 2099-12-28, Tue 2099-12-29, Wed 2099-12-30, Thu 2099-12-31, Fri 2100-01-01")

	require.Contains(t, w.transcript(m.ID), "sleeps until Monday 2099-12-28T06:00:00Z")
}

// GitHub #1361: a mission that checks in every Monday went to sleep until
// "Monday 2028-01-04", a year too late, and nobody was told: the call ends the
// turn, so the model never read the day back. A wait over 31 days is now asked
// back once; the same time again is taken.
func TestLongWait1361_IsAskedBackOnce(t *testing.T) {
	w := newWorld(t)
	m := w.start(StartParams{})
	year := w.waitCall(375 * 24 * time.Hour)
	w.model.then(year, w.waitCall(72*time.Hour))
	w.scan()
	require.Equal(t, 2, w.model.callCount(), "the turn goes on after the first call")
	require.Contains(t, w.model.seen(), "375 days from now")
	require.WithinDuration(t, w.now().Add(72*time.Hour), *w.get(m.ID).NextWakeAt, time.Minute)

	w.pass(73 * time.Hour)
	year = w.waitCall(375 * 24 * time.Hour)
	w.model.then(year, year)
	w.scan()
	require.WithinDuration(t, w.now().Add(375*24*time.Hour), *w.get(m.ID).NextWakeAt, time.Minute, "meant twice is meant")

	w.pass(376 * 24 * time.Hour)
	w.model.then(w.waitCall(31 * 24 * time.Hour))
	w.scan()
	require.WithinDuration(t, w.now().Add(31*24*time.Hour), *w.get(m.ID).NextWakeAt, time.Minute, "a month is not asked back")
}
