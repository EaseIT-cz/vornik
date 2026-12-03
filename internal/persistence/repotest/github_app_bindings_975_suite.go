package repotest

import (
	"context"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// RunGitHubAppBindingAppSuite is GitHub #975's binding contract
// (github-app-channel design, "Several Apps per install", item 3, "a verified
// delivery is bound to its App"): a binding records the App whose event wrote
// it, and an event changes only bindings of its own App. Installation ids are
// unique across GitHub, so only a forged event (signed with another App's
// secret) can cross Apps; it changes nothing. A row with no App (written
// before migration 268) is filled by its installation's next event.
func RunGitHubAppBindingAppSuite(t *testing.T, repo persistence.GitHubAppBindingRepository) {
	t.Helper()
	ctx := context.Background()
	now := time.Date(2026, 12, 2, 18, 0, 0, 0, time.UTC)
	u := uniqueID("gh975")
	r := func(n string) string { return persistence.NormaliseGitHubRepo(u + "/" + n) }
	base := time.Now().UnixNano() % 1_000_000_000
	instA, instB, instOld := base+1, base+2, base+3
	seq := 0
	apply := func(app, inst int64, action string, added []string, removed []string) persistence.GitHubAppEventResult {
		t.Helper()
		seq++
		ev := persistence.GitHubAppInstallationEvent{DeliveryID: u + "-" + string(rune('a'+seq)), AppID: app, InstallationID: inst,
			Action: action, Removed: removed}
		for _, a := range added {
			ev.Added = append(ev.Added, persistence.GitHubAppRepoAdd{Repo: a, ProjectID: "p-" + a})
		}
		res, err := repo.ApplyInstallationEvent(ctx, ev, now)
		if err != nil {
			t.Fatalf("apply %s by App %d: %v", action, app, err)
		}
		return res
	}
	row := func(repoName string) persistence.GitHubAppRepo {
		t.Helper()
		all, err := repo.ListGitHubAppRepos(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, x := range all {
			if x.Repo == repoName {
				return x
			}
		}
		t.Fatalf("no row for %s", repoName)
		return persistence.GitHubAppRepo{}
	}

	apply(11, instA, "created", []string{r("one")}, nil)
	if got := row(r("one")); got.AppID != 11 || got.State != persistence.GitHubAppRepoActive {
		t.Fatalf("a binding written by App 11 = %+v, want app_id 11, active", got)
	}
	// A forged removal signed by App 22 naming App 11's installation.
	if res := apply(22, instA, "removed", nil, []string{r("one")}); res.Outcomes["stale"] != 1 {
		t.Fatalf("another App's removal = %+v, want stale", res.Outcomes)
	}
	apply(22, instA, "deleted", nil, nil)
	if got := row(r("one")); got.State != persistence.GitHubAppRepoActive || got.AppID != 11 {
		t.Fatalf("another App's removal or deletion changed App 11's binding: %+v", got)
	}
	checkSuspensionByApp975(t, repo, apply, instA)
	// A legitimate move: App 11 removes the repository, App 22 installs it.
	apply(11, instA, "removed", nil, []string{r("one")})
	if res := apply(22, instB, "added", []string{r("one")}, nil); res.Outcomes["bound"] != 1 {
		t.Fatalf("the repository's move to App 22 = %+v, want bound", res.Outcomes)
	}
	if got := row(r("one")); got.AppID != 22 || got.InstallationID != instB || got.ProjectID != "p-"+r("one") {
		t.Fatalf("after the move = %+v, want App 22's installation and the same project", got)
	}
	// A row from before migration 268 (no App) is filled by its
	// installation's next event, whichever App it names.
	apply(0, instOld, "created", []string{r("old")}, nil)
	if got := row(r("old")); got.AppID != 0 {
		t.Fatalf("an event with no App wrote app_id %d", got.AppID)
	}
	if res := apply(11, instOld, "added", []string{r("old")}, nil); res.Outcomes["redelivery"] != 1 {
		t.Fatalf("the installation's next event = %+v, want redelivery", res.Outcomes)
	}
	if got := row(r("old")); got.AppID != 11 {
		t.Fatalf("a row with no App was not filled: %+v", got)
	}
}

// checkSuspensionByApp975: a suspension, or a "created" that clears it, by
// another App than the installation's recorded one changes nothing.
func checkSuspensionByApp975(t *testing.T, repo persistence.GitHubAppBindingRepository,
	apply func(app, inst int64, action string, added, removed []string) persistence.GitHubAppEventResult, instA int64) {
	t.Helper()
	ctx := context.Background()
	// A forged suspension by App 22 is ignored.
	apply(22, instA, "suspend", nil, nil)
	if sus, err := repo.SuspendedGitHubAppInstallations(ctx); err != nil || sus[instA] {
		t.Fatalf("another App suspended App 11's installation (err %v)", err)
	}
	apply(11, instA, "suspend", nil, nil)
	if sus, _ := repo.SuspendedGitHubAppInstallations(ctx); !sus[instA] {
		t.Fatal("App 11 could not suspend its own installation")
	}
	// Review 163c F4a: a forged "created" by App 22 (which clears the flag)
	// changes neither the flag nor the recorded App of App 11's installation.
	apply(22, instA, "created", nil, nil)
	if sus, _ := repo.SuspendedGitHubAppInstallations(ctx); !sus[instA] {
		t.Fatal("another App's created cleared App 11's suspension")
	}
	apply(11, instA, "unsuspend", nil, nil)
	if sus, _ := repo.SuspendedGitHubAppInstallations(ctx); sus[instA] {
		t.Fatal("App 11 is no longer the installation's App: its unsuspend was ignored")
	}
}
