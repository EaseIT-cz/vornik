package agentadmin

import (
	"encoding/json"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"vornik.io/vornik/internal/agentns"
	"vornik.io/vornik/internal/registry"
)

// GitHub #1432: an operator's restriction in an agent-built file is a denial,
// and no assistant's verb may lift it (the rule of #1428). Found at: review.
// Test at: integration (the real templates, rendered and parsed back).

// Every yes/no setting of the three files has a decision, and no decision is
// left over. A plain setting has no "left out" of its own, so its false can
// never be kept.
func TestKeptSwitches1432_EverySwitchIsDecided(t *testing.T) {
	found, seen := map[string]bool{}, map[reflect.Type]bool{}
	var walk func(reflect.Type)
	walk = func(ty reflect.Type) {
		for ty.Kind() == reflect.Pointer || ty.Kind() == reflect.Slice || ty.Kind() == reflect.Map || ty.Kind() == reflect.Array {
			ty = ty.Elem()
		}
		if ty.Kind() != reflect.Struct || seen[ty] {
			return
		}
		seen[ty] = true
		for i := 0; i < ty.NumField(); i++ {
			f := ty.Field(i)
			key, _, _ := strings.Cut(f.Tag.Get("yaml"), ",")
			if !f.IsExported() || key == "-" {
				continue
			}
			plain := f.Type.Kind() == reflect.Bool
			if !plain && f.Type != reflect.TypeFor[*bool]() {
				walk(f.Type)
				continue
			}
			name := ty.Name() + "." + key
			found[name] = true
			kept, decided := keptSwitches[name]
			if !decided {
				t.Errorf("%s has no decision in keptSwitches", name)
			}
			if plain && kept == keepFalse {
				t.Errorf("%s: a plain false cannot be told from left out, so it cannot be kept", name)
			}
		}
	}
	walk(reflect.TypeFor[registry.Project]())
	walk(reflect.TypeFor[registry.Swarm]())
	walk(reflect.TypeFor[registry.Workflow]())
	if len(found) < 60 {
		t.Fatalf("only %d settings examined: %v", len(found), found)
	}
	for name := range keptSwitches {
		if !found[name] {
			t.Errorf("%s is decided, but no file has it", name)
		}
	}
	// "No verb renders the block" is the reason of some decisions: outside a
	// kept line, a template names only what the verbs write themselves.
	written := []string{"broker", "broker_read_only", "broker_write", "writes", "send_resource", "shared_with_namespace", "expects_reply"}
	for _, name := range []string{tmplProject, tmplSwarm, tmplWorkflow} {
		text, err := os.ReadFile("../../configs/agent-templates/" + name)
		if err != nil {
			t.Fatal(err)
		}
		for full := range keptSwitches {
			_, key, _ := strings.Cut(full, ".")
			if regexp.MustCompile(`(?m)^\s*`+key+`: (true|false)`).Match(text) && !slices.Contains(written, key) {
				t.Errorf("%s writes %s itself; decide again whether an operator's value is lost", name, full)
			}
		}
	}
}

// edits1432 is how the operator writes each kept switch: into which files,
// after which line, and what.
var edits1432 = map[string]struct{ dir, before, text string }{
	"Project.config_assistant_enabled":         {"projects/", "broker: true\n", "config_assistant_enabled: false\n"},
	"Project.pedantic":                         {"projects/", "broker: true\n", "pedantic: true\n"},
	"ProjectNarrator.no_narration":             {"projects/", "broker: true\n", "narrator:\n  no_narration: true\n"},
	"ProjectRetention.memory_require_approval": {"projects/", "broker: true\n", "retention:\n  memory_require_approval: true\n"},
	"ProjectTaintLineage.include_subtasks":     {"projects/", "broker: true\n", "taint_lineage:\n  include_subtasks: true\n"},
	"ProjectTrading.killSwitch":                {"projects/", "broker: true\n", "trading:\n  killSwitch: true\n"},
	"MCPServerConfig.require_declared_tools":   {"projects/", "      broker_read_only: true\n", "      require_declared_tools: true\n"},
	"Swarm.config_assistant_enabled":           {"swarms/", "roles:\n", "config_assistant_enabled: false\n"},
	"SwarmRolePermissions.delegationAllowed":   {"swarms/", "        allowedTools:\n", "        delegationAllowed: false\n"},
	"MemorySearchPolicy.strictScope":           {"swarms/", "      permissions:\n", "      memorySearch:\n        repoScope: \"acme\"\n        strictScope: true\n"},
	"Workflow.config_assistant_enabled":        {"workflows/", "steps:\n", "config_assistant_enabled: false\n"},
	"Workflow.ingest_output_artifacts":         {"workflows/", "steps:\n", "ingest_output_artifacts: false\n"},
	"Workflow.pedantic":                        {"workflows/", "steps:\n", "pedantic: true\n"},
	"Workflow.require_input_artifacts":         {"workflows/", "steps:\n", "require_input_artifacts: true\n"},
}

