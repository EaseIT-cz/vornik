package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"

	"vornik.io/vornik/internal/agentadmin"
	"vornik.io/vornik/internal/agentns"
	"vornik.io/vornik/internal/agenttools"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
)

// N4 for agent-namespace projects (agent-administered Vornik design §10.1,
// §7.3; plan P3.8). It is BLOCKING and FAIL-CLOSED, unlike the operator-swarm
// gate (roleAllowsMCPTool), which admits on every resolution gap. A tool
// call from an agent project must:
//   - carry a task, whose role resolves to a non-empty allowedTools;
//   - name a tool that allowlist admits (the strict matcher);
//   - be a broker-safe built-in, or an MCP tool of an integration approved
//     for THIS project (agent_integration_approvals: not removed, not
//     read-pending) and in that integration's approved read or write set.
//
// The project file's own lists are not trusted on their own: a hand edit
// gains nothing, because the approval table is written only by a device.

// WithAgentGrants wires the approval tables the agent tool gate checks.
func WithAgentGrants(repo persistence.AgentGrantRepository) ServerOption {
	return func(srv *Server) { srv.agentGrants = repo }
}

// agentToolGateCounts is the gate's denominator: how many agent-project
// calls it examined, and how many it refused.
type agentToolGateCounts struct {
	Examined, Refused atomic.Int64
}

// agentToolRefusal returns why an agent project's tool call is refused, or ""
// to admit it. ok=false means the project is not an agent project and the
// operator gate applies instead.
func (s *Server) agentToolRefusal(ctx context.Context, projectID, taskID, tool string) (reason string, agent bool) {
	if _, isAgent := agentns.FromID(projectID); !isAgent {
		return "", false
	}
	s.agentToolCounts.Examined.Add(1)
	reason = s.agentToolCheck(ctx, projectID, taskID, tool)
	if reason != "" {
		s.agentToolCounts.Refused.Add(1)
		s.logger.Warn().Str("project", projectID).Str("task_id", taskID).Str("tool", tool).Str("reason", reason).
			Int64("examined", s.agentToolCounts.Examined.Load()).Int64("refused", s.agentToolCounts.Refused.Load()).
			Msg("agent tool gate: refused")
	}
	return reason, true
}

func (s *Server) agentToolCheck(ctx context.Context, projectID, taskID, tool string) string {
	if taskID == "" {
		return "a tool call from an agent project must carry its task"
	}
	allowed, gap := s.callerAllowlist(ctx, taskID)
	if len(allowed.Role) == 0 {
		return fmt.Sprintf("the calling role's allowlist did not resolve (%s)", gap)
	}
	if !allowed.Admits(tool) {
		return "the tool is not in the calling role's allowedTools, or not in its project's permissions.allowedTools"
	}
	if !strings.HasPrefix(tool, "mcp__") {
		if registry.IsBrokerSafeBuiltin(tool) {
			return ""
		}
		if tool == agentadmin.QueryAPITool {
			return s.queryAPIRefusal(ctx, projectID)
		}
		return "only workspace and clock built-ins are available to agent projects"
	}
	return agentadmin.ToolApprovalRefusal(ctx, s.agentGrants, projectID, tool, false)
}

// callerAllowlist is roleToolAllowlistReason, replaceable in tests.
func (s *Server) callerAllowlist(ctx context.Context, taskID string) (agenttools.Allowlist, mcpGapReason) {
	if s.agentRoleAllowlistForTest != nil {
		return s.agentRoleAllowlistForTest(ctx, taskID)
	}
	return s.roleToolAllowlistReason(ctx, taskID)
}

// agentBuiltinRefusal returns why an agent's key may not use the route behind
// a built-in tool, or "" to admit it. The container checks the same list, but
// a model with a shell can call the route itself (GitHub #1715). The list is
// the one the container was given (Allowlist.Container), so a tool the
// container offers is never refused here, except where the running role can no
// longer be told. A caller that is not an agent (the operator's own key, a
// companion, an install without authentication) passes: the route's other
// checks decide.
// see LLD § https://docs.vornik.io §7.1
func (s *Server) agentBuiltinRefusal(r *http.Request, projectID, tool string) string {
	ctx := r.Context()
	if !IsAgentKey(ctx) {
		return ""
	}
	taskID, _ := taskScopedKeyBinding(r)
	if reason, agent := s.agentToolRefusal(ctx, projectID, taskID, tool); agent {
		return reason
	}
	reason := s.builtinToolCheck(ctx, taskID, tool)
	if reason != "" {
		s.logger.Warn().Str("project", projectID).Str("task_id", taskID).Str("tool", tool).Str("reason", reason).
			Msg("built-in tool gate: refused")
	}
	return reason
}

func (s *Server) builtinToolCheck(ctx context.Context, taskID, tool string) string {
	allowed, gap := s.callerAllowlist(ctx, taskID)
	switch gap {
	case mcpGapNone, mcpGapRoleDeclaresNone:
	case mcpGapDepsUnwired:
		return "" // no registry to ask, as at /mcp/call; the daemon always has both
	default:
		return "the calling task's role could not be resolved (" + string(gap) + "); " + tool + " is refused until it is"
	}
	if !slices.Contains(allowed.Container(), tool) {
		return tool + " is not in the calling role's allowedTools, or not in its project's permissions.allowedTools"
	}
	return ""
}

// queryAPIRefusal admits query_api for an agent project with at least one
// API whose approval is live (plan P4.5); the client then judges the
// provider and the method.
func (s *Server) queryAPIRefusal(ctx context.Context, projectID string) string {
	if s.agentGrants == nil || s.projectRegistry == nil {
		return "the approval tables are not wired"
	}
	p := s.projectRegistry.GetProject(projectID)
	if p == nil {
		return "the project is not loaded"
	}
	for _, a := range p.APIs {
		row, err := s.agentGrants.GetIntegration(ctx, projectID, a.Name)
		if err == nil && row.RemovedAt == nil && row.Kind == "api" {
			return ""
		}
	}
	return "query_api needs an approved API in this project"
}
