package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
)

// GitHub #1746 (security audit #1697, lane 05 F4): skill_propose stored a
// pasted credential, and an approved body goes into every role's prompt.
// Through the real auth chain, the real handler and a SQLite store.
func TestSkillPropose1746_ASecretIsRefusedAndANormalSkillIsStored(t *testing.T) {
	srv, keyRepo, _ := newCompanionMCPServer(t)
	raw, row := seedCompanionKey(t, keyRepo, "alpha", []string{"wf-alpha"})
	for _, stored := range keyRepo.rows {
		if stored.ID == row.ID {
			stored.SkillWrite, stored.SkillRead = true, true
		}
	}
	srv.skillStore = sqlite.NewSkillRepository(sqlitetest.Memory(t).DB)
	srv.secretsDetector = mustDetector(t)
	g := &rig1227{h: AuthMiddleware(AuthConfig{Enabled: true, APIKeyLookup: keyRepo})(http.HandlerFunc(srv.CompanionMCPHandler))}

	secret := "ghp_" + strings.Repeat("aB3dE6", 6)
	stored := func() int {
		n, err := srv.skillStore.List(context.Background(), "alpha", persistence.SkillListFilter{})
		require.NoError(t, err)
		return len(n)
	}
	for field, args := range map[string]map[string]any{
		"name":        {"name": secret, "description": "when", "body": "# do it"},
		"description": {"name": "a", "description": "when " + secret, "body": "# do it"},
		"body":        {"name": "a", "description": "when", "body": "# do it\nexport GH=" + secret},
	} {
		body := g.post(companionMCPPath, raw, call1227("skill_propose", args)).Body.String()
		require.Contains(t, body, "the skill's "+field+" looks like it holds a secret (github_pat)")
		require.NotContains(t, body, secret, "the answer repeats the secret")
		require.Zero(t, stored(), field)
	}

	body := g.post(companionMCPPath, raw, call1227("skill_propose",
		map[string]any{"name": "a", "description": "when", "body": "# do it\ncurl -H \"X-API-Key: $VORNIK_API_KEY\""})).Body.String()
	require.Contains(t, body, "proposed as draft")
	require.Equal(t, 1, stored())
}
