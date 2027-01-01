package api

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"vornik.io/vornik/internal/forge"
	"vornik.io/vornik/internal/registry"
)

// gitLabPipelineFile is the only path a GitLab pipeline has in forge.ci's filters.
const gitLabPipelineFile = ".gitlab-ci.yml"

// forgeSwitches are the project keys that switch a forge feature on
// (GitHub #1138; forge-provider-design.md §10.6a).
var forgeSwitches = []struct {
	key     string
	feature forge.Feature
	on      func(*registry.Project, *registry.Registry) bool
}{
	{"forge.ci.enabled", forge.FeatureCIOutcomes, func(p *registry.Project, _ *registry.Registry) bool { return p.Forge.CI.Enabled }},
	{"webhooks.sources[].reply_workflow_id", forge.FeatureThreadReplies, func(p *registry.Project, _ *registry.Registry) bool {
		return slices.ContainsFunc(p.Webhooks.Sources, func(s registry.ProjectWebhookSource) bool {
			return strings.TrimSpace(s.ReplyWorkflowID) != ""
		})
	}},
	{"autonomy.mode: backlog with a workflow that opens a change request", forge.FeatureBacklogDrafts, func(p *registry.Project, reg *registry.Registry) bool {
		id := strings.TrimSpace(p.Autonomy.WorkflowID)
		if id == "" {
			id = p.DefaultWorkflowID
		}
		return p.Autonomy.Enabled && p.Autonomy.Mode == registry.AutonomyModeBacklog &&
			slices.Contains(reg.GetWorkflow(id).SystemHandlers(), "forge.open_change_request")
	}},
	{"forge.issues.labels_enabled", forge.FeatureWriteIssues, func(p *registry.Project, _ *registry.Registry) bool { return p.Forge.Issues.LabelsEnabled }},
	{"forge.issues.close_enabled", forge.FeatureWriteIssues, func(p *registry.Project, _ *registry.Registry) bool { return p.Forge.Issues.CloseEnabled }},
	{"forge.issues.comments_enabled", forge.FeatureIssueComments, func(p *registry.Project, _ *registry.Registry) bool { return p.Forge.Issues.CommentsEnabled }},
	{"forge.issues.open_change_requests", forge.FeatureMissionDrafts, func(p *registry.Project, _ *registry.Registry) bool { return p.Forge.Issues.OpenChangeRequests }},
	{"forge.issues.removable_labels", forge.FeatureGrooming, func(p *registry.Project, _ *registry.Registry) bool { return len(p.Forge.Issues.RemovableLabels) > 0 }},
	{"forge.issues.evidence_labels", forge.FeatureGrooming, func(p *registry.Project, _ *registry.Registry) bool { return len(p.Forge.Issues.EvidenceLabels) > 0 }},
	{"forge.issues.close_batches_enabled", forge.FeatureGrooming, func(p *registry.Project, _ *registry.Registry) bool { return p.Forge.Issues.CloseBatchesEnabled }},
	{"forge.issues.customer_lines_enabled", forge.FeatureCustomerLines, func(p *registry.Project, _ *registry.Registry) bool { return p.Forge.Issues.CustomerLinesEnabled }},
}

// checkForgeFeatures names each forge feature a project has switched on that
// its provider lacks, which would otherwise do nothing or refuse at each call.
func (h *DoctorHandlers) checkForgeFeatures() DoctorCheck {
	const name = "forge_features"
	if h == nil || h.liveRegistry == nil {
		return DoctorCheck{Name: name, Status: "SKIPPED", Message: "the registry is not wired"}
	}
	projects := h.liveRegistry.ListProjects()
	var items []string
	withForge := 0
	for _, p := range projects {
		cfg, ok := p.ResolveForge()
		if !ok {
			continue
		}
		withForge++
		for _, problem := range forgeFeatureProblems(p, h.liveRegistry, cfg.Provider) {
			items = append(items, p.ID+" ("+cfg.Provider+"): "+problem)
		}
	}
	sort.Strings(items)
	scope := fmt.Sprintf("%d of %d loaded projects have a forge", withForge, len(projects))
	if len(items) > 0 {
		return DoctorCheck{Name: name, Status: "WARNING", Items: items,
			Message: fmt.Sprintf("%s; %d settings ask for a feature that the project's forge does not have (table: docs/public/features/forge.md)", scope, len(items))}
	}
	// doctor-vacuous: every loaded project was examined; the message says how many have a forge.
	return DoctorCheck{Name: name, Status: "OK", Message: scope + "; none switches on a feature its forge lacks"}
}

// forgeFeatureProblems is one line for each setting of p its forge cannot serve.
func forgeFeatureProblems(p *registry.Project, reg *registry.Registry, provider string) []string {
	var out []string
	for _, s := range forgeSwitches {
		if !s.on(p, reg) {
			continue
		}
		// The registry refuses a provider that is not built in, so known is true in a daemon.
		if yes, known := forge.Supports(provider, s.feature); known && !yes {
			out = append(out, fmt.Sprintf("%s is set, but this forge does not have %q", s.key, s.feature.Name))
		}
	}
	if provider == forge.ProviderGitLab && p.Forge.CI.Enabled {
		for _, f := range []struct {
			key   string
			paths []string
		}{{"workflow_paths", p.Forge.CI.WorkflowPaths}, {"trigger_workflow_paths", p.Forge.CI.TriggerWorkflowPaths}} {
			if len(f.paths) > 0 && !slices.Contains(f.paths, gitLabPipelineFile) {
				out = append(out, fmt.Sprintf("forge.ci.%s matches no pipeline: on GitLab the only path is %s", f.key, gitLabPipelineFile))
			}
		}
	}
	return out
}
