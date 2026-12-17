package repotest

import (
	"context"
	"database/sql"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// ApprovalEventSitesHarness is one driver's view for the stage-2a write
// sites of companion events (GitHub #1115; event-subscriptions design,
// amendment 2026-12-16, section C items 1, 5 and 6): the repositories whose
// state changes write an approval, credential or connection event in their
// own transaction.
type ApprovalEventSitesHarness struct {
	DB          *sql.DB
	Events      persistence.CompanionEventRepository
	Approvals   persistence.ApproverDeviceRepository
	Secrets     persistence.AgentSecretRepository
	Transitions persistence.AccountTransitionRepository
	Tokens      persistence.MCPOAuthTokenRepository
}

// RunApprovalEventSitesSuite checks that each state change writes exactly
// one event with the right kind, state, subject and namespace or project, and
// that a change that does not happen writes none (design section I,
// "Repository contract"). Assertions read only the subjects this suite
// created: an integration database is shared.
func RunApprovalEventSitesSuite(t *testing.T, h ApprovalEventSitesHarness) {
	t.Run("Decide_writes_approved_or_rejected", func(t *testing.T) { siteDecide(t, h) })
	t.Run("Decide_that_misses_its_guard_writes_none", func(t *testing.T) { siteDecideMiss(t, h) })
	t.Run("Effect_writes_applied_or_apply_failed_once", func(t *testing.T) { siteApplied(t, h) })
	t.Run("Withdraw_writes_withdrawn_once", func(t *testing.T) { siteWithdraw(t, h) })
	t.Run("Expiry_writes_one_event_per_expired_row", func(t *testing.T) { siteExpire(t, h) })
	t.Run("Request_outside_an_agent_namespace_writes_none", func(t *testing.T) { siteNoNamespace(t, h) })
	t.Run("Credential_publication_writes_set", func(t *testing.T) { siteCredentialSet(t, h) })
	t.Run("Secret_deletion_writes_deleted_once", func(t *testing.T) { siteSecretDeleted(t, h) })
	t.Run("Needs_reconnect_and_reconnect_write_connection_events", func(t *testing.T) { siteNeedsReconnect(t, h) })
}

var siteNSCounter uint64

// siteNamespace is a fresh agent namespace (agentns: ^[a-z][a-z0-9]{1,15}$).
func siteNamespace() string {
	n := atomic.AddUint64(&siteNSCounter, 1)
	return fmt.Sprintf("ev%07d%03d", time.Now().UnixNano()%10000000, n%1000)
}

func (h ApprovalEventSitesHarness) events() companionEventsHarness {
	return companionEventsHarness{DB: h.DB, Events: h.Events}
}

// siteRequest files a pending widening_change request in ns.
func siteRequest(t *testing.T, h ApprovalEventSitesHarness, ns string, expires time.Time) persistence.AgentApprovalRequestRow {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Second)
	r := persistence.AgentApprovalRequestRow{ID: uniqueID("apr"), Namespace: ns, Kind: persistence.ApprovalKindWideningChange,
		Sentence: "s", Rendered: []byte(`{"kind":"widening_change"}`), RenderedSHA256: "sha", Status: persistence.ApprovalPending,
		CreatedAt: now.Add(-2 * time.Hour), ExpiresAt: expires}
	if err := h.Approvals.CreateRequest(context.Background(), r); err != nil {
		t.Fatalf("CreateRequest: %v", err)
	}
	return r
}

// wantApprovalEvents asserts the events read after start for subject are exactly
// states, in order, each of kind with the namespace and project given.
func wantApprovalEvents(t *testing.T, h ApprovalEventSitesHarness, start int64, subject, kind, ns, project string, states ...string) {
	t.Helper()
	got := eventsAfter(t, h.events(), start, subject)
	if len(got) != len(states) {
		t.Fatalf("%s: %d events %+v, want %d %v", subject, len(got), got, len(states), states)
	}
	for i, ev := range got {
		if ev.Kind != kind || ev.State != states[i] || ev.Namespace != ns || ev.ProjectID != project {
			t.Errorf("%s event %d = %+v, want kind %s state %s namespace %q project %q", subject, i, ev, kind, states[i], ns, project)
		}
	}
}

