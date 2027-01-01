package ui

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/rs/zerolog"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
)

// #1783: on SQLite, opening a console page must not warn about a
// Postgres-only feature. The typed unsupported sentinels are the signal;
// any other error still warns.

func logBufferServer(opts ...ServerOption) (*Server, *bytes.Buffer) {
	var buf bytes.Buffer
	opts = append([]ServerOption{WithLogger(zerolog.New(&buf))}, opts...)
	return NewServer(opts...), &buf
}

func TestInbox_SQLiteWebWritesUnsupportedLogsNothing(t *testing.T) {
	db := sqlitetest.Memory(t)
	srv, buf := logBufferServer(WithWebWriteRepo(sqlite.NewWebWriteRepository(db.DB)))
	rec := httptest.NewRecorder()
	srv.Inbox(rec, httptest.NewRequest(http.MethodGet, "/ui/inbox", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("Inbox status = %d, want 200", rec.Code)
	}
	if bytes.Contains(buf.Bytes(), []byte(`"level":"warn"`)) {
		t.Fatalf("expected no warning on SQLite, got: %s", buf.String())
	}
}

// plainErrWebWriteRepo fails the one read the inbox makes.
type plainErrWebWriteRepo struct{ persistence.WebWriteRepo }

func (plainErrWebWriteRepo) ListPendingByProject(context.Context, []string) ([]*persistence.WebWriteAction, error) {
	return nil, errors.New("disk full")
}

func TestInbox_WebWriteGenericErrorStillWarns(t *testing.T) {
	srv, buf := logBufferServer(WithWebWriteRepo(plainErrWebWriteRepo{}))
	rec := httptest.NewRecorder()
	srv.Inbox(rec, httptest.NewRequest(http.MethodGet, "/ui/inbox", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("Inbox status = %d, want 200", rec.Code)
	}
	if !bytes.Contains(buf.Bytes(), []byte("pending web-write list failed")) {
		t.Fatalf("expected warning for generic error, got: %s", buf.String())
	}
}

func TestProjectDetail_SQLiteRemindersUnsupportedLogsNothing(t *testing.T) {
	db := sqlitetest.Memory(t)
	root := writeSwarmFixture(t)
	srv, _ := swarmEditServer(t, root)
	srv.reminderRepo = sqlite.NewReminderRepository(db.DB)
	var buf bytes.Buffer
	srv.logger = zerolog.New(&buf)
	rec := httptest.NewRecorder()
	srv.ProjectDetail(rec, httptest.NewRequest(http.MethodGet, "/projects/p1", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("ProjectDetail status = %d, want 200", rec.Code)
	}
	if bytes.Contains(buf.Bytes(), []byte(`"level":"warn"`)) {
		t.Fatalf("expected no warning on SQLite, got: %s", buf.String())
	}
}

type plainErrReminderRepo struct{ persistence.ReminderRepository }

func (plainErrReminderRepo) List(context.Context, persistence.ReminderListFilter) ([]*persistence.Reminder, error) {
	return nil, errors.New("disk full")
}

func TestProjectDetail_ReminderGenericErrorStillWarns(t *testing.T) {
	root := writeSwarmFixture(t)
	srv, _ := swarmEditServer(t, root)
	srv.reminderRepo = plainErrReminderRepo{}
	var buf bytes.Buffer
	srv.logger = zerolog.New(&buf)
	rec := httptest.NewRecorder()
	srv.ProjectDetail(rec, httptest.NewRequest(http.MethodGet, "/projects/p1", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("ProjectDetail status = %d, want 200", rec.Code)
	}
	if !bytes.Contains(buf.Bytes(), []byte("reminders list failed")) {
		t.Fatalf("expected warning for generic error, got: %s", buf.String())
	}
}

func TestReminders_SQLiteUnsupportedLogsNothing(t *testing.T) {
	db := sqlitetest.Memory(t)
	srv, buf := logBufferServer(WithReminderRepository(sqlite.NewReminderRepository(db.DB)))
	rec := httptest.NewRecorder()
	srv.Reminders(rec, httptest.NewRequest(http.MethodGet, "/ui/reminders", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("Reminders status = %d, want 200", rec.Code)
	}
	if bytes.Contains(buf.Bytes(), []byte(`"level":"warn"`)) {
		t.Fatalf("expected no warning on SQLite, got: %s", buf.String())
	}
}

func TestReminders_GenericErrorStillWarns(t *testing.T) {
	srv, buf := logBufferServer(WithReminderRepository(plainErrReminderRepo{}))
	rec := httptest.NewRecorder()
	srv.Reminders(rec, httptest.NewRequest(http.MethodGet, "/ui/reminders", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("Reminders status = %d, want 200", rec.Code)
	}
	if !bytes.Contains(buf.Bytes(), []byte("reminders could not be listed")) {
		t.Fatalf("expected warning for generic error, got: %s", buf.String())
	}
}
