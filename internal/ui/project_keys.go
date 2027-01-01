package ui

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"vornik.io/vornik/internal/admin"
	"vornik.io/vornik/internal/api"
	"vornik.io/vornik/internal/apikey"
	"vornik.io/vornik/internal/auth"
	"vornik.io/vornik/internal/authz"
	"vornik.io/vornik/internal/persistence"
)

// /ui/projects/<id>/keys — per-project API-key management panel.
//
// Rendering rules:
//   - List view shows ID, name, prefix, created, last used,
//     expires, status (active/revoked). Revoked rows render dimmed.
//   - Create form posts to the same path; on success we render the
//     SAME template with `NewSecret` populated so the operator sees
//     the secret exactly once. A page reload clears it.
//   - Revoke / rotate post to the action paths; success refreshes
//     the list (the new secret again rides back via `NewSecret`).
//
// Authorisation: projectRouter's scope gate decides who may open the page
// (the GET list); projectKeysMayMutate is the POST authority (admins and,
// since #754, the managed instance's owner); rotate, revoke and the push
// toggles also check the key belongs to the URL's project (the IDOR guard).

// ProjectKeysData backs project_keys.html.
type ProjectKeysData struct {
	Title       string
	CurrentPage string
	ProjectID   string

	Keys []ProjectKeyRow

	// Status is the active/all filter for the list. Defaults to
	// "active" — one-time task keys get revoked after use and made the
	// unfiltered list endless, so the default view hides revoked and
	// expired keys. "all" shows everything (paginated).
	Status string
	// Paginator drives the shared {{template "pagination"}} controls.
	Paginator Paginator

	// NewSecret is non-empty exactly once per (create | rotate)
	// response. The template renders it inside a copy-this-now
	// banner and clears on page reload.
	NewSecret   string
	NewSecretID string

	// OAuthEnabled shows the Connected apps section; OAuthGrants are the
	// project's companion keys' OAuth grants (GitHub #673 slice 4b2).
	OAuthEnabled bool
	OAuthGrants  []api.CompanionOAuthGrantRow

	Error   string
	Success string
}

// ProjectKeyRow is a render-friendly form of persistence.APIKey.
// Times are pre-formatted so the template stays declarative.
type ProjectKeyRow struct {
	ID        string
	Name      string
	Prefix    string
	Created   string
	LastUsed  string
	Expires   string
	Status    string // "active", "revoked" or "expired" (#489)
	CreatedBy string

	// AllowPush is true when this key may push to the git-over-HTTPS
	// workspace endpoint. Operators enable it per-key via the
	// enable-push / disable-push toggle actions.
	AllowPush bool

	// Companion marks a companion key (a client kind is set); RepoScope is
	// the repo scope its calls fall back to, editable here (GitHub #1032).
	Companion bool
	RepoScope string

	// BudgetCap is the companion key's spending cap as the form shows it
	// ("" for none); Spending says what it spent against the cap, as the
	// delegate budget check counts it (GitHub #1222).
	BudgetCap string
	Spending  string

	// Rate-limit headroom (P1 UI batch from the 7-day sweep). Each
	// row carries the nominal cap from the api_keys row PLUS the
	// live bucket headroom from the in-process APIKeyLimiter.
	// Operators scan the column to spot a key that's chronically
	// at zero — the upstream HA loop is hammering and needs
	// either a higher cap or backoff in the caller.
	RateLimited     bool   // true when the persisted row carries non-zero rps + burst
	RateLimitRPS    int    // configured per-second cap (0 = unlimited)
	RateLimitBurst  int    // configured burst (0 = unlimited)
	TokensRemaining string // pre-rendered "12.4" or "—" so the template stays declarative
	LastRefillAgo   string // "3m 24s ago" or "—" for fresh-bucket / no-bucket
}

