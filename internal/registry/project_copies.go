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
	var ids []string
	for _, f := range projectWorkflowFields(p) {
		ids = append(ids, f.id)
	}
	return uniqueNonEmpty(ids)
}

// ProjectWorkflowRefFields returns the settings of p's project file that name
// workflowID.
func ProjectWorkflowRefFields(p *Project, workflowID string) []string {
	var fields []string
	for _, f := range projectWorkflowFields(p) {
		if f.id == workflowID {
			fields = append(fields, f.field)
		}
	}
	return uniqueNonEmpty(fields)
}

type workflowField struct{ field, id string }

func projectWorkflowFields(p *Project) []workflowField {
	if p == nil {
		return nil
	}
	out := []workflowField{
		{"defaultWorkflowId", p.DefaultWorkflowID},
		{"github_app.reply_workflow_id", p.GitHubApp.ReplyWorkflowID},
		{"github_app.pr_review_workflow_id", p.GitHubApp.PRReviewWorkflowID},
		{"github_app.ci_workflow_id", p.GitHubApp.CIWorkflowID},
		{"forge.ci.success_workflow_id", p.Forge.CI.SuccessWorkflowID},
		{"autonomy.workflow_id", p.Autonomy.WorkflowID},
	}
	for _, id := range p.AdaptiveCandidateWorkflows {
		out = append(out, workflowField{"adaptiveCandidateWorkflows", id})
	}
	for _, id := range p.Missions.Workflows {
		out = append(out, workflowField{"missions.workflows", id})
	}
	for _, src := range p.Webhooks.Sources {
		at := "webhooks.sources[" + src.Name + "]."
		out = append(out, workflowField{at + "workflow_id", src.WorkflowID}, workflowField{at + "reply_workflow_id", src.ReplyWorkflowID},
			workflowField{at + "change_request_workflow_id", src.ChangeRequestWorkflowID}, workflowField{at + "ci_workflow_id", src.CIWorkflowID})
	}
	return out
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
		if p.IsArchived() { // see stripInvalidProjects
			continue
		}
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
