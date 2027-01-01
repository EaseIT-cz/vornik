package api

// The OpenAI Responses API on the chat proxy (GitHub #964, OpenAI chat proxy
// design §9.4 and §9.5): Codex speaks only this API. Stateless: every request
// carries its whole input, and no response is stored.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"vornik.io/vornik/internal/chat"
)

// OpenAIResponses serves POST /v1/responses.
func (s *Server) OpenAIResponses(w http.ResponseWriter, r *http.Request) {
	s.serveChatDialect(w, r, &responsesDialect{s: s})
}

type responsesRequest struct {
	Model        string          `json:"model"`
	Instructions string          `json:"instructions"`
	Input        json.RawMessage `json:"input"`
	Tools        []responsesTool `json:"tools"`
	Reasoning    *struct {
		Effort string `json:"effort"`
	} `json:"reasoning"`
	MaxOutputTokens    int           `json:"max_output_tokens"`
	Temperature        *float64      `json:"temperature"`
	Stream             bool          `json:"stream"`
	PreviousResponseID string        `json:"previous_response_id"`
	Text               responsesText `json:"text"`
}

var responsesKnownFields = map[string]bool{"model": true, "instructions": true, "input": true, "tools": true,
	"reasoning": true, "max_output_tokens": true, "temperature": true, "stream": true, "text": true}

type responsesItem struct {
	Type      string          `json:"type"`
	Role      string          `json:"role"`
	Content   json.RawMessage `json:"content"`
	CallID    string          `json:"call_id"`
	Name      string          `json:"name"`
	Namespace string          `json:"namespace"`
	Arguments json.RawMessage `json:"arguments"` // a string; an object in a tool_search_call
	Execution string          `json:"execution"`
	Input     string          `json:"input"`
	Output    json.RawMessage `json:"output"`
	Tools     []responsesTool `json:"tools"`
	Author    string          `json:"author"`
	Recipient string          `json:"recipient"`
}

type responsesPart struct {
	Type     string `json:"type"`
	Text     string `json:"text"`
	ImageURL string `json:"image_url"`
}

// responsesParts reads a content or output value: a string is one text part.
func responsesParts(raw json.RawMessage) ([]responsesPart, error) {
	raw = json.RawMessage(strings.TrimSpace(string(raw)))
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	if raw[0] == '"' {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return nil, err
		}
		return []responsesPart{{Type: "input_text", Text: s}}, nil
	}
	var out []responsesPart
	err := json.Unmarshal(raw, &out)
	return out, err
}

// responsesChatRequest translates a Responses request (§9.4) and returns the
// tools it declares, which name the calls in the reply (§9.10).
func responsesChatRequest(body []byte) (chat.ChatRequest, *responsesTools, error) {
	var in responsesRequest
	var out chat.ChatRequest
	tools := &responsesTools{}
	if err := json.Unmarshal(body, &in); err != nil {
		return out, tools, refuse("INVALID_JSON", "request body is not valid JSON: %v", err)
	}
	if in.PreviousResponseID != "" {
		return out, tools, refuse("STATELESS", "previous_response_id is not supported: Vornik stores no responses, send the whole input")
	}
	out.Model, out.MaxTokens, out.Stream = in.Model, in.MaxOutputTokens, in.Stream
	out.Temperature = in.Temperature
	var err error
	if out.ResponseFormat, tools.answer, err = in.Text.responseFormat(); err != nil {
		return out, tools, err
	}
	if in.Reasoning != nil {
		out.ReasoningEffort = in.Reasoning.Effort
	}
	if err := tools.add("", "", in.Tools); err != nil {
		return out, tools, refuse("UNSUPPORTED_TOOL", "tools: %v", err)
	}
	if in.Instructions != "" {
		out.Messages = append(out.Messages, chat.Message{Role: "system", Content: in.Instructions})
	}
	items, err := responsesItems(in.Input)
	if err != nil {
		return out, tools, refuse("INVALID_INPUT", "input is neither a string nor a list of items: %v", err)
	}
	for i, it := range items {
		if it.Type == "additional_tools" || it.Type == "tool_search_output" {
			// Not optional: for the models Codex knows, all its tools are in the
			// first; the second holds the tools a search found (§9.11).
			if err = tools.add("", "", it.Tools); err != nil {
				return out, tools, refuse("UNSUPPORTED_TOOL", "input[%d]: %v", i, err)
			}
			if it.Type == "additional_tools" {
				continue
			}
		}
		if out.Messages, err = appendResponsesItem(out.Messages, it); err != nil {
			return out, tools, refuse("UNSUPPORTED_INPUT", "input[%d]: %v", i, err)
		}
	}
	if len(out.Messages) == 0 || len(items) == 0 {
		return out, tools, refuse("EMPTY_INPUT", "input must be a non-empty string or list")
	}
	out.Tools = tools.list
	return out, tools, nil
}

