package api

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"vornik.io/vornik/internal/chat"
)

// GitHub #1269: a reply cut off at the output limit reached a Messages client
// as a finished tool call with empty input. Anthropic sends stop_reason
// max_tokens with the incomplete tool_use block ("Stop reasons and fallback",
// read 2026-12-24).
//
// Found at: review of #1266, with captured replies.
func TestMessages1269_ACutOffCallIsNotAFinishedOne(t *testing.T) {
	for _, tc := range []struct{ finish, args, stop, input string }{
		{"length", `{"cmd":"rm -r /tmp/a`, "max_tokens", `{"INVALID_JSON":"{\"cmd\":\"rm -r /tmp/a"}`},
		{"length", `{"cmd":"ls"}`, "max_tokens", `{"cmd":"ls"}`},
		{"length", ``, "max_tokens", `{}`}, // cut before the first argument
		// Not cut off, but not an object either: the tool must not run on {}.
		{"tool_calls", `{"cmd":`, "tool_use", `{"INVALID_JSON":"{\"cmd\":"}`},
		{"tool_calls", `["ls"]`, "tool_use", `{"INVALID_JSON":"[\"ls\"]"}`},
		// No arguments.
		{"tool_calls", ``, "tool_use", `{}`}, {"tool_calls", ` null `, "tool_use", `{}`},
		{"stop", `{"cmd":"ls"}`, "tool_use", `{"cmd":"ls"}`},
	} {
		srv := NewServer(WithChatProvider(&sseStub{model: "m", resp: sseResponse("", tc.finish,
			chat.ToolCall{ID: "call_1", Type: "function", Function: chat.FunctionCall{Name: "Bash", Arguments: tc.args}})}))

		var m struct {
			StopReason string `json:"stop_reason"`
			Content    []struct {
				Type  string
				Input json.RawMessage
			}
		}
		body := postMessages(context.Background(), t, srv, `{"max_tokens":1,"messages":[{"role":"user","content":"x"}]}`).Body.Bytes()
		if err := json.Unmarshal(body, &m); err != nil {
			t.Fatal(err)
		}
		if len(m.Content) != 1 || m.Content[0].Type != "tool_use" || m.StopReason != tc.stop || string(m.Content[0].Input) != tc.input {
			t.Errorf("plain, finish %s, arguments %q: %s, want %s with input %s", tc.finish, tc.args, body, tc.stop, tc.input)
		}

		var input strings.Builder
		var stop any
		for _, e := range sseNamedEvents(t, postMessages(context.Background(), t, srv, messagesStreamBody).Body.String()) {
			d, _ := e.data["delta"].(map[string]any)
			switch e.name {
			case "content_block_delta":
				input.WriteString(d["partial_json"].(string))
			case "message_delta":
				stop = d["stop_reason"]
			}
		}
		if stop != tc.stop || input.String() != tc.input {
			t.Errorf("stream, finish %s, arguments %q: stop_reason %v, input %s; want %s, %s", tc.finish, tc.args, stop, input.String(), tc.stop, tc.input)
		}
	}
}
