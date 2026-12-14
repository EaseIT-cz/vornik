package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/apikey"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/mocks"
)

// LLD 25 F9 (GitHub #1035): the companion endpoint serves MCP 2026-07-28
// (no initialize; version and capabilities in each request's _meta) next
// to the legacy revisions, which TestCompanionMCPLegacyGolden_1035 pins.

const modernVersion = mcpModernVersion

func modernMeta(version string) map[string]any {
	return map[string]any{
		"io.modelcontextprotocol/protocolVersion":    version,
		"io.modelcontextprotocol/clientCapabilities": map[string]any{},
		"io.modelcontextprotocol/clientInfo":         map[string]any{"name": "modern-test", "version": "1"},
	}
}

// modernReq builds a well-formed 2026-07-28 request; mutate adjusts it.
func modernReq(t *testing.T, method string, params map[string]any, id any, mutate func(*http.Request)) *http.Request {
	t.Helper()
	if params == nil {
		params = map[string]any{}
	}
	if _, ok := params["_meta"]; !ok {
		params["_meta"] = modernMeta(modernVersion)
	}
	body := map[string]any{"jsonrpc": "2.0", "method": method, "params": params}
	if id != nil {
		body["id"] = id
	}
	raw, err := json.Marshal(body)
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/mcp/companion", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", modernVersion)
	req.Header.Set("Mcp-Method", method)
	if name, ok := params["name"].(string); ok {
		req.Header.Set("Mcp-Name", name)
	}
	if mutate != nil {
		mutate(req)
	}
	return req
}

type modernResp struct {
	JSONRPC string         `json:"jsonrpc"`
	ID      any            `json:"id"`
	Result  map[string]any `json:"result"`
	Error   *struct {
		Code    int            `json:"code"`
		Message string         `json:"message"`
		Data    map[string]any `json:"data"`
	} `json:"error"`
}

func serveModern(t *testing.T, srv *Server, req *http.Request) (*httptest.ResponseRecorder, modernResp) {
	t.Helper()
	rec := httptest.NewRecorder()
	srv.CompanionMCPHandler(rec, req)
	var out modernResp
	if rec.Body.Len() > 0 {
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out), "body %q", rec.Body.String())
	}
	return rec, out
}

func TestModernMCP_DiscoverListAndCall_1035(t *testing.T) {
	srv, keys, _ := newCompanionMCPServer(t)
	raw, _ := seedCompanionKey(t, keys, "alpha", nil)

	rec, out := serveModern(t, srv, withCompanionBearer(modernReq(t, "server/discover", nil, 1, nil), raw))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, "application/json", rec.Header().Get("Content-Type"))
	require.Empty(t, rec.Header().Get("Mcp-Session-Id"), "a modern answer carries no session id")
	require.Nil(t, out.Error)
	require.Equal(t, "complete", out.Result["resultType"])
	require.Equal(t, []any{modernVersion}, out.Result["supportedVersions"])
	require.Equal(t, map[string]any{"tools": map[string]any{}}, out.Result["capabilities"])
	require.Equal(t, "private", out.Result["cacheScope"])
	require.EqualValues(t, 300000, out.Result["ttlMs"])
	meta, _ := out.Result["_meta"].(map[string]any)
	info, _ := meta["io.modelcontextprotocol/serverInfo"].(map[string]any)
	require.Equal(t, "vornik-companion", info["name"])

	rec, out = serveModern(t, srv, withCompanionBearer(modernReq(t, "tools/list", nil, 2, nil), raw))
	require.Equal(t, http.StatusOK, rec.Code)
	require.Empty(t, rec.Header().Get("Mcp-Session-Id"))
	require.Equal(t, "complete", out.Result["resultType"])
	require.Equal(t, "private", out.Result["cacheScope"])
	require.EqualValues(t, 300000, out.Result["ttlMs"])
	require.NotEmpty(t, out.Result["tools"])

	rec, out = serveModern(t, srv, withCompanionBearer(modernReq(t, "tools/call",
		map[string]any{"name": "whoami", "arguments": map[string]any{}}, 3, nil), raw))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Nil(t, out.Error)
	require.Equal(t, "complete", out.Result["resultType"])
	require.NotEmpty(t, out.Result["content"])
}

