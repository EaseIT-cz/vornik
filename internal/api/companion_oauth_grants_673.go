package api

// GitHub #673 slice 4b1 (LLD 25 F2.8): the OAuth grants of a project's
// companion keys, listed per key and revoked per client. The project's
// operator sees every companion key of the project; a companion key sees and
// revokes only its own (F2.8: "a key holder can revoke one client without
// revoking the key"). Not RFC 7009's POST /oauth/revoke, which takes a token
// from the client's side: this is the key side's, per client.

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"vornik.io/vornik/internal/persistence"
)

const (
	companionOAuthGrantsPath = "/api/v1/companion/oauth/grants"
	companionOAuthRevokePath = "/api/v1/companion/oauth/revoke"
)

type companionOAuthGrantRow struct {
	ClientID   string     `json:"client_id"`
	ClientName string     `json:"client_name"`
	KeyID      string     `json:"key_id"`
	KeyPrefix  string     `json:"key_prefix"`
	KeyLabel   string     `json:"key_label"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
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
	now := time.Now().UTC()
	rows := []companionOAuthGrantRow{}
	for _, k := range keys {
		grants, err := s.companionOAuth.OAuthGrantsForKey(r.Context(), k.ID, now)
		if err != nil {
			respondError(w, http.StatusInternalServerError, "DB_ERROR", "failed to list grants")
			return
		}
		for _, g := range grants {
			rows = append(rows, companionOAuthGrantRow{ClientID: g.ClientID, ClientName: g.ClientName, KeyID: k.ID,
				KeyPrefix: k.KeyPrefix, KeyLabel: k.SessionLabel, LastUsedAt: g.LastUsedAt})
		}
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].KeyPrefix != rows[j].KeyPrefix {
			return rows[i].KeyPrefix < rows[j].KeyPrefix
		}
		return rows[i].ClientID < rows[j].ClientID
	})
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
	revoked, err := s.companionOAuth.RevokeOAuthClientForKey(r.Context(), key.ID, req.ClientID, time.Now().UTC())
	if err != nil && !errors.Is(err, persistence.ErrNotFound) {
		respondError(w, http.StatusInternalServerError, "DB_ERROR", "failed to revoke")
		return
	}
	if revoked {
		s.oauthAudit(r, "companion.oauth.revoked", req.ClientID, fmt.Sprintf("key %s by %s", key.KeyPrefix, callerForAudit(r)))
	}
	respondJSON(w, http.StatusOK, map[string]any{"revoked": revoked})
}
