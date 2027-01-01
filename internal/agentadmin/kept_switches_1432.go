package agentadmin

import (
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"vornik.io/vornik/internal/agentns"
	"vornik.io/vornik/internal/registry"
)

// What a render does with an operator's value of a yes/no setting.
const (
	keepTrue  = "true"  // true takes something away: no verb may lift it
	keepFalse = "false" // an explicit false takes something away
	notKept   = ""      // the comment of the group gives the reason
)

// keptSwitches decides, for every yes/no setting of a project, swarm or
// workflow file ("<registry type>.<yaml key>"), which value of an operator
// survives when a verb renders the file again (GitHub #1428, #1432): the one
// that takes something away. A test fails for a setting that is missing here.
var keptSwitches = map[string]string{
	// The configuration assistant may not touch the project, swarm or workflow.
	"Project.config_assistant_enabled":  keepFalse,
	"Swarm.config_assistant_enabled":    keepFalse,
	"Workflow.config_assistant_enabled": keepFalse,
	// The role may not create tasks.
	"SwarmRolePermissions.delegationAllowed": keepFalse,
	// The workflow's output stays out of project memory.
	"Workflow.ingest_output_artifacts": keepFalse,
	// A failed step fails; no recovery is offered. (false loosens.)
	"Project.pedantic":  keepTrue,
	"Workflow.pedantic": keepTrue,
	// No narration is written.
	"ProjectNarrator.no_narration": keepTrue,
	// A paired phone approves automatic deletion of memory.
	"ProjectRetention.memory_require_approval": keepTrue,
	// A write is held also for outside text that a task below it read.
	"ProjectTaintLineage.include_subtasks": keepTrue,
	// The broker refuses every order.
	"ProjectTrading.killSwitch": keepTrue,
	// A server with an undeclared changing tool is not registered.
	"MCPServerConfig.require_declared_tools": keepTrue,
	// Memory without a repository scope stays hidden from the role (#1536).
	"MemorySearchPolicy.strictScope": keepTrue,
	// A delegation without files is refused.
	"Workflow.require_input_artifacts": keepTrue,

	// The verbs write these themselves, from what a person approved.
	"Project.broker":                      notKept,
	"MCPServerConfig.broker_read_only":    notKept,
	"MCPServerConfig.broker_write":        notKept,
	"ProjectAPI.writes":                   notKept,
	"ProjectAPIOAuth.send_resource":       notKept,
	"ProjectMemory.shared_with_namespace": notKept,
	"BrokerEgress.expects_reply":          notKept,

	// The value that is not the default permits or adds something, so a
	// render without it is the stricter one.
	"MCPServerConfig.guarded_writes":       notKept,
	"MCPServerConfig.operator_authored":    notKept,
	"ProjectMemory.mirror_marked_files":    notKept,
	"ProjectNarrator.chat_push":            notKept,
	"ProjectRecording.llm_exchanges":       notKept,
	"ProjectGit.enabled":                   notKept,
	"Workflow.ingest_input_artifacts":      notKept,
	"WorkflowA2A.publish":                  notKept,
	"BrokerProposal.batch":                 notKept,
	"ProjectHallucinationJudge.enabled":    notKept, // it reports, it stops nothing
	"ProjectWorkspace.refresh_before_work": notKept, // it resets the clone

	// The setting limits what its own block starts. No verb renders the
	// block, and without it there is nothing to limit.
	"ProjectAutonomy.enabled":                    notKept,
	"ProjectAutonomy.requireApproval":            notKept,
	"ProjectAutonomy.observe":                    notKept,
	"Auth.iss_parameter_supported":               notKept,
	"ProjectWebhookSource.forward_payload":       notKept,
	"ProjectWebhookSource.allow_secrets":         notKept,
	"ProjectWebhookSource.require_forge_event":   notKept,
	"ProjectGitHubApp.use_registration":          notKept,
	"ProjectGitHubApp.auto_review_on_push":       notKept,
	"ProjectGitHubApp.review_draft_prs":          notKept,
	"ProjectGitHub.use_registration":             notKept,
	"ProjectGitLab.labels_on_open":               notKept,
	"ProjectForge.auto_review_on_push":           notKept,
	"ProjectForge.review_draft_prs":              notKept,
	"ProjectForgeCI.enabled":                     notKept,
	"ProjectForgeCI.review_on_failure":           notKept,
	"ProjectForgeCI.comment_on_failure":          notKept,
	"ProjectForgeCI.block_approval_on_failure":   notKept,
	"ProjectForgeIssues.labels_enabled":          notKept,
	"ProjectForgeIssues.close_enabled":           notKept,
	"ProjectForgeIssues.writes_without_approval": notKept,
	"ProjectForgeIssues.comments_enabled":        notKept,
	"ProjectForgeIssues.close_batches_enabled":   notKept,
	"ProjectForgeIssues.customer_lines_enabled":  notKept,
	"ProjectForgeIssues.open_change_requests":    notKept,
	"ProjectForgeIssues.dry_run":                 notKept,
	"ProjectEmail.verify_inbound_auth":           notKept,
	"ProjectSlack.allow_unlisted_senders":        notKept,
	"ProjectSlack.verify_inbound_signature":      notKept,
	"ProjectSlack.progress_signal":               notKept,

	// The setting means nothing without the rest of its block, which a render
	// drops: numbers and rules (trading), the rule itself (warnOnly).
	"EntryPolicy.enabled":                  notKept,
	"EntryPolicy.long_only":                notKept,
	"EntryPolicy.no_position_additions":    notKept,
	"EntryPolicy.sleeve":                   notKept,
	"PullbackAdditions.enabled":            notKept,
	"AnalysisEvidence.enabled":             notKept,
	"TradingRules.recovery_trial":          notKept,
	"TradingScorecard.enabled":             notKept,
	"TradingRegime.enabled":                notKept,
	"TradingRegime.block_long_in_risk_off": notKept,
	"HoldRefresh.enabled":                  notKept,
	"PlausibilityRule.warnOnly":            notKept,

	// How a role, step or ending works, not what it may do. The steps are the
	// assistant's own.
	"SwarmRole.injectSchemaIntoPrompt":            notKept,
	"SwarmRolePermissions.autonomousTaskCreation": notKept, // no effect
	"Workflow.resume_after_children":              notKept,
	"WorkflowStep.gating_reviews":                 notKept,
	"WorkflowStep.mask_secrets":                   notKept,
	"WorkflowStep.ground_findings":                notKept,
	"WorkflowStep.check_run":                      notKept,
	"WorkflowStep.require_review_actions":         notKept,
	"WorkflowStep.stage_child_artifacts":          notKept,
	"WorkflowStep.cancel_on_timeout":              notKept,
	"WorkflowTerminal.recovery":                   notKept,
}

