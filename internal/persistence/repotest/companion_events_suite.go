package repotest

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// companionEventsHarness is the companion event-subscription suite's (GitHub
// #1115) view of one driver.
type companionEventsHarness struct {
	DB     *sql.DB
	Events persistence.CompanionEventRepository
	Subs   persistence.CompanionSubscriptionRepository
	Keys   persistence.APIKeyRepository
}

// RunCompanionEventsSuite is the stage-1 contract of the event table and the
// subscription rows on both drivers (event-subscriptions design, amendment
// 2026-12-16, sections B and D; tests of section I). Assertions read only the
// rows this suite wrote: an integration database is shared. keys is the
// driver's api_keys repository: revoking or deleting a key must delete its
// subscription.
func RunCompanionEventsSuite(t *testing.T, db *sql.DB, events persistence.CompanionEventRepository,
	subs persistence.CompanionSubscriptionRepository, keys persistence.APIKeyRepository) {
	h := companionEventsHarness{DB: db, Events: events, Subs: subs, Keys: keys}
	t.Run("Record_then_ReadAfter_in_id_order", func(t *testing.T) { eventsReadInOrder(t, h) })
	t.Run("Record_joins_the_callers_transaction", func(t *testing.T) { eventsJoinTx(t, h) })
	t.Run("Rolled_back_writer_leaves_a_hole_the_reader_passes", func(t *testing.T) { eventsRolledBackHole(t, h) })
	t.Run("One_dedupe_key_writes_one_row", func(t *testing.T) { eventsDedupe(t, h) })
	t.Run("Subscription_steps_are_compare_and_set", func(t *testing.T) { subscriptionSteps(t, h) })
	t.Run("Pending_url_is_promoted_or_cleared_by_its_request", func(t *testing.T) { subscriptionPendingURL(t, h) })
	t.Run("Revoking_or_deleting_a_key_deletes_its_subscription", func(t *testing.T) { subscriptionGoesWithKey(t, h) })
	t.Run("Kinds_and_a_held_url_change_nothing_else", func(t *testing.T) { subscriptionKindsAndHold(t, h) })
	t.Run("Rotating_a_key_carries_its_subscription", func(t *testing.T) { subscriptionCarriedByRotation(t, h) })
	t.Run("A_request_finds_the_row_waiting_on_it_1150", func(t *testing.T) { subscriptionByRequest(t, h) })
	t.Run("RetentionFloor_is_the_highest_id_deleted_1665", func(t *testing.T) { eventsRetentionFloor(t, h) })
	t.Run("A_malformed_row_is_skipped_not_fatal_1150", func(t *testing.T) { subscriptionMalformedSkipped(t, h) })
}

// eventsAfter reads every event after cursor whose subject is in subjects.
func eventsAfter(t *testing.T, h companionEventsHarness, cursor int64, subjects ...string) []persistence.CompanionEvent {
	t.Helper()
	want := map[string]bool{}
	for _, s := range subjects {
		want[s] = true
	}
	var out []persistence.CompanionEvent
	for {
		page, err := h.Events.ReadAfter(context.Background(), cursor, 50)
		if err != nil {
			t.Fatalf("ReadAfter: %v", err)
		}
		if len(page) == 0 {
			return out
		}
		for _, ev := range page {
			if ev.ID <= cursor {
				t.Fatalf("ReadAfter(%d) returned id %d, not after the cursor or not in id order", cursor, ev.ID)
			}
			cursor = ev.ID
			if want[ev.SubjectID] {
				out = append(out, ev)
			}
		}
	}
}

