package service

// GitHub #976 (github-app-channel design, "Several Apps per install ..."
// amendment 2026-12-01, item 8). Found at production: the first housekeeping
// dry run (task_20261201114632_944c269c1e905443) had every forge call refused
// "Forge provider unavailable", because a use_registration block resolved
// only on the project a binding names, and housekeeping is a second project
// on the bound repository. The test loads an issues-only project of the
// template's shape, binds the repository to its review project, and lists
// issues through the daemon's own forge resolver against a stub GitHub.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/forge"
	"vornik.io/vornik/internal/github"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
	"vornik.io/vornik/internal/registry"
)

type stubGitHub976 struct {
	mu    sync.Mutex
	paths []string
}

func (s *stubGitHub976) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.paths = append(s.paths, r.Method+" "+r.URL.Path)
	s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/app/installations/"):
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"token":"ghs_stub","expires_at":"` + time.Now().Add(time.Hour).UTC().Format(time.RFC3339) + `"}`))
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/") && strings.HasSuffix(r.URL.Path, "/issues"):
		_, _ = w.Write([]byte(`[{"number":1,"title":"one","state":"open","html_url":"https://github.com` + strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/repos"), "/issues") + `/issues/1","labels":[],"user":{"login":"a"}}]`))
	default:
		http.NotFound(w, r)
	}
}

func (s *stubGitHub976) saw(p string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, x := range s.paths {
		if x == p {
			return true
		}
	}
	return false
}

// issuesOnlyProject976 is an operator project that does only issue work on
// one repository, the shape of the housekeeping template (which the
// Community export does not ship; github_app_976_housekeeping_test.go
// loads the template itself in the Enterprise tree).
func issuesOnlyProject976(id, repo string) string {
	return "projectId: \"" + id + "\"\ndisplayName: \"" + id + "\"\nswarmId: \"t976-swarm\"\ndefaultWorkflowId: \"t976-wf\"\n" +
		"forge:\n  provider: github\n  github:\n    use_registration: true\n  issues:\n    repos:\n      - \"" + repo + "\"\n    labels_enabled: true\n"
}

func loadIssuesOnly976(t *testing.T) *registry.Registry {
	t.Helper()
	dir := t.TempDir()
	for name, body := range map[string]string{
		"swarms/t976-swarm.md":             "---\nswarmId: \"t976-swarm\"\nroles:\n  - name: \"worker\"\n    runtime:\n      image: \"x:latest\"\n---\n",
		"workflows/t976-wf.md":             "---\nworkflowId: \"t976-wf\"\nentrypoint: \"step1\"\nsteps:\n  step1:\n    type: \"agent\"\n    role: \"worker\"\n    prompt: \"do work\"\n    on_success: \"done\"\nterminals:\n  done:\n    status: \"COMPLETED\"\n---\n",
		"projects/housekeeping.yaml":       issuesOnlyProject976("housekeeping", "Acme/Groomed"),
		"projects/housekeeping-other.yaml": issuesOnlyProject976("housekeeping-other", "Acme/Unbound"),
	} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	reg := registry.New()
	if err := reg.Load(dir); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"housekeeping", "housekeeping-other"} {
		if reg.GetProject(id) == nil {
			t.Fatalf("project %s did not load", id)
		}
	}
	return reg
}

