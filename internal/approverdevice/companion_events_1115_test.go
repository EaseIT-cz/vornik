package approverdevice

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
)

// GitHub #1115 stage 2a (event-subscriptions design, amendment 2026-12-16,
// section C.1): every approval transition the service drives writes one
// approval event, with the request id as subject and its namespace; a
// decision that misses its guard writes none.

func (f *withdrawFixture) approvalEvents(t *testing.T) []string {
	t.Helper()
	evs, err := sqlite.NewCompanionEventRepository(f.db).ReadAfter(context.Background(), 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, ev := range evs {
		if ev.Kind != "approval" || ev.Namespace != "hermes" || ev.ProjectID != "" {
			t.Fatalf("event %+v: want kind approval, namespace hermes, no project", ev)
		}
		out = append(out, ev.SubjectID+":"+ev.State)
	}
	return out
}

func TestCompanionEvents_1115_ServiceTransitions(t *testing.T) {
	f := newWithdrawFixture(t)
	ctx := context.Background()
	f.file(t, "apr_e1", persistence.ApprovalKindWideningChange)
	f.file(t, "apr_e2", persistence.ApprovalKindWideningChange)
	f.file(t, "apr_e3", persistence.ApprovalKindWideningChange)
	f.file(t, "apr_e4", persistence.ApprovalKindWideningChange)

	if err := f.svc.Decide(ctx, f.d, "apr_e1", "h-apr_e1", true); err != nil {
		t.Fatalf("approve: %v", err)
	}
	if err := f.svc.Decide(ctx, f.d, "apr_e2", "h-apr_e2", false); err != nil {
		t.Fatalf("reject: %v", err)
	}
	// A decision on another rendering misses the guard: no event.
	if err := f.svc.Decide(ctx, f.d, "apr_e3", "stale", true); !errors.Is(err, ErrNotDecidable) {
		t.Fatalf("stale decision = %v, want ErrNotDecidable", err)
	}
	if _, err := f.svc.Withdraw(ctx, "apr_e3", wBy, wReason); err != nil {
		t.Fatalf("withdraw: %v", err)
	}
	f.advance(RequestTTL + 1)
	if err := f.svc.Tick(ctx); err != nil {
		t.Fatalf("tick: %v", err)
	}
	got := fmt.Sprint(f.approvalEvents(t))
	want := fmt.Sprint([]string{"apr_e1:approved", "apr_e1:applied", "apr_e2:rejected", "apr_e3:withdrawn", "apr_e4:expired"})
	if got != want {
		t.Fatalf("events %s, want %s", got, want)
	}
}

func TestCompanionEvents_1115_EffectFailureWritesApplyFailed(t *testing.T) {
	f := newWithdrawFixture(t)
	f.svc.RegisterEffect(persistence.ApprovalKindWideningChange, func(context.Context, persistence.AgentApprovalRequestRow) error {
		return fmt.Errorf("%w: refused", ErrPermanent)
	})
	f.file(t, "apr_f1", persistence.ApprovalKindWideningChange)
	if err := f.svc.Decide(context.Background(), f.d, "apr_f1", "h-apr_f1", true); err == nil {
		t.Fatal("a failed effect answered no error")
	}
	got := fmt.Sprint(f.approvalEvents(t))
	if want := fmt.Sprint([]string{"apr_f1:approved", "apr_f1:apply_failed"}); got != want {
		t.Fatalf("events %s, want %s", got, want)
	}
}
