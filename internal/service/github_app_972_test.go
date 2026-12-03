package service

// GitHub #972 (github-app-channel design, amendment "which accounts may
// install an App"): an installation event that adds repositories, or
// unsuspends, from an account outside its App's allowlist binds nothing;
// removals always apply; the reconciler catches up nothing for an unlisted
// account, removes what such an account has bound, and changes nothing for an
// installation it lists with no account.

import (
	"context"
	"os"
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"vornik.io/vornik/internal/github"
	"vornik.io/vornik/internal/persistence"
)

func state972(b *githubAppBindings, repo string) string { return state973(b, repo) }

func TestGitHubApp972_AnInstallFromAnUnlistedAccountBindsNothing(t *testing.T) {
	ctx := context.Background()
	b := bindings975(t, []int64{11}, nil) // owner "" in the fixture: set below
	writeOwner972(t, b, nil)
	install := func(id, account, repo string, inst int64) {
		t.Helper()
		if err := b.onInstallationEvent(ctx, github.InstallationEvent{DeliveryID: id, AppID: 11, Account: account,
			InstallationID: inst, Action: "created", Added: []string{repo}}); err != nil {
			t.Fatal(err)
		}
	}
	install("d1", "me", "me/tool", 501)
	refused := testutil.ToFloat64(githubAppInstallEvents.WithLabelValues("created", "refused_account"))
	install("d2", "stranger", "stranger/repo", 502)
	if got := testutil.ToFloat64(githubAppInstallEvents.WithLabelValues("created", "refused_account")) - refused; got != 1 {
		t.Fatalf("refused_account counted %v for an unlisted install, want 1 (review d8a4 F2)", got)
	}
	install("d3", "", "nobody/repo", 503)
	if state972(b, "me/tool") != persistence.GitHubAppRepoActive {
		t.Fatal("the owner's install did not bind")
	}
	if state972(b, "stranger/repo") != "" || state972(b, "nobody/repo") != "" {
		t.Fatal("an install from an unlisted or missing account bound a repository")
	}
	// A listed second account binds.
	writeOwner972(t, b, []string{"me", "org"})
	install("d4", "org", "org/service", 504)
	if state972(b, "org/service") != persistence.GitHubAppRepoActive {
		t.Fatal("a listed second account's install did not bind")
	}
	// A removal from an account no longer listed still applies.
	writeOwner972(t, b, nil)
	if err := b.onInstallationEvent(ctx, github.InstallationEvent{DeliveryID: "d5", AppID: 11, Account: "org",
		InstallationID: 504, Action: "removed", Removed: []string{"org/service"}}); err != nil {
		t.Fatal(err)
	}
	if state972(b, "org/service") != persistence.GitHubAppRepoRemoved {
		t.Fatal("a removal from an unlisted account did not apply")
	}
}

func TestGitHubApp972_AnUnsuspendFromAnUnlistedAccountIsRefused(t *testing.T) {
	ctx := context.Background()
	b := bindings975(t, []int64{11}, nil)
	writeOwner972(t, b, []string{"me", "org"})
	ev := func(id, action string) github.InstallationEvent {
		return github.InstallationEvent{DeliveryID: id, AppID: 11, Account: "org", InstallationID: 504, Action: action, Added: []string{"org/service"}}
	}
	for _, e := range []github.InstallationEvent{ev("u1", "created"), ev("u2", "suspend")} {
		if err := b.onInstallationEvent(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	writeOwner972(t, b, nil) // org no longer listed
	if err := b.onInstallationEvent(ctx, ev("u3", "unsuspend")); err != nil {
		t.Fatal(err)
	}
	if susp := *b.suspended.Load(); !susp[504] {
		t.Fatal("an unsuspend from an unlisted account resumed routing")
	}
}

func TestGitHubApp972_TheReconcilerRemovesAnUnlistedAccountsBindingsAndKeepsAnAccountlessOne(t *testing.T) {
	ctx := context.Background()
	b := bindings975(t, []int64{11}, nil)
	writeOwner972(t, b, []string{"me", "org"})
	for i, e := range []github.InstallationEvent{
		{AppID: 11, Account: "me", InstallationID: 501, Action: "created", Added: []string{"me/tool"}},
		{AppID: 11, Account: "org", InstallationID: 504, Action: "created", Added: []string{"org/service"}},
	} {
		e.DeliveryID = string(rune('a' + i))
		if err := b.onInstallationEvent(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	writeOwner972(t, b, nil) // org unlisted
	listing := github.AppListing{AppID: 11, Complete: true, Failed: map[int64]bool{},
		Installations: map[int64][]string{501: {"me/tool"}, 504: {"org/service", "org/new"}, 505: {"ghost/repo"}},
		Accounts:      map[int64]string{501: "me", 504: "org"}} // 505 listed with no account
	b.list = func(context.Context) []appListing { return []appListing{{AppListing: listing}} }
	b.reconcileOnce(ctx)
	if state972(b, "org/service") != persistence.GitHubAppRepoRemoved {
		t.Fatalf("an unlisted account's binding is %q, want removed", state972(b, "org/service"))
	}
	if state972(b, "org/new") != "" || state972(b, "ghost/repo") != "" {
		t.Fatal("the reconciler caught up an unlisted or accountless installation")
	}
	if state972(b, "me/tool") != persistence.GitHubAppRepoActive {
		t.Fatal("the owner's binding was touched")
	}
	// Listing the account again binds it on the next pass.
	writeOwner972(t, b, []string{"me", "org"})
	b.reconcileOnce(ctx)
	if state972(b, "org/service") != persistence.GitHubAppRepoActive || state972(b, "org/new") != persistence.GitHubAppRepoActive {
		t.Fatalf("after relisting: org/service %q, org/new %q", state972(b, "org/service"), state972(b, "org/new"))
	}
}

// writeOwner972 rewrites the fixture's single App block with owner "me" and an
// optional allowlist, keeping its id and key.
func writeOwner972(t *testing.T, b *githubAppBindings, allowed []string) {
	t.Helper()
	apps := registeredApps(b.configPath)
	if len(apps) != 1 {
		t.Fatalf("the fixture has %d Apps", len(apps))
	}
	cfg := "github_app_registration:\n  app_id: 11\n  owner: me\n  private_key_path: " + apps[0].PrivateKeyPath + "\n"
	if len(allowed) > 0 {
		cfg += "  allowed_accounts:\n"
		for _, a := range allowed {
			cfg += "    - " + a + "\n"
		}
	}
	if err := writeFile972(b.configPath, cfg); err != nil {
		t.Fatal(err)
	}
}

func writeFile972(path, body string) error { return os.WriteFile(path, []byte(body), 0o600) }

// Review d8a4 F1: a listing of an App not registered now changes nothing,
// where judging it would drop every installation and unbind them all.
func TestGitHubApp972_AListingOfAnAppNotRegisteredNowChangesNothing(t *testing.T) {
	ctx := context.Background()
	b := bindings975(t, []int64{11}, map[string]int64{"me/tool": 11})
	b.list = func(context.Context) []appListing {
		return []appListing{{AppListing: github.AppListing{AppID: 99, Complete: true, Failed: map[int64]bool{},
			Installations: map[int64][]string{900: {"x/y"}}, Accounts: map[int64]string{900: "x"}}}}
	}
	b.reconcileOnce(ctx)
	if state972(b, "me/tool") != persistence.GitHubAppRepoActive || state972(b, "x/y") != "" {
		t.Fatalf("a listing of an unregistered App changed bindings: me/tool %q, x/y %q", state972(b, "me/tool"), state972(b, "x/y"))
	}
}