func dir1432(path string) string { return path[:strings.Index(path, "/")+1] }

// edit1432 writes every kept switch into every file of tr.
func edit1432(t *testing.T, tr *tree) {
	t.Helper()
	for name, kept := range keptSwitches {
		e, ok := edits1432[name]
		if (kept != notKept) != ok {
			t.Fatalf("%s: kept %q, but edited here: %v", name, kept, ok)
		}
		if !ok {
			continue
		}
		for path, text := range tr.files {
			if dir1432(path) != e.dir {
				continue
			}
			out := strings.Replace(text, "\n"+e.before, "\n"+e.text+e.before, 1)
			if out == text {
				t.Fatalf("no %q in %s:\n%s", e.before, path, text)
			}
			tr.files[path] = out
		}
	}
}

// check1432 wants exactly the switches of edits1432 in every file, as the
// registry reads it.
func check1432(t *testing.T, tr *tree, when string) {
	t.Helper()
	bools := func(lines []string) []string {
		var out []string
		for _, l := range lines {
			if !strings.HasSuffix(l, ":") {
				out = append(out, strings.TrimSpace(l))
			}
		}
		slices.Sort(out)
		return out
	}
	st := tr.state()
	for path := range tr.files {
		var got, want []string
		id := strings.TrimSuffix(strings.TrimSuffix(strings.TrimPrefix(path, dir1432(path)), ".md"), ".yaml")
		switch dir1432(path) {
		case "projects/":
			got = projectSwitches(st, st.Projects[id])
		case "swarms/":
			for _, p := range st.Projects {
				if p.Swarm.ID != id {
					continue
				}
				got = keptLines(p.LoadedSwarm)
				for i := range p.LoadedSwarm.Roles {
					got = append(got, keptLines(&p.LoadedSwarm.Roles[i])...)
				}
			}
		case "workflows/":
			got = keptLines(st.Workflows[id].Loaded)
		}
		for _, e := range edits1432 {
			if e.dir == dir1432(path) {
				want = append(want, bools(strings.Split(strings.TrimSpace(e.text), "\n"))...)
			}
		}
		if got, want := bools(got), bools(want); !slices.Equal(got, want) {
			t.Errorf("%s: %s keeps %v, want %v", when, path, got, want)
		}
	}
}

// built1432 is an agent-built project with a server, a role and a workflow.
func built1432(t *testing.T) *tree {
	tr := newTree(t, "hermes")
	tr.project("finance")
	tr.approveServer("finance", "bank", "https://api.bank.example/mcp", "balance")
	tr.apply(defineRoles798(tr, hunter798(0, 0)))
	tr.apply(tr.render(VerbDefineWorkflow, digest1432("a digest")))
	return tr
}

