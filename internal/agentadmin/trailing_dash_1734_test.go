package agentadmin

import (
	"encoding/json"
	"strings"
	"testing"

	"vornik.io/vornik/internal/registry"
)

// Issue #1734 (audit #1697 lane 03 F5): a slug ending in "-" passes
// slugRe, so WorkflowID builds ns--mail---x and the structural owner
// lookup (agentns.ProjectOf) cuts at the first "--" and returns
// ns--mail, not ns--mail-. Creation refuses a trailing dash; checkSlug
// itself keeps accepting one, so an existing project named that way
// stays readable (show_workflow) and removable (remove does not check).
// Found at: unit (audit by reading the code). Regression test at: unit
// checkNewSlug / create_project / checkWorkflowFields, and unit
// ParseShowWorkflowInput for the readable side.
func TestTrailingDash1734_NewSlugRefused(t *testing.T) {
	if err := checkNewSlug("slug", "mail-"); err == nil || !strings.Contains(err.Error(), "trailing dash") {
		t.Fatalf("checkNewSlug accepted mail- or said nothing about the trailing dash: %v", err)
	}
	if err := checkNewSlug("slug", "mail-x"); err != nil {
		t.Fatalf("checkNewSlug refused mail-x: %v", err)
	}
	if err := checkSlug("slug", "mail-"); err != nil {
		t.Fatalf("checkSlug must still accept an existing trailing-dash slug for reads: %v", err)
	}
}

func TestTrailingDash1734_CreateProjectRefused(t *testing.T) {
	tr := newTree(t, "hermes")
	c := tr.render(VerbCreateProject, CreateProjectInput{Slug: "mail-", Purpose: "Read my mail"})
	if c.Class != Refused || !strings.Contains(c.Reason, "trailing dash") {
		t.Fatalf("create_project accepted mail-: class %s reason %q", c.Class, c.Reason)
	}
	tr.mustClass(tr.render(VerbCreateProject, CreateProjectInput{Slug: "mail-x", Purpose: "Read my mail"}), Inert)
}

func TestTrailingDash1734_DefineWorkflowTrailingDashRefused(t *testing.T) {
	if why := checkWorkflowFields(DefineWorkflowInput{Slug: "x-", Purpose: "p"}); !strings.Contains(why, "trailing dash") {
		t.Fatalf("define_workflow accepted workflow slug x-: %q", why)
	}
	if why := checkWorkflowFields(DefineWorkflowInput{Slug: "xx", Purpose: "p"}); why != "" {
		t.Fatalf("define_workflow refused workflow slug xx: %q", why)
	}
}

func TestTrailingDash1734_ExistingProjectStillReadable(t *testing.T) {
	if _, err := ParseShowWorkflowInput("hermes", json.RawMessage(`{"project":"mail-","slug":"digest"}`)); err != nil {
		t.Fatalf("show_workflow cannot read an existing trailing-dash project: %v", err)
	}
}

// Issue #1734 (audit #1697 lane 03 F6): update_project with
// shared_memory:true and a raised max_concurrent_tasks returned the
// shared-memory sentence first, so the raise was applied but never
// named. The sentence now names both, in the limit branch's words.
// Found at: unit (audit by reading the code). Regression test at: unit
// VerbUpdateProject.
func TestUpdateProjectSharedMemoryNamesRaisedLimit1734(t *testing.T) {
	st := metadataState()
	st.Projects["hermes--news"].MaxConcurrentTasks = 1
	st.MaxConcurrentTasksCap = 2
	on := true
	raw, err := json.Marshal(UpdateProjectInput{Project: "news", SharedMemory: &on, MaxConcurrentTasks: json.RawMessage("2")})
	if err != nil {
		t.Fatal(err)
	}
	c, err := (&Renderer{}).Render(st, VerbUpdateProject, raw)
	if err != nil || c.Class != Widening {
		t.Fatalf("shared-memory raise: class %s reason %q: %v", c.Class, c.Reason, err)
	}
	for _, want := range []string{"share memory", "run up to 2 tasks at once (now 1)"} {
		if !strings.Contains(c.Sentence, want) {
			t.Errorf("sentence %q lacks %q", c.Sentence, want)
		}
	}
	// Shared memory without a raise keeps its sentence and names no raise.
	st2 := metadataState()
	st2.Projects["hermes--news"].MaxConcurrentTasks = 1
	st2.MaxConcurrentTasksCap = 2
	raw2, _ := json.Marshal(UpdateProjectInput{Project: "news", SharedMemory: &on})
	c2, err := (&Renderer{}).Render(st2, VerbUpdateProject, raw2)
	if err != nil || !strings.Contains(c2.Sentence, "share memory") || strings.Contains(c2.Sentence, "run up to") {
		t.Errorf("shared memory alone: sentence %q: %v", c2.Sentence, err)
	}
}

// A project that already ends in a dash takes no new workflow: the ID would
// name another project's (review of draft #1774).
func TestTrailingDash1734_ExistingProjectTakesNoNewWorkflow(t *testing.T) {
	st := &State{Namespace: "hermes", Projects: map[string]*ProjectState{
		"hermes--mail-": {ID: "hermes--mail-", Loaded: &registry.Project{}, LoadedSwarm: &registry.Swarm{}}}}
	c, err := (&Renderer{}).Render(st, VerbDefineWorkflow, json.RawMessage(`{"project":"mail-","slug":"digest","purpose":"p","steps":[]}`))
	if err != nil || c.Class != Refused || !strings.Contains(c.Reason, "trailing dash") {
		t.Errorf("define_workflow: class %s reason %q: %v", c.Class, c.Reason, err)
	}
	if _, why := (&Renderer{}).planInstall(st, InstallRecipeInput{Project: "mail-"}, &Recipe{}, nil); !strings.Contains(why, "trailing dash") {
		t.Errorf("install_recipe: %q", why)
	}
}
