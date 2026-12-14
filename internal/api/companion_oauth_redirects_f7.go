package api

import (
	"net"
	"net/http"
	"net/url"
	"strings"

	"vornik.io/vornik/internal/config"
)

// Redirect rules for the companion OAuth server (LLD 25 F7, GitHub #1033
// item 5): RFC 9207 iss on every client redirect, loopback redirects behind
// companion.oauth.allow_loopback_redirects (RFC 8252 §7.3), private-use
// schemes listed one by one, and no fragments.

// clientRedirect sends an authorization response to a client's redirect
// URI, adding iss (RFC 9207): the metadata issuer, byte for byte.
func (s *Server) clientRedirect(w http.ResponseWriter, r *http.Request, redirect string, v url.Values, status int) {
	if _, base := s.oauthState(); base != "" {
		v.Set("iss", base)
	}
	http.Redirect(w, r, appendQuery(redirect, v), status)
}

// oauthRedirectError sends an RFC 6749 §4.1.2.1 error back to a redirect URI
// already checked against the client's registration.
func (s *Server) oauthRedirectError(w http.ResponseWriter, r *http.Request, redirect, state, code, desc string) {
	v := url.Values{"error": {code}, "error_description": {desc}}
	if state != "" {
		v.Set("state", state)
	}
	s.clientRedirect(w, r, redirect, v, http.StatusFound)
}

// loopbackParts splits an http loopback redirect (127.0.0.1, [::1] or
// localhost, any port) into host and path; the port may differ, so it is
// not returned. Hosts compare exactly and
// case-sensitively; a zone identifier is refused.
func loopbackParts(raw string) (host, path string, ok bool) {
	if !strings.HasPrefix(raw, "http://") || strings.Contains(raw, "#") {
		return "", "", false
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.RawQuery != "" {
		return "", "", false
	}
	h, _, err := net.SplitHostPort(u.Host)
	if err != nil {
		h = u.Host
	}
	switch h {
	case "127.0.0.1", "::1", "localhost":
	default:
		return "", "", false
	}
	if strings.Contains(u.Host, "%") {
		return "", "", false
	}
	return h, u.EscapedPath(), true
}

// isPrivateUseRedirect reports a private-use scheme redirect (RFC 8252
// §7.1): any scheme but http and https, written scheme://...
func isPrivateUseRedirect(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme != "" && u.Scheme != "http" && u.Scheme != "https" && strings.Contains(raw, "://") && u.Fragment == ""
}

// isLocalRedirect reports a redirect to a program on the person's own
// machine: loopback or a private-use scheme. The consent page says so.
func isLocalRedirect(raw string) bool {
	_, _, loop := loopbackParts(raw)
	return loop || isPrivateUseRedirect(raw)
}

// redirectAllowed is the one rule a redirect URI must pass, at
// registration, in a metadata document and at authorize: no fragment, and
// either listed exactly in allowed_redirect_uris or, with the switch on, a
// loopback address.
func redirectAllowed(raw string, o *config.CompanionOAuthConfig) bool {
	if raw == "" || strings.Contains(raw, "#") {
		return false
	}
	if containsString(o.AllowedRedirectURIs, raw) {
		return true
	}
	_, _, loop := loopbackParts(raw)
	return loop && o.AllowLoopbackRedirects
}

// redirectMatches reports whether asked is one of a client's registered
// redirect URIs and still allowed. For a loopback redirect only the port
// may differ from the registered one (RFC 8252 §7.3); scheme, host form and
// path must be equal.
func redirectMatches(registered []string, asked string, o *config.CompanionOAuthConfig) bool {
	if !redirectAllowed(asked, o) {
		return false
	}
	if containsString(registered, asked) {
		return true
	}
	ah, ap, ok := loopbackParts(asked)
	if !ok {
		return false
	}
	for _, reg := range registered {
		if rh, rp, rok := loopbackParts(reg); rok && rh == ah && rp == ap {
			return true
		}
	}
	return false
}
