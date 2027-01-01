package registry

// Output contracts a role can never meet (GitHub #1123; config-class drift
// detection design, amendment 2026-12-15).

import (
	"fmt"
	"sort"
	"strings"

	"vornik.io/vornik/internal/agenttools"
)

// FileWritingTools are the built-in tools that create or change a file in
// the workspace. A step whose require_output_glob is bound to a role that
// declares a tool list with none of these can never pass. run_shell is here
// because it can write, not because it always does.
var FileWritingTools = map[string]struct{}{
	"file_write":      {},
	"file_edit":       {},
	"run_shell":       {},
	"document_render": {}, // writes the rendered file
}

// NotFileWritingTools are the other Acts tools of the agent tool catalogue,
// each with why it is not how a role writes its output. A test pins the two
// tables to the catalogue both ways: a new Acts tool fails the build until
// it is filed in one of them.
var NotFileWritingTools = map[string]string{
	"test_run":                "runs a fixed test command; not how a role writes its output",
	"lint_run":                "runs a fixed lint command; not how a role writes its output",
	"typecheck_run":           "runs a fixed type-check command; not how a role writes its output",
	"backlog_deposit":         "acts outside the workspace (the project backlog)",
	"query_api":               "acts outside the workspace (a declared API)",
	"forge_add_labels":        "acts outside the workspace (the forge)",
	"forge_set_labels":        "acts outside the workspace (the forge)",
	"forge_close_issue":       "acts outside the workspace (the forge)",
	"forge_add_comment":       "acts outside the workspace (the forge)",
	"forge_set_customer_line": "acts outside the workspace (the forge)",
	"forge_move_label":        "acts outside the workspace (the forge)",
}

// canWriteFiles reports whether a role could ever write a file in its
// project: one of its own entries (or of the executor's default set, which
// includes file_write) names a FileWritingTools entry the project admits.
func canWriteFiles(lists agenttools.Allowlist) bool {
	for _, t := range lists.Declared() {
		t = strings.TrimSpace(t)
		if _, ok := FileWritingTools[t]; ok && lists.ProjectAdmits(t) {
			return true
		}
	}
	return false
}

// OutputContractViolations lists, for each project, every agent or plan
// step of the workflows it runs (its default and its
// adaptiveCandidateWorkflows) whose require_output_glob its role cannot
// meet. A role missing from the swarm is the missing-role check's finding,
// not this one. The adaptive router step is not modelled: its tool-free
// state is set at run time. Sorted, one line per violation.
func OutputContractViolations(r *Registry) []string {
	var out []string
	for _, p := range r.ListProjects() {
		if p == nil {
			continue
		}
		sw := r.GetSwarm(p.SwarmID)
		if sw == nil {
			continue
		}
		roles := make(map[string]SwarmRole, len(sw.Roles))
		for _, role := range sw.Roles {
			roles[role.Name] = role
		}
		seen := map[string]bool{}
		for _, wid := range append([]string{p.DefaultWorkflowID}, p.AdaptiveCandidateWorkflows...) {
			if wid == "" || seen[wid] {
				continue
			}
			seen[wid] = true
			wf := r.GetWorkflow(wid)
			if wf == nil {
				continue
			}
			out = append(out, stepContractViolations(p, wf, roles)...)
		}
	}
	sort.Strings(out)
	return out
}

func stepContractViolations(p *Project, wf *Workflow, roles map[string]SwarmRole) []string {
	var out []string
	for stepID, st := range wf.Steps {
		if (st.Type != "agent" && st.Type != "plan") || strings.TrimSpace(st.RequireOutputGlob) == "" || st.Role == "" {
			continue
		}
		role, ok := roles[st.Role]
		if !ok || canWriteFiles(p.ToolAllowlist(role)) {
			continue
		}
		out = append(out, fmt.Sprintf("project %q workflow %q step %q: require_output_glob needs a file, but role %q holds no tool that writes one (add file_write to the role, and to the project's permissions.allowedTools when it has that list)",
			p.ID, wf.ID, stepID, st.Role))
	}
	return out
}
