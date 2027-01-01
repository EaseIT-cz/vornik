package dispatcher

// The dispatcher's processing surface: Process, ProcessStreaming,
// the inner complete + doChatCall round-trip helpers, the LLM-usage
// recording path, the tool-set assembly path, and the small helpers
// that adapt their inputs (projectIDsFromRegistry, trimToLastUserTurn).
// Extracted from agent.go as part of the 2026-05-16 dispatcher split.

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/llmspend"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/untrusted"
)

// recordLLMUsage persists one LLM-call row to task_llm_usage with
// source="dispatcher". Called after each successful LLM round-trip
// inside the tool-calling loop. Silent no-op when the repo isn't wired
// or the response carries no token data (some upstreams omit usage in
// the non-streaming path on partial errors).
//
// Note: the dispatcher isn't tied to a task or execution, so task_id and
// execution_id are NULL; session_id carries req.ChatID stringified. One
// row per LLM call, unlike workflow_step rows which aggregate across a
// container's internal tool loop.
func (a *Agent) recordLLMUsage(ctx context.Context, projectID string, chatID int64, resp *chat.ChatResponse) {
	if a == nil || resp == nil {
		return
	}
	if resp.Usage.PromptTokens == 0 && resp.Usage.CompletionTokens == 0 {
		return
	}
	model := resp.Model
	costUSD := 0.0
	if a.pricing != nil {
		costUSD = a.pricing.CostUSDWithCache(model, resp.Usage.PromptTokens, resp.Usage.CompletionTokens, resp.Usage.CacheCreationTokens, resp.Usage.CacheReadTokens)
	}
	// Route the row to the configured billing project when one is
	// set. Operators with a dedicated assistant project use this to
	// keep dispatcher chat overhead from polluting per-project cost
	// dashboards on projects that may have no automation enabled.
	billingProject := projectID
	if a.billingProjectID != "" {
		billingProject = a.billingProjectID
	}
	sessionID := strconv.FormatInt(chatID, 10)
	// A chat turn is billed against a SESSION, not a task — hence SessionID and
	// a nil TaskID. CostUSD is passed because it was computed above against the
	// dispatcher's own model resolution.
	a.spend.Record(ctx, llmspend.Input{
		ProjectID:           billingProject,
		Model:               model,
		PromptTokens:        resp.Usage.PromptTokens,
		CompletionTokens:    resp.Usage.CompletionTokens,
		CostUSD:             &costUSD,
		SessionID:           &sessionID,
		CacheCreationTokens: resp.Usage.CacheCreationTokens,
		CacheReadTokens:     resp.Usage.CacheReadTokens,
		ProviderCostUSD:     resp.Usage.ProviderCostUSD,
		Recipient:           resp.Recipient,
	})
}

// allTools returns built-in dispatcher tools merged with MCP-discovered
// tools for the given project. MCP tools are project-scoped — a
// conversation pinned to project A must never see project B's tools.
//
// 2026.7.0 F12 — deferred loading: when the MCP catalog exceeds
// DefaultDeferredToolThreshold, MCP tools are hidden by default
// and `tool_search` surfaces in their place. Matches the model
// uncovers via tool_search expand into the visible set for the
// rest of the session (tracked per-chatID on the ToolExecutor).
// chatID=0 falls back to legacy "everything visible" behaviour
// since there's no session to anchor the expanded set to. tier
// signals the session's context-budget headroom — when DEGRADING
// or worse, deferral is forced regardless of catalog size.
//
// systemPrompt is the effective prompt for this turn: MCP tools it
// names explicitly are pinned always-visible so deferral can never
// hide a tool the operator documented (2026-07-15 incident —
// see extractPinnedMCPTools). a.deferredToolThreshold overrides the
// package default when non-zero; negative disables deferral entirely.
func (a *Agent) allTools(projectID string, sessionKey string, tier chat.ContextTier, systemPrompt string) []chat.Tool {
	builtin := DispatcherTools()
	var mcp []chat.Tool
	if a.mcpManager != nil && projectID != "" {
		mcp = a.mcpManager.Tools(projectID)
	}
	if a.toolExecutor == nil || a.toolExecutor.expanded == nil || sessionKey == "" || a.deferredToolThreshold < 0 {
		// No session state to track expansions, no expanded-store
		// wired, or the operator disabled deferral — preserve legacy
		// "everything visible" behaviour. Sub-agent / per-task paths
		// land here too.
		return append(append(make([]chat.Tool, 0, len(builtin)+len(mcp)), builtin...), mcp...)
	}
	base := a.deferredToolThreshold
	if base == 0 {
		base = DefaultDeferredToolThreshold
	}
	threshold := effectiveDeferralThreshold(base, tier)
	return applyDeferredLoading(builtin, mcp, a.toolExecutor.expanded, sessionKey, threshold, extractPinnedMCPTools(systemPrompt))
}

