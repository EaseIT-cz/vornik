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
	s.serveChatDialect(w, r, responsesDialect{s})
}

type responsesRequest struct {
	Model        string          `json:"model"`
	Instructions string          `json:"instructions"`
	Input        json.RawMessage `json:"input"`
	Tools        []struct {
		Type        string          `json:"type"`
		Name        string          `json:"name"`
		Description string          `json:"description"`
		Parameters  json.RawMessage `json:"parameters"`
	} `json:"tools"`
	Reasoning *struct {
		Effort string `json:"effort"`
	} `json:"reasoning"`
	MaxOutputTokens    int      `json:"max_output_tokens"`
	Temperature        *float64 `json:"temperature"`
	Stream             bool     `json:"stream"`
	PreviousResponseID string   `json:"previous_response_id"`
}

var responsesKnownFields = map[string]bool{"model": true, "instructions": true, "input": true, "tools": true,
	"reasoning": true, "max_output_tokens": true, "temperature": true, "stream": true}

type responsesItem struct {
	Type      string          `json:"type"`
	Role      string          `json:"role"`
	Content   json.RawMessage `json:"content"`
	CallID    string          `json:"call_id"`
	Name      string          `json:"name"`
	Arguments string          `json:"arguments"`
	Output    json.RawMessage `json:"output"`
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

// responsesChatRequest translates a Responses request (§9.4).
func responsesChatRequest(body []byte) (chat.ChatRequest, error) {
	var in responsesRequest
	var out chat.ChatRequest
	if err := json.Unmarshal(body, &in); err != nil {
		return out, refuse("INVALID_JSON", "request body is not valid JSON: %v", err)
	}
	if in.PreviousResponseID != "" {
		return out, refuse("STATELESS", "previous_response_id is not supported: Vornik stores no responses, send the whole input")
	}
	out.Model, out.MaxTokens, out.Stream = in.Model, in.MaxOutputTokens, in.Stream
	out.Temperature = in.Temperature
	if in.Reasoning != nil {
		out.ReasoningEffort = in.Reasoning.Effort
	}
	for _, t := range in.Tools {
		// A tool Vornik cannot serve (Codex's "namespace" sub-agent tools, a
		// hosted web_search) is dropped, never a refusal: Codex sends them by
		// default (found at e2e-lane 2026-12-02, design §9.4). decode logs them.
		if !responsesServesTool(t.Type) {
			continue
		}
		out.Tools = append(out.Tools, chat.Tool{Type: "function",
			Function: chat.ToolFunction{Name: t.Name, Description: t.Description, Parameters: t.Parameters}})
	}
	if in.Instructions != "" {
		out.Messages = append(out.Messages, chat.Message{Role: "system", Content: in.Instructions})
	}
	items, err := responsesItems(in.Input)
	if err != nil {
		return out, refuse("INVALID_INPUT", "input is neither a string nor a list of items: %v", err)
	}
	for i, it := range items {
		if out.Messages, err = appendResponsesItem(out.Messages, it); err != nil {
			return out, refuse("UNSUPPORTED_INPUT", "input[%d]: %v", i, err)
		}
	}
	if len(items) == 0 {
		return out, refuse("EMPTY_INPUT", "input must be a non-empty string or list")
	}
	return out, nil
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

// appendResponsesItem adds one input item. A function call joins the
// assistant message before it, so parallel calls share one message and roles
// keep alternating.
func appendResponsesItem(msgs []chat.Message, it responsesItem) ([]chat.Message, error) {
	switch it.Type {
	case "message", "":
		m, err := responsesMessage(it)
		if err != nil {
			return nil, err
		}
		return append(msgs, m), nil
	case "function_call":
		tc := chat.ToolCall{ID: it.CallID, Type: "function", Function: chat.FunctionCall{Name: it.Name, Arguments: it.Arguments}}
		if n := len(msgs); n > 0 && msgs[n-1].Role == "assistant" {
			msgs[n-1].ToolCalls = append(msgs[n-1].ToolCalls, tc)
			return msgs, nil
		}
		return append(msgs, chat.Message{Role: "assistant", ToolCalls: []chat.ToolCall{tc}}), nil
	case "function_call_output":
		parts, err := responsesParts(it.Output)
		if err != nil {
			return nil, fmt.Errorf("function_call_output: %w", err)
		}
		texts := make([]string, 0, len(parts))
		for _, p := range parts {
			texts = append(texts, p.Text)
		}
		return append(msgs, chat.Message{Role: "tool", ToolCallID: it.CallID, Content: strings.Join(texts, "\n")}), nil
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

// responsesServesTool reports whether a Responses tool type is served: only
// function tools.
func responsesServesTool(typ string) bool { return typ == "function" }

// responsesDialect is the Responses wire format.
type responsesDialect struct{ s *Server }

func (d responsesDialect) decode(w http.ResponseWriter, body []byte) (chat.ChatRequest, bool) {
	req, err := responsesChatRequest(body)
	if err != nil {
		code := "INVALID_REQUEST"
		if re, ok := err.(*requestError); ok {
			code = re.code
		}
		d.errorReply(w, http.StatusBadRequest, code, err.Error())
		return req, false
	}
	logIgnoredFields(d.s.logger, "responses", body, responsesKnownFields)
	logDroppedTools(d.s.logger, "responses", droppedToolTypes(body, responsesServesTool))
	return req, true
}

func (responsesDialect) errorReply(w http.ResponseWriter, status int, code, msg string) {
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

func functionCallItem(tc chat.ToolCall, args, status string) map[string]any {
	return map[string]any{"type": "function_call", "id": functionCallItemID(tc), "call_id": tc.ID,
		"name": tc.Function.Name, "arguments": args, "status": status}
}

// responsesObject is a response: status in_progress with no output while it
// streams, or the finished reply.
func responsesObject(ids responsesIDs, model, status string, output []any) map[string]any {
	return map[string]any{"id": ids.resp, "object": "response", "created_at": ids.created, "status": status,
		"model": model, "output": output}
}

// finishedResponse is the whole reply: its message (when it has text), its
// function calls, the status and the usage.
func finishedResponse(ids responsesIDs, model, text string, resp *chat.ChatResponse, finish string) map[string]any {
	output := []any{}
	if text != "" {
		output = append(output, responsesMessageItem(ids.msg, text, "completed"))
	}
	for _, tc := range respMessage(resp).ToolCalls {
		output = append(output, functionCallItem(tc, tc.Function.Arguments, "completed"))
	}
	body := responsesObject(ids, model, "completed", output)
	if finish == "length" {
		body["status"] = "incomplete"
		body["incomplete_details"] = map[string]any{"reason": "max_output_tokens"}
	}
	body["usage"] = map[string]int{"input_tokens": resp.Usage.PromptTokens, "output_tokens": resp.Usage.CompletionTokens,
		"total_tokens": resp.Usage.TotalTokens}
	return body
}

func (responsesDialect) bufferedBody(resp *chat.ChatResponse, mark *aiGenerated) any {
	body := finishedResponse(newResponsesIDs(), resp.Model, respMessage(resp).Content, resp, respFinish(resp))
	if mark != nil {
		body["ai_generated"] = *mark
	}
	return body
}

func (responsesDialect) newStream() streamEncoder { return &responsesStream{ids: newResponsesIDs()} }

// responsesStream frames Responses stream events (§9.5).
type responsesStream struct {
	ids      responsesIDs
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
	rs.closeText(st, "completed")
	for _, tc := range respMessage(resp).ToolCalls {
		i := rs.items
		rs.items++
		id := functionCallItemID(tc)
		rs.emit(st, "response.output_item.added", map[string]any{"output_index": i, "item": functionCallItem(tc, "", "in_progress")})
		rs.emit(st, "response.function_call_arguments.delta", map[string]any{"item_id": id, "output_index": i, "delta": tc.Function.Arguments})
		rs.emit(st, "response.function_call_arguments.done", map[string]any{"item_id": id, "output_index": i, "arguments": tc.Function.Arguments})
		rs.emit(st, "response.output_item.done", map[string]any{"output_index": i, "item": functionCallItem(tc, tc.Function.Arguments, "completed")})
	}
	ev := map[string]any{"response": finishedResponse(rs.ids, st.model, rs.sent.String(), resp, finish)}
	if mark != nil {
		ev["ai_generated"] = *mark
	}
	rs.emit(st, "response.completed", ev)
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
