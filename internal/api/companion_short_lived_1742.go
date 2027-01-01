package api

import (
	"net/http"

	"vornik.io/vornik/internal/auth"
)

// shortLivedCredentialAllowsPath reports whether the credential behind id may
// be used at path. It narrows isCompanionAllowedPathFor, which the caller has
// already applied, for the three credentials that stand for a companion key
// (GitHub #1742; LLD 25, Amendment 2026-12-31 (#1742)). The key itself keeps
// every companion path.
func shortLivedCredentialAllowsPath(id *auth.Identity, path string) bool {
	_, ticket := id.Extra[auth.ExtraCompanionTicketTool]
	_, ciJob := id.Extra[auth.ExtraCompanionOIDCTrust]
	_, app := id.Extra[auth.ExtraCompanionOAuthClient]
	if path == companionMCPPath || (!ticket && !ciJob && !app) {
		return true
	}
	if !app {
		return false
	}
	switch path {
	case "/api/v1/companion/hints", "/api/v1/companion/hints/outcomes":
		// The plugins' hints hook in sign-in mode: `vornikctl companion login`
		// gives the machine an access token and no key (GitHub #1024).
		return true
	case companionOAuthRevokePath:
		// An app may end its own access; the handler refuses another app's.
		return true
	}
	return false
}

// oauthClientOfRequest is the app whose access token authenticated r.
func oauthClientOfRequest(r *http.Request) (clientID string, ok bool) {
	id := IdentityFromContext(r.Context())
	if id == nil {
		return "", false
	}
	clientID, ok = id.Extra[auth.ExtraCompanionOAuthClient].(string)
	return clientID, ok
}