// eventsRetentionFloor (GitHub #1665): a subscriber behind the floor is told it
// missed events, so the reader must see what the pruner wrote. The row is put
// back: the integration database is shared.
func eventsRetentionFloor(t *testing.T, h companionEventsHarness) {
	ctx := context.Background()
	floor := func() int64 {
		t.Helper()
		got, err := h.Events.RetentionFloor(ctx)
		if err != nil {
			t.Fatalf("RetentionFloor: %v", err)
		}
		return got
	}
	set := func(v int64) {
		if _, err := h.DB.ExecContext(ctx, `INSERT INTO companion_events_floor (id, retention_floor) VALUES (1, $1)
			ON CONFLICT (id) DO UPDATE SET retention_floor = excluded.retention_floor`, v); err != nil {
			t.Fatal(err)
		}
	}
	before := floor()
	t.Cleanup(func() { set(before) })
	set(before + 41)
	if got := floor(); got != before+41 {
		t.Errorf("RetentionFloor = %d, want %d", got, before+41)
	}
	if _, err := h.DB.ExecContext(ctx, `DELETE FROM companion_events_floor`); err != nil {
		t.Fatal(err)
	}
	if got := floor(); got != 0 {
		t.Errorf("RetentionFloor before any deletion = %d, want 0", got)
	}
}

func newestID(t *testing.T, h companionEventsHarness) int64 {
	t.Helper()
	id, err := h.Events.NewestID(context.Background())
	if err != nil {
		t.Fatalf("NewestID: %v", err)
	}
	return id
}

func recordEvent(t *testing.T, h companionEventsHarness, q persistence.DBTX, ev persistence.CompanionEvent) int64 {
	t.Helper()
	id, inserted, err := h.Events.Record(context.Background(), q, ev)
	if err != nil || !inserted || id <= 0 {
		t.Fatalf("Record(%+v) = %d, %v, %v", ev, id, inserted, err)
	}
	return id
}

func eventsReadInOrder(t *testing.T, h companionEventsHarness) {
	start := newestID(t, h)
	a, b, c := uniqueID("apr"), uniqueID("task"), uniqueID("cred")
	ida := recordEvent(t, h, nil, persistence.CompanionEvent{Kind: "approval", SubjectID: a, State: "approved", Namespace: "ns-a"})
	idb := recordEvent(t, h, nil, persistence.CompanionEvent{Kind: "run", SubjectID: b, State: "completed", ProjectID: "proj-a"})
	idc := recordEvent(t, h, nil, persistence.CompanionEvent{Kind: "credential", SubjectID: c, State: "set", Namespace: "ns-a"})
	if ida >= idb || idb >= idc {
		t.Fatalf("ids %d, %d, %d are not in write order", ida, idb, idc)
	}
	got := eventsAfter(t, h, start, a, b, c)
	if len(got) != 3 || got[0].SubjectID != a || got[1].SubjectID != b || got[2].SubjectID != c {
		t.Fatalf("read %+v, want a, b, c in order", got)
	}
	if got[0].Namespace != "ns-a" || got[0].ProjectID != "" || got[1].ProjectID != "proj-a" || got[1].Namespace != "" {
		t.Errorf("project and namespace did not round-trip: %+v", got[:2])
	}
	if got[1].Kind != "run" || got[1].State != "completed" || got[1].CreatedAt.IsZero() {
		t.Errorf("row = %+v", got[1])
	}
	if n := newestID(t, h); n < idc {
		t.Errorf("NewestID = %d, below the last written %d", n, idc)
	}
	if _, _, err := h.Events.Record(context.Background(), nil,
		persistence.CompanionEvent{Kind: "gap", SubjectID: uniqueID("x"), State: "events_lost"}); err == nil {
		t.Error("the schema accepted a kind outside the six")
	}
}

// The event commits or rolls back with the caller's change (section C).
func eventsJoinTx(t *testing.T, h companionEventsHarness) {
	ctx := context.Background()
	start := newestID(t, h)
	subject := uniqueID("act")
	tx, err := h.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	recordEvent(t, h, tx, persistence.CompanionEvent{Kind: "action", SubjectID: subject, State: "pending_approval", ProjectID: "p"})
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}
	if got := eventsAfter(t, h, start, subject); len(got) != 1 {
		t.Fatalf("committed event read %d times, want 1", len(got))
	}
}

