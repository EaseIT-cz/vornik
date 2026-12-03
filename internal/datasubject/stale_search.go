package datasubject

import "time"

// StaleSearch reports whether a free-text search at searchedAt is stale
// (GitHub #991, GDPR design §4.26): some restriction was active at that
// moment (restricted_at <= searchedAt <= lifted_at) and has been lifted since,
// so rows the search skipped are searchable now. The searching subject's
// own restriction counts too: the predicate hides a row when any linked
// subject is restricted (review 88b9 F1). latest is the newest such lift.
// Instants are compared, so a row read with any offset compares by the
// moment it names. A zero searchedAt (no search yet) is never stale; a
// restriction with no lift never counts.
func StaleSearch(searchedAt time.Time, lifted []Restriction) (latest time.Time, stale bool) {
	if searchedAt.IsZero() {
		return time.Time{}, false
	}
	for _, r := range lifted {
		if r.LiftedAt.IsZero() {
			continue
		}
		// Both ends inclusive: a search at the instant a restriction was
		// placed or lifted may or may not have seen it, and a false "search
		// again" costs one search while a missed one leaves an erasure
		// incomplete (review ee30 finding 3).
		if !r.RestrictedAt.After(searchedAt) && !r.LiftedAt.Before(searchedAt) {
			stale = true
			if r.LiftedAt.After(latest) {
				latest = r.LiftedAt
			}
		}
	}
	return latest, stale
}
