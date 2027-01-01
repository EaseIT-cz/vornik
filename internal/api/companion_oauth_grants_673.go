package api

// GitHub #673 slice 4b1 (LLD 25 F2.8): the OAuth grants of a project's
// companion keys, listed per key and revoked per client. The project's
// operator sees every companion key of the project; a companion key sees and
// revokes only its own (F2.8: "a key holder can revoke one client without
// revoking the key"). Not RFC 7009's POST /oauth/revoke, which takes a token
// from the client's side: this is the key side's, per client.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/rs/zerolog/log"

	"vornik.io/vornik/internal/persistence"
)

const (
	companionOAuthGrantsPath = "/api/v1/companion/oauth/grants"
	companionOAuthRevokePath = "/api/v1/companion/oauth/revoke"
)

// CompanionOAuthGrantRow is one client holding a live token for one companion
// key. It carries no token, hash or code.
type CompanionOAuthGrantRow struct {
	ClientID   string     `json:"client_id"`
	ClientName string     `json:"client_name"`
	KeyID      string     `json:"key_id"`
	KeyPrefix  string     `json:"key_prefix"`
	KeyLabel   string     `json:"key_label"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
}

// CompanionOAuthGrantRows lists the grants of keys: one row per client holding
// a live token for a key, sorted by key prefix then client. Slice 4b1's API
// and slice 4b2's console pages both list through it (LLD 25 slice 4b2).
func CompanionOAuthGrantRows(ctx context.Context, store persistence.CompanionOAuthRepository, keys []*persistence.APIKey, now time.Time) ([]CompanionOAuthGrantRow, error) {
	rows := []CompanionOAuthGrantRow{}
	for _, k := range keys {
		grants, err := store.OAuthGrantsForKey(ctx, k.ID, now)
		if err != nil {
			return nil, err
		}
		for _, g := range grants {
			rows = append(rows, CompanionOAuthGrantRow{ClientID: g.ClientID, ClientName: g.ClientName, KeyID: k.ID,
				KeyPrefix: k.KeyPrefix, KeyLabel: k.SessionLabel, LastUsedAt: g.LastUsedAt})
		}
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].KeyPrefix != rows[j].KeyPrefix {
			return rows[i].KeyPrefix < rows[j].KeyPrefix
		}
		return rows[i].ClientID < rows[j].ClientID
	})
	return rows, nil
}

// RevokeCompanionOAuthGrant revokes every token clientID holds for key, leaving
// the key and its other clients alone, and reports whether anything was live.
// A revoke that revoked something writes one companion.oauth.revoked row with
// by as its principal, source as its surface ("api" or "ui") and the source
// address read from r (F2.9); a no-op
// writes none. The caller has already decided that it may act on key: the
// API's project and own-key gate, the console's project or ownership check.
func RevokeCompanionOAuthGrant(ctx context.Context, store persistence.CompanionOAuthRepository, audit persistence.AdminAuditRepository,
	key *persistence.APIKey, clientID, by, source string, r *http.Request, now time.Time) (bool, error) {
	revoked, err := store.RevokeOAuthClientForKey(ctx, key.ID, clientID, now)
	if err != nil && !errors.Is(err, persistence.ErrNotFound) {
		return false, err
	}
	if revoked && audit != nil {
		actx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := audit.Insert(actx, &persistence.AdminAuditEntry{
			Principal: by,
			Source:    source,
			Action:    "companion.oauth.revoked",
			Target:    clientID,
			After:     persistence.AuditDetail(fmt.Sprintf("key %s by %s", key.KeyPrefix, by)),
			IP:        clientIPFromRequest(r),
			UserAgent: r.UserAgent(),
		}); err != nil {
			// Logged, never the detail (GitHub #1029, LLD 25 F5.1; review de10 F2).
			log.Warn().Err(err).Str("action", "companion.oauth.revoked").Msg("companion OAuth: audit row not written")
		}
	}
	return revoked, nil
}

// grantsReady answers 404 while the OAuth surface is off and 503 without its
// stores; it reports whether the handler may go on.
func (s *Server) grantsReady(w http.ResponseWriter) bool {
	if _, base := s.oauthState(); base == "" {
		respondError(w, http.StatusNotFound, "NOT_FOUND", "companion OAuth is off")
		return false
	}
	if s.apiKeyRepo == nil {
		respondError(w, http.StatusServiceUnavailable, "API_KEYS_DISABLED", "the API key store is not wired into this daemon")
		return false
	}
	return true
}

// grantKeys resolves the companion keys a request may act on in project: the
// caller's own key when the caller is a companion key, else the one key
// selector names (an id, or a prefix matching exactly one of the project's
// companion keys), else every companion key of the project. The status is
// the refusal's, 0 when keys is usable.
func (s *Server) grantKeys(r *http.Request, project, selector string) (keys []*persistence.APIKey, status int, msg string) {
	if caller := companionKeyRow(r); caller != nil {
		if caller.ProjectID != project {
			return nil, http.StatusNotFound, "no such project for this key"
		}
		return append(keys, caller), 0, ""
	}
	if !requestAllowsProject(r, project) {
		return nil, http.StatusNotFound, "project not found"
	}
	all, err := s.apiKeyRepo.ListByProject(r.Context(), project)
	if err != nil {
		return nil, http.StatusInternalServerError, "failed to list keys"
	}
	var companion []*persistence.APIKey
	for _, k := range all {
		if k.ClientKind != "" {
			companion = append(companion, k)
		}
	}
	if selector == "" {
		return companion, 0, ""
	}
	var matched []*persistence.APIKey
	for _, k := range companion {
		if k.ID == selector {
			return append(keys, k), 0, ""
		}
		if strings.HasPrefix(k.KeyPrefix, selector) {
			matched = append(matched, k)
		}
	}
	switch len(matched) {
	case 0:
		return nil, http.StatusNotFound, "no companion key of this project matches"
	case 1:
		return matched, 0, ""
	}
	return nil, http.StatusBadRequest, "the prefix matches more than one companion key; give more of it, or the key's id"
}

// CompanionOAuthGrants lists the OAuth grants of a project's companion keys.
func (s *Server) CompanionOAuthGrants(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		respondError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "use GET")
		return
	}
	if !s.grantsReady(w) {
		return
	}
	q := r.URL.Query()
	project := strings.TrimSpace(q.Get("project"))
	if project == "" {
		respondError(w, http.StatusBadRequest, "VALIDATION_ERROR", "project is required")
		return
	}
	keys, status, msg := s.grantKeys(r, project, strings.TrimSpace(q.Get("key")))
	if status != 0 {
		respondError(w, status, http.StatusText(status), msg)
		return
	}
	rows, err := CompanionOAuthGrantRows(r.Context(), s.companionOAuth, keys, time.Now().UTC())
	if err != nil {
		respondError(w, http.StatusInternalServerError, "DB_ERROR", "failed to list grants")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"grants": rows})
}

// CompanionOAuthRevokeClient revokes every token one client holds for one
// companion key, leaving the key and its other clients alone.
func (s *Server) CompanionOAuthRevokeClient(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		respondError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "use POST")
		return
	}
	if !s.grantsReady(w) {
		return
	}
	var req struct {
		Project  string `json:"project"`
		KeyID    string `json:"key_id"`
		ClientID string `json:"client_id"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, oauthBodyMax)).Decode(&req); err != nil ||
		strings.TrimSpace(req.Project) == "" || strings.TrimSpace(req.KeyID) == "" || strings.TrimSpace(req.ClientID) == "" {
		respondError(w, http.StatusBadRequest, "VALIDATION_ERROR", "project, key_id and client_id are required")
		return
	}
	keys, status, msg := s.grantKeys(r, req.Project, "")
	if status != 0 {
		respondError(w, status, http.StatusText(status), msg)
		return
	}
	var key *persistence.APIKey
	for _, k := range keys {
		if k.ID == req.KeyID {
			key = k
		}
	}
	if key == nil {
		respondError(w, http.StatusNotFound, "NOT_FOUND", "no such companion key in this project")
		return
	}
	// An app may end its own access, never another app's (GitHub #1742).
	if app, ok := oauthClientOfRequest(r); ok && app != req.ClientID {
		respondError(w, http.StatusForbidden, "FORBIDDEN", "an app may disconnect only itself")
		return
	}
	if !s.requireKeyManager(w, r, key) {
		return
	}
	revoked, err := RevokeCompanionOAuthGrant(r.Context(), s.companionOAuth, s.adminAuditRepo, key, req.ClientID, callerForAudit(r), "api", r, time.Now().UTC())
	if err != nil {
		respondError(w, http.StatusInternalServerError, "DB_ERROR", "failed to revoke")
		return
	}
	respondJSON(w, http.StatusOK, map[string]any{"revoked": revoked})
}
