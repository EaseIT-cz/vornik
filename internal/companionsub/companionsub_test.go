package companionsub_test

// GitHub #1115 stage 3: section D's state table, every row, on real SQLite
// rows. Found at: design review (ab2f B2: a new URL while one is active);
// tested at integration (the real repository), the level a wrong transition
// would first show.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/agentns"
	"vornik.io/vornik/internal/companionsub"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
)

type fakeFiler struct {
	n         int
	filed     map[string]companionsub.Target
	withdrawn []string
	fail      error
}

func (f *fakeFiler) File(_ context.Context, _ *persistence.APIKey, t companionsub.Target) (string, string, error) {
	if f.fail != nil {
		return "", "", f.fail
	}
	f.n++
	id := fmt.Sprintf("apr-%d", f.n)
	if f.filed == nil {
		f.filed = map[string]companionsub.Target{}
	}
	f.filed[id] = t
	return id, f.ApprovalURL(id), nil
}

func (f *fakeFiler) ApprovalURL(id string) string { return "https://vornik.example/ui/approve/" + id }

func (f *fakeFiler) Withdraw(_ context.Context, id string) { f.withdrawn = append(f.withdrawn, id) }

type env struct {
	svc    *companionsub.Service
	filer  *fakeFiler
	subs   *sqlite.CompanionSubscriptionRepository
	events *sqlite.CompanionEventRepository
	key    *persistence.APIKey
	kicks  int
}

func newEnv(t *testing.T) *env {
	t.Helper()
	db := sqlitetest.Memory(t)
	keys := sqlite.NewAPIKeyRepository(db.DB)
	key := &persistence.APIKey{ID: "akey-1", ProjectID: agentns.ID("alpha", "home"), Name: "agent-admin-alpha",
		KeyHash: "h1", KeyPrefix: "sk-vornik-xx", CreatedAt: time.Now().UTC(), ClientKind: "hermes",
		AgentAdmin: true, AgentNamespace: "alpha"}
	if err := keys.Create(context.Background(), key); err != nil {
		t.Fatal(err)
	}
	e := &env{filer: &fakeFiler{}, subs: sqlite.NewCompanionSubscriptionRepository(db.DB),
		events: sqlite.NewCompanionEventRepository(db.DB), key: key}
	e.svc = &companionsub.Service{Subs: e.subs, Events: e.events, Filer: e.filer, Kick: func() { e.kicks++ }}
	return e
}