func TestModernMCP_Refusals_1035(t *testing.T) {
	srv, keys, _ := newCompanionMCPServer(t)
	raw, _ := seedCompanionKey(t, keys, "alpha", nil)
	call := map[string]any{"name": "whoami", "arguments": map[string]any{}}
	cases := []struct {
		name   string
		req    func() *http.Request
		status int
		code   int
	}{
		{"missing clientCapabilities", func() *http.Request {
			return modernReq(t, "tools/list", map[string]any{"_meta": map[string]any{"io.modelcontextprotocol/protocolVersion": modernVersion}}, 1, nil)
		}, 400, -32602},
		{"header version differs from _meta", func() *http.Request {
			return modernReq(t, "tools/list", nil, 1, func(r *http.Request) { r.Header.Set("MCP-Protocol-Version", "2025-11-25") })
		}, 400, -32020},
		{"missing MCP-Protocol-Version", func() *http.Request {
			return modernReq(t, "tools/list", nil, 1, func(r *http.Request) { r.Header.Del("MCP-Protocol-Version") })
		}, 400, -32020},
		{"missing Mcp-Method", func() *http.Request {
			return modernReq(t, "tools/list", nil, 1, func(r *http.Request) { r.Header.Del("Mcp-Method") })
		}, 400, -32020},
		{"Mcp-Method differs", func() *http.Request {
			return modernReq(t, "tools/list", nil, 1, func(r *http.Request) { r.Header.Set("Mcp-Method", "tools/call") })
		}, 400, -32020},
		{"missing Mcp-Name on tools/call", func() *http.Request {
			return modernReq(t, "tools/call", call, 1, func(r *http.Request) { r.Header.Del("Mcp-Name") })
		}, 400, -32020},
		{"Mcp-Name differs", func() *http.Request {
			return modernReq(t, "tools/call", map[string]any{"name": "whoami", "arguments": map[string]any{}}, 1, func(r *http.Request) { r.Header.Set("Mcp-Name", "recall") })
		}, 400, -32020},
		{"_meta names a legacy version (header agrees)", func() *http.Request {
			return modernReq(t, "tools/list", map[string]any{"_meta": modernMeta("2025-11-25")}, 1, func(r *http.Request) { r.Header.Set("MCP-Protocol-Version", "2025-11-25") })
		}, 400, -32022},
		{"header mismatch is checked before the version", func() *http.Request {
			return modernReq(t, "tools/list", map[string]any{"_meta": modernMeta("2025-11-25")}, 1, nil)
		}, 400, -32020},
		{"foreign Origin", func() *http.Request {
			return modernReq(t, "tools/list", nil, 1, func(r *http.Request) { r.Header.Set("Origin", "https://evil.example") })
		}, 403, 0},
		{"unknown method", func() *http.Request {
			return modernReq(t, "no/such/method", nil, 1, nil)
		}, 404, -32601},
		{"clientCapabilities not an object", func() *http.Request {
			m := modernMeta(modernVersion)
			m["io.modelcontextprotocol/clientCapabilities"] = "{"
			return modernReq(t, "tools/list", map[string]any{"_meta": m}, 1, nil)
		}, 400, -32602},
		{"version is checked before Origin", func() *http.Request {
			return modernReq(t, "tools/list", map[string]any{"_meta": modernMeta("2025-11-25")}, 1, func(r *http.Request) {
				r.Header.Set("MCP-Protocol-Version", "2025-11-25")
				r.Header.Set("Origin", "https://evil.example")
			})
		}, 400, -32022},
		{"a legacy-shaped request carrying the modern version key is modern (era rule)", func() *http.Request {
			body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list",
				"params": map[string]any{"_meta": map[string]any{"io.modelcontextprotocol/protocolVersion": modernVersion}}})
			return httptest.NewRequest(http.MethodPost, "/api/v1/mcp/companion", bytes.NewReader(body))
		}, 400, -32602},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec, out := serveModern(t, srv, withCompanionBearer(c.req(), raw))
			require.Equal(t, c.status, rec.Code, rec.Body.String())
			require.Empty(t, rec.Header().Get("Mcp-Session-Id"))
			if c.code != 0 {
				require.NotNil(t, out.Error, rec.Body.String())
				require.Equal(t, c.code, out.Error.Code)
			}
			if c.code == -32022 {
				require.Equal(t, []any{modernVersion}, out.Error.Data["supported"])
				require.Equal(t, "2025-11-25", out.Error.Data["requested"])
			}
		})
	}
}