// Process runs one complete conversation turn:
//  1. Builds the system prompt with injected project context.
//  2. Calls the LLM with tool definitions.
//  3. Executes any tool calls and feeds results back.
//  4. Repeats until the LLM returns a final text response or the iteration cap is reached.
//
// The returned Result.Messages contains the full conversation history (without system
// prompt) and should replace the caller's session state.
func (a *Agent) Process(ctx context.Context, req Request) (result Result) {
	ctx = withOriginatingChannel(ctx, req.OriginatingChannel, req.OriginatingSessionID)
	ctx = withOperatorView(ctx, req.OperatorView)   // #480: the task tools' view of stored error text
	ctx = withTaskPrincipal(ctx, req.TaskPrincipal) // #499: the principal create_task stamps
	ctx = withPersonText(ctx, req.PersonText)       // #1818: the words adjust_task passes on
	if req.OperatorID != "" {
		ctx = WithOperatorID(ctx, req.OperatorID)
	}
	systemPrompt := req.LeadSystemPrompt
	roleLabel := "lead"
	if systemPrompt == "" {
		systemPrompt = BuildSystemPrompt(req.Project, req.Projects)
		roleLabel = "dispatcher"
	}
	// Order matters for prompt-cache hit rate: append the MORE stable block
	// first. Channel identity is effectively immutable (the channel's From
	// address), while the operator profile is rewritten by
	// update_operator_profile over time. With identity first,
	// base+identity stays a valid cached prefix across profile edits;
	// reversed, every profile edit would also shift the identity block.
	systemPrompt = appendChannelIdentity(systemPrompt, req.ChannelIdentity)
	systemPrompt = appendNoLaterDelivery(systemPrompt, req.NoLaterDelivery)
	systemPrompt = a.maybeInjectOperatorProfile(ctx, systemPrompt, req.OperatorID)
	audit := newChatAuditTurn(a)
	// Propagate the pre-allocated turn id through ctx so tools that
	// spawn tasks (create_task) can stamp chat_turn_id on them. No-op
	// when audit is nil (audit repo not wired).
	if audit != nil {
		ctx = WithChatTurnID(ctx, audit.id)
	}
	userMsg := ""
	if len(req.Messages) > 0 {
		for i := len(req.Messages) - 1; i >= 0; i-- {
			if req.Messages[i].Role == "user" {
				userMsg = req.Messages[i].Content
				break
			}
		}
	}
	audit.captureRequest(systemPrompt, userMsg, roleLabel)
	defer func() { audit.finish(ctx, req, result) }()
	tools := a.allTools(req.Project, deferralSessionKey(req), req.ContextTier, systemPrompt)
	maxCalls := a.maxIterations
	turn := req.Unattended
	if turn != nil {
		ctx = context.WithValue(ctx, unattendedKey{}, turn)
		tools = turn.offered(a.allTools(req.Project, "", req.ContextTier, systemPrompt))
		maxCalls = turn.MaxCalls
	}
	a.metrics.recordContextTier(req.Project, req.ContextTier, req.ContextHeadroomPct)

	// Work on a local copy so the caller's slice is not mutated.
	msgs := make([]chat.Message, len(req.Messages))
	copy(msgs, req.Messages)
	// add appends one message; an unattended turn stores it first.
	add := func(m chat.Message) error {
		if turn != nil {
			var err error
			if m, err = turn.Store(ctx, m); err != nil {
				return err
			}
		}
		msgs = append(msgs, m)
		return nil
	}
	// Malformed citation markers in earlier replies seed the model to copy
	// them (operator-profile-design.md, 2026-09-28).
	sanitizeHistoryCitations(msgs)
	// #646: the user message that opens this turn. A synthetic user message
	// added later (the hallucination retry) does not move it.
	turnStart := turnStartIndex(msgs)

	activeProject := req.Project
	switchedTo := "" // set by switch_project only (GitHub #1473)
	// guardWarnings accumulates output-guard findings across every
	// tool call this turn. Rides back on Result so the UI / bot can
	// render a non-jargon banner. Always present (possibly empty);
	// no nil-vs-empty distinction the caller has to handle.
	var guardWarnings []GuardWarning
	var modelFallback *ModelFallback // #620: the turn's first fail-over
	// hallucinationRetried caps the in-loop retry-on-hallucination
	// at one. A second hallucination after the synthetic retry
	// prompt almost always indicates a model that can't ground its
	// claims — looping further only burns budget. The caller's
	// reply still carries a user-facing banner via the same fall-
	// through path.
	hallucinationRetried := false

	statusReads := newStatusReadGuard() // #642: one turn's status reads
	progress := newTurnProgress(time.Now())
	for i := 0; i < maxCalls; i++ {
		// #645: messages the user sent while the turn runs join it here.
		if steered, got := appendSteered(ctx, msgs); got {
			msgs = steered
			a.reportTurnStatus(ctx, req, "⏳ reading your new message")
		}
		resp, updatedMsgs, err := a.complete(ctx, systemPrompt, msgs, turnStart, tools, i == 0 && turn == nil, nil)
		if len(updatedMsgs) < len(msgs) {
			turnStart = 0 // the gateway retry pruned the list to this turn
		}
		msgs = updatedMsgs
		if err != nil {
			return Result{
				Err:      fmt.Errorf("LLM call failed: %w", err),
				Messages: msgs,
			}
		}
		if turn != nil {
			a.recordUnattendedUsage(ctx, turn, activeProject, resp)
		} else {
			a.recordLLMUsage(ctx, activeProject, req.ChatID, resp)
		}
		audit.recordIteration(resp, modelFromResponse(resp), 0)
		modelFallback = firstModelFallback(modelFallback, resp)
		if len(resp.Choices) == 0 {
			return Result{
				Err:      fmt.Errorf("empty response from LLM"),
				Messages: msgs,
			}
		}

		assistantMsg := resp.Choices[0].Message
		// A malformed citation marker on an intermediate (tool-calling) turn
		// would seed the next iteration of this same call.
		assistantMsg.Content = sanitizeCitationMarkers(assistantMsg.Content)
		if err := add(assistantMsg); err != nil {
			return Result{Err: err, Messages: msgs}
		}

		if len(assistantMsg.ToolCalls) == 0 {
			// #645: a message that arrived while the model answered is
			// answered in this turn, unless the iteration cap leaves no step
			// for it (then it stays in the inbox and runs as its own turn).
			if i+1 < maxCalls {
				if steered, got := appendSteered(ctx, msgs); got {
					msgs = steered
					a.reportTurnStatus(ctx, req, "⏳ reading your new message")
					continue
				}
			}
			// Final text response — tool loop complete. Strip any
			// <think>/<reasoning> blocks gpt-oss-style models embed
			// in-content so the user sees the answer, not the model's
			// scratch pad.
			text := sanitizeCitationMarkers(stripReasoning(assistantMsg.Content))
			if text == "" {
				text = "Done."
			}

			// Hallucination scan on the final reply. On High signals
			// without a prior retry, inject a synthetic user turn
			// asking the model to fix it and continue the loop.
			// On High signals with a prior retry already burned,
			// prepend a user-facing warning banner so the operator
			// knows the answer is unverified.
			// The continuation point (pipeline_points.go): the hallucination
			// participant asks for one retry, then a banner; the loop owns the
			// once-only state and the branch.
			v := a.points().continuation.Run(ctx, ContinuationInput{
				Text: text, Messages: msgs, ActiveProject: activeProject,
				ProjectIDs: projectIDsFromRegistry(req.Projects), ChatID: req.ChatID,
				RetryUsed: hallucinationRetried, Streaming: false,
				RecordSignals: audit.recordHallucinationSignals,
			})
			switch {
			case v.Retry != "":
				hallucinationRetried = true
				if err := add(chat.Message{Role: "user", Content: v.Retry}); err != nil {
					return Result{Err: err, Messages: msgs}
				}
				continue
			case v.Banner != "":
				text = v.Banner + text
			case v.Refused:
				text = v.Reason
			}

			markSteeredAnswered(ctx) // #645: steered messages got their answer
			return Result{
				Text:          text,
				NewProject:    switchedTo,
				Messages:      msgs,
				GuardWarnings: guardWarnings,
				ModelFallback: modelFallback,
			}
		}

		// Execute each tool call in order.
		for _, tc := range assistantMsg.ToolCalls {
			a.logger.Info().
				Str("tool", tc.Function.Name).
				Msg("dispatcher: executing tool")
			a.metrics.recordToolCall(tc.Function.Name)
			// Tell the originating channel what is happening. Display only —
			// never enters history, costs no context, and a channel that cannot
			// show it does nothing.
			a.reportTurnStatus(ctx, req, progress.note(tc.Function.Name)) // #642: one summary line per turn

			// GitHub #1230: an unattended turn runs its own tools itself and
			// refuses what its filter does not allow.
			if content, answered := turn.answer(ctx, tc); answered {
				audit.recordToolCall(tc.Function.Name, tc.Function.Arguments, content, "")
				if err := add(chat.Message{Role: "tool", Content: content, ToolCallID: tc.ID, Name: tc.Function.Name}); err != nil {
					return Result{Err: err, Messages: msgs}
				}
				continue
			}

			// The pre-tool and post-tool points (pipeline_points.go). The
			// intent judge runs before execution and never refuses today; the
			// output guard wraps execution and rewrites what the model sees.
			// #642: a repeated status read is refused before it runs.
			if refusal, refused := statusReads.check(tc.Function.Name, tc.Function.Arguments); refused {
				logRefusedCall(a.logger, statusReads, tc.Function.Name)
				audit.recordToolCall(tc.Function.Name, tc.Function.Arguments, refusal, "")
				if err := add(chat.Message{Role: "tool", Content: refusal, ToolCallID: tc.ID, Name: tc.Function.Name}); err != nil {
					return Result{Err: err, Messages: msgs}
				}
				continue
			}
			in := ToolCallInput{Tool: tc.Function.Name, Arguments: tc.Function.Arguments, ActiveProject: activeProject, ChatID: req.ChatID}
			if v := a.points().preTool.Run(ctx, in); v.Refused {
				a.logger.Warn().Str("tool", tc.Function.Name).Str("participant", v.Participant).Msg("dispatcher: tool call refused before execution")
				if err := add(chat.Message{Role: "tool", Content: v.Reason, ToolCallID: tc.ID, Name: tc.Function.Name}); err != nil {
					return Result{Err: err, Messages: msgs}
				}
				continue
			}
			out, err := a.points().postTool.Run(ctx, in, func(ctx context.Context, in ToolCallInput) (ToolOutcome, error) {
				tr := a.toolExecutor.Execute(withOutsideText(ctx, msgs), tc, in.ActiveProject, req.AllowedProjects, req.ChatID, deferralSessionKey(req), req.FileSender)
				return ToolOutcome{Result: tr, Content: tr.Content}, nil
			})
			if err != nil {
				// A post-tool participant refused the call (none does today).
				if err := add(chat.Message{Role: "tool", Content: err.Error(), ToolCallID: tc.ID, Name: tc.Function.Name}); err != nil {
					return Result{Err: err, Messages: msgs}
				}
				continue
			}
			tr := out.Result
			// The audit records what the MODEL saw — out.Content, after the
			// output guard — not tr.Content: the guard's HIGH redaction never
			// reached the row while the raw bytes were recorded (chat-audit
			// design §9.2.4, GitHub #395). With no guard wired the two are
			// the same text.
			audit.recordToolCall(tc.Function.Name, tc.Function.Arguments, out.Content, "")

			if tr.ProjectSwitch != nil {
				activeProject = tr.ProjectSwitch.ProjectID
				switchedTo = activeProject
				// When switching projects, always use the generic dispatcher
				// prompt — the lead persona is tied to the original project.
				systemPrompt = BuildSystemPrompt(activeProject, req.Projects)
			}
			if out.Warning != nil {
				guardWarnings = append(guardWarnings, *out.Warning)
			}

			content := out.Content
			if turn != nil {
				// Nobody watches this turn: all a tool returns is data, also
				// where a chat turn reads it bare (GitHub #1230).
				content = untrusted.WrapLabeled(tc.Function.Name, content)
			}
			if err := add(chat.Message{
				Role:       "tool",
				Content:    content,
				ToolCallID: tc.ID,
				Name:       tc.Function.Name,
			}); err != nil {
				return Result{Err: err, Messages: msgs}
			}
		}
		if turn != nil && turn.Done() {
			return Result{NewProject: switchedTo, Messages: msgs, GuardWarnings: guardWarnings}
		}
	}
	if turn != nil {
		return Result{Err: errTurnLimit, Messages: msgs, GuardWarnings: guardWarnings}
	}

	// Iteration cap reached — return last partial state.
	a.logger.Warn().
		Int("cap", a.maxIterations).
		Msg("dispatcher: tool iteration cap reached")

	return Result{
		Text:          "I reached the tool step limit for this turn. Your request may need to be broken into smaller steps, or you can continue from where I left off.",
		NewProject:    switchedTo,
		Messages:      msgs,
		GuardWarnings: guardWarnings,
		ModelFallback: modelFallback,
	}
}

