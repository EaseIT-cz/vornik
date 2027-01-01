package registry

// Fixed returns a registry that holds exactly these three objects and reads no
// files. A preview of a workflow that waits for approval uses it (GitHub #992):
// the live project and swarm with the proposed workflow, so the server-side
// tool gates resolve the caller's step from the definition that is running.
func Fixed(p *Project, sw *Swarm, wf *Workflow) *Registry {
	only := *p
	only.DefaultWorkflowID = wf.ID // the project's own default is not here to resolve
	r := New()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.applyActiveLocked(&ConfigSet{
		projects:  map[string]*Project{p.ID: &only},
		swarms:    map[string]*Swarm{sw.ID: sw},
		workflows: map[string]*Workflow{wf.ID: wf},
	})
	return r
}
