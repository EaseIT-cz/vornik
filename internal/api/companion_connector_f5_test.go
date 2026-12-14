package api

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// LLD 25 F5.2, F5.5 and F5.6 (GitHub #1030, #1033 items 2 and 3), found in
// the first live sign-in on 2026-12-05: Claude showed the connector as
// "Easeit MCP" (no display name published), initialize always answered
// 2024-11-05, and unserved /.well-known/ paths answered 401.

// F5.2: both display-name fields say Vornik MCP; name stays the identifier.
func TestConnectorF5_DisplayName(t *testing.T) {
	e := newOAuthEnv673(t)
	rec := e.do(http.MethodGet, oauthResourceMetadataPath+companionMCPPath, "", "")
	require.Equal(t, http.StatusOK, rec.Code)
	var doc map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &doc))
	assert.Equal(t, "Vornik MCP", doc["resource_name"])

	srv, _, _ := newCompanionMCPServer(t)
	rec = httptest.NewRecorder()
	srv.CompanionMCPHandler(rec, mcpRequest(t, "initialize", nil))
	info := decodeJSONRPC(t, rec.Body.Bytes()).Result.(map[string]any)["serverInfo"].(map[string]any)
	assert.Equal(t, "Vornik MCP", info["title"])
	assert.Equal(t, companionMCPServerName, info["name"])
}

// F5.5: the server answers the version the client asked for when it
// supports it, 2025-06-18 for 2025-03-26 (batches unsupported), and its
// latest for anything else.
func TestConnectorF5_ProtocolNegotiation(t *testing.T) {
	srv, _, _ := newCompanionMCPServer(t)
	for asked, want := range map[string]string{
		"2024-11-05": "2024-11-05",
		"2025-03-26": "2025-06-18",
		"2025-06-18": "2025-06-18",
		"2025-11-25": "2025-11-25",
		"2099-01-01": "2025-11-25",
		"":           "2025-11-25",
	} {
		params := map[string]any{"protocolVersion": asked, "capabilities": map[string]any{},
			"clientInfo": map[string]any{"name": "t", "version": "1"}}
		if asked == "" {
			params = nil
		}
		rec := httptest.NewRecorder()
		srv.CompanionMCPHandler(rec, mcpRequest(t, "initialize", params))
		require.Equal(t, http.StatusOK, rec.Code, asked)
		got := decodeJSONRPC(t, rec.Body.Bytes()).Result.(map[string]any)["protocolVersion"]
		assert.Equal(t, want, got, "asked %q", asked)
	}
}

// F5.5: the MCP-Protocol-Version header is tolerated for any well-formed
// value and refused with 400 when malformed.
func TestConnectorF5_ProtocolVersionHeader(t *testing.T) {
	srv, _, _ := newCompanionMCPServer(t)
	for value, want := range map[string]int{"2025-06-18": http.StatusOK, "2025-03-26": http.StatusOK, "junk": http.StatusBadRequest} {
		req := mcpRequest(t, "initialize", nil)
		req.Header.Set("MCP-Protocol-Version", value)
		rec := httptest.NewRecorder()
		srv.CompanionMCPHandler(rec, req)
		assert.Equal(t, want, rec.Code, "header %q", value)
	}
}

// F5.6: through the full router, the discovery paths a spec client probes
// answer 404, not 401; an unrelated /.well-known/ path keeps its own rule
// (the AI-mark and A2A exact-shape designs), so it is not tested here.
func TestConnectorF5_UnservedWellKnownIs404(t *testing.T) {
	e := newOAuthEnv673(t)
	h := NewRouter(e.s, e.cfg).Handler()
	for _, p := range []string{"/.well-known/openid-configuration",
		"/.well-known/oauth-authorization-server/api/v1/mcp/companion",
		oauthResourceMetadataPath + "/api/v1/other"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p, nil))
		assert.Equal(t, http.StatusNotFound, rec.Code, p)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, oauthServerMetadataPath, nil))
	assert.Equal(t, http.StatusOK, rec.Code, "the served document still answers")
	// An unrelated /.well-known/ path is not a discovery probe: it keeps
	// the authentication rule (review de10 F5; F5.6 as shipped).
	// (This router has no authentication configured, so the rule is
	// checked on the public list itself.)
	for _, p := range []string{"/.well-known/x", "/.well-known/vornik-ai-mark-keys/x"} {
		assert.False(t, isPublicEndpoint(p), p)
	}
	for _, p := range []string{"/.well-known/openid-configuration", oauthServerMetadataPath + "/api/v1/mcp/companion"} {
		assert.True(t, isPublicEndpoint(p), p)
	}
}

// Every path under the discovery-probe prefixes skips authentication, so no
// handler may be registered there but the three served documents (review
// de10 F3). This parses the package's own sources and refuses any other
// HandleFunc whose path names one of the prefixes.
func TestConnectorF5_NothingElseUnderDiscoveryProbes(t *testing.T) {
	allowed := map[string]bool{"oauthResourceMetadataPath": true, "oauthResourceMetadataPath+companionMCPPath": true,
		"oauthServerMetadataPath": true}
	fset := token.NewFileSet()
	files, err := filepath.Glob("*.go")
	require.NoError(t, err)
	registrations := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, f, nil, 0)
		require.NoError(t, err)
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) == 0 {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || (sel.Sel.Name != "HandleFunc" && sel.Sel.Name != "Handle") {
				return true
			}
			registrations++
			src := exprText(call.Args[0])
			probe := strings.Contains(src, "oauthResourceMetadataPath") || strings.Contains(src, "oauthServerMetadataPath") ||
				strings.Contains(src, "/.well-known/oauth-") || strings.Contains(src, "openid-configuration")
			if probe && !allowed[src] {
				t.Errorf("%s: a handler registered under a discovery-probe prefix is public: %s", fset.Position(call.Pos()), src)
			}
			return true
		})
	}
	require.Positive(t, registrations, "found no registrations to check")
}

// exprText renders an identifier, a string literal or a + chain compactly.
func exprText(e ast.Expr) string {
	switch v := e.(type) {
	case *ast.Ident:
		return v.Name
	case *ast.BasicLit:
		return v.Value
	case *ast.BinaryExpr:
		return exprText(v.X) + v.Op.String() + exprText(v.Y)
	case *ast.SelectorExpr:
		return exprText(v.X) + "." + v.Sel.Name
	}
	return "?"
}
