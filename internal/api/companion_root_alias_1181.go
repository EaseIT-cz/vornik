package api

import (
	"net/http"
	"strings"

	"vornik.io/vornik/internal/auth"
)

// companionRootAlias serves the bare origin as the companion endpoint for
// OAuth clients (GitHub #1181; LLD 25, amendment 2026-12-19 "the bare origin
// is an alias of the endpoint for OAuth clients").
//
// A connector added as https://<instance> (no path) found OAuth through the
// root well-known documents, signed in, and then sent its vo_at_ token to
// "/", where the companion confinement refused every request with 403. Before
// authentication, a request to exactly "/" is rewritten to the companion path
// when app sign-in is on and it carries a Bearer vo_at_ token (any method), or
// is a POST with no Authorization header (which then gets the Bearer
// challenge). Every check, the token's resource binding and the confinement
// included, then runs on the companion path as for a request sent there.
// Nothing else at "/" changes here: GET without a token gets 401 with the
// Basic challenge (the Ollama banner needs a key), and a Basic credential
// or a companion key keeps today's answer. A browser page load of "/" is
// redirected to /ui/ by rootBrowserRedirect (#1195), which wraps this.
func companionRootAlias(state func() (bool, string)) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/" && state != nil && rootIsCompanionRequest(r) {
				if on, _ := state(); on {
					r2 := r.Clone(r.Context())
					r2.URL.Path, r2.URL.RawPath = companionMCPPath, ""
					next.ServeHTTP(w, r2)
					return
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}

// rootIsCompanionRequest reports whether a request to "/" is an OAuth
// client's: a Bearer vo_at_ token, or a POST with no credential at all.
func rootIsCompanionRequest(r *http.Request) bool {
	authz := strings.TrimSpace(r.Header.Get("Authorization"))
	if authz == "" {
		return r.Method == http.MethodPost && r.Header.Get("X-API-Key") == ""
	}
	scheme, token, ok := strings.Cut(authz, " ")
	return ok && strings.EqualFold(scheme, "Bearer") && strings.HasPrefix(strings.TrimSpace(token), auth.CompanionAccessTokenPrefix)
}
