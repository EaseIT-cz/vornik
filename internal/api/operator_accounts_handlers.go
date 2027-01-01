package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"vornik.io/vornik/internal/authz"
	"vornik.io/vornik/internal/persistence"
)

// CE operator shell — account management (2026-09-13 config-assistant
// review R1/R2, plan §2). These routes are COMMUNITY: they live under
// /api/v1/operator/ (never /api/v1/admin/, whose prefix carries the EE
// admin-gate invariant) and gate on requireOperatorScope (since #495) — operator
// scope PLUS an explicit operator/admin capability, never merely an
// unrestricted project set or an X-Control-Plane header (R2).

// WithAccountsService wires the CE account-management service and the
// resolver the operator shell reads through. Nil leaves the routes at 503.
func WithAccountsService(acc *authz.Accounts) ServerOption {
	return func(s *Server) { s.accounts = acc }
}

// The CE operator shell's gate (review R2) was requireOperatorCapability, a
// second implementation layered on requireOperatorScope. Since GitHub #495
// requireOperatorScope itself requires the explicit capability (an admin
// session or an admin.allowed_keys key; auth off passes), so these routes
// call it directly and an unrestricted static key with no allowlist entry is
// refused with the same named 403 on every operator route.

// operatorActor names the caller for the audit row: a stable id, never a
// bearer secret (RequestPrincipal). A session was "session:<user id>" until
// 2026-12-26 (#1463).
func operatorActor(r *http.Request) authz.Actor {
	a := authz.Actor{Source: "api", IP: clientIPFromRequest(r), UserAgent: r.UserAgent()}
	a.Principal = RequestPrincipal(r.Context())
	if a.Principal == "" && !IsAuthEnabledFromContext(r.Context()) {
		a.Principal = "auth-disabled"
	}
	return a
}

type accountJSON struct {
	ID             string                `json:"id"`
	DisplayName    string                `json:"displayName"`
	Disabled       bool                  `json:"disabled"`
	Role           string                `json:"role"` // "" = awaiting access
	Projects       []string              `json:"projects"`
	Identities     []accountIdentityJSON `json:"identities"`
	ActiveSessions int                   `json:"activeSessions"`
	CreatedAt      time.Time             `json:"createdAt"`
}

type accountIdentityJSON struct {
	Channel    string `json:"channel"`
	ExternalID string `json:"externalId"`
	Display    string `json:"display,omitempty"`
	// Email is what the sign-in provider sent; EmailVerified false means the
	// provider did not vouch for it (GitHub #1187).
	Email         string `json:"email,omitempty"`
	EmailVerified bool   `json:"emailVerified"`
}

func toAccountJSON(v persistence.UserAdminView) accountJSON {
	out := accountJSON{ID: v.UserID, DisplayName: v.DisplayName, Disabled: v.Disabled, Role: v.Role,
		Projects: v.Projects, ActiveSessions: v.ActiveSessions, CreatedAt: v.CreatedAt}
	if out.Projects == nil {
		out.Projects = []string{}
	}
	out.Identities = make([]accountIdentityJSON, 0, len(v.Identities))
	for _, i := range v.Identities {
		out.Identities = append(out.Identities, accountIdentityJSON{Channel: i.Channel, ExternalID: i.ExternalID, Display: i.Display,
			Email: i.Email, EmailVerified: i.EmailVerified})
	}
	return out
}

// accountChangeTimeout bounds a request that reads or changes accounts. A
// variable for tests.
var accountChangeTimeout = 10 * time.Second

// OperatorAccounts handles GET (list) and POST (create) on
// /api/v1/operator/accounts.
func (s *Server) OperatorAccounts(w http.ResponseWriter, r *http.Request) {
	if !s.requireOperatorScopeFor(w, r, SurfaceOperatorAccounts) {
		return
	}
	if s.accounts == nil {
		respondError(w, http.StatusServiceUnavailable, "IDENTITY_UNAVAILABLE", "identity core not wired on this daemon")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), accountChangeTimeout)
	defer cancel()
	switch r.Method {
	case http.MethodGet:
		views, err := s.accounts.List(ctx)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "INTERNAL", "list failed: "+err.Error())
			return
		}
		out := make([]accountJSON, 0, len(views))
		for _, v := range views {
			out = append(out, toAccountJSON(v))
		}
		respondJSON(w, http.StatusOK, map[string]any{"accounts": out, "count": len(out)})
	case http.MethodPost:
		var req struct {
			DisplayName string   `json:"displayName"`
			Role        string   `json:"role"`
			Projects    []string `json:"projects"`
		}
		limitJSONBody(w, r)
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			respondError(w, http.StatusBadRequest, "INVALID_BODY", "invalid JSON: "+err.Error())
			return
		}
		u, err := s.accounts.Create(ctx, authz.CreateRequest{DisplayName: req.DisplayName, Role: req.Role, Projects: req.Projects}, operatorActor(r))
		if u == nil && err != nil {
			s.respondAccountError(w, err)
			return
		}
		v, gerr := s.changedAccount(r, u.ID)
		if gerr != nil {
			respondError(w, http.StatusInternalServerError, "INTERNAL", gerr.Error())
			return
		}
		body := map[string]any{"account": toAccountJSON(*v)}
		if err != nil {
			body["warning"] = err.Error() // applied, but the audit write failed
		}
		respondJSON(w, http.StatusCreated, body)
	default:
		respondError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "GET or POST")
	}
}