// A base64 Mcp-Name decodes before comparing; the body value is compared
// literally, so a body name that looks like the sentinel arrives
// double-encoded and only that passes (review 8ef2 F9).
func TestModernMCP_McpNameBase64_1035(t *testing.T) {
	srv, keys, _ := newCompanionMCPServer(t)
	raw, _ := seedCompanionKey(t, keys, "alpha", nil)
	enc := func(s string) string { return "=?base64?" + base64.StdEncoding.EncodeToString([]byte(s)) + "?=" }
	rec, _ := serveModern(t, srv, withCompanionBearer(modernReq(t, "tools/call",
		map[string]any{"name": "whoami", "arguments": map[string]any{}}, 1, func(r *http.Request) { r.Header.Set("Mcp-Name", enc("whoami")) }), raw))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	sentinel := "=?base64?d2hvYW1p?="
	rec, out := serveModern(t, srv, withCompanionBearer(modernReq(t, "tools/call",
		map[string]any{"name": sentinel, "arguments": map[string]any{}}, 2, func(r *http.Request) { r.Header.Set("Mcp-Name", sentinel) }), raw))
	require.Equal(t, http.StatusBadRequest, rec.Code, "a sentinel-looking body name sent single-encoded decodes to whoami, not the literal body value")
	require.Equal(t, -32020, out.Error.Code)
	rec, _ = serveModern(t, srv, withCompanionBearer(modernReq(t, "tools/call",
		map[string]any{"name": sentinel, "arguments": map[string]any{}}, 3, func(r *http.Request) { r.Header.Set("Mcp-Name", enc(sentinel)) }), raw))
	require.NotEqual(t, http.StatusBadRequest, rec.Code, "double-encoded, it matches the literal body value: %s", rec.Body.String())
}

