package api

import (
	"fmt"
	"sort"
	"strings"

	"vornik.io/vornik/internal/registry"
)

// checkWorkflowSwarmCompat reports projects whose swarm cannot satisfy
// the roles of the workflow they'll actually run.
//
// The check is deliberately scoped to each project's DefaultWorkflowID:
//
//   - autonomy create_task now falls back to that default when the LLM
//     omits a workflow_id (see commit 0e7241d). The adaptive workflow's
//     router also picks one of the project's adaptiveCandidateWorkflows
//     and the executor runs it as a child task, so the output-contract
//     rule (GitHub #1123) checks those candidates too.
//   - An earlier version of this check iterated every project × every
//     registered workflow. On a deployment with 5 workflows and 6
//     projects, that produced 14 WARNING findings for combinations no
//     one had ever attempted to run — pure noise that trained operators
//     to ignore the check entirely.
//
// Severity stays WARNING: a wrong default blocks the project at the
// first tick rather than at request time, but it's still preferable
// to an ERROR that would refuse reload over a latent mismatch.
func (h *DoctorHandlers) checkWorkflowSwarmCompat() DoctorCheck {
	const name = "workflow_swarm_compat"
	if h.configDir == "" {
		return DoctorCheck{Name: name, Status: "SKIPPED", Message: "no config directory configured, skipping"}
	}

	reg := registry.New()
	// Same rationale as role_prompt_sanity: config_validation surfaces
	// the underlying error; we still run our check on whatever loaded.
	_ = reg.Load(h.configDir)

	projects := reg.ListProjects()
	swarms := reg.ListSwarms()

	// Build swarm roles map once.
	swarmRoles := make(map[string]map[string]bool, len(swarms))
	for _, sw := range swarms {
		if sw == nil {
			continue
		}
		roles := make(map[string]bool, len(sw.Roles))
		for _, r := range sw.Roles {
			roles[r.Name] = true
		}
		swarmRoles[sw.ID] = roles
	}

	var items []string
	for _, p := range projects {
		if p == nil {
			continue
		}
		if p.DefaultWorkflowID == "" {
			// Baseline registry validator rejects projects with no
			// DefaultWorkflowID at load, so this should never trip.
			// If it does, config_validation reports it; skip here to
			// avoid double-reporting.
			continue
		}
		roles, ok := swarmRoles[p.SwarmID]
		if !ok {
			// Project references a missing swarm. Baseline validator
			// catches this; skip.
			continue
		}
		wf := reg.GetWorkflow(p.DefaultWorkflowID)
		if wf == nil {
			// Missing default workflow — same baseline guard applies.
			continue
		}
		missing := missingRolesForWorkflow(wf, roles)
		if len(missing) == 0 {
			continue
		}
		items = append(items, fmt.Sprintf(
			"project %q (swarm %q) cannot run its default workflow %q: missing role(s) %s",
			p.ID, p.SwarmID, wf.ID, strings.Join(missing, ", "),
		))
	}

	// GitHub #1123: a step whose require_output_glob its role can never
	// meet, in the default or an adaptive candidate (one helper, shared
	// with the daemon's load-time warning).
	items = append(items, registry.OutputContractViolations(reg)...)
	// GitHub #1428: a role asked for delegatedTasks that may not delegate.
	denied := registry.DeniedDelegations(reg)
	var summary []string
	if n := countProjectsInItems(items); n > 0 {
		summary = append(summary, fmt.Sprintf("%d project(s) have a workflow they cannot run in the configured swarm", n))
	}
	if len(denied) > 0 {
		summary = append(summary, fmt.Sprintf("%d role(s) or step(s) ask for subtasks that the role may not create", len(denied)))
	}
	items = append(items, denied...)
	// GitHub #1495: roles that the change of the default in 2027.2 reaches.
	asked, unset := registry.UnsetDelegations(reg)
	if len(asked) > 0 {
		summary = append(summary, fmt.Sprintf("%d role(s) or step(s) ask for subtasks that the role may create only until 2027.2", len(asked)))
	}
	items = append(items, asked...)

	if len(items) == 0 {
		return DoctorCheck{
			Name:    name,
			Status:  "OK",
			Message: fmt.Sprintf("%d project(s): every workflow they run is runnable in their swarm%s", len(projects), unsetDelegationNote(unset)),
		}
	}
	sort.Strings(items)
	return DoctorCheck{
		Name:    name,
		Status:  "WARNING",
		Message: strings.Join(summary, "; "),
		Items:   items,
	}
}

// unsetDelegationNote names the roles that leave delegationAllowed out though
// nothing asks them to delegate: nothing to do, so the check stays OK.
func unsetDelegationNote(unset []string) string {
	if len(unset) == 0 {
		return ""
	}
	return fmt.Sprintf("; %d role(s) leave permissions.delegationAllowed out, which means yes until 2027.2 and no from then on: %s", len(unset), strings.Join(unset, ", "))
}

// missingRolesForWorkflow returns the set of roles a workflow's agent /
// plan steps require that the swarm's role list doesn't cover. Ordered
// so report lines are stable between doctor runs.
func missingRolesForWorkflow(wf *registry.Workflow, roles map[string]bool) []string {
	seen := map[string]bool{}
	var out []string
	for _, step := range wf.Steps {
		if step.Type != "agent" && step.Type != "plan" {
			continue
		}
		if step.Role == "" {
			continue
		}
		if roles[step.Role] {
			continue
		}
		if seen[step.Role] {
			continue
		}
		seen[step.Role] = true
		out = append(out, step.Role)
	}
	sort.Strings(out)
	return out
}

// countProjectsInItems counts the distinct projects named by the items,
// each of which starts with project "<id>".
func countProjectsInItems(items []string) int {
	seen := map[string]bool{}
	for _, it := range items {
		if strings.HasPrefix(it, "project \"") {
			rest := it[len("project \""):]
			if i := strings.Index(rest, "\""); i >= 0 {
				seen[rest[:i]] = true
			}
		}
	}
	return len(seen)
}