// ProcessStreaming is like Process but streams LLM output to the caller via
// onText. The callback receives the accumulated text content during each LLM
// call; between calls (during tool execution) it receives a status line like
// "[running: create_task]". The final Result is identical to Process.
func (a *Agent) ProcessStreaming(ctx context.Context, req Request, onText chat.StreamCallback) (result Result) {
	if req.Unattended != nil {
		return a.Process(ctx, req) // nobody watches: nothing to stream (GitHub #1230)
	}
	ctx = withOriginatingChannel(ctx, req.OriginatingChannel, req.OriginatingSessionID)
	ctx = withOperatorView(ctx, req.OperatorView)   // #480: the task tools' view of stored error text
	ctx = withTaskPrincipal(ctx, req.TaskPrincipal) // #499: the principal create_task stamps
	ctx = withPersonText(ctx, req.PersonText)       // #1818: the words adjust_task passes on
	if req.OperatorID != "" {
		ctx = WithOperatorID(ctx, req.OperatorID)
	}
	systemPrompt := req.LeadSystemPrompt
	roleLabel := "lead"
	if systemPrompt == "" {
		systemPrompt = BuildSystemPrompt(req.Project, req.Projects)
		roleLabel = "dispatcher"
	}
	// Order matters for prompt-cache hit rate: append the MORE stable block
	// first. Channel identity is effectively immutable (the channel's From
	// address), while the operator profile is rewritten by
	// update_operator_profile over time. With identity first,
	// base+identity stays a valid cached prefix across profile edits;
	// reversed, every profile edit would also shift the identity block.
	systemPrompt = appendChannelIdentity(systemPrompt, req.ChannelIdentity)
	systemPrompt = appendNoLaterDelivery(systemPrompt, req.NoLaterDelivery)
	systemPrompt = a.maybeInjectOperatorProfile(ctx, systemPrompt, req.OperatorID)
	audit := newChatAuditTurn(a)
	// Propagate the pre-allocated turn id through ctx so tools that
	// spawn tasks (create_task) can stamp chat_turn_id on them.
	if audit != nil {
		ctx = WithChatTurnID(ctx, audit.id)
	}
	userMsg := ""
	if len(req.Messages) > 0 {
		for i := len(req.Messages) - 1; i >= 0; i-- {
			if req.Messages[i].Role == "user" {
				userMsg = req.Messages[i].Content
				break
			}
		}
	}
	audit.captureRequest(systemPrompt, userMsg, roleLabel)
	defer func() { audit.finish(ctx, req, result) }()
	tools := a.allTools(req.Project, deferralSessionKey(req), req.ContextTier, systemPrompt)
	a.metrics.recordContextTier(req.Project, req.ContextTier, req.ContextHeadroomPct)

	msgs := make([]chat.Message, len(req.Messages))
	copy(msgs, req.Messages)
	// Malformed citation markers in earlier replies seed the model to copy
	// them (operator-profile-design.md, 2026-09-28).
	sanitizeHistoryCitations(msgs)
	// #646: the user message that opens this turn. A synthetic user message
	// added later (the hallucination retry) does not move it.
	turnStart := turnStartIndex(msgs)

	activeProject := req.Project
	switchedTo := "" // set by switch_project only (GitHub #1473)
	var guardWarnings []GuardWarning
	var modelFallback *ModelFallback // #620: the turn's first fail-over
	hallucinationRetried := false

	var streamAccum string
	emitStreamDelta := func(delta string) {
		if onText == nil || delta == "" {
			return
		}
		streamAccum += delta
		onText(streamAccum)
	}

	statusReads := newStatusReadGuard() // #642: one turn's status reads
	progress := newTurnProgress(time.Now())
	for i := 0; i < a.maxIterations; i++ {
		// Provider callbacks are accumulated per LLM call, while the
		// ChannelReceiver expects accumulated text for the whole turn.
		// Track each model-call prefix separately and re-emit a single
		// whole-turn stream so tool-use turns don't trim the beginning of
		// the next assistant message.
		var llmAccum string
		streamOnText := wrapStreamCallbackStripping(func(accumulated string) {
			if len(accumulated) <= len(llmAccum) {
				return
			}
			delta := accumulated[len(llmAccum):]
			llmAccum = accumulated
			emitStreamDelta(delta)
		})
		// #645: messages the user sent while the turn runs join it here.
		if steered, got := appendSteered(ctx, msgs); got {
			msgs = steered
			a.reportTurnStatus(ctx, req, "⏳ reading your new message")
		}
		resp, updatedMsgs, err := a.complete(ctx, systemPrompt, msgs, turnStart, tools, i == 0, streamOnText)
		if len(updatedMsgs) < len(msgs) {
			turnStart = 0 // the gateway retry pruned the list to this turn
		}
		msgs = updatedMsgs
		if err != nil {
			return Result{
				Err:      fmt.Errorf("LLM call failed: %w", err),
				Messages: msgs,
			}
		}
		a.recordLLMUsage(ctx, activeProject, req.ChatID, resp)
		audit.recordIteration(resp, modelFromResponse(resp), 0)
		modelFallback = firstModelFallback(modelFallback, resp)
		if len(resp.Choices) == 0 {
			return Result{
				Err:      fmt.Errorf("empty response from LLM"),
				Messages: msgs,
			}
		}

		assistantMsg := resp.Choices[0].Message
		// A malformed citation marker on an intermediate (tool-calling) turn
		// would seed the next iteration of this same call.
		assistantMsg.Content = sanitizeCitationMarkers(assistantMsg.Content)
		msgs = append(msgs, assistantMsg)

		if len(assistantMsg.ToolCalls) == 0 {
			// #645: as in Process; the stream says the answer is being
			// reconsidered, so text already shown is not silently superseded
			// (review cd48 F1).
			if i+1 < a.maxIterations {
				if steered, got := appendSteered(ctx, msgs); got {
					msgs = steered
					a.reportTurnStatus(ctx, req, "⏳ reading your new message")
					emitStreamDelta("\n\n[Taking your new message into account…]\n\n")
					continue
				}
			}
			text := sanitizeCitationMarkers(stripReasoning(assistantMsg.Content))
			if text == "" {
				text = "Done."
			}
			// The continuation point (pipeline_points.go): the hallucination
			// participant asks for one retry, then a banner; the loop owns the
			// once-only state and the branch.
			v := a.points().continuation.Run(ctx, ContinuationInput{
				Text: text, Messages: msgs, ActiveProject: activeProject,
				ProjectIDs: projectIDsFromRegistry(req.Projects), ChatID: req.ChatID,
				RetryUsed: hallucinationRetried, Streaming: true,
				RecordSignals: audit.recordHallucinationSignals,
			})
			switch {
			case v.Retry != "":
				hallucinationRetried = true
				msgs = append(msgs, chat.Message{Role: "user", Content: v.Retry})
				continue
			case v.Banner != "":
				text = v.Banner + text
			case v.Refused:
				text = v.Reason
			}
			markSteeredAnswered(ctx) // #645: steered messages got their answer
			return Result{
				Text:          text,
				NewProject:    switchedTo,
				Messages:      msgs,
				GuardWarnings: guardWarnings,
				ModelFallback: modelFallback,
			}
		}

		for _, tc := range assistantMsg.ToolCalls {
			a.logger.Info().Str("tool", tc.Function.Name).Msg("dispatcher: executing tool")
			a.reportTurnStatus(ctx, req, progress.note(tc.Function.Name)) // #642: one summary line per turn

			// The pre-tool and post-tool points (pipeline_points.go). The
			// intent judge runs before execution and never refuses today; the
			// output guard wraps execution and rewrites what the model sees.
			// #642: a repeated status read is refused before it runs.
			if refusal, refused := statusReads.check(tc.Function.Name, tc.Function.Arguments); refused {
				logRefusedCall(a.logger, statusReads, tc.Function.Name)
				audit.recordToolCall(tc.Function.Name, tc.Function.Arguments, refusal, "")
				msgs = append(msgs, chat.Message{Role: "tool", Content: refusal, ToolCallID: tc.ID, Name: tc.Function.Name})
				continue
			}
			in := ToolCallInput{Tool: tc.Function.Name, Arguments: tc.Function.Arguments, ActiveProject: activeProject, ChatID: req.ChatID}
			if v := a.points().preTool.Run(ctx, in); v.Refused {
				a.logger.Warn().Str("tool", tc.Function.Name).Str("participant", v.Participant).Msg("dispatcher: tool call refused before execution")
				msgs = append(msgs, chat.Message{Role: "tool", Content: v.Reason, ToolCallID: tc.ID, Name: tc.Function.Name})
				continue
			}
			out, err := a.points().postTool.Run(ctx, in, func(ctx context.Context, in ToolCallInput) (ToolOutcome, error) {
				tr := a.toolExecutor.Execute(withOutsideText(ctx, msgs), tc, in.ActiveProject, req.AllowedProjects, req.ChatID, deferralSessionKey(req), req.FileSender)
				return ToolOutcome{Result: tr, Content: tr.Content}, nil
			})
			if err != nil {
				// A post-tool participant refused the call (none does today).
				msgs = append(msgs, chat.Message{Role: "tool", Content: err.Error(), ToolCallID: tc.ID, Name: tc.Function.Name})
				continue
			}
			tr := out.Result
			// The audit records what the MODEL saw — out.Content, after the
			// output guard — not tr.Content: the guard's HIGH redaction never
			// reached the row while the raw bytes were recorded (chat-audit
			// design §9.2.4, GitHub #395). With no guard wired the two are
			// the same text.
			audit.recordToolCall(tc.Function.Name, tc.Function.Arguments, out.Content, "")

			if tr.ProjectSwitch != nil {
				activeProject = tr.ProjectSwitch.ProjectID
				switchedTo = activeProject
				// When switching projects, always use the generic dispatcher
				// prompt — the lead persona is tied to the original project.
				systemPrompt = BuildSystemPrompt(activeProject, req.Projects)
			}
			if out.Warning != nil {
				guardWarnings = append(guardWarnings, *out.Warning)
			}

			msgs = append(msgs, chat.Message{
				Role:       "tool",
				Content:    out.Content,
				ToolCallID: tc.ID,
				Name:       tc.Function.Name,
			})
		}
	}

	a.logger.Warn().Int("cap", a.maxIterations).Msg("dispatcher: tool iteration cap reached")
	return Result{
		Text:          "I reached the tool step limit for this turn. Your request may need to be broken into smaller steps, or you can continue from where I left off.",
		NewProject:    switchedTo,
		Messages:      msgs,
		GuardWarnings: guardWarnings,
		ModelFallback: modelFallback,
	}
}

