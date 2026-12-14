package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/rs/zerolog/log"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #1032 (LLD 25 F5.4): a companion key's default repo scope is
// chosen at consent and can be changed later. The scope is a default, not
// a limit: a call's own repo_scope argument wins (effectiveRepoScope), so
// changing it widens nothing a key can already reach.

// CheckRepoScope trims a default repo scope and bounds it as remember()
// bounds a caller's repo_scope, so a stored default can never exceed what
// an explicit argument may carry. Empty is allowed: no default.
func CheckRepoScope(s string) (string, error) {
	s = strings.TrimSpace(s)
	if len(s) > rememberMaxRepoScopeBytes {
		return "", fmt.Errorf("the repo scope must be at most %d bytes", rememberMaxRepoScopeBytes)
	}
	return s, nil
}

// SetCompanionKeyRepoScope checks scope, stores it on key and writes one
// companion.key.repo_scope audit row with the old and the new value. The
// caller has already decided that by may change this key. It returns the
// stored value.
func SetCompanionKeyRepoScope(ctx context.Context, keys persistence.APIKeyRepository, audit persistence.AdminAuditRepository,
	key *persistence.APIKey, scope, by, source string, r *http.Request) (string, error) {
	scope, err := CheckRepoScope(scope)
	if err != nil {
		return "", err
	}
	if err := keys.UpdateDefaultRepoScope(ctx, key.ID, scope); err != nil {
		return "", err
	}
	if audit != nil {
		before, _ := json.Marshal(map[string]string{"repo_scope": key.DefaultRepoScope})
		after, _ := json.Marshal(map[string]string{"repo_scope": scope})
		actx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := audit.Insert(actx, &persistence.AdminAuditEntry{
			ID:        persistence.GenerateID("admaud"),
			Principal: by,
			Source:    source,
			Action:    "companion.key.repo_scope",
			Target:    key.ID,
			Before:    string(before),
			After:     string(after),
			IP:        clientIPFromRequest(r),
			UserAgent: r.UserAgent(),
		}); err != nil {
			log.Warn().Err(err).Str("action", "companion.key.repo_scope").Msg("companion key: audit row not written")
		}
	}
	return scope, nil
}
