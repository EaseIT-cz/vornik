package api

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"vornik.io/vornik/internal/companionpush"
	"vornik.io/vornik/internal/httpx/urlhost"
	"vornik.io/vornik/internal/persistence"
)

// Doctor check push_credential_not_sent (GitHub #1759; broker push design,
// amendment 2026-12-31).

// SchedulePush is an approved schedule's push target.
type SchedulePush struct {
	ProjectID string
	URL       string
	TokenFrom string // the secret:// reference, "" when the push has no credential
}

// SetSchedulePushes wires the approved schedules' push targets for
// push_credential_not_sent. Nil leaves the check SKIPPED (companion push is
// off).
func (h *DoctorHandlers) SetSchedulePushes(list func(context.Context) ([]SchedulePush, error)) {
	h.schedulePushes = list
}

// checkPushCredentialNotSent names the approved schedules and active event
// subscriptions whose credential stays home because their address is http.
// Read-only. It prints the host only: a URL may carry a secret in its path or
// query.
func (h *DoctorHandlers) checkPushCredentialNotSent(ctx context.Context) DoctorCheck {
	const name = "push_credential_not_sent"
	if h.schedulePushes == nil {
		return DoctorCheck{Name: name, Status: "SKIPPED", Message: "companion push is not wired"}
	}
	var items []string
	heldBack := func(what, url string) {
		if companionpush.MaySendBearer(url) {
			return
		}
		host := urlhost.Of(url)
		if host == "" {
			host = "?"
		}
		items = append(items, fmt.Sprintf("%s: pushes to %s without its credential", what, host))
	}

	pushes, err := h.schedulePushes(ctx)
	if err != nil {
		return DoctorCheck{Name: name, Status: "ERROR", Message: "list schedules: " + err.Error()}
	}
	schedules := 0
	for _, p := range pushes {
		if strings.TrimSpace(p.TokenFrom) == "" {
			continue
		}
		schedules++
		heldBack("a schedule of project "+p.ProjectID, p.URL)
	}

	subscriptions, note := 0, ""
	if h.companionSubs == nil {
		note = "; event subscriptions are not wired"
	} else {
		rows, err := h.companionSubs.ListByState(ctx, persistence.CompanionSubscriptionActive)
		if errors.Is(err, persistence.ErrMalformedSubscription) {
			note = "; malformed subscriptions were not examined, see companion_subscriptions"
		} else if err != nil {
			return DoctorCheck{Name: name, Status: "ERROR", Message: "list active subscriptions: " + err.Error()}
		}
		for _, s := range rows {
			if s.TokenFrom == "" {
				continue
			}
			subscriptions++
			ns, _, _ := strings.Cut(strings.TrimPrefix(s.TokenFrom, "secret://"), "/")
			heldBack("the event subscription of namespace "+ns, s.URL)
		}
	}

	scope := fmt.Sprintf("%d schedules and %d event subscriptions with a credential examined%s", schedules, subscriptions, note)
	if len(items) == 0 {
		return DoctorCheck{Name: name, Status: "OK", Message: "no push leaves its credential out because of an http address (" + scope + ")"}
	}
	return DoctorCheck{Name: name, Status: "WARNING", Items: items, Message: fmt.Sprintf(
		"%d approved pushes go out without their credential, because the address is http (%s). "+
			"Set each up again with an https address and approve it on the phone", len(items), scope)}
}
