package chat

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"vornik.io/vornik/internal/textutil"
)

// claudeContentBlock is the local alias for an Anthropic content block.
// Hoisted to package scope so package-level helpers (the multimodal
// converter, in particular) can return it without redeclaring the
// alias inside buildRequestBody.
type claudeContentBlock = map[string]any

// convertOpenAIBlocksToAnthropic translates our OpenAI-shaped multimodal
// content blocks into Anthropic's content block format. The two key
// differences:
//
//   - text:   identical shape on both sides ({type:"text", text}).
//   - image:  OpenAI uses {type:"image_url", image_url:{url}}; Anthropic
//     uses {type:"image", source:{type, media_type, data}|{type:"url", url}}.
//
// Inline data URLs ("data:image/jpeg;base64,...") are parsed into the
// {type:"base64", media_type, data} source shape. Remote URLs become
// {type:"url", url}. Malformed data URLs return a descriptive error
// rather than passing junk through to the API.
func convertOpenAIBlocksToAnthropic(blocks []ContentBlock) ([]claudeContentBlock, error) {
	out := make([]claudeContentBlock, 0, len(blocks))
	for i, b := range blocks {
		switch b.Type {
		case "text":
			if b.Text == "" {
				continue
			}
			out = append(out, claudeContentBlock{"type": "text", "text": b.Text})
		case "image_url":
			if b.ImageURL == nil || b.ImageURL.URL == "" {
				return nil, fmt.Errorf("block %d: image_url block missing url", i)
			}
			source, err := imageURLToAnthropicSource(b.ImageURL.URL)
			if err != nil {
				return nil, fmt.Errorf("block %d: %w", i, err)
			}
			out = append(out, claudeContentBlock{"type": "image", "source": source})
		default:
			return nil, fmt.Errorf("block %d: unsupported content block type %q", i, b.Type)
		}
	}
	return out, nil
}

// imageURLToAnthropicSource splits a data URL into Anthropic's
// {type, media_type, data} triple, or wraps a plain http(s) URL into
// {type:"url", url}. Anything else is rejected — a file:// URL, for
// instance, would leak host paths to the upstream and almost certainly
// reflects a caller bug.
func imageURLToAnthropicSource(url string) (map[string]any, error) {
	const dataPrefix = "data:"
	if strings.HasPrefix(url, dataPrefix) {
		// data:<mediatype>;base64,<data>
		rest := url[len(dataPrefix):]
		comma := strings.Index(rest, ",")
		if comma < 0 {
			return nil, fmt.Errorf("malformed data URL (missing comma)")
		}
		header, data := rest[:comma], rest[comma+1:]
		// header is "<mediatype>[;base64]" — Anthropic only accepts base64.
		parts := strings.Split(header, ";")
		if len(parts) < 2 || parts[len(parts)-1] != "base64" {
			return nil, fmt.Errorf("data URL must be base64-encoded")
		}
		mediaType := parts[0]
		if mediaType == "" {
			return nil, fmt.Errorf("data URL missing media type")
		}
		return map[string]any{
			"type":       "base64",
			"media_type": mediaType,
			"data":       data,
		}, nil
	}
	if strings.HasPrefix(url, "http://") || strings.HasPrefix(url, "https://") {
		return map[string]any{"type": "url", "url": url}, nil
	}
	preview := url
	if len(preview) > 32 {
		preview = textutil.TruncateBytes(preview, 32) + "..."
	}
	return nil, fmt.Errorf("image url must be data: or http(s):// (got %q)", preview)
}

// buildRequestBody is the context-free entry point retained for
// existing call sites that don't carry a Go context (older tests
// and helpers). It delegates to buildRequestBodyCtx with a
// background context so the json_schema enforcement codepath sees
// the no-schema branch and behaves identically to its pre-item-7
// shape.
func (c *ClaudeSubscriptionClient) buildRequestBody(messages []Message, tools []Tool, acct claudeAccountInfo, sessionID string) ([]byte, error) {
	return c.buildRequestBodyCtx(context.Background(), messages, tools, acct, sessionID)
}

