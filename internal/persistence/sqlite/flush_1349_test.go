package sqlite

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// TestFlushedWrites1349: the writes that stand for a promise outside the
// database sync the write-ahead log before they return, and at that moment the
// change is committed. The daemon opens with synchronous(NORMAL) since GitHub
// #1349, so nothing else would put them on disk.
func TestFlushedWrites1349(t *testing.T) {
	ctx := context.Background()
	cfg := FixtureConfig(filepath.Join(t.TempDir(), "flush.db"))
	cfg.NoSync = false // as the daemon opens it
	db, err := Connect(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}

	var synced []string
	seen := func(q string) (s string) {
		if err := db.QueryRowContext(ctx, q).Scan(&s); err != nil {
			t.Errorf("%s: %v", q, err)
		}
		return s
	}
	watch := ""
	syncFile = func(f *os.File) error {
		if f.Name() != cfg.Path+"-wal" {
			t.Errorf("synced %s, want the write-ahead log", f.Name())
		}
		synced = append(synced, seen(watch))
		return f.Sync()
	}
	defer func() { syncFile = (*os.File).Sync }()
	expect := func(step string, werr error, want string) {
		t.Helper()
		if werr != nil {
			t.Fatalf("%s: %v", step, werr)
		}
		if len(synced) != 1 || synced[0] != want {
			t.Errorf("%s: at the sync the store read %q, want one sync at %q", step, synced, want)
		}
		synced = nil
	}

	now := time.Now().UTC()
	journal := NewApplyJournalRepository(db.DB)
	watch = `SELECT state || progress FROM config_apply_journal`
	expect("Prepare", journal.Prepare(ctx, &persistence.ConfigApplyJournal{ID: "j", ProposalID: "p", OpDigest: "d", DeploymentRoot: "/r",
		Ops: []persistence.JournalOp{{Path: "a.yaml"}}}), persistence.JournalStatePrepared+"[]")
	expect("AppendProgress", journal.AppendProgress(ctx, "j", "a.yaml"), persistence.JournalStatePrepared+`["a.yaml"]`)
	expect("Transition", journal.Transition(ctx, "j", persistence.JournalStatePrepared, persistence.JournalStateVerifying, persistence.JournalPatch{}),
		persistence.JournalStateVerifying+`["a.yaml"]`)
	if _, err := db.ExecContext(ctx, `INSERT INTO control_plane_proposals (id, project_id, kind, blast_radius, title, status, proposed_by, created_at)
		VALUES ('p', 'x', 'config', 'project', 't', 'APPROVED', 'a', ?)`, sqliteTime(now)); err != nil {
		t.Fatal(err)
	}
	expect("MarkAppliedWithLedger", journal.MarkAppliedWithLedger(ctx, persistence.JournalLedgerCommit{JournalID: "j", ProposalID: "p",
		To: persistence.JournalStateApplied, AppliedBy: "a"}), persistence.JournalStateApplied+`["a.yaml"]`)

	tokens := NewMCPOAuthTokenRepository(db.DB)
	watch = `SELECT refresh_token FROM mcp_oauth_tokens`
	tok := &persistence.MCPOAuthToken{ProjectID: "p", ServerName: "s", RefreshToken: "one"}
	expect("token Upsert", tokens.Upsert(ctx, tok), "one")
	next := *tok
	next.RefreshToken = "two"
	_, err = tokens.SwapRefreshToken(ctx, "one", &next)
	expect("SwapRefreshToken", err, "two")

	if _, err := db.ExecContext(ctx, `INSERT INTO broker_actions (action_id, project_id, task_id, workflow_id, action_kind, tool, args_json, args_sha256, status, created_at, expires_at)
		VALUES ('a', 'p', 't', 'w', 'mail', 'mail.send', '{}', 'x', 'approved', ?, ?)`, sqliteTime(now), sqliteTime(now.Add(time.Hour))); err != nil {
		t.Fatal(err)
	}
	watch = `SELECT status FROM broker_actions`
	won, err := NewBrokerActionRepository(db.DB).ClaimForExecution(ctx, "a", now)
	expect("ClaimForExecution", err, "executing")
	if !won {
		t.Error("the claim was not won")
	}

	watch = `SELECT count(*) FROM api_keys WHERE revoked_at IS NOT NULL`
	if _, err := db.ExecContext(ctx, `INSERT INTO api_keys (id, project_id, name, key_hash, key_prefix, created_at) VALUES ('k', 'p', 'k', 'h', 'x', ?)`, sqliteTime(now)); err != nil {
		t.Fatal(err)
	}
	expect("APIKey Revoke", NewAPIKeyRepository(db.DB).Revoke(ctx, "k"), "1")

	if _, err := db.ExecContext(ctx, `INSERT INTO data_subjects (id, display_name, created_at, updated_at) VALUES ('s', 'S', ?, ?)`, sqliteTime(now), sqliteTime(now)); err != nil {
		t.Fatal(err)
	}
	watch = `SELECT count(*) FROM data_subjects`
	expect("DeleteSubject", NewDataSubjectRepository(db.DB).DeleteSubject(ctx, "s"), "0")

	// A failed sync does not undo the commit, so the caller must not read it as
	// "not claimed" or "the old token still counts".
	syncFile = func(*os.File) error { return errors.New("no space") }
	if _, err := db.ExecContext(ctx, `UPDATE broker_actions SET status = 'approved'`); err != nil {
		t.Fatal(err)
	}
	if won, err := NewBrokerActionRepository(db.DB).ClaimForExecution(ctx, "a", now); !won || err == nil {
		t.Errorf("claim with a failed sync = %v, %v; want true and the error", won, err)
	}
	third := next
	third.RefreshToken = "three"
	if won, err := tokens.SwapRefreshToken(ctx, "two", &third); !won || err == nil {
		t.Errorf("swap with a failed sync = %v, %v; want true and the error", won, err)
	}
}

