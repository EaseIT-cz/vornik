// Package urlhost names a URL by its host, the one part of a URL that is
// safe to log or show (GitHub #1150 B1-F3): a webhook or server URL can
// carry a secret in its userinfo, path or query.
package urlhost

import (
	"errors"
	"net/url"
)

// Of returns raw's host (with its port), or "" when raw does not parse or
// has no host. It never returns raw itself.
func Of(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Host
}

// RedactError is err with the address that net/http and net/url put into it cut
// to scheme://host/<redacted> (GitHub #1404). The cause stays in the chain. Use
// it on the error of client.Do and http.NewRequest when the address can carry a
// secret, before you wrap that error: text wrapped around it is not kept.
func RedactError(err error) error {
	var ue *url.Error
	if !errors.As(err, &ue) {
		return err
	}
	address := "<redacted URL>"
	if u, perr := url.Parse(ue.URL); perr == nil && u.Host != "" {
		address = u.Scheme + "://" + u.Host + "/<redacted>"
	}
	return &url.Error{Op: ue.Op, URL: address, Err: RedactError(ue.Err)}
}