func siteDecide(t *testing.T, h ApprovalEventSitesHarness) {
	ctx, ns := context.Background(), siteNamespace()
	now := time.Now().UTC()
	start := newestID(t, h.events())
	a := siteRequest(t, h, ns, now.Add(time.Hour))
	r := siteRequest(t, h, ns, now.Add(time.Hour))
	c := siteRequest(t, h, ns, now.Add(time.Hour))
	if err := h.Approvals.Decide(ctx, a.ID, "sha", "dev_1", true, now); err != nil {
		t.Fatalf("Decide approve: %v", err)
	}
	if err := h.Approvals.Decide(ctx, r.ID, "sha", "dev_1", false, now); err != nil {
		t.Fatalf("Decide reject: %v", err)
	}
	if err := h.Approvals.DecideWithChoice(ctx, c.ID, "sha", "dev_1", true, "once", now); err != nil {
		t.Fatalf("DecideWithChoice: %v", err)
	}
	wantApprovalEvents(t, h, start, a.ID, "approval", ns, "", "approved")
	wantApprovalEvents(t, h, start, r.ID, "approval", ns, "", "rejected")
	wantApprovalEvents(t, h, start, c.ID, "approval", ns, "", "approved")
}

func siteDecideMiss(t *testing.T, h ApprovalEventSitesHarness) {
	ctx, ns := context.Background(), siteNamespace()
	now := time.Now().UTC()
	start := newestID(t, h.events())
	wrongSHA := siteRequest(t, h, ns, now.Add(time.Hour))
	expired := siteRequest(t, h, ns, now.Add(-time.Minute))
	twice := siteRequest(t, h, ns, now.Add(time.Hour))
	if err := h.Approvals.Decide(ctx, wrongSHA.ID, "other-sha", "dev_1", true, now); err == nil {
		t.Fatal("a decision on another rendering transitioned")
	}
	if err := h.Approvals.Decide(ctx, expired.ID, "sha", "dev_1", true, now); err == nil {
		t.Fatal("a decision after expiry transitioned")
	}
	if err := h.Approvals.Decide(ctx, twice.ID, "sha", "dev_1", false, now); err != nil {
		t.Fatalf("first decision: %v", err)
	}
	if err := h.Approvals.Decide(ctx, twice.ID, "sha", "dev_2", true, now); err == nil {
		t.Fatal("a second decision transitioned")
	}
	wantApprovalEvents(t, h, start, wrongSHA.ID, "approval", ns, "")
	wantApprovalEvents(t, h, start, expired.ID, "approval", ns, "")
	wantApprovalEvents(t, h, start, twice.ID, "approval", ns, "", "rejected")
}

func siteApplied(t *testing.T, h ApprovalEventSitesHarness) {
	ctx, ns := context.Background(), siteNamespace()
	now := time.Now().UTC()
	start := newestID(t, h.events())
	ok := siteRequest(t, h, ns, now.Add(time.Hour))
	bad := siteRequest(t, h, ns, now.Add(time.Hour))
	for _, id := range []string{ok.ID, bad.ID} {
		if err := h.Approvals.Decide(ctx, id, "sha", "dev_1", true, now); err != nil {
			t.Fatalf("Decide: %v", err)
		}
	}
	if err := h.Approvals.MarkApplied(ctx, ok.ID, now); err != nil {
		t.Fatalf("MarkApplied: %v", err)
	}
	if err := h.Approvals.MarkApplied(ctx, ok.ID, now); err != nil {
		t.Fatalf("MarkApplied again: %v", err)
	}
	if err := h.Approvals.MarkApplyFailed(ctx, bad.ID, "the provider refused", now); err != nil {
		t.Fatalf("MarkApplyFailed: %v", err)
	}
	if err := h.Approvals.MarkApplyFailed(ctx, bad.ID, "again", now); err != nil {
		t.Fatalf("MarkApplyFailed again: %v", err)
	}
	wantApprovalEvents(t, h, start, ok.ID, "approval", ns, "", "approved", "applied")
	wantApprovalEvents(t, h, start, bad.ID, "approval", ns, "", "approved", "apply_failed")
}

