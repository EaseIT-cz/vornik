package llmspend

import (
	"context"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
)

// awayRepo loses the connection of its first Record, before or after the row
// is written, and holds the second until gate is closed.
type awayRepo struct {
	landed bool
	gate   chan struct{}
	mu     sync.Mutex
	tries  int
	rows   []string
}

func (r *awayRepo) Upsert(context.Context, *persistence.TaskLLMUsage) error { return nil }

func (r *awayRepo) Record(ctx context.Context, u *persistence.TaskLLMUsage) error {
	r.mu.Lock()
	r.tries++
	first := r.tries == 1
	if first && r.landed {
		r.rows = append(r.rows, u.ID)
	}
	r.mu.Unlock()
	if first {
		return &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}
	}
	<-r.gate
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if r.landed {
		return persistence.ErrDuplicateKey
	}
	r.rows = append(r.rows, u.ID)
	return nil
}

func (r *awayRepo) written() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.rows...)
}

// PostgreSQL restarts as a call's cost is written. The row was dropped, so the
// spend shown was too low and a budget let more through. Seen on 2026-12-25 in
// TestServicesTheDatabaseIsAway: a line of the narrator.
func TestRecord_ACallIsRecordedWhenTheDatabaseIsBack(t *testing.T) {
	for name, landed := range map[string]bool{"not written": false, "answer lost": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			repo := &awayRepo{landed: landed, gate: make(chan struct{})}
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan struct{})
			go func() {
				New(repo, nil, "s", "r").Record(ctx, Input{ProjectID: "p", Model: "m", PromptTokens: 1})
				close(done)
			}()
			select {
			case <-done: // while the database is still away
			case <-time.After(10 * time.Second):
				t.Fatal("the caller waits for the database")
			}
			cancel() // the caller's work is over
			close(repo.gate)
			require.Eventually(t, func() bool {
				repo.mu.Lock()
				defer repo.mu.Unlock()
				return repo.tries == 2 && len(repo.rows) == 1
			}, 10*time.Second, 5*time.Millisecond)
			time.Sleep(50 * time.Millisecond)
			assert.Len(t, repo.written(), 1)
		})
	}
}

// deadRepo has no database, until back is closed.
type deadRepo struct {
	awayRepo
	back chan struct{}
}

func (r *deadRepo) Record(_ context.Context, u *persistence.TaskLLMUsage) error {
	select {
	case <-r.back:
	default:
		return &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rows = append(r.rows, u.ID)
	return nil
}

// failures counts what record_failures_total does.
type failures struct{ n atomic.Int32 }

func (f *failures) Inc(string)              { f.n.Add(1) }
func (f *failures) MissingRecipient(string) {}

func TestBacklog_IsBoundedAndDrainsWhenTheDaemonStops(t *testing.T) {
	for name, c := range map[string]struct {
		back bool // the database is back at the stop
		lost int
	}{"database back": {true, 0}, "database away": {false, 2}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			repo, sink, b := &deadRepo{back: make(chan struct{})}, &failures{}, newBacklog(2)
			r := New(repo, nil, "s", "r", WithFailureSink(sink))
			for i := range 3 {
				r.recordLater(b, r.row(fmt.Sprintf("row%d", i), Input{ProjectID: "p", Model: "m", PromptTokens: 1}), &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}, repo.Record)
			}
			assert.EqualValues(t, 1, sink.n.Load(), "the third row has no place and is counted")
			if c.back {
				close(repo.back)
			}
			begin := time.Now()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			assert.Equal(t, c.lost, b.drain(ctx))
			assert.Less(t, time.Since(begin), 900*time.Millisecond, "a stop does not wait for the next try")
			assert.Len(t, repo.written(), 2-c.lost)
			assert.EqualValues(t, 1+c.lost, sink.n.Load())
			_, ok := b.add()
			assert.True(t, ok, "no row keeps its place")
		})
	}
}

// deadTotals has no database for a step's totals, until back is closed.
type deadTotals struct {
	deadRepo
}

func (r *deadTotals) Upsert(ctx context.Context, u *persistence.TaskLLMUsage) error {
	return r.Record(ctx, u)
}

// GitHub #1501: the database was away for 150 s. The totals of the step that had
// just ended were given up after 60 s, so its last call was missing from the
// spend. The wait ends at once here because the caller's work is over.
func TestUpsertFinal1501_ARowOutlivesItsCallersWait(t *testing.T) {
	repo, sink := &deadTotals{deadRepo{back: make(chan struct{})}}, &failures{}
	r := New(repo, nil, "s", "r", WithFailureSink(sink))
	require.NoError(t, r.UpsertFinal(context.Background(), func() bool { return true }, "step1", Input{ProjectID: "p", Model: "m", PromptTokens: 1}))
	assert.Empty(t, repo.written())
	close(repo.back)
	require.Eventually(t, func() bool { return len(repo.written()) == 1 }, 10*time.Second, 5*time.Millisecond)
	assert.Equal(t, []string{"step1"}, repo.written())
	assert.Zero(t, sink.n.Load(), "a row that is written is not counted as lost")
	assert.Greater(t, longestWait, 30*time.Minute)
}
