package api

// GitHub #1351 (found 2026-12-25 at e2e-lane with Codex 0.180.0): the answer
// schema of `codex exec --output-schema` was ignored without a word, images in
// a tool's output never reached the model, and tool_search was dropped while a
// history that held it was refused.

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/mediakind"
)

const codexTextFormat = `"text":{"verbosity":"low","format":{"type":"json_schema","strict":true,"name":"codex_output_schema",` +
	`"schema":{"type":"object","properties":{"answer":{"type":"integer"}},"required":["answer"],"additionalProperties":false}}}`

// openAIUpstream is an OpenAI-compatible server that answers every request
// with reply as streamed text and keeps the last request body.
func openAIUpstream(t *testing.T, reply string) (*chat.Client, *map[string]any) {
	t.Helper()
	got := &map[string]any{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*got = map[string]any{}
		_ = json.NewDecoder(r.Body).Decode(got)
		text, _ := json.Marshal(reply)
		if (*got)["stream"] != true {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":` + string(text) + `},"finish_reason":"stop"}]}`))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(`data: {"choices":[{"delta":{"content":` + string(text) + `}}]}` + "\n\n" +
			`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}` + "\n\ndata: [DONE]\n\n"))
	}))
	t.Cleanup(srv.Close)
	return chat.NewClient(srv.URL, "", "m"), got
}

func lastSSE(t *testing.T, body string) (string, map[string]any) {
	t.Helper()
	events := sseNamedEvents(t, body)
	if len(events) == 0 {
		t.Fatalf("no events in %s", body)
	}
	last := events[len(events)-1]
	resp, _ := last.data["response"].(map[string]any)
	return last.name, resp
}

func TestResponses1351_TheAnswerSchemaReachesTheProvider(t *testing.T) {
	client, got := openAIUpstream(t, `{"answer":5}`)
	s := NewServer(WithChatProvider(client))
	for _, stream := range []string{"true", "false"} {
		rr := postResponses(context.Background(), t, s, `{"model":"m","stream":`+stream+`,"input":"2+3",`+codexTextFormat+`}`)
		if rr.Code != http.StatusOK || strings.Contains(rr.Body.String(), "failed") {
			t.Fatalf("status %d body %s", rr.Code, rr.Body.String())
		}
		sent, _ := json.Marshal((*got)["response_format"])
		if !strings.Contains(string(sent), `"type":"json_schema"`) || !strings.Contains(string(sent), `"name":"codex_output_schema"`) ||
			!strings.Contains(string(sent), `"strict":true`) || !strings.Contains(string(sent), `"required":["answer"]`) {
			t.Errorf("stream %s: response_format sent %s", stream, sent)
		}
	}
	postResponses(context.Background(), t, s, `{"model":"m","input":"2+3","text":{"verbosity":"low","format":{"type":"text"}}}`)
	if (*got)["response_format"] != nil {
		t.Errorf("a text format sent %v", (*got)["response_format"])
	}
}

// Beside tools, an OpenAI-compatible server given response_format may call a
// tool in every turn and never answer (found 2026-12-25: `codex exec
// --output-schema` against a local server made some 300 calls in 3 minutes). So
// the schema goes in the system prompt there, and for a provider without the
// field.
func TestResponses1351_TheSchemaIsAskedForWhereItCannotBeSent(t *testing.T) {
	const tools = `,"tools":[{"type":"function","name":"exec"}]`
	client, got := openAIUpstream(t, `{"answer":5}`)
	rr := postResponses(context.Background(), t, NewServer(WithChatProvider(client)),
		`{"stream":true,"instructions":"Be brief.","input":"2+3",`+codexTextFormat+tools+`}`)
	msgs, _ := (*got)["messages"].([]any)
	first, _ := msgs[0].(map[string]any)
	text, _ := first["content"].(string)
	if rr.Code != http.StatusOK || (*got)["response_format"] != nil || len(msgs) != 2 ||
		!strings.HasPrefix(text, "Be brief.\n\n") || !strings.Contains(text, `"required":["answer"]`) {
		t.Errorf("status %d response_format %v messages %v", rr.Code, (*got)["response_format"], msgs)
	}

	plain := &sseStub{model: "m"}
	native := &featureStub{sseStub: sseStub{model: "m"}}
	for name, c := range map[string]struct {
		p      chat.Provider
		format string
		asked  bool
	}{
		"a provider that says nothing":     {plain, codexTextFormat, true},
		"a provider that takes both":       {native, codexTextFormat, false},
		"json_object, which few providers": {native, `"text":{"format":{"type":"json_object"}}`, true},
	} {
		req, declared, err := responsesChatRequest([]byte(`{"input":"x",` + c.format + tools + `}`))
		if err != nil {
			t.Fatal(err)
		}
		(&responsesDialect{s: NewServer(), tools: declared}).fit(c.p, &req)
		if asked := req.Messages[0].Role == "system"; asked != c.asked || asked == (req.ResponseFormat != nil) {
			t.Errorf("%s: messages %+v format %v", name, req.Messages, req.ResponseFormat)
		}
	}
}

