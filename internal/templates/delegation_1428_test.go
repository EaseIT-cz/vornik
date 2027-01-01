package templates_test

import (
	"path/filepath"
	"testing"

	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/templates"
)

// GitHub #1428: a project made from a template keeps the template's explicit
// delegationAllowed: false, and a role that leaves it out stays unset.
func TestCompanionTemplate1428_KeepsTheDelegationSetting(t *testing.T) {
	cat, err := templates.Load(filepath.Join(configsRoot, "project-templates"))
	if err != nil {
		t.Fatal(err)
	}
	m, ok := cat.Get("companion")
	if !ok {
		t.Fatal("no companion template")
	}
	out, err := cat.MaterialiseFiles(m, map[string]string{"projectId": "mine", "displayName": "Mine"})
	if err != nil {
		t.Fatal(err)
	}
	sw, err := registry.ParseSwarmMarkdown([]byte(out["swarms/mine-swarm.md"]), "mine-swarm.md")
	if err != nil {
		t.Fatal(err)
	}
	denied, unset := 0, 0
	for _, r := range sw.Roles {
		switch {
		case r.Permissions.DelegationDenied():
			denied++
		case r.Permissions.DelegationAllowed == nil:
			unset++
		}
	}
	if denied != 1 || unset != len(sw.Roles)-1 {
		t.Errorf("%d roles denied and %d unset of %d, want 1 and the rest", denied, unset, len(sw.Roles))
	}
}
