package companionpush

import (
	"fmt"
	"net/netip"
	"net/url"
	"strings"
)

// maxTokenLen bounds notify.token (design §7a).
const maxTokenLen = 512

// ValidateNotifyURL is delegate's set-time check of notify.url (design §7a):
// an absolute http(s) URL, not localhost, and — when the host is a literal
// address — one the push may reach under the project's allowlist. A
// hostname passes here; the dial guard judges its resolved address at
// connect time, which is the authority. It is deliberately separate from
// a2a.ValidateWebhookURL, which stays refuse-all-private for A2A.
func ValidateNotifyURL(raw string, allowed []netip.Prefix) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return fmt.Errorf("notify.url is empty")
	}
	u, err := url.Parse(raw)
	if err != nil || !u.IsAbs() {
		return fmt.Errorf("notify.url is not an absolute URL")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("notify.url scheme must be http or https")
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if host == "" {
		return fmt.Errorf("notify.url has no host")
	}
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return fmt.Errorf("notify.url may not target localhost")
	}
	if a, err := netip.ParseAddr(host); err == nil && !reachAllowed(a, allowed) {
		return fmt.Errorf("notify.url targets %s, which is not public and not in the project's companion_push.allowed_cidrs", a)
	}
	return nil
}

// ValidateBearerURL refuses to send a bearer to a URL that is not encrypted:
// anyone on the way could read it. Only a loopback address may be http
// (GitHub #1705).
func ValidateBearerURL(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return fmt.Errorf("notify.url is not an absolute URL")
	}
	if u.Scheme == "https" {
		return nil
	}
	if a, err := netip.ParseAddr(u.Hostname()); err == nil && a.Unmap().IsLoopback() {
		return nil
	}
	return fmt.Errorf("notify.url must be https when a credential is sent with it")
}

// MaySendBearer reports whether a push to an approved URL may carry its
// credential. ValidateBearerURL is the rule for a new definition; one approved
// before 2027.1.0 may name an http address, and keeps its credential only when
// the host is written as a private address: that is how a Home Assistant at
// home is reached. A push goes to a private address only when the operator
// allowed it (GitHub #1705, #1759).
func MaySendBearer(raw string) bool {
	if ValidateBearerURL(raw) == nil {
		return true
	}
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	a, err := netip.ParseAddr(u.Hostname())
	return err == nil && a.Unmap().IsPrivate()
}

// ValidateNotifyToken bounds notify.token: at most 512 printable ASCII
// characters, since it is sent back as a header value.
func ValidateNotifyToken(tok string) error {
	if len(tok) > maxTokenLen {
		return fmt.Errorf("notify.token is longer than %d characters", maxTokenLen)
	}
	for _, r := range tok {
		if r < 0x21 || r > 0x7e {
			return fmt.Errorf("notify.token must be printable ASCII without spaces")
		}
	}
	return nil
}