// buildRequestBodyCtx is the subscription's request: the shared body with the
// Claude Code identity prompt and the account blob its edge checks for.
//
// acct + sessionID feed the metadata.user_id field the CLI also sends.
// Skipping this field triggers the abuse-filter 429s that look like
// rate-limit_error but return no reset headers — the server uses the
// stringified blob to bucket OAuth traffic against the subscription.
func (c *ClaudeSubscriptionClient) buildRequestBodyCtx(ctx context.Context, messages []Message, tools []Tool, acct claudeAccountInfo, sessionID string) ([]byte, error) {
	// metadata.user_id matches the CLI's JSON-stringified
	// {device_id, account_uuid, session_id} blob exactly. Field
	// order matches the CLI output — Go map iteration is random,
	// so we build via json.Marshal of an anonymous struct to pin
	// it. (Server doesn't care about order today, but matching
	// avoids a free regression if a future anti-abuse revision
	// starts caring.)
	userIDBlob, err := json.Marshal(struct {
		DeviceID    string `json:"device_id"`
		AccountUUID string `json:"account_uuid"`
		SessionID   string `json:"session_id"`
	}{
		DeviceID:    acct.UserID,
		AccountUUID: acct.AccountUUID,
		SessionID:   sessionID,
	})
	if err != nil {
		return nil, fmt.Errorf("marshal metadata.user_id: %w", err)
	}
	return claudeRequest{
		model:            c.model,
		maxTokens:        c.maxTokens,
		defaultMaxTokens: claudeDefaultMaxTokens,
		thinkingBudget:   c.thinkingBudget,
		identity:         claudeIdentitySystemPrompt,
		userID:           string(userIDBlob),
	}.body(ctx, messages, tools)
}

// claudeRequest is what differs between the two native Messages API clients:
// the subscription and the API key (GitHub #1237).
type claudeRequest struct {
	model            string
	maxTokens        int    // the route's cap; 0 = none
	defaultMaxTokens int    // sent when nothing sets a cap; the API requires one
	thinkingBudget   int    // the route's extended-thinking budget
	identity         string // first system block; "" = none
	userID           string // metadata.user_id; "" = no metadata
	// apiKeyShape sends a reasoning level as output_config.effort instead of a
	// thinking budget, and offers the answer tool instead of forcing it.
	// Current models answer 400 to the other two (llm-caching-design.md,
	// Phase I).
	apiKeyShape bool
}

// body converts our OpenAI-Chat-Completions shape
// into an Anthropic Messages API request body. Key shape differences
// from the Chat Completions / Responses format this package also
// speaks:
//
//   - system prompt → top-level `system` string (not a message role)
//   - user/assistant text → messages[].content[] content blocks, with
//     {type:"text", text} parts
//   - assistant tool calls → messages[].content[] parts of
//     {type:"tool_use", id, name, input}
//   - tool results → user-role messages[] with content[] containing
//     {type:"tool_result", tool_use_id, content}
//   - tools[].function.{name,description,parameters} → top-level
//     tools[] items with {name, description, input_schema}
//
// Anthropic requires strict role alternation (user → assistant →
// user → …). Consecutive same-role messages and orphan tool_result
// messages need collapsing or the server 400s. We handle that by
// emitting one message per role boundary, merging content blocks
// from sequential entries of the same role.
//
// Item 7 of https://docs.vornik.io: when ctx
// carries a json_schema response_format directive, register a
// synthetic emit_result tool whose input_schema IS the role's JSON
// Schema and, on the subscription, force tool_choice to that tool where
// the API takes that: current models refuse a forced tool, and every model
// does beside a thinking budget (GitHub #1263). There, and with an API key,
// the tool is only offered; output_config.format refuses schemas a role may declare
// (llm-caching-design.md, Phase I). The response unwrap
// (callers reading Message.Content) is handled by the SSE parser,
// which surfaces the synthetic tool's input as text when finish
// reason is "tool_use" on the emit_result tool — see
// claude_subscription_sse.go for the unwrap rule.
func (r claudeRequest) body(ctx context.Context, messages []Message, tools []Tool) ([]byte, error) {
	body := map[string]any{
		"model":  r.model,
		"stream": true,
	}
	r.setLimits(ctx, body)
	if r.userID != "" {
		body["metadata"] = map[string]any{"user_id": r.userID}
	}

	systemParts, out, err := claudeMessages(messages)
	if err != nil {
		return nil, err
	}
	if r.apiKeyShape && len(tools) == 0 && syntheticEmitResultName(ctx) == "" {
		claudeToolBlocksAsText(out)
	}
	if sysBlocks := r.systemBlocks(ctx, messages, systemParts); len(sysBlocks) > 0 {
		body["system"] = sysBlocks
	}
	// The marks that move with the conversation (GitHub #1234). An answer
	// with a schema (json_schema, below) ends the step: nothing reads its write.
	if shouldCacheConversation(CacheStrategyFromContext(ctx), len(tools) > 0) && syntheticEmitResultName(ctx) == "" {
		roles := make([]string, len(out))
		for i := range out {
			roles[i] = out[i].Role
		}
		for _, i := range cacheMarkPositions(roles) {
			out[i].Content[len(out[i].Content)-1]["cache_control"] = map[string]any{"type": "ephemeral"}
		}
	}
	body["messages"] = out

	converted, emitResultName := claudeTools(ctx, tools)
	if len(converted) > 0 {
		body["tools"] = converted
	}
	thinking, _ := body["thinking"].(map[string]any)
	_, budget := thinking["budget_tokens"]
	if emitResultName != "" && len(tools) == 0 && !r.apiKeyShape && !budget && claudeTakesForcedTool(r.model) {
		// Not with the caller's own tools: a forced reply starts with this
		// tool's call, so the model could never use them. Vornik's agent
		// never sends both; an outside client can.
		body["tool_choice"] = map[string]any{
			"type": "tool",
			"name": emitResultName,
		}
	}

	return json.Marshal(body)
}

