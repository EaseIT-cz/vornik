package api

// GitHub #1112 (LLD 26 §6 change 3): vornikctl companion grant --tools.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/companiontools"
)

func grantTools1112(t *testing.T, srv *Server, tools []string) *httptest.ResponseRecorder {
	t.Helper()
	// A map, not the request struct: omitempty would drop an empty list,
	// and a client can send one.
	raw, _ := json.Marshal(map[string]any{"projectId": "alpha", "clientKind": "claude-code",
		"memoryRead": true, "memoryWrite": true, "allowedTools": tools})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/companion/grant", strings.NewReader(string(raw)))
	rec := httptest.NewRecorder()
	srv.CompanionGrant(rec, withAuthDisabled(req))
	return rec
}

func TestCompanionGrant1112_StoresAndEchoesTheToolList(t *testing.T) {
	srv, repo := newCompanionServer(t)
	rec := grantTools1112(t, srv, []string{"recall", "remember"})
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	var resp companionGrantResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	assert.Equal(t, []string{"recall", "remember"}, resp.AllowedTools)
	require.Len(t, repo.rows, 1)
	assert.Equal(t, []string{"recall", "remember"}, repo.rows[0].AllowedTools)
}

func TestCompanionGrant1112_RefusesAnEmptyListAndAnUnknownName(t *testing.T) {
	for _, tools := range [][]string{{}, {"recall", "rememberr"}} {
		srv, repo := newCompanionServer(t)
		rec := grantTools1112(t, srv, tools)
		require.Equal(t, http.StatusBadRequest, rec.Code, "%v: %s", tools, rec.Body.String())
		assert.Empty(t, repo.rows, "%v: nothing is minted", tools)
	}
}

// The name list config and grant check is the companion endpoint's own.
func TestCompanionTools1112_NamesMatchTheToolDefinitions(t *testing.T) {
	var defs []string
	for _, d := range companionToolDefs() {
		defs = append(defs, d.Name)
	}
	assert.ElementsMatch(t, defs, companiontools.Names)
}