// ProjectKeys renders the page. GET shows the list; POST handles
// create / rotate / revoke based on the form's `action` field.
func (s *Server) ProjectKeys(w http.ResponseWriter, r *http.Request, projectID string) {
	if projectID == "" {
		http.Error(w, "project id required", http.StatusBadRequest)
		return
	}
	// K3 (#754): the page can carry a just-minted secret, so no response,
	// refusals included, is stored or leaks a referrer.
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodPost:
	default:
		w.Header().Set("Allow", "GET, HEAD, POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.apiKeyRepo == nil {
		http.Error(w, "api-key surface not configured", http.StatusServiceUnavailable)
		return
	}

	data := ProjectKeysData{
		Title:       "API Keys: " + projectID,
		CurrentPage: "projects",
		ProjectID:   projectID,
	}

	if r.Method == http.MethodPost {
		// D2 (audit 2026-06-10): minting/rotating/revoking project API
		// keys issues long-lived bearer credentials that survive session
		// revocation — a credential-issuer privilege. The mutating POST
		// actions are for admins and, since #754, the managed instance's
		// owner; the read-only GET list (values already redacted) stays
		// available to project members.
		if !s.projectKeysMayMutate(w, r) {
			return
		}
		if r.FormValue("action") == "oauth-revoke" && !s.companionOAuthEnabled() {
			http.NotFound(w, r) // as the API answers while companion.oauth is off
			return
		}
		if err := r.ParseForm(); err != nil {
			data.Error = "failed to parse form: " + err.Error()
		} else {
			s.handleProjectKeysAction(r, &data, projectID)
		}
	}

	// Active-only by default; ?status=all reveals revoked/expired keys.
	status := r.URL.Query().Get("status")
	if status != "all" {
		status = "active"
	}
	data.Status = status

	rows, err := s.apiKeyRepo.ListByProject(r.Context(), projectID)
	if err == nil && s.companionOAuthEnabled() {
		data.OAuthEnabled = true
		grants, gerr := api.CompanionOAuthGrantRows(r.Context(), s.companionOAuth, liveCompanionKeys(rows, time.Now().UTC()), time.Now().UTC())
		if gerr != nil && data.Error == "" {
			data.Error = "failed to load connected apps: " + gerr.Error()
		}
		data.OAuthGrants = grants
	}
	if err != nil {
		// Surface the error inline but keep rendering — the operator
		// still needs the create form. Half-broken page > total 500.
		if data.Error == "" {
			data.Error = "failed to load keys: " + err.Error()
		}
	} else {
		if status == "active" {
			rows = filterActiveKeys(rows, time.Now().UTC())
		}
		sortKeysNewestFirst(rows)
		// Build the paginator over the full (filtered) set, then slice
		// to the current page. Same page value feeds both so the window
		// and the controls agree.
		data.Paginator = NewPaginator(len(rows), parsePageParam(r.URL.Query()),
			defaultPerPage, r.URL.Path, r.URL.Query())
		rows = pageWindow(rows, data.Paginator.Page, defaultPerPage)
		data.Keys = s.renderKeyRowsWithLimiter(rows)
		s.addKeyBudgets(r.Context(), s.credentialUse(r), data.Keys, rows)
	}

	s.render(w, "project_keys.html", data)
}

