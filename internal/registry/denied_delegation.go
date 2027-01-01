package registry

import (
	"fmt"
	"sort"
	"strings"
)

// DeniedDelegations lists each role with delegationAllowed: false that is asked
// for delegatedTasks all the same: by its own prompt, or by an agent step that
// names no delegated_workflow. The executor refuses such an answer (GitHub
// #1428; delegation-engine design, amendment 2026-12-26). It covers the swarms
// that projects use. It reads prompts, so it does not see a model that
// delegates without being asked. Sorted, one line per role or step.
func DeniedDelegations(r *Registry) []string {
	var out []string
	for _, sw := range usedSwarms(r) {
		for _, role := range sw.Roles {
			if role.Permissions.DelegationDenied() {
				out = append(out, askedToDelegate(r, sw, role, "its permissions.delegationAllowed is false, so they are refused; set it to true, or name delegated_workflow on the step")...)
			}
		}
	}
	sort.Strings(out)
	return out
}

// UnsetDelegations reports the roles that leave delegationAllowed out, which
// means allowed until 2027.2 and not allowed from then on (GitHub #1495).
// asked holds the ones asked for delegatedTasks, as DeniedDelegations finds
// them: they would stop working. unset names every such role, "swarm/role".
func UnsetDelegations(r *Registry) (asked, unset []string) {
	for _, sw := range usedSwarms(r) {
		for _, role := range sw.Roles {
			if role.Permissions.DelegationAllowed != nil {
				continue
			}
			unset = append(unset, sw.ID+"/"+role.Name)
			asked = append(asked, askedToDelegate(r, sw, role, "it leaves permissions.delegationAllowed out; from 2027.2 that means no, so set it to true")...)
		}
	}
	sort.Strings(asked)
	sort.Strings(unset)
	return asked, unset
}

// usedSwarms returns each swarm that a project uses, once.
func usedSwarms(r *Registry) []*Swarm {
	var out []*Swarm
	seen := map[string]bool{}
	for _, p := range r.ListProjects() {
		if p == nil || seen[p.SwarmID] {
			continue
		}
		seen[p.SwarmID] = true
		if sw := r.GetSwarm(p.SwarmID); sw != nil {
			out = append(out, sw)
		}
	}
	return out
}

// askedToDelegate returns one line for each prompt that asks role for
// delegatedTasks: its own, and each agent step without delegated_workflow.
func askedToDelegate(r *Registry, sw *Swarm, role SwarmRole, why string) []string {
	const asks = "delegatedTasks"
	var out []string
	if strings.Contains(role.SystemPrompt, asks) {
		out = append(out, fmt.Sprintf("swarm %q role %q: its prompt asks for delegatedTasks, but %s", sw.ID, role.Name, why))
	}
	for _, wf := range r.ListWorkflows() {
		for stepID, st := range wf.Steps {
			if st.Type == "agent" && st.Role == role.Name && strings.TrimSpace(st.DelegatedWorkflow) == "" && strings.Contains(st.Prompt, asks) {
				out = append(out, fmt.Sprintf("workflow %q step %q asks role %q of swarm %q for delegatedTasks, but %s", wf.ID, stepID, role.Name, sw.ID, why))
			}
		}
	}
	return out
}