// claudeMessage is one entry of the Messages API's messages[].
type claudeMessage struct {
	Role    string               `json:"role"`
	Content []claudeContentBlock `json:"content"`
}

// setLimits writes max_tokens and the reasoning control.
func (r claudeRequest) setLimits(ctx context.Context, body map[string]any) {
	// The role's per-request cap, clamped to the route cap (GitHub #100,
	// 09-agent-runtime-contract.md §8.4). With extended thinking the API
	// requires max_tokens > budget_tokens, so a request value that would not
	// clear the budget is ignored and the route's value is sent as before.
	//
	// A request's reasoning level, when set, replaces the route's
	// thinking_budget (GitHub #869): the budget is derived from the level and
	// kept below max_tokens, so the max_tokens fallback above is for the
	// route budget only.
	level := ReasoningEffortFromContext(ctx)
	maxTokens := EffectiveMaxTokens(ctx, r.maxTokens)
	budget, effort, adaptive := r.thinkingBudget, "", false
	if budget > 0 && !claudeTakesBudget(r.model) {
		// A model after 4.6 answers 400 to the route's budget (GitHub #1488).
		// The budget is not turned into a level; a model that thinks only when
		// asked is asked. A level, below, decides anew.
		budget, adaptive = 0, hasAnyPrefix(r.model, claudeThinksWhenAsked)
	}
	capTokens := ReasoningBudgetFromContext(ctx)
	if level == "" && budget > 0 && capTokens > 0 {
		budget = capClaudeBudget(budget, capTokens) // GitHub #1259
	}
	if level == "" && budget > 0 && maxTokens <= budget {
		routeMax := r.maxTokens
		if routeMax <= 0 {
			routeMax = r.defaultMaxTokens
		}
		if routeMax <= budget {
			// The route's own two settings do not fit (found reviewing #1488):
			// a 400, or with interleaved thinking no room for the answer. Half
			// of max_tokens, as for a level; no thinking under 1024.
			budget = capClaudeBudget(routeMax/2, 0)
		}
		if maxTokens <= budget {
			maxTokens = routeMax
		}
	}
	if maxTokens <= 0 {
		maxTokens = r.defaultMaxTokens
	}
	switch {
	case level == "":
	case !r.apiKeyShape && claudeTakesBudget(r.model):
		budget = claudeBudgetForLevel(level, maxTokens, capTokens)
	default:
		// The API key's requests, and the subscription's to a current model,
		// which answers 400 to a budget (GitHub #1259). An effort alone does
		// not make every model think.
		budget, effort = 0, claudeEffort(r.model, level)
		adaptive = level != ReasoningEffortOff && hasAnyPrefix(r.model, claudeThinksWhenAsked)
	}

	body["max_tokens"] = maxTokens
	if budget > 0 {
		body["thinking"] = map[string]any{
			"type":          "enabled",
			"budget_tokens": budget,
		}
	} else if adaptive {
		body["thinking"] = map[string]any{"type": "adaptive"}
	}

	if effort != "" {
		body["output_config"] = map[string]any{"effort": effort}
	}
}

