//go:build integration

package postgres

import (
	"context"
	"fmt"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #1115 (event-subscriptions design, amendment 2026-12-16, section B,
// "Read order"; review fe10 finding 1 and 2a5b finding 1): a reader takes
// events with id > cursor, so ids must commit in id order. Record takes
// pg_advisory_xact_lock(CompanionEventsLockKey) before the INSERT draws its
// id. A writer that holds its transaction open after Record (doing nothing)
// makes the second writer wait ON THE LOCK, before it has an id; the reader
// sees neither event meanwhile, then both, in id order. Without the lock the
// second writer would draw id N+1 and commit while N is still open, and a
// reader that moved its cursor to N+1 would skip N for good.
func TestCompanionEvents_LockOrdersCommits(t *testing.T) {
	db := newIntegrationDB(t)
	repo := NewCompanionEventRepository(db.DB)
	ctx := context.Background()
	start, err := repo.NewestID(ctx)
	if err != nil {
		t.Fatal(err)
	}
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	first, second := "lock-first-"+suffix, "lock-second-"+suffix
	ev := func(subject string) persistence.CompanionEvent {
		return persistence.CompanionEvent{Kind: "run", SubjectID: subject, State: "completed", ProjectID: "lock-p"}
	}
	mine := func() []persistence.CompanionEvent {
		t.Helper()
		var out []persistence.CompanionEvent
		for cursor := start; ; {
			page, err := repo.ReadAfter(ctx, cursor, 100)
			if err != nil {
				t.Fatalf("ReadAfter: %v", err)
			}
			if len(page) == 0 {
				return out
			}
			for _, e := range page {
				cursor = e.ID
				if e.SubjectID == first || e.SubjectID == second {
					out = append(out, e)
				}
			}
		}
	}

	txA, err := db.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = txA.Rollback() }()
	idA, _, err := repo.Record(ctx, txA, ev(first))
	if err != nil {
		t.Fatalf("Record in the held transaction: %v", err)
	}

	type result struct {
		id  int64
		err error
	}
	done := make(chan result, 1)
	go func() {
		id, _, err := repo.Record(ctx, nil, ev(second))
		done <- result{id, err}
	}()

	// Positive evidence the second writer waits on the event lock (not on the
	// pool): its advisory lock request is in pg_locks, not granted.
	key := persistence.CompanionEventsLockKey
	deadline := time.Now().Add(10 * time.Second)
	for {
		var waiting int
		if err := db.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM pg_locks
			WHERE locktype = 'advisory' AND NOT granted AND classid::bigint = $1 AND objid::bigint = $2`,
			key>>32, key&0xFFFFFFFF).Scan(&waiting); err != nil {
			t.Fatalf("read pg_locks: %v", err)
		}
		if waiting > 0 {
			break
		}
		select {
		case r := <-done:
			t.Fatalf("the second writer did not wait for the held transaction: id %d, err %v (first id %d)", r.id, r.err, idA)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("the second writer never waited on the companion events lock")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if got := mine(); len(got) != 0 {
		t.Fatalf("the reader saw %+v before the first writer committed", got)
	}

	if err := txA.Commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}
	var r result
	select {
	case r = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the second writer did not proceed after the first committed")
	}
	if r.err != nil {
		t.Fatalf("second Record: %v", r.err)
	}
	if r.id <= idA {
		t.Fatalf("second id %d is not above the first %d: ids do not follow commit order", r.id, idA)
	}
	got := mine()
	if len(got) != 2 || got[0].ID != idA || got[1].ID != r.id {
		t.Fatalf("read %+v, want the first (%d) then the second (%d)", got, idA, r.id)
	}
}
