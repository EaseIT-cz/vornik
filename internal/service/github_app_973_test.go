package service

// GitHub #973 and #974 (github-app-channel design, the 2026-12-01 multi-App
// amendment, items 5 and 3/4 in their single-App form). Found at production
// 2026-12-01: after a re-registration the installation event of
// Acme/Reviewed was refused and lost, so the repository stayed
// unbound until a manual redelivery (the test uses neutral repository
// names: the Community export rewrites the private repository's name); and the forgotten App's binding
// (grinco/headmatch, installation 187270951) stayed "active" under the new
// App. The reconciler now lists the App on GitHub: it binds what a lost
// event would have bound, and, from a complete listing only, unbinds what
// the App no longer lists.

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/github"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
	"vornik.io/vornik/internal/registry"
)

func bindings973(t *testing.T) *githubAppBindings {
	t.Helper()
	db := sqlitetest.Memory(t)
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	_ = os.WriteFile(cfgPath, []byte("github_app_registration:\n  app_id: 7\n  owner: grinco\n  private_key_path: /k.pem\n"), 0o600)
	b := newGitHubAppBindings(sqlite.NewGitHubAppBindingRepository(db.DB), cfgPath, "", nil, registry.New(), nil, zerolog.Nop())
	// The forgotten App's binding.
	if err := b.onInstallationEvent(context.Background(), github.InstallationEvent{DeliveryID: "old", Account: "grinco", InstallationID: 187270951,
		Action: "created", Added: []string{"grinco/headmatch"}}); err != nil {
		t.Fatal(err)
	}
	return b
}

func state973(b *githubAppBindings, repo string) string {
	for _, r := range *b.all.Load() {
		if r.Repo == repo {
			return r.State
		}
	}
	return ""
}

func TestGitHubApp973_TheReconcilerBindsWhatALostEventWouldHave(t *testing.T) {
	ctx := context.Background()
	b := bindings973(t)
	b.list = oneApp975(func(context.Context) (github.AppListing, error) {
		return github.AppListing{Installations: map[int64][]string{187818226: {"Acme/Reviewed"}},
			Failed: map[int64]bool{}, Complete: true}, nil
	})
	b.reconcileOnce(ctx)
	if got := state973(b, "acme/reviewed"); got != persistence.GitHubAppRepoActive {
		t.Fatalf("the repository a lost event named is %q after a reconcile, want active", got)
	}
	// #974: the complete listing does not hold the forgotten App's
	// installation, so its binding stops routing; its project stays.
	if got := state973(b, "grinco/headmatch"); got != persistence.GitHubAppRepoRemoved {
		t.Fatalf("the forgotten App's binding is %q, want removed", got)
	}
	// A second pass with nothing new writes nothing.
	before := len(*b.all.Load())
	b.reconcileOnce(ctx)
	if len(*b.all.Load()) != before {
		t.Fatal("an unchanged listing wrote rows")
	}
}

func TestGitHubApp973_AnIncompleteListingNeverUnbinds(t *testing.T) {
	ctx := context.Background()
	b := bindings973(t)
	// The installation's repository listing failed: bind what others show,
	// unbind nothing of that installation.
	b.list = oneApp975(func(context.Context) (github.AppListing, error) {
		return github.AppListing{Installations: map[int64][]string{187270951: nil, 5: {"acme/new"}},
			Failed: map[int64]bool{187270951: true}, Complete: false}, nil
	})
	b.reconcileOnce(ctx)
	if got := state973(b, "grinco/headmatch"); got != persistence.GitHubAppRepoActive {
		t.Fatalf("a failed installation listing unbound its repository: %q", got)
	}
	if got := state973(b, "acme/new"); got != persistence.GitHubAppRepoActive {
		t.Fatalf("a partial listing did not bind what it saw: %q", got)
	}
	// An incomplete listing that lacks an installation entirely unbinds
	// nothing either.
	b.list = oneApp975(func(context.Context) (github.AppListing, error) {
		return github.AppListing{Installations: map[int64][]string{5: {"acme/new"}}, Failed: map[int64]bool{9: true}}, nil
	})
	b.reconcileOnce(ctx)
	if got := state973(b, "grinco/headmatch"); got != persistence.GitHubAppRepoActive {
		t.Fatalf("an incomplete listing unbound an installation it did not list: %q", got)
	}
	// The App-level listing failing writes nothing.
	b.list = oneApp975(func(context.Context) (github.AppListing, error) { return github.AppListing{}, errors.New("HTTP 502") })
	b.reconcileOnce(ctx)
	if got := state973(b, "grinco/headmatch"); got != persistence.GitHubAppRepoActive {
		t.Fatalf("a failed App listing unbound a repository: %q", got)
	}
}

func TestGitHubApp973_ARepositoryTheInstallationNoLongerListsIsRemoved(t *testing.T) {
	ctx := context.Background()
	b := bindings973(t)
	b.list = oneApp975(func(context.Context) (github.AppListing, error) {
		return github.AppListing{Installations: map[int64][]string{187270951: {"grinco/other"}}, Failed: map[int64]bool{}, Complete: true}, nil
	})
	b.reconcileOnce(ctx)
	if got := state973(b, "grinco/headmatch"); got != persistence.GitHubAppRepoRemoved {
		t.Fatalf("a repository its installation no longer lists is %q, want removed", got)
	}
	if got := state973(b, "grinco/other"); got != persistence.GitHubAppRepoActive {
		t.Fatalf("the installation's listed repository is %q, want active", got)
	}
}

// Review d0ef F2: an installation answering an empty repository list is not
// read as having lost every repository.
func TestGitHubApp973_AnEmptyInstallationListingNeverUnbinds(t *testing.T) {
	ctx := context.Background()
	b := bindings973(t)
	b.list = oneApp975(func(context.Context) (github.AppListing, error) {
		return github.AppListing{Installations: map[int64][]string{187270951: nil}, Failed: map[int64]bool{}, Complete: true}, nil
	})
	b.reconcileOnce(ctx)
	if got := state973(b, "grinco/headmatch"); got != persistence.GitHubAppRepoActive {
		t.Fatalf("an empty listing of a listed installation unbound its repository: %q", got)
	}
}