func mustRead976(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestGitHubApp976_SecondProjectOnABoundRepositoryResolvesItsForge(t *testing.T) {
	ctx := context.Background()
	stub := &stubGitHub976{}
	srv := httptest.NewServer(stub)
	defer srv.Close()

	root := t.TempDir()
	cfgPath := filepath.Join(root, "config.yaml")
	cfg := "github_app_registration:\n  app_id: 7\n  owner: acme\n  private_key_path: " + writeKey(t) + "\n  api_base_url: " + srv.URL + "\n"
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	reg := loadIssuesOnly976(t)
	db := sqlitetest.Memory(t)
	repo := sqlite.NewGitHubAppBindingRepository(db.DB)
	b := newGitHubAppBindings(repo, cfgPath, "", nil, reg, nil, zerolog.Nop())
	registry.SetGitHubAppResolver(b.InstallationFor)
	registry.SetGitHubAppIssuesResolver(b.IssuesInstallationFor)
	defer registry.SetGitHubAppResolver(nil)
	defer registry.SetGitHubAppIssuesResolver(nil)

	if err := b.onInstallationEvent(ctx, github.InstallationEvent{DeliveryID: "d976", Account: "acme", InstallationID: 42, Action: "created",
		Added: []string{"Acme/Groomed"}}); err != nil {
		t.Fatal(err)
	}

	// One resolver for the whole test, as the daemon holds one: its cache
	// must follow the binding's state.
	res := newResolver(reg)
	p, err := res.ForgeProvider(ctx, "housekeeping")
	if err != nil {
		t.Fatalf("housekeeping's forge did not resolve beside the bound review project: %v", err)
	}
	list, err := p.(forge.IssueReader).ListIssues(ctx, "Acme/Groomed", forge.IssueFilter{State: "open"})
	if err != nil {
		t.Fatalf("list issues: %v", err)
	}
	if list.Scanned != 1 || !stub.saw("POST /app/installations/42/access_tokens") {
		t.Fatalf("the listing did not use the binding's installation: scanned=%d paths=%v", list.Scanned, stub.paths)
	}
	hk := reg.GetProject("housekeeping")
	if fc, _ := hk.ResolveForge(); len(fc.GitHub.Repositories) != 1 || fc.GitHub.Repositories[0] != "Acme/Groomed" {
		t.Fatalf("housekeeping's forge token is not scoped to its one repository: %v", fc.GitHub.Repositories)
	}
	// The agents get no GitHub token: only the daemon-side forge resolves.
	if hk.EffectiveGitHub().Enabled() {
		t.Fatal("housekeeping's agents would receive an installation token")
	}

	if _, err := res.ForgeProvider(ctx, "housekeeping-other"); err == nil {
		t.Fatal("a project naming a repository no binding holds resolved a forge")
	}

	// Pausing the repository stops every project on it.
	if _, err := repo.SetGitHubAppRepoState(ctx, "acme/groomed", []string{persistence.GitHubAppRepoActive},
		persistence.GitHubAppRepoPaused, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if err := b.refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := res.ForgeProvider(ctx, "housekeeping"); err == nil {
		t.Fatal("a paused repository still resolved housekeeping's forge (a cached provider outlived the pause)")
	}
}

// Review 9c34 finding 1: a project a binding names, active or paused, never
// takes the issues door to its repository's credentials.
func TestGitHubApp976_ABoundProjectGetsNothingFromTheIssuesResolver(t *testing.T) {
	ctx := context.Background()
	db := sqlitetest.Memory(t)
	root := t.TempDir()
	cfgPath := filepath.Join(root, "config.yaml")
	_ = os.WriteFile(cfgPath, []byte("github_app_registration:\n  app_id: 7\n  owner: acme\n  private_key_path: /k.pem\n"), 0o600)
	repo := sqlite.NewGitHubAppBindingRepository(db.DB)
	b := newGitHubAppBindings(repo, cfgPath, "", nil, registry.New(), nil, zerolog.Nop())
	if err := b.onInstallationEvent(ctx, github.InstallationEvent{DeliveryID: "d", Account: "acme", InstallationID: 1, Action: "created",
		Added: []string{"acme/widgets"}}); err != nil {
		t.Fatal(err)
	}
	if _, ok := b.IssuesInstallationFor("other", "acme/widgets"); !ok {
		t.Fatal("an unbound project got nothing for an active binding")
	}
	if _, ok := b.IssuesInstallationFor("gh-acme-widgets", "acme/widgets"); ok {
		t.Fatal("the bound project took the issues door")
	}
	if _, err := repo.SetGitHubAppRepoState(ctx, "acme/widgets", []string{persistence.GitHubAppRepoActive},
		persistence.GitHubAppRepoPaused, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if err := b.refresh(ctx); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"gh-acme-widgets", "other"} {
		if _, ok := b.IssuesInstallationFor(id, "acme/widgets"); ok {
			t.Fatalf("%s resolved a paused repository", id)
		}
	}
}