// A writer that rolls back leaves an id nobody commits; the reader passes it
// and reads the next committed event (section B).
func eventsRolledBackHole(t *testing.T, h companionEventsHarness) {
	ctx := context.Background()
	start := newestID(t, h)
	lost, next := uniqueID("rolled"), uniqueID("next")
	tx, err := h.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	recordEvent(t, h, tx, persistence.CompanionEvent{Kind: "inbox", SubjectID: lost, State: "run_failed", ProjectID: "p"})
	if err := tx.Rollback(); err != nil {
		t.Fatalf("rollback: %v", err)
	}
	recordEvent(t, h, nil, persistence.CompanionEvent{Kind: "inbox", SubjectID: next, State: "run_failed", ProjectID: "p"})
	got := eventsAfter(t, h, start, lost, next)
	if len(got) != 1 || got[0].SubjectID != next {
		t.Fatalf("read %+v, want only the committed event", got)
	}
}

// Two writers of one budget_near_cap (one per project per UTC day) write one
// row (section C.4).
func eventsDedupe(t *testing.T, h companionEventsHarness) {
	start := newestID(t, h)
	project := uniqueID("proj")
	key := "budget:" + project + ":2026-12-16"
	ev := persistence.CompanionEvent{Kind: "inbox", SubjectID: project, State: "budget_near_cap", ProjectID: project, DedupeKey: key}
	recordEvent(t, h, nil, ev)
	id, inserted, err := h.Events.Record(context.Background(), nil, ev)
	if err != nil || inserted || id != 0 {
		t.Fatalf("second Record with one dedupe_key = %d, %v, %v; want 0, false, nil", id, inserted, err)
	}
	if got := eventsAfter(t, h, start, project); len(got) != 1 || got[0].DedupeKey != key {
		t.Fatalf("read %+v, want one row with the key", got)
	}
}

func seedKey(t *testing.T, h companionEventsHarness, name string) string {
	t.Helper()
	id := uniqueID("akey")
	wantOK(t, "Create key", h.Keys.Create(context.Background(), &persistence.APIKey{ID: id, ProjectID: "proj-sub",
		Name: name, KeyHash: uniqueID("hash"), KeyPrefix: "sk-vornik-xx", CreatedAt: time.Now().UTC()}))
	return id
}

func getSub(t *testing.T, h companionEventsHarness, key string) *persistence.CompanionSubscription {
	t.Helper()
	s, err := h.Subs.GetByKey(context.Background(), key)
	if err != nil {
		t.Fatalf("GetByKey: %v", err)
	}
	return s
}

func wantHit(t *testing.T, what string, hit bool, err error, want bool) {
	t.Helper()
	if err != nil || hit != want {
		t.Fatalf("%s = %v, %v; want %v", what, hit, err, want)
	}
}

