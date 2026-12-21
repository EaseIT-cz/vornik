package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/registry"
)

// GitHub #1215 (registry design §13; found at production, operator
// 2026-12-21: a project created from a template showed "Configuration valid"
// red, because the console wrote the files and discarded the reload's
// result). The handler now leaves a project that resolves, or none, or says
// the reload is blocked. Each case drives it with a reload that behaves as
// the daemon's does in that state.
// Lower because: the console page renders this handler's answer; the reload
// and the registry are what decide it, and they are stubbed per state.

const resolveSwarmFile = "swarms/my-project-swarm.md"

// resolveServer is modelTemplateServer with a live registry and a reload hook.
func resolveServer(t *testing.T, reload func(s *Server, configsDir string) error) (*Server, string) {
	t.Helper()
	srv, configsDir := modelTemplateServer(t)
	srv.projectRegistry = registry.New()
	srv.reloadHook = func() error { return reload(srv, configsDir) }
	return srv, configsDir
}

// seedResolving makes my-project resolve in the live registry.
func seedResolving(s *Server) {
	registry.SeedSwarmsForTest(s.projectRegistry, map[string]*registry.Swarm{"my-project-swarm": {ID: "my-project-swarm"}})
	registry.SeedWorkflowsForTest(s.projectRegistry, map[string]*registry.Workflow{"wf": {ID: "wf"}})
	registry.SeedForTest(s.projectRegistry, map[string]*registry.Project{"my-project": {ID: "my-project", SwarmID: "my-project-swarm", DefaultWorkflowID: "wf"}})
}

func swarmFileExists(configsDir string) bool {
	_, err := os.Stat(filepath.Join(configsDir, resolveSwarmFile))
	return err == nil
}

func errorCode(t *testing.T, body string) string {
	t.Helper()
	var r struct {
		Error struct{ Code, Message string } `json:"error"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &r), body)
	return r.Error.Code
}

func TestCreateFromTemplate1215_Resolves(t *testing.T) {
	srv, configsDir := resolveServer(t, func(s *Server, _ string) error { seedResolving(s); return nil })
	rec := createFromTemplate(t, srv, "")
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	require.True(t, swarmFileExists(configsDir))
}

func TestCreateFromTemplate1215_ReloadedButUnresolved(t *testing.T) {
	reloads := 0
	srv, configsDir := resolveServer(t, func(s *Server, _ string) error {
		reloads++
		// The project registered, its swarm did not (the red case).
		registry.SeedForTest(s.projectRegistry, map[string]*registry.Project{"my-project": {ID: "my-project", SwarmID: "missing-swarm", DefaultWorkflowID: "wf"}})
		return nil
	})
	rec := createFromTemplate(t, srv, "")
	require.Equal(t, http.StatusUnprocessableEntity, rec.Code, rec.Body.String())
	require.Equal(t, "TEMPLATE_PROJECT_UNRESOLVED", errorCode(t, rec.Body.String()))
	require.Contains(t, rec.Body.String(), "missing-swarm")
	require.False(t, swarmFileExists(configsDir), "the unresolved project's files were left")
	require.Equal(t, 2, reloads, "the registry was not reloaded after the files were removed")
}

func TestCreateFromTemplate1215_TheTemplatesFilesBreakTheReload(t *testing.T) {
	srv, configsDir := resolveServer(t, func(_ *Server, dir string) error {
		if swarmFileExists(dir) {
			return errors.New("load failed: parse swarms/my-project-swarm.md: bad yaml")
		}
		return nil
	})
	rec := createFromTemplate(t, srv, "")
	require.Equal(t, http.StatusUnprocessableEntity, rec.Code, rec.Body.String())
	require.Equal(t, "TEMPLATE_PROJECT_UNRESOLVED", errorCode(t, rec.Body.String()))
	require.Contains(t, rec.Body.String(), "bad yaml")
	require.False(t, swarmFileExists(configsDir))
}

func TestCreateFromTemplate1215_TheTreeWasAlreadyBroken(t *testing.T) {
	srv, configsDir := resolveServer(t, func(*Server, string) error {
		return errors.New("load failed: parse swarms/someone-else.md: bad yaml")
	})
	rec := createFromTemplate(t, srv, "")
	require.Equal(t, http.StatusUnprocessableEntity, rec.Code, rec.Body.String())
	require.Equal(t, "CONFIG_DOES_NOT_LOAD", errorCode(t, rec.Body.String()))
	require.Contains(t, rec.Body.String(), "someone-else.md")
	require.Contains(t, rec.Body.String(), "not caused by this template")
	require.False(t, swarmFileExists(configsDir))
}

// A blocked activation is also returned as a failure (runCycle wraps it); the
// blocked branch must be checked first (review 8194 B2).
func TestCreateFromTemplate1215_BlockedActivationIsPending(t *testing.T) {
	srv, configsDir := resolveServer(t, func(*Server, string) error {
		return fmt.Errorf("validation failed: %w", &config.ActivationBlockedError{Reason: "a task of project x is running"})
	})
	rec := createFromTemplate(t, srv, "")
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), `"pending"`)
	require.Contains(t, rec.Body.String(), "a task of project x is running")
	require.True(t, swarmFileExists(configsDir), "a blocked create's files were removed")
}

// A removal that fails is named, and the answer says the project may exist.
func TestCreateFromTemplate1215_RemovalFails(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	var swarms string
	srv, _ := resolveServer(t, func(s *Server, dir string) error {
		swarms = filepath.Join(dir, "swarms")
		_ = os.Chmod(swarms, 0o555) // the file cannot be unlinked now
		registry.SeedForTest(s.projectRegistry, map[string]*registry.Project{"my-project": {ID: "my-project", SwarmID: "missing", DefaultWorkflowID: "wf"}})
		return nil
	})
	t.Cleanup(func() { _ = os.Chmod(swarms, 0o755) })
	rec := createFromTemplate(t, srv, "")
	require.Equal(t, http.StatusUnprocessableEntity, rec.Code, rec.Body.String())
	body := rec.Body.String()
	require.True(t, strings.Contains(body, resolveSwarmFile) && strings.Contains(body, "may exist"), body)
}

// A block landing between the two reloads cannot be attributed (code review
// 03d9 M1): the answer says so instead of blaming the template.
func TestCreateFromTemplate1215_BlockBetweenTheReloads(t *testing.T) {
	calls := 0
	srv, configsDir := resolveServer(t, func(*Server, string) error {
		calls++
		if calls == 1 {
			return errors.New("load failed: parse something")
		}
		return fmt.Errorf("validation failed: %w", &config.ActivationBlockedError{Reason: "a task is running"})
	})
	rec := createFromTemplate(t, srv, "")
	require.Equal(t, http.StatusUnprocessableEntity, rec.Code, rec.Body.String())
	require.Equal(t, "CONFIG_DOES_NOT_LOAD", errorCode(t, rec.Body.String()))
	require.Contains(t, rec.Body.String(), "cannot be told")
	require.False(t, swarmFileExists(configsDir))
}
