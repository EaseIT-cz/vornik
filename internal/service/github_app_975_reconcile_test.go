package service

// GitHub #975, item 3 with the reconciler (item 5): a listing names its App,
// its caught-up events carry that App, and it considers only bindings of that
// App or of none (rows from before migration 268). Found while implementing:
// without this, one App's complete listing would read a second App's
// installations as deleted and unbind them every pass.

import (
	"context"
	"testing"

	"vornik.io/vornik/internal/github"
	"vornik.io/vornik/internal/persistence"
)

func TestGitHubApp975_OneAppsListingLeavesAnotherAppsBindingsAlone(t *testing.T) {
	ctx := context.Background()
	// Apps 11 and 22 registered; a binding of App 22 and one with no App yet.
	b := bindings975(t, []int64{11, 22}, map[string]int64{"org/service": 22, "grinco/headmatch": 0})
	b.list = oneApp975(func(context.Context) (github.AppListing, error) {
		return github.AppListing{AppID: 11, Installations: map[int64][]string{500: {"me/tool"}},
			Failed: map[int64]bool{}, Complete: true, Accounts: map[int64]string{500: "me"}}, nil
	})
	b.reconcileOnce(ctx)
	if got := state973(b, "org/service"); got != persistence.GitHubAppRepoActive {
		t.Fatalf("App 22's binding is %q after App 11's complete listing, want active", got)
	}
	for _, r := range *b.all.Load() {
		if r.Repo == "me/tool" && (r.AppID != 11 || r.State != persistence.GitHubAppRepoActive) {
			t.Fatalf("the caught-up binding = %+v, want active under App 11", r)
		}
	}
	// A row with no App (before migration 268) is still App 11's to judge:
	// its installation is not in App 11's complete listing.
	if got := state973(b, "grinco/headmatch"); got != persistence.GitHubAppRepoRemoved {
		t.Fatalf("the row with no App is %q, want removed", got)
	}
}

// Review 163c F2: the reconciler fills a binding with no App from the listing
// of the App whose installation holds it.
func TestGitHubApp975_TheReconcilerFillsABindingsMissingApp(t *testing.T) {
	ctx := context.Background()
	// One App, 11; a binding with no App yet on installation 701.
	b := bindings975(t, []int64{11}, map[string]int64{"grinco/headmatch": 0})
	b.list = oneApp975(func(context.Context) (github.AppListing, error) {
		return github.AppListing{AppID: 11, Installations: map[int64][]string{701: {"grinco/headmatch"}},
			Failed: map[int64]bool{}, Complete: true, Accounts: map[int64]string{701: "me"}}, nil
	})
	b.reconcileOnce(ctx)
	for _, r := range *b.all.Load() {
		if r.Repo == "grinco/headmatch" {
			if r.AppID != 11 || r.State != persistence.GitHubAppRepoActive {
				t.Fatalf("after a pass = %+v, want active under App 11", r)
			}
			return
		}
	}
	t.Fatal("the binding is gone")
}
