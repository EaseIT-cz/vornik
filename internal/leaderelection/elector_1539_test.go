package leaderelection

import (
	"context"
	"testing"
	"time"

	"github.com/rs/zerolog"
)

// GitHub #1539: a daemon that hung for longer than its lock's lease (a frozen
// process, a suspended machine) still answered "leader" when it woke up, until
// its next renewal, while another node had the lock and did the same work.
func TestElector1539_DoesNotLeadAfterItsLease(t *testing.T) {
	now := time.Now()
	e := New(newFakeRepo(), "w", "a", 10*time.Second, zerolog.Nop())
	e.clock = func() time.Time { return now }
	e.tryAcquireOrRenew(context.Background())
	if !e.IsLeader() {
		t.Fatal("not the leader after the first acquire")
	}
	now = now.Add(9 * time.Second)
	if !e.IsLeader() {
		t.Error("not the leader before the lease ended")
	}
	now = now.Add(2 * time.Second)
	if e.IsLeader() {
		t.Error("still the leader after the lease ended")
	}
	e.tryAcquireOrRenew(context.Background()) // nobody else came
	if !e.IsLeader() || e.Epoch() != 1 {
		t.Errorf("leader %v, epoch %d after taking its own lock again; want true, 1", e.IsLeader(), e.Epoch())
	}
}

// A renewal on a connection that is dead but not closed never came back, so
// the elector neither renewed nor stepped down.
func TestElector1539_ARenewalThatHangsEnds(t *testing.T) {
	repo := &hangingRepo{fakeRepo: newFakeRepo()}
	e := New(repo, "w", "a", 10*time.Second, zerolog.Nop())
	e.ttl = 300 * time.Millisecond // New refuses one this short
	e.tryAcquireOrRenew(context.Background())
	repo.hang = true
	done := make(chan struct{})
	go func() { e.tryAcquireOrRenew(context.Background()); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the renewal still hangs after 5 s")
	}
	if e.IsLeader() {
		t.Error("still the leader without a renewal")
	}
}

type hangingRepo struct {
	*fakeRepo
	hang bool
}

func (r *hangingRepo) Renew(ctx context.Context, worker, holder string, now time.Time, ttl time.Duration) (bool, error) {
	if r.hang {
		<-ctx.Done()
		return false, ctx.Err()
	}
	return r.fakeRepo.Renew(ctx, worker, holder, now, ttl)
}