func subscriptionSteps(t *testing.T, h companionEventsHarness) {
	ctx := context.Background()
	key := seedKey(t, h, uniqueID("sub"))
	if _, err := h.Subs.GetByKey(ctx, key); !errors.Is(err, persistence.ErrNotFound) {
		t.Fatalf("GetByKey before subscribe: %v, want ErrNotFound", err)
	}
	wantOK(t, "Upsert", h.Subs.Upsert(ctx, persistence.CompanionSubscription{APIKeyID: key, URL: "https://hooks.example/a",
		TokenFrom: "hook_token", Kinds: []string{"approval", "run"}, State: persistence.CompanionSubscriptionPendingApproval,
		ApprovalRequestID: "apr-1"}))
	s := getSub(t, h, key)
	if s.URL != "https://hooks.example/a" || s.TokenFrom != "hook_token" || len(s.Kinds) != 2 ||
		s.State != "pending_approval" || s.ApprovalRequestID != "apr-1" || s.Cursor != 0 || s.CreatedAt.IsZero() ||
		s.LastDeliveredAt != nil || s.FailingSince != nil {
		t.Fatalf("row = %+v", s)
	}

	hit, err := h.Subs.Activate(ctx, key, "apr-other", 7)
	wantHit(t, "Activate by another request", hit, err, false)
	hit, err = h.Subs.Activate(ctx, key, "apr-1", 7)
	wantHit(t, "Activate", hit, err, true)
	if s = getSub(t, h, key); s.State != "active" || s.Cursor != 7 {
		t.Fatalf("after Activate: %+v", s)
	}
	active, err := h.Subs.ListByState(ctx, persistence.CompanionSubscriptionActive)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, a := range active {
		found = found || a.APIKeyID == key
	}
	if !found {
		t.Error("ListByState(active) misses the activated row")
	}

	at := time.Now().UTC().Truncate(time.Millisecond)
	wantOK(t, "MarkFailing", h.Subs.MarkFailing(ctx, key, at))
	wantOK(t, "MarkFailing again", h.Subs.MarkFailing(ctx, key, at.Add(time.Hour)))
	if s = getSub(t, h, key); s.FailingSince == nil || !s.FailingSince.Equal(at) {
		t.Fatalf("failing_since = %v, want the first failure %v", s.FailingSince, at)
	}
	hit, err = h.Subs.AdvanceCursor(ctx, key, 6, 9, at)
	wantHit(t, "AdvanceCursor from a stale cursor", hit, err, false)
	hit, err = h.Subs.AdvanceCursor(ctx, key, 7, 9, at)
	wantHit(t, "AdvanceCursor", hit, err, true)
	if s = getSub(t, h, key); s.Cursor != 9 || s.FailingSince != nil || s.LastDeliveredAt == nil || !s.LastDeliveredAt.Equal(at) {
		t.Fatalf("after AdvanceCursor: %+v", s)
	}

	hit, err = h.Subs.SetState(ctx, key, "pending_approval", "disabled")
	wantHit(t, "SetState from the wrong state", hit, err, false)
	hit, err = h.Subs.SetState(ctx, key, "active", "disabled")
	wantHit(t, "SetState", hit, err, true)

	// Upsert replaces in place: one row per key, id and created_at kept.
	wantOK(t, "Upsert again", h.Subs.Upsert(ctx, persistence.CompanionSubscription{APIKeyID: key, URL: "https://hooks.example/a",
		Kinds: []string{"inbox"}, Cursor: 9, State: "active"}))
	if s2 := getSub(t, h, key); s2.ID != s.ID || !s2.CreatedAt.Equal(s.CreatedAt) || s2.TokenFrom != "" ||
		len(s2.Kinds) != 1 || s2.Kinds[0] != "inbox" || s2.State != "active" {
		t.Fatalf("after the second Upsert: %+v (first %+v)", s2, s)
	}

	hit, err = h.Subs.DeleteByKey(ctx, key)
	wantHit(t, "DeleteByKey", hit, err, true)
	hit, err = h.Subs.DeleteByKey(ctx, key)
	wantHit(t, "DeleteByKey again", hit, err, false)
}

// A new URL on an active row waits for its own request; the old URL keeps
// receiving (section D's state table).
func subscriptionPendingURL(t *testing.T, h companionEventsHarness) {
	ctx := context.Background()
	key := seedKey(t, h, uniqueID("subp"))
	wantOK(t, "Upsert", h.Subs.Upsert(ctx, persistence.CompanionSubscription{APIKeyID: key, URL: "https://old.example/",
		Kinds: []string{"run"}, Cursor: 4, State: "active", PendingURL: "https://new.example/", PendingApprovalRequestID: "apr-new"}))
	hit, err := h.Subs.PromotePendingURL(ctx, key, "apr-other", "")
	wantHit(t, "PromotePendingURL by another request", hit, err, false)
	hit, err = h.Subs.PromotePendingURL(ctx, key, "apr-new", "secret://ns/HOOK")
	wantHit(t, "PromotePendingURL", hit, err, true)
	if s := getSub(t, h, key); s.URL != "https://new.example/" || s.PendingURL != "" || s.PendingApprovalRequestID != "" ||
		s.Cursor != 4 || s.State != "active" || s.TokenFrom != "secret://ns/HOOK" {
		t.Fatalf("after promote: %+v", s)
	}

	// Stage 3: a disabled row's approved new URL makes it active again, with
	// a fresh failure window.
	failing := time.Now().UTC().Add(-8 * 24 * time.Hour).Truncate(time.Millisecond)
	wantOK(t, "Upsert disabled", h.Subs.Upsert(ctx, persistence.CompanionSubscription{APIKeyID: key, URL: "https://new.example/",
		TokenFrom: "secret://ns/HOOK", Kinds: []string{"run"}, Cursor: 4, State: "disabled", FailingSince: &failing,
		PendingURL: "https://fixed.example/", PendingApprovalRequestID: "apr-fix"}))
	hit, err = h.Subs.PromotePendingURL(ctx, key, "apr-fix", "")
	wantHit(t, "PromotePendingURL on a disabled row", hit, err, true)
	if s := getSub(t, h, key); s.URL != "https://fixed.example/" || s.State != "active" || s.FailingSince != nil ||
		s.TokenFrom != "" || s.Cursor != 4 {
		t.Fatalf("after promote from disabled: %+v", s)
	}

	wantOK(t, "Upsert", h.Subs.Upsert(ctx, persistence.CompanionSubscription{APIKeyID: key, URL: "https://new.example/",
		Kinds: []string{"run"}, Cursor: 4, State: "active", PendingURL: "https://third.example/", PendingApprovalRequestID: "apr-3"}))
	hit, err = h.Subs.ClearPendingURL(ctx, key, "apr-3")
	wantHit(t, "ClearPendingURL", hit, err, true)
	if s := getSub(t, h, key); s.URL != "https://new.example/" || s.PendingURL != "" || s.PendingApprovalRequestID != "" {
		t.Fatalf("after clear: %+v", s)
	}
}

