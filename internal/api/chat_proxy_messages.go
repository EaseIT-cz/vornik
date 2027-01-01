package api

// The Anthropic Messages API on the chat proxy (GitHub #964, OpenAI chat
// proxy design §9.2 and §9.3): Claude Code speaks only this API. The request
// is translated into the chat.ChatRequest the proxy's one request path takes;
// the reply is written back as a Messages body or Messages stream events.

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/config"
)

// AnthropicMessages serves POST /v1/messages.
func (s *Server) AnthropicMessages(w http.ResponseWriter, r *http.Request) {
	s.serveChatDialect(w, r, anthropicDialect{s})
}

// AnthropicCountTokens serves POST /v1/messages/count_tokens: an estimate
// (characters / 4) after the same checks, with no provider call (§9.3).
func (s *Server) AnthropicCountTokens(w http.ResponseWriter, r *http.Request) {
	d := anthropicDialect{s}
	req, ok := s.decodeChatProxyRequest(w, r, d)
	if !ok {
		return
	}
	if _, _, ok := s.authorizeChatProxyProject(w, r, d); !ok {
		return
	}
	n := 0
	for _, m := range req.Messages {
		n += len(m.Content)
		for _, b := range m.Blocks {
			n += len(b.Text)
		}
		for _, tc := range m.ToolCalls {
			n += len(tc.Function.Name) + len(tc.Function.Arguments)
		}
	}
	for _, t := range req.Tools {
		n += len(t.Function.Name) + len(t.Function.Description) + len(t.Function.Parameters)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]int{"input_tokens": (n + 3) / 4})
}

// requestError is a request the dialect refuses with 400.
type requestError struct{ code, msg string }

func (e *requestError) Error() string { return e.msg }

// requestErrorCode is the code of a refusal.
func requestErrorCode(err error) string {
	var re *requestError
	if errors.As(err, &re) {
		return re.code
	}
	return "INVALID_REQUEST"
}

func refuse(code, format string, a ...any) error {
	return &requestError{code: code, msg: fmt.Sprintf(format, a...)}
}

// ignoredFieldsLogged keeps the request fields already logged as ignored, so
// each is logged once per process (§9.2, §9.4). Field names come from
// clients, so at most maxIgnoredFieldsLogged are kept (review ef26 F3).
var (
	ignoredFieldsMu     sync.Mutex
	ignoredFieldsLogged = map[string]bool{}
)

const maxIgnoredFieldsLogged = 64

// logIgnoredFields logs each top-level request field the dialect ignores,
// one line per field per process, up to maxIgnoredFieldsLogged fields.
func logIgnoredFields(logger zerolog.Logger, dialect string, body []byte, known map[string]bool) {
	var top map[string]json.RawMessage
	if json.Unmarshal(body, &top) != nil {
		return
	}
	for k := range top {
		if known[k] {
			continue
		}
		if firstIgnoredField(dialect + "." + k) {
			logger.Info().Str("dialect", dialect).Str("field", k).Msg("chat proxy: a request field is accepted and ignored")
		}
	}
}

// firstIgnoredField reports whether key is new and was recorded; false once
// the record is full.
func firstIgnoredField(key string) bool {
	ignoredFieldsMu.Lock()
	defer ignoredFieldsMu.Unlock()
	if ignoredFieldsLogged[key] || len(ignoredFieldsLogged) >= maxIgnoredFieldsLogged {
		return false
	}
	ignoredFieldsLogged[key] = true
	return true
}

type anthropicSource struct {
	Type      string `json:"type"`
	MediaType string `json:"media_type"`
	Data      string `json:"data"`
}

type anthropicBlock struct {
	Type      string           `json:"type"`
	Text      string           `json:"text"`
	Source    *anthropicSource `json:"source"`
	Title     string           `json:"title"`
	ID        string           `json:"id"`
	Name      string           `json:"name"`
	Input     json.RawMessage  `json:"input"`
	ToolUseID string           `json:"tool_use_id"`
	Content   json.RawMessage  `json:"content"`
	IsError   bool             `json:"is_error"`
}

type anthropicRequest struct {
	Model    string          `json:"model"`
	System   json.RawMessage `json:"system"`
	Messages []struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	} `json:"messages"`
	Tools []struct {
		Type        string          `json:"type"`
		Name        string          `json:"name"`
		Description string          `json:"description"`
		InputSchema json.RawMessage `json:"input_schema"`
	} `json:"tools"`
	MaxTokens   int      `json:"max_tokens"`
	Temperature *float64 `json:"temperature"`
	Thinking    *struct {
		Type         string `json:"type"`
		BudgetTokens int    `json:"budget_tokens"`
	} `json:"thinking"`
	OutputConfig *struct {
		Effort string `json:"effort"`
	} `json:"output_config"`
	Stream bool `json:"stream"`
}

