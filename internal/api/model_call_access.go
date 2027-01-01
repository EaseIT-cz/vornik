package api

import (
	"context"
	"net/http"

	"vornik.io/vornik/internal/persistence"
)

// Who may spend the installation's models (audit #1697, GitHub #1700 and
// #1701; OpenAI chat proxy design, amendment 2026-12-31).

// authorizeModelCall is the one admission rule of every route that answers
// with a model (chat completions, Messages, Responses, the Ollama shapes): the
// caller names a project it may use, holds exactly one, holds all of them, or
// is the operator. Being signed in is not enough: an account that waits for
// access has a session too. reply writes the refusal in the route's own
// envelope. False when it has replied.
func (s *Server) authorizeModelCall(w http.ResponseWriter, r *http.Request, reply func(http.ResponseWriter, int, string, string)) bool {
	named := r.Header.Get("X-Vornik-Project-ID")
	// A scoped caller must not name a project it does not hold: it would bill
	// that project and take its priority lane.
	if named != "" && !requestAllowsProject(r, named) {
		reply(w, http.StatusForbidden, "FORBIDDEN", "API key not authorised for the requested project")
		return false
	}
	if s.isAdminClassRequest(r) {
		return true
	}
	if held, scoped := requestScopedProjectSet(r); scoped {
		switch {
		case held[noAccessSentinelProject]:
			// Falls through to the refusal below.
		case named != "" || len(held) == 1:
			return true
		default:
			reply(w, http.StatusBadRequest, "PROJECT_REQUIRED",
				"this account has more than one project: name the one that pays in the X-Vornik-Project-ID header")
			return false
		}
	} else if holdsEveryProject(r.Context()) {
		return true
	}
	reply(w, http.StatusForbidden, "PROJECT_ACCESS_REQUIRED",
		"model calls need access to a project; ask an administrator to give this account one")
	return false
}

// holdsEveryProject reports whether an unscoped caller was given every project
// on purpose: a static key with no project list, or a session whose grant is
// "*". Any other unscoped identity is refused, so a backend added later is
// refused until it is placed here.
func holdsEveryProject(ctx context.Context) bool {
	id := IdentityFromContext(ctx)
	return id != nil && (id.Backend == "static-keys" || id.Backend == "session")
}

// soleProject is the one project a scoped caller holds, or "".
func soleProject(r *http.Request) string {
	held, _ := requestScopedProjectSet(r)
	if len(held) != 1 || held[noAccessSentinelProject] {
		return ""
	}
	for p := range held {
		return p
	}
	return ""
}

// authOffKeyRowKey carries the DB key a request presented while auth is off.
// It identifies the caller for the ledger only: with auth off no identity is
// stamped, and nothing is refused.
const authOffKeyRowKey contextKey = "auth_off_key_row"

// isInternalAgentRequest reports whether a proxy request came from a vornik
// agent container, which reports its own usage: it holds a key the executor
// minted AND names its task or execution. The headers alone prove nothing,
// because any client can send them (GitHub #1701). It is the ONE test behind
// the billing skip, the audit skip and the call-site label, so the label
// always names the ledger row that accounts for the call (ledger-completeness
// design §13).
func isInternalAgentRequest(r *http.Request) bool {
	if !namesTaskOrExecution(r) {
		return false
	}
	row, _ := r.Context().Value(authOffKeyRowKey).(*persistence.APIKey)
	return executorAgentKey(r) || isExecutorKeyRow(row)
}

func namesTaskOrExecution(r *http.Request) bool {
	return r.Header.Get("X-Vornik-Task-ID") != "" || r.Header.Get("X-Vornik-Execution-ID") != ""
}
