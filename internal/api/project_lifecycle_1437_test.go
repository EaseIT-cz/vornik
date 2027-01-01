package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/auth"
	"vornik.io/vornik/internal/projectarchive"
	"vornik.io/vornik/internal/registry"
)

// lifecycle1437 is project alpha in a temp dir behind the real lifecycle
// service and sweeper: a deletion really removes its file.
func lifecycle1437(t *testing.T) (svc *projectarchive.LifecycleService, reg *registry.Registry, file string) {
	t.Helper()
	dir := t.TempDir()
	file = filepath.Join(dir, "projects", "alpha.yaml")
	require.NoError(t, os.MkdirAll(filepath.Dir(file), 0o755))
	require.NoError(t, os.WriteFile(file, []byte("projectId: alpha\n"), 0o600))
	reg = registry.New()
	registry.SeedForTest(reg, map[string]*registry.Project{"alpha": {ID: "alpha", Lifecycle: registry.ProjectLifecycle{
		Status: "archived", ScheduledDeleteAt: "2020-01-01T00:00:00Z"}}})
	sw := projectarchive.NewSweeper(projectarchive.Config{Registry: reg, ConfigDir: dir, Logger: zerolog.Nop()})
	ctx, stop := context.WithCancel(context.Background())
	t.Cleanup(stop)
	return &projectarchive.LifecycleService{
		ConfigDir: dir,
		Patcher:   func(c []byte, _ []projectarchive.PatchOp) ([]byte, error) { return c, nil },
		// The sweeper starts with the first change, so that its first pass is
		// the request's.
		Reload:  func(context.Context) error { go sw.Run(ctx); return nil },
		Sweeper: sw,
	}, reg, file
}

// GitHub #1437: the REST routes answered a project's own key. Archive stops a
// project's work and delete-now wipes its rows, files and definition.
func TestProjectLifecycle1437_AProjectsKeyMayNot(t *testing.T) {
	for _, act := range []string{"archive", "unarchive", "delete-now"} {
		t.Run(act, func(t *testing.T) {
			svc, reg, file := lifecycle1437(t)
			reloads := 0
			svc.Reload = func(context.Context) error { reloads++; return nil }
			svc.Sweeper = nil
			h := newHarness466With(t, []string{staticKey495}, WithArchiveService(svc))
			h.srv.projectRegistry = reg
			h.srv.deleteNowWait = 1
			for name, key := range map[string]string{"the project's key": h.projectKey, "an unscoped key": staticKey495} {
				code, body := h.do(t, http.MethodPost, "/api/v1/projects/alpha/"+act, key, "")
				require.Equal(t, http.StatusForbidden, code, "%s: %s", name, body)
				require.Contains(t, body, "administrator")
			}
			require.Zero(t, reloads, "nothing was written")
			require.FileExists(t, file)

			code, body := h.do(t, http.MethodPost, "/api/v1/projects/alpha/"+act, adminKey466, "")
			require.Less(t, code, 300, body)
			require.Equal(t, 1, reloads)
		})
	}
}

func TestProjectLifecycle1437_WhoDeletes(t *testing.T) {
	session := func(role, project string) func(*http.Request) *http.Request {
		return func(r *http.Request) *http.Request {
			return r.WithContext(sessionRequest(role, []string{project}).Context())
		}
	}
	for name, c := range map[string]struct {
		as  func(*http.Request) *http.Request
		may bool
	}{
		"a member's session":           {session(auth.RoleUser, "alpha"), false},
		"a managed instance's owner":   {session(auth.RoleTenantAdmin, "*"), true},
		"an administrator's session":   {session(auth.RoleAdmin, "*"), true},
		"an installation with no auth": {authDisabledReq, true},
	} {
		t.Run(name, func(t *testing.T) {
			svc, reg, file := lifecycle1437(t)
			s := &Server{logger: zerolog.Nop(), projectRegistry: reg, archiveService: svc}
			rec := httptest.NewRecorder()
			s.apiV1ProjectsHandler(rec, c.as(httptest.NewRequest(http.MethodPost, "/api/v1/projects/alpha/delete-now", nil)))
			_, err := os.Stat(file)
			require.Equal(t, c.may, os.IsNotExist(err), "%d %s", rec.Code, rec.Body)
			if !c.may {
				require.Equal(t, http.StatusForbidden, rec.Code)
			}
		})
	}
}
