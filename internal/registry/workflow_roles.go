package registry

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
)

// Roles a workflow needs, checked against every project that runs it (GitHub
// #1538). The load checks only a project's default workflow, and only the run
// itself refused the others: a workflow file replaced by an old proposal then
// failed each task sent to it.

// ErrWorkflowRolesMissing refuses a workflow change that a project running the
// workflow could not execute.
var ErrWorkflowRolesMissing = errors.New("the changed workflow needs roles that a project running it does not have")

// MissingRoles returns, sorted, "step -> role" for each agent or plan step
// whose role swarm lacks. A plan step falls back to the swarm's lead role, as
// the executor runs it.
func (w *Workflow) MissingRoles(swarm *Swarm) []string {
	if w == nil || swarm == nil {
		return nil
	}
	var out []string
	for id, step := range w.Steps {
		if step.Role == "" || (step.Type != "agent" && step.Type != "plan") {
			continue
		}
		role := step.Role
		has := func(r SwarmRole) bool { return r.Name == role }
		if slices.ContainsFunc(swarm.Roles, has) {
			continue
		}
		if step.Type == "plan" && swarm.LeadRole != "" {
			role = swarm.LeadRole
			if slices.ContainsFunc(swarm.Roles, has) {
				continue
			}
		}
		out = append(out, fmt.Sprintf("step '%s' needs role '%s'", id, role))
	}
	sort.Strings(out)
	return out
}

// workflowsRunBy returns the workflows each project can run: those its file
// names, those another project's call_project step names for it, and those the
// steps of these delegate to or fan out to.
func workflowsRunBy(projects map[string]*Project, workflows map[string]*Workflow) map[string]map[string]bool {
	out := make(map[string]map[string]bool, len(projects))
	for id, p := range projects {
		out[id] = map[string]bool{}
		for _, wf := range ProjectFileWorkflowRefs(p) {
			out[id][wf] = true
		}
	}
	for _, wf := range workflows {
		if wf == nil {
			continue
		}
		for _, step := range wf.Steps {
			if runs := out[step.TargetProject]; runs != nil && step.TargetWorkflow != "" {
				runs[step.TargetWorkflow] = true
			}
		}
	}
	for _, runs := range out {
		addReachable(runs, workflows)
	}
	return out
}

// addReachable adds to runs every workflow that a step of one in it delegates
// or fans out to.
func addReachable(runs map[string]bool, workflows map[string]*Workflow) {
	queue := slices.Collect(maps.Keys(runs))
	for len(queue) > 0 {
		wf := workflows[queue[0]]
		queue = queue[1:]
		if wf == nil {
			continue
		}
		for _, step := range wf.Steps {
			next := []string{step.DelegatedWorkflow}
			for _, b := range step.Branches {
				next = append(next, b.Workflow)
			}
			for _, id := range next {
				if id != "" && !runs[id] {
					runs[id] = true
					queue = append(queue, id)
				}
			}
		}
	}
}

// StagedMissingRoles lists, for the staged configuration, every workflow a
// project can run and whose roles its swarm lacks, beyond its default one,
// which the load itself checks. It is a doctor warning and not a load error:
// the project's other work runs, and commands that refuse any load error, such
// as `vornikctl retention run`, must not stop for it.
func (r *Registry) StagedMissingRoles() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	cfg := r.staged
	if cfg == nil {
		return nil
	}
	var out []string
	for projectID, runs := range workflowsRunBy(cfg.projects, cfg.workflows) {
		p := cfg.projects[projectID]
		for wfID := range runs {
			if wfID == p.DefaultWorkflowID {
				continue
			}
			if missing := cfg.workflows[wfID].MissingRoles(cfg.swarms[p.SwarmID]); len(missing) > 0 {
				out = append(out, fmt.Sprintf("project '%s' can run workflow '%s', but swarm '%s' cannot: %s; a task sent to it fails",
					projectID, wfID, p.SwarmID, strings.Join(missing, ", ")))
			}
		}
	}
	sort.Strings(out)
	return out
}

// CheckWorkflowRoles refuses (ErrWorkflowRolesMissing) a changed workflow that
// some project running it lacks the roles for.
func (r *Registry) CheckWorkflowRoles(changed *Workflow) error {
	if changed == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	var problems []string
	for projectID, runs := range workflowsRunBy(r.projects, r.workflows) {
		if !runs[changed.ID] {
			continue
		}
		p := r.projects[projectID]
		if missing := changed.MissingRoles(r.swarms[p.SwarmID]); len(missing) > 0 {
			problems = append(problems, fmt.Sprintf("project '%s' (swarm '%s'): %s", projectID, p.SwarmID, strings.Join(missing, ", ")))
		}
	}
	if len(problems) == 0 {
		return nil
	}
	sort.Strings(problems)
	return fmt.Errorf("%w: %s", ErrWorkflowRolesMissing, strings.Join(problems, "; "))
}
