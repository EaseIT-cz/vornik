package api

import (
	"context"
	"net/http"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/actor"
	"vornik.io/vornik/internal/persistence"
)

// CredentialUse says which rows of use per credential (searches, spend, last
// seen) a reader may see. A key is often named after a person, so such a row
// shows what that person did (GitHub #1407; adoption design, "Amendment
// 2026-12-25"). The zero value sees no row.
type CredentialUse struct {
	// All: an administrator, who may read every row.
	All bool
	own map[string]bool
}

// Sees reports whether the reader may see the row of an API key id or of a
// stored actor ("user:<id>", "api_key:<id>").
func (u CredentialUse) Sees(id string) bool { return u.All || (id != "" && u.own[id]) }

// CredentialUseFor is the one decision. All rows are for whoever may administer
// project keys (auth off, an admin key or session, a managed instance's owner),
// never for an agent's key. Everyone else sees the key they present, and their
// account with the keys bound to it. When the accounts cannot be read, the
// bound keys are left out: a failure hides rows.
func CredentialUseFor(ctx context.Context, r *http.Request, isAdminKey func(string) bool, people persistence.IdentityRepository, logger zerolog.Logger) CredentialUse {
	if !IsAgentKey(r.Context()) && OperatorSurfaceAccessFor(r, isAdminKey, SurfaceProjectKeys) == OperatorSurfaceAllowed {
		return CredentialUse{All: true}
	}
	own := map[string]bool{}
	addKey := func(id string) {
		if id != "" {
			own[id], own[actor.APIKey(id).String()] = true, true
		}
	}
	addKey(APIKeyIDFromContext(r.Context()))
	userID := StartedByViewer(r, isAdminKey).UserID
	if userID == "" {
		return CredentialUse{own: own}
	}
	own[actor.User(userID).String()] = true
	if people == nil {
		return CredentialUse{own: own}
	}
	users, err := people.ListUsers(ctx)
	if err != nil {
		logger.Warn().Err(err).Msg("credential use: the accounts could not be read; the reader's bound keys are not shown")
		return CredentialUse{own: own}
	}
	for _, u := range users {
		if u.UserID != userID {
			continue
		}
		for _, id := range u.Identities {
			if id.Channel == string(actor.KindAPIKey) {
				addKey(id.ExternalID)
			}
		}
	}
	return CredentialUse{own: own}
}

func (s *Server) credentialUse(r *http.Request) CredentialUse {
	return CredentialUseFor(r.Context(), r, s.isAdminClassKey, s.featureIdentityRepo, s.logger)
}
