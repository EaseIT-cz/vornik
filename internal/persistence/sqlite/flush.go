package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// syncFile makes an open file durable. A test replaces it to see the flush.
var syncFile = (*os.File).Sync

// flushCommits returns once every commit so far is on disk. The daemon opens
// with synchronous(NORMAL): a commit survives the end of the process, but a
// power loss drops what flushLoop has not synced yet, about the last second
// (GitHub #1349). A write that must not come undone calls this after its
// commit: the config-apply journal, the claim of an approved broker action, a
// rotated OAuth token, and what takes access away or erases on a person's
// request. TestAccessWritesFlush1349 holds the list.
//
// No SQLite lock is held while it syncs, so a slow disk delays this caller
// only. An error means the commit is made and visible, but may not survive a
// power loss. Inside a transaction it does nothing: there is no commit yet, the
// write lock is held, and the owner of the transaction flushes after it.
func flushCommits(ctx context.Context, db DBTX) error {
	if _, inTx := db.(persistence.Tx); inTx {
		return nil
	}
	// The commit happened, so its flush must too: not cut by the caller's
	// deadline, only by a pool that gives no connection.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	wal, err := logPath(ctx, db)
	if err != nil || wal == "" {
		return err
	}
	return syncLog(wal)
}

// flushed is flushCommits after a write that returned err.
func flushed(ctx context.Context, db DBTX, err error) error {
	if err != nil {
		return err
	}
	return flushCommits(ctx, db)
}

// Flush is flushCommits for an operation made of many statements outside this
// package, such as a retention deletion a person asked for.
func Flush(ctx context.Context, db *sql.DB) error { return flushCommits(ctx, db) }

// logPath is the write-ahead log of db, "" when its commits need no sync: a
// test fixture (Config.NoSync), or a database in memory.
func logPath(ctx context.Context, db DBTX) (string, error) {
	var synchronous int
	if err := db.QueryRowContext(ctx, `PRAGMA synchronous`).Scan(&synchronous); err != nil {
		return "", fmt.Errorf("sqlite: flush commits: %w", err)
	}
	var file string
	if err := db.QueryRowContext(ctx, `SELECT file FROM pragma_database_list WHERE name = 'main'`).Scan(&file); err != nil {
		return "", fmt.Errorf("sqlite: flush commits: %w", err)
	}
	if synchronous == 0 || file == "" {
		return "", nil
	}
	return file + "-wal", nil
}

// syncLog syncs the write-ahead log, which holds every commit that no
// checkpoint has copied (and synced) yet.
func syncLog(path string) error {
	wal, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil // checkpointed and removed: the database file has it all
	}
	if err != nil {
		return fmt.Errorf("sqlite: flush commits: %w", err)
	}
	defer func() { _ = wal.Close() }()
	if err := syncFile(wal); err != nil {
		return fmt.Errorf("sqlite: flush commits: %w", err)
	}
	return nil
}

// flushInterval bounds what a power loss drops on a disk that answers.
const flushInterval = time.Second

// StartFlushLoop syncs the write-ahead log about once a second when it has
// changed, so that a power loss drops about the last second of commits instead
// of what the kernel had not written yet. The daemon starts it where it opens
// the database; vornikctl and tests do not. It looks at the file, not at
// SQLite: it takes no lock and no connection. A stalled disk holds up only this
// loop, and one sync ends before the next starts. report gets every sync that
// was made. stop syncs once more and returns when the loop has ended.
func StartFlushLoop(ctx context.Context, db *sql.DB, report func(took time.Duration, err error)) (stop func(), err error) {
	return startFlushLoop(ctx, db, flushInterval, report)
}

func startFlushLoop(ctx context.Context, db *sql.DB, every time.Duration, report func(time.Duration, error)) (func(), error) {
	wal, err := logPath(ctx, db)
	if err != nil || wal == "" {
		return func() {}, err
	}
	quit, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(every)
		defer tick.Stop()
		var synced logState
		for last := false; !last; {
			select {
			case <-tick.C:
			case <-quit:
				last = true
			}
			synced = syncChangedLog(wal, synced, report)
		}
	}()
	return sync.OnceFunc(func() { close(quit); <-done }), nil
}

// logState tells whether the log was written to since it was looked at.
type logState struct {
	size int64
	mod  time.Time
}

// syncChangedLog syncs the log unless it still is as synced says, and returns
// the state that is now on disk; the zero state means "sync again".
func syncChangedLog(path string, synced logState, report func(time.Duration, error)) logState {
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return logState{}
	}
	start := time.Now()
	var found logState
	if err == nil {
		if found = (logState{info.Size(), info.ModTime()}); found == synced {
			return synced
		}
		err = syncLog(path)
	}
	report(time.Since(start), err)
	// A file time is some milliseconds coarse: a write just after the look can
	// carry the same one. Such a state is not trusted; the next round syncs.
	if err != nil || start.Sub(found.mod) < 50*time.Millisecond {
		return logState{}
	}
	return found
}
