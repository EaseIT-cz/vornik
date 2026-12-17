package api

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"

	"vornik.io/vornik/internal/persistence"
)

// MCP 2026-07-28 on the companion endpoint, next to the legacy revisions
// (LLD 25 F9, GitHub #1035). A request whose params._meta carries the
// protocol version is served here, statelessly; every other request,
// initialize included, takes the legacy path unchanged
// (TestCompanionMCPLegacyGolden_1035 pins its bytes).

const (
	mcpModernVersion = "2026-07-28"
	mcpMetaVersion   = "io.modelcontextprotocol/protocolVersion"
	mcpMetaCaps      = "io.modelcontextprotocol/clientCapabilities"
	mcpMetaInfo      = "io.modelcontextprotocol/serverInfo"
	// mcpListTTLMs is the freshness hint on server/discover and tools/list:
	// a client may cache the key's tool list for five minutes; a tool no
	// longer granted is still refused at call time.
	mcpListTTLMs = 300000

	mcpCodeHeaderMismatch     = -32020
	mcpCodeUnsupportedVersion = -32022
	mcpCodeNotCompanionKey    = -31001 // application range, outside -32768..-32000
	mcpCodeOriginNotAllowed   = -31002
	mcpCodeExecutionMismatch  = -31003
	mcpSentinelPrefix         = "=?base64?"
	mcpSentinelSuffix         = "?="
)

// mcpModernMeta returns the request's 2026-07-28 _meta, or nil for a
// legacy-shaped request (no params._meta protocol version).
func mcpModernMeta(params json.RawMessage) map[string]json.RawMessage {
	var p struct {
		Meta map[string]json.RawMessage `json:"_meta"`
	}
	if len(params) == 0 || json.Unmarshal(params, &p) != nil {
		return nil
	}
	if _, ok := p.Meta[mcpMetaVersion]; !ok {
		return nil
	}
	return p.Meta
}

// serveModernMCP answers one 2026-07-28 request. The checks run in the
// order LLD 25 F9.2 fixes: _meta, headers, version, Origin, bearer, method.
func (s *Server) serveModernMCP(w http.ResponseWriter, r *http.Request, req jsonRPCRequest, meta map[string]json.RawMessage) {
	var version string
	if json.Unmarshal(meta[mcpMetaVersion], &version) != nil || version == "" {
		modernError(w, http.StatusBadRequest, req.ID, -32602, "_meta "+mcpMetaVersion+" must be a non-empty string", nil)
		return
	}
	var caps map[string]any
	if raw, ok := meta[mcpMetaCaps]; !ok || json.Unmarshal(raw, &caps) != nil || caps == nil {
		modernError(w, http.StatusBadRequest, req.ID, -32602, "_meta "+mcpMetaCaps+" is required", nil)
		return
	}
	if msg := modernHeaderMismatch(r, req, version); msg != "" {
		modernError(w, http.StatusBadRequest, req.ID, mcpCodeHeaderMismatch, msg, nil)
		return
	}
	if version != mcpModernVersion {
		modernError(w, http.StatusBadRequest, req.ID, mcpCodeUnsupportedVersion, "Unsupported protocol version",
			map[string]any{"supported": []string{mcpModernVersion}, "requested": version})
		return
	}
	if !s.modernOriginAllowed(r) {
		s.logger.Info().Str("origin", r.Header.Get("Origin")).Msg("companion MCP 2026-07-28: Origin refused")
		modernError(w, http.StatusForbidden, req.ID, mcpCodeOriginNotAllowed, "Origin not allowed", nil)
		return
	}
	key, err := s.resolveCompanionKey(r)
	if err != nil {
		s.modernNotCompanion(w, req.ID, "not a companion key")
		return
	}
	if len(req.ID) == 0 || string(req.ID) == "null" {
		w.WriteHeader(http.StatusAccepted) // a notification: no body
		return
	}
	switch req.Method {
	case "server/discover":
		result := map[string]any{
			"resultType":        "complete",
			"supportedVersions": []string{mcpModernVersion},
			"capabilities":      map[string]any{"tools": map[string]any{}},
			"ttlMs":             mcpListTTLMs,
			"cacheScope":        "private",
			"_meta": map[string]any{mcpMetaInfo: map[string]any{
				"name": companionMCPServerName, "title": companionMCPServerTitle, "version": companionMCPServerVersion}},
		}
		if text := s.initializeInstructions(key); text != "" {
			result["instructions"] = text
		}
		writeJSONRPCResult(w, req.ID, result)
	case "tools/list", "tools/call":
		s.serveModernFromLegacy(w, r, req, key)
	default:
		modernError(w, http.StatusNotFound, req.ID, -32601, "method not found: "+req.Method, nil)
	}
}

// modernHeaderMismatch names the first standard header that is missing or
// differs from the body, or "" when they agree (Streamable HTTP, "Server
// Validation"). Mcp-Name may carry the base64 sentinel; the header is
// decoded, the body value compared literally.
func modernHeaderMismatch(r *http.Request, req jsonRPCRequest, version string) string {
	if h := r.Header.Get("MCP-Protocol-Version"); h != version {
		return "MCP-Protocol-Version header must equal _meta " + mcpMetaVersion
	}
	if len(req.ID) == 0 || string(req.ID) == "null" {
		return "" // notifications: no Mcp-Method or Mcp-Name rules (F9.2)
	}
	if r.Header.Get("Mcp-Method") != req.Method {
		return "Mcp-Method header must equal the body's method"
	}
	if req.Method == "tools/call" {
		var p struct {
			Name string `json:"name"`
		}
		if json.Unmarshal(req.Params, &p) != nil {
			return "tools/call params do not parse, so Mcp-Name cannot be checked"
		}
		h, ok := decodeMcpHeader(r.Header.Get("Mcp-Name"))
		if !ok || h == "" || h != p.Name {
			return "Mcp-Name header must equal the body's params.name"
		}
	}
	return ""
}

