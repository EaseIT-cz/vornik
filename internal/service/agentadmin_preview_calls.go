package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"vornik.io/vornik/internal/agentadmin"
	"vornik.io/vornik/internal/api"
	"vornik.io/vornik/internal/apigateway"
	"vornik.io/vornik/internal/approverdevice"
	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/llmspend"
	"vornik.io/vornik/internal/persistence"
)

// The three doors a workflow preview has to the outside (GitHub #992): the
// model, the approved MCP servers and the approved APIs. Each records what
// went through it.

const (
	previewReadsShown = 100
	previewArgsShown  = 500
)

var errPreviewOver = errors.New("the preview is over")

// open refuses a call once the run was stopped: its container may still live
// for a moment.
func (p *previewRun) open() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.why != "" {
		return errPreviewOver
	}
	return nil
}

func (p *previewRun) recordRead(tool, host, args string, err error) {
	args = p.shown(args)
	if len(args) > previewArgsShown {
		n := previewArgsShown
		for !utf8.RuneStart(args[n]) {
			n--
		}
		args = args[:n] + "…"
	}
	outcome := "answered"
	if err != nil {
		outcome = "refused or failed"
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.reads) == previewReadsShown {
		p.moreReads++
		return
	}
	p.reads = append(p.reads, approverdevice.PreviewRead{Tool: tool, Host: host, Args: args, Outcome: outcome})
}

// previewMCP is the MCP door: the live servers, behind the gates of the
// preview's own api.Server.
type previewMCP struct {
	run   *previewRun
	inner api.MCPExecutor
}

func (m previewMCP) Tools(projectID string) []chat.Tool { return m.inner.Tools(projectID) }

func (m previewMCP) Execute(ctx context.Context, projectID, name, argsJSON string) (string, error) {
	if err := m.run.open(); err != nil {
		return "", err
	}
	out, err := m.inner.Execute(ctx, projectID, name, argsJSON)
	m.run.recordRead(name, m.run.mcpHost(name), argsJSON, err)
	return out, err
}

// mcpHost is the host of the server a qualified tool name belongs to.
func (p *previewRun) mcpHost(name string) string {
	parts := strings.SplitN(name, "__", 3) // mcp__<server>__<tool>
	for _, srv := range p.pp.Project.MCP.Servers {
		if len(parts) == 3 && parts[1] == srv.Name {
			return hostOfURL(srv.URL)
		}
	}
	return ""
}

// previewAPI is the REST door: the reader client, which refuses anything but
// GET and HEAD.
type previewAPI struct {
	run   *previewRun
	inner apigateway.Client
}

func (p *previewRun) apiClient(projectID string) apigateway.Client {
	cl := p.w.c.agentAPIReader(projectID)
	if cl == nil {
		return nil
	}
	return previewAPI{run: p, inner: cl}
}

func (a previewAPI) Call(ctx context.Context, req apigateway.Request) (apigateway.Response, error) {
	if err := a.run.open(); err != nil {
		return apigateway.Response{}, err
	}
	out, err := a.inner.Call(ctx, req)
	args := req.Path
	if len(req.Query) > 0 {
		q, _ := json.Marshal(req.Query)
		args += " " + string(q)
	}
	host := ""
	for _, api := range a.run.pp.Project.APIs {
		if api.Name == req.Provider {
			host = hostOfURL(api.BaseURL)
		}
	}
	a.run.recordRead(req.Provider+" "+req.Method, host, args, err)
	return out, err
}

func (a previewAPI) ListProviders() []apigateway.ProviderInfo {
	if l, ok := a.inner.(apigateway.ProviderLister); ok {
		return l.ListProviders()
	}
	return nil
}

// previewModel is the model door: only the models the workflow's roles name,
// and no call once the run spent its cap. The cap is checked before a call, so
// one call can pass it.
type previewModel struct {
	run   *previewRun
	inner chat.Provider
}

func (m *previewModel) Model() string              { return m.inner.Model() }
func (m *previewModel) SetMetrics(_ *chat.Metrics) {} // the daemon's provider has its own

// WithModel implements chat.ModelOverridable.
func (m *previewModel) WithModel(model string) chat.Provider {
	if o, ok := m.inner.(chat.ModelOverridable); ok {
		return &previewModel{run: m.run, inner: o.WithModel(model)}
	}
	return m
}

func (m *previewModel) admit() error {
	if err := m.run.open(); err != nil {
		return err
	}
	if !slices.Contains(m.run.pp.Models, m.inner.Model()) {
		return fmt.Errorf("a preview may not use the model %q", m.inner.Model())
	}
	m.run.mu.Lock()
	spent := m.run.costUSD
	m.run.mu.Unlock()
	if spent >= m.run.capUSD {
		m.run.cancel(fmt.Sprintf("it reached its limit of $%s", agentadmin.FormatUSD(m.run.capUSD)))
		return errPreviewOver
	}
	return nil
}

func (m *previewModel) charge(ctx context.Context, resp *chat.ChatResponse) {
	if resp == nil {
		return
	}
	c, u, model := m.run.w.c, resp.Usage, m.inner.Model()
	recipient := resp.Recipient
	if recipient == "" {
		recipient = chat.RecipientFor(m.inner, model)
	}
	in := llmspend.Input{ProjectID: m.run.pp.ProjectID, Model: model, PromptTokens: u.PromptTokens, CompletionTokens: u.CompletionTokens,
		CacheCreationTokens: u.CacheCreationTokens, CacheReadTokens: u.CacheReadTokens, ProviderCostUSD: u.ProviderCostUSD, Recipient: recipient}
	c.llmSpend(persistence.TaskLLMUsageSourceWorkflowPreview, "preview").Record(context.WithoutCancel(ctx), in)
	cost := llmspend.EffectiveCost(c.pricingTable.CostUSDWithCache(model, u.PromptTokens, u.CompletionTokens, u.CacheCreationTokens, u.CacheReadTokens), u.ProviderCostUSD)
	m.run.mu.Lock()
	m.run.costUSD += cost
	m.run.mu.Unlock()
}

func (m *previewModel) call(ctx context.Context, f func() (*chat.ChatResponse, error)) (*chat.ChatResponse, error) {
	if err := m.admit(); err != nil {
		return nil, err
	}
	resp, err := f()
	m.charge(ctx, resp)
	return resp, err
}

func (m *previewModel) Complete(ctx context.Context, msgs []chat.Message) (*chat.ChatResponse, error) {
	return m.call(ctx, func() (*chat.ChatResponse, error) { return m.inner.Complete(ctx, msgs) })
}

func (m *previewModel) CompleteWithTools(ctx context.Context, msgs []chat.Message, tools []chat.Tool) (*chat.ChatResponse, error) {
	return m.call(ctx, func() (*chat.ChatResponse, error) { return m.inner.CompleteWithTools(ctx, msgs, tools) })
}

func (m *previewModel) CompleteWithToolsStream(ctx context.Context, msgs []chat.Message, tools []chat.Tool, onText chat.StreamCallback) (*chat.ChatResponse, error) {
	return m.call(ctx, func() (*chat.ChatResponse, error) { return m.inner.CompleteWithToolsStream(ctx, msgs, tools, onText) })
}