func TestModernMCP_NotificationAndNonCompanionKey_1035(t *testing.T) {
	srv, keys, _ := newCompanionMCPServer(t)
	raw, _ := seedCompanionKey(t, keys, "alpha", nil)

	rec := httptest.NewRecorder()
	srv.CompanionMCPHandler(rec, withCompanionBearer(modernReq(t, "notifications/cancelled", nil, nil, nil), raw))
	require.Equal(t, http.StatusAccepted, rec.Code)
	require.Empty(t, rec.Body.String())
	rec = httptest.NewRecorder()
	srv.CompanionMCPHandler(rec, withCompanionBearer(modernReq(t, "notifications/cancelled", nil, nil,
		func(r *http.Request) { r.Header.Del("MCP-Protocol-Version") }), raw))
	require.Equal(t, http.StatusBadRequest, rec.Code, "a modern notification still needs MCP-Protocol-Version")

	plain, err := apikey.Generate("alpha")
	require.NoError(t, err)
	require.NoError(t, keys.Create(context.Background(), &persistence.APIKey{ID: "akey-plain", ProjectID: "alpha", Name: "plain",
		KeyHash: apikey.Hash(plain), KeyPrefix: apikey.DisplayPrefix(plain), CreatedAt: time.Now().UTC()}))
	rec2, out := serveModern(t, srv, withCompanionBearer(modernReq(t, "tools/list", nil, 1, nil), plain))
	require.Equal(t, http.StatusForbidden, rec2.Code, rec2.Body.String())
	require.Contains(t, rec2.Header().Get("WWW-Authenticate"), `error="insufficient_scope"`)
	require.Equal(t, -31001, out.Error.Code)

	// Origin is checked before the bearer; the bearer before the method;
	// a notification needs the bearer too (review 408f F3, F4).
	rec2, out = serveModern(t, srv, withCompanionBearer(modernReq(t, "tools/list", nil, 1,
		func(r *http.Request) { r.Header.Set("Origin", "https://evil.example") }), plain))
	require.Equal(t, http.StatusForbidden, rec2.Code)
	require.Equal(t, -31002, out.Error.Code)
	rec2, out = serveModern(t, srv, withCompanionBearer(modernReq(t, "no/such/method", nil, 1, nil), plain))
	require.Equal(t, http.StatusForbidden, rec2.Code)
	require.Equal(t, -31001, out.Error.Code)
	rec2 = httptest.NewRecorder()
	srv.CompanionMCPHandler(rec2, withCompanionBearer(modernReq(t, "notifications/cancelled", nil, nil, nil), plain))
	require.Equal(t, http.StatusForbidden, rec2.Code, "a notification with a non-companion key is refused, not accepted")
}

// A legacy request with a foreign Origin is still served (F9.3: the legacy
// path does not change).
func TestModernMCP_LegacyIgnoresOrigin_1035(t *testing.T) {
	srv, keys, _ := newCompanionMCPServer(t)
	raw, _ := seedCompanionKey(t, keys, "alpha", nil)
	req := withCompanionBearer(mcpRequest(t, "tools/list", nil), raw)
	req.Header.Set("Origin", "https://evil.example")
	rec := httptest.NewRecorder()
	srv.CompanionMCPHandler(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	require.False(t, strings.Contains(rec.Body.String(), "resultType"), "a legacy answer gains no 2026 fields")
}

// An execution that is not the task's is not a scope problem: 403 with its
// own code and no challenge, since a new token would not help (review 408f
// F2). The legacy answer for the same request stays -32000 (the golden's
// rule: legacy unchanged).
func TestModernMCP_ExecutionMismatchIsNotAScopeChallenge_1035(t *testing.T) {
	srv, keys, _ := newCompanionMCPServer(t)
	raw, _ := seedCompanionKey(t, keys, "alpha", nil)
	srv.executionRepo = &mocks.MockExecutionRepository{GetFunc: func(_ context.Context, id string) (*persistence.Execution, error) {
		return &persistence.Execution{ID: id, TaskID: "task-other"}, nil
	}}
	mismatch := func(r *http.Request) {
		r.Header.Set("X-Task-ID", "task-mine")
		r.Header.Set("X-Execution-ID", "exec-1")
	}
	rec, out := serveModern(t, srv, withCompanionBearer(modernReq(t, "tools/call",
		map[string]any{"name": "whoami", "arguments": map[string]any{}}, 1, mismatch), raw))
	require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
	require.Empty(t, rec.Header().Get("WWW-Authenticate"))
	require.Equal(t, -31003, out.Error.Code)

	legacy := withCompanionBearer(mcpRequest(t, "tools/call", map[string]any{"name": "whoami", "arguments": map[string]any{}}), raw)
	mismatch(legacy)
	lrec := httptest.NewRecorder()
	srv.CompanionMCPHandler(lrec, legacy)
	require.Equal(t, http.StatusOK, lrec.Code)
	require.Contains(t, lrec.Body.String(), `"code":-32000`)
}