func responsesItems(raw json.RawMessage) ([]responsesItem, error) {
	raw = json.RawMessage(strings.TrimSpace(string(raw)))
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	if raw[0] == '"' {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return nil, err
		}
		content, _ := json.Marshal(s)
		return []responsesItem{{Type: "message", Role: "user", Content: content}}, nil
	}
	var out []responsesItem
	err := json.Unmarshal(raw, &out)
	return out, err
}

// argumentText is a call's arguments as the text a model wrote.
func (it responsesItem) argumentText() string {
	var s string
	if len(it.Arguments) == 0 || json.Unmarshal(it.Arguments, &s) == nil {
		return s
	}
	return string(it.Arguments)
}

// appendToolCall adds a call. It joins the assistant message before it, so
// parallel calls share one message and roles keep alternating.
func appendToolCall(msgs []chat.Message, id, name, args string) []chat.Message {
	tc := chat.ToolCall{ID: id, Type: "function", Function: chat.FunctionCall{Name: name, Arguments: args}}
	if n := len(msgs); n > 0 && msgs[n-1].Role == "assistant" {
		msgs[n-1].ToolCalls = append(msgs[n-1].ToolCalls, tc)
		return msgs
	}
	return append(msgs, chat.Message{Role: "assistant", ToolCalls: []chat.ToolCall{tc}})
}

// appendResponsesItem adds one input item.
func appendResponsesItem(msgs []chat.Message, it responsesItem) ([]chat.Message, error) {
	switch it.Type {
	case "message", "":
		m, err := responsesMessage(it)
		if err != nil {
			return nil, err
		}
		return append(msgs, m), nil
	case "function_call", "custom_tool_call":
		args := it.argumentText()
		if it.Type == "custom_tool_call" {
			args = customToolArguments(it.Input)
		}
		return appendToolCall(msgs, it.CallID, flatToolName(it.Namespace, it.Name), args), nil
	case "tool_search_call":
		if it.CallID == "" {
			return msgs, nil // the other provider ran the search itself
		}
		return appendToolCall(msgs, it.CallID, toolSearchName, it.argumentText()), nil
	case "tool_search_output":
		if it.CallID == "" {
			return msgs, nil
		}
		return append(msgs, chat.Message{Role: "tool", ToolCallID: it.CallID, Content: foundTools(it.Tools)}), nil
	case "function_call_output", "custom_tool_call_output":
		return appendToolOutput(msgs, it)
	case "agent_message":
		m, err := agentMessage(it)
		if err != nil {
			return nil, err
		}
		return append(msgs, m), nil
	case "reasoning":
		return msgs, nil
	}
	return nil, fmt.Errorf("item type %q is not supported", it.Type)
}

func responsesMessage(it responsesItem) (chat.Message, error) {
	role := it.Role
	switch role {
	case "developer":
		role = "system"
	case "system", "user", "assistant":
	default:
		return chat.Message{}, fmt.Errorf("message role %q is not supported", it.Role)
	}
	parts, err := responsesParts(it.Content)
	if err != nil {
		return chat.Message{}, err
	}
	var blocks []chat.ContentBlock
	for _, p := range parts {
		switch p.Type {
		case "input_text", "output_text", "text", "refusal":
			blocks = append(blocks, chat.TextBlock(p.Text))
		case "input_image":
			if !strings.HasPrefix(p.ImageURL, "data:") {
				return chat.Message{}, fmt.Errorf("input_image must be a data: URL; the daemon fetches nothing")
			}
			blocks = append(blocks, chat.ImageBlock(p.ImageURL))
		default:
			return chat.Message{}, fmt.Errorf("content part type %q is not supported", p.Type)
		}
	}
	m := userMessage(blocks)
	m.Role = role
	return m, nil
}

