//go:build integration

package postgres_test // reminders imports this package

// GitHub #1354, scheduled-reminders design §12: a one-shot text reminder was
// sent again after the daemon stopped between the send and the write that
// records it. Found at: review. This drives the real heartbeat over the real
// table; the crash is a write that never happens, because a killed daemon needs
// the container lane.

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/conversation"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/postgres"
	"vornik.io/vornik/internal/reminders"
)

// repo1354 sees only this test's reminder, so the heartbeat leaves the rows of
// other tests alone. dead makes the outcome writes fail, as after a crash.
type repo1354 struct {
	*postgres.ReminderRepository
	db   *postgres.DB
	id   string
	dead bool
}

var errDead1354 = errors.New("the daemon is gone")

func (r *repo1354) LeaseDue(ctx context.Context, _ time.Time, _ int) ([]*persistence.Reminder, error) {
	res, err := r.db.ExecContext(ctx, `UPDATE dispatcher_reminders SET status = 'firing', fired_at = NOW()
WHERE id = $1 AND status = 'pending' AND fire_at <= NOW()`, r.id)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, nil
	}
	rem, err := r.Get(ctx, r.id)
	return []*persistence.Reminder{rem}, err
}

func (r *repo1354) ReclaimStuckFiring(ctx context.Context, _ time.Time, _ int) ([]*persistence.Reminder, error) {
	rem, err := r.Get(ctx, r.id)
	if err != nil || rem.Status != persistence.ReminderStatusFiring {
		return nil, err
	}
	return []*persistence.Reminder{rem}, nil
}

func (r *repo1354) MarkFired(ctx context.Context, id string) error {
	if r.dead {
		return errDead1354
	}
	return r.ReminderRepository.MarkFired(ctx, id)
}

// channel1354 records each send and then runs after.
type channel1354 struct {
	conversation.Channel
	mu    sync.Mutex
	sent  int
	err   error
	after func()
}

func (c *channel1354) ResolveChannel(string) conversation.Channel { return c }
func (c *channel1354) Name() string                               { return "telegram" }
func (c *channel1354) Send(context.Context, conversation.ChannelMessage) (string, error) {
	c.mu.Lock()
	c.sent++
	c.mu.Unlock()
	if c.after != nil {
		c.after()
	}
	return "m", c.err
}

func TestReminderCrash_1354(t *testing.T) {
	db := postgres.NewIntegrationDB(t)
	bg := context.Background()
	// heartbeat runs one until the row satisfies done; the test's own deadline
	// is the only time limit.
	heartbeat := func(repo *repo1354, ch *channel1354, done func(*persistence.Reminder) bool) *persistence.Reminder {
		ctx, cancel := context.WithCancel(bg)
		defer cancel()
		stopped := make(chan struct{})
		go func() {
			defer close(stopped)
			reminders.New(reminders.Config{Repo: repo, Resolver: ch, Logger: zerolog.Nop(), TickInterval: time.Millisecond}).Run(ctx)
		}()
		for {
			rem, err := repo.Get(bg, repo.id)
			if err != nil {
				t.Fatal(err)
			}
			if done(rem) {
				cancel()
				<-stopped
				return rem
			}
			time.Sleep(time.Millisecond)
		}
	}
	start := func(cron string) (*repo1354, *channel1354) {
		repo := &repo1354{ReminderRepository: postgres.NewReminderRepository(db), db: db}
		rem := &persistence.Reminder{OperatorID: "op-1354", Channel: "telegram", ChannelRef: "1", Content: "x",
			FireAt: time.Now().Add(-time.Minute), CronExpr: cron}
		if err := repo.Insert(bg, rem); err != nil {
			t.Fatal(err)
		}
		repo.id = rem.ID
		t.Cleanup(func() { _, _ = db.ExecContext(bg, `DELETE FROM dispatcher_reminders WHERE id = $1`, rem.ID) })
		return repo, &channel1354{}
	}
	left := func(rem *persistence.Reminder) bool { return rem.Status != persistence.ReminderStatusFiring }

	t.Run("a crash after the send", func(t *testing.T) {
		repo, ch := start("")
		repo.dead = true
		rem := heartbeat(repo, ch, func(rem *persistence.Reminder) bool {
			return left(rem) && rem.Status != persistence.ReminderStatusPending || rem.ErrorCount > 0
		})
		if rem.Status != persistence.ReminderStatusExpired || !strings.Contains(rem.LastError, "may or may not have arrived") {
			t.Fatalf("status %s, error %q", rem.Status, rem.LastError)
		}
		if ch.sent != 1 {
			t.Fatalf("sent %d times", ch.sent)
		}
	})

	t.Run("a crash before the send is retried", func(t *testing.T) {
		repo, ch := start("")
		if _, err := db.ExecContext(bg, `UPDATE dispatcher_reminders SET status = 'firing', fired_at = NOW() WHERE id = $1`, repo.id); err != nil {
			t.Fatal(err)
		}
		rem := heartbeat(repo, ch, left)
		if rem.Status != persistence.ReminderStatusPending || rem.ErrorCount != 1 || ch.sent != 0 {
			t.Fatalf("status %s, failures %d, sent %d", rem.Status, rem.ErrorCount, ch.sent)
		}
	})

	t.Run("a delivered reminder keeps no note", func(t *testing.T) {
		repo, ch := start("")
		rem := heartbeat(repo, ch, func(rem *persistence.Reminder) bool { return rem.Status == persistence.ReminderStatusFired })
		if rem.LastError != "" || ch.sent != 1 {
			t.Fatalf("error %q, sent %d", rem.LastError, ch.sent)
		}
	})

	t.Run("a cancelled reminder is not marked", func(t *testing.T) {
		repo, _ := start("")
		if err := repo.Cancel(bg, repo.id); err != nil {
			t.Fatal(err)
		}
		if err := repo.MarkSendStarted(bg, repo.id); !errors.Is(err, persistence.ErrNotFound) {
			t.Fatalf("err = %v", err)
		}
	})

	// A normal stop in the middle of a send still records the outcome.
	for _, sendErr := range []error{nil, errors.New("timeout")} {
		repo, ch := start("")
		ctx, stop := context.WithCancel(bg)
		ch.after, ch.err = stop, sendErr
		reminders.New(reminders.Config{Repo: repo, Resolver: ch, Logger: zerolog.Nop()}).Run(ctx)
		rem, err := repo.Get(bg, repo.id)
		if err != nil {
			t.Fatal(err)
		}
		want := persistence.ReminderStatusFired
		if sendErr != nil {
			want = persistence.ReminderStatusPending
		}
		if rem.Status != want {
			t.Errorf("stopped during a send (%v): %s, want %s", sendErr, rem.Status, want)
		}
	}
}
