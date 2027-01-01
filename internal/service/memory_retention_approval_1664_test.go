package service

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/approverdevice"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/retention"
	"vornik.io/vornik/internal/storage"
)

// GitHub #1664: unused memory is deleted only when a person approved it on the
// phone AND the project's policy still says so. The deletion itself was tested
// (internal/memory/idle_retention_integration_test.go, on PostgreSQL); the
// check of the policy before it never ran. The database here is a mock that
// refuses every statement a case does not name, so "nothing was deleted" means
// that no statement was sent.

const (
	idleProject = "shop"
	idleOn      = "retention:\n  memory_require_approval: true\n  memory_idle_days: 400\n"
)

type idleFixture struct {
	c       *Container
	mock    sqlmock.Sqlmock
	configs string
}

// policy writes the project with this retention section and loads it; an empty
// text removes the project.
func (f *idleFixture) policy(t *testing.T, section string) {
	t.Helper()
	path := filepath.Join(f.configs, "projects", idleProject+".yaml")
	if section == "" {
		require.NoError(t, os.Remove(path))
	} else {
		require.NoError(t, os.WriteFile(path, []byte("projectId: "+idleProject+"\nswarmId: s\ndefaultWorkflowId: w\n"+section), 0o600))
	}
	require.NoError(t, f.c.Registry.Load(f.configs))
	require.Equal(t, section != "", f.c.Registry.GetProject(idleProject) != nil)
}

func newIdleFixture(t *testing.T, phones bool) *idleFixture {
	t.Helper()
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	f := &idleFixture{mock: mock, configs: t.TempDir(), c: &Container{Logger: zerolog.Nop(), DB: db, Registry: registry.New()}}
	if phones {
		f.c.repos = &storage.Repositories{ApproverDevices: sqlite.NewApproverDeviceRepository(sqlitetest.File(t, "phones.db").DB)}
	}
	for name, body := range map[string]string{
		"swarms/s.md":    "---\nswarmId: s\nroles:\n  - name: worker\n    runtime:\n      image: test-image\n---\n",
		"workflows/w.md": "---\nworkflowId: w\nentrypoint: run\nsteps:\n  run:\n    type: agent\n    role: worker\n    prompt: \"do work\"\n    on_success: done\nterminals:\n  done:\n    status: COMPLETED\n---\n",
		// Keeps the registry loadable when the project itself goes.
		"projects/other.yaml": "projectId: other\nswarmId: s\ndefaultWorkflowId: w\n",
	} {
		path := filepath.Join(f.configs, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
		require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
	}
	f.policy(t, idleOn)
	return f
}

func (f *idleFixture) file() {
	f.c.fileMemoryRetentionRequests(context.Background(), retention.New(f.c.DB, zerolog.Nop()), f.c.Registry.GetProject(idleProject))
}

// asked lets the sweep find one idle note and file its question.
func (f *idleFixture) asked(t *testing.T) *persistence.AgentApprovalRequestRow {
	t.Helper()
	old := time.Now().UTC().AddDate(0, 0, -900)
	f.mock.ExpectQuery("FROM project_memory_chunks WHERE project_id").WithArgs(idleProject, sqlmock.AnyArg()).WillReturnRows(
		sqlmock.NewRows([]string{"id", "source_name", "content", "content_hash", "created_at", "last_used_at", "expires_at"}).
			AddRow("note-1", "stock.md", "The winter tyres", "hash-1", old, nil, old.AddDate(0, 0, 30)))
	f.file()
	require.NoError(t, f.mock.ExpectationsWereMet())
	rows, err := f.c.repos.ApproverDevices.ListRecentByNamespace(context.Background(), "memory:"+idleProject, time.Time{})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, persistence.ApprovalPending, rows[0].Status)
	return f.request(t, rows[0].ID)
}

func (f *idleFixture) request(t *testing.T, id string) *persistence.AgentApprovalRequestRow {
	t.Helper()
	r, err := f.c.repos.ApproverDevices.GetRequest(context.Background(), id)
	require.NoError(t, err)
	return r
}

func (f *idleFixture) approve(r *persistence.AgentApprovalRequestRow) error {
	return f.c.approverDeviceService().Decide(context.Background(), &approverdevice.Device{ID: "phone"}, r.ID, r.RenderedSHA256, true)
}