// responsesDialect is the Responses wire format, for one request.
type responsesDialect struct {
	s     *Server
	tools *responsesTools
}

func (d *responsesDialect) decode(w http.ResponseWriter, body []byte) (chat.ChatRequest, bool) {
	req, tools, err := responsesChatRequest(body)
	if err != nil {
		d.errorReply(w, http.StatusBadRequest, requestErrorCode(err), err.Error())
		return req, false
	}
	logIgnoredFields(d.s.logger, "responses", body, responsesKnownFields)
	d.tools = tools
	logDroppedTools(d.s.logger, "responses", tools.dropped)
	return req, true
}

func (*responsesDialect) errorReply(w http.ResponseWriter, status int, code, msg string) {
	respondError(w, status, code, msg)
}

// responsesIDs are the ids one reply uses, in its stream and its final
// response alike.
type responsesIDs struct {
	resp, msg string
	created   int64
}

func newResponsesIDs() responsesIDs {
	now := time.Now()
	return responsesIDs{resp: fmt.Sprintf("resp_vornik_%d", now.UnixNano()), msg: fmt.Sprintf("msg_vornik_%d", now.UnixNano()), created: now.Unix()}
}

func functionCallItemID(tc chat.ToolCall) string { return "fc_" + tc.ID }

func responsesMessageItem(id, text, status string) map[string]any {
	content := []any{}
	if status != "in_progress" {
		content = append(content, outputTextPart(text))
	}
	return map[string]any{"type": "message", "id": id, "status": status, "role": "assistant", "content": content}
}

func outputTextPart(text string) map[string]any {
	return map[string]any{"type": "output_text", "text": text, "annotations": []any{}}
}

// finishedItemStatus: a call in a reply cut off at the output limit is not a
// finished one; its arguments may be cut (GitHub #1269).
func finishedItemStatus(finish string) string {
	if finish == "length" {
		return "incomplete"
	}
	return "completed"
}

// responsesObject is a response: status in_progress with no output while it
// streams, or the finished reply.
func responsesObject(ids responsesIDs, model, status string, output []any) map[string]any {
	return map[string]any{"id": ids.resp, "object": "response", "created_at": ids.created, "status": status,
		"model": model, "output": output}
}

// finishedResponse is the whole reply: its message (when it has text), its
// function calls, the status and the usage.
func finishedResponse(ids responsesIDs, tools *responsesTools, model, text string, resp *chat.ChatResponse, finish string) map[string]any {
	output := []any{}
	if text != "" {
		output = append(output, responsesMessageItem(ids.msg, text, finishedItemStatus(finish)))
	}
	for _, tc := range respMessage(resp).ToolCalls {
		output = append(output, tools.callItem(tc, true, finishedItemStatus(finish)))
	}
	body := responsesObject(ids, model, "completed", output)
	if finish == "length" {
		body["status"] = "incomplete"
		body["incomplete_details"] = map[string]any{"reason": "max_output_tokens"}
	}
	body["usage"] = map[string]any{"input_tokens": resp.InputTokens(), "output_tokens": resp.Usage.CompletionTokens,
		"input_tokens_details": map[string]int{"cached_tokens": resp.Usage.CacheReadTokens},
		"total_tokens":         resp.Usage.TotalTokens}
	return body
}

func (d *responsesDialect) bufferedBody(resp *chat.ChatResponse, mark *aiGenerated) any {
	body := finishedResponse(newResponsesIDs(), d.tools, resp.Model, respMessage(resp).Content, resp, respFinish(resp))
	if why := missesSchema(d.tools.answer, resp, respMessage(resp).Content, respFinish(resp)); why != "" {
		body["status"], body["error"] = "failed", map[string]any{"code": schemaMissedCode, "message": why}
	}
	if mark != nil {
		body["ai_generated"] = *mark
	}
	return body
}

func (d *responsesDialect) newStream() streamEncoder {
	return &responsesStream{ids: newResponsesIDs(), tools: d.tools}
}

// responsesStream frames Responses stream events (§9.5).
type responsesStream struct {
	ids      responsesIDs
	tools    *responsesTools
	seq      int
	textOpen bool
	sent     strings.Builder // the text streamed so far
	items    int             // output items opened so far
}

