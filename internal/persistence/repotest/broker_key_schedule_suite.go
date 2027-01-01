package repotest

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// brokerKeyScheduleSuite holds what every part of the contract uses.
type brokerKeyScheduleSuite struct {
	repo persistence.BrokerKeyScheduleRepository
	keys persistence.APIKeyRepository
	now  time.Time
}

// RunBrokerKeyScheduleSuite is the contract of broker-key schedules on both
// drivers (GitHub #1155; agent-administered design §17.8).
func RunBrokerKeyScheduleSuite(t *testing.T, repo persistence.BrokerKeyScheduleRepository, keys persistence.APIKeyRepository) {
	b := brokerKeyScheduleSuite{repo: repo, keys: keys, now: time.Now().UTC().Truncate(time.Millisecond)}
	t.Run("activation binds the stored document", b.testActivate)
	t.Run("a stopped schedule cannot be approved", b.testStop)
	t.Run("replacing stops the old one, only the same key's", b.testReplace)
	t.Run("the limit writes nothing", b.testLimit)
	t.Run("lists, and old rows go", b.testLists)
	t.Run("rotation carries them", b.testRotation)
}

func (b brokerKeyScheduleSuite) key(t *testing.T) string {
	t.Helper()
	id := uniqueID("akey")
	if err := b.keys.Create(context.Background(), &persistence.APIKey{ID: id, ProjectID: "broker-acme", Name: id, KeyHash: "h-" + id, KeyPrefix: "sk-vornik-x", CreatedAt: b.now}); err != nil {
		t.Fatal(err)
	}
	return id
}