var anthropicKnownFields = map[string]bool{"model": true, "system": true, "messages": true, "tools": true,
	"max_tokens": true, "temperature": true, "thinking": true, "output_config": true, "stream": true}

// anthropicBlocks reads a content value: a string is one text block.
func anthropicBlocks(raw json.RawMessage) ([]anthropicBlock, error) {
	raw = json.RawMessage(strings.TrimSpace(string(raw)))
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	if raw[0] == '"' {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return nil, err
		}
		return []anthropicBlock{{Type: "text", Text: s}}, nil
	}
	var out []anthropicBlock
	err := json.Unmarshal(raw, &out)
	return out, err
}

// anthropicChatRequest translates a Messages request (§9.2).
func anthropicChatRequest(body []byte) (chat.ChatRequest, error) {
	var in anthropicRequest
	var out chat.ChatRequest
	if err := json.Unmarshal(body, &in); err != nil {
		return out, refuse("INVALID_JSON", "request body is not valid JSON: %v", err)
	}
	if len(in.Messages) == 0 {
		return out, refuse("EMPTY_MESSAGES", "messages must be a non-empty array")
	}
	out.Model, out.MaxTokens, out.Stream = in.Model, in.MaxTokens, in.Stream
	out.Temperature = in.Temperature
	if t := in.Thinking; t != nil {
		out.ReasoningEffort = thinkingEffort(t.Type, t.BudgetTokens)
		if t.Type == "enabled" {
			out.ReasoningBudgetTokens = t.BudgetTokens // the client's cap (GitHub #1259)
		}
	}
	// The client's own effort wins over the level read from its budget;
	// thinking it switched off stays off. An effort Vornik does not know says
	// nothing, so the budget's level stays.
	if o := in.OutputConfig; o != nil && o.Effort != "" && config.ValidReasoningLevel(o.Effort) && out.ReasoningEffort != "none" {
		out.ReasoningEffort = o.Effort
	}

	for _, t := range in.Tools {
		if !anthropicServesTool(t.Type) {
			continue // a server tool (web search): Vornik runs none; dropped, logged by decode
		}
		out.Tools = append(out.Tools, chat.Tool{Type: "function",
			Function: chat.ToolFunction{Name: t.Name, Description: t.Description, Parameters: t.InputSchema}})
	}
	sys, err := anthropicBlocks(in.System)
	if err != nil {
		return out, refuse("INVALID_SYSTEM", "system is neither a string nor text blocks: %v", err)
	}
	if text := joinBlockText(sys); text != "" {
		out.Messages = append(out.Messages, chat.Message{Role: "system", Content: text})
	}
	for i, m := range in.Messages {
		blocks, err := anthropicBlocks(m.Content)
		if err != nil {
			return out, refuse("INVALID_CONTENT", "messages[%d].content: %v", i, err)
		}
		var msgs []chat.Message
		if m.Role == "assistant" {
			msgs, err = anthropicAssistant(blocks)
		} else {
			msgs, err = anthropicUser(blocks)
		}
		if err != nil {
			return out, refuse("UNSUPPORTED_CONTENT", "messages[%d]: %v", i, err)
		}
		out.Messages = append(out.Messages, msgs...)
	}
	return out, nil
}

// thinkingEffort maps a thinking budget to a reasoning effort (§9.2).
func thinkingEffort(kind string, budget int) string {
	switch {
	case kind == "disabled":
		return "none"
	case kind != "enabled":
		return ""
	case budget < 4096:
		return "low"
	case budget < 16384:
		return "medium"
	default:
		return "high"
	}
}

func joinBlockText(blocks []anthropicBlock) string {
	parts := make([]string, 0, len(blocks))
	for _, b := range blocks {
		if b.Type == "text" && b.Text != "" {
			parts = append(parts, b.Text)
		}
	}
	return strings.Join(parts, "\n")
}

