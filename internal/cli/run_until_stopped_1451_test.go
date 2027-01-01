//go:build !windows

package cli

// GitHub #1451: a command with a fixed time limit lost its record when the
// limit ended it. Found on a production-size database, through the command.

import (
	"context"
	"errors"
	"os/signal"
	"strings"
	"syscall"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
)

// A signal cancels the context and nothing else does: it has no deadline.
func TestUntilStopped1451_EndsOnASignalOnly(t *testing.T) {
	t.Cleanup(func() { signal.Reset(syscall.SIGPIPE) })
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP} {
		if signal.Ignored(sig) { // the tests themselves run under nohup
			t.Logf("%s is ignored here, not tested", sig)
			continue
		}
		ctx, stop := untilStopped()
		if _, limited := ctx.Deadline(); limited {
			t.Fatal("the run has a time limit")
		}
		if err := ctx.Err(); err != nil {
			t.Fatal(err)
		}
		if err := syscall.Kill(syscall.Getpid(), sig); err != nil {
			t.Fatal(err)
		}
		select {
		case <-ctx.Done():
		case <-time.After(10 * time.Second):
			t.Fatalf("%s did not stop the run", sig)
		}
		// Again, while the run writes its record: this would end the test
		// process. (A second Ctrl-C is meant to.)
		if sig != syscall.SIGINT {
			if err := syscall.Kill(syscall.Getpid(), sig); err != nil {
				t.Fatal(err)
			}
			time.Sleep(50 * time.Millisecond)
		}
		if !signal.Ignored(syscall.SIGPIPE) {
			t.Error("a closed output pipe would end the run without its record")
		}
		stop()
	}
}

// Under nohup the parent ignores HUP; the command must not start to obey it.
func TestUntilStopped1451_AnIgnoredSignalStaysIgnored(t *testing.T) {
	if !signal.Ignored(syscall.SIGHUP) {
		signal.Ignore(syscall.SIGHUP)
		defer signal.Reset(syscall.SIGHUP)
	}
	ctx, stop := untilStopped()
	defer stop()
	if err := syscall.Kill(syscall.Getpid(), syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	if !signal.Ignored(syscall.SIGHUP) || ctx.Err() != nil {
		t.Error("HUP is no longer ignored")
	}
}

type stoppedPruner struct{ stop context.CancelFunc }

func (p stoppedPruner) PruneOrphanedEntities(ctx context.Context, _ string) (int, int, error) {
	p.stop()
	return 500, 40, ctx.Err()
}

// A prune stopped after its first batch has deleted 500 entities; the
// admin_audit row says so.
func TestPruneOrphaned1451_StoppedRunIsRecorded(t *testing.T) {
	db := sqlitetest.Memory(t)
	audit := sqlite.NewAdminAuditRepository(db.DB)
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	err := pruneAndRecord(ctx, stoppedPruner{stop}, audit, "p1451", nil, 900, 0)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("a stopped prune must exit with an error, got %v", err)
	}
	rows, err := audit.List(context.Background(), persistence.AdminAuditFilter{PageSize: 10})
	if err != nil || len(rows) != 1 {
		t.Fatalf("admin_audit rows: %d, %v", len(rows), err)
	}
	if got := rows[0].After; !strings.Contains(got, `"entities_deleted":500`) || !strings.Contains(got, `"completed":false`) {
		t.Errorf("the record does not say what was done: %s", got)
	}
}
