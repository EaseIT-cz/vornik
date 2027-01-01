package api

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/agentadmin"
	"vornik.io/vornik/internal/apikey"
	"vornik.io/vornik/internal/persistence"
)

// GitHub #1794 (2026-12-31): an agent-admin key's instructions told it to read
// skills with skill_get, which the gate refuses to a key on a broker project,
// and every agent-admin key's home is one. The older tests put the key on a
// home that is not in the registry, where the gate allows it, so they passed.
// Here the home IS a registered broker project.
func TestInstructions_NoSkillIndexWithoutSkillGet_1794(t *testing.T) {
	srv, keys, _ := newBrokerMCPServer(t)
	srv.agentAdmin, srv.agentAdminEnabled = &fakeAgentAdmin{}, func() bool { return true }
	require.True(t, srv.projectRegistry.GetProject("broker-acme").Broker, "the fixture's home must be a registered broker project")

	mint := func(row persistence.APIKey) string {
		raw, err := apikey.Generate(row.ProjectID)
		require.NoError(t, err)
		row.ID, row.KeyHash, row.KeyPrefix = persistence.GenerateID("akey"), apikey.Hash(raw), apikey.DisplayPrefix(raw)
		row.ClientKind, row.CreatedAt = "claude-code", time.Now().UTC()
		require.NoError(t, keys.Create(context.Background(), &row))
		return raw
	}
	ask := func(raw string) (instructions string, skillGetOffered, skillGetWorks bool) {
		rec := httptest.NewRecorder()
		srv.CompanionMCPHandler(rec, withCompanionBearer(mcpRequest(t, "initialize", nil), raw))
		instructions, _ = decodeJSONRPC(t, rec.Body.Bytes()).Result.(map[string]any)["instructions"].(string)
		rec = httptest.NewRecorder()
		srv.CompanionMCPHandler(rec, withCompanionBearer(mcpRequest(t, "tools/list", nil), raw))
		skillGetOffered = strings.Contains(rec.Body.String(), `"name":"skill_get"`)
		_, isErr := callTool(t, srv, raw, "skill_get", map[string]any{"id": "builtin:delegate"})
		return instructions, skillGetOffered, !isErr
	}

	for name, tc := range map[string]struct {
		key  persistence.APIKey
		want bool
	}{
		"agent admin on its broker home": {persistence.APIKey{ProjectID: "broker-acme", AgentAdmin: true, AgentNamespace: "hermes"}, false},
		"companion":                      {persistence.APIKey{ProjectID: "memory-acme"}, true},
		"companion whose tool list leaves skill_get out": {persistence.APIKey{ProjectID: "memory-acme", AllowedTools: []string{"whoami"}}, false},
	} {
		text, offered, works := ask(mint(tc.key))
		require.Equal(t, tc.want, offered, name)
		require.Equal(t, tc.want, works, name)
		require.Equal(t, tc.want, strings.Contains(text, "skill_get"), "%s: the instructions name skill_get exactly when the key may call it", name)
		require.Equal(t, tc.want, strings.Contains(text, builtinSkillPrefix), name)
		require.Contains(t, text, CompanionGuidance(), name)
		require.Equal(t, tc.key.AgentAdmin, strings.HasPrefix(text, agentadmin.AdminGuidance()), name)
	}
}
