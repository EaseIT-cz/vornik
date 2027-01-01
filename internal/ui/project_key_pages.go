package ui

import (
	"net/http"
	"slices"
	"strings"

	"vornik.io/vornik/internal/admin"
	"vornik.io/vornik/internal/api"
)

// projectKeyPages are the console's roots that open for a key limited to some
// projects: each narrows itself to the caller's projects or asks for the
// caller's rights itself. Every other page serves the whole installation and
// is refused, so a new page is closed to such a key until it is listed here.
var projectKeyPages = []string{
	"/login", "/logout", "/static", "/account", "/companion", "/palette/search",
	"/projects", "/tasks", "/tasks-bulk", "/executions", "/executions-bulk", "/artifacts", "/results", "/live",
	"/missions", "/reminders", "/memory", "/inbox", "/ask", "/fixit", "/integrations",
	"/spend", "/insights", "/trading", "/manage", "/diagnostics",
	"/admin", "/operator", "/credentials", "/model-provider", "/github", "/settings/approvers", // an administrator's: each has its own gate
}

// projectKeyRefused reports whether r, which has no session, carries a key
// limited to some projects and no administrator's rights, and path is not one
// of projectKeyPages. The checks by session role do not see such a key: it
// read and changed other projects' swarms and workflows here (GitHub #1393).
func projectKeyRefused(r *http.Request, path string) bool {
	if _, limited := api.RequestScopedProjects(r); !limited || admin.IsAdminFromContext(r.Context()) {
		return false
	}
	if path == "" || path == "/" {
		return false
	}
	return sessionUserGlobalConfigPath(path) || !slices.ContainsFunc(projectKeyPages, func(root string) bool {
		return path == root || strings.HasPrefix(path, root+"/")
	})
}