// handleProjectKeysAction dispatches create / rotate / revoke
// based on the form's `action` field. Result drops onto `data`
// (Error or Success + optional NewSecret).
func (s *Server) handleProjectKeysAction(r *http.Request, data *ProjectKeysData, projectID string) {
	switch r.FormValue("action") {
	case "create":
		name := strings.TrimSpace(r.FormValue("name"))
		if data.Error = api.CheckAPIKeyName(name); data.Error != "" {
			return
		}
		secret, err := apikey.Generate(projectID)
		if err != nil {
			data.Error = "could not mint key for project: " + err.Error()
			return
		}
		row := &persistence.APIKey{
			ID:        persistence.GenerateID("akey"),
			ProjectID: projectID,
			Name:      name,
			KeyHash:   apikey.Hash(secret),
			KeyPrefix: apikey.DisplayPrefix(secret),
			CreatedAt: time.Now().UTC(),
			CreatedBy: adminPrincipal(r),
		}
		if err := s.apiKeyRepo.Create(r.Context(), row); err != nil {
			data.Error = "failed to create key: " + err.Error()
			return
		}
		auditErr := s.auditKeyAction(r, "key.create", row.ID, map[string]any{"project": projectID})
		data.Success = "Created key " + row.Name + "."
		if auditErr != nil {
			data.Error = keysAuditNotRecorded
		}
		data.NewSecret = secret
		data.NewSecretID = row.ID
	case "rotate":
		keyID := r.FormValue("key_id")
		if keyID == "" {
			data.Error = "key_id required"
			return
		}
		// IDOR guard: confirm the key belongs to THIS project.
		rows, err := s.apiKeyRepo.ListByProject(r.Context(), projectID)
		if err != nil {
			data.Error = "failed to load keys for rotate: " + err.Error()
			return
		}
		var prior *persistence.APIKey
		for _, k := range rows {
			if k.ID == keyID {
				prior = k
				break
			}
		}
		if prior == nil {
			data.Error = "key not found in this project"
			return
		}
		if data.Error = api.KeyNotRotatable(prior, time.Now()); data.Error != "" {
			return
		}
		secret, err := apikey.Generate(projectID)
		if err != nil {
			data.Error = "could not mint replacement: " + err.Error()
			return
		}
		// Carry over EVERY scope/limit/capability column via the shared
		// helper — a hand-built struct here once dropped the companion
		// scope block and demoted UI-rotated companion keys (2026-06-27).
		fresh := prior.RotatedCopy(
			persistence.GenerateID("akey"),
			apikey.Hash(secret),
			apikey.DisplayPrefix(secret),
			adminPrincipal(r),
			time.Now().UTC(),
		)
		// GitHub #1115 stage 3: the event subscription moves to fresh in
		// the same transaction, before the old key's revoke would delete it.
		if err := persistence.CreateRotatedKey(r.Context(), s.apiKeyRepo, fresh, prior.ID); err != nil {
			data.Error = "failed to mint rotated key: " + err.Error()
			return
		}
		// K4b (#754): the new key works whatever happens next, so show it;
		// never report the old key revoked when it is not.
		revokeErr := s.revokeKeyAndSessions(r, prior.ID, projectID)
		revokeAuditFailed := errors.Is(revokeErr, errKeyAuditNotRecorded)
		if revokeAuditFailed {
			revokeErr = nil
		}
		auditErr := s.auditKeyAction(r, "key.rotate", prior.ID, map[string]any{
			"project": projectID, "new_key_id": fresh.ID, "old_key_revoked": revokeErr == nil,
		})
		data.NewSecret = secret
		data.NewSecretID = fresh.ID
		if revokeErr != nil {
			s.logger.Warn().Err(revokeErr).Str("key_id", prior.ID).Msg("keys page: rotate minted the new key but could not revoke the old one")
			data.Error = "Rotated key " + prior.Name + ", but the old key is still live: revoke it below."
			return
		}
		data.Success = "Rotated key " + prior.Name + "."
		if prior.ClientKind != "" {
			data.Success += " Its owner, budget and connected apps carry over; disconnect an app below if it should not stay connected."
		}
		if auditErr != nil || revokeAuditFailed {
			data.Error = keysAuditNotRecorded
		}
	case "oauth-revoke":
		s.revokeOAuthGrant(r, data, projectID)
	case "repo-scope":
		s.setKeyRepoScope(r, data, projectID)
	case "budget-cap":
		s.setKeyBudgetCap(r, data, projectID)
	case "revoke":
		keyID := r.FormValue("key_id")
		if keyID == "" {
			data.Error = "key_id required"
			return
		}
		// IDOR guard mirror of rotate.
		rows, err := s.apiKeyRepo.ListByProject(r.Context(), projectID)
		if err != nil {
			data.Error = "failed to load keys for revoke: " + err.Error()
			return
		}
		found := false
		for _, k := range rows {
			if k.ID == keyID {
				found = true
				break
			}
		}
		if !found {
			data.Error = "key not found in this project"
			return
		}
		if err := s.revokeKeyAndSessions(r, keyID, projectID); errors.Is(err, errKeyAuditNotRecorded) {
			data.Success = "Revoked key " + keyID + "."
			data.Error = keysAuditNotRecorded
			return
		} else if err != nil {
			data.Error = "failed to revoke: " + err.Error()
			return
		}
		data.Success = "Revoked key " + keyID + "."
	case "enable-push", "disable-push":
		allow := r.FormValue("action") == "enable-push"
		keyID := r.FormValue("key_id")
		if keyID == "" {
			data.Error = "key_id required"
			return
		}
		// IDOR guard: confirm the key belongs to THIS project.
		rows, err := s.apiKeyRepo.ListByProject(r.Context(), projectID)
		if err != nil {
			data.Error = "failed to load keys for push-toggle: " + err.Error()
			return
		}
		found := false
		for _, k := range rows {
			if k.ID == keyID {
				found = true
				break
			}
		}
		if !found {
			data.Error = "key not found in this project"
			return
		}
		if err := s.apiKeyRepo.UpdateAllowPush(r.Context(), keyID, allow); err != nil {
			data.Error = "failed to update push permission: " + err.Error()
			return
		}
		action := "key.push.disable"
		if allow {
			action = "key.push.enable"
		}
		if err := s.auditKeyAction(r, action, keyID, map[string]any{"project": projectID}); err != nil {
			data.Error = keysAuditNotRecorded
		}
		if allow {
			data.Success = "Enabled git push for key " + keyID + "."
		} else {
			data.Success = "Disabled git push for key " + keyID + "."
		}
	case "remove":
		s.removeRetiredKey(r, data, projectID)
	default:
		data.Error = "unknown action " + r.FormValue("action")
	}
}

