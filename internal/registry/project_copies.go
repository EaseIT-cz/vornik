package registry

import (
	"fmt"
	"sort"
	"strings"
)

// Project copies (GitHub #1225; security and tenancy design, amendment
// 2026-12-21): a definition a project owns, and what a project uses.

// ProjectFileWorkflowRefs returns the workflow ids p's own project file
// names, each once: the default, the adaptive candidates, the webhook
// sources', the GitHub App's, forge CI's and autonomy's. These are the
// references a project copy repoints.
func ProjectFileWorkflowRefs(p *Project) []string {
	if p == nil {
		return nil
	}
	ids := []string{p.DefaultWorkflowID, p.GitHubApp.ReplyWorkflowID, p.GitHubApp.PRReviewWorkflowID,
		p.GitHubApp.CIWorkflowID, p.Forge.CI.SuccessWorkflowID, p.Autonomy.WorkflowID}
	ids = append(ids, p.AdaptiveCandidateWorkflows...)
	for _, src := range p.Webhooks.Sources {
		ids = append(ids, src.WorkflowID, src.ReplyWorkflowID, src.ChangeRequestWorkflowID, src.CIWorkflowID)
	}
	return uniqueNonEmpty(ids)
}

// StepWorkflowRefs returns the workflow ids w's steps name: a delegation
// pin, a parallel branch's workflow, call_project's target and a spawned
// project's first workflow.
func StepWorkflowRefs(w *Workflow) []string {
	if w == nil {
		return nil
	}
	var ids []string
	for _, st := range w.Steps {
		ids = append(ids, st.DelegatedWorkflow, st.TargetWorkflow)
		for _, b := range st.Branches {
			ids = append(ids, b.Workflow)
		}
		if st.InitialTask != nil {
			ids = append(ids, st.InitialTask.Workflow)
		}
	}
	return uniqueNonEmpty(ids)
}

// WorkflowsUsedBy returns every workflow p uses: its project file's
// references, closed over the steps of those workflows. Because a step may
// not name another project's copy (stripInvalidOwnership), the closure
// never reaches one.
func (r *Registry) WorkflowsUsedBy(p *Project) []string {
	if p == nil {
		return nil
	}
	seen := map[string]bool{}
	queue := ProjectFileWorkflowRefs(p)
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		if seen[id] {
			continue
		}
		seen[id] = true
		if w := r.GetWorkflow(id); w != nil {
			queue = append(queue, StepWorkflowRefs(w)...)
		}
	}
	out := make([]string, 0, len(seen))
	for id := range seen {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

// stripInvalidOwnership enforces ownership before the project checks run.
// A workflow whose step names a workflow another project owns is removed;
// a workflow may name its own project's copy. A project that references a
// swarm or workflow another project owns is removed. Each removal is
// returned as a warning naming the copy.
func stripInvalidOwnership(cfg *ConfigSet) []error {
	var errs []error
	ownerOf := func(id string) string {
		if w, ok := cfg.workflows[id]; ok {
			return w.OwnerProject
		}
		return ""
	}
	for id, w := range cfg.workflows {
		for _, ref := range StepWorkflowRefs(w) {
			if o := ownerOf(ref); o != "" && o != w.OwnerProject {
				errs = append(errs, fmt.Errorf("workflow '%s' names workflow '%s' in a step, which project '%s' owns", id, ref, o))
				delete(cfg.workflows, id)
				break
			}
		}
	}
	for pid, p := range cfg.projects {
		if s, ok := cfg.swarms[p.SwarmID]; ok && s.OwnerProject != "" && s.OwnerProject != pid {
			errs = append(errs, fmt.Errorf("project '%s' references swarm '%s', which project '%s' owns", pid, p.SwarmID, s.OwnerProject))
			delete(cfg.projects, pid)
			continue
		}
		for _, ref := range ProjectFileWorkflowRefs(p) {
			if o := ownerOf(ref); o != "" && o != pid {
				errs = append(errs, fmt.Errorf("project '%s' references workflow '%s', which project '%s' owns", pid, ref, o))
				delete(cfg.projects, pid)
				break
			}
		}
	}
	return errs
}

func uniqueNonEmpty(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}
