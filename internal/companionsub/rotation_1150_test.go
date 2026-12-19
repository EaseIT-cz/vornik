package companionsub_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/agentns"
	"vornik.io/vornik/internal/companionsub"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
)

// GitHub #1150 C1-F4 (found at review, the 2026.12.4 audit; observed at the
// companion client: a subscription that never activates). A rotation moves
// a pending subscription to the fresh key, but the filed request names the
// old key; approving it found no row, so the subscription stayed pending.
// Approved and Closed now find the row by the request id.
func TestRotationKeepsAPendingSubscriptionApprovable_1150(t *testing.T) {
	ctx := context.Background()
	db := sqlitetest.Memory(t)
	keys := sqlite.NewAPIKeyRepository(db.DB)
	mk := func(id, hash string) *persistence.APIKey {
		k := &persistence.APIKey{ID: id, ProjectID: agentns.ID("alpha", "home"), Name: "agent-admin-alpha-" + id,
			KeyHash: hash, KeyPrefix: "sk-vornik-xx", CreatedAt: time.Now().UTC(), ClientKind: "hermes",
			AgentAdmin: true, AgentNamespace: "alpha"}
		if err := keys.Create(ctx, k); err != nil {
			t.Fatal(err)
		}
		return k
	}
	old := mk("akey-old", "h-old")
	subs := sqlite.NewCompanionSubscriptionRepository(db.DB)
	filer := &fakeFiler{}
	svc := &companionsub.Service{Subs: subs, Events: sqlite.NewCompanionEventRepository(db.DB), Filer: filer}

	res, err := svc.Subscribe(ctx, old, companionsub.Input{URL: urlA, Credential: "HOOK", Kinds: []string{"run"}})
	if err != nil || res.RequestID == "" {
		t.Fatalf("subscribe: %v %+v", err, res)
	}
	// The rotation, through the repository's own transaction: the fresh
	// key created, the row moved to it, the old key revoked.
	fresh := &persistence.APIKey{ID: "akey-fresh", ProjectID: old.ProjectID, Name: old.Name + "-r",
		KeyHash: "h-fresh", KeyPrefix: "sk-vornik-yy", CreatedAt: time.Now().UTC(), ClientKind: "hermes",
		AgentAdmin: true, AgentNamespace: "alpha"}
	if err := keys.CreateRotated(ctx, fresh, old.ID); err != nil {
		t.Fatal(err)
	}

	// The phone approves the request, which still names the old key.
	if err := svc.Approved(ctx, old.ID, res.RequestID, filer.filed[res.RequestID]); err != nil {
		t.Fatal(err)
	}
	row, err := subs.GetByKey(ctx, fresh.ID)
	if err != nil {
		t.Fatal(err)
	}
	if row.State != persistence.CompanionSubscriptionActive {
		t.Fatalf("the fresh key's subscription must activate, state %q", row.State)
	}
}

// GitHub #1150 C1-F6: a target over 2,048 bytes is refused before any write.
func TestSubscribeRefusesAnOverlongURL_1150(t *testing.T) {
	e := newEnv(t)
	long := "https://hooks.example/" + strings.Repeat("a", companionsub.MaxURLBytes)
	_, err := e.svc.Subscribe(context.Background(), e.key, companionsub.Input{URL: long, Kinds: []string{"run"}})
	if err == nil || !strings.Contains(err.Error(), "2048") {
		t.Fatalf("want a refusal naming the limit, got %v", err)
	}
	e.gone(t)
	if len(e.filer.filed) != 0 {
		t.Fatal("nothing may be filed for a refused target")
	}
}

// losingSetState loses every SetState compare-and-set, as a concurrent
// subscribe by the same key would make it lose.
type losingSetState struct {
	persistence.CompanionSubscriptionRepository
}

func (losingSetState) SetState(context.Context, string, string, string) (bool, error) {
	return false, nil
}

// GitHub #1150 C1-F3 (found at review, the 2026.12.4 audit): subscribeLive
// discarded its compare-and-set results and reported the state it meant to
// write. The reply now states the row as re-read after the writes.
func TestSubscribeReportsTheReReadState_1150(t *testing.T) {
	e := newEnv(t)
	e.active(t)
	if _, err := e.subs.SetState(context.Background(), e.key.ID, persistence.CompanionSubscriptionActive, persistence.CompanionSubscriptionDisabled); err != nil {
		t.Fatal(err)
	}
	e.svc.Subs = losingSetState{e.subs}
	res := e.subscribe(t, urlA, "HOOK", "run")
	if res.State != persistence.CompanionSubscriptionDisabled {
		t.Fatalf("the reply must state the row's real state (disabled), got %q", res.State)
	}
}
