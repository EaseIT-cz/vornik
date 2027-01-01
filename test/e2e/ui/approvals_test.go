//go:build e2e_ui

package ui

import (
	"context"
	"fmt"
	"net/url"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/test/e2e/testbed"
)

// One held change is approved, one is refused, and each has its own end.
func TestApprovalsHeldChange(t *testing.T) {
	b := journey(t, testbed.Administrator, desktop)
	for _, c := range []struct{ title, action, want string }{
		{"Buy more tokens for the shop", "approve", "APPROVED"},
		{"Switch the shop's lights off", "reject", "REJECTED"},
	} {
		id := b.w.Propose(t, c.title)
		b.visit("/ui/admin/control-plane?section=proposals&proposal=" + url.QueryEscape(id))
		b.sees(c.title)
		b.click(fmt.Sprintf(`//form[input[@name="action" and @value=%q]]//button`, c.action))
		testbed.Until(t, c.title+" to be "+c.want, 30*time.Second, func() string {
			var got string
			err := b.w.DB(t).QueryRow("SELECT status FROM control_plane_proposals WHERE id = ?", id).Scan(&got)
			if err == nil && got == c.want {
				return ""
			}
			return fmt.Sprint(got, err)
		})
		b.settle()
	}
}

// A change that made results worse and was rolled back: its row says so, opens
// on its own page, and can be dismissed there. Incident 2026-12-26 (#1491): the
// row sent the operator to a page it did not link, and stayed for ever.
func TestApprovalsRegressedChange(t *testing.T) {
	b := journey(t, testbed.Administrator, phone)
	const title = "A smaller prompt for the shop's writer"
	const reason = "A1 quality regressed: post 0.300 < baseline 0.900"
	id := b.w.Propose(t, title)
	// What the canary guard leaves behind, through the daemon's own store.
	ctx, now := context.Background(), time.Now().UTC()
	ledger, canaries := sqlite.NewProposalRepository(b.w.DB(t)), sqlite.NewCostTuningCanaryRepository(b.w.DB(t))
	for _, step := range []func() error{
		func() error { return ledger.SetStatus(ctx, id, persistence.ProposalStatusApproved, "somebody") },
		func() error { return ledger.MarkApplied(ctx, id, "somebody", "before") },
		func() error {
			return canaries.Open(ctx, &persistence.CostTuningCanary{ProposalID: id, SwarmID: "shop", Role: "writer", Knob: "K",
				AppliedAt: now, BaselineStart: now, WindowUntil: now, Status: persistence.CanaryStatusOpen})
		},
		func() error { return ledger.MarkRolledBack(ctx, id) },
		func() error { return canaries.Finalize(ctx, id, persistence.CanaryStatusRegressed, reason, now) },
		func() error { return ledger.MarkRegressed(ctx, id, reason) },
	} {
		if err := step(); err != nil {
			t.Fatal(err)
		}
	}

	list := "/ui/admin/control-plane?section=proposals&status=REGRESSED"
	b.visit(list)
	b.click(`//details[@data-proposal-row]/summary`)
	b.sees("Vornik rolled it back on")
	b.sees(reason)
	for _, f := range b.phoneFaults(list) {
		t.Error(f)
	}
	b.click(`//details[@data-proposal-row]//a[contains(., "View details")]`)
	b.settle()
	b.sees("Showing one proposal")
	for _, f := range b.phoneFaults("the proposal's page") {
		t.Error(f)
	}
	b.click(`//form[input[@name="action" and @value="dismiss"]]//button`)
	b.sees("Dismissed.")
	b.sees(reason)
	if p, err := ledger.GetByID(ctx, id); err != nil || p.Status != persistence.ProposalStatusRolledBack {
		t.Errorf("after Dismiss: %+v, %v", p, err)
	}
}