// complete runs one LLM call. When retryEligible is true and the call fails
// with a retryable gateway error (5xx, 429), it prunes the conversation down
// to the last user turn and retries once — the common recovery for the case
// where stale tool results in prior turns have bloated the payload past what
// the upstream gateway will accept. Returns the (possibly pruned) message
// slice that was actually sent; callers should continue appending to that.
//
// If onText is non-nil, the streaming API variant is used.
// complete returns a list shorter than msgs only when the first-call gateway
// retry pruned it to the last user turn; the turn loop relies on that to reset
// its turn start to 0 (#646).
func (a *Agent) complete(
	ctx context.Context,
	systemPrompt string,
	msgs []chat.Message,
	turnStart int,
	tools []chat.Tool,
	retryEligible bool,
	onText chat.StreamCallback,
) (*chat.ChatResponse, []chat.Message, error) {
	resp, err := a.doChatCall(ctx, systemPrompt, msgs, turnStart, tools, onText)
	if err == nil {
		return resp, msgs, nil
	}
	if !retryEligible {
		return nil, msgs, err
	}
	var gwErr *chat.GatewayError
	if !errors.As(err, &gwErr) || !gwErr.Retryable() {
		return nil, msgs, err
	}
	pruned := trimToLastUserTurn(msgs)
	if len(pruned) == len(msgs) {
		// Nothing to prune — the payload size is already minimal, so
		// retrying would just hit the same upstream failure.
		return nil, msgs, err
	}
	a.logger.Warn().
		Err(err).
		Int("status", gwErr.Status).
		Int("orig_msgs", len(msgs)).
		Int("pruned_msgs", len(pruned)).
		Msg("dispatcher: gateway error — retrying with pruned history")
	retryResp, retryErr := a.doChatCall(ctx, systemPrompt, pruned, 0, tools, onText)
	if retryErr != nil {
		return nil, msgs, retryErr
	}
	return retryResp, pruned, nil
}

