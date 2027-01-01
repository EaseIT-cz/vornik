package projectarchive

import (
	"context"
	"errors"
	"time"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
)

// RestrictedError is the refusal to delete a project that has records of people
// under an active restriction (Art 18, GitHub #1474).
//
// see LLD § https://docs.vornik.io "Q. Records under a restriction"
type RestrictedError = persistence.RestrictedError

// RestrictedText says how many records of how many people are under a restriction.
func RestrictedText(r persistence.RestrictedRecords) string {
	return (&RestrictedError{RestrictedRecords: r}).Error()
}

// Restricted returns the first RestrictedError among errs, or nil.
func Restricted(errs ...error) *RestrictedError {
	var held *RestrictedError
	for _, err := range errs {
		if errors.As(err, &held) {
			return held
		}
	}
	return nil
}

// checkRestricted stops the deletion of p while records in it are under a
// restriction and nobody confirmed the deletion. A confirmation covers the
// restrictions that were in force when it was given: a deletion that failed is
// tried again each hour, and must not take what was restricted since. A
// count that fails stops the deletion too.
//
// confirmed is the moment of the confirmation, for DeleteProjectData, which asks
// the same again in its transaction (GitHub #1494).
func (s *Sweeper) checkRestricted(ctx context.Context, p *registry.Project) (held persistence.RestrictedRecords, confirmed time.Time, err error) {
	if s.cfg.DataDeleter == nil {
		return held, confirmed, nil
	}
	if p.Lifecycle.RestrictedDeletionConfirmedBy != "" {
		// delete-now writes both in one change. Without a readable date the
		// confirmation covers nothing.
		confirmed, _ = p.ScheduledDeletion()
	}
	if held, err = s.cfg.DataDeleter.RestrictedRecords(ctx, p.ID, confirmed); err == nil {
		err = held.Refusal()
	}
	return held, confirmed, err
}