// filterActiveKeys keeps only keys that are neither revoked nor
// expired — the default list view. One-time task keys are revoked once
// the task finishes, so without this the list grows without bound. A
// nil ExpiresAt means "never expires" and stays active.
func filterActiveKeys(in []*persistence.APIKey, now time.Time) []*persistence.APIKey {
	out := make([]*persistence.APIKey, 0, len(in))
	for _, k := range in {
		if k.RevokedAt != nil {
			continue
		}
		if k.ExpiresAt != nil && !k.ExpiresAt.After(now) {
			continue
		}
		out = append(out, k)
	}
	return out
}

// sortKeysNewestFirst orders keys by creation time descending so the
// most recently minted keys lead the list (stable pagination + the
// just-created key is on page 1). Sorts in place.
func sortKeysNewestFirst(in []*persistence.APIKey) {
	sort.SliceStable(in, func(i, j int) bool {
		return in[i].CreatedAt.After(in[j].CreatedAt)
	})
}

// renderKeyRows converts persistence rows to the render-friendly
// shape the template consumes. Times collapse to relative-ish
// strings (RFC3339) for monospace alignment; the page is operator-
// facing, not customer-facing — pretty-printing is not the goal.
//
// Pure-function variant kept so unit tests can build rows without a
// Server. Production callers go through renderKeyRowsWithLimiter
// so the per-row rate-limit headroom columns are populated.
func renderKeyRows(in []*persistence.APIKey, now time.Time) []ProjectKeyRow {
	out := make([]ProjectKeyRow, 0, len(in))
	const layout = "2006-01-02 15:04 MST"
	for _, k := range in {
		status := "active"
		if k.RevokedAt != nil {
			status = "revoked"
		} else if k.ExpiresAt != nil && !k.ExpiresAt.After(now) {
			status = "expired" // #489: it read "active" and offered Revoke
		}
		row := ProjectKeyRow{
			ID:        k.ID,
			Name:      k.Name,
			Prefix:    k.KeyPrefix,
			Created:   k.CreatedAt.UTC().Format(layout),
			Status:    status,
			CreatedBy: k.CreatedBy,
			AllowPush: k.AllowPush,
			Companion: k.ClientKind != "",
			RepoScope: k.DefaultRepoScope,
		}
		row.LastUsed = "—"
		if k.LastUsedAt != nil {
			row.LastUsed = k.LastUsedAt.UTC().Format(layout)
		}
		row.Expires = "—"
		if k.ExpiresAt != nil {
			row.Expires = k.ExpiresAt.UTC().Format(layout)
		}
		// Nominal rate-limit cap from the persisted row. Live
		// bucket headroom is filled in by
		// renderKeyRowsWithLimiter when the Server has a limiter
		// wired — that wraps this function so unit tests can call
		// the pure path without an in-process bucket store.
		if k.RateLimitRPS != nil && *k.RateLimitRPS > 0 {
			row.RateLimited = true
			row.RateLimitRPS = *k.RateLimitRPS
		}
		if k.RateLimitBurst != nil && *k.RateLimitBurst > 0 {
			row.RateLimited = true
			row.RateLimitBurst = *k.RateLimitBurst
		}
		row.TokensRemaining = "—"
		row.LastRefillAgo = "—"
		out = append(out, row)
	}
	return out
}

