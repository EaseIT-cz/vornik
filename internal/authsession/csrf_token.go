package authsession

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
)

// CSRFToken is the CSRF token of the session with this opaque token. It is
// derived, not stored: only a holder of the HttpOnly session token can make
// it, so a script on a sibling subdomain, which can overwrite the readable
// vornik_csrf cookie, cannot produce the value the server expects (GitHub
// #1707; 2026-09-19-ce-human-login-design.md §6.4). The session token cannot
// be computed from it.
func CSRFToken(sessionToken string) string {
	m := hmac.New(sha256.New, []byte(sessionToken))
	m.Write([]byte("vornik csrf token v1"))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}
