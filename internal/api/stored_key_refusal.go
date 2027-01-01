package api

import (
	"vornik.io/vornik/internal/persistence"
)

// storedKeyRefusal is the one decision on where a stored key may go, whoever
// read it from the request: AuthMiddleware for the key it resolved, gitHTTPAuth
// for the key git sent. Git needs its own call, because a session cookie on the
// same request makes AuthMiddleware judge the session and not the key (GitHub
// #1741). It returns the 403's code and message, or "" when the key may go on.
//
//   - A companion key: the companion routes.
//   - A workflow preview's key: none of the daemon's routes (GitHub #992).
//   - An agent container's key: the agent route set, on every listener.
//     Otherwise it is a full project key that can cancel, retry, create and
//     steer tasks, mint an ordinary key, or archive its project (GitHub #467).
//   - A plain key: its workflow list and memory flags bind it, and it does not
//     manage keys (GitHub #613).
//
// see LLD § https://docs.vornik.io, Amendment 2026-12-31 (#1741)
func storedKeyRefusal(row *persistence.APIKey, method, path string) (code, message string) {
	if row.ClientKind != "" && !isCompanionAllowedPathFor(row, path) {
		return "FORBIDDEN", "companion API keys may only use /api/v1/mcp/companion"
	}
	if _, ok := persistence.PreviewTaskOfKeyName(row.Name); ok {
		return "PREVIEW_NOT_RUNNING", "this preview is not running"
	}
	if isAgentKeyRow(row) && !IsAgentRoute(path) {
		return "AGENT_KEY_NOT_OPERATOR", "an agent's key may only use the agent routes"
	}
	return plainKeyRefusal(row, method, path)
}