func TestMemoryRetentionApproval_DeletesTheApprovedNote_1664(t *testing.T) {
	f := newIdleFixture(t, true)
	r := f.asked(t)

	ids := func(id string) *sqlmock.Rows { return sqlmock.NewRows([]string{"id"}).AddRow(id) }
	f.mock.ExpectBegin()
	f.mock.ExpectQuery(regexp.QuoteMeta("SELECT id FROM project_memory_chunks")+".*id='note-1' AND content_hash='hash-1'").
		WithArgs(idleProject, sqlmock.AnyArg(), sqlmock.AnyArg()).WillReturnRows(ids("note-1"))
	f.mock.ExpectExec("DELETE FROM data_subject_links").WillReturnResult(sqlmock.NewResult(0, 0))
	f.mock.ExpectQuery("FROM entity_mentions").WillReturnRows(sqlmock.NewRows([]string{"id"}))
	f.mock.ExpectQuery("DELETE FROM project_memory_chunks.*id='note-1'").
		WithArgs(idleProject, sqlmock.AnyArg(), sqlmock.AnyArg()).WillReturnRows(ids("note-1"))
	f.mock.ExpectExec("UPDATE knowledge_edges").WillReturnResult(sqlmock.NewResult(0, 0))
	f.mock.ExpectCommit()

	require.NoError(t, f.approve(r))
	require.NoError(t, f.mock.ExpectationsWereMet())
	got := f.request(t, r.ID)
	require.NotNil(t, got.AppliedAt)
	require.Empty(t, got.ApplyError)
}

func TestMemoryRetentionApproval_AChangedPolicyKeepsTheNote_1664(t *testing.T) {
	for name, section := range map[string]string{
		"the project is gone":                     "",
		"no retention policy":                     "displayName: Shop\n",
		"approval is no longer how notes go":      "retention:\n  memory_require_approval: false\n  memory_idle_days: 400\n",
		"notes may stay unused for longer":        "retention:\n  memory_require_approval: true\n  memory_idle_days: 500\n",
		"the window went back to the default 365": "retention:\n  memory_require_approval: true\n",
	} {
		t.Run(name, func(t *testing.T) {
			f := newIdleFixture(t, true)
			r := f.asked(t)
			f.policy(t, section)
			// Another error would be tried again until the policy happened to match.
			require.ErrorIs(t, f.approve(r), approverdevice.ErrPermanent)
			require.NoError(t, f.mock.ExpectationsWereMet())
			require.Contains(t, f.request(t, r.ID).ApplyError, "memory retention policy changed")
		})
	}
}

func TestMemoryRetentionApproval_RefusesWhatItCannotCheck_1664(t *testing.T) {
	ctx := context.Background()
	f := newIdleFixture(t, true)
	good := *f.asked(t)
	good.Status, good.DecidedByDevice = persistence.ApprovalApproved, "phone"

	unreadable := good
	unreadable.Rendered = []byte("{")
	require.ErrorIs(t, f.c.applyMemoryRetention(ctx, unreadable), approverdevice.ErrPermanent)
	require.ErrorIs(t, (&Container{Logger: zerolog.Nop(), DB: f.c.DB}).applyMemoryRetention(ctx, good), approverdevice.ErrPermanent, "no registry")
	require.ErrorIs(t, (&Container{Logger: zerolog.Nop(), Registry: f.c.Registry}).applyMemoryRetention(ctx, good), approverdevice.ErrPermanent, "no database")

	pending := good
	pending.Status = persistence.ApprovalPending
	require.Error(t, f.c.applyMemoryRetention(ctx, pending), "nobody approved it")
	require.NoError(t, f.mock.ExpectationsWereMet())
}

func TestMemoryRetentionApproval_AsksNobodyWithoutPhonesOrPolicy_1664(t *testing.T) {
	// The sweep logs a failed statement and goes on, so the log says whether one
	// was tried.
	var log bytes.Buffer
	noPhones := newIdleFixture(t, false)
	noPhones.c.Logger = zerolog.New(&log)
	noPhones.file()
	require.Contains(t, log.String(), "phone approval service unavailable")
	require.Equal(t, 1, strings.Count(log.String(), "\n"), log.String())

	log.Reset()
	off := newIdleFixture(t, true)
	off.c.Logger = zerolog.New(&log)
	off.policy(t, "displayName: Shop\n")
	off.file()
	require.Empty(t, log.String())
	rows, err := off.c.repos.ApproverDevices.ListRecentByNamespace(context.Background(), "memory:"+idleProject, time.Time{})
	require.NoError(t, err)
	require.Empty(t, rows)
}