// keptLimits are the settings with a number, a name or a list that take
// something away and that no verb writes (GitHub #1497). What an operator set
// survives a render, unless it is one of openValues. Not here, and so lost when
// a verb renders the file: what adds something, what works only with a block
// that no verb renders, how a role or a step works (its order, gates, retries
// and output rules, which are the assistant's own), and a workflow's broker
// block, which a person approves.
var keptLimits = map[string]bool{
	"Project.maxCallDepth": true,

	"ProjectPermissions.allowedTools":  true,
	"ProjectPermissions.api_providers": true,

	"ProjectBudget.daily_soft_usd":           true,
	"ProjectBudget.daily_hard_usd":           true,
	"ProjectBudget.monthly_soft_usd":         true,
	"ProjectBudget.timezone":                 true,
	"ProjectBudget.reservation_estimate_usd": true,
	"ProjectBudget.default_task_budget_usd":  true,
	"ProjectBudget.max_task_budget_usd":      true,
	"ProjectBudget.task_soft_fraction":       true,

	"ProjectRateLimit.tasks_per_minute": true,
	"ProjectRateLimit.tasks_per_hour":   true,

	"ProjectFirewall.mode":            true,
	"ProjectTaintLineage.mode":        true,
	"ProjectTaintLineage.judge_model": true,

	// How long personal data stays.
	"ProjectRetention.memory_idle_days":              true,
	"ProjectRetention.task_llm_usage_days":           true,
	"ProjectRetention.tool_audit_days":               true,
	"ProjectRetention.chat_audit_days":               true,
	"ProjectRetention.tasks_days":                    true,
	"ProjectRetention.executions_days":               true,
	"ProjectRetention.artifacts_days":                true,
	"ProjectRetention.task_messages_days":            true,
	"ProjectRetention.memory_chunks_days":            true,
	"ProjectRetention.memory_ingest_audit_days":      true,
	"ProjectRetention.memory_policy_eval_allow_days": true,
	"ProjectRetention.memory_policy_eval_block_days": true,
	"ProjectRetention.memory_eviction_audit_days":    true,

	"Workflow.maxStepVisits": true,
	"Workflow.maxIterations": true,
	"Workflow.maxWallClock":  true,

	// What a role may reach and remember, and how long and how often a step
	// may run (GitHub #1536).
	"SwarmRoleRuntime.network":          true,
	"MemorySearchPolicy.repoScope":      true,
	"MemorySearchPolicy.authority":      true,
	"MemorySearchPolicy.limit":          true,
	"MemorySearchPolicy.sourcePrefixes": true,
	"MemorySearchPolicy.maxSensitivity": true,
	"WorkflowStep.timeout":              true,
	"WorkflowStep.maxToolIterations":    true,
	"WorkflowStep.maxVisits":            true,
	"WorkflowStep.require_tools":        true,
}