// renderKeyRowsWithLimiter is the production-side wrapper: pulls
// the pure renderKeyRows shape, then asks the wired APIKeyLimiter
// for each key's current bucket level. Renders "tokens" and "last
// refill ago" as strings so the template stays declarative.
func (s *Server) renderKeyRowsWithLimiter(in []*persistence.APIKey) []ProjectKeyRow {
	rows := renderKeyRows(in, time.Now().UTC())
	if s == nil || s.apiKeyLimiter == nil {
		return rows
	}
	now := time.Now()
	for i := range rows {
		if !rows[i].RateLimited {
			continue
		}
		snap, ok := s.apiKeyLimiter.SnapshotFor(rows[i].ID)
		if !ok {
			// Bucket hasn't been allocated yet (no Allow call
			// since boot). Render "full" so the operator sees
			// "limit configured, no traffic yet" rather than an
			// alarming zero.
			rows[i].TokensRemaining = fmt.Sprintf("%d / %d (idle)", rows[i].RateLimitBurst, rows[i].RateLimitBurst)
			continue
		}
		rows[i].TokensRemaining = fmt.Sprintf("%.1f / %d", snap.Tokens, rows[i].RateLimitBurst)
		if !snap.LastRefill.IsZero() {
			rows[i].LastRefillAgo = relativeShort(now.Sub(snap.LastRefill))
		}
	}
	return rows
}

// relativeShort renders a Duration as a short "3m 24s" style label
// for the template. Sub-second collapses to "<1s"; multi-hour stays
// in m for compactness (the panel polls every page reload, so
// anything over an hour idle is "bucket reset already" anyway).
func relativeShort(d time.Duration) string {
	if d < 0 {
		d = -d
	}
	if d < time.Second {
		return "<1s ago"
	}
	if d < time.Minute {
		return fmt.Sprintf("%ds ago", int(d.Seconds()))
	}
	if d < time.Hour {
		return fmt.Sprintf("%dm %ds ago", int(d.Minutes()), int(d.Seconds())%60)
	}
	if d < 24*time.Hour {
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	}
	return fmt.Sprintf("%dd ago", int(d.Hours())/24)
}

// revokeKeyAndSessions revokes an API key through the one verb that also ends
// the browser sessions that key minted (ce-human-login-design §5.1).
//
// Falls back to the bare repository revoke when no accounts service is wired:
// a deployment with no identity core has no sessions to end, and refusing to
// revoke a key there would be a regression dressed as a safety check.
func (s *Server) revokeKeyAndSessions(r *http.Request, keyID, projectID string) error {
	if s.accounts == nil {
		// No accounts service to write credential.revoke: write it here,
		// so a revoke is never the one unaudited action (#754, K4).
		if err := s.apiKeyRepo.Revoke(r.Context(), keyID); err != nil {
			return err
		}
		if err := s.auditKeyAction(r, "credential.revoke", keyID, map[string]any{"project": projectID}); err != nil {
			return errKeyAuditNotRecorded
		}
		return nil
	}
	actor := authz.Actor{Principal: adminPrincipal(r), Source: "ui", IP: clientIP(r), UserAgent: r.UserAgent()}
	return s.accounts.RevokeCredential(r.Context(), keyID, actor)
}

