package dispatcher

import (
	"context"
	"errors"
	"fmt"

	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/llmspend"
)

// UnattendedTurn makes Process run a turn no person watches: a mission's turn
// (GitHub #1230; LLD 2026-12-23-missions-design.md, 10.3 and 10.6). The
// caller limits the tools, stores each message as it comes and decides when
// the turn is over. An ordinary chat turn leaves Request.Unattended nil.
type UnattendedTurn struct {
	// Allow is the tool filter. A tool it refuses is neither offered nor run,
	// whatever name the model writes. Required.
	Allow func(tool string) bool
	// Tools are the turn's own tools, offered before the allowed ones. A call
	// of one goes to RunTool, never to the dispatcher's tool of that name.
	Tools   []chat.Tool
	RunTool func(ctx context.Context, call chat.ToolCall) string
	// Hold, when set, is asked before an allowed tool runs. A text it returns
	// is what the model reads, and the tool does not run (GitHub #1708).
	Hold func(ctx context.Context, call chat.ToolCall) string
	// Store is called with every message the turn adds, before the turn goes
	// on: an answer before its tools run, a result when it returns. The model
	// reads the message it returns. An error ends the turn with that error.
	Store func(ctx context.Context, m chat.Message) (chat.Message, error)
	// Done is asked after all tools of an answer ran; true ends the turn.
	Done func() bool
	// MaxCalls bounds the model calls of the turn.
	MaxCalls int
	// Model is the turn's model; empty means the model chat uses. No other
	// model ever answers in its place.
	Model string
	// SessionID is the session the use is recorded under, in the turn's own
	// project.
	SessionID string
}

type unattendedKey struct{}

func unattendedFrom(ctx context.Context) *UnattendedTurn {
	u, _ := ctx.Value(unattendedKey{}).(*UnattendedTurn)
	return u
}

// offered is the tool list of the turn: its own tools, then the allowed ones
// of the project. Nothing is deferred behind tool_search.
func (u *UnattendedTurn) offered(all []chat.Tool) []chat.Tool {
	out := append([]chat.Tool(nil), u.Tools...)
	for _, t := range all {
		if !u.owns(t.Function.Name) && u.Allow(t.Function.Name) {
			out = append(out, t)
		}
	}
	return out
}

func (u *UnattendedTurn) owns(name string) bool {
	for _, t := range u.Tools {
		if t.Function.Name == name {
			return true
		}
	}
	return false
}

// answer is what the turn itself says to a call: the result of its own tool,
// or why the call does not run. False: the dispatcher runs the tool.
func (u *UnattendedTurn) answer(ctx context.Context, call chat.ToolCall) (string, bool) {
	switch {
	case u == nil:
		return "", false
	case u.owns(call.Function.Name):
		return u.RunTool(ctx, call), true
	case !u.Allow(call.Function.Name):
		return "This tool is not available here: " + call.Function.Name, true
	case u.Hold != nil:
		why := u.Hold(ctx, call)
		return why, why != ""
	}
	return "", false
}

// client pins the turn's model and switches the configured model fallback
// off: an unavailable model fails the turn instead of moving it to another
// model, which may be paid for.
func (u *UnattendedTurn) client(ctx context.Context, p chat.Provider) (context.Context, chat.Provider, error) {
	ctx = chat.WithoutModelFallback(ctx)
	if u.Model == "" {
		return ctx, p, nil
	}
	o, ok := p.(chat.ModelOverridable)
	if !ok {
		return ctx, nil, fmt.Errorf("model %s: the chat provider cannot select a model", u.Model)
	}
	return ctx, o.WithModel(u.Model), nil
}

// errTurnLimit ends an unattended turn that used all its model calls.
var errTurnLimit = errors.New("the turn used all its model calls")

// IsTurnLimit reports whether err ended a turn at MaxCalls.
func IsTurnLimit(err error) bool { return errors.Is(err, errTurnLimit) }

// recordUnattendedUsage bills the turn's project, not the configured chat
// billing project, under the turn's session. It outlives the turn's
// cancellation: a call that was made is counted.
func (a *Agent) recordUnattendedUsage(ctx context.Context, u *UnattendedTurn, projectID string, resp *chat.ChatResponse) {
	if resp == nil || (resp.Usage.PromptTokens == 0 && resp.Usage.CompletionTokens == 0) {
		return
	}
	cost := 0.0
	if a.pricing != nil {
		cost = a.pricing.CostUSDWithCache(resp.Model, resp.Usage.PromptTokens, resp.Usage.CompletionTokens, resp.Usage.CacheCreationTokens, resp.Usage.CacheReadTokens)
	}
	a.spend.Record(context.WithoutCancel(ctx), llmspend.Input{
		ProjectID: projectID, Model: resp.Model, CostUSD: &cost, SessionID: &u.SessionID,
		PromptTokens: resp.Usage.PromptTokens, CompletionTokens: resp.Usage.CompletionTokens,
		CacheCreationTokens: resp.Usage.CacheCreationTokens, CacheReadTokens: resp.Usage.CacheReadTokens,
		ProviderCostUSD: resp.Usage.ProviderCostUSD, Recipient: resp.Recipient,
	})
}
