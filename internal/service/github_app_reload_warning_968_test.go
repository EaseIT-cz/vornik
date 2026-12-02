package service

// GitHub #968 (LLD 17, "Registered GitHub App blocks are live", amendment
// 2026-11-30): a project whose github_app block has use_registration: true
// raised "cannot take effect without a daemon RESTART" on every reload once
// install-to-onboard had written it after boot. Its route is rebuilt from the
// live project on every reload (applyGitHubHotConfig), so nothing in it is
// boot-bound. A hand-made block still is, and still warns.
// Found at: production (operator, 2026-11-29, gh-grinco-headmatch after the
// one-click App onboarding; #850).
// Regression level: integration — a full NewContainer boot and a real reload
// cycle over files on disk (the #738 fixture).

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const handMadeGitHubApp = "github_app:\n  webhook_secret_env: TEST_GH_968_SECRET\n  repo_allowlist: [\"o/r\"]\n"
const registeredGitHubApp = "github_app:\n  use_registration: true\n"

// gitHubProject is project gh-968's file with the given github_app block.
func gitHubProject(block string) string {
	return "projectId: gh-968\ndisplayName: GH 968\nswarmId: reload-test-swarm\ndefaultWorkflowId: reload-test-wf\n" + block
}

// writeGitHubProject writes project gh-968 beside the fixture's Slack
// project, with the given github_app block.
func writeGitHubProject(t *testing.T, f *slackReloadFixture, block string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(filepath.Dir(f.projectFile), "gh-968.yaml"), []byte(gitHubProject(block)), 0o600); err != nil {
		t.Fatal(err)
	}
}

// reloadWarnings reloads and returns the joined warnings.
func reloadWarnings(t *testing.T, f *slackReloadFixture) string {
	t.Helper()
	if err := f.c.ConfigReloader.Reload(); err != nil {
		t.Fatalf("reload: %v", err)
	}
	if f.c.Registry.GetProject("gh-968") == nil {
		t.Fatal("the reload did not load project gh-968; the test proves nothing")
	}
	return strings.Join(f.c.ConfigReloader.Status().Warnings, " | ")
}

// Fails before the change: the block added after boot was not in the boot
// baseline, so every reload warned until a restart.
func TestReload968_RegisteredBlockAddedAfterBootRaisesNoRestartWarning(t *testing.T) {
	f := newSlackReloadFixture(t, []string{"C_A"}, []string{"U_A"})
	writeGitHubProject(t, f, registeredGitHubApp)
	if w := reloadWarnings(t, f); strings.Contains(w, "project:gh-968.github_app") {
		t.Fatalf("a use_registration block is rebuilt on every reload and needs no restart; got: %s", w)
	}
}

// Guard: a hand-made block is built at boot, so one added later still warns.
func TestReload968_HandMadeBlockAddedAfterBootStillWarns(t *testing.T) {
	t.Setenv("TEST_GH_968_SECRET", "s")
	f := newSlackReloadFixture(t, []string{"C_A"}, []string{"U_A"})
	writeGitHubProject(t, f, handMadeGitHubApp)
	if w := reloadWarnings(t, f); !strings.Contains(w, "project:gh-968.github_app") {
		t.Fatalf("a hand-made github_app block added after boot must be named as restart-required; got: %s", w)
	}
}

// Guards: switching between the two shapes warns both ways. The "from" shape
// is on disk at boot, so it is in the restart-only baseline.
func TestReload968_SwitchingShapesStillWarns(t *testing.T) {
	for _, tc := range []struct{ name, from, to string }{
		{"hand-made to registered", handMadeGitHubApp, registeredGitHubApp},
		{"registered to hand-made", registeredGitHubApp, handMadeGitHubApp},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("TEST_GH_968_SECRET", "s")
			f := newSlackReloadFixtureWith(t, []string{"C_A"}, []string{"U_A"}, map[string]string{"gh-968.yaml": gitHubProject(tc.from)})
			if f.c.Registry.GetProject("gh-968") == nil {
				t.Fatal("boot did not load project gh-968; the test proves nothing")
			}
			writeGitHubProject(t, f, tc.to)
			if w := reloadWarnings(t, f); !strings.Contains(w, "project:gh-968.github_app") {
				t.Fatalf("%s: the running route keeps the old shape until a restart, so the reload must say so; got: %s", tc.name, w)
			}
		})
	}
}