// projectKeysMayMutate is the keys page's one POST gate (#754, K2). Every
// caller it refuses gets the page's 403; the gate's 404 is not used, because a
// project member already sees the page on GET.
func (s *Server) projectKeysMayMutate(w http.ResponseWriter, r *http.Request) bool {
	return s.requireOwnerSurface(w, r, api.SurfaceProjectKeys, "admin scope required")
}

// mayUseOwnerSurface reports whether the caller may use an operator surface
// that a managed instance's owner has as well: the callers
// uiRequireAdminMutation admits (auth off, an admin key or session), plus the
// owner when the surface is granted.
func (s *Server) mayUseOwnerSurface(r *http.Request, surface api.Surface) bool {
	return admin.IsAdminFromContext(r.Context()) ||
		api.OperatorSurfaceAccessFor(r, s.isAdminKeyForSurface, surface) == api.OperatorSurfaceAllowed
}

// requireOwnerSurface answers 403 with refusal unless mayUseOwnerSurface, and
// logs what an owner was told.
func (s *Server) requireOwnerSurface(w http.ResponseWriter, r *http.Request, surface api.Surface, refusal string) bool {
	allowed := s.mayUseOwnerSurface(r, surface)
	if api.SessionRoleFromContext(r.Context()) == auth.RoleTenantAdmin {
		outcome := "refused"
		if allowed {
			outcome = "allowed"
		}
		s.logger.Info().Str("surface", string(surface)).Str("outcome", outcome).Str("path", r.URL.Path).
			Msg("operator surface: tenant_admin " + outcome)
	}
	if !allowed {
		http.Error(w, refusal, http.StatusForbidden)
	}
	return allowed
}

// liveCompanionKeys keeps the live keys that carry a client kind: the keys an
// OAuth grant can stand for.
func liveCompanionKeys(in []*persistence.APIKey, now time.Time) []*persistence.APIKey {
	var out []*persistence.APIKey
	for _, k := range filterActiveKeys(in, now) {
		if k.ClientKind != "" {
			out = append(out, k)
		}
	}
	return out
}

// revokeOAuthGrant revokes one client's OAuth tokens for one of the
// project's keys (GitHub #673 slice 4b2). The gate is the page's own:
// projectKeysMayMutate ran before the action, and the key must belong to the
// URL's project, as rotate and revoke require (the IDOR guard).
func (s *Server) revokeOAuthGrant(r *http.Request, data *ProjectKeysData, projectID string) {
	keyID, clientID := r.FormValue("key_id"), r.FormValue("client_id")
	if keyID == "" || clientID == "" {
		data.Error = "key_id and client_id required"
		return
	}
	key, err := s.apiKeyRepo.GetByID(r.Context(), keyID)
	if err != nil || key.ProjectID != projectID {
		data.Error = "key not found in this project"
		return
	}
	revoked, err := api.RevokeCompanionOAuthGrant(r.Context(), s.companionOAuth, s.adminAuditRepo, key, clientID, adminPrincipal(r), "ui", r, time.Now().UTC())
	switch {
	case err != nil:
		s.logger.Warn().Err(err).Str("project_id", projectID).Msg("keys page: Connected apps revoke failed")
		data.Error = "Could not revoke the app; try again."
	case revoked:
		data.Success = "Revoked the app's access through key " + key.KeyPrefix + "."
	default:
		data.Success = "Nothing to revoke: the app held no live access through key " + key.KeyPrefix + "."
	}
}