func TestResponses1351_AnAnswerFormatThatCannotBeUsedIsRefused(t *testing.T) {
	post := func(s *Server, format string) (int, string) {
		rr := postResponses(context.Background(), t, s, `{"stream":true,"input":"x","text":{"format":`+format+`}}`)
		return rr.Code, rr.Body.String()
	}
	client, got := openAIUpstream(t, `{}`)
	able := NewServer(WithChatProvider(client))
	for name, format := range map[string]string{
		"unknown type":       `{"type":"grammar"}`,
		"no schema":          `{"type":"json_schema","name":"n"}`,
		"root not object":    `{"type":"json_schema","name":"n","schema":{"type":"array"}}`,
		"not a schema":       `{"type":"json_schema","name":"n","schema":{"type":"object","properties":3}}`,
		"a file reference":   `{"type":"json_schema","name":"n","schema":{"type":"object","properties":{"a":{"$ref":"file:///etc/hostname"}}}}`,
		"a remote reference": `{"type":"json_schema","name":"n","schema":{"type":"object","properties":{"a":{"$ref":"http://127.0.0.1:1/s.json"}}}}`,
	} {
		if code, body := post(able, format); code != http.StatusBadRequest || !strings.Contains(body, "INVALID_ANSWER_FORMAT") {
			t.Errorf("%s: %d %s", name, code, body)
		}
	}
	if len(*got) != 0 {
		t.Errorf("a refused request was sent: %v", *got)
	}
}

// A server may ignore the schema. The client learns it from the response.
func TestResponses1351_AnAnswerThatMissesTheSchemaIsAFailedResponse(t *testing.T) {
	for _, reply := range []string{"The answer is 5.", `{"answer":"five"}`, `{}`} {
		client, _ := openAIUpstream(t, reply)
		s := NewServer(WithChatProvider(client))
		name, resp := lastSSE(t, postResponses(context.Background(), t, s, `{"stream":true,"input":"2+3",`+codexTextFormat+`}`).Body.String())
		e, _ := resp["error"].(map[string]any)
		if name != "response.failed" || e["code"] != "invalid_prompt" || !strings.Contains(e["message"].(string), "JSON schema") {
			t.Errorf("stream, %q: %s %v", reply, name, resp)
		}
		var body map[string]any
		_ = json.Unmarshal(postResponses(context.Background(), t, s, `{"input":"2+3",`+codexTextFormat+`}`).Body.Bytes(), &body)
		if e, _ := body["error"].(map[string]any); body["status"] != "failed" || e["code"] != "invalid_prompt" || body["usage"] == nil {
			t.Errorf("buffered, %q: %v", reply, body)
		}
	}
}

// featureStub is a stub that carries everything, for replies a server here
// does not script.
type featureStub struct {
	sseStub
	msgs  []chat.Message
	tools []chat.Tool
}

func (*featureStub) RequestFeatures(string) chat.RequestFeatures {
	return chat.RequestFeatures{JSONSchema: true, JSONSchemaWithTools: true, Images: true}
}

func (f *featureStub) CompleteWithTools(ctx context.Context, m []chat.Message, tools []chat.Tool) (*chat.ChatResponse, error) {
	f.msgs, f.tools = m, tools
	return f.sseStub.CompleteWithTools(ctx, m, tools)
}

// Only a finished answer is held to the schema: Codex sends the schema with
// every request of a run, also when the model still calls tools.
func TestResponses1351_ACallOrACutOffReplyIsNotHeldToTheSchema(t *testing.T) {
	call := chat.ToolCall{ID: "c", Type: "function", Function: chat.FunctionCall{Name: "exec", Arguments: "{}"}}
	for want, resp := range map[string]*chat.ChatResponse{
		"response.completed":  sseResponse("I look first.", "tool_calls", call),
		"response.incomplete": sseResponse(`{"answer":`, "length"),
	} {
		s := NewServer(WithChatProvider(&featureStub{sseStub: sseStub{model: "m", resp: resp}}))
		if name, _ := lastSSE(t, postResponses(context.Background(), t, s, `{"stream":true,"input":"x",`+codexTextFormat+`}`).Body.String()); name != want {
			t.Errorf("%s, want %s", name, want)
		}
	}
}