// Revoking or deleting a key deletes its subscription, target and bearer
// with it (section D, "What deletes a subscription"); another key's row stays.
func subscriptionGoesWithKey(t *testing.T, h companionEventsHarness) {
	ctx := context.Background()
	subscribe := func(key string) {
		wantOK(t, "Upsert", h.Subs.Upsert(ctx, persistence.CompanionSubscription{APIKeyID: key, URL: "https://hooks.example/k",
			TokenFrom: "secret://ns/BEARER", Kinds: []string{"approval"}, State: "active"}))
	}
	gone := func(what, key string) {
		t.Helper()
		if _, err := h.Subs.GetByKey(ctx, key); !errors.Is(err, persistence.ErrNotFound) {
			t.Errorf("%s: the key's subscription is still there (err %v)", what, err)
		}
	}
	bystander := seedKey(t, h, uniqueID("bystander"))
	subscribe(bystander)

	revoked := seedKey(t, h, uniqueID("revoked"))
	subscribe(revoked)
	wantOK(t, "Revoke", h.Keys.Revoke(ctx, revoked))
	gone("Revoke", revoked)

	name := uniqueID("agent:task_x")
	byName := seedKey(t, h, name)
	subscribe(byName)
	wantOK(t, "RevokeByName", h.Keys.RevokeByName(ctx, name))
	gone("RevokeByName", byName)

	// A hard delete: an expired key, never revoked, deleted by DeleteRetired.
	expired := uniqueID("akey")
	past := time.Now().UTC().Add(-time.Minute)
	wantOK(t, "Create expired key", h.Keys.Create(ctx, &persistence.APIKey{ID: expired, ProjectID: "proj-sub",
		Name: uniqueID("expired"), KeyHash: uniqueID("hash"), KeyPrefix: "sk-vornik-xx", CreatedAt: past.Add(-time.Hour), ExpiresAt: &past}))
	subscribe(expired)
	wantOK(t, "DeleteRetired", h.Keys.DeleteRetired(ctx, "proj-sub", expired, time.Now().UTC()))
	gone("DeleteRetired", expired)

	if s := getSub(t, h, bystander); s.TokenFrom != "secret://ns/BEARER" {
		t.Errorf("another key's subscription changed: %+v", s)
	}
}