func siteWithdraw(t *testing.T, h ApprovalEventSitesHarness) {
	ctx, ns := context.Background(), siteNamespace()
	now := time.Now().UTC()
	start := newestID(t, h.events())
	r := siteRequest(t, h, ns, now.Add(time.Hour))
	if err := h.Approvals.WithdrawRequest(ctx, r.ID, "system:agent-admin-cover", "The change was replaced.", now); err != nil {
		t.Fatalf("WithdrawRequest: %v", err)
	}
	if err := h.Approvals.WithdrawRequest(ctx, r.ID, "system:agent-admin-cover", "The change was replaced.", now); err == nil {
		t.Fatal("a second withdrawal transitioned")
	}
	wantApprovalEvents(t, h, start, r.ID, "approval", ns, "", "withdrawn")
}

func siteExpire(t *testing.T, h ApprovalEventSitesHarness) {
	ctx, ns := context.Background(), siteNamespace()
	now := time.Now().UTC()
	start := newestID(t, h.events())
	due1 := siteRequest(t, h, ns, now.Add(-time.Minute))
	due2 := siteRequest(t, h, ns, now.Add(-time.Second))
	live := siteRequest(t, h, ns, now.Add(time.Hour))
	expired, err := h.Approvals.ExpirePendingRows(ctx, now)
	if err != nil {
		t.Fatalf("ExpirePendingRows: %v", err)
	}
	seen := map[string]bool{}
	for _, r := range expired {
		seen[r.ID] = true
	}
	if !seen[due1.ID] || !seen[due2.ID] || seen[live.ID] {
		t.Fatalf("expired %v, want both due rows and not the live one", seen)
	}
	if again, err := h.Approvals.ExpirePendingRows(ctx, now); err != nil {
		t.Fatalf("second pass: %v", err)
	} else {
		for _, r := range again {
			if r.ID == due1.ID || r.ID == due2.ID {
				t.Fatalf("row %s expired twice", r.ID)
			}
		}
	}
	wantApprovalEvents(t, h, start, due1.ID, "approval", ns, "", "expired")
	wantApprovalEvents(t, h, start, due2.ID, "approval", ns, "", "expired")
	wantApprovalEvents(t, h, start, live.ID, "approval", ns, "")
}

// An event no key could see is not written: approval events are visible by
// namespace only (design section E), and a device enrollment has none.
func siteNoNamespace(t *testing.T, h ApprovalEventSitesHarness) {
	ctx := context.Background()
	now := time.Now().UTC()
	start := newestID(t, h.events())
	r := siteRequest(t, h, "", now.Add(time.Hour))
	if err := h.Approvals.Decide(ctx, r.ID, "sha", "dev_1", true, now); err != nil {
		t.Fatalf("Decide: %v", err)
	}
	wantApprovalEvents(t, h, start, r.ID, "approval", "", "")
}

func siteSecret(ns, name string) persistence.AgentSecretRow {
	now := time.Now().UTC().Truncate(time.Second)
	return persistence.AgentSecretRow{Namespace: ns, Name: name, Kind: "secret", Ciphertext: []byte{1, 2, 3},
		Nonce: []byte{4, 5, 6}, CreatedByDevice: "dev_1", CreatedAt: now, UpdatedAt: now}
}