// changedAccount reads an account after a committed change. The change may have
// used up its deadline waiting for the disk, so the read has its own.
func (s *Server) changedAccount(r *http.Request, id string) (*persistence.UserAdminView, error) {
	ctx, cancel := context.WithTimeout(r.Context(), accountChangeTimeout)
	defer cancel()
	return s.accounts.Get(ctx, id)
}

// OperatorAccountItem routes /api/v1/operator/accounts/{id}[/grant|/revoke|/disable|/enable|/unlink].
func (s *Server) OperatorAccountItem(w http.ResponseWriter, r *http.Request) {
	if !s.requireOperatorScopeFor(w, r, SurfaceOperatorAccounts) {
		return
	}
	if s.accounts == nil {
		respondError(w, http.StatusServiceUnavailable, "IDENTITY_UNAVAILABLE", "identity core not wired on this daemon")
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/api/v1/operator/accounts/")
	if rest == "" || rest == r.URL.Path {
		respondError(w, http.StatusNotFound, "NOT_FOUND", "expected /api/v1/operator/accounts/{id}[/action]")
		return
	}
	id, action, _ := strings.Cut(rest, "/")
	if id == "" || strings.Contains(action, "/") {
		respondError(w, http.StatusNotFound, "NOT_FOUND", "unknown account sub-route")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), accountChangeTimeout)
	defer cancel()
	if action == "" {
		if r.Method != http.MethodGet {
			respondError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "use GET")
			return
		}
		v, err := s.accounts.Get(ctx, id)
		if err != nil {
			s.respondAccountError(w, err)
			return
		}
		respondJSON(w, http.StatusOK, map[string]any{"account": toAccountJSON(*v)})
		return
	}
	if r.Method != http.MethodPost {
		respondError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "use POST")
		return
	}
	var req struct {
		Role       string   `json:"role"`
		Projects   []string `json:"projects"`
		Channel    string   `json:"channel"`
		ExternalID string   `json:"externalId"`
		KeyID      string   `json:"keyId"`
		KeySecret  string   `json:"keySecret"`
	}
	limitJSONBody(w, r)
	if r.Body != nil {
		// revoke/disable/enable need no body; io.EOF on an empty reader is
		// not a client error.
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			respondError(w, http.StatusBadRequest, "INVALID_BODY", "invalid JSON: "+err.Error())
			return
		}
	}
	actor := operatorActor(r)

	// The claim path is rate limited BEFORE the outcome is known, so a 429
	// fires identically on a wrong secret, a nonexistent key id and an
	// already-claimed key (§5.4, round-3 finding F4). A limiter consulted
	// only on resolved keys would leak "that secret matched" through the
	// rate-limit channel after the refusals themselves were equalised.
	if s.handleAccountKeyPreamble(ctx, w, id, action, actor) {
		return
	}

	known, err := s.applyOperatorAccountAction(ctx, id, action, req.Role, req.Projects, req.Channel, req.ExternalID, req.KeyID, req.KeySecret, actor)
	if !known {
		respondError(w, http.StatusNotFound, "NOT_FOUND", "unknown account action "+action)
		return
	}
	if err != nil && !strings.Contains(err.Error(), "AUDIT WRITE FAILED") {
		s.respondAccountError(w, err)
		return
	}
	v, gerr := s.changedAccount(r, id)
	if gerr != nil {
		s.respondAccountError(w, gerr)
		return
	}
	body := map[string]any{"account": toAccountJSON(*v)}
	if err != nil {
		body["warning"] = err.Error()
	}
	respondJSON(w, http.StatusOK, body)
}

// claimRefusalMessage is the single text every non-admin claim failure
// carries — wrong secret, unknown key id, already claimed — and the text a
// 429 carries too. §5.4 forbids a caller holding a valid secret from learning
// whether the key exists or is already claimed, and the probe input here is a
// real credential, so the refusals must be byte-identical.
const claimRefusalMessage = "key claim refused"

func (s *Server) applyOperatorAccountAction(ctx context.Context, id, action, role string, projects []string, channel, externalID, keyID, keySecret string, actor authz.Actor) (bool, error) {
	switch action {
	case "grant":
		return true, s.accounts.Grant(ctx, id, role, projects, actor)
	case "revoke":
		return true, s.accounts.Revoke(ctx, id, actor)
	case "disable":
		return true, s.accounts.SetDisabled(ctx, id, true, actor)
	case "enable":
		return true, s.accounts.SetDisabled(ctx, id, false, actor)
	case "unlink":
		return true, s.accounts.Unlink(ctx, id, channel, externalID, actor)
	case "claim-key":
		return true, s.accounts.ClaimKey(ctx, id, keyID, keySecret, actor)
	case "assign-key":
		return true, s.accounts.AssignKey(ctx, id, keyID, actor)
	case "unassign-key":
		return true, s.accounts.UnassignKey(ctx, keyID, actor)
	default:
		return false, nil
	}
}