// setKeyRepoScope changes a companion key's default repo scope from the
// keys page, for a key of this project only (GitHub #1032, LLD 25 F5.4).
func (s *Server) setKeyRepoScope(r *http.Request, data *ProjectKeysData, projectID string) {
	key, err := s.apiKeyRepo.GetByID(r.Context(), r.FormValue("key_id"))
	if err != nil || key.ProjectID != projectID || key.ClientKind == "" || key.RevokedAt != nil {
		data.Error = "companion key not found in this project"
		return
	}
	scope, err := api.SetCompanionKeyRepoScope(r.Context(), s.apiKeyRepo, s.adminAuditRepo, key, r.FormValue("repo_scope"), adminPrincipal(r), "ui", r)
	switch {
	case err != nil:
		data.Error = "Could not save the repo scope: " + err.Error()
	case scope == "":
		data.Success = "Cleared the repo scope of key " + key.KeyPrefix + "."
	default:
		data.Success = "Key " + key.KeyPrefix + " now uses the repo scope " + scope + "."
	}
}

// auditKeyAction writes one admin_audit row for a keys-page mutation. The
// detail never carries the secret, its hash or its prefix. It reports a
// failed write so the page can say the action was not recorded (#754 code
// review cd08 F1); with no audit repository wired there is nothing to say.
func (s *Server) auditKeyAction(r *http.Request, action, keyID string, detail map[string]any) error {
	actor := authz.Actor{Principal: adminPrincipal(r), Source: "ui", IP: clientIP(r), UserAgent: r.UserAgent()}
	if err := api.AuditAPIKeyChange(r.Context(), s.adminAuditRepo, actor, action, keyID, detail); err != nil {
		s.logger.Warn().Err(err).Str("action", action).Str("key_id", keyID).Msg("keys page: audit write failed")
		return err
	}
	return nil
}

// errKeyAuditNotRecorded: the key was revoked, but its audit row could not
// be written. Callers treat the key as revoked and say the record failed.
var errKeyAuditNotRecorded = errors.New("revoked, but the audit record could not be written")

// keysAuditNotRecorded is the page's sentence when a mutation succeeded but
// its audit row could not be written.
const keysAuditNotRecorded = "The change was made, but its audit record could not be written; tell your operator."

// removeRetiredKey deletes a revoked or expired key of the page's project at
// once and records who did (18-security-and-tenancy.md, amendment 2026-11-15,
// #489 R2). The repository refuses a live key and another project's key in
// the same statement, so this needs no IDOR read of its own; it reads the
// row first only for the audit detail.
func (s *Server) removeRetiredKey(r *http.Request, data *ProjectKeysData, projectID string) {
	keyID := r.FormValue("key_id")
	if keyID == "" {
		data.Error = "key_id required"
		return
	}
	if s.adminAuditRepo == nil {
		// A removal is never unrecorded (code review 149d F1).
		data.Error = "Removing a key needs the admin audit, which is not configured."
		return
	}
	prior, err := s.apiKeyRepo.GetByID(r.Context(), keyID)
	if err != nil || prior.ProjectID != projectID {
		data.Error = "key not found in this project"
		return
	}
	switch err := s.apiKeyRepo.DeleteRetired(r.Context(), projectID, keyID, time.Now().UTC()); {
	case errors.Is(err, persistence.ErrAPIKeyLive):
		data.Error = "This key is still live. Revoke it first."
		return
	case errors.Is(err, persistence.ErrAPIKeyNotFound):
		data.Error = "key not found in this project"
		return
	case err != nil:
		// A fixed sentence, as the REST route answers (code review b911 F3).
		s.logger.Warn().Err(err).Str("key_id", keyID).Msg("keys page: remove failed")
		data.Error = "The key could not be removed. Try again in a moment."
		return
	}
	data.Success = "Removed key " + prior.Name + "."
	if err := s.auditKeyAction(r, "key.remove", keyID, prior.RemovalAuditDetail()); err != nil {
		data.Error = keysAuditNotRecorded
	}
}