// decodeMcpHeader decodes the =?base64?…?= sentinel; any other value is
// taken literally. ok is false for a sentinel that does not decode.
func decodeMcpHeader(v string) (string, bool) {
	if !strings.HasPrefix(v, mcpSentinelPrefix) || !strings.HasSuffix(v, mcpSentinelSuffix) || len(v) < len(mcpSentinelPrefix)+len(mcpSentinelSuffix) {
		return v, true
	}
	b, err := base64.StdEncoding.DecodeString(v[len(mcpSentinelPrefix) : len(v)-len(mcpSentinelSuffix)])
	if err != nil {
		return "", false
	}
	return string(b), true
}

// modernOriginAllowed accepts no Origin, or the origin of public_url when
// the OAuth surface is on, else the request's own host.
func (s *Server) modernOriginAllowed(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	o, err := url.Parse(origin)
	if err != nil || o.Host == "" {
		return false
	}
	if _, base := s.oauthState(); base != "" {
		b, err := url.Parse(base)
		if err != nil {
			return false // fail closed on a public_url that does not parse
		}
		return strings.EqualFold(o.Scheme, b.Scheme) && strings.EqualFold(o.Host, b.Host)
	}
	// OAuth off: no public URL to compare with, so the request's own host.
	// Behind a TLS proxy that is the host the proxy forwards.
	return strings.EqualFold(o.Host, r.Host)
}

// modernNotCompanion answers a valid bearer that is not a companion key:
// 403 with the insufficient_scope challenge (no scope parameter: companion
// keys carry no scoped grants).
func (s *Server) modernNotCompanion(w http.ResponseWriter, id json.RawMessage, msg string) {
	challenge := `Bearer error="insufficient_scope"`
	if _, base := s.oauthState(); base != "" {
		challenge += `, resource_metadata="` + base + `/.well-known/oauth-protected-resource` + companionMCPPath + `"`
	}
	w.Header().Set("WWW-Authenticate", challenge)
	modernError(w, http.StatusForbidden, id, mcpCodeNotCompanionKey, msg, nil)
}

// serveModernFromLegacy runs the legacy tools/list or tools/call into a
// buffer and adds what 2026-07-28 requires: resultType on a result, the
// cache fields on tools/list, and the 403 for a legacy -32000 auth error.
func (s *Server) serveModernFromLegacy(w http.ResponseWriter, r *http.Request, req jsonRPCRequest, key *persistence.APIKey) {
	buf := &bufferedResponse{header: http.Header{}}
	if req.Method == "tools/list" {
		writeJSONRPCResult(buf, req.ID, map[string]any{"tools": s.companionToolsFor(key)})
	} else {
		s.handleCompanionToolCall(buf, r, req.ID, req.Params)
	}
	decorateLegacyAnswer(w, req, buf)
}

// decorateLegacyAnswer writes the buffered legacy answer as a 2026-07-28
// answer. A legacy error keeps its data (GitHub #1108 item 5).
func decorateLegacyAnswer(w http.ResponseWriter, req jsonRPCRequest, buf *bufferedResponse) {
	if buf.status != 0 && buf.status != http.StatusOK {
		// A non-200 status from the legacy tool path (never set today)
		// passes to the client unchanged (review 408f F1).
		for k, v := range buf.header {
			w.Header()[k] = v
		}
		w.WriteHeader(buf.status)
		_, _ = w.Write(buf.body.Bytes())
		return
	}
	var resp struct {
		Result map[string]any `json:"result"`
		Error  *jsonRPCError  `json:"error"`
	}
	if err := json.Unmarshal(buf.body.Bytes(), &resp); err != nil {
		modernError(w, http.StatusInternalServerError, req.ID, -32603, "internal error", nil)
		return
	}
	switch {
	case resp.Error != nil && resp.Error.Code == -32000:
		// The key resolved before the tool ran, so a legacy -32000 here is
		// never a key problem (today: an execution that is not the task's).
		// 403 with no challenge: a new token would not help (408f F2, 7ba7 F1).
		modernError(w, http.StatusForbidden, req.ID, mcpCodeExecutionMismatch, resp.Error.Message, nil)
	case resp.Error != nil:
		modernError(w, http.StatusOK, req.ID, resp.Error.Code, resp.Error.Message, resp.Error.Data)
	default:
		if resp.Result == nil {
			resp.Result = map[string]any{}
		}
		resp.Result["resultType"] = "complete"
		if req.Method == "tools/list" {
			resp.Result["ttlMs"] = mcpListTTLMs
			resp.Result["cacheScope"] = "private"
		}
		writeJSONRPCResult(w, req.ID, resp.Result)
	}
}

// modernError writes a JSON-RPC error with an HTTP status (2026-07-28 ties
// several errors to a status: 400, 403, 404).
func modernError(w http.ResponseWriter, status int, id json.RawMessage, code int, msg string, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(jsonRPCResponse{JSONRPC: "2.0", ID: id, Error: &jsonRPCError{Code: code, Message: msg, Data: data}})
}

// bufferedResponse captures a legacy handler's answer for decoration.
type bufferedResponse struct {
	header http.Header
	body   bytes.Buffer
	status int
}

func (b *bufferedResponse) Header() http.Header         { return b.header }
func (b *bufferedResponse) Write(p []byte) (int, error) { return b.body.Write(p) }
func (b *bufferedResponse) WriteHeader(code int)        { b.status = code }
