package agentadmin

import (
	"strings"
	"testing"

	"vornik.io/vornik/internal/registry"
)

// GitHub #1428: an operator's delegationAllowed: false in an agent-built swarm
// decides something now, so no verb that renders the swarm again may lift it,
// define_swarm and a recipe included. Found at: review. Test at: integration
// (the real templates, rendered and parsed back by the registry).
func TestDelegationDenied1428_NoVerbLiftsIt(t *testing.T) {
	setup := func(t *testing.T) (*tree, func(string)) {
		tr := newTree(t, "hermes")
		tr.project("finance")
		tr.apply(defineRoles798(tr, hunter798(0, 0), RoleInput{Name: "other", Instructions: "Other.", Tools: []string{"file_read"}}))
		path := swarmPath(tr.state().Projects["hermes--finance"].Swarm.ID)
		at := strings.Index(tr.files[path], `name: "hunter"`)
		if at < 0 {
			t.Fatalf("no hunter in:\n%s", tr.files[path])
		}
		// The operator's edit of the file.
		tr.files[path] = tr.files[path][:at] + strings.Replace(tr.files[path][at:],
			"        allowedTools:\n", "        delegationAllowed: false\n        allowedTools:\n", 1)
		check := func(when string) {
			t.Helper()
			sw, err := registry.ParseSwarmMarkdown([]byte(tr.files[path]), path)
			if err != nil {
				t.Fatal(err)
			}
			seen := false
			for _, r := range sw.Roles {
				if r.Name == "hunter" {
					seen = true
					if !r.Permissions.DelegationDenied() {
						t.Errorf("%s lifted the operator's false", when)
					}
				} else if r.Permissions.DelegationAllowed != nil {
					t.Errorf("%s wrote a setting nobody chose for %s", when, r.Name)
				}
			}
			if !seen {
				t.Fatalf("%s: no hunter left, so nothing was checked", when)
			}
		}
		check("the operator's edit")
		return tr, check
	}

	t.Run("define_swarm", func(t *testing.T) {
		tr, check := setup(t)
		before := len(tr.files)
		c := defineRoles798(tr, hunter798(4096, 0), RoleInput{Name: "third", Instructions: "Third.", Tools: []string{"file_read"}})
		if len(c.Ops) == 0 {
			t.Fatalf("%s: %s", c.Class, c.Reason)
		}
		tr.apply(c)
		if len(tr.files) < before {
			t.Fatal("files vanished")
		}
		check("define_swarm")
	})
	t.Run("another verb", func(t *testing.T) {
		tr, check := setup(t)
		tr.approveServer("finance", "fio", "https://api.fio.example/mcp", "balance")
		check("add_mcp_server")
		tr.apply(tr.render(VerbSetBudget, SetBudgetInput{Project: "finance", MonthlyUSD: 1}))
		check("set_budget")
	})
}

// A recipe install renders the project's swarm again, with its own roles in it.
func TestDelegationDenied1428_ARecipeInstallKeepsIt(t *testing.T) {
	tr := shippedTree(t)
	tr.apply(tr.render(VerbInstallRecipe, shippedVars("inbox-digest")))
	path := swarmPath(tr.state().Projects["hermes--personal"].Swarm.ID)
	denied := func() map[string]bool {
		sw, err := registry.ParseSwarmMarkdown([]byte(tr.files[path]), path)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]bool{}
		for _, r := range sw.Roles {
			if r.Permissions.DelegationDenied() {
				out[r.Name] = true
			}
		}
		return out
	}
	tr.files[path] = strings.ReplaceAll(tr.files[path], "        allowedTools:\n", "        delegationAllowed: false\n        allowedTools:\n")
	before := denied()
	if len(before) == 0 {
		t.Fatal("nothing denied, so nothing is checked")
	}
	text := tr.files[path]
	tr.apply(tr.render(VerbInstallRecipe, shippedVars("morning-brief")))
	if tr.files[path] == text {
		t.Fatal("the install did not render the swarm")
	}
	after := denied()
	for name := range before {
		if !after[name] {
			t.Errorf("the install lifted the operator's false on %s", name)
		}
	}
	if len(after) != len(before) {
		t.Errorf("denied roles %v, want %v", after, before)
	}
}