// TestFlushLoop1349: the daemon's loop syncs what plain writes committed, leaves
// an idle disk alone, does not run twice at a time on a disk that stalls, does
// not hold up a writer meanwhile, and syncs once more when it is stopped.
func TestFlushLoop1349(t *testing.T) {
	ctx := context.Background()
	cfg := FixtureConfig(filepath.Join(t.TempDir(), "loop.db"))
	cfg.NoSync = false
	db, err := Connect(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	write := func() {
		t.Helper()
		if _, err := db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS n (v); INSERT INTO n VALUES (1)`); err != nil {
			t.Fatal(err)
		}
	}
	started, gate := make(chan struct{}, 100), make(chan struct{})
	var running, most atomic.Int32
	syncFile = func(*os.File) error {
		most.Store(max(most.Load(), running.Add(1)))
		defer running.Add(-1)
		started <- struct{}{}
		<-gate
		return nil
	}
	defer func() { syncFile = (*os.File).Sync }()
	stop, err := startFlushLoop(ctx, db.DB, 10*time.Millisecond, func(time.Duration, error) {})
	if err != nil {
		t.Fatal(err)
	}

	write()
	<-started // the disk stalls from here
	for range 20 {
		write() // returns although the sync has not
		time.Sleep(5 * time.Millisecond)
	}
	if n := len(started); n != 0 || most.Load() != 1 {
		t.Errorf("%d more syncs began while one was stalled, want none", n)
	}
	close(gate) // the disk answers again
	<-started   // and the writes made meanwhile are synced
	time.Sleep(200 * time.Millisecond)
	settled := len(started)
	time.Sleep(200 * time.Millisecond) // 20 rounds
	if n := len(started); n != settled {
		t.Errorf("%d syncs of an idle database, want none", n-settled)
	}
	for len(started) > 0 {
		<-started
	}
	write()
	stop()
	if len(started) == 0 {
		t.Error("stop did not sync the last write")
	}
	stop() // a second stop is harmless
}

// TestFlushSkipsOpenTransaction1349: a write that runs inside a caller's
// transaction does not sync, which would stall every writer behind the lock;
// the owner of the transaction does, once it has committed.
func TestFlushSkipsOpenTransaction1349(t *testing.T) {
	ctx := context.Background()
	cfg := FixtureConfig(filepath.Join(t.TempDir(), "tx.db"))
	cfg.NoSync = false
	db, err := Connect(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	syncs := 0
	syncFile = func(*os.File) error { syncs++; return nil }
	defer func() { syncFile = (*os.File).Sync }()
	err = flushed(ctx, db.DB, persistence.RunInTx(ctx, db.DB, func(x persistence.DBTX) error {
		if _, err := x.ExecContext(ctx, `CREATE TABLE n (v)`); err != nil {
			return err
		}
		err := flushCommits(ctx, x)
		if syncs != 0 {
			t.Error("synced while the transaction was open")
		}
		return err
	}))
	if err != nil || syncs != 1 {
		t.Errorf("syncs = %d, err = %v; want one after the commit", syncs, err)
	}
}
