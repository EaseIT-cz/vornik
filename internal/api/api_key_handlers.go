package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"vornik.io/vornik/internal/apikey"
	"vornik.io/vornik/internal/persistence"
)

// Endpoints:
//
//   POST   /api/v1/projects/{id}/keys              CreateAPIKey
//   GET    /api/v1/projects/{id}/keys              ListAPIKeys
//   POST   /api/v1/projects/{id}/keys/{kid}/rotate RotateAPIKey
//   DELETE /api/v1/projects/{id}/keys/{kid}        RevokeAPIKey
//
// All sit behind AuthMiddleware + ProjectAuthMiddleware, so the caller
// may see the named project. That is enough to list its keys. Every change
// also needs an administrator (mayAdministerKeys), except that whoever made
// a companion key may revoke it and change its cap (requireKeyManager;
// GitHub #1714).

// createAPIKeyRequest is the body shape for POST /keys.
//
// Name is operator-friendly and shown in the list view. ExpiresAt
// is optional; nil/zero means "no expiry". A future iteration will
// add rate-limit + scope fields here.
type createAPIKeyRequest struct {
	Name      string     `json:"name"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
}

// createAPIKeyResponse carries the one-time-visible secret back to
// the caller. The secret is NEVER persisted in raw form (only the
// sha256 hex hash is) and NEVER logged. Subsequent List calls
// return KeyPrefix only.
type createAPIKeyResponse struct {
	ID        string     `json:"id"`
	Name      string     `json:"name"`
	ProjectID string     `json:"project_id"`
	Secret    string     `json:"secret"`
	KeyPrefix string     `json:"key_prefix"`
	CreatedAt time.Time  `json:"created_at"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
	// Warning says what did not work although the key was made: the old key of
	// a rotation is still live, or the audit record could not be written.
	Warning string `json:"warning,omitempty"`
}

// CreateAPIKey handles POST /api/v1/projects/{id}/keys.
// Returns the raw secret EXACTLY ONCE; the caller must capture it
// or lose access. Status: 201 Created.
func (s *Server) CreateAPIKey(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		respondError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "method not allowed")
		return
	}
	if !s.requireKeyAdmin(w, r) {
		return
	}
	if s.apiKeyRepo == nil {
		respondError(w, http.StatusServiceUnavailable, "API_KEYS_DISABLED",
			"api-key surface not configured")
		return
	}
	projectID := extractProjectID(r)
	if projectID == "" {
		respondError(w, http.StatusBadRequest, "VALIDATION_ERROR", "projectId is required")
		return
	}
	body, err := readLimitedBody(w, r, 4096)
	if err != nil {
		respondError(w, http.StatusBadRequest, "READ_FAILED", err.Error())
		return
	}
	var req createAPIKeyRequest
	if len(body) > 0 {
		if err := json.Unmarshal(body, &req); err != nil {
			respondError(w, http.StatusBadRequest, "INVALID_JSON", err.Error())
			return
		}
	}
	req.Name = strings.TrimSpace(req.Name)
	if problem := CheckAPIKeyName(req.Name); problem != "" {
		respondError(w, http.StatusBadRequest, "VALIDATION_ERROR", problem)
		return
	}

	secret, err := apikey.Generate(projectID)
	if err != nil {
		// Hyphenated project IDs and empty IDs are the two failure
		// modes; the project registry already rejects both, so this
		// is defense-in-depth.
		respondError(w, http.StatusBadRequest, "INVALID_PROJECT",
			"project id is not key-compatible: "+err.Error())
		return
	}
	row := &persistence.APIKey{
		ID:        persistence.GenerateID("akey"),
		ProjectID: projectID,
		Name:      req.Name,
		KeyHash:   apikey.Hash(secret),
		KeyPrefix: apikey.DisplayPrefix(secret),
		CreatedAt: time.Now().UTC(),
		ExpiresAt: req.ExpiresAt,
		CreatedBy: callerForAudit(r),
	}
	if err := s.apiKeyRepo.Create(r.Context(), row); err != nil {
		s.logger.Warn().Err(err).Str("project", projectID).
			Msg("api-key: create failed")
		respondError(w, http.StatusInternalServerError, "DB_ERROR",
			"failed to create api key")
		return
	}
	warning := s.auditKeyChange(r, "key.create", row.ID, map[string]any{"project": projectID})
	respondJSON(w, http.StatusCreated, createAPIKeyResponse{
		Warning:   warning,
		ID:        row.ID,
		Name:      row.Name,
		ProjectID: row.ProjectID,
		Secret:    secret,
		KeyPrefix: row.KeyPrefix,
		CreatedAt: row.CreatedAt,
		ExpiresAt: row.ExpiresAt,
	})
}