// claudeMessages converts the conversation: the system texts apart, the rest
// as alternating user and assistant messages.
func claudeMessages(messages []Message) (systemParts []string, out []claudeMessage, err error) {
	// appendRole merges content into the tail message when its role
	// matches, preserving Anthropic's alternation invariant when the
	// caller hands us e.g. two assistant-tagged entries in a row
	// (assistant text followed by a tool call is our most common case).
	appendRole := func(role string, blocks []claudeContentBlock) {
		if len(blocks) == 0 {
			return
		}
		if n := len(out); n > 0 && out[n-1].Role == role {
			out[n-1].Content = append(out[n-1].Content, blocks...)
			return
		}
		out = append(out, claudeMessage{Role: role, Content: blocks})
	}

	for _, m := range messages {
		switch m.Role {
		case "system":
			text, err := claudeSystemText(m)
			if err != nil {
				return nil, nil, err
			}
			if text != "" {
				systemParts = append(systemParts, text)
			}
		case "user":
			if len(m.Blocks) > 0 {
				blocks, err := convertOpenAIBlocksToAnthropic(m.Blocks)
				if err != nil {
					return nil, nil, fmt.Errorf("claude: user message: %w", err)
				}
				if len(blocks) > 0 {
					appendRole("user", blocks)
				}
			} else if m.Content != "" {
				appendRole("user", []claudeContentBlock{{"type": "text", "text": m.Content}})
			}
		case "assistant":
			blocks, err := claudeAssistantBlocks(m)
			if err != nil {
				return nil, nil, err
			}
			appendRole("assistant", blocks)
		case "tool":
			// Tool results are user-role messages in Messages API.
			// Content can be a plain string or a list of content parts;
			// we pass string through verbatim (the tool layer already
			// formatted it). tool_use_id links back to the assistant's
			// tool_use id — both sides must agree or the server errors.
			appendRole("user", []claudeContentBlock{{
				"type":        "tool_result",
				"tool_use_id": m.ToolCallID,
				"content":     m.Content,
			}})
		default:
			return nil, nil, fmt.Errorf("claude: unsupported message role %q", m.Role)
		}
	}
	return systemParts, out, nil
}

// claudeSystemText returns a system message's text.
func claudeSystemText(m Message) (string, error) {
	// System messages must be text-only — Anthropic doesn't
	// accept images in the system field. Reject loudly rather
	// than silently dropping image input from a misrouted
	// message; the caller should put images on user turns.
	if len(m.Blocks) == 0 {
		return m.Content, nil
	}
	for _, b := range m.Blocks {
		if b.Type == "image_url" {
			return "", fmt.Errorf("claude: image blocks are not allowed in system messages")
		}
	}
	return m.EffectiveText(), nil
}

// claudeAssistantBlocks converts an assistant turn: its text, then its tool
// calls.
func claudeAssistantBlocks(m Message) ([]claudeContentBlock, error) {
	var blocks []claudeContentBlock
	if len(m.Blocks) > 0 {
		converted, err := convertOpenAIBlocksToAnthropic(m.Blocks)
		if err != nil {
			return nil, fmt.Errorf("claude: assistant message: %w", err)
		}
		blocks = append(blocks, converted...)
	} else if m.Content != "" {
		blocks = append(blocks, claudeContentBlock{"type": "text", "text": m.Content})
	}
	for _, tc := range m.ToolCalls {
		// Arguments arrive as a JSON-encoded string; Anthropic
		// wants the parsed object under `input`. A blank or
		// "null" string means no-arg tool — pass `{}`.
		var input any
		argStr := tc.Function.Arguments
		if argStr == "" || argStr == "null" {
			input = map[string]any{}
		} else if err := json.Unmarshal([]byte(argStr), &input); err != nil {
			return nil, fmt.Errorf("tool_call %q: arguments are not valid JSON: %w",
				tc.Function.Name, err)
		}
		blocks = append(blocks, claudeContentBlock{
			"type":  "tool_use",
			"id":    tc.ID,
			"name":  tc.Function.Name,
			"input": input,
		})
	}
	return blocks, nil
}