var onePNG = append([]byte("\x89PNG\r\n\x1a\n"), 0, 0, 0, 13)

func pngURL(size int) string {
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(append(bytes.Clone(onePNG), make([]byte, size)...))
}

func imageOutput(call, url string) string {
	return `{"type":"function_call","call_id":"` + call + `","name":"view_image","arguments":"{}"},` +
		`{"type":"function_call_output","call_id":"` + call + `","output":[{"type":"input_text","text":"` + call + `.png"},{"type":"input_image","image_url":"` + url + `","detail":"high"}]}`
}

func imagesIn(msgs []chat.Message) (n int) {
	for _, m := range msgs {
		for _, b := range m.Blocks {
			if b.Type == "image_url" {
				n++
			}
		}
	}
	return n
}

func sentMessages(t *testing.T, items string, opts ...ServerOption) []chat.Message {
	t.Helper()
	stub := &featureStub{sseStub: sseStub{model: "sharp", resp: sseResponse("x", "stop")}}
	s := NewServer(append([]ServerOption{WithChatProvider(stub)}, opts...)...)
	if rr := postResponses(context.Background(), t, s, `{"input":[`+items+`]}`); rr.Code != http.StatusOK {
		t.Fatalf("status %d body %s", rr.Code, rr.Body.String())
	}
	return stub.msgs
}

func TestResponses1351_AnImageInAToolsOutputReachesAModelThatSees(t *testing.T) {
	sees := WithModelCapabilities(map[string][]mediakind.Modality{"sharp": {mediakind.ModalityVision}})
	const user = `{"role":"user","content":"look"}`
	parallel := `{"type":"function_call","call_id":"a","name":"v","arguments":"{}"},{"type":"function_call","call_id":"b","name":"v","arguments":"{}"},` +
		`{"type":"function_call_output","call_id":"a","output":[{"type":"input_image","image_url":"` + pngURL(1) + `"}]},` +
		`{"type":"function_call_output","call_id":"b","output":"text"},` + user

	t.Run("after the whole run of tool messages", func(t *testing.T) {
		m := sentMessages(t, user+","+parallel, sees)
		if len(m) != 6 || m[2].Role != "tool" || m[3].Role != "tool" || m[4].Role != "user" || m[5].Content != "look" {
			t.Fatalf("messages %+v", m)
		}
		if len(m[2].Blocks) != 0 || !strings.Contains(m[2].Content, "next user message") {
			t.Errorf("tool message %+v", m[2])
		}
		if b := m[4].Blocks; len(b) != 2 || !strings.Contains(b[0].Text, "tool call a") || b[1].ImageURL.URL != pngURL(1) {
			t.Errorf("image message %+v", b)
		}
	})
	t.Run("a model that does not see gets the marker", func(t *testing.T) {
		m := sentMessages(t, user+","+imageOutput("c", pngURL(1)))
		if len(m) != 3 || m[2].Content != "c.png\n[image omitted]" || len(m[2].Blocks) != 0 {
			t.Errorf("messages %+v", m)
		}
	})
	t.Run("a provider that takes no image gets the marker", func(t *testing.T) {
		stub := &sseStub{model: "gpt-5.5", resp: sseResponse("x", "stop")}
		req, _, err := responsesChatRequest([]byte(`{"input":[` + imageOutput("c", pngURL(1)) + `]}`))
		if err != nil {
			t.Fatal(err)
		}
		d := &responsesDialect{s: NewServer(WithChatProvider(stub))}
		if d.fit(stub, &req); imagesIn(req.Messages) != 0 || req.Messages[1].Content != "c.png\n[image omitted]" {
			t.Errorf("messages %+v", req.Messages)
		}
	})
	t.Run("the marker for what cannot be sent", func(t *testing.T) {
		for name, url := range map[string]string{
			"a URL to fetch": "https://example.com/a.png",
			"not an image":   "data:image/png;base64," + base64.StdEncoding.EncodeToString([]byte("<html>")),
			"not base64":     "data:image/png;base64,%%%",
			"over the limit": pngURL(int(config.DefaultMediaInlineMaxBytes)),
			"no payload":     "data:image/png",
		} {
			if m := sentMessages(t, imageOutput("c", url), sees); imagesIn(m) != 0 || m[1].Content != "c.png\n[image omitted]" {
				t.Errorf("%s: %d messages, tool text %q", name, len(m), m[1].Content)
			}
		}
	})
	t.Run("an output of no call keeps the marker", func(t *testing.T) {
		m := sentMessages(t, `{"type":"function_call_output","name":"hint","output":[{"type":"input_image","image_url":"`+pngURL(1)+`"}]}`, sees)
		if len(m) != 1 || m[0].Content != "[output of hint]\n[image omitted]" {
			t.Errorf("messages %+v", m)
		}
	})
	t.Run("the newest images are kept", func(t *testing.T) {
		var items []string
		for i := 0; i < 25; i++ {
			items = append(items, imageOutput("n"+string(rune('a'+i)), pngURL(1)))
		}
		m := sentMessages(t, strings.Join(items, ","), sees)
		if n := imagesIn(m); n != 20 || !strings.Contains(m[1].Content, "[image omitted]") || m[len(m)-1].Role != "user" {
			t.Errorf("%d images, first output %q", n, m[1].Content)
		}
		big := pngURL(4 << 20)
		if n := imagesIn(sentMessages(t, imageOutput("a", big)+","+imageOutput("b", big)+","+imageOutput("c", big), sees)); n != 2 {
			t.Errorf("%d images of 4 MB, want 2 within 10 MB", n)
		}
	})
}

