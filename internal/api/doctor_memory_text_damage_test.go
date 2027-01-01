package api

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"

	"vornik.io/vornik/internal/memory"
)

// GitHub #389 (memory-ingest-paths.md §8.2e): the operator sweep for damaged
// chunk text. The production sweep on 2026-10-16 examined 86,007 chunks and
// found 3 with C0 control bytes; a doctor check makes that repeatable and
// publishes the denominator so "0 damaged" can never mean "0 examined".

func memoryChunksDB(t *testing.T, rows [][4]string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	_, err = db.Exec(`CREATE TABLE project_memory_chunks (
		id TEXT PRIMARY KEY, project_id TEXT NOT NULL, content TEXT NOT NULL DEFAULT '',
		validation_status TEXT NOT NULL DEFAULT 'unverified',
		lifecycle_state TEXT NOT NULL DEFAULT 'published')`)
	require.NoError(t, err)
	for _, r := range rows {
		// id, content, validation_status, lifecycle_state
		_, err := db.Exec(`INSERT INTO project_memory_chunks (id, project_id, content, validation_status, lifecycle_state)
			VALUES (?, 'p1', ?, ?, ?)`, r[0], r[1], r[2], r[3])
		require.NoError(t, err)
	}
	return db
}

func TestMemoryTextDamage_NoDatabaseIsSkipped(t *testing.T) {
	c := NewDoctorHandlers(nil).checkMemoryTextDamage(context.Background())
	require.Equal(t, "SKIPPED", c.Status)
}

func TestMemoryTextDamage_EmptyTableIsSkippedNotOK(t *testing.T) {
	c := NewDoctorHandlers(memoryChunksDB(t, nil)).checkMemoryTextDamage(context.Background())
	require.Equal(t, "SKIPPED", c.Status, "0 examined is no evidence: %s", c.Message)
	require.Contains(t, c.Message, "0")
}

func TestMemoryTextDamage_CleanCorpusIsOKAndPublishesTheDenominator(t *testing.T) {
	db := memoryChunksDB(t, [][4]string{
		{"a", "plain prose\n", "unverified", "published"},
		{"b", "tab\tand\fformfeed", "verified", "published"},
		{"c", "a quoted � mark", "unverified", "published"},
	})
	c := NewDoctorHandlers(db).checkMemoryTextDamage(context.Background())
	require.Equal(t, "OK", c.Status, c.Message)
	require.Contains(t, c.Message, "0 of 3 chunks examined")
	require.Contains(t, c.Message, "1 carry U+FFFD", "the repair-mark count is published as information")
}

func TestMemoryTextDamage_LiveDamageWarnsWithIDs(t *testing.T) {
	db := memoryChunksDB(t, [][4]string{
		{"clean", "plain", "unverified", "published"},
		{"277f4def", "Example: https://telemety.vornik.io\x0b݌K", "refuted", "published"},
		{"bcef9e73", "## 8. Test plan\x1b\x02", "unverified", "published"},
		{"old", "superseded\x01", "unverified", "superseded"},
	})
	c := NewDoctorHandlers(db).checkMemoryTextDamage(context.Background())
	require.Equal(t, "WARNING", c.Status, c.Message)
	require.Contains(t, c.Message, "3 of 4 chunks examined hold damaged text (1 live")
	require.Len(t, c.Items, 1+1, "one live id plus the remedy line")
	require.True(t, strings.HasPrefix(c.Items[0], "bcef9e73 "), "items name the live chunk id: %v", c.Items)
	require.NotContains(t, strings.Join(c.Items, "\n"), "Test plan", "items carry ids, never content")
}

func TestMemoryTextDamage_OnlyRefutedDamageIsOK(t *testing.T) {
	db := memoryChunksDB(t, [][4]string{
		{"277f4def", "x\x0by", "refuted", "published"},
		{"clean", "plain", "unverified", "published"},
	})
	c := NewDoctorHandlers(db).checkMemoryTextDamage(context.Background())
	require.Equal(t, "OK", c.Status, c.Message)
	require.Contains(t, c.Message, "1 of 2 chunks examined hold damaged text (0 live")
}

