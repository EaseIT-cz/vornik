package persistence

import (
	"context"
	"database/sql"
)

// RestrictedOperatorProfiles wraps the operator-profile repository the
// dispatcher reads (GitHub #990, GDPR design §4.28.2 item 3). A profile
// linked to a subject under an active Art 18 restriction is neither read
// into the dispatcher's prompt nor overwritten by its update tool: Get,
// Upsert and SetKey return ErrRowRestricted, List leaves it out. A failed check refuses
// too. Delete passes through (erasure has its own path).
type RestrictedOperatorProfiles struct {
	inner  OperatorProfileRepository
	screen *SQLRestrictionScreen
}

// NewRestrictedOperatorProfiles wraps inner, checking restrictions in db.
func NewRestrictedOperatorProfiles(inner OperatorProfileRepository, db *sql.DB) *RestrictedOperatorProfiles {
	r := &RestrictedOperatorProfiles{inner: inner, screen: &SQLRestrictionScreen{}}
	if db != nil {
		r.screen = NewSQLRestrictionScreen(db)
	}
	return r
}

var _ OperatorProfileRepository = (*RestrictedOperatorProfiles)(nil)

func (r *RestrictedOperatorProfiles) refuse(ctx context.Context, operatorID string) error {
	got, err := r.screen.RestrictedLinkedRows(ctx, LinkedTableOperatorProfile, []string{operatorID})
	if err != nil {
		return err
	}
	if got[operatorID] {
		return ErrRowRestricted
	}
	return nil
}

// Get implements OperatorProfileRepository.
func (r *RestrictedOperatorProfiles) Get(ctx context.Context, operatorID string) (*OperatorProfile, error) {
	if err := r.refuse(ctx, operatorID); err != nil {
		return nil, err
	}
	return r.inner.Get(ctx, operatorID)
}

// Upsert implements OperatorProfileRepository.
func (r *RestrictedOperatorProfiles) Upsert(ctx context.Context, profile *OperatorProfile) error {
	if profile != nil {
		if err := r.refuse(ctx, profile.OperatorID); err != nil {
			return err
		}
	}
	return r.inner.Upsert(ctx, profile)
}

// SetKey implements OperatorProfileRepository.
func (r *RestrictedOperatorProfiles) SetKey(ctx context.Context, operatorID, key, value string) error {
	if err := r.refuse(ctx, operatorID); err != nil {
		return err
	}
	return r.inner.SetKey(ctx, operatorID, key, value)
}

// Delete implements OperatorProfileRepository.
func (r *RestrictedOperatorProfiles) Delete(ctx context.Context, operatorID string) error {
	return r.inner.Delete(ctx, operatorID)
}

// List implements OperatorProfileRepository, leaving restricted profiles out.
func (r *RestrictedOperatorProfiles) List(ctx context.Context, limit int) ([]*OperatorProfile, error) {
	all, err := r.inner.List(ctx, limit)
	if err != nil || len(all) == 0 {
		return all, err
	}
	ids := make([]string, 0, len(all))
	for _, p := range all {
		ids = append(ids, p.OperatorID)
	}
	restricted, err := r.screen.RestrictedLinkedRows(ctx, LinkedTableOperatorProfile, ids)
	if err != nil {
		return nil, err
	}
	out := all[:0]
	for _, p := range all {
		if !restricted[p.OperatorID] {
			out = append(out, p)
		}
	}
	return out, nil
}
