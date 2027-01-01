package api

import (
	"net/http"

	"vornik.io/vornik/internal/persistence"
)

// Who may change a project's keys over REST (GitHub #1714;
// 18-security-and-tenancy.md, "Amendment 2026-12-31 (audit #1697)"). The
// routes asked only whether the caller may see the project, while the
// console's keys page asked for an administrator.

// mayAdministerKeys is the console's rule for the same actions
// (projectKeysMayMutate): an administrator, or a managed instance's owner.
func (s *Server) mayAdministerKeys(r *http.Request) bool {
	return s.operatorSurfaceAccess(r, SurfaceProjectKeys) == OperatorSurfaceAllowed
}

// mayManageKey adds the one thing a project member may do (#1212): revoke the
// companion key they made or hold, and change its cap. use is the caller's
// CredentialUse: All for whoever administers keys, else the keys they hold.
func mayManageKey(r *http.Request, key *persistence.APIKey, use CredentialUse) bool {
	if use.All {
		return true
	}
	me := RequestPrincipal(r.Context())
	return key.ClientKind != "" && (use.Sees(key.ID) || (me != "" && key.CreatedBy == me))
}

// requireKeyAdmin answers 403 unless mayAdministerKeys. It is not 404: a
// member of the project may list its keys.
func (s *Server) requireKeyAdmin(w http.ResponseWriter, r *http.Request) bool {
	allowed := s.mayAdministerKeys(r)
	s.logTenantAdminDecision(r, SurfaceProjectKeys, allowed)
	if !allowed {
		respondError(w, http.StatusForbidden, "KEY_MANAGEMENT_OPERATOR_ONLY",
			"only an administrator may create or change a project's keys: use an admin session, or a key listed in admin.allowed_keys (admin.enabled: true)")
	}
	return allowed
}

// requireKeyManager answers 403 unless mayManageKey.
func (s *Server) requireKeyManager(w http.ResponseWriter, r *http.Request, key *persistence.APIKey) bool {
	if mayManageKey(r, key, s.credentialUse(r)) {
		return true
	}
	respondError(w, http.StatusForbidden, "KEY_NOT_YOURS",
		"only an administrator, or whoever made this companion key, may do this")
	return false
}

// bindCompanionKey ties a new companion key to the account of the project
// member who made it, so the key stops when the account is disabled or loses
// the project. An administrator's key stays unbound: it may be for a machine or
// for somebody else.
func (s *Server) bindCompanionKey(r *http.Request, keyID string) error {
	account := SessionUserID(r.Context())
	if account == "" || s.accounts == nil || s.mayAdministerKeys(r) {
		return nil
	}
	return s.accounts.AssignKey(r.Context(), account, keyID, operatorActor(r))
}
