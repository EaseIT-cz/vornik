package registry

import "testing"

// GitHub #992: a preview's registry holds the proposed workflow as the
// project's default and leaves the live project alone.
func TestFixed(t *testing.T) {
	p := &Project{ID: "ns--finance", SwarmID: "sw", DefaultWorkflowID: "old"}
	r := Fixed(p, &Swarm{ID: "sw"}, &Workflow{ID: "new"})
	if got := r.GetProject(p.ID); got == nil || got.DefaultWorkflowID != "new" || p.DefaultWorkflowID != "old" {
		t.Errorf("project %+v, live default %q", got, p.DefaultWorkflowID)
	}
	if r.GetWorkflow("new") == nil || r.GetWorkflow("old") != nil || r.GetSwarm("sw") == nil {
		t.Error("the registry does not hold exactly the three objects")
	}
}