func siteCredentialSet(t *testing.T, h ApprovalEventSitesHarness) {
	ctx, ns := context.Background(), siteNamespace()
	start := newestID(t, h.events())
	name := fmt.Sprintf("API_KEY_%d", atomic.AddUint64(&siteNSCounter, 1))
	ticket, err := h.Transitions.Begin(ctx, persistence.AccountNamespaceScope(ns), uniqueID("owner"), "static-credential", time.Now().UTC())
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	row := siteSecret(ns, name)
	if err := h.Transitions.Finish(ctx, ticket, persistence.AccountPublication{Secret: &row}); err != nil {
		t.Fatalf("Finish: %v", err)
	}
	wantApprovalEvents(t, h, start, name, "credential", ns, "", "set")

	// A publication that fails its ticket check writes neither the secret
	// nor its event.
	other := fmt.Sprintf("API_KEY_%d", atomic.AddUint64(&siteNSCounter, 1))
	row2 := siteSecret(ns, other)
	if err := h.Transitions.Finish(ctx, ticket, persistence.AccountPublication{Secret: &row2}); err == nil {
		t.Fatal("a finished ticket published again")
	}
	wantApprovalEvents(t, h, start, other, "credential", ns, "")
}

func siteSecretDeleted(t *testing.T, h ApprovalEventSitesHarness) {
	ctx, ns := context.Background(), siteNamespace()
	start := newestID(t, h.events())
	name := fmt.Sprintf("API_KEY_%d", atomic.AddUint64(&siteNSCounter, 1))
	if err := h.Secrets.Upsert(ctx, siteSecret(ns, name)); err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	if err := h.Secrets.Delete(ctx, ns, name); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if err := h.Secrets.Delete(ctx, ns, name); err != nil {
		t.Fatalf("Delete of a missing secret: %v", err)
	}
	// A plain Upsert is not a credential entry; only the entry's publication
	// writes set (siteCredentialSet).
	wantApprovalEvents(t, h, start, name, "credential", ns, "", "deleted")

	// The operator's reserved namespace is no agent's: no event.
	op := fmt.Sprintf("OP_KEY_%d", atomic.AddUint64(&siteNSCounter, 1))
	if err := h.Secrets.Upsert(ctx, siteSecret("_operator_credentials", op)); err != nil {
		t.Fatalf("Upsert operator: %v", err)
	}
	if err := h.Secrets.Delete(ctx, "_operator_credentials", op); err != nil {
		t.Fatalf("Delete operator: %v", err)
	}
	wantApprovalEvents(t, h, start, op, "credential", "_operator_credentials", "")
}

func siteNeedsReconnect(t *testing.T, h ApprovalEventSitesHarness) {
	ctx := context.Background()
	start := newestID(t, h.events())
	project, server := uniqueID("proj"), uniqueID("srv")
	healthy, other := uniqueID("srv"), uniqueID("srv")
	for _, s := range []string{server, healthy} {
		if err := h.Tokens.Upsert(ctx, &persistence.MCPOAuthToken{ProjectID: project, ServerName: s, AccessToken: "at", ConnectedBy: "op"}); err != nil {
			t.Fatalf("Upsert: %v", err)
		}
	}
	if err := h.Tokens.MarkNeedsReconnect(ctx, project, server, ""); err != nil {
		t.Fatalf("MarkNeedsReconnect: %v", err)
	}
	if err := h.Tokens.MarkNeedsReconnect(ctx, project, server, ""); err != nil {
		t.Fatalf("MarkNeedsReconnect again: %v", err)
	}
	// No token: nothing transitions.
	if err := h.Tokens.MarkNeedsReconnect(ctx, project, other, ""); err != nil {
		t.Fatalf("MarkNeedsReconnect without a token: %v", err)
	}
	// A reconnect (a fresh grant over the flagged row) is a recovery.
	if err := h.Tokens.Upsert(ctx, &persistence.MCPOAuthToken{ProjectID: project, ServerName: server, AccessToken: "at2", ConnectedBy: "op"}); err != nil {
		t.Fatalf("reconnect Upsert: %v", err)
	}
	// Re-storing a healthy grant is no recovery.
	if err := h.Tokens.Upsert(ctx, &persistence.MCPOAuthToken{ProjectID: project, ServerName: healthy, AccessToken: "at3", ConnectedBy: "op"}); err != nil {
		t.Fatalf("healthy Upsert: %v", err)
	}
	wantApprovalEvents(t, h, start, server, "connection", "", project, "needs_reconnect", "ok")
	wantApprovalEvents(t, h, start, healthy, "connection", "", project)
	wantApprovalEvents(t, h, start, other, "connection", "", project)
}
