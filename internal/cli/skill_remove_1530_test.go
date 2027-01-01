package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// GitHub #1530: remove deleted a skill's files although they were edited or a
// project still used them, and update wrote over an edit. Found at: review,
// observed at integration. Real files, the commands' own functions.
func TestSkillRemove1530_KeepsEditedAndUsedFiles(t *testing.T) {
	const file = "skill__local__research-skill__research.md"
	configs, ledgerPath, _ := installFixtureLocal(t)
	path := filepath.Join(configs, "workflows", file)
	installed, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	remove := func(force bool) error {
		skillRemoveForce = force
		defer func() { skillRemoveForce = false }()
		return runSkillRemove(skillRemoveCmd, []string{"local/research-skill"})
	}
	refused := func(what string, err error, word string) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), word) {
			t.Errorf("%s: %v, want a refusal with %q", what, err, word)
		}
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("%s: the file is gone", what)
		}
	}
	write := func(p, text string) {
		t.Helper()
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	project := filepath.Join(configs, "projects", "shop.yaml")
	write(project, "projectId: shop\ndisplayName: d\nswarmId: s\ndefaultWorkflowId: "+strings.TrimSuffix(file, ".md")+"\n")
	refused("used by a project", remove(true), "project shop")
	if err := os.Remove(project); err != nil {
		t.Fatal(err)
	}

	const refs = "skill__local__research-skill__research"
	users, err := skillFileUsers(configs, SkillLedgerMaterialised{Workflows: []string{refs + ".md"}})
	if err != nil || len(users) != 0 {
		t.Errorf("no one uses it: %v, %v", users, err)
	}
	flow := filepath.Join(configs, "workflows", "daily.md")
	write(flow, "---\nworkflowId: daily\nentrypoint: hand\nsteps:\n  hand:\n    type: agent\n    role: r\n    prompt: p\n    delegated_workflow: "+refs+"\n    on_success: done\n    on_fail: done\nterminals:\n  done:\n    status: COMPLETED\n---\n")
	refused("used by a workflow", remove(true), "workflow daily")
	if err := os.Remove(flow); err != nil {
		t.Fatal(err)
	}

	write(path, string(installed)+"\nmine\n")
	refused("edited", remove(false), "edited since the install")
	ledger, err := LoadSkillLedger(ledgerPath)
	if err != nil {
		t.Fatal(err)
	}
	refused("update of an edited file", updateOneSkill(skillUpdateCmd, ledger.Skills[0]), "would overwrite your changes")
	if now, err := os.ReadFile(path); err != nil || !strings.HasSuffix(string(now), "\nmine\n") {
		t.Errorf("the update wrote over the edit (%v)", err)
	}

	write(path, string(installed))
	ledger.Skills[0].Materialised.Hashes = nil // installed by an earlier version
	if err := SaveSkillLedger(ledgerPath, ledger); err != nil {
		t.Fatal(err)
	}
	refused("content not recorded", remove(false), "was not recorded")
	if err := remove(true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("--force left the file: %v", err)
	}
}