// openValues are the values of a keptLimits setting that take nothing away: a
// mode that is off, any memory, and the two networks that lead out. Another
// setting may hold the same word as a name (a repository scope called "any").
var openValues = map[string]bool{
	"ProjectFirewall.mode=off":         true,
	"ProjectTaintLineage.mode=off":     true,
	"MemorySearchPolicy.authority=any": true,
	"SwarmRoleRuntime.network=egress":  true,
	"SwarmRoleRuntime.network=host":    true,
}

// limitLine writes one of keptLimits back (setting is its name there), or ""
// when the operator set none. JSON is YAML, on one line and quoted.
func limitLine(setting string, f reflect.Value) string {
	if f.IsZero() || f.Kind() == reflect.Slice && f.Len() == 0 || f.Kind() == reflect.String && openValues[setting+"="+f.String()] {
		return ""
	}
	_, key, _ := strings.Cut(setting, ".")
	value, err := json.Marshal(f.Interface())
	if err != nil {
		return ""
	}
	return key + ": " + string(value)
}

// keptLines returns the YAML lines that write back the operator's switches and
// limits of v: its own and those in its blocks, not those in its lists. v is a pointer
// to a registry struct, nil when nothing is in force.
func keptLines(v any) []string {
	rv := reflect.ValueOf(v)
	if rv.IsNil() {
		return nil
	}
	rv = rv.Elem()
	var out []string
	for i := 0; i < rv.NumField(); i++ {
		sf, f := rv.Type().Field(i), rv.Field(i)
		if !sf.IsExported() {
			continue
		}
		key, _, _ := strings.Cut(sf.Tag.Get("yaml"), ",")
		if setting := rv.Type().Name() + "." + key; keptLimits[setting] {
			if line := limitLine(setting, f); line != "" {
				out = append(out, line)
			}
			continue
		}
		if f.Kind() != reflect.Pointer {
			f = f.Addr()
		}
		if f.IsNil() {
			continue // left out
		}
		switch f.Type().Elem().Kind() {
		case reflect.Bool:
			value := strconv.FormatBool(f.Elem().Bool())
			if keptSwitches[rv.Type().Name()+"."+key] == value {
				out = append(out, key+": "+value)
			}
		case reflect.Struct:
			if block := keptLines(f.Interface()); len(block) > 0 {
				out = append(out, key+":")
				for _, line := range block {
					out = append(out, "  "+line)
				}
			}
		}
	}
	return out
}

// roleOwnLines are the lines kept of a role outside its runtime and permissions
// blocks, which the template writes itself.
func roleOwnLines(role registry.SwarmRole) []string {
	role.Runtime, role.Permissions = registry.SwarmRoleRuntime{}, registry.SwarmRolePermissions{}
	return keptLines(&role)
}

