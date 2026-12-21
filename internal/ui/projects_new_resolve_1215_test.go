package ui

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/registry"
)

// GitHub #1215 (registry design §13; found at production, operator
// 2026-12-21: a project created from a template in the console showed
// "Configuration valid" red on its setup page). The console's form now leaves
// a project that resolves, or none, through the same templates.Settle as the
// API. Lower because: the browser shows this handler's page; the reload and
// the registry decide it, and they are stubbed.

// seedingReloader registers the project on reload, without its swarm.
type seedingReloader struct {
	reg   *registry.Registry
	calls int
}

func (r *seedingReloader) Reload() error {
	r.calls++
	registry.SeedForTest(r.reg, map[string]*registry.Project{"myproject": {ID: "myproject", SwarmID: "missing-swarm", DefaultWorkflowID: "wf"}})
	return nil
}

func TestProjectsCreateFromTemplate1215_UnresolvedIsRefusedAndRemoved(t *testing.T) {
	srv, configsDir := templateRig(t)
	reg := registry.New()
	srv.projectReg = reg
	reloader := &seedingReloader{reg: reg}
	WithConfigReloader(reloader)(srv)

	form := url.Values{"slug": {"alpha"}, "p_projectId": {"myproject"}}
	req := httptest.NewRequest(http.MethodPost, "/ui/projects/new", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rr := httptest.NewRecorder()
	srv.ProjectsCreateFromTemplate(rr, req)

	require.Equal(t, http.StatusUnprocessableEntity, rr.Code, rr.Body.String())
	require.Contains(t, rr.Body.String(), "missing-swarm", "the page does not say why")
	_, err := os.Stat(filepath.Join(configsDir, "projects/myproject.yaml"))
	require.True(t, os.IsNotExist(err), "the unresolved project's file was left")
	require.Equal(t, 2, reloader.calls, "no reload after the file was removed")
}

// boundedStub answers the console's bounded reload with a fixed outcome.
type boundedStub struct {
	outcome config.ReloadOutcome
	err     error
}

func (b boundedStub) Reload() error { return b.err }
func (b boundedStub) TryReload(time.Duration) (config.ReloadOutcome, error) {
	return b.outcome, b.err
}

func postCreate(t *testing.T, srv *Server) *httptest.ResponseRecorder {
	t.Helper()
	form := url.Values{"slug": {"alpha"}, "p_projectId": {"myproject"}}
	req := httptest.NewRequest(http.MethodPost, "/ui/projects/new", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rr := httptest.NewRecorder()
	srv.ProjectsCreateFromTemplate(rr, req)
	return rr
}

// A blocked or deferred reload is a "warning": the project is kept, pending
// (code review 03d9 M2: the console path's own mapping).
func TestProjectsCreateFromTemplate1215_WarningKeepsTheProject(t *testing.T) {
	for _, outcome := range []config.ReloadOutcome{config.ReloadBlocked, config.ReloadDeferred} {
		srv, configsDir := templateRig(t)
		srv.projectReg = registry.New()
		WithConfigReloader(boundedStub{outcome: outcome})(srv)
		rr := postCreate(t, srv)
		require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
		_, err := os.Stat(filepath.Join(configsDir, "projects/myproject.yaml"))
		require.NoError(t, err, "a pending create's file was removed (outcome %v)", outcome)
	}
}

// A reload that fails with and without the files: the configuration is
// named as the cause, the file removed, and no terminal advice.
func TestProjectsCreateFromTemplate1215_BrokenTreeIsNamed(t *testing.T) {
	srv, configsDir := templateRig(t)
	srv.projectReg = registry.New()
	WithConfigReloader(boundedStub{outcome: config.ReloadFailed, err: errors.New("parse swarms/other.md: bad yaml")})(srv)
	rr := postCreate(t, srv)
	require.Equal(t, http.StatusUnprocessableEntity, rr.Code, rr.Body.String())
	body := rr.Body.String()
	require.Contains(t, body, "not caused by this template")
	require.Contains(t, body, "other.md")
	require.NotContains(t, body, "vornikctl config reload-status")
	_, err := os.Stat(filepath.Join(configsDir, "projects/myproject.yaml"))
	require.True(t, os.IsNotExist(err))
}
