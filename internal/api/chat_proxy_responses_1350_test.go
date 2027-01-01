package api

// GitHub #1350 (found 2026-12-25 at e2e-lane: Codex 0.180.0 with a model name
// it knows was refused UNSUPPORTED_INPUT for its first input item). For those
// models Codex declares all its tools in an additional_tools item, in
// namespaces, its shell among them as a custom (free text) tool.
// testdata/codex_0180_known_model_1350.json is the second request of a real
// session, with its texts and ids shortened.

import (
	"context"
	"net/http"
	"os"
	"strings"
	"testing"

	"vornik.io/vornik/internal/chat"
)

func codexKnownModelRequest(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("testdata/codex_0180_known_model_1350.json")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func declaredNames(tools []chat.Tool) string {
	names := make([]string, 0, len(tools))
	for _, t := range tools {
		names = append(names, t.Function.Name)
	}
	return strings.Join(names, ",")
}

func TestResponses1350_CodexsRecordedRequestReachesTheModel(t *testing.T) {
	req, tools, err := responsesChatRequest([]byte(codexKnownModelRequest(t)))
	if err != nil {
		t.Fatal(err)
	}
	if got := declaredNames(req.Tools); got != "exec,wait,clock__sleep,collaboration__spawn_agent,collaboration__wait_agent" || len(tools.dropped) != 0 {
		t.Fatalf("tools %s, dropped %v", got, tools.dropped)
	}
	exec, spawn := req.Tools[0].Function, req.Tools[3].Function
	if !strings.Contains(exec.Description, "lark grammar") || !strings.Contains(exec.Description, "PRAGMA_LINE") || !strings.Contains(string(exec.Parameters), `"required":["input"]`) {
		t.Errorf("exec %s %s", exec.Description, exec.Parameters)
	}
	if !strings.HasPrefix(spawn.Description, "Tools for spawning and managing sub-agents.\n") || strings.Contains(string(spawn.Parameters), "encrypted") {
		t.Errorf("spawn_agent %s %s", spawn.Description, spawn.Parameters)
	}
	call, out := req.Messages[len(req.Messages)-2], req.Messages[len(req.Messages)-1]
	if call.Role != "assistant" || len(call.ToolCalls) != 1 || call.ToolCalls[0].Function.Name != "exec" ||
		!strings.HasPrefix(call.ToolCalls[0].Function.Arguments, `{"input":"const r = await`) {
		t.Errorf("call %+v", call)
	}
	if out.Role != "tool" || out.ToolCallID != "c1" || !strings.Contains(out.Content, "hello-from-codex") {
		t.Errorf("output %+v", out)
	}
}

// Every call goes back under the name and the type Codex declared, or Codex
// cannot run it.
func TestResponses1350_CallsGoBackAsCodexDeclaredThem(t *testing.T) {
	call := func(id, name, args string) chat.ToolCall {
		return chat.ToolCall{ID: id, Type: "function", Function: chat.FunctionCall{Name: name, Arguments: args}}
	}
	stub := &sseStub{model: "m", resp: sseResponse("", "tool_calls",
		call("a", "exec", `{"input":"text(\"hi\")"}`), call("b", "collaboration__spawn_agent", `{"message":"go"}`),
		call("c", "exec", `text(1)`), call("d", "wait", `{}`))}
	s := NewServer(WithChatProvider(stub))
	rr := postResponses(context.Background(), t, s, codexKnownModelRequest(t))
	if rr.Code != http.StatusOK {
		t.Fatalf("status %d body %s", rr.Code, rr.Body.String())
	}
	var items []map[string]any
	names := []string{}
	for _, e := range sseNamedEvents(t, rr.Body.String()) {
		names = append(names, e.name)
		if e.name == "response.output_item.done" {
			items = append(items, e.data["item"].(map[string]any))
		}
	}
	if len(items) != 4 {
		t.Fatalf("items %v", items)
	}
	if i := items[0]; i["type"] != "custom_tool_call" || i["name"] != "exec" || i["namespace"] != "functions" || i["input"] != `text("hi")` || i["arguments"] != nil {
		t.Errorf("custom call %v", i)
	}
	plain, isList := items[1]["encrypted_function_args"].([]any)
	if i := items[1]; i["type"] != "function_call" || i["name"] != "spawn_agent" || i["namespace"] != "collaboration" ||
		i["arguments"] != `{"message":"go"}` || !isList || len(plain) != 0 {
		t.Errorf("namespaced call %v", i)
	}
	if items[2]["input"] != "text(1)" {
		t.Errorf("text a model wrote without the wrapper %v", items[2])
	}
	if i := items[3]; i["type"] != "function_call" || i["name"] != "wait" || i["arguments"] != "{}" {
		t.Errorf("function call %v", i)
	}
	all := strings.Join(names, ",")
	if !strings.Contains(all, "response.output_item.added,response.custom_tool_call_input.delta,response.custom_tool_call_input.done,response.output_item.done") {
		t.Errorf("events %s", all)
	}

	buffered := strings.Replace(codexKnownModelRequest(t), `"stream": true`, `"stream": false`, 1)
	if body := postResponses(context.Background(), t, s, buffered).Body.String(); !strings.Contains(body, `"type":"custom_tool_call"`) || !strings.Contains(body, `"namespace":"collaboration"`) {
		t.Errorf("buffered %s", body)
	}
}

func TestResponses1350_InputItems(t *testing.T) {
	last := func(t *testing.T, items string) []chat.Message {
		t.Helper()
		req, _, err := responsesChatRequest([]byte(`{"input":[` + items + `]}`))
		if err != nil {
			t.Fatal(err)
		}
		return req.Messages
	}
	const user, exec1 = `{"role":"user","content":"x"}`, `{"type":"custom_tool_call","call_id":"c","name":"exec","input":"1"}`

	t.Run("a second output of one call joins the first", func(t *testing.T) {
		m := last(t, user+","+exec1+`,{"type":"custom_tool_call_output","call_id":"c","output":"note"},{"type":"custom_tool_call_output","call_id":"c","output":"end"}`)
		if len(m) != 3 || m[2].Content != "note\nend" {
			t.Errorf("messages %+v", m)
		}
	})
	t.Run("also after a message of the user", func(t *testing.T) {
		m := last(t, exec1+`,{"type":"custom_tool_call_output","call_id":"c","output":"note"},`+user+`,{"type":"custom_tool_call_output","call_id":"c","output":"end"}`)
		if len(m) != 3 || m[1].Content != "note\nend" {
			t.Errorf("messages %+v", m)
		}
	})
	t.Run("a call id used again in a later turn is another call", func(t *testing.T) {
		out := `,{"type":"custom_tool_call_output","call_id":"c","output":"o"},`
		m := last(t, exec1+out+user+","+exec1+out+user)
		if len(m) != 6 || m[4].Role != "tool" || m[4].Content != "o" {
			t.Errorf("messages %+v", m)
		}
	})
	t.Run("media in an output is named", func(t *testing.T) {
		m := last(t, exec1+`,{"type":"custom_tool_call_output","call_id":"c","output":[{"type":"input_text","text":"a"},{"type":"input_image","image_url":"data:image/png;base64,AA"}]}`)
		m = placeToolImages(m, false) // a model that sees gets it: GitHub #1351
		if m[1].Content != "a\n[image omitted]" {
			t.Errorf("messages %+v", m)
		}
	})
	t.Run("an agent message and an output of no call are the user's", func(t *testing.T) {
		m := last(t, `{"type":"agent_message","author":"/root/a","recipient":"/root","content":[{"type":"input_text","text":"done"}]},`+
			`{"type":"function_call_output","name":"thread_hint","namespace":"agent","output":"h"}`)
		if len(m) != 2 || m[0].Role != "user" || m[0].Content != "[message from agent /root/a to agent /root]\ndone" ||
			m[1].Role != "user" || m[1].Content != "[output of agent__thread_hint]\nh" {
			t.Errorf("messages %+v", m)
		}
	})
	t.Run("a later declaration replaces the tool", func(t *testing.T) {
		decl := func(about string) string {
			return `{"type":"additional_tools","role":"developer","tools":[{"type":"namespace","name":"n","tools":[{"type":"function","name":"f","description":"` + about + `"}]}]}`
		}
		req, _, err := responsesChatRequest([]byte(`{"input":[` + decl("old") + "," + user + "," + decl("new") + `]}`))
		if err != nil || len(req.Tools) != 1 || req.Tools[0].Function.Description != "new" {
			t.Errorf("tools %+v err %v", req.Tools, err)
		}
	})
}

// What Vornik cannot read or would lose is still refused by name.
func TestResponses1350_AnItemThatChangesTheMeaningIsRefused(t *testing.T) {
	s := NewServer(WithChatProvider(&sseStub{model: "m", resp: sseResponse("x", "stop")}))
	for name, item := range map[string]string{
		"future_item":          `{"type":"future_item"}`,
		"compaction":           `{"type":"compaction","encrypted_content":"z"}`,
		"encrypted_content":    `{"type":"agent_message","author":"a","recipient":"b","content":[{"type":"encrypted_content","encrypted_content":"z"}]}`,
		"neither a call_id":    `{"type":"function_call_output","output":"x"}`,
		"input_audio":          `{"role":"user","content":[{"type":"input_audio","audio_url":"data:audio/wav;base64,AA"}]}`,
		"is inside namespace":  `{"type":"additional_tools","tools":[{"type":"namespace","name":"a","tools":[{"type":"namespace","name":"b"}]}]}`,
		"have the same name":   `{"type":"additional_tools","tools":[{"type":"function","name":"a__b"},{"type":"namespace","name":"a","tools":[{"type":"function","name":"b"}]}]}`,
		"has no name":          `{"type":"additional_tools","tools":[{"type":"function"}]}`,
		"must be a non-empty ": `{"type":"additional_tools","tools":[]}`,
	} {
		t.Run(name, func(t *testing.T) {
			rr := postResponses(context.Background(), t, s, `{"input":[`+item+`]}`)
			if rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), name) {
				t.Errorf("status %d body %s", rr.Code, rr.Body.String())
			}
		})
	}
}

func TestResponses1350_ALongToolNameStaysWithinTheProvidersLimit(t *testing.T) {
	a, b := flatToolName("mcp__a_long_server_name_for_a_connector", "a_tool_with_quite_a_long_name_one"), flatToolName("mcp__a_long_server_name_for_a_connector", "a_tool_with_quite_a_long_name_two")
	if len(a) != maxToolName || a == b || flatToolName("functions", "exec") != "exec" {
		t.Errorf("%s %s", a, b)
	}
}