// droppedRoleSwitch refuses a role list without a role that carries a switch
// of the operator: a verb that dropped or renamed the role would lift it.
func droppedRoleSwitch(st *State, p *ProjectState, roles []RoleSpec) string {
	sw := swarmInForce(st, p)
	if sw == nil {
		return ""
	}
	for i := range sw.Roles {
		role := &sw.Roles[i]
		if kept := keptLines(role); len(kept) > 0 && !hasRole(roles, role.Name) {
			return fmt.Sprintf("the role %q cannot be dropped or renamed while it carries a restriction that the operator wrote (%s); the operator can lift it in %s",
				role.Name, strings.Join(kept, ", "), swarmPath(p.Swarm.ID))
		}
	}
	return ""
}

// droppedStepSwitch is droppedRoleSwitch for the steps of a workflow.
func droppedStepSwitch(st *State, wid string, steps []stepData) string {
	wf := workflowInForce(st, wid)
	if wf == nil {
		return ""
	}
	for _, name := range slices.Sorted(maps.Keys(wf.Steps)) {
		step := wf.Steps[name]
		stays := slices.ContainsFunc(steps, func(s stepData) bool { return s.Name == name })
		if kept := keptLines(&step); len(kept) > 0 && !stays {
			return fmt.Sprintf("the step %q cannot be dropped or renamed while it carries a restriction that the operator wrote (%s); the operator can lift it in %s",
				name, strings.Join(kept, ", "), workflowPath(wid))
		}
	}
	return ""
}

// workflowSwitches are the settings kept in a workflow's file, its steps included.
func workflowSwitches(st *State, wid string) []string {
	wf := workflowInForce(st, wid)
	out := keptLines(wf)
	if wf != nil {
		for _, name := range slices.Sorted(maps.Keys(wf.Steps)) {
			step := wf.Steps[name]
			out = append(out, keptLines(&step)...)
		}
	}
	return out
}

// removedSwitch refuses to remove a file or a server entry that carries a
// switch of the operator: the assistant could create it again without the
// switch.
func removedSwitch(what string, kept []string) string {
	if len(kept) == 0 {
		return ""
	}
	return fmt.Sprintf("%s carries a restriction that the operator wrote (%s), which would be gone if it were created again; the operator can lift it there first",
		what, strings.Join(kept, ", "))
}

// projectSwitches are the switches in a project's file, its servers included.
func projectSwitches(st *State, p *ProjectState) []string {
	onFile := projectInForce(st, p)
	out := keptLines(onFile)
	if onFile != nil {
		for i := range onFile.MCP.Servers {
			out = append(out, keptLines(&onFile.MCP.Servers[i])...)
		}
	}
	return out
}

// serverSwitches are the switches on an integration's server entry and on its
// write side, which are removed together (GitHub #1455).
func serverSwitches(st *State, p *ProjectState, integration string) []string {
	var out []string
	if onFile := projectInForce(st, p); onFile != nil {
		for i := range onFile.MCP.Servers {
			if s := &onFile.MCP.Servers[i]; agentns.IntegrationOf(s.Name) == integration {
				out = append(out, keptLines(s)...)
			}
		}
	}
	return out
}

// The file on disk is what a verb replaces, so its settings count, also when
// the daemon has not loaded the operator's edit yet. A file that does not
// parse falls back to what is loaded.

func projectInForce(st *State, p *ProjectState) *registry.Project {
	var onDisk registry.Project
	if src, ok := st.Sources[projectPath(p.ID)]; ok && yaml.Unmarshal(src, &onDisk) == nil {
		return &onDisk
	}
	return p.Loaded
}

func swarmInForce(st *State, p *ProjectState) *registry.Swarm {
	path := swarmPath(p.Swarm.ID)
	if src, ok := st.Sources[path]; ok {
		if sw, err := registry.ParseSwarmMarkdown(src, path); err == nil {
			return sw
		}
	}
	return p.LoadedSwarm
}

func workflowInForce(st *State, id string) *registry.Workflow {
	path := workflowPath(id)
	if src, ok := st.Sources[path]; ok {
		if wf, err := registry.ParseWorkflowMarkdown(src, path); err == nil {
			return wf
		}
	}
	if w := st.Workflows[id]; w != nil {
		return w.Loaded
	}
	return nil
}
