package service

// GitHub #1115 stage 3: a subscription's target is approved on the paired
// phone through the real approver-device service and agent admin effect
// (event-subscriptions design, amendment 2026-12-16, section D). Found at:
// design review (ab2f B2); tested at integration: the real container, the
// real approval request, its real decision.

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"vornik.io/vornik/internal/companionsub"
	"vornik.io/vornik/internal/persistence"
)

func subscriptionFixture(t *testing.T) (*agentAdminFixture, *companionsub.Service) {
	t.Helper()
	f := newAgentAdminFixture(t)
	f.key.ProjectID = "hermes--home"
	subs := f.c.companionSubscriptions()
	if subs == nil {
		t.Fatal("subscriptions are not wired in the fixture container")
	}
	return f, subs
}

func (f *agentAdminFixture) decideRequest(id string, approve bool) {
	f.t.Helper()
	req, err := f.c.repos.ApproverDevices.GetRequest(context.Background(), id)
	if err != nil {
		f.t.Fatal(err)
	}
	if err := f.c.approverDeviceService().Decide(context.Background(), f.device, id, req.RenderedSHA256, approve); err != nil {
		f.t.Fatalf("decide %s: %v", id, err)
	}
}

func TestCompanionSubscriptions1115_PhoneApprovalActivates(t *testing.T) {
	f, subs := subscriptionFixture(t)
	ctx := context.Background()
	res, err := subs.Subscribe(ctx, f.key, companionsub.Input{URL: "https://hooks.example/ha", Credential: "HA_HOOK", Kinds: []string{"approval"}})
	if err != nil || res.Effect != companionsub.EffectAwaiting || !strings.Contains(res.ApprovalURL, "/ui/approve/"+res.RequestID) {
		t.Fatalf("subscribe = %+v, %v", res, err)
	}
	req, err := f.c.repos.ApproverDevices.GetRequest(ctx, res.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	// What the phone shows and hashes names the target and the credential.
	if req.Kind != persistence.ApprovalKindWideningChange || req.Namespace != "hermes" ||
		!strings.Contains(req.Sentence, "https://hooks.example/ha") || !strings.Contains(req.Sentence, "HA_HOOK") ||
		!strings.Contains(string(req.Rendered), "secret://hermes/HA_HOOK") {
		t.Fatalf("request = %+v (%s)", req, req.Rendered)
	}
	if d := f.c.approverDeviceService().Describe(*req); d == nil || d.Summary == "" {
		t.Fatal("the request has no plain description for the approval page")
	}
	f.decideRequest(res.RequestID, true)
	row, err := f.c.repos.CompanionSubscriptions.GetByKey(ctx, f.key.ID)
	if err != nil || row.State != persistence.CompanionSubscriptionActive {
		t.Fatalf("after approval: %+v, %v", row, err)
	}

	// A new URL while active: the old keeps receiving; rejection keeps it.
	next, err := subs.Subscribe(ctx, f.key, companionsub.Input{URL: "https://hooks.example/other", Credential: "HA_HOOK", Kinds: []string{"approval"}})
	if err != nil || next.Effect != companionsub.EffectAwaiting {
		t.Fatalf("subscribe a new URL = %+v, %v", next, err)
	}
	f.decideRequest(next.RequestID, false)
	row, err = f.c.repos.CompanionSubscriptions.GetByKey(ctx, f.key.ID)
	if err != nil || row.State != persistence.CompanionSubscriptionActive || row.URL != "https://hooks.example/ha" || row.PendingURL != "" {
		t.Fatalf("after rejecting the new URL: %+v, %v", row, err)
	}

	// list_my_setup shows it, never a token.
	view, err := f.svc.ListSetup(ctx, f.key)
	if err != nil || view.Subscription == nil || view.Subscription.Credential != "HA_HOOK" {
		t.Fatalf("list_my_setup subscription = %+v, %v", view.Subscription, err)
	}
	raw, _ := json.Marshal(view.Subscription)
	if strings.Contains(string(raw), "secret://") {
		t.Fatalf("list_my_setup shows the reference: %s", raw)
	}
}

func TestCompanionSubscriptions1115_FirstRequestRejectedOrExpiredDeletes(t *testing.T) {
	f, subs := subscriptionFixture(t)
	ctx := context.Background()
	res, err := subs.Subscribe(ctx, f.key, companionsub.Input{URL: "https://hooks.example/a", Kinds: []string{"run"}})
	if err != nil {
		t.Fatal(err)
	}
	f.decideRequest(res.RequestID, false)
	if _, err := f.c.repos.CompanionSubscriptions.GetByKey(ctx, f.key.ID); !errors.Is(err, persistence.ErrNotFound) {
		t.Fatalf("a rejected first request left its row (err %v)", err)
	}

	res, err = subs.Subscribe(ctx, f.key, companionsub.Input{URL: "https://hooks.example/b", Kinds: []string{"run"}})
	if err != nil {
		t.Fatal(err)
	}
	req, err := f.c.repos.ApproverDevices.GetRequest(ctx, res.RequestID)
	if err != nil {
		t.Fatal(err)
	}
	// Expiry reaches the same terminal observer the device service's tick
	// calls for every expired row.
	f.svc.subscriptionRequestEnded(ctx, *req, persistence.ApprovalExpired)
	if _, err := f.c.repos.CompanionSubscriptions.GetByKey(ctx, f.key.ID); !errors.Is(err, persistence.ErrNotFound) {
		t.Fatalf("an expired first request left its row (err %v)", err)
	}
}

// A later subscribe withdraws the superseded request on the phone.
func TestCompanionSubscriptions1115_SupersededRequestWithdrawn(t *testing.T) {
	f, subs := subscriptionFixture(t)
	ctx := context.Background()
	first, err := subs.Subscribe(ctx, f.key, companionsub.Input{URL: "https://hooks.example/a", Kinds: []string{"run"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := subs.Subscribe(ctx, f.key, companionsub.Input{URL: "https://hooks.example/b", Kinds: []string{"run"}}); err != nil {
		t.Fatal(err)
	}
	req, err := f.c.repos.ApproverDevices.GetRequest(ctx, first.RequestID)
	if err != nil || req.Status != persistence.ApprovalWithdrawn {
		t.Fatalf("superseded request = %+v, %v", req, err)
	}
	if row, err := f.c.repos.CompanionSubscriptions.GetByKey(ctx, f.key.ID); err != nil || row.URL != "https://hooks.example/b" {
		t.Fatalf("row after the withdrawal = %+v, %v", row, err)
	}
}