func digest1432(purpose string) DefineWorkflowInput {
	return DefineWorkflowInput{Project: "finance", Slug: "digest", Purpose: purpose,
		Egress: json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{"n":{"type":"integer"}}}`),
		Steps:  []StepInput{{Name: "read", Role: "hunter", Instructions: "Count."}}}
}

func TestKeptSwitches1432_NoVerbLiftsOne(t *testing.T) {
	tr := built1432(t)
	for path, text := range tr.files {
		for name := range edits1432 {
			if _, key, _ := strings.Cut(name, "."); strings.Contains(text, key+":") {
				t.Errorf("%s: a verb wrote %s, which nobody chose:\n%s", path, key, text)
			}
		}
	}
	edit1432(t, tr)
	check1432(t, tr, "the operator's edit")

	step := func(when, dir string, do func()) {
		t.Helper()
		before := map[string]string{}
		for path, text := range tr.files {
			before[path] = text
		}
		do()
		changed := false
		for path, text := range tr.files {
			changed = changed || strings.HasPrefix(path, dir) && before[path] != text
		}
		if !changed {
			t.Fatalf("%s rendered nothing under %s, so nothing was checked", when, dir)
		}
		check1432(t, tr, when)
	}
	step("define_swarm", "swarms/", func() { tr.apply(defineRoles798(tr, hunter798(4096, 0))) })
	step("define_workflow", "workflows/", func() { tr.apply(tr.render(VerbDefineWorkflow, digest1432("another digest"))) })
	step("set_budget", "projects/", func() { tr.apply(tr.render(VerbSetBudget, SetBudgetInput{Project: "finance", MonthlyUSD: 1})) })
	step("add_mcp_server", "projects/", func() { tr.approveServer("finance", "fio", "https://api.fio.example/mcp", "balance") })
	step("remove", "projects/", func() {
		tr.apply(tr.render(VerbRemove, RemoveInput{Kind: "integration", Project: "finance", ID: "fio"}))
	})
	step("update_project", "projects/", func() {
		tr.apply(tr.render(VerbUpdateProject, UpdateProjectInput{Project: "finance", Purpose: json.RawMessage(`"Other."`)}))
	})
}

func TestKeptSwitches1432_ARecipeInstalledAgainKeepsThem(t *testing.T) {
	tr := shippedTree(t)
	tr.apply(tr.render(VerbInstallRecipe, shippedVars("inbox-digest")))
	edit1432(t, tr)
	check1432(t, tr, "the operator's edit")
	tr.files[workflowPath("hermes--personal--inbox-digest")] += "\n"
	c := tr.render(VerbInstallRecipe, shippedVars("inbox-digest"))
	if len(c.Ops) == 0 {
		t.Fatal("the install rendered nothing, so nothing was checked")
	}
	tr.apply(c)
	check1432(t, tr, "install_recipe")
	// A switch written back is no difference of its own.
	if c := tr.render(VerbInstallRecipe, shippedVars("inbox-digest")); len(c.Ops) != 0 {
		t.Errorf("the same recipe again changes %d files: %s", len(c.Ops), c.Sentence)
	}
}

// The operator's edit counts from the moment it is on disk: a verb replaces
// that file, whether or not the daemon has loaded it.
func TestKeptSwitches1432_AnEditNotLoadedYetCounts(t *testing.T) {
	tr := built1432(t)
	loaded := tr.state()
	edit1432(t, tr)
	for verb, in := range map[string]any{
		VerbSetBudget:      SetBudgetInput{Project: "finance", MonthlyUSD: 1},
		VerbDefineSwarm:    DefineSwarmInput{Slug: "finance", Roles: []RoleInput{hunter798(4096, 0)}},
		VerbDefineWorkflow: digest1432("another digest"),
	} {
		raw, err := json.Marshal(in)
		if err != nil {
			t.Fatal(err)
		}
		st := tr.state()
		st.Projects, st.Workflows = loaded.Projects, loaded.Workflows
		c, err := tr.r.Render(st, verb, raw)
		if err != nil || len(c.Ops) == 0 {
			t.Fatalf("%s: %v %s", verb, err, c.Reason)
		}
		tr.apply(c)
	}
	check1432(t, tr, "a verb before the reload")
}

// A file that does not parse says nothing, so what is loaded counts.
func TestKeptSwitches1432_ABrokenFileFallsBackToWhatIsLoaded(t *testing.T) {
	tr := built1432(t)
	edit1432(t, tr)
	good, broken := tr.state(), tr.state()
	for path := range broken.Sources {
		broken.Sources[path] = []byte("---\nx: [\n")
	}
	of := func(st *State) [][]string {
		p := st.Projects["hermes--finance"]
		return [][]string{projectSwitches(st, p), keptLines(swarmInForce(st, p)), keptLines(workflowInForce(st, "hermes--finance--digest"))}
	}
	want, got := of(good), of(broken)
	for i := range want {
		if len(want[i]) == 0 || !slices.Equal(got[i], want[i]) {
			t.Errorf("file %d: %v, want %v", i, got[i], want[i])
		}
	}
}

func refused1432(t *testing.T, c Change, want ...string) {
	t.Helper()
	if c.Class != Refused {
		t.Errorf("not refused: %s %s", c.Class, c.Sentence)
		return
	}
	for _, w := range want {
		if !strings.Contains(c.Reason, w) {
			t.Errorf("the refusal does not say %q: %s", w, c.Reason)
		}
	}
}

// Dropping a role and adding it again, or renaming it, lifts what the operator
// denied to it, in two calls or one, with no approval.
func TestKeptSwitches1432_ARestrictedRoleIsNotDropped(t *testing.T) {
	tr := built1432(t)
	other := RoleInput{Name: "other", Instructions: "Other.", Tools: []string{"file_read"}}
	tr.apply(defineRoles798(tr, hunter798(0, 0), other))
	path := swarmPath("hermes--finance")
	at := strings.Index(tr.files[path], `name: "other"`)
	tr.files[path] = tr.files[path][:at] + strings.Replace(tr.files[path][at:], "        allowedTools:\n", "        delegationAllowed: false\n        allowedTools:\n", 1)

	refused1432(t, defineRoles798(tr, hunter798(0, 0)), `"other"`, "delegationAllowed: false", "the operator can lift it in "+path)
	renamed := other
	renamed.Name = "another"
	refused1432(t, defineRoles798(tr, hunter798(0, 0), renamed), `"other"`)
	// Kept, it may change, and a new role may join.
	other.Instructions = "Other work."
	tr.apply(defineRoles798(tr, hunter798(0, 0), other, renamed))
	// A role without a restriction goes, as before.
	tr.apply(defineRoles798(tr, hunter798(0, 0), other))
	// Lifted by the operator, it goes too.
	tr.files[path] = strings.Replace(tr.files[path], "        delegationAllowed: false\n", "", 1)
	tr.apply(defineRoles798(tr, hunter798(0, 0)))
}

// Removing a server and adding it again needs an approval, but the card does
// not say that the operator's restriction is gone (GitHub #1455).
func TestKeptSwitches1455_ARestrictedServerIsNotRemoved(t *testing.T) {
	tr := built1432(t)
	tr.approveServer("finance", "fio", "https://api.fio.example/mcp", "balance")
	remove := func(id string) Change {
		return tr.render(VerbRemove, RemoveInput{Kind: "integration", Project: "finance", ID: id})
	}
	plain := remove("bank")
	tr.mustClass(plain, Inert) // without a restriction it goes, as before

	path := projectPath("hermes--finance")
	const name, line = "    - name: \"bank\"\n", "      require_declared_tools: true\n"
	unrestricted := tr.files[path]
	restricted := strings.Replace(unrestricted, name, name+line, 1)
	if restricted == unrestricted {
		t.Fatalf("no server entry in %s:\n%s", path, unrestricted)
	}
	tr.files[path] = restricted
	refused1432(t, remove("bank"), `"bank"`, path, "require_declared_tools: true", "the operator can lift it")
	tr.mustClass(remove("fio"), Inert) // another server's restriction does not hold it

	// The write side goes with the base entry, so its restriction counts too.
	tr.files[path] = strings.Replace(unrestricted, name, "    - name: \"bank"+agentns.WriteSuffix+"\"\n"+line+name, 1)
	refused1432(t, remove("bank"), "require_declared_tools: true")

	tr.files[path] = unrestricted // lifted by the operator
	tr.apply(remove("bank"))
}

// A project removed and created again under its name takes no approval, and
// neither do its roles: each file's switch would be gone.
func TestKeptSwitches1432_ARestrictedFileIsNotRemoved(t *testing.T) {
	remove := func(tr *tree) Change { return tr.render(VerbRemove, RemoveInput{Kind: "project", ID: "finance"}) }

	plain := built1432(t)
	c := remove(plain)
	plain.mustClass(c, Inert)
	plain.apply(c)
	c = plain.render(VerbCreateProject, CreateProjectInput{Slug: "finance", Purpose: "Money."})
	plain.mustClass(c, Inert) // the way round, were the removal not refused
	plain.apply(c)

	for name, e := range edits1432 {
		tr := built1432(t)
		for path, text := range tr.files {
			if dir1432(path) == e.dir {
				tr.files[path] = strings.Replace(text, "\n"+e.before, "\n"+e.text+e.before, 1)
			}
		}
		_, key, _ := strings.Cut(name, ".")
		refused1432(t, remove(tr), key+": "+keptSwitches[name], "the operator can lift it")
		wf := tr.render(VerbRemove, RemoveInput{Kind: "workflow", ID: "finance--digest"})
		if e.dir == "workflows/" {
			refused1432(t, wf, key, workflowPath("hermes--finance--digest"))
		} else {
			tr.mustClass(wf, Inert)
		}
	}
}
