package storage

import (
	"context"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
)

// TestSQLiteParallelWriters1349 runs the writes of parallel tasks and missions
// through the daemon's own open and repositories, on a disk where each fsync
// of the write-ahead log takes a second.
//
// GitHub #1349: a daemon with parallel tasks and missions logged 113 "database
// is locked" lines in 85 minutes and lost usage records. Every commit fsynced
// while it held the write lock (synchronous=FULL), so one stalled fsync, or a
// queue of slow ones, kept the other writers waiting past busy_timeout (5 s).
// With FULL this test ends with lock errors in most of its writers.
func TestSQLiteParallelWriters1349(t *testing.T) {
	ctx := sqlitetest.Context(t)
	path := filepath.Join(t.TempDir(), "daemon.db")
	sqlitetest.SlowWALSync(t, path, 0)
	b, err := Open(ctx, config.DatabaseConfig{Driver: "sqlite", Path: path})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()
	sqlitetest.SlowWALSync(t, path, time.Second)

	const writers, rounds = 8, 3
	var wg sync.WaitGroup
	errs := make(chan error, writers*rounds*3)
	for w := range writers {
		wg.Go(func() {
			for i := range rounds {
				errs <- writeAsTask(ctx, b.Repos, fmt.Sprintf("w%d", w), i)
			}
		})
	}
	wg.Wait()
	close(errs)
	locked := 0
	for err := range errs {
		if sqlite.IsBusy(err) {
			locked++
		} else if err != nil {
			t.Error(err)
		}
	}
	if locked > 0 {
		t.Errorf("%d of %d write rounds met a locked database, want none", locked, writers*rounds)
	}
	rows, err := b.Repos.LLMUsage.List(ctx, persistence.TaskLLMUsageFilter{PageSize: 1000})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != writers*rounds {
		t.Errorf("%d usage records are stored, want %d", len(rows), writers*rounds)
	}
}

// writeAsTask makes one round of the writes that failed on the lab daemon: a
// leader's renewal, a message with its transaction, a usage record. It answers
// the first error, and always tries the usage record.
func writeAsTask(ctx context.Context, r *Repositories, who string, round int) error {
	_, _, err := r.LeaderLocks.Acquire(ctx, who, "daemon", time.Now().UTC(), time.Minute)
	if merr := r.Messages.Insert(ctx, &persistence.TaskMessage{
		ID: fmt.Sprintf("msg-%s-%d", who, round), TaskID: "task-" + who, AuthorKind: persistence.TaskMessageAuthorLead, MessageKind: persistence.TaskMessageKindNote, Content: "hello",
	}); err == nil {
		err = merr
	}
	if uerr := r.LLMUsage.Record(ctx, &persistence.TaskLLMUsage{
		ID: fmt.Sprintf("llm-%s-%d", who, round), ProjectID: "p", StepID: "s", Role: "writer", Model: "m", PromptTokens: 10,
	}); uerr != nil {
		err = uerr
	}
	return err
}
