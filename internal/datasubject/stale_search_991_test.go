package datasubject

// GitHub #991 (GDPR design §4.26): a request's free-text search skipped rows
// under another subject's active restriction (§4.25.3); once that
// restriction lifts, the search is stale. Decided from timestamps alone.

import (
	"testing"
	"time"
)

func TestStaleSearch991(t *testing.T) {
	T := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	h := time.Hour
	r := func(subject string, placed, lifted time.Time) Restriction {
		return Restriction{SubjectID: subject, RestrictedAt: placed, LiftedAt: lifted}
	}
	plus1 := time.FixedZone("CET", 3600)
	cases := map[string]struct {
		lifted []Restriction
		stale  bool
		latest time.Time
	}{
		"spans the search":                 {[]Restriction{r("B", T.Add(-h), T.Add(h))}, true, T.Add(h)},
		"lifted before the search":         {[]Restriction{r("B", T.Add(-2*h), T.Add(-h))}, false, time.Time{}},
		"placed after the search":          {[]Restriction{r("B", T.Add(h), T.Add(2*h))}, false, time.Time{}},
		"placed and lifted between":        {[]Restriction{r("B", T.Add(-3*h), T.Add(-2*h))}, false, time.Time{}},
		"lifted exactly at the search":     {[]Restriction{r("B", T.Add(-h), T)}, true, T},
		"placed exactly at the search":     {[]Restriction{r("B", T, T.Add(h))}, true, T.Add(h)},
		"still active (no lift)":           {[]Restriction{r("B", T.Add(-h), time.Time{})}, false, time.Time{}},
		"the subject's own restriction":    {[]Restriction{r("A", T.Add(-h), T.Add(h))}, true, T.Add(h)},
		"two spanning: the latest lift":    {[]Restriction{r("B", T.Add(-h), T.Add(h)), r("C", T.Add(-h), T.Add(3*h))}, true, T.Add(3 * h)},
		"a +01:00 row compares by instant": {[]Restriction{r("B", T.Add(-h).In(plus1), T.Add(h).In(plus1))}, true, T.Add(h)},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			latest, stale := StaleSearch(T, c.lifted)
			if stale != c.stale || !latest.Equal(c.latest) {
				t.Errorf("stale %v latest %v, want %v %v", stale, latest, c.stale, c.latest)
			}
		})
	}
	if _, stale := StaleSearch(time.Time{}, []Restriction{r("B", T.Add(-h), T.Add(h))}); stale {
		t.Error("no search yet: nothing to be stale")
	}
}