// UpdateKinds touches only kinds; HoldPendingURL only the pending fields, and
// never on a pending_approval row; SetState to active clears failing_since
// (stage 3).
func subscriptionKindsAndHold(t *testing.T, h companionEventsHarness) {
	ctx := context.Background()
	key := seedKey(t, h, uniqueID("subk"))
	failing := time.Now().UTC().Add(-time.Hour).Truncate(time.Millisecond)
	wantOK(t, "Upsert", h.Subs.Upsert(ctx, persistence.CompanionSubscription{APIKeyID: key, URL: "https://a.example/",
		TokenFrom: "secret://ns/T", Kinds: []string{"run"}, Cursor: 12, State: "active", FailingSince: &failing}))
	hit, err := h.Subs.UpdateKinds(ctx, key, []string{"approval", "inbox"})
	wantHit(t, "UpdateKinds", hit, err, true)
	hit, err = h.Subs.HoldPendingURL(ctx, key, "https://b.example/", "apr-b")
	wantHit(t, "HoldPendingURL", hit, err, true)
	s := getSub(t, h, key)
	if len(s.Kinds) != 2 || s.Kinds[0] != "approval" || s.URL != "https://a.example/" || s.TokenFrom != "secret://ns/T" ||
		s.Cursor != 12 || s.State != "active" || s.FailingSince == nil || s.PendingURL != "https://b.example/" ||
		s.PendingApprovalRequestID != "apr-b" {
		t.Fatalf("after UpdateKinds and HoldPendingURL: %+v", s)
	}
	hit, err = h.Subs.SetState(ctx, key, "active", "disabled")
	wantHit(t, "SetState to disabled", hit, err, true)
	if s = getSub(t, h, key); s.FailingSince == nil {
		t.Fatalf("disabling cleared failing_since: %+v", s)
	}
	hit, err = h.Subs.SetState(ctx, key, "disabled", "active")
	wantHit(t, "SetState to active", hit, err, true)
	if s = getSub(t, h, key); s.FailingSince != nil {
		t.Fatalf("re-activating kept failing_since: %+v", s)
	}

	pending := seedKey(t, h, uniqueID("subk"))
	wantOK(t, "Upsert pending", h.Subs.Upsert(ctx, persistence.CompanionSubscription{APIKeyID: pending, URL: "https://p.example/",
		Kinds: []string{"run"}, State: "pending_approval", ApprovalRequestID: "apr-p"}))
	hit, err = h.Subs.HoldPendingURL(ctx, pending, "https://q.example/", "apr-q")
	wantHit(t, "HoldPendingURL on a pending_approval row", hit, err, false)
	hit, err = h.Subs.DeletePending(ctx, pending, "apr-other")
	wantHit(t, "DeletePending by another request", hit, err, false)
	hit, err = h.Subs.DeletePending(ctx, key, "apr-b")
	wantHit(t, "DeletePending on an active row", hit, err, false)
	hit, err = h.Subs.DeletePending(ctx, pending, "apr-p")
	wantHit(t, "DeletePending", hit, err, true)
}

// A key rotation moves the subscription to the new key in the creating
// transaction, so the old key's revoke deletes nothing (operator decision
// 2026-12-16). An agent admin key's rotation revokes the old key in the same
// transaction: one live agent admin key per namespace (migration 210).
func subscriptionCarriedByRotation(t *testing.T, h companionEventsHarness) {
	ctx := context.Background()
	rc, ok := h.Keys.(persistence.APIKeyRotationCreator)
	if !ok {
		t.Fatal("the driver's APIKeyRepository does not implement APIKeyRotationCreator")
	}
	ns := fmt.Sprintf("rot%d", time.Now().UnixNano()%1_000_000_000)
	prior := &persistence.APIKey{ID: uniqueID("akey"), ProjectID: "agent-" + ns + "--home", Name: uniqueID("admin"),
		KeyHash: uniqueID("hash"), KeyPrefix: "sk-vornik-xx", CreatedAt: time.Now().UTC(), ClientKind: "hermes",
		AgentAdmin: true, AgentNamespace: ns}
	wantOK(t, "Create prior", h.Keys.Create(ctx, prior))
	wantOK(t, "Upsert", h.Subs.Upsert(ctx, persistence.CompanionSubscription{APIKeyID: prior.ID, URL: "https://hooks.example/r",
		TokenFrom: "secret://" + ns + "/HOOK", Kinds: []string{"approval"}, Cursor: 3, State: "active"}))
	fresh := prior.RotatedCopy(uniqueID("akey"), uniqueID("hash"), "sk-vornik-yy", "test", time.Now().UTC())
	wantOK(t, "CreateRotated", rc.CreateRotated(ctx, fresh, prior.ID))
	wantOK(t, "Revoke prior", h.Keys.Revoke(ctx, prior.ID))
	s := getSub(t, h, fresh.ID)
	if s.URL != "https://hooks.example/r" || s.Cursor != 3 || s.State != "active" {
		t.Fatalf("carried subscription = %+v", s)
	}
	if _, err := h.Subs.GetByKey(ctx, prior.ID); !errors.Is(err, persistence.ErrNotFound) {
		t.Fatalf("the old key still has a subscription (err %v)", err)
	}
	got, err := h.Keys.GetByID(ctx, prior.ID)
	if err != nil || got.RevokedAt == nil {
		t.Fatalf("prior key = %+v, %v; want revoked", got, err)
	}
}

