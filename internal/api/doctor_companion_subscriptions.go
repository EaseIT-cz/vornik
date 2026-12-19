package api

import (
	"context"
	"errors"
	"fmt"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// Doctor check companion_subscriptions (GitHub #1115 stage 3;
// event-subscriptions design, amendment 2026-12-16, section G).

// subscriptionFailingWarn is how long a subscription may fail before the
// check names it; the pusher disables it after 7 days.
const subscriptionFailingWarn = 24 * time.Hour

// SetCompanionSubscriptions wires the companion_subscriptions check: the
// subscription rows and the approval requests their targets wait on. Nil
// subs leaves the check SKIPPED.
func (h *DoctorHandlers) SetCompanionSubscriptions(subs persistence.CompanionSubscriptionRepository, requests persistence.ApproverDeviceRepository) {
	h.companionSubs, h.companionSubRequests = subs, requests
}

// checkCompanionSubscriptions names the subscriptions that deliver nothing
// and nobody is told about: failing for over 24 hours, disabled after 7 days
// of failures, or waiting on a target request that has ended or expired.
// Read-only.
func (h *DoctorHandlers) checkCompanionSubscriptions(ctx context.Context) DoctorCheck {
	const name = "companion_subscriptions"
	if h.companionSubs == nil {
		return DoctorCheck{Name: name, Status: "SKIPPED", Message: "event subscriptions are not wired (companion push is off)"}
	}
	now := time.Now().UTC()
	examined := 0
	var items []string
	for _, state := range []string{persistence.CompanionSubscriptionActive, persistence.CompanionSubscriptionPendingApproval, persistence.CompanionSubscriptionDisabled} {
		rows, err := h.companionSubs.ListByState(ctx, state)
		if errors.Is(err, persistence.ErrMalformedSubscription) {
			items = append(items, fmt.Sprintf("%s subscriptions skipped as malformed (their kinds do not parse; subscribe again to rewrite them): %v", state, err))
		} else if err != nil {
			return DoctorCheck{Name: name, Status: "ERROR", Message: fmt.Sprintf("list %s subscriptions: %v", state, err)}
		}
		examined += len(rows)
		for _, s := range rows {
			head := fmt.Sprintf("subscription %d (key %s, %s)", s.ID, s.APIKeyID, s.URL)
			switch {
			case s.State == persistence.CompanionSubscriptionDisabled:
				items = append(items, head+": disabled after 7 days of failed deliveries; the key subscribes again to resume, or unsubscribes")
			case s.State == persistence.CompanionSubscriptionActive && s.FailingSince != nil && now.Sub(*s.FailingSince) > subscriptionFailingWarn:
				items = append(items, fmt.Sprintf("%s: failing since %s; disabled at 7 days", head, s.FailingSince.UTC().Format(time.RFC3339)))
			case s.State == persistence.CompanionSubscriptionPendingApproval:
				if why := h.subscriptionRequestStuck(ctx, s.ApprovalRequestID, now); why != "" {
					items = append(items, head+": pending approval, but its request "+why)
				}
			}
			if s.PendingApprovalRequestID != "" {
				if why := h.subscriptionRequestStuck(ctx, s.PendingApprovalRequestID, now); why != "" {
					items = append(items, fmt.Sprintf("%s: the new URL %s waits on a request that %s", head, s.PendingURL, why))
				}
			}
		}
	}
	scope := fmt.Sprintf("%d subscriptions examined", examined)
	if len(items) == 0 {
		return DoctorCheck{Name: name, Status: "OK", Message: "no failing, disabled or stuck subscriptions (" + scope + ")"}
	}
	return DoctorCheck{Name: name, Status: "WARNING", Message: fmt.Sprintf("%d subscription problems (%s)", len(items), scope), Items: items}
}

// subscriptionRequestStuck says why a target request will never settle its
// row, or "" while it can: still pending and unexpired.
func (h *DoctorHandlers) subscriptionRequestStuck(ctx context.Context, id string, now time.Time) string {
	if h.companionSubRequests == nil || id == "" {
		return ""
	}
	r, err := h.companionSubRequests.GetRequest(ctx, id)
	if err != nil {
		return fmt.Sprintf("%s could not be read (%v)", id, err)
	}
	if r.Status == persistence.ApprovalPending && !r.ExpiresAt.Before(now) {
		return ""
	}
	if r.Status == persistence.ApprovalPending {
		return fmt.Sprintf("%s expired at %s", id, r.ExpiresAt.UTC().Format(time.RFC3339))
	}
	return fmt.Sprintf("%s ended %s", id, r.Status)
}
