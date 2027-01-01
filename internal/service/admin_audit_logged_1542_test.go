package service

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/storage"
)

type fullAudit1542 struct {
	persistence.AdminAuditRepository
}

func (fullAudit1542) Insert(context.Context, *persistence.AdminAuditEntry) error {
	return errors.New("no space left on device")
}

// GitHub #1542: 57 callers drop the error of an audit insert, so a failed row
// left no trace anywhere.
func TestLoggedAdminAudit_AFailedRowIsInTheLog(t *testing.T) {
	var log bytes.Buffer
	a := loggedAdminAudit{fullAudit1542{}, zerolog.New(&log)}
	err := a.Insert(context.Background(), &persistence.AdminAuditEntry{Principal: "console:u1", Source: "ui",
		Action: "reminder.cancelled", Target: "rem_1", After: `{"text":"call the clinic"}`})
	if err == nil || !strings.Contains(log.String(), "reminder.cancelled") || !strings.Contains(log.String(), "console:u1") {
		t.Fatalf("err %v, log %q", err, log.String())
	}
	if strings.Contains(log.String(), "clinic") {
		t.Fatal("the log holds the record's content")
	}
}

// Every place that builds the repositories wires it: the rebuild for the metrics
// handle makes a fresh, unwrapped set.
func TestLoggedAdminAudit_EveryBuildOfTheRepositoriesWiresIt(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	builds, wired := 0, 0
	for _, f := range files {
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasSuffix(f, "_test.go") {
			builds += strings.Count(string(src), "c.repos = storage.Build(")
			wired += strings.Count(string(src), "\tc.logAuditFailures()")
		}
	}
	if builds == 0 || wired != builds {
		t.Fatalf("%d builds of the repositories, %d wired", builds, wired)
	}
	c := &Container{repos: &storage.Repositories{AdminAudit: fullAudit1542{}}}
	c.logAuditFailures()
	if _, ok := c.repos.AdminAudit.(loggedAdminAudit); !ok {
		t.Fatalf("the audit repository is %T", c.repos.AdminAudit)
	}
}

type ctxAudit1542 struct {
	persistence.AdminAuditRepository
	stored int
}

func (a *ctxAudit1542) Insert(ctx context.Context, _ *persistence.AdminAuditEntry) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	a.stored++
	return nil
}

// A key was made, the client hung up, and the row was refused with the
// request's context: a live key that no record told of (review of the batch,
// 2026-12-27).
func TestLoggedAdminAudit_ACallerThatHangsUpIsRecorded(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	repo := &ctxAudit1542{}
	if err := (loggedAdminAudit{repo, zerolog.Nop()}).Insert(ctx, &persistence.AdminAuditEntry{Action: "key.create"}); err != nil || repo.stored != 1 {
		t.Fatalf("stored %d, err %v", repo.stored, err)
	}
}