const codexToolSearch = `{"type":"tool_search","execution":"client","description":"# Tool discovery","parameters":{"type":"object","properties":{"query":{"type":"string"},"limit":{"type":"number"}},"required":["query"],"additionalProperties":false}}`

func TestResponses1351_ToolSearchIsServed(t *testing.T) {
	found := `{"type":"namespace","name":"mcp__crm","description":"CRM","tools":[{"type":"function","name":"create_event","description":"d","strict":false,"defer_loading":true,"parameters":{"type":"object","properties":{}}}]}`
	stub := &featureStub{sseStub: sseStub{model: "m", resp: sseResponse("", "tool_calls",
		chat.ToolCall{ID: "s2", Type: "function", Function: chat.FunctionCall{Name: "tool_search", Arguments: `{"query":"mail","limit":3}`}},
		chat.ToolCall{ID: "e1", Type: "function", Function: chat.FunctionCall{Name: "mcp__crm__create_event", Arguments: `{}`}},
		chat.ToolCall{ID: "s3", Type: "function", Function: chat.FunctionCall{Name: "tool_search", Arguments: `calendar`}})}}
	s := NewServer(WithChatProvider(stub))
	body := `{"tools":[` + codexToolSearch + `],"input":[{"role":"user","content":"x"},` +
		`{"type":"tool_search_call","call_id":"s1","execution":"client","arguments":{"query":"calendar"}},` +
		`{"type":"tool_search_output","call_id":"s1","status":"completed","execution":"client","tools":[` + found + `]},` +
		`{"type":"tool_search_call","call_id":"s0","execution":"client","arguments":{"query":"none"}},` +
		`{"type":"tool_search_output","call_id":"s0","status":"completed","execution":"client","tools":[]}]}`
	rr := postResponses(context.Background(), t, s, body)
	if rr.Code != http.StatusOK {
		t.Fatalf("status %d body %s", rr.Code, rr.Body.String())
	}
	if got := declaredNames(stub.tools); got != "tool_search,mcp__crm__create_event" {
		t.Errorf("tools %s", got)
	}
	m := stub.msgs
	if len(m) != 5 || m[1].ToolCalls[0].Function.Name != "tool_search" || m[1].ToolCalls[0].Function.Arguments != `{"query":"calendar"}` ||
		m[2].Role != "tool" || m[2].ToolCallID != "s1" || !strings.Contains(m[2].Content, "mcp__crm__create_event") || !strings.Contains(m[4].Content, "No tool") {
		t.Errorf("messages %+v", m)
	}
	var out struct{ Output []map[string]any }
	_ = json.Unmarshal(rr.Body.Bytes(), &out)
	if len(out.Output) != 3 {
		t.Fatalf("output %v", out.Output)
	}
	args, _ := out.Output[0]["arguments"].(map[string]any)
	if i := out.Output[0]; i["type"] != "tool_search_call" || i["execution"] != "client" || i["call_id"] != "s2" || args["query"] != "mail" || args["limit"] != 3.0 {
		t.Errorf("search call %v", i)
	}
	if i := out.Output[1]; i["name"] != "create_event" || i["namespace"] != "mcp__crm" {
		t.Errorf("found tool's call %v", i)
	}
	if args, _ := out.Output[2]["arguments"].(map[string]any); args["query"] != "calendar" {
		t.Errorf("unreadable arguments %v", out.Output[2])
	}

	stream := strings.Replace(body, `{"tools"`, `{"stream":true,"tools"`, 1)
	text := postResponses(context.Background(), t, s, stream).Body.String()
	var names []string
	for _, e := range sseNamedEvents(t, text) {
		if item, ok := e.data["item"].(map[string]any); ok && item["type"] == "tool_search_call" {
			if _, isObject := item["arguments"].(map[string]any); !isObject {
				t.Errorf("%s arguments %v", e.name, item["arguments"])
			}
			names = append(names, e.name)
		}
	}
	if strings.Join(names, ",") != "response.output_item.added,response.output_item.done,response.output_item.added,response.output_item.done" ||
		strings.Count(text, "event: response.function_call_arguments.done") != 1 {
		t.Errorf("events %v in %s", names, text)
	}
}