// systemBlocks builds the system field, with the cache mark when asked.
func (r claudeRequest) systemBlocks(ctx context.Context, messages []Message, systemParts []string) []map[string]any {
	// On the subscription, system is an array of text blocks with the Claude Code
	// identity string as the mandatory first block. The abuse filter
	// at Anthropic's edge checks this prefix when the token is an
	// OAuth bearer (sk-ant-oat*) — omitting it produces the terse
	// 429 "rate_limit_error" with no retry-after headers, even when
	// the subscription has plenty of quota. Confirmed via reverse-
	// engineering of claude-cli 2.1.114 and corroborated by three
	// independent cloaking-proxy projects (Claude-Cloak,
	// claude-code-proxy, openclaw-billing-proxy).
	// An API key needs no identity string and sends none.
	var sysBlocks []map[string]any
	if r.identity != "" {
		sysBlocks = append(sysBlocks, map[string]any{"type": "text", "text": r.identity})
	}
	for _, p := range systemParts {
		sysBlocks = append(sysBlocks, map[string]any{"type": "text", "text": p})
	}
	// Phase C — Anthropic prompt-prefix cache (cache_control).
	// When the request stamped a CacheStrategy in ctx and the
	// resolved-cache decision says "cache the system block", mark
	// the LAST system block with {"cache_control":{"type":
	// "ephemeral"}}. Anthropic caches everything from the start of
	// the system field up to (and including) the marked block —
	// 5-minute TTL by default. Subsequent calls with byte-identical
	// system bytes serve from cache, billed at 10% of the input
	// rate. The identity prelude + operator system parts are all
	// stable per-role, so the entire system block is cache-eligible.
	if strategy := CacheStrategyFromContext(ctx); shouldCacheSystemFromInput(messages, strategy) && len(sysBlocks) > 0 {
		sysBlocks[len(sysBlocks)-1]["cache_control"] = map[string]any{"type": "ephemeral"}
	}
	return sysBlocks
}

// claudeTools converts the caller's tools and, when the request carries an
// answer schema, appends the synthetic answer tool and returns its name.
func claudeTools(ctx context.Context, tools []Tool) (convertedTools []map[string]any, emitResultName string) {
	// Item 7 of https://docs.vornik.io —
	// json_schema enforcement via synthetic emit_result tool.
	// When ctx carries a typed response_format with a schema body,
	// append a synthetic tool whose input_schema IS the role's
	// schema; body forces it where the model allows that. Anthropic
	// validates tool_use.input against the declared input_schema
	// before returning the call to the client, so a malformed
	// response shape literally cannot reach us. The synthetic
	// tool is appended to the caller's tools, which the model can
	// use only when this one is not forced (see body).
	//
	// Pre-fix this entire branch was missing: every Anthropic
	// call with a role outputSchema went out as free-form text
	// with no provider-side enforcement and the post-validator
	// caught shape violations only after the model had already
	// emitted prose.
	rfStruct := ResponseFormatStructFromContext(ctx)
	if rfStruct != nil && rfStruct.Type == "json_schema" && rfStruct.JSONSchema != nil && len(rfStruct.JSONSchema.Schema) > 0 {
		emitResultName = strings.TrimSpace(rfStruct.JSONSchema.Name)
		if emitResultName == "" {
			emitResultName = "emit_result"
		}
	}

	// Anthropic's tool shape drops the Chat Completions `function`
	// wrapper. name/description/parameters become top-level on the
	// tool object, with `parameters` renamed to `input_schema`.
	convertedTools = make([]map[string]any, 0, len(tools)+1)
	for _, t := range tools {
		params := t.Function.Parameters
		if len(params) == 0 {
			params = json.RawMessage(`{"type":"object","properties":{}}`)
		}
		convertedTools = append(convertedTools, map[string]any{
			"name":         t.Function.Name,
			"description":  t.Function.Description,
			"input_schema": params,
		})
	}
	if emitResultName != "" {
		desc := rfStruct.JSONSchema.Description
		if desc == "" {
			desc = "Emit your final answer by calling this tool. The arguments object IS your response and is validated against the schema."
		}
		convertedTools = append(convertedTools, map[string]any{
			"name":         emitResultName,
			"description":  desc,
			"input_schema": json.RawMessage(rfStruct.JSONSchema.Schema),
		})
	}
	return convertedTools, emitResultName
}