// doChatCall builds the full message list with the system prompt and dispatches
// to streaming or non-streaming client methods based on onText.
func (a *Agent) doChatCall(
	ctx context.Context,
	systemPrompt string,
	msgs []chat.Message,
	turnStart int,
	tools []chat.Tool,
	onText chat.StreamCallback,
) (*chat.ChatResponse, error) {
	// #646: large tool results the model has already had are sent shortened;
	// the turn's own list and the saved session keep them whole.
	sent, stat := compactTurnToolResults(msgs, turnStart)
	if stat.results > 0 {
		a.logger.Info().
			Int("results", stat.results).
			Int("runes_removed", stat.runesRemoved).
			Strs("tools", stat.tools).
			Msg("dispatcher: compacted earlier tool results")
	}
	callMsgs := make([]chat.Message, 0, len(sent)+1)
	callMsgs = append(callMsgs, chat.Message{Role: "system", Content: systemPrompt})
	callMsgs = append(callMsgs, sent...)
	client := a.chatClient
	if u := unattendedFrom(ctx); u != nil {
		// Behind people's turns: the queue's default priority, not 0.
		var err error
		if ctx, client, err = u.client(ctx, client); err != nil {
			return nil, err
		}
	} else {
		ctx = chat.WithRequestPriority(ctx, 0)
	}
	// Billed by recordLLMUsage; labelled so the log can tell a chat turn from
	// a workflow step (ledger-completeness design §13).
	ctx = chat.WithDefaultCallSite(ctx, "dispatcher.turn")
	if onText != nil {
		return client.CompleteWithToolsStream(ctx, callMsgs, tools, onText)
	}
	return client.CompleteWithTools(ctx, callMsgs, tools)
}

