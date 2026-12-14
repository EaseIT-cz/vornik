package github

// GitHub #975 (github-app-channel design, "Several Apps per install", items
// 2 and 6): one channel and one webhook path serve every App. GitHub sends
// the delivering App's id in X-GitHub-Hook-Installation-Target-ID; the
// channel picks that App's secret from its App set and verifies the signature
// with it. The header only chooses which secret is tried: the signature
// decides. The set is swapped whole on every reload, so a registered or
// forgotten App applies without a restart.

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
)

// appHeader is the header GitHub sets to the delivering App's id on every
// App webhook delivery.
const appHeader = "X-GitHub-Hook-Installation-Target-ID"

// errUnknownApp refuses a delivery whose App header is missing, malformed or
// names no App in the set.
var errUnknownApp = errors.New("the delivery names no App this install holds (" + appHeader + ")")

// SetAppSecrets swaps the channel's App set: App id to webhook secret. Once a
// set is given, the App header is required and only the set's secrets
// verify. A set swapped to empty, nil or filtered to nothing refuses every
// delivery: it never falls back to the channel's one secret, which is an old
// App's. A channel never given a set (hand-made projects, no registered App)
// verifies with its one secret and reads no header.
func (c *Channel) SetAppSecrets(secrets map[int64]string) {
	if c == nil {
		return
	}
	m := make(map[int64][]byte, len(secrets))
	for id, s := range secrets {
		if id > 0 && s != "" {
			m[id] = []byte(s)
		}
	}
	c.appSecrets.Store(&m)
}

// secretFor is the secret a delivery is verified with, and the App id it
// names (0 with no App set).
func (c *Channel) secretFor(r *http.Request) ([]byte, int64, error) {
	set := c.appSecrets.Load()
	if set == nil {
		return c.secretBytes, 0, nil
	}
	id, err := strconv.ParseInt(strings.TrimSpace(r.Header.Get(appHeader)), 10, 64)
	if err != nil || id <= 0 {
		return nil, 0, errUnknownApp
	}
	secret, ok := (*set)[id]
	if !ok {
		return nil, id, errUnknownApp
	}
	return secret, id, nil
}

// SetHandMadeApps records the hand-made projects' part of the App set, built
// at boot, so a reload can swap the registered part and keep this one.
func (c *Channel) SetHandMadeApps(apps map[int64]string) {
	if c == nil {
		return
	}
	m := make(map[int64]string, len(apps))
	for id, s := range apps {
		m[id] = s
	}
	c.handMadeApps.Store(&m)
}

// HandMadeApps is the hand-made projects' part of the App set; nil when none.
func (c *Channel) HandMadeApps() map[int64]string {
	if c == nil {
		return nil
	}
	p := c.handMadeApps.Load()
	if p == nil {
		return nil
	}
	// A copy, as SetHandMadeApps takes one: a caller that changes the map
	// must not change the channel's set (GitHub #1023).
	m := make(map[int64]string, len(*p))
	for id, s := range *p {
		m[id] = s
	}
	return m
}

type verifiedAppKey struct{}

// withVerifiedApp records the App a delivery was verified with (0: no App
// set) on its request context.
func withVerifiedApp(ctx context.Context, appID int64) context.Context {
	return context.WithValue(ctx, verifiedAppKey{}, appID)
}

// verifiedApp is the App the delivery was verified with; 0 when the channel
// serves no App set, or for a path that did not come through HandleWebhook
// (an App of 0 matches any App in the binding rules; review 163c F6).
func verifiedApp(ctx context.Context) int64 {
	id, _ := ctx.Value(verifiedAppKey{}).(int64)
	return id
}

// otherAppsRoute reports, and counts as app_mismatch, a delivery verified with
// one App whose route belongs to another (GitHub #975, item 4): a signature
// proves only which App sent the delivery, so it may not act on another
// App's repository. A delivery with no App (a channel with no App set) is not
// compared; once deliveries are verified per App, a route with no App is
// refused too (fail closed; review 3190 F2: every registered route and every
// hand-made one beside registered Apps names its App).
func (c *Channel) otherAppsRoute(r *http.Request, inst *installation, p eventPayload) bool {
	verified := verifiedApp(r.Context())
	if verified == 0 || inst == nil || inst.appID == verified {
		return false
	}
	c.logger.Warn().Int64("verified_app", verified).Int64("route_app", inst.appID).Str("repo", p.Repository.FullName).
		Msg("github-app: a delivery verified with one App names another App's repository; refused")
	if c.cfg.OnDrop != nil {
		c.cfg.OnDrop("app_mismatch")
	}
	return true
}