// syntheticEmitResultName returns the tool name buildRequestBodyCtx
// registered for the json_schema enforcement path, or "" when no
// json_schema directive is on ctx (no unwrap needed). Centralised
// so the request builder and the response unwrapper agree on which
// tool to look for — drifting names would surface as a silent
// pass-through of the model's tool_call to the agent harness's
// dispatcher, which would then 404 on the unknown tool.
func syntheticEmitResultName(ctx context.Context) string {
	rf := ResponseFormatStructFromContext(ctx)
	if rf == nil || rf.Type != "json_schema" || rf.JSONSchema == nil {
		return ""
	}
	name := strings.TrimSpace(rf.JSONSchema.Name)
	if name == "" {
		name = "emit_result"
	}
	return name
}

// unwrapAnswerCall makes the call of the answer tool (name) the plain answer:
// its arguments become Message.Content, the calls go, and the finish reason is
// "stop". The agent has no such tool and would answer "unknown tool" in a loop.
// Shared by the Claude clients and Bedrock.
//
// Text beside the call is dropped: a model that was not forced may write a
// remark first. Of several answer calls the last with valid JSON counts; the
// last may be cut off at max_tokens. A reply that also calls another tool is
// left as it is, because that tool has to run first. A cut-off answer keeps
// the finish reason "length", for the agent's output-cap check; {} at the cap is
// one, cut before its first argument. Reports whether it changed out.
func unwrapAnswerCall(out *ChatResponse, name string) bool {
	if out == nil || name == "" || len(out.Choices) != 1 || len(out.Choices[0].Message.ToolCalls) == 0 {
		return false
	}
	choice := &out.Choices[0]
	capped := choice.FinishReason == "length"
	whole := func(args string) bool {
		var obj map[string]any
		if capped && json.Unmarshal([]byte(args), &obj) == nil && len(obj) == 0 {
			return false
		}
		return json.Valid([]byte(args))
	}
	answer := ""
	for _, tc := range choice.Message.ToolCalls {
		if tc.Function.Name != name {
			return false
		}
		args := tc.Function.Arguments
		if strings.TrimSpace(args) == "" {
			args = "{}"
		}
		if answer == "" || whole(args) {
			answer = args
		}
	}
	choice.Message.Content = answer
	choice.Message.ToolCalls = nil
	if !capped || whole(answer) {
		choice.FinishReason = "stop"
	}
	return true
}

// claudeStreamText drops the text callback for a request with an answer schema.
// The reply may be a remark and then the answer tool's call, and only the call
// is the answer: a remark already streamed cannot be taken back.
func claudeStreamText(ctx context.Context, onText StreamCallback) StreamCallback {
	if syntheticEmitResultName(ctx) != "" {
		return nil
	}
	return onText
}

// claudeToolBlocksAsText rewrites tool blocks as text, in place, for a request
// that offers no tools: the closing turn of a step has them in its history.
// Bedrock's Claude refuses that request (flattenToolBlocks, incident
// 2026-08-16); Anthropic's documentation does not say whether its own API does.
func claudeToolBlocksAsText(msgs []claudeMessage) {
	for _, m := range msgs {
		for i, b := range m.Content {
			switch b["type"] {
			case "tool_use":
				args, _ := json.Marshal(b["input"])
				m.Content[i] = claudeContentBlock{"type": "text", "text": fmt.Sprintf("[tool call: %v %s]", b["name"], args)}
			case "tool_result":
				m.Content[i] = claudeContentBlock{"type": "text", "text": fmt.Sprintf("[tool result: %v]", b["content"])}
			}
		}
	}
}