// listAPIKeysResponse is the GET response body shape. Each row
// omits the secret (not stored) and the hash (defense-in-depth:
// surfacing the hash would let an attacker who steals a backup
// brute-force candidate keys against it offline).
type listAPIKeysResponse struct {
	Keys []apiKeyListEntry `json:"keys"`
}

type apiKeyListEntry struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	KeyPrefix  string     `json:"key_prefix"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
	ExpiresAt  *time.Time `json:"expires_at,omitempty"`
	RevokedAt  *time.Time `json:"revoked_at,omitempty"`
	CreatedBy  string     `json:"created_by,omitempty"`
	// AllowedWorkflows surfaces the companion-scoped allowlist so
	// the `vornikctl key update --add-workflow / --remove-workflow`
	// flows can read the current state in one round-trip before
	// PUTting the mutated list. omitempty so non-companion keys
	// (no client_kind, no allowlist) render as before.
	AllowedWorkflows []string `json:"allowed_workflows,omitempty"`
	// AllowPush indicates whether this key may push via git-over-HTTPS.
	// Default false; enabled per-key by `vornikctl key update --allow-push`.
	// omitempty so keys that never had push enabled render cleanly.
	AllowPush bool `json:"allow_push,omitempty"`
}

// ListAPIKeys handles GET /api/v1/projects/{id}/keys.
// Returns every key for the project (including revoked rows;
// the UI renders them dimmed). Never returns the raw secret.
func (s *Server) ListAPIKeys(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		respondError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "method not allowed")
		return
	}
	if s.apiKeyRepo == nil {
		respondError(w, http.StatusServiceUnavailable, "API_KEYS_DISABLED",
			"api-key surface not configured")
		return
	}
	projectID := extractProjectID(r)
	if projectID == "" {
		respondError(w, http.StatusBadRequest, "VALIDATION_ERROR", "projectId is required")
		return
	}
	rows, err := s.apiKeyRepo.ListByProject(r.Context(), projectID)
	if err != nil {
		s.logger.Warn().Err(err).Str("project", projectID).
			Msg("api-key: list failed")
		respondError(w, http.StatusInternalServerError, "DB_ERROR",
			"failed to list api keys")
		return
	}
	if len(rows) == 0 && s.refuseUnknownProject(w, projectID) {
		return
	}
	out := listAPIKeysResponse{Keys: make([]apiKeyListEntry, 0, len(rows))}
	for _, k := range rows {
		out.Keys = append(out.Keys, apiKeyListEntry{
			ID:               k.ID,
			Name:             k.Name,
			KeyPrefix:        k.KeyPrefix,
			CreatedAt:        k.CreatedAt,
			LastUsedAt:       k.LastUsedAt,
			ExpiresAt:        k.ExpiresAt,
			RevokedAt:        k.RevokedAt,
			CreatedBy:        k.CreatedBy,
			AllowedWorkflows: k.AllowedWorkflows,
			AllowPush:        k.AllowPush,
		})
	}
	respondJSON(w, http.StatusOK, out)
}

// RotateAPIKey handles POST /api/v1/projects/{id}/keys/{kid}/rotate.
// Creates a new key with the same name + expiry, then revokes the
// old one. Returns the new secret EXACTLY ONCE. Atomic from the
// caller's perspective: the new key is usable before the old one
// is revoked, so a polling client doesn't see a window where
// neither key works.
//
// Open question per design doc: a grace period where both keys
// authenticate is deferred — for now rotation is "issue new,
// revoke old" with the gap being whatever the caller takes to
// swap configs.
func (s *Server) RotateAPIKey(w http.ResponseWriter, r *http.Request, keyID string) {
	if r.Method != http.MethodPost {
		respondError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "method not allowed")
		return
	}
	if !s.requireKeyAdmin(w, r) {
		return
	}
	if s.apiKeyRepo == nil {
		respondError(w, http.StatusServiceUnavailable, "API_KEYS_DISABLED",
			"api-key surface not configured")
		return
	}
	projectID := extractProjectID(r)
	if projectID == "" || keyID == "" {
		respondError(w, http.StatusBadRequest, "VALIDATION_ERROR", "projectId and keyId required")
		return
	}
	// Find the prior row by listing — small per-project N, no
	// LookupByID needed on the repo for the v1 surface. The
	// scoping to project_id provides the IDOR guard: an attacker
	// with a key for project A cannot rotate a key from project B
	// even with the keyID guessed.
	rows, err := s.apiKeyRepo.ListByProject(r.Context(), projectID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "DB_ERROR", "failed to list api keys")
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
		respondError(w, http.StatusNotFound, "NOT_FOUND", "api key not found in this project")
		return
	}
	if problem := KeyNotRotatable(prior, time.Now()); problem != "" {
		code := "EXPIRED"
		if prior.RevokedAt != nil {
			code = "ALREADY_REVOKED"
		}
		respondError(w, http.StatusConflict, code, problem)
		return
	}
	secret, err := apikey.Generate(projectID)
	if err != nil {
		respondError(w, http.StatusBadRequest, "INVALID_PROJECT",
			"project id is not key-compatible: "+err.Error())
		return
	}
	// Shared carry-over helper — keeps this path and the UI rotate path
	// from diverging on which columns survive a rotation (2026-06-27).
	fresh := prior.RotatedCopy(
		persistence.GenerateID("akey"),
		apikey.Hash(secret),
		apikey.DisplayPrefix(secret),
		callerForAudit(r),
		time.Now().UTC(),
	)
	// GitHub #1115 stage 3: the event subscription moves to fresh in the
	// same transaction, before the old key's revoke would delete it.
	if err := persistence.CreateRotatedKey(r.Context(), s.apiKeyRepo, fresh, prior.ID); err != nil {
		s.logger.Warn().Err(err).Str("project", projectID).
			Msg("api-key: rotate-create failed")
		respondError(w, http.StatusInternalServerError, "DB_ERROR",
			"failed to mint rotated key")
		return
	}
	// New row is live; now revoke the old. If this step errors the
	// old key is still around (acceptable: caller has the new one
	// and can retry the revoke). Idempotent on the repo side.
	swept, revokeErr := s.revokeKeyAndSessions(r, prior.ID, projectID)
	warning := s.auditKeyChange(r, "key.rotate", prior.ID, map[string]any{
		"project": projectID, "new_key_id": fresh.ID, "old_key_revoked": revokeErr == nil,
	})
	if revokeErr != nil {
		s.logger.Warn().Err(revokeErr).Str("project", projectID).Str("key", prior.ID).Bool("swept_sessions", swept).
			Msg("api-key: rotate-revoke failed (new key already issued)")
		warning = strings.TrimSpace("The old key " + prior.ID + " is still live: revoke it. " + warning)
	}
	respondJSON(w, http.StatusCreated, createAPIKeyResponse{
		Warning:   warning,
		ID:        fresh.ID,
		Name:      fresh.Name,
		ProjectID: fresh.ProjectID,
		Secret:    secret,
		KeyPrefix: fresh.KeyPrefix,
		CreatedAt: fresh.CreatedAt,
		ExpiresAt: fresh.ExpiresAt,
	})
}

// RevokeAPIKey handles DELETE /api/v1/projects/{id}/keys/{kid}.
// Idempotent — revoking an already-revoked key returns 204 too.
func (s *Server) RevokeAPIKey(w http.ResponseWriter, r *http.Request, keyID string) {
	if r.Method != http.MethodDelete {
		respondError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "method not allowed")
		return
	}
	if s.apiKeyRepo == nil {
		respondError(w, http.StatusServiceUnavailable, "API_KEYS_DISABLED",
			"api-key surface not configured")
		return
	}
	projectID := extractProjectID(r)
	if projectID == "" || keyID == "" {
		respondError(w, http.StatusBadRequest, "VALIDATION_ERROR", "projectId and keyId required")
		return
	}
	// IDOR guard: verify the key belongs to this project before
	// revoking. The repo's Revoke is keyed only on `id` (UNIQUE)
	// so without this check an authenticated caller could revoke
	// any key in any project given the keyID. List-scoped check
	// keeps the surface IDOR-safe.
	rows, err := s.apiKeyRepo.ListByProject(r.Context(), projectID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "DB_ERROR", "failed to list api keys")
		return
	}
	var current *persistence.APIKey
	for _, k := range rows {
		if k.ID == keyID {
			current = k
			break
		}
	}
	if current == nil {
		// Don't disambiguate "wrong project" from "doesn't exist" —
		// both return 404.
		respondError(w, http.StatusNotFound, "NOT_FOUND", "api key not found in this project")
		return
	}
	if !s.requireKeyManager(w, r, current) {
		return
	}
	if swept, err := s.revokeKeyAndSessions(r, keyID, projectID); err != nil {
		s.logger.Warn().Err(err).Str("project", projectID).Str("key", keyID).Bool("swept_sessions", swept).
			Msg("api-key: revoke failed")
		respondError(w, http.StatusInternalServerError, "DB_ERROR",
			"failed to revoke api key")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// RemoveRetiredAPIKey serves POST /api/v1/projects/{id}/keys/{kid}/remove
// (GitHub #489, 18-security-and-tenancy.md amendment 2026-11-15 R2): it
// deletes a revoked or expired key of the project at once and writes one
// key.remove audit row. C3 keeps database keys off the route; the
// repository refuses a live key (409) and another project's key (404) in
// the same statement as the delete.
func (s *Server) RemoveRetiredAPIKey(w http.ResponseWriter, r *http.Request, keyID string) {
	if r.Method != http.MethodPost {
		respondError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "method not allowed")
		return
	}
	if !s.requireKeyAdmin(w, r) {
		return
	}
	if s.apiKeyRepo == nil {
		respondError(w, http.StatusServiceUnavailable, "API_KEYS_DISABLED", "api-key surface not configured")
		return
	}
	if s.adminAuditRepo == nil {
		// A removal is never unrecorded (code review 149d F1): without the
		// audit sink nothing is deleted.
		respondError(w, http.StatusServiceUnavailable, "AUDIT_UNAVAILABLE", "removing a key needs the admin audit, which is not configured")
		return
	}
	projectID := extractProjectID(r)
	if projectID == "" || keyID == "" {
		respondError(w, http.StatusBadRequest, "VALIDATION_ERROR", "projectId and keyId required")
		return
	}
	prior, err := s.apiKeyRepo.GetByID(r.Context(), keyID)
	if err != nil || prior.ProjectID != projectID {
		respondError(w, http.StatusNotFound, "NOT_FOUND", "api key not found in this project")
		return
	}
	switch err := s.apiKeyRepo.DeleteRetired(r.Context(), projectID, keyID, time.Now().UTC()); {
	case errors.Is(err, persistence.ErrAPIKeyLive):
		respondError(w, http.StatusConflict, "KEY_LIVE", "This key is still live. Revoke it first.")
		return
	case errors.Is(err, persistence.ErrAPIKeyNotFound):
		respondError(w, http.StatusNotFound, "NOT_FOUND", "api key not found in this project")
		return
	case err != nil:
		s.logger.Warn().Err(err).Str("project", projectID).Str("key", keyID).Msg("api-key: remove failed")
		respondError(w, http.StatusInternalServerError, "DB_ERROR", "failed to remove api key")
		return
	}
	resp := map[string]any{"removed": keyID}
	actor := operatorActor(r)
	entry := &persistence.AdminAuditEntry{ID: persistence.GenerateID("admaud"), Principal: actor.Principal, Source: "api",
		Action: "key.remove", Target: keyID, IP: actor.IP, UserAgent: actor.UserAgent}
	if b, err := json.Marshal(prior.RemovalAuditDetail()); err == nil {
		entry.After = string(b)
	}
	if err := s.adminAuditRepo.Insert(r.Context(), entry); err != nil {
		s.logger.Warn().Err(err).Str("key", keyID).Msg("api-key: remove audit write failed")
		resp["auditError"] = "the key was removed, but its audit record could not be written"
	}
	respondJSON(w, http.StatusOK, resp)
}

// updateAllowedWorkflowsRequest is the body shape for
// PUT /api/v1/projects/{id}/keys/{kid}/workflows. Empty list means
// "every workflow the project permits" (matches the nullable column
// convention) — passing nil and passing [] produce the same row.
type updateAllowedWorkflowsRequest struct {
	AllowedWorkflows []string `json:"allowed_workflows"`
}

const (
	maxAPIKeyAllowedWorkflows    = 64
	maxAPIKeyAllowedWorkflowName = 128
)

func normalizeAPIKeyAllowedWorkflows(in []string) ([]string, string) {
	if len(in) == 0 {
		return []string{}, ""
	}
	if len(in) > maxAPIKeyAllowedWorkflows {
		return nil, "allowed_workflows must contain at most 64 entries"
	}
	out := make([]string, 0, len(in))
	seen := make(map[string]struct{}, len(in))
	for _, raw := range in {
		name := strings.TrimSpace(raw)
		if name == "" {
			return nil, "allowed_workflows entries must be non-empty"
		}
		if len(name) > maxAPIKeyAllowedWorkflowName {
			return nil, "allowed_workflows entries must be ≤ 128 characters"
		}
		if _, dup := seen[name]; dup {
			return nil, "allowed_workflows entries must be unique"
		}
		seen[name] = struct{}{}
		out = append(out, name)
	}
	return out, ""
}

// UpdateAPIKeyAllowedWorkflows handles PUT /api/v1/projects/{id}/keys/{kid}/workflows.
// Replaces the key's allowed_workflows list wholesale. Add / remove
// semantics live in the CLI (`vornikctl key update --add-workflow`
// fetches → mutates → PUTs) so the HTTP surface stays simple and
// race-free at the handler boundary — concurrent PUTs serialise at
// the DB UPDATE, last write wins.
func (s *Server) UpdateAPIKeyAllowedWorkflows(w http.ResponseWriter, r *http.Request, keyID string) {
	if r.Method != http.MethodPut {
		respondError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "method not allowed")
		return
	}
	if !s.requireKeyAdmin(w, r) {
		return
	}
	if s.apiKeyRepo == nil {
		respondError(w, http.StatusServiceUnavailable, "API_KEYS_DISABLED",
			"api-key surface not configured")
		return
	}
	projectID := extractProjectID(r)
	if projectID == "" || keyID == "" {
		respondError(w, http.StatusBadRequest, "VALIDATION_ERROR", "projectId and keyId required")
		return
	}
	var req updateAllowedWorkflowsRequest
	limitJSONBody(w, r)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, "VALIDATION_ERROR",
			"body must be {\"allowed_workflows\": [...]}: "+err.Error())
		return
	}
	// IDOR guard mirrors RevokeAPIKey: verify the key belongs to
	// this project before touching it. UpdateAllowedWorkflows is
	// keyed only on id (UNIQUE) so without this check an
	// authenticated caller could rewrite any project's key's
	// allowlist given just the keyID.
	rows, err := s.apiKeyRepo.ListByProject(r.Context(), projectID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "DB_ERROR", "failed to list api keys")
		return
	}
	var current *persistence.APIKey
	for _, k := range rows {
		if k.ID == keyID {
			current = k
			break
		}
	}
	if current == nil {
		respondError(w, http.StatusNotFound, "NOT_FOUND", "api key not found in this project")
		return
	}
	if current.RevokedAt != nil {
		respondError(w, http.StatusConflict, "ALREADY_REVOKED",
			"cannot update workflows for a revoked key")
		return
	}
	allowed, validationErr := normalizeAPIKeyAllowedWorkflows(req.AllowedWorkflows)
	if validationErr != "" {
		respondError(w, http.StatusBadRequest, "VALIDATION_ERROR", validationErr)
		return
	}
	if current.AgentAdmin && len(allowed) > 0 { // as its grant; clearing an older list stays possible
		respondError(w, http.StatusBadRequest, "VALIDATION_ERROR", "an agent admin key carries no workflow list")
		return
	}
	stored := allowed
	if len(stored) == 0 {
		stored = nil // NULL: every workflow, files included (GitHub #1780)
	}
	if err := s.apiKeyRepo.UpdateAllowedWorkflows(r.Context(), keyID, stored); err != nil {
		s.logger.Warn().Err(err).Str("project", projectID).Str("key", keyID).
			Msg("api-key: update allowed_workflows failed")
		respondError(w, http.StatusInternalServerError, "DB_ERROR",
			"failed to update allowed workflows")
		return
	}
	s.auditKeyChange(r, "key.workflows", keyID, map[string]any{"project": projectID, "allowed_workflows": allowed})
	// Return the updated view: the existing apiKeyListEntry plus the
	// new allowed_workflows slice so the CLI can confirm the final
	// state in one round-trip. No secret — that's only ever returned
	// by create / rotate.
	respondJSON(w, http.StatusOK, struct {
		apiKeyListEntry
		AllowedWorkflows []string `json:"allowed_workflows"`
	}{
		apiKeyListEntry: apiKeyListEntry{
			ID:         current.ID,
			Name:       current.Name,
			KeyPrefix:  current.KeyPrefix,
			CreatedAt:  current.CreatedAt,
			LastUsedAt: current.LastUsedAt,
			ExpiresAt:  current.ExpiresAt,
			RevokedAt:  current.RevokedAt,
			CreatedBy:  current.CreatedBy,
		},
		AllowedWorkflows: allowed,
	})
}

// updateAllowPushRequest is the body shape for
// PUT /api/v1/projects/{id}/keys/{kid}/allow-push.
type updateAllowPushRequest struct {
	AllowPush bool `json:"allow_push"`
}

// UpdateAllowPushHandler handles PUT /api/v1/projects/{id}/keys/{kid}/allow-push.
// Flips the allow_push capability on a single key. The key must belong
// to the named project (IDOR guard identical to RevokeAPIKey / UpdateAPIKeyAllowedWorkflows —
// 404 on cross-project or missing key). Maps ErrAPIKeyNotFound→404.
// Returns the updated key record (no secret).
func (s *Server) UpdateAllowPushHandler(w http.ResponseWriter, r *http.Request, keyID string) {
	if r.Method != http.MethodPut {
		respondError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "method not allowed")
		return
	}
	if !s.requireKeyAdmin(w, r) {
		return
	}
	if s.apiKeyRepo == nil {
		respondError(w, http.StatusServiceUnavailable, "API_KEYS_DISABLED",
			"api-key surface not configured")
		return
	}
	projectID := extractProjectID(r)
	if projectID == "" || keyID == "" {
		respondError(w, http.StatusBadRequest, "VALIDATION_ERROR", "projectId and keyId required")
		return
	}
	var req updateAllowPushRequest
	limitJSONBody(w, r)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, "VALIDATION_ERROR",
			"body must be {\"allow_push\": true|false}: "+err.Error())
		return
	}
	// IDOR guard mirrors RevokeAPIKey + UpdateAPIKeyAllowedWorkflows:
	// verify the key belongs to this project before touching it.
	// UpdateAllowPush is keyed only on id (UNIQUE) so without this
	// check an authenticated caller could flip any project's key given
	// just the keyID.
	rows, err := s.apiKeyRepo.ListByProject(r.Context(), projectID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "DB_ERROR", "failed to list api keys")
		return
	}
	var current *persistence.APIKey
	for _, k := range rows {
		if k.ID == keyID {
			current = k
			break
		}
	}
	if current == nil {
		respondError(w, http.StatusNotFound, "NOT_FOUND", "api key not found in this project")
		return
	}
	if current.RevokedAt != nil {
		respondError(w, http.StatusConflict, "ALREADY_REVOKED",
			"cannot update allow_push for a revoked key")
		return
	}
	if err := s.apiKeyRepo.UpdateAllowPush(r.Context(), keyID, req.AllowPush); err != nil {
		s.logger.Warn().Err(err).Str("project", projectID).Str("key", keyID).
			Msg("api-key: update allow_push failed")
		respondError(w, http.StatusInternalServerError, "DB_ERROR",
			"failed to update allow_push")
		return
	}
	action := "key.push.disable"
	if req.AllowPush {
		action = "key.push.enable"
	}
	s.auditKeyChange(r, action, keyID, map[string]any{"project": projectID})
	// Return the updated view: same shape as apiKeyListEntry but with
	// AllowPush reflected. No secret — only create/rotate return that.
	respondJSON(w, http.StatusOK, apiKeyListEntry{
		ID:               current.ID,
		Name:             current.Name,
		KeyPrefix:        current.KeyPrefix,
		CreatedAt:        current.CreatedAt,
		LastUsedAt:       current.LastUsedAt,
		ExpiresAt:        current.ExpiresAt,
		RevokedAt:        current.RevokedAt,
		CreatedBy:        current.CreatedBy,
		AllowedWorkflows: current.AllowedWorkflows,
		AllowPush:        req.AllowPush,
	})
}

// callerForAudit names who issued the request, for the api_keys.created_by
// column: a database key's id, else RequestPrincipal ("console:<account>" for
// a browser session, a fingerprint for a static key), else "static" with auth
// off. A session was "static" too until GitHub #1714.
func callerForAudit(r *http.Request) string {
	if id, ok := r.Context().Value(apiKeyIDKey).(string); ok && id != "" {
		return id
	}
	if p := RequestPrincipal(r.Context()); p != "" {
		return p
	}
	return "static"
}

// SplitTrailingActionPath helps the dispatcher in
// apiV1ProjectsHandler parse `/keys/{kid}/<action>` URLs. Returns
// (keyID, action, ok). action is empty when the URL is just
// /keys/{kid}.
func splitKeyActionPath(remaining string) (keyID, action string, ok bool) {
	// remaining is the part AFTER /api/v1/projects/{p} —
	// typically "/keys/<kid>" or "/keys/<kid>/<action>".
	if !strings.HasPrefix(remaining, "/keys/") {
		return "", "", false
	}
	rest := strings.TrimPrefix(remaining, "/keys/")
	rest = strings.TrimSuffix(rest, "/")
	if rest == "" {
		return "", "", false
	}
	// Reject any "/keys/" lookalike with more than one further
	// segment after the action — keeps the surface from
	// silently accepting `/keys/<kid>/rotate/extra`.
	parts := strings.Split(rest, "/")
	switch len(parts) {
	case 1:
		return parts[0], "", true
	case 2:
		return parts[0], parts[1], true
	}
	return "", "", false
}

// revokeKeyAndSessions revokes an API key through the one verb that also ends
// the browser sessions that key minted (ce-human-login-design §5.1).
//
// It falls back to the bare repository revoke when no accounts service is
// wired — a deployment with no identity core has no sessions to end, and
// refusing to revoke a key there would be a regression dressed as a safety
// check. The fallback is NOT silent: the caller logs which path it took, so
// "sessions were not swept" is visible rather than assumed.
func (s *Server) revokeKeyAndSessions(r *http.Request, keyID, projectID string) (sweptSessions bool, err error) {
	if s.accounts == nil {
		// RevokeCredential writes this row itself; without it, it is written here.
		if err := s.apiKeyRepo.Revoke(r.Context(), keyID); err != nil {
			return false, err
		}
		s.auditKeyChange(r, "credential.revoke", keyID, map[string]any{"project": projectID})
		return false, nil
	}
	return true, s.accounts.RevokeCredential(r.Context(), keyID, operatorActor(r))
}