// GitHub #1150 C1-F4: GetByRequest finds the row by its first request or a
// held URL's request, and ErrNotFound otherwise.
func subscriptionByRequest(t *testing.T, h companionEventsHarness) {
	ctx := context.Background()
	first := seedKey(t, h, uniqueID("subr1"))
	wantOK(t, "Upsert", h.Subs.Upsert(ctx, persistence.CompanionSubscription{APIKeyID: first, URL: "https://a.example/",
		Kinds: []string{"run"}, State: "pending_approval", ApprovalRequestID: "apr-first-1150"}))
	held := seedKey(t, h, uniqueID("subr2"))
	wantOK(t, "Upsert", h.Subs.Upsert(ctx, persistence.CompanionSubscription{APIKeyID: held, URL: "https://a.example/",
		Kinds: []string{"run"}, State: "active"}))
	hit, err := h.Subs.HoldPendingURL(ctx, held, "https://b.example/", "apr-held-1150")
	wantHit(t, "HoldPendingURL", hit, err, true)
	for req, want := range map[string]string{"apr-first-1150": first, "apr-held-1150": held} {
		s, err := h.Subs.GetByRequest(ctx, req)
		if err != nil || s.APIKeyID != want {
			t.Fatalf("GetByRequest(%s) = %+v, %v; want key %s", req, s, err, want)
		}
	}
	for _, req := range []string{"apr-none-1150", ""} {
		if _, err := h.Subs.GetByRequest(ctx, req); !errors.Is(err, persistence.ErrNotFound) {
			t.Fatalf("GetByRequest(%q): want ErrNotFound, got %v", req, err)
		}
	}
}

// GitHub #1150 C3-D9: one row whose kinds do not parse failed ListByState
// for every subscription. It is skipped, the others are returned, and the
// error names it.
func subscriptionMalformedSkipped(t *testing.T, h companionEventsHarness) {
	ctx := context.Background()
	state := "disabled" // a state no other case lists, so the count is exact
	good := seedKey(t, h, uniqueID("subm1"))
	bad := seedKey(t, h, uniqueID("subm2"))
	for _, k := range []string{good, bad} {
		wantOK(t, "Upsert", h.Subs.Upsert(ctx, persistence.CompanionSubscription{APIKeyID: k, URL: "https://a.example/",
			Kinds: []string{"run"}, State: state}))
	}
	if _, err := h.DB.ExecContext(ctx, `UPDATE companion_subscriptions SET kinds = 'not json' WHERE api_key_id = $1`, bad); err != nil {
		t.Fatal(err)
	}
	rows, err := h.Subs.ListByState(ctx, state)
	if !errors.Is(err, persistence.ErrMalformedSubscription) {
		t.Fatalf("want ErrMalformedSubscription, got %v", err)
	}
	// GitHub #1175 C5-F5: the parse error stays in the chain.
	var cause *json.SyntaxError
	if !errors.As(err, &cause) {
		t.Fatalf("the cause is not in the chain: %v", err)
	}
	found := false
	for _, r := range rows {
		if r.APIKeyID == bad {
			t.Fatal("the malformed row must be skipped")
		}
		found = found || r.APIKeyID == good
	}
	if !found {
		t.Fatalf("the good row must still be listed: %+v", rows)
	}
}
