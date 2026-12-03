package service

// GitHub #975, item 4 (routes and tokens per App) and item 5 with several
// Apps (the reconciler lists every App). A binding routes and mints through
// its own App; a binding whose App is not registered routes nothing
// (app_unregistered); a binding with no App yet routes through the only
// registered App, and nothing while several are registered (app_pending).

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/github"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
	"vornik.io/vornik/internal/registry"
)

// bindings975 writes a config registering the given Apps (the first as the
// old single block) and binds one repository per App id in rows (0: no App).
func bindings975(t *testing.T, apps []int64, rows map[string]int64) *githubAppBindings {
	t.Helper()
	db := sqlitetest.Memory(t)
	dir := t.TempDir()
	cfg := ""
	for i, id := range apps {
		key := filepath.Join(dir, "k"+itoaTest(id)+".pem")
		writePEM(t, key)
		block := "  app_id: " + itoaTest(id) + "\n  owner: me\n  private_key_path: " + key + "\n"
		if i == 0 {
			cfg += "github_app_registration:\n" + block
			continue
		}
		if i == 1 {
			cfg += "github_app_registrations:\n"
		}
		cfg += "  - app_id: " + itoaTest(id) + "\n    owner: me\n    private_key_path: " + key + "\n"
	}
	cfgPath := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	b := newGitHubAppBindings(sqlite.NewGitHubAppBindingRepository(db.DB), cfgPath, "", nil, registry.New(), nil, zerolog.Nop())
	// Bindings that already exist (some of Apps no longer registered, some
	// with no App yet) are written to the store directly, as migration 268
	// and earlier events left them; the webhook's account rule (#972) applies
	// to new installs, not to them.
	inst := int64(700)
	for repo, app := range rows {
		inst++
		if _, err := b.repo.ApplyInstallationEvent(context.Background(), persistence.GitHubAppInstallationEvent{DeliveryID: repo, AppID: app,
			InstallationID: inst, Action: "created", Added: []persistence.GitHubAppRepoAdd{{Repo: repo, ProjectID: "gh-" + itoaTest(inst)}}}, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	if err := b.refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	return b
}

func itoaTest(n int64) string {
	if n == 0 {
		return "0"
	}
	s := ""
	for ; n > 0; n /= 10 {
		s = string(rune('0'+n%10)) + s
	}
	return s
}

func credsFor(b *githubAppBindings, repo string) (int64, bool) {
	for _, r := range *b.all.Load() {
		if r.Repo == repo {
			c, ok := b.InstallationFor(r.ProjectID, repo)
			return c.AppID, ok
		}
	}
	return 0, false
}

func TestGitHubApp975_EachBindingMintsThroughItsOwnApp(t *testing.T) {
	b := bindings975(t, []int64{11, 22}, map[string]int64{"me/tool": 11, "org/service": 22, "old/repo": 0, "gone/repo": 99})
	if app, ok := credsFor(b, "me/tool"); !ok || app != 11 {
		t.Errorf("me/tool resolves App %d (%v), want 11", app, ok)
	}
	if app, ok := credsFor(b, "org/service"); !ok || app != 22 {
		t.Errorf("org/service resolves App %d (%v), want 22", app, ok)
	}
	if _, ok := credsFor(b, "old/repo"); ok {
		t.Error("a binding with no App resolved while two Apps are registered (want app_pending)")
	}
	if _, ok := credsFor(b, "gone/repo"); ok {
		t.Error("a binding of an App no longer registered resolved (want app_unregistered)")
	}
	reasons := map[string]string{}
	apps := map[string]int64{}
	for _, rt := range b.routes(nil) {
		reasons[rt.Repo], apps[rt.Repo] = rt.DropReason, rt.AppID
	}
	if reasons["old/repo"] != "app_pending" || reasons["gone/repo"] != "app_unregistered" {
		t.Errorf("drop reasons = %v", reasons)
	}
}

func TestGitHubApp975_WithOneAppABindingWithNoAppRoutesAsBefore(t *testing.T) {
	b := bindings975(t, []int64{11}, map[string]int64{"old/repo": 0})
	if app, ok := credsFor(b, "old/repo"); !ok || app != 11 {
		t.Fatalf("a binding with no App on a one-App install resolves App %d (%v), want 11", app, ok)
	}
}

func TestGitHubApp975_TheReconcilerListsEveryAppAndOneFailureStopsNoOther(t *testing.T) {
	ctx := context.Background()
	b := bindings975(t, []int64{11, 22}, map[string]int64{"org/service": 22})
	b.list = func(context.Context) []appListing {
		return []appListing{
			{AppListing: github.AppListing{AppID: 11}, err: errors.New("GitHub answered 502")},
			{AppListing: github.AppListing{AppID: 22, Installations: map[int64][]string{701: {"org/service", "org/new"}},
				Failed: map[int64]bool{}, Complete: true, Accounts: map[int64]string{701: "me"}}},
		}
	}
	b.reconcileOnce(ctx)
	got := map[string]persistence.GitHubAppRepo{}
	for _, r := range *b.all.Load() {
		got[r.Repo] = r
	}
	if r, ok := got["org/new"]; !ok || r.AppID != 22 || r.State != persistence.GitHubAppRepoActive {
		t.Fatalf("App 22's listing was not applied beside App 11's failure: %+v", r)
	}
	if got["org/service"].State != persistence.GitHubAppRepoActive {
		t.Fatalf("org/service = %+v", got["org/service"])
	}
}

// oneApp975 adapts a one-App listing function to the reconciler's per-App
// list.
func oneApp975(f func(context.Context) (github.AppListing, error)) func(context.Context) []appListing {
	return func(ctx context.Context) []appListing {
		l, err := f(ctx)
		if l.Accounts == nil {
			l.Accounts = map[int64]string{}
			for inst := range l.Installations {
				l.Accounts[inst] = fixtureOwner972
			}
		}
		return []appListing{{AppListing: l, err: err}}
	}
}

// Review 3190 F1: forgetting an App stops its credentials at the next lookup,
// before any refresh.
func TestGitHubApp975_AForgottenAppStopsMintingBeforeTheNextRefresh(t *testing.T) {
	b := bindings975(t, []int64{11, 22}, map[string]int64{"org/service": 22})
	if _, ok := credsFor(b, "org/service"); !ok {
		t.Fatal("App 22's binding resolved nothing to begin with")
	}
	raw, _ := os.ReadFile(b.configPath)
	cfg := string(raw)
	i := strings.Index(cfg, "github_app_registrations:")
	if i < 0 {
		t.Fatal("the fixture registered no second App")
	}
	cfg = cfg[:i] // forget App 22
	if err := os.WriteFile(b.configPath, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := credsFor(b, "org/service"); ok {
		t.Fatal("a forgotten App's binding still resolved credentials before a refresh")
	}
}

// Review 3190 F4a: an App whose key cannot be read drops only its own
// bindings; the other App's still route.
func TestGitHubApp975_OneAppsUnreadableKeyDropsOnlyItsBindings(t *testing.T) {
	b := bindings975(t, []int64{11, 22}, map[string]int64{"me/tool": 11, "org/service": 22})
	for _, a := range registeredApps(b.configPath) {
		if a.AppID == 22 {
			_ = os.Remove(a.PrivateKeyPath)
		}
	}
	got := map[string]github.RegisteredRoute{}
	for _, rt := range b.routes(nil) {
		got[rt.Repo] = rt
	}
	if got["org/service"].DropReason != "app_key_unreadable" {
		t.Fatalf("org/service = %+v, want dropped app_key_unreadable", got["org/service"])
	}
	if rt := got["me/tool"]; rt.DropReason == "app_key_unreadable" || (rt.DropReason == "" && rt.AppID != 11) {
		t.Fatalf("me/tool = %+v: App 11 must not be affected by App 22's key", rt)
	}
}

// Review 77d2 F1: with no App registered nothing resolves or routes.
func TestGitHubApp975_WithNoAppRegisteredNothingResolvesOrRoutes(t *testing.T) {
	b := bindings975(t, nil, map[string]int64{"me/tool": 11})
	if _, ok := credsFor(b, "me/tool"); ok {
		t.Fatal("a binding resolved credentials with no App registered")
	}
	if rts := b.routes(nil); rts != nil {
		t.Fatalf("routes with no App registered = %+v, want none", rts)
	}
}

// fixtureOwner972 is the account the pre-#972 reconciler tests install as:
// bindings973's App owner.
const fixtureOwner972 = "grinco"