// anthropicUser turns a user turn into messages, in block order: runs of
// text, images and documents become one user message; each tool result
// becomes a tool message.
func anthropicUser(blocks []anthropicBlock) ([]chat.Message, error) {
	var out []chat.Message
	var parts []chat.ContentBlock
	flush := func() {
		if len(parts) == 0 {
			return
		}
		out = append(out, userMessage(parts))
		parts = nil
	}
	for _, b := range blocks {
		switch b.Type {
		case "text":
			parts = append(parts, chat.TextBlock(b.Text))
		case "image", "document":
			p, err := anthropicMedia(b)
			if err != nil {
				return nil, err
			}
			parts = append(parts, p)
		case "tool_result":
			flush()
			text, err := toolResultText(b)
			if err != nil {
				return nil, err
			}
			out = append(out, chat.Message{Role: "tool", ToolCallID: b.ToolUseID, Content: text})
		case "thinking", "redacted_thinking":
		default:
			return nil, fmt.Errorf("content block type %q is not supported", b.Type)
		}
	}
	flush()
	return out, nil
}

// userMessage is text as plain content, anything else as blocks.
func userMessage(parts []chat.ContentBlock) chat.Message {
	texts := make([]string, 0, len(parts))
	for _, p := range parts {
		if p.Type != "text" {
			return chat.Message{Role: "user", Blocks: parts}
		}
		texts = append(texts, p.Text)
	}
	return chat.Message{Role: "user", Content: strings.Join(texts, "\n")}
}

// anthropicMedia is an inline image or document. A URL source is refused:
// the daemon fetches nothing on a client's behalf.
func anthropicMedia(b anthropicBlock) (chat.ContentBlock, error) {
	src := b.Source
	switch {
	case src == nil:
		return chat.ContentBlock{}, fmt.Errorf("%s block has no source", b.Type)
	case b.Type == "document" && src.Type == "text":
		return chat.TextBlock(src.Data), nil
	case src.Type != "base64":
		return chat.ContentBlock{}, fmt.Errorf("%s source type %q is not supported: send base64", b.Type, src.Type)
	}
	url := "data:" + src.MediaType + ";base64," + src.Data
	if b.Type == "image" {
		return chat.ImageBlock(url), nil
	}
	name := b.Title
	if name == "" {
		name = "document"
	}
	return chat.ContentBlock{Type: "document_url", DocumentURL: &chat.DocumentURLContent{URL: url, Name: name}}, nil
}

// toolResultText is a tool result as the text a tool message carries: its
// text blocks joined, an image as a placeholder, an error marked (§9.2).
func toolResultText(b anthropicBlock) (string, error) {
	blocks, err := anthropicBlocks(b.Content)
	if err != nil {
		return "", fmt.Errorf("tool_result content: %w", err)
	}
	parts := make([]string, 0, len(blocks))
	for _, c := range blocks {
		switch c.Type {
		case "text":
			parts = append(parts, c.Text)
		case "image", "document":
			parts = append(parts, "[image omitted]")
		}
	}
	text := strings.Join(parts, "\n")
	if b.IsError {
		text = "Error: " + text
	}
	return text, nil
}

// anthropicAssistant turns an assistant turn into one message: its text and
// its tool calls. Thinking is dropped: no provider can verify its signature.
func anthropicAssistant(blocks []anthropicBlock) ([]chat.Message, error) {
	msg := chat.Message{Role: "assistant"}
	var texts []string
	for _, b := range blocks {
		switch b.Type {
		case "text":
			texts = append(texts, b.Text)
		case "tool_use":
			args := strings.TrimSpace(string(b.Input))
			if args == "" || args == "null" {
				args = "{}"
			}
			msg.ToolCalls = append(msg.ToolCalls, chat.ToolCall{ID: b.ID, Type: "function",
				Function: chat.FunctionCall{Name: b.Name, Arguments: args}})
		case "thinking", "redacted_thinking":
		default:
			return nil, fmt.Errorf("assistant content block type %q is not supported", b.Type)
		}
	}
	msg.Content = strings.Join(texts, "\n")
	return []chat.Message{msg}, nil
}

// anthropicServesTool reports whether a Messages tool type is served: a
// custom tool (no type, or "custom"), never a server tool.
func anthropicServesTool(typ string) bool { return typ == "" || typ == "custom" }

