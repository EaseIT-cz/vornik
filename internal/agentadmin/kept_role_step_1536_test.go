package agentadmin

import (
	"encoding/json"
	"strings"
	"testing"

	"vornik.io/vornik/internal/registry"
)

// GitHub #1536 (found at review): a verb wrote a role and a step whole, so an
// assistant's define_swarm gave the network back to a role that the operator
// had cut off, without an approval, and define_workflow lifted a step's limits.
// Test at: integration (the real templates, rendered and parsed back).

const (
	roleEdit1536 = "      memorySearch:\n        repoScope: \"acme\"\n        strictScope: true\n        authority: provenance\n" +
		"        limit: 3\n        sourcePrefixes: [\"docs/\"]\n        maxSensitivity: internal\n"
	stepEdit1536 = "    timeout: 5m\n    maxToolIterations: 7\n    maxVisits: 2\n    require_tools: [\"file_read\"]\n"
)

func edited1536(t *testing.T, network string) *tree {
	t.Helper()
	tr := built1432(t)
	insert := func(path, before, text string) {
		out := strings.Replace(tr.files[path], "\n"+before, "\n"+text+before, 1)
		if out == tr.files[path] {
			t.Fatalf("no %q in %s:\n%s", before, path, out)
		}
		tr.files[path] = out
	}
	swarm := swarmPath("hermes--finance")
	insert(swarm, "      runtime:\n", roleEdit1536)
	insert(swarm, "      permissions:\n", "        network: "+network+"\n")
	insert(workflowPath("hermes--finance--digest"), "    on_success: done\n", stepEdit1536)
	return tr
}

func check1536(t *testing.T, tr *tree, when, network string) {
	t.Helper()
	st := tr.state()
	role := st.Projects["hermes--finance"].LoadedSwarm.Roles[0]
	got, _ := json.Marshal([]any{role.Runtime.Network, role.MemorySearch})
	want := `["` + network + `",{"RepoScope":"acme","StrictScope":true,"Authority":"provenance","Limit":3,"SourcePrefixes":["docs/"],"MaxSensitivity":"internal"}]`
	if string(got) != want {
		t.Errorf("%s: the role has %s, want %s", when, got, want)
	}
	step := st.Workflows["hermes--finance--digest"].Loaded.Steps["read"]
	got, _ = json.Marshal([]any{step.Timeout, step.MaxToolIterations, step.MaxVisits, step.RequireTools})
	if want := `["5m",7,2,["file_read"]]`; string(got) != want {
		t.Errorf("%s: the step has %s, want %s", when, got, want)
	}
}

func TestKeptRoleAndStep1536_NoVerbLiftsOne(t *testing.T) {
	for _, network := range []string{"none", "daemon-only"} {
		tr := edited1536(t, network)
		check1536(t, tr, "the operator's edit", network)
		tr.apply(defineRoles798(tr, hunter798(4096, 0)))
		check1536(t, tr, "define_swarm", network)
		tr.apply(tr.render(VerbDefineWorkflow, digest1432("another digest")))
		check1536(t, tr, "define_workflow", network)
	}
}

// A network that opens the role is no restriction: a render returns it to the
// installation's default, as before.
func TestKeptRoleAndStep1536_AnOpenNetworkIsNotKept(t *testing.T) {
	for _, network := range []string{"egress", "host"} {
		tr := edited1536(t, network)
		tr.apply(defineRoles798(tr, hunter798(4096, 0)))
		check1536(t, tr, "define_swarm", "")
	}
}

// Dropping, renaming or removing what carries a limit would lift it as well.
func TestKeptRoleAndStep1536_ADropIsRefused(t *testing.T) {
	tr := edited1536(t, "none")
	renamed := hunter798(0, 0)
	renamed.Name = "gatherer"
	refused1432(t, defineRoles798(tr, renamed), `"hunter"`, "network: ", "none", "maxSensitivity: ")

	in := digest1432("a digest")
	in.Steps[0].Name = "count"
	refused1432(t, tr.render(VerbDefineWorkflow, in), `"read"`, "maxVisits: 2", "require_tools: ", workflowPath("hermes--finance--digest"))
	refused1432(t, tr.render(VerbRemove, RemoveInput{Kind: "workflow", ID: "finance--digest"}), "maxVisits: 2")

	// The step stays, and others may join it.
	in = digest1432("a digest")
	in.Steps = append(in.Steps, StepInput{Name: "write", Role: "hunter", Instructions: "Write."})
	tr.apply(tr.render(VerbDefineWorkflow, in))
	check1536(t, tr, "a step more", "none")
}

// An open word counts only in the setting it belongs to.
func TestKeptRoleAndStep1536_AnOpenWordAsAName(t *testing.T) {
	got := strings.Join(keptLines(&registry.MemorySearchPolicy{RepoScope: "any", Authority: "any"}), "; ")
	if got != `repoScope: "any"` {
		t.Fatalf("kept %q, want the repository scope alone", got)
	}
}
