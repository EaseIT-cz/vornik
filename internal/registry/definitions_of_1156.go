package registry

import (
	"sort"

	"vornik.io/vornik/internal/agentns"
)

// Definition names a swarm or workflow file.
type Definition struct {
	Kind string // "swarm" | "workflow"
	ID   string
}

// Path is the definition's file, relative to the config directory.
func (d Definition) Path() string { return d.Kind + "s/" + d.ID + ".md" }

func (d Definition) String() string { return d.Kind + " " + d.ID }

// DefinitionsLeftBy says what p's deletion would leave behind (GitHub #1156;
// project archival design, section K). owned belong to p alone, so they go
// with it: a project copy (OwnerProject, #1225), an agent project's swarm and
// its workflows. A definition something else still names is not among them.
// unused are shared definitions p uses and no other project does; they stay,
// and the caller names them.
func (r *Registry) DefinitionsLeftBy(p *Project) (owned, unused []Definition) {
	if r == nil || p == nil {
		return nil, nil
	}
	_, agent := agentns.FromID(p.ID)
	belongs := func(w *Workflow) bool {
		return w.OwnerProject == p.ID || (agent && agentns.ProjectOf(w.ID) == p.ID)
	}
	otherSwarms, otherWorkflows := map[string]bool{}, map[string]bool{}
	for _, q := range r.ListProjects() {
		if q == nil || q.ID == p.ID {
			continue
		}
		otherSwarms[q.SwarmID] = true
		for _, id := range r.WorkflowsUsedBy(q) {
			otherWorkflows[id] = true
		}
	}

	workflows := r.ListWorkflows()
	kept := r.namedOutside(workflows, belongs, otherWorkflows)
	for _, w := range workflows {
		if belongs(w) && !kept[w.ID] {
			owned = append(owned, Definition{"workflow", w.ID})
		}
	}
	for _, id := range r.WorkflowsUsedBy(p) {
		if w := r.GetWorkflow(id); w != nil && !belongs(w) && !otherWorkflows[id] {
			unused = append(unused, Definition{"workflow", id})
		}
	}
	if s := r.GetSwarm(p.SwarmID); s != nil && !otherSwarms[s.ID] {
		if s.OwnerProject == p.ID || (agent && s.ID == p.ID) {
			owned = append(owned, Definition{"swarm", s.ID})
		} else {
			unused = append(unused, Definition{"swarm", s.ID})
		}
	}
	for _, l := range [][]Definition{owned, unused} {
		sort.Slice(l, func(i, j int) bool { return l[i].String() < l[j].String() })
	}
	return owned, unused
}

// namedOutside returns the workflows something that stays names: another
// project (used), or a workflow that does not belong to the deleted one, and
// what those name in turn.
func (r *Registry) namedOutside(workflows []*Workflow, belongs func(*Workflow) bool, used map[string]bool) map[string]bool {
	var queue []string
	for id := range used {
		queue = append(queue, id)
	}
	for _, w := range workflows {
		if !belongs(w) {
			queue = append(queue, WorkflowsNamedBy(w)...)
		}
	}
	kept := map[string]bool{}
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		if kept[id] {
			continue
		}
		kept[id] = true
		queue = append(queue, WorkflowsNamedBy(r.GetWorkflow(id))...)
	}
	return kept
}

// WorkflowsNamedBy returns the workflows w's file names: its steps' and its hand-over's.
func WorkflowsNamedBy(w *Workflow) []string {
	ids := StepWorkflowRefs(w)
	if w != nil && w.Broker != nil && w.Broker.HandOver != nil {
		ids = append(ids, w.Broker.HandOver.Workflow)
	}
	return ids
}
