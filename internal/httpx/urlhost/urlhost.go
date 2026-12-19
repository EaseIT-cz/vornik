// Package urlhost names a URL by its host, the one part of a URL that is
// safe to log or show (GitHub #1150 B1-F3): a webhook or server URL can
// carry a secret in its userinfo, path or query.
package urlhost

import "net/url"

// Of returns raw's host (with its port), or "" when raw does not parse or
// has no host. It never returns raw itself.
func Of(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Host
}