// projectIDsFromRegistry pulls the IDs out of a registry.Project
// snapshot for the dispatcher's hallucination grounding. The
// registry-side snapshot is already user-scoped (HandleMessage's
// getProjectListForUser), so feeding the IDs straight in
// gives the rule its negative-space membership check.
func projectIDsFromRegistry(projects []*registry.Project) []string {
	if len(projects) == 0 {
		return nil
	}
	out := make([]string, 0, len(projects))
	for _, p := range projects {
		if p == nil {
			continue
		}
		out = append(out, p.ID)
	}
	return out
}

// trimToLastUserTurn returns a copy of msgs containing only messages from the
// most recent user turn onward. If no user message is present, msgs is returned
// unchanged (the caller treats that as "cannot prune further").
func trimToLastUserTurn(msgs []chat.Message) []chat.Message {
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == "user" {
			out := make([]chat.Message, len(msgs)-i)
			copy(out, msgs[i:])
			return out
		}
	}
	return msgs
}

// firstModelFallback keeps the turn's first fail-over: once a response came
// from the twin, a later one in the same turn does not replace it
// (nonswarm-llm-fallback design §11.2(c), GitHub #620).
func firstModelFallback(seen *ModelFallback, resp *chat.ChatResponse) *ModelFallback {
	if seen != nil || resp == nil || resp.FallbackFrom == "" {
		return seen
	}
	return &ModelFallback{From: resp.FallbackFrom, To: resp.Model}
}
