package ui

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/admin"
	"vornik.io/vornik/internal/auth"
	"vornik.io/vornik/internal/projectarchive"
	"vornik.io/vornik/internal/registry"
)

// GitHub #1437, found by review on 2026-12-26: whoever had a project could
// archive it, wipe it with "Delete now", rewrite its brief and start its setup
// wizard. The project's other settings already asked for an administrator.

// project1437 is a project in a temp dir behind the real console handler,
// lifecycle service and sweeper, so a deletion really removes its file.
func project1437(t *testing.T) (s *Server, dir string) {
	t.Helper()
	dir = t.TempDir()
	seedProjectFixture(t, dir, "p1")
	reg := registry.New()
	require.NoError(t, reg.Load(dir))
	reload := func(context.Context) error { return reg.Load(dir) }
	sw := projectarchive.NewSweeper(projectarchive.Config{Registry: reg, ConfigDir: dir, Reload: reload, Logger: zerolog.Nop()})
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); sw.Run(ctx) }()
	t.Cleanup(func() { stop(); <-done })
	lc := &projectarchive.LifecycleService{ConfigDir: dir, Patcher: LifecyclePatcher(), Reload: reload, Sweeper: sw}
	return NewServer(WithProjectRegistry(reg), WithConfigReloader(&reloadingReg{reg: reg, dir: dir}),
		WithArchiveLifecycle(&LifecycleServiceAdapter{Service: lc}), WithArchiveSweeper(sw)), dir
}

// caller1437 makes a request as one kind of caller; "" is an installation
// without sign-in.
func caller1437(role, method, path string, form url.Values) *http.Request {
	if role == "" {
		return withForm1437(withAuthOff(httptest.NewRequest(method, path, nil)), form)
	}
	scope := "p1"
	if role != auth.RoleUser {
		scope = "*"
	}
	r := sessionRequest1212(method, path, role, scope)
	if role == auth.RoleAdmin { // what the daemon's admin.Middleware adds
		r = r.WithContext(admin.ContextWithAdmin(r.Context(), "test-admin"))
	}
	return withForm1437(r, form)
}

func withForm1437(r *http.Request, form url.Values) *http.Request {
	r.Form, r.PostForm = form, form
	return r
}

func TestProject1437_OnlyAnAdministratorArchivesAndDeletes(t *testing.T) {
	for name, c := range map[string]struct {
		role string
		may  bool
	}{
		"a member":                     {auth.RoleUser, false},
		"an administrator":             {auth.RoleAdmin, true},
		"a managed instance's owner":   {auth.RoleTenantAdmin, true},
		"an installation with no auth": {"", true},
	} {
		t.Run(name, func(t *testing.T) {
			s, dir := project1437(t)
			file := filepath.Join(dir, "projects", "p1.yaml")
			post := func(role, act string) int {
				return serve1212(s, caller1437(role, http.MethodPost, "/projects/p1/"+act, url.Values{})).Code
			}
			page := func() string {
				rec := serve1212(s, caller1437(c.role, http.MethodGet, "/projects/p1/settings", nil))
				require.Equal(t, http.StatusOK, rec.Code)
				return rec.Body.String()
			}
			archived := func() bool { return s.projectReg.GetProject("p1").IsArchived() }
			want := http.StatusForbidden
			if c.may {
				want = http.StatusSeeOther
			}

			assert.Equal(t, c.may, strings.Contains(page(), `action="/ui/projects/p1/archive"`), "the archive button")
			assert.Equal(t, want, post(c.role, "archive"))
			assert.Equal(t, c.may, archived())

			if !archived() {
				require.Equal(t, http.StatusSeeOther, post("", "archive"))
			}
			body := page()
			require.Contains(t, body, "Project archived")
			assert.Equal(t, c.may, strings.Contains(body, `action="/ui/projects/p1/unarchive"`), "the restore button")
			assert.Equal(t, c.may, strings.Contains(body, `action="/ui/projects/p1/delete-now"`), "the delete button")
			assert.Equal(t, want, post(c.role, "unarchive"))
			assert.Equal(t, !c.may, archived())

			if !archived() {
				require.Equal(t, http.StatusSeeOther, post("", "archive"))
			}
			assert.Equal(t, want, post(c.role, "delete-now"))
			_, err := os.Stat(file)
			assert.Equal(t, c.may, os.IsNotExist(err), "the project's file")
		})
	}
}

func TestProject1437_OnlyAnAdministratorSavesTheBriefAndStartsTheWizard(t *testing.T) {
	form := url.Values{"displayName": {"P1"}, "description": {"PLANTED"}, "goal": {"g"}, "audience": {"a"}, "successCriteria": {"s"}}
	for name, c := range map[string]struct {
		role string
		may  bool
	}{
		"a member":                     {auth.RoleUser, false},
		"a managed instance's owner":   {auth.RoleTenantAdmin, true},
		"an administrator":             {auth.RoleAdmin, true},
		"an installation with no auth": {"", true},
	} {
		t.Run(name, func(t *testing.T) {
			s, _ := project1437(t)
			rec := serve1212(s, caller1437(c.role, http.MethodGet, "/projects/p1/brief", nil))
			require.Equal(t, http.StatusOK, rec.Code)
			assert.Equal(t, c.may, strings.Contains(rec.Body.String(), "Create brief\n"), "the save button")

			rec = serve1212(s, caller1437(c.role, http.MethodPost, "/projects/p1/brief", form))
			assert.Equal(t, c.may, rec.Code == http.StatusOK, rec.Code)
			assert.Equal(t, c.may, s.projectReg.GetProject("p1").Description == "PLANTED")

			// Past the check, the wizard refuses this project for a reason of
			// its own: a brief alone does not turn on autonomy.
			rec = serve1212(s, caller1437(c.role, http.MethodPost, "/projects/p1/wizard", url.Values{}))
			require.Equal(t, http.StatusForbidden, rec.Code)
			assert.Equal(t, c.may, strings.Contains(rec.Body.String(), "autonomy.enabled"), rec.Body.String())
		})
	}
}