// respondAccountError maps a service error to a curated response.
//
// The curated message is for the CALLER, and it is deliberately not the
// cause. The cause must not vanish with it, though: every branch below
// replaces err.Error() with fixed text, so without this the only record of
// WHY an identity store refused was the response nobody keeps. It logs here
// rather than at the eight call sites, because a rule enforced at one place
// is the one a ninth caller cannot forget (round-2 code review, minor).
func (s *Server) respondAccountError(w http.ResponseWriter, err error) {
	s.logger.Warn().Err(err).Msg("accounts: request refused")
	respondAccountErrorStatus(w, err)
}

// respondAccountErrorStatus is the mapping itself, split out so it stays
// testable without a Server.
func respondAccountErrorStatus(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, persistence.ErrUserNotFound):
		respondError(w, http.StatusNotFound, "NOT_FOUND", "account not found")
	case errors.Is(err, persistence.ErrLastAdmin):
		respondError(w, http.StatusConflict, "LAST_ADMIN", err.Error())
	case errors.Is(err, persistence.ErrNoProjects), errors.Is(err, authz.ErrInvalidRole), errors.Is(err, authz.ErrIdentityNotOwned):
		respondError(w, http.StatusBadRequest, "VALIDATION_ERROR", err.Error())
	case errors.Is(err, authz.ErrKeyClaimRateLimited):
		// The §5.4 attempt bound, now enforced inside the account service so
		// every door shares one bucket (audit 2026-09-15 CA-09). Same body
		// as the refusal: the bound must not become an oracle the refusals
		// are not.
		respondError(w, http.StatusTooManyRequests, "RATE_LIMITED", claimRefusalMessage)
	case errors.Is(err, authz.ErrKeyClaimRefused):
		// One status, one message, for all three causes (§5.4).
		respondError(w, http.StatusForbidden, "CLAIM_REFUSED", claimRefusalMessage)
	case errors.Is(err, authz.ErrKeyNotALogin):
		// An admin assign of an A2A caller key (#622). The admin is
		// authorised to know why, so the reason is the message.
		respondError(w, http.StatusConflict, "KEY_NOT_A_LOGIN",
			"a key limited to workflows is an A2A key and cannot be mapped to an account")
	case errors.Is(err, authz.ErrLinkCodeInvalid):
		respondError(w, http.StatusForbidden, "LINK_CODE_INVALID", "link code not valid")
	case errors.Is(err, authz.ErrIdentityAlreadyLinked):
		// Its own code: this refusal is about the caller's binding, not the
		// link code, and a client that cannot tell them apart cannot show
		// the remedy.
		respondError(w, http.StatusConflict, "IDENTITY_ALREADY_LINKED",
			"that chat identity is already linked to another account")
	case errors.Is(err, authz.ErrKeysUnavailable), errors.Is(err, authz.ErrLinkCodesUnavailable),
		errors.Is(err, authz.ErrUnauditable), errors.Is(err, authz.ErrResolverUnavailable):
		// Curated, like every other branch. err.Error() here rendered the
		// package prefix ("authz: key claims not available") into the body
		// (review-20260914-3c36 F14) — an internal detail in an error the
		// operator can do nothing with beyond "not configured here".
		respondError(w, http.StatusServiceUnavailable, "IDENTITY_UNAVAILABLE",
			"account management is not available on this daemon")
	default:
		// Everything above is a KNOWN, curated refusal. What reaches here is
		// by definition unrecognised, so its text is whatever some layer
		// wrapped — since redemption stopped flattening transport faults
		// into ErrLinkCodeInvalid (F5), that can now include a driver
		// message. An unknown error is also not the caller's fault, so it
		// stops being a 400.
		respondError(w, http.StatusInternalServerError, "ACCOUNT_ERROR", "account operation failed")
	}
}

// handleAccountKeyPreamble serves the two account actions that cannot go
// through the generic mutation switch, and reports whether it wrote a
// response.
//
//   - link-code RETURNS a value — the raw code, shown once — while the switch
//     is for mutations whose only output is the refreshed account.
//
// claim-key USED to be handled here too, for its rate limit. That bound now
// lives in authz.Accounts.ClaimKey, which every door calls: this handler's
// bucket sat in front of the REST routes only, and the browser form went
// around it entirely (audit 2026-09-15 CA-09). A second implementation in
// front of one door is how the two diverged, so there is only one now, and
// its refusal reaches the client as ErrKeyClaimRateLimited → 429.
func (s *Server) handleAccountKeyPreamble(ctx context.Context, w http.ResponseWriter, id, action string, actor authz.Actor) bool {
	if action != "link-code" {
		return false
	}
	code, err := s.accounts.IssueLinkCode(ctx, id, actor)
	if err != nil {
		s.respondAccountError(w, err)
		return true
	}
	respondJSON(w, http.StatusCreated, map[string]any{
		"code":      code,
		"expiresIn": int(s.accounts.LinkCodeTTL().Seconds()),
	})
	return true
}