// droppedToolTypes lists, sorted and once each, the tool types of a request
// body that serves rejects (GitHub #964, design §9.2 and §9.4).
func droppedToolTypes(body []byte, serves func(string) bool) []string {
	var in struct {
		Tools []struct {
			Type string `json:"type"`
		} `json:"tools"`
	}
	if json.Unmarshal(body, &in) != nil {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, t := range in.Tools {
		if !serves(t.Type) && !seen[t.Type] {
			seen[t.Type] = true
			out = append(out, t.Type)
		}
	}
	sort.Strings(out)
	return out
}

// logDroppedTools logs each dropped tool type once per process, under the
// same capped record as the ignored fields.
func logDroppedTools(logger zerolog.Logger, dialect string, types []string) {
	for _, typ := range types {
		if firstIgnoredField(dialect + ".tool." + typ) {
			logger.Info().Str("dialect", dialect).Str("tool_type", typ).Msg("chat proxy: a tool type Vornik does not serve was dropped from the request")
		}
	}
}

// anthropicDialect is the Messages wire format.
type anthropicDialect struct{ s *Server }

func (d anthropicDialect) decode(w http.ResponseWriter, body []byte) (chat.ChatRequest, bool) {
	req, err := anthropicChatRequest(body)
	if err != nil {
		d.errorReply(w, http.StatusBadRequest, requestErrorCode(err), err.Error())
		return req, false
	}
	logIgnoredFields(d.s.logger, "messages", body, anthropicKnownFields)
	var nested struct {
		OutputConfig json.RawMessage `json:"output_config"`
	}
	if json.Unmarshal(body, &nested) == nil {
		logIgnoredFields(d.s.logger, "messages.output_config", nested.OutputConfig, map[string]bool{"effort": true})
	}
	logDroppedTools(d.s.logger, "messages", droppedToolTypes(body, anthropicServesTool))
	return req, true
}

// anthropicErrorType is Anthropic's error type for an HTTP status.
func anthropicErrorType(status int) string {
	switch status {
	case http.StatusUnauthorized:
		return "authentication_error"
	case http.StatusForbidden:
		return "permission_error"
	case http.StatusNotFound:
		return "not_found_error"
	case http.StatusRequestEntityTooLarge:
		return "request_too_large"
	case http.StatusTooManyRequests:
		return "rate_limit_error"
	case http.StatusServiceUnavailable:
		return "overloaded_error"
	}
	if status >= 500 {
		return "api_error"
	}
	return "invalid_request_error"
}

// anthropicErrorTypeForCode is the error type of a stream cut after text,
// where no status can be sent.
func anthropicErrorTypeForCode(code string) string {
	switch code {
	case "ROUTE_OVERFLOW", "MODEL_UNHEALTHY":
		return "overloaded_error"
	case chat.CodeUpstreamRateLimited:
		return "rate_limit_error"
	case "CONTEXT_OVERFLOW", chat.CodeTemplateRejected:
		return "invalid_request_error"
	}
	return "api_error"
}

func anthropicError(typ, code, msg string) map[string]any {
	return map[string]any{"type": "error", "error": map[string]any{"type": typ, "message": msg, "code": code}}
}

func (anthropicDialect) fit(p chat.Provider, _ *chat.ChatRequest) chat.Provider { return p }

func (anthropicDialect) errorReply(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(anthropicError(anthropicErrorType(status), code, msg))
}

// anthropicStopReason maps a finish reason. A cut-off reply is max_tokens, with
// or without tool calls, as Anthropic sends it (GitHub #1269). Any other reply
// with tool calls is tool_use. The stop reason alone does not protect a client:
// Claude Code runs a whole call that arrives with max_tokens, so cut arguments
// must also fail the tool's input check (toolInput).
func anthropicStopReason(finish string, hasTools bool) string {
	switch {
	case finish == "length":
		return "max_tokens"
	case hasTools:
		return "tool_use"
	}
	return "end_turn"
}

// toolInput is a tool call's arguments as a JSON object, {} for none. Input
// has to be an object, so arguments that are not one go under INVALID_JSON,
// the key Anthropic's docs use for unparseable input: with {} a client would
// run the tool on empty input (GitHub #1269).
func toolInput(args string) json.RawMessage {
	if a := strings.TrimSpace(args); a == "" || a == "null" {
		return json.RawMessage("{}")
	}
	var obj map[string]any
	if json.Unmarshal([]byte(args), &obj) == nil {
		return json.RawMessage(args)
	}
	wrapped, _ := json.Marshal(map[string]string{"INVALID_JSON": args}) // cannot fail
	return wrapped
}

func respMessage(resp *chat.ChatResponse) chat.Message {
	if len(resp.Choices) == 0 {
		return chat.Message{}
	}
	return resp.Choices[0].Message
}

func respFinish(resp *chat.ChatResponse) string {
	if len(resp.Choices) == 0 {
		return ""
	}
	return resp.Choices[0].FinishReason
}

func anthropicUsage(resp *chat.ChatResponse) map[string]int {
	u := map[string]int{"input_tokens": resp.Usage.PromptTokens, "output_tokens": resp.Usage.CompletionTokens}
	if resp.Usage.CacheReadTokens > 0 {
		u["cache_read_input_tokens"] = resp.Usage.CacheReadTokens
	}
	if resp.Usage.CacheCreationTokens > 0 {
		u["cache_creation_input_tokens"] = resp.Usage.CacheCreationTokens
	}
	return u
}

func anthropicMessageID() string { return fmt.Sprintf("msg_vornik_%d", time.Now().UnixNano()) }

func (anthropicDialect) bufferedBody(resp *chat.ChatResponse, mark *aiGenerated) any {
	msg := respMessage(resp)
	content := []map[string]any{}
	if msg.Content != "" {
		content = append(content, map[string]any{"type": "text", "text": msg.Content})
	}
	for _, tc := range msg.ToolCalls {
		content = append(content, map[string]any{"type": "tool_use", "id": tc.ID, "name": tc.Function.Name,
			"input": toolInput(tc.Function.Arguments)})
	}
	body := map[string]any{"id": anthropicMessageID(), "type": "message", "role": "assistant", "model": resp.Model,
		"content": content, "stop_reason": anthropicStopReason(respFinish(resp), len(msg.ToolCalls) > 0),
		"stop_sequence": nil, "usage": anthropicUsage(resp)}
	if mark != nil {
		body["ai_generated"] = *mark
	}
	return body
}

func (anthropicDialect) newStream() streamEncoder { return &anthropicStream{id: anthropicMessageID()} }

// anthropicStream frames Messages stream events (§9.3).
type anthropicStream struct {
	id       string
	textOpen bool
	blocks   int // content blocks opened so far
}

func (a *anthropicStream) open(st *sseStream) {
	st.event("message_start", map[string]any{"type": "message_start", "message": map[string]any{
		"id": a.id, "type": "message", "role": "assistant", "model": st.model, "content": []any{},
		"stop_reason": nil, "stop_sequence": nil, "usage": map[string]int{"input_tokens": 0, "output_tokens": 0}}})
}

func (a *anthropicStream) text(st *sseStream, delta string) {
	if !a.textOpen {
		a.textOpen = true
		st.event("content_block_start", map[string]any{"type": "content_block_start", "index": a.blocks,
			"content_block": map[string]any{"type": "text", "text": ""}})
		a.blocks++
	}
	st.event("content_block_delta", map[string]any{"type": "content_block_delta", "index": a.blocks - 1,
		"delta": map[string]any{"type": "text_delta", "text": delta}})
}

func (a *anthropicStream) closeText(st *sseStream) {
	if a.textOpen {
		a.textOpen = false
		st.event("content_block_stop", map[string]any{"type": "content_block_stop", "index": a.blocks - 1})
	}
}

func (a *anthropicStream) finish(st *sseStream, resp *chat.ChatResponse, finish string, mark *aiGenerated) {
	a.closeText(st)
	calls := respMessage(resp).ToolCalls
	for _, tc := range calls {
		i := a.blocks
		a.blocks++
		st.event("content_block_start", map[string]any{"type": "content_block_start", "index": i,
			"content_block": map[string]any{"type": "tool_use", "id": tc.ID, "name": tc.Function.Name, "input": map[string]any{}}})
		st.event("content_block_delta", map[string]any{"type": "content_block_delta", "index": i,
			"delta": map[string]any{"type": "input_json_delta", "partial_json": string(toolInput(tc.Function.Arguments))}})
		st.event("content_block_stop", map[string]any{"type": "content_block_stop", "index": i})
	}
	st.event("message_delta", map[string]any{"type": "message_delta",
		"delta": map[string]any{"stop_reason": anthropicStopReason(finish, len(calls) > 0), "stop_sequence": nil},
		"usage": anthropicUsage(resp)})
	stop := map[string]any{"type": "message_stop"}
	if mark != nil {
		stop["ai_generated"] = *mark
	}
	st.event("message_stop", stop)
}

func (a *anthropicStream) fail(st *sseStream, code, msg string, mark *aiGenerated) {
	a.closeText(st) // as Anthropic does: the open block ends before the error (review ef26 F1)
	e := anthropicError(anthropicErrorTypeForCode(code), code, msg)
	if mark != nil {
		e["ai_generated"] = *mark
	}
	st.event("error", e)
}
