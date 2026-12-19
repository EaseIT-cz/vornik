package service

import (
	"context"
	"fmt"

	"vornik.io/vornik/internal/executor"
	"vornik.io/vornik/internal/mcp"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
)

// registerTradingHandlers adds the Enterprise trading system-step handlers
// (trading.place_approved, GitHub #739: the step that places a trading
// tick's approved orders in place of the executor model; trading.hold_refresh,
// GitHub #1160: the baseline strategy's rebalance). It is reachable
// only from a workflow step an operator configured; no chat, API or MCP
// request can invoke it. Community has no factory and registers nothing.
//
// The caller and the audit writer are resolved at call time. The container
// rebuilds the MCP manager on config reload and the redacting audit
// repository on an observability rebuild; a handler holding a stale audit
// handle could write unredacted rows.
func (c *Container) registerTradingHandlers(reg *executor.SystemHandlerRegistry) {
	if c.providers.TradingSystemHandlers == nil {
		return
	}
	for _, h := range c.providers.TradingSystemHandlers(lateMCPCaller{c}, lateToolAudit{c}, c.tradingProject, lateTradingOrders{c}) {
		reg.Register(h)
	}
}

// tradingProject is the registry's current project, or nil.
func (c *Container) tradingProject(id string) *registry.Project {
	if c.Registry == nil {
		return nil
	}
	return c.Registry.GetProject(id)
}

// lateTradingOrders lists through the container's current order repository.
type lateTradingOrders struct{ c *Container }

func (l lateTradingOrders) List(ctx context.Context, f persistence.TradingOrderFilter) ([]*persistence.TradingOrder, error) {
	if l.c.repos == nil || l.c.repos.TradingOrders == nil {
		return nil, fmt.Errorf("the trading order repository is not available")
	}
	return l.c.repos.TradingOrders.List(ctx, f)
}

// lateMCPCaller is mcp.Manager.CallToolOnce on the container's current
// manager.
type lateMCPCaller struct{ c *Container }

func (l lateMCPCaller) CallToolOnce(ctx context.Context, projectID, name, args string) (string, bool, error) {
	if l.c.mcpManager == nil {
		return "", false, fmt.Errorf("%w: the MCP manager is not running", mcp.ErrNotSent)
	}
	return l.c.mcpManager.CallToolOnce(ctx, projectID, name, args)
}

// lateToolAudit writes through the container's current tool-audit
// repository. initToolAuditRedaction wraps that repository in the redacting
// decorator (wireToolAuditSeam, container_audit_redaction.go) before any
// task runs, and re-wraps it after an observability rebuild.
type lateToolAudit struct{ c *Container }

func (l lateToolAudit) Log(ctx context.Context, e *persistence.ToolAuditEntry) error {
	if l.c.repos == nil || l.c.repos.ToolAudit == nil {
		l.c.Logger.Warn().Str("tool", e.ToolName).Str("task_id", e.TaskID).
			Msg("trading: tool audit repository unavailable; the audit row for this broker call is lost")
		return nil
	}
	return l.c.repos.ToolAudit.Log(ctx, e)
}