func TestResponses1351_SearchArgumentsAreAlwaysReadableByCodex(t *testing.T) {
	for args, want := range map[string]string{
		`{"query":"a","limit":3}`:             `{"limit":3,"query":"a"}`,
		`{"query":"a","limit":2.5,"extra":1}`: `{"query":"a"}`,
		`{"query":"a","limit":1e300}`:         `{"query":"a"}`,
		`{"query":["a"]}`:                     `{"query":"{\"query\":[\"a\"]}"}`,
		`{"paths":["a"]}`:                     `{"query":"{\"paths\":[\"a\"]}"}`,
		`calendar`:                            `{"query":"calendar"}`,
	} {
		if got, _ := json.Marshal(toolSearchArguments(args)); string(got) != want {
			t.Errorf("%s: %s, want %s", args, got, want)
		}
	}
}

// A search another provider ran itself has no call id: no message, but the
// tools it loaded stay callable.
func TestResponses1351_AServersToolSearchIsNotRefused(t *testing.T) {
	req, tools, err := responsesChatRequest([]byte(`{"tools":[{"type":"tool_search","execution":"server"}],"input":[{"role":"user","content":"x"},` +
		`{"type":"tool_search_call","call_id":null,"execution":"server","arguments":{"paths":["crm"]}},` +
		`{"type":"tool_search_output","call_id":null,"execution":"server","status":"completed","tools":[{"type":"function","name":"f"}]}]}`))
	if err != nil || len(req.Messages) != 1 || declaredNames(req.Tools) != "f" || strings.Join(tools.dropped, ",") != "tool_search" {
		t.Errorf("err %v messages %+v tools %s dropped %v", err, req.Messages, declaredNames(req.Tools), tools.dropped)
	}
}

// A model that was only asked for the schema may write a remark first (found
// 2026-12-25 with the model name gpt-6-luna). It is asked once more, without
// tools and with the schema as a field, and the client sees only that answer.
func TestResponses1351_AnAnswerThatMissesTheSchemaIsAskedForOnceMore(t *testing.T) {
	for _, fixed := range []bool{true, false} {
		var bodies []map[string]any
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var b map[string]any
			_ = json.NewDecoder(r.Body).Decode(&b)
			bodies = append(bodies, b)
			text := `The number is 5.\n\n{\"answer\":5}`
			if fixed && b["response_format"] != nil {
				text = `{\"answer\":5}`
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte(`data: {"choices":[{"delta":{"content":"` + text + `"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":2,"total_tokens":12}}` + "\n\ndata: [DONE]\n\n"))
		}))
		body := postResponses(context.Background(), t, NewServer(WithChatProvider(chat.NewClient(srv.URL, "", "m"))),
			`{"stream":true,"input":"2+3",`+codexTextFormat+`,"tools":[{"type":"function","name":"exec"}]}`).Body.String()
		srv.Close()
		if len(bodies) != 2 || bodies[0]["tools"] == nil || bodies[1]["tools"] != nil || bodies[1]["response_format"] == nil {
			t.Fatalf("fixed %v: requests %v", fixed, bodies)
		}
		name, resp := lastSSE(t, body)
		if !fixed {
			if name != "response.failed" {
				t.Errorf("a second miss ends as %s", name)
			}
			continue
		}
		usage, _ := resp["usage"].(map[string]any)
		if name != "response.completed" || strings.Contains(body, "The number") || usage["input_tokens"] != 20.0 || usage["output_tokens"] != 4.0 {
			t.Errorf("%s usage %v in %s", name, usage, body)
		}
	}
}
