package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"vornik.io/vornik/internal/authz"
	"vornik.io/vornik/internal/persistence"
)

// profileDeleter is what a forget needs of the profile store.
type profileDeleter interface {
	Get(ctx context.Context, operatorID string) (*persistence.OperatorProfile, error)
	Delete(ctx context.Context, operatorID string) error
}

// ForgetOperatorProfile deletes an operator's profile and every channel identity that
// is linked to it, and records who did it. The REST route (and with it
// vornikctl) and the console's profile page call it: the page used to leave the
// links behind (GitHub #1541). found is false when no profile was stored.
//
// The links go first. If they cannot be deleted the profile is still there, so
// the caller sees the failure and the page can repeat it.
func ForgetOperatorProfile(ctx context.Context, profiles profileDeleter, links persistence.OperatorIdentityLinkRepository, audit persistence.AdminAuditRepository, actor authz.Actor, id, rationale string) (found bool, err error) {
	switch _, err := profiles.Get(ctx, id); {
	case err == nil:
		found = true
	case !errors.Is(err, persistence.ErrNotFound):
		return false, fmt.Errorf("read the profile: %w", err)
	}
	if links != nil {
		if err := links.DeleteAllForOperator(ctx, id); err != nil {
			return found, fmt.Errorf("delete the linked identities: %w", err)
		}
	}
	if err := profiles.Delete(ctx, id); err != nil {
		return found, fmt.Errorf("delete the profile: %w", err)
	}
	if audit == nil {
		return found, nil
	}
	after, _ := json.Marshal(map[string]string{"rationale": rationale})
	if err := audit.Insert(ctx, &persistence.AdminAuditEntry{
		ID: persistence.GenerateID("admaud"), Principal: actor.Principal, Source: actor.Source,
		Action: "operator_profile.forgotten", Target: id, After: string(after),
		IP: actor.IP, UserAgent: actor.UserAgent,
	}); err != nil {
		return found, fmt.Errorf("the profile and its linked identities are deleted, but this could not be recorded: %w", err)
	}
	return found, nil
}
