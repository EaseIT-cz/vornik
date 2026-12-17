package api

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/apikey"
	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/persistence"
)

// GitHub #1045 (found 2026-12-06 at production, in the #1040 OAuth test):
// a production database can carry "test" in its name for historical
// reasons, and every whoami made the model warn it was on a test database.
// whoami now states the operator-set role, so the model need not guess.

func whoami1045(t *testing.T, srv *Server, keyRepo *memAPIKeyRepo, id string) map[string]any {
	t.Helper()
	raw, err := apikey.Generate("alpha")
	require.NoError(t, err)
	require.NoError(t, keyRepo.Create(context.Background(), &persistence.APIKey{
		ID: id, ProjectID: "alpha", Name: "s",
		KeyHash: apikey.Hash(raw), KeyPrefix: apikey.DisplayPrefix(raw),
		ClientKind: "claude-code", MemoryRead: true, CreatedAt: time.Now().UTC(),
	}))
	req := withCompanionBearer(mcpRequest(t, "tools/call", map[string]any{
		"name": "whoami", "arguments": map[string]any{},
	}), raw)
	rec := httptest.NewRecorder()
	srv.CompanionMCPHandler(rec, req)
	text, isErr := decodeToolText(t, decodeJSONRPC(t, rec.Body.Bytes()))
	require.False(t, isErr)
	var out map[string]any
	require.NoError(t, json.Unmarshal([]byte(text), &out))
	return out
}

func TestCompanionMCP_Whoami_ReportsInstanceRole_1045(t *testing.T) {
	srv, keyRepo, _ := newCompanionMCPServer(t)
	srv.databaseName = "app_test"
	srv.config = &config.Config{InstanceRole: "production"}

	out := whoami1045(t, srv, keyRepo, "akey-1045-prod")
	assert.Equal(t, "production", out["instance_role"],
		"the operator-set role must reach the model, whatever the database is named")
	assert.Equal(t, "app_test", out["database"])
}

func TestCompanionMCP_Whoami_UnspecifiedInstanceRole_1045(t *testing.T) {
	srv, keyRepo, _ := newCompanionMCPServer(t)
	srv.databaseName = "app_test"

	srv.config = &config.Config{}
	out := whoami1045(t, srv, keyRepo, "akey-1045-empty")
	assert.Equal(t, "unspecified", out["instance_role"],
		"an unset role is reported as unspecified, never omitted and never inferred from the database name")

	srv.config = nil
	out = whoami1045(t, srv, keyRepo, "akey-1045-nocfg")
	assert.Equal(t, "unspecified", out["instance_role"], "a daemon without a loaded config says unspecified too")
}

func TestCompanionMCP_WhoamiDescription_TrustsInstanceRole_1045(t *testing.T) {
	for _, def := range companionToolDefs() {
		if def.Name != "whoami" {
			continue
		}
		assert.Contains(t, def.Description, "instance_role")
		assert.Contains(t, def.Description, "trust it over the names of the database, project or host")
		assert.Contains(t, def.Description, "when it is unspecified do not infer a role from those names")
		return
	}
	t.Fatal("whoami tool definition not found")
}