func (rs *responsesStream) emit(st *sseStream, name string, ev map[string]any) {
	ev["type"] = name
	ev["sequence_number"] = rs.seq
	rs.seq++
	st.event(name, ev)
}

func (rs *responsesStream) open(st *sseStream) {
	rs.emit(st, "response.created", map[string]any{"response": responsesObject(rs.ids, st.model, "in_progress", []any{})})
	rs.emit(st, "response.in_progress", map[string]any{"response": responsesObject(rs.ids, st.model, "in_progress", []any{})})
}

func (rs *responsesStream) text(st *sseStream, delta string) {
	if !rs.textOpen {
		rs.textOpen = true
		rs.emit(st, "response.output_item.added", map[string]any{"output_index": rs.items,
			"item": responsesMessageItem(rs.ids.msg, "", "in_progress")})
		rs.emit(st, "response.content_part.added", map[string]any{"item_id": rs.ids.msg, "output_index": rs.items,
			"content_index": 0, "part": outputTextPart("")})
		rs.items++
	}
	rs.sent.WriteString(delta)
	rs.emit(st, "response.output_text.delta", map[string]any{"item_id": rs.ids.msg, "output_index": rs.items - 1,
		"content_index": 0, "delta": delta})
}

// closeText ends the open message item, if any, with status: "completed" when
// the reply finished, "incomplete" when the stream was cut (GitHub #1023, as
// the Anthropic stream closes its block before its error).
func (rs *responsesStream) closeText(st *sseStream, status string) {
	if !rs.textOpen {
		return
	}
	rs.textOpen = false
	i, text := rs.items-1, rs.sent.String()
	rs.emit(st, "response.output_text.done", map[string]any{"item_id": rs.ids.msg, "output_index": i, "content_index": 0, "text": text})
	rs.emit(st, "response.content_part.done", map[string]any{"item_id": rs.ids.msg, "output_index": i, "content_index": 0,
		"part": outputTextPart(text)})
	rs.emit(st, "response.output_item.done", map[string]any{"output_index": i, "item": responsesMessageItem(rs.ids.msg, text, status)})
}

func (rs *responsesStream) finish(st *sseStream, resp *chat.ChatResponse, finish string, mark *aiGenerated) {
	if why := missesSchema(rs.tools.answer, resp, rs.sent.String(), finish); why != "" {
		rs.fail(st, schemaMissedCode, why, mark)
		return
	}
	rs.closeText(st, finishedItemStatus(finish))
	for _, tc := range respMessage(resp).ToolCalls {
		i := rs.items
		rs.items++
		id, done := functionCallItemID(tc), rs.tools.callItem(tc, true, finishedItemStatus(finish))
		event, field := "response.function_call_arguments", "arguments"
		if done["type"] == "custom_tool_call" {
			event, field = "response.custom_tool_call_input", "input"
		}
		rs.emit(st, "response.output_item.added", map[string]any{"output_index": i, "item": rs.tools.callItem(tc, false, "in_progress")})
		if done["type"] != "tool_search_call" { // its arguments are an object, with no text events
			rs.emit(st, event+".delta", map[string]any{"item_id": id, "output_index": i, "delta": done[field]})
			rs.emit(st, event+".done", map[string]any{"item_id": id, "output_index": i, field: done[field]})
		}
		rs.emit(st, "response.output_item.done", map[string]any{"output_index": i, "item": done})
	}
	ev := map[string]any{"response": finishedResponse(rs.ids, rs.tools, st.model, rs.sent.String(), resp, finish)}
	if mark != nil {
		ev["ai_generated"] = *mark
	}
	// OpenAI ends a reply cut off at the output limit with response.incomplete;
	// on response.completed Codex took half an answer for a whole one (#1277).
	rs.emit(st, "response."+finishedItemStatus(finish), ev)
}

func (rs *responsesStream) fail(st *sseStream, code, msg string, mark *aiGenerated) {
	rs.closeText(st, "incomplete")
	failed := responsesObject(rs.ids, st.model, "failed", []any{})
	failed["error"] = map[string]any{"code": code, "message": msg}
	ev := map[string]any{"response": failed}
	if mark != nil {
		ev["ai_generated"] = *mark
	}
	rs.emit(st, "response.failed", ev)
}