// addKeyBudgets fills each live companion row's cap and spending (GitHub
// #1222). Unknown spend (no usage ledger, or a failed read) reads "spend
// unknown", never 0. The spend is api.KeySpendUSD, the figure the delegate
// budget check counts. Of a key whose use the reader may not see, the page
// shows the cap alone (#1407).
func (s *Server) addKeyBudgets(ctx context.Context, use api.CredentialUse, rows []ProjectKeyRow, keys []*persistence.APIKey) {
	byID := make(map[string]*persistence.APIKey, len(keys))
	for _, k := range keys {
		byID[k.ID] = k
	}
	for i := range rows {
		k := byID[rows[i].ID]
		if k == nil || !rows[i].Companion || rows[i].Status != "active" {
			continue
		}
		if k.BudgetCapUSD != nil {
			rows[i].BudgetCap = strconv.FormatFloat(*k.BudgetCapUSD, 'f', -1, 64)
		}
		if !use.Sees(k.ID) {
			rows[i].Spending = "no cap"
			if k.BudgetCapUSD != nil {
				rows[i].Spending = fmt.Sprintf("cap %.2f USD", *k.BudgetCapUSD)
			}
			continue
		}
		var spent *float64
		if s.llmUsageRepo != nil {
			if v, err := api.KeySpendUSD(ctx, s.llmUsageRepo, k); err == nil {
				spent = &v
			} else {
				s.logger.Warn().Err(err).Str("api_key_id", k.ID).Msg("keys page: key spend read failed")
			}
		}
		rows[i].Spending = keySpendingText(k.BudgetCapUSD, spent)
	}
}

// keySpendingText says what a key spent against its cap; never a negative
// remainder.
func keySpendingText(capUSD, spent *float64) string {
	usd := func(v float64) string { return fmt.Sprintf("%.2f USD", v) }
	switch {
	case capUSD == nil && spent == nil:
		return "no cap"
	case capUSD == nil:
		return "no cap; " + usd(*spent) + " spent"
	case spent == nil:
		return "cap " + usd(*capUSD) + "; spend unknown"
	case *spent >= *capUSD:
		return usd(*spent) + " of " + usd(*capUSD) + ": over the cap"
	default:
		return usd(*spent) + " of " + usd(*capUSD) + " (" + usd(*capUSD-*spent) + " left)"
	}
}

// setKeyBudgetCap changes a companion key's spending cap from the Keys page
// (GitHub #1222), through the setter the API uses. Empty clears the cap. The
// gate is the page's (projectKeysMayMutate); the key must be this project's.
func (s *Server) setKeyBudgetCap(r *http.Request, data *ProjectKeysData, projectID string) {
	key, err := s.apiKeyRepo.GetByID(r.Context(), r.FormValue("key_id"))
	if err != nil || key.ProjectID != projectID || key.ClientKind == "" || key.RevokedAt != nil {
		data.Error = "companion key not found in this project"
		return
	}
	var capUSD *float64
	if raw := strings.TrimSpace(r.FormValue("budget_cap_usd")); raw != "" {
		v, perr := strconv.ParseFloat(raw, 64)
		if perr != nil {
			data.Error = "Could not save the cap: " + api.ErrBudgetCapInvalid.Error()
			return
		}
		capUSD = &v
	}
	if err := api.SetCompanionKeyBudgetCap(r.Context(), s.apiKeyRepo, s.adminAuditRepo, key, capUSD, adminPrincipal(r), "ui", r); err != nil {
		// Only the setter's own refusals are shown; a storage error is
		// logged, never put on the page (code review 15ff F1).
		switch {
		case errors.Is(err, api.ErrBudgetCapInvalid), errors.Is(err, api.ErrKeyRevoked):
			data.Error = "Could not save the cap: " + err.Error()
		default:
			s.logger.Warn().Err(err).Str("api_key_id", key.ID).Msg("keys page: budget cap update failed")
			data.Error = "Could not save the cap; try again, or tell your operator."
		}
		return
	}
	if capUSD == nil {
		data.Success = "Key " + key.KeyPrefix + " now has no spending cap."
		return
	}
	data.Success = fmt.Sprintf("Key %s now has a spending cap of %.2f USD.", key.KeyPrefix, *capUSD)
}