func (e *env) event(t *testing.T) int64 {
	t.Helper()
	id, _, err := e.events.Record(context.Background(), nil, persistence.CompanionEvent{Kind: "run", SubjectID: "task-x",
		State: "completed", ProjectID: e.key.ProjectID})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func (e *env) row(t *testing.T) *persistence.CompanionSubscription {
	t.Helper()
	r, err := e.subs.GetByKey(context.Background(), e.key.ID)
	if err != nil {
		t.Fatalf("GetByKey: %v", err)
	}
	return r
}

func (e *env) gone(t *testing.T) {
	t.Helper()
	if _, err := e.subs.GetByKey(context.Background(), e.key.ID); !errors.Is(err, persistence.ErrNotFound) {
		t.Fatalf("the row is still there (err %v)", err)
	}
}

func (e *env) subscribe(t *testing.T, url, cred string, kinds ...string) companionsub.Result {
	t.Helper()
	res, err := e.svc.Subscribe(context.Background(), e.key, companionsub.Input{URL: url, Credential: cred, Kinds: kinds})
	if err != nil {
		t.Fatalf("Subscribe(%s): %v", url, err)
	}
	return res
}

func (e *env) approve(t *testing.T, id string) {
	t.Helper()
	if err := e.svc.Approved(context.Background(), e.key.ID, id, e.filer.filed[id]); err != nil {
		t.Fatalf("Approved(%s): %v", id, err)
	}
}

func (e *env) close(t *testing.T, id string) {
	t.Helper()
	if err := e.svc.Closed(context.Background(), e.key.ID, id); err != nil {
		t.Fatalf("Closed(%s): %v", id, err)
	}
}

// active subscribes urlA and approves, with events before so the cursor is
// not 0.
func (e *env) active(t *testing.T) {
	t.Helper()
	e.event(t)
	res := e.subscribe(t, urlA, "HOOK", "run")
	e.approve(t, res.RequestID)
}

const (
	urlA = "https://hooks.example/a"
	urlB = "https://hooks.example/b"
)

func TestSubscribe1115_NoneToPendingSendsNothing(t *testing.T) {
	e := newEnv(t)
	res := e.subscribe(t, urlA, "HOOK", "run", "approval")
	if res.Effect != companionsub.EffectAwaiting || res.State != "pending_approval" || res.RequestID == "" ||
		!strings.Contains(res.ApprovalURL, res.RequestID) || !strings.Contains(res.Sentence, urlA) || !strings.Contains(res.Sentence, "HOOK") {
		t.Fatalf("result = %+v", res)
	}
	r := e.row(t)
	if r.State != "pending_approval" || r.ApprovalRequestID != res.RequestID || r.TokenFrom != "secret://alpha/HOOK" ||
		strings.Join(r.Kinds, ",") != "approval,run" {
		t.Fatalf("row = %+v", r)
	}
	if got := e.filer.filed[res.RequestID]; got.URL != urlA || got.TokenFrom != "secret://alpha/HOOK" {
		t.Fatalf("filed target = %+v", got)
	}
}

func TestSubscribe1115_ApprovedStartsAtNewestEvent(t *testing.T) {
	e := newEnv(t)
	e.event(t)
	res := e.subscribe(t, urlA, "", "run")
	newest := e.event(t) // written while pending: no backlog after approval
	e.approve(t, res.RequestID)
	if r := e.row(t); r.State != "active" || r.Cursor != newest || r.URL != urlA {
		t.Fatalf("row = %+v, want active at cursor %d", r, newest)
	}
	if e.kicks != 1 {
		t.Errorf("kicks = %d, want 1", e.kicks)
	}
	// Idempotent: the re-apply loop may run the effect again.
	e.event(t)
	e.approve(t, res.RequestID)
	if r := e.row(t); r.Cursor != newest {
		t.Fatalf("a second effect moved the cursor: %+v", r)
	}
}

func TestSubscribe1115_FirstRequestRejectedOrExpiredDeletesTheRow(t *testing.T) {
	e := newEnv(t)
	res := e.subscribe(t, urlA, "", "run")
	e.close(t, res.RequestID)
	e.gone(t)
}

func TestSubscribe1115_ActiveSameURLOtherKindsIsInert(t *testing.T) {
	e := newEnv(t)
	e.active(t)
	before := e.row(t)
	filed := e.filer.n
	res := e.subscribe(t, urlA, "HOOK", "inbox", "approval")
	r := e.row(t)
	if res.Effect != companionsub.EffectApplied || r.State != "active" || r.Cursor != before.Cursor ||
		strings.Join(r.Kinds, ",") != "approval,inbox" || e.filer.n != filed {
		t.Fatalf("result %+v row %+v filed %d->%d", res, r, filed, e.filer.n)
	}
}

func TestSubscribe1115_ActiveNewURLKeepsTheOldUntilApproved(t *testing.T) {
	e := newEnv(t)
	e.active(t)
	res := e.subscribe(t, urlB, "HOOK", "run")
	r := e.row(t)
	if res.Effect != companionsub.EffectAwaiting || r.State != "active" || r.URL != urlA || r.PendingURL != urlB ||
		r.PendingApprovalRequestID != res.RequestID {
		t.Fatalf("before approval: result %+v row %+v; the new URL must receive nothing", res, r)
	}
	cursor := r.Cursor
	e.approve(t, res.RequestID)
	if r = e.row(t); r.URL != urlB || r.PendingURL != "" || r.State != "active" || r.Cursor != cursor {
		t.Fatalf("after approval: %+v", r)
	}
}

func TestSubscribe1115_RejectedNewURLKeepsTheOldActive(t *testing.T) {
	e := newEnv(t)
	e.active(t)
	res := e.subscribe(t, urlB, "HOOK", "run")
	e.close(t, res.RequestID)
	if r := e.row(t); r.URL != urlA || r.State != "active" || r.PendingURL != "" || r.PendingApprovalRequestID != "" {
		t.Fatalf("after rejection: %+v", r)
	}
}

// A changed credential is a changed target: the approved URL would receive
// another secret's value.
func TestSubscribe1115_ActiveNewCredentialNeedsApproval(t *testing.T) {
	e := newEnv(t)
	e.active(t)
	res := e.subscribe(t, urlA, "OTHER", "run")
	if r := e.row(t); res.Effect != companionsub.EffectAwaiting || r.TokenFrom != "secret://alpha/HOOK" || r.PendingURL != urlA {
		t.Fatalf("before approval: result %+v row %+v", res, r)
	}
	e.approve(t, res.RequestID)
	if r := e.row(t); r.TokenFrom != "secret://alpha/OTHER" || r.URL != urlA {
		t.Fatalf("after approval: %+v", r)
	}
}

func TestSubscribe1115_DisabledSameURLReactivatesWithCursor(t *testing.T) {
	e := newEnv(t)
	e.active(t)
	ctx := context.Background()
	old := time.Now().UTC().Add(-8 * 24 * time.Hour)
	if err := e.subs.MarkFailing(ctx, e.key.ID, old); err != nil {
		t.Fatal(err)
	}
	if _, err := e.subs.SetState(ctx, e.key.ID, "active", "disabled"); err != nil {
		t.Fatal(err)
	}
	cursor := e.row(t).Cursor
	e.event(t)
	res := e.subscribe(t, urlA, "HOOK", "run")
	if r := e.row(t); res.Effect != companionsub.EffectApplied || r.State != "active" || r.Cursor != cursor || r.FailingSince != nil {
		t.Fatalf("result %+v row %+v", res, r)
	}
}

func TestSubscribe1115_DisabledNewURLWaitsForApproval(t *testing.T) {
	e := newEnv(t)
	e.active(t)
	if _, err := e.subs.SetState(context.Background(), e.key.ID, "active", "disabled"); err != nil {
		t.Fatal(err)
	}
	res := e.subscribe(t, urlB, "HOOK", "run")
	if r := e.row(t); r.State != "disabled" || r.URL != urlA || r.PendingURL != urlB {
		t.Fatalf("before approval: %+v", r)
	}
	e.approve(t, res.RequestID)
	if r := e.row(t); r.State != "active" || r.URL != urlB {
		t.Fatalf("after approval: %+v", r)
	}
}

func TestSubscribe1115_UnsubscribeDeletesAndWithdraws(t *testing.T) {
	e := newEnv(t)
	e.active(t)
	res := e.subscribe(t, urlB, "HOOK", "run")
	deleted, err := e.svc.Unsubscribe(context.Background(), e.key)
	if err != nil || !deleted {
		t.Fatalf("Unsubscribe = %v, %v", deleted, err)
	}
	e.gone(t)
	if len(e.filer.withdrawn) == 0 || e.filer.withdrawn[len(e.filer.withdrawn)-1] != res.RequestID {
		t.Errorf("withdrawn = %v, want %s", e.filer.withdrawn, res.RequestID)
	}
	// An approval arriving after the unsubscribe changes nothing.
	e.approve(t, res.RequestID)
	e.gone(t)
	if deleted, err = e.svc.Unsubscribe(context.Background(), e.key); err != nil || deleted {
		t.Fatalf("second Unsubscribe = %v, %v", deleted, err)
	}
}

// A later subscribe supersedes a waiting request: approving the old one
// changes nothing, and its rejection does not delete the new row.
func TestSubscribe1115_SupersededRequestIsInert(t *testing.T) {
	e := newEnv(t)
	first := e.subscribe(t, urlA, "", "run")
	second := e.subscribe(t, urlB, "", "run")
	if second.RequestID == first.RequestID || e.filer.withdrawn[0] != first.RequestID {
		t.Fatalf("first %+v second %+v withdrawn %v", first, second, e.filer.withdrawn)
	}
	e.close(t, first.RequestID)
	e.approve(t, first.RequestID)
	if r := e.row(t); r.State != "pending_approval" || r.URL != urlB || r.ApprovalRequestID != second.RequestID {
		t.Fatalf("after the old request ended: %+v", r)
	}
	// The same target again keeps its request.
	again := e.subscribe(t, urlB, "", "run", "inbox")
	if again.RequestID != second.RequestID || e.filer.n != 2 {
		t.Fatalf("same target filed again: %+v (filed %d)", again, e.filer.n)
	}
}

// An approval document that does not match the row's target applies nothing.
func TestSubscribe1115_ApprovalOfAnotherTargetAppliesNothing(t *testing.T) {
	e := newEnv(t)
	res := e.subscribe(t, urlA, "", "run")
	if err := e.svc.Approved(context.Background(), e.key.ID, res.RequestID, companionsub.Target{URL: urlB}); err != nil {
		t.Fatal(err)
	}
	if r := e.row(t); r.State != "pending_approval" {
		t.Fatalf("row = %+v", r)
	}
}

func TestSubscribe1115_Refusals(t *testing.T) {
	e := newEnv(t)
	ordinary := &persistence.APIKey{ID: "akey-2", ProjectID: "proj-b", ClientKind: "claude-code"}
	broker := &persistence.APIKey{ID: "akey-3", ProjectID: agentns.ID("alpha", "mail"), ClientKind: "hermes"}
	cases := []struct {
		name string
		key  *persistence.APIKey
		in   companionsub.Input
		code string
	}{
		{"ordinary key", ordinary, companionsub.Input{URL: urlA, Kinds: []string{"run"}}, companionsub.CodeNeedsAgentAdmin},
		{"broker key", broker, companionsub.Input{URL: urlA, Kinds: []string{"run"}}, companionsub.CodeNeedsAgentAdmin},
		{"loopback", e.key, companionsub.Input{URL: "http://127.0.0.1:8123/hook", Kinds: []string{"run"}}, companionsub.CodeBadURL},
		{"localhost", e.key, companionsub.Input{URL: "http://localhost/hook", Kinds: []string{"run"}}, companionsub.CodeBadURL},
		{"private LAN", e.key, companionsub.Input{URL: "http://192.168.1.5/hook", Kinds: []string{"run"}}, companionsub.CodeBadURL},
		{"metadata", e.key, companionsub.Input{URL: "http://169.254.169.254/", Kinds: []string{"run"}}, companionsub.CodeBadURL},
		{"scheme", e.key, companionsub.Input{URL: "ftp://hooks.example/", Kinds: []string{"run"}}, companionsub.CodeBadURL},
		{"no kinds", e.key, companionsub.Input{URL: urlA}, companionsub.CodeBadKinds},
		{"unknown kind", e.key, companionsub.Input{URL: urlA, Kinds: []string{"gap"}}, companionsub.CodeBadKinds},
		{"bad credential", e.key, companionsub.Input{URL: urlA, Credential: "hook-token", Kinds: []string{"run"}}, companionsub.CodeBadCredential},
		{"token value", e.key, companionsub.Input{URL: urlA, Token: "s3cret", Kinds: []string{"run"}}, companionsub.CodeTokenNotAllowed},
	}
	for _, c := range cases {
		_, err := e.svc.Subscribe(context.Background(), c.key, c.in)
		var r *companionsub.Refusal
		if !errors.As(err, &r) || r.Code != c.code {
			t.Errorf("%s: err = %v, want %s", c.name, err, c.code)
		}
	}
	if e.filer.n != 0 {
		t.Errorf("a refused subscribe filed %d requests", e.filer.n)
	}
	if _, err := e.subs.GetByKey(context.Background(), e.key.ID); !errors.Is(err, persistence.ErrNotFound) {
		t.Errorf("a refused subscribe wrote a row (err %v)", err)
	}
}

func TestGet1115_NeverShowsATokenValue(t *testing.T) {
	e := newEnv(t)
	if v, err := e.svc.Get(context.Background(), e.key); err != nil || v != nil {
		t.Fatalf("Get with none = %+v, %v", v, err)
	}
	e.active(t)
	v, err := e.svc.Get(context.Background(), e.key)
	if err != nil || v.State != "active" || v.Credential != "HOOK" || v.URL != urlA {
		t.Fatalf("Get = %+v, %v", v, err)
	}
}
