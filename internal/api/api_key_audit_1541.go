package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"vornik.io/vornik/internal/authz"
	"vornik.io/vornik/internal/persistence"
)

// The rules and the record of a project key, for the REST routes (and with them
// vornikctl) and the console's keys page (GitHub #1541: the page recorded who
// made, rotated or changed a key, the REST routes recorded nothing).

const maxAPIKeyName = 128

// CheckAPIKeyName says what is wrong with a new key's name, or "".
//
// The task-key prefix is reserved for the container scheduler's minter:
// CallMCPTool trusts a key with that prefix to speak for the task it names, so
// a key a person could give such a name would impersonate that task's agent.
func CheckAPIKeyName(name string) string {
	if strings.TrimSpace(name) == "" {
		return "name is required"
	}
	if len(name) > maxAPIKeyName {
		return fmt.Sprintf("name must be ≤ %d characters", maxAPIKeyName)
	}
	if _, reserved := persistence.TaskIDFromKeyName(name); reserved {
		return "name must not use the reserved \"" + persistence.TaskKeyNamePrefix + "\" prefix"
	}
	return ""
}

// KeyNotRotatable says why a key cannot be rotated, or "". The new key keeps
// the old one's expiry, so rotating an expired key would hand out a secret that
// never works.
func KeyNotRotatable(k *persistence.APIKey, now time.Time) string {
	switch {
	case k.RevokedAt != nil:
		return "cannot rotate a revoked key"
	case k.ExpiresAt != nil && !k.ExpiresAt.After(now):
		return "cannot rotate an expired key: the new one would have expired too; create a new key"
	}
	return ""
}

// AuditAPIKeyChange writes one admin-audit row for a change of a project key.
// The detail never carries the secret, its hash or its prefix. With no audit
// repository there is nothing to record.
func AuditAPIKeyChange(ctx context.Context, repo persistence.AdminAuditRepository, actor authz.Actor, action, keyID string, detail map[string]any) error {
	if repo == nil {
		return nil
	}
	entry := &persistence.AdminAuditEntry{
		ID: persistence.GenerateID("admaud"), Principal: actor.Principal, Source: actor.Source,
		Action: action, Target: keyID, IP: actor.IP, UserAgent: actor.UserAgent,
	}
	if detail != nil {
		if b, err := json.Marshal(detail); err == nil {
			entry.After = string(b)
		}
	}
	return repo.Insert(ctx, entry)
}

// auditKeyChange records a change made over REST. The change stands when the
// record fails, as on the keys page; the return value is the sentence that
// tells the caller, or "".
func (s *Server) auditKeyChange(r *http.Request, action, keyID string, detail map[string]any) string {
	if err := AuditAPIKeyChange(r.Context(), s.adminAuditRepo, operatorActor(r), action, keyID, detail); err != nil {
		s.logger.Warn().Err(err).Str("action", action).Str("key_id", keyID).Msg("api-key: audit write failed")
		return "The change was made, but its audit record could not be written."
	}
	return ""
}