func (b brokerKeyScheduleSuite) add(t *testing.T, keyID string, at time.Time) persistence.BrokerKeySchedule {
	t.Helper()
	id := uniqueID("bks")
	s := persistence.BrokerKeySchedule{ID: id, ProjectID: "broker-acme", APIKeyID: keyID, WorkflowID: "mail-digest", RequestID: "apr_" + id,
		Doc: []byte(`{"b": 1,"a":"<é>"}`), DocSHA256: "sha-" + id, CreatedAt: at}
	if err := b.repo.Create(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	return s
}

func (b brokerKeyScheduleSuite) state(t *testing.T, id, want string) *persistence.BrokerKeySchedule {
	t.Helper()
	got, err := b.repo.Get(context.Background(), id)
	if err != nil || got.State != want {
		t.Fatalf("schedule %s = %+v, %v; want %s", id, got, err, want)
	}
	return got
}

func (b brokerKeyScheduleSuite) testActivate(t *testing.T) {
	ctx := context.Background()
	k := b.key(t)
	s := b.add(t, k, b.now)
	if got := b.state(t, s.ID, persistence.BrokerKeySchedulePending); string(got.Doc) != string(s.Doc) || got.APIKeyID != k || !got.CreatedAt.Equal(b.now) {
		t.Fatalf("read back %+v", got)
	}
	if err := b.repo.Activate(ctx, s.ID, "another document", "dev_1", "", 5, b.now); !errors.Is(err, persistence.ErrBrokerKeyScheduleNoTransition) {
		t.Fatalf("another document activated it: %v", err)
	}
	b.state(t, s.ID, persistence.BrokerKeySchedulePending)
	for range 2 { // the second is a re-applied approval
		if err := b.repo.Activate(ctx, s.ID, s.DocSHA256, "dev_1", "", 5, b.now); err != nil {
			t.Fatal(err)
		}
	}
	if got := b.state(t, s.ID, persistence.BrokerKeyScheduleActive); got.ApprovedAt == nil || !got.ApprovedAt.Equal(b.now) || got.ApprovedByDevice != "dev_1" {
		t.Fatalf("approved row %+v", got)
	}
}

func (b brokerKeyScheduleSuite) testStop(t *testing.T) {
	ctx := context.Background()
	s := b.add(t, b.key(t), b.now)
	if ok, err := b.repo.Stop(ctx, s.ID, "key:x", b.now); !ok || err != nil {
		t.Fatalf("stop: %v %v", ok, err)
	}
	if ok, err := b.repo.Stop(ctx, s.ID, "device:y", b.now); ok || err != nil {
		t.Fatalf("second stop: %v %v", ok, err)
	}
	if err := b.repo.Activate(ctx, s.ID, s.DocSHA256, "dev_1", "", 5, b.now); !errors.Is(err, persistence.ErrBrokerKeyScheduleNoTransition) {
		t.Fatalf("activate after stop: %v", err)
	}
	if got := b.state(t, s.ID, persistence.BrokerKeyScheduleStopped); got.StoppedBy != "key:x" || got.StoppedAt == nil {
		t.Fatalf("stopped row %+v", got)
	}
	if err := b.repo.Activate(ctx, "bks_absent", "x", "dev_1", "", 5, b.now); !errors.Is(err, persistence.ErrBrokerKeyScheduleNoTransition) {
		t.Fatalf("activate an unknown one: %v", err)
	}
}

func (b brokerKeyScheduleSuite) testReplace(t *testing.T) {
	ctx := context.Background()
	k := b.key(t)
	old, other, next := b.add(t, k, b.now), b.add(t, b.key(t), b.now), b.add(t, k, b.now)
	for _, s := range []persistence.BrokerKeySchedule{old, other} {
		if err := b.repo.Activate(ctx, s.ID, s.DocSHA256, "dev_1", "", 1, b.now); err != nil {
			t.Fatal(err)
		}
	}
	// At the limit of one, a replacement fits because the old one ends.
	if err := b.repo.Activate(ctx, next.ID, next.DocSHA256, "dev_1", old.ID, 1, b.now); err != nil {
		t.Fatal(err)
	}
	if got := b.state(t, old.ID, persistence.BrokerKeyScheduleStopped); got.StoppedBy != "replaced:"+next.ID {
		t.Fatalf("old row %+v", got)
	}
	third := b.add(t, k, b.now)
	if err := b.repo.Activate(ctx, third.ID, third.DocSHA256, "dev_1", other.ID, 5, b.now); err != nil {
		t.Fatal(err)
	}
	b.state(t, other.ID, persistence.BrokerKeyScheduleActive)
}

func (b brokerKeyScheduleSuite) testLimit(t *testing.T) {
	ctx := context.Background()
	k := b.key(t)
	first, second := b.add(t, k, b.now), b.add(t, k, b.now)
	if err := b.repo.Activate(ctx, first.ID, first.DocSHA256, "dev_1", "", 1, b.now); err != nil {
		t.Fatal(err)
	}
	if err := b.repo.Activate(ctx, second.ID, second.DocSHA256, "dev_1", "", 1, b.now); !errors.Is(err, persistence.ErrBrokerKeyScheduleLimit) {
		t.Fatalf("over the limit: %v", err)
	}
	b.state(t, second.ID, persistence.BrokerKeySchedulePending)
}

func (b brokerKeyScheduleSuite) testLists(t *testing.T) {
	ctx := context.Background()
	k := b.key(t)
	oldActive, oldPending := b.add(t, k, b.now.Add(-100*24*time.Hour)), b.add(t, k, b.now.Add(-99*24*time.Hour))
	if err := b.repo.Activate(ctx, oldActive.ID, oldActive.DocSHA256, "dev_1", "", 5, b.now); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for i := range 3 {
		ids = append(ids, b.add(t, k, b.now.Add(time.Duration(i)*time.Second)).ID)
	}
	got, err := b.repo.ListByKey(ctx, k, 2)
	if err != nil {
		t.Fatal(err)
	}
	var seen []string
	for _, s := range got {
		seen = append(seen, s.ID)
	}
	if want := fmt.Sprint([]string{oldActive.ID, ids[2], ids[1]}); fmt.Sprint(seen) != want {
		t.Fatalf("ListByKey = %v, want %v", seen, want)
	}
	if _, err := b.repo.Get(ctx, oldPending.ID); !errors.Is(err, persistence.ErrNotFound) {
		t.Fatalf("a proposal older than the kept window is still there: %v", err)
	}
	active, err := b.repo.ListActive(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, s := range active {
		if s.State != persistence.BrokerKeyScheduleActive {
			t.Fatalf("ListActive returned %+v", s)
		}
		found = found || s.ID == oldActive.ID
	}
	if !found {
		t.Fatal("ListActive misses an active schedule")
	}
}

func (b brokerKeyScheduleSuite) testRotation(t *testing.T) {
	ctx := context.Background()
	k := b.key(t)
	s := b.add(t, k, b.now)
	fresh := &persistence.APIKey{ID: uniqueID("akey"), ProjectID: "broker-acme", Name: k, KeyHash: "h2-" + k, KeyPrefix: "sk-vornik-x", CreatedAt: b.now}
	if err := persistence.CreateRotatedKey(ctx, b.keys, fresh, k); err != nil {
		t.Fatal(err)
	}
	if got := b.state(t, s.ID, persistence.BrokerKeySchedulePending); got.APIKeyID != fresh.ID {
		t.Fatalf("after the rotation the schedule names %s, want %s", got.APIKeyID, fresh.ID)
	}
}