// onWait runs do when somebody starts to wait on the context, which verdict does
// after it has joined a sweep. Without it the sweep could end before the join,
// and verdict then rightly started a second one (the publish of 2027.1.0).
type onWait struct {
	context.Context
	do func()
}

func (c *onWait) Done() <-chan struct{} {
	c.do()
	return nil
}

// GitHub #1595: with 480,653 chunks the sweep never fitted its 10 seconds, so
// the verdict changed from run to run (operator's host, 2026-12-28). A sweep
// that is not ready goes on; the doctor joins it, and reports the last complete
// one, with its date, until then.
func TestMemoryTextDamage_AnUnfinishedSweepGoesOnAndIsJoined(t *testing.T) {
	started, finish := make(chan struct{}, 4), make(chan memory.TextDamageScan)
	s := &memoryTextDamageSweeps{budget: 20 * time.Millisecond, read: func(ctx context.Context) (memory.TextDamageScan, error) {
		started <- struct{}{}
		select {
		case scan := <-finish:
			return scan, nil
		case <-ctx.Done():
			return memory.TextDamageScan{}, ctx.Err()
		}
	}}

	// The caller goes away; the sweep does not.
	ctx, cancel := context.WithCancel(context.Background())
	c := s.verdict(ctx)
	cancel()
	require.Equal(t, "WARNING", c.Status, "an unfinished first sweep is never OK: %s", c.Message)
	require.Contains(t, c.Message, "run the doctor again")

	// The next run joins the same sweep and has its verdict.
	s.budget = 10 * time.Second
	joined := &onWait{Context: context.Background(), do: func() {
		go func() { finish <- memory.TextDamageScan{Total: 480653, Examined: 480653} }()
	}}
	c = s.verdict(joined)
	require.Equal(t, "OK", c.Status, c.Message)
	require.Contains(t, c.Message, "0 of 480653 chunks examined")
	require.Len(t, started, 1, "one sweep served both runs")

	// Later runs sweep again; while that is not ready, the last verdict stands, dated.
	s.budget = 20 * time.Millisecond
	c = s.verdict(context.Background())
	require.Equal(t, "OK", c.Status, c.Message)
	require.Contains(t, c.Message, "0 of 480653 chunks examined")
	require.Contains(t, c.Message, "complete sweep of "+time.Now().UTC().Format("2006-01-02"))
	finish <- memory.TextDamageScan{Total: 2, Examined: 2, Damaged: 1, Live: 1, LiveIDs: []string{"x (p1)"}}
	require.Eventually(t, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.running == nil
	}, 5*time.Second, time.Millisecond)
	require.Equal(t, 2, s.last.Examined)
}

// The wait and the sweep may end together. The sweep has ended then, and the
// verdict must not call it a running one (review of GitHub #1595).
func TestMemoryTextDamage_ASweepThatEndsWithTheWaitHasEnded(t *testing.T) {
	s := &memoryTextDamageSweeps{read: func(context.Context) (memory.TextDamageScan, error) {
		return memory.TextDamageScan{Examined: 1, Total: 1}, nil
	}}
	done := make(chan struct{})
	s.sweep(context.Background(), done)
	require.NotContains(t, s.conclude(done).Message, "running")

	require.Contains(t, s.conclude(make(chan struct{})).Message, "a newer one is running")
}

func TestMemoryTextDamage_AFailedSweepIsAnError(t *testing.T) {
	fail := false
	s := &memoryTextDamageSweeps{budget: 10 * time.Second, read: func(context.Context) (memory.TextDamageScan, error) {
		if fail {
			return memory.TextDamageScan{}, errors.New("no such table")
		}
		return memory.TextDamageScan{Examined: 1, Total: 1}, nil
	}}
	require.Equal(t, "OK", s.verdict(context.Background()).Status)
	// An older good result does not hide the failure.
	fail = true
	c := s.verdict(context.Background())
	require.Equal(t, "ERROR", c.Status)
	require.Contains(t, c.Message, "no such table")
}
