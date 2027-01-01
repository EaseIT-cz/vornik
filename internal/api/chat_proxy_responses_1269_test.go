package api

import (
	"context"
	"strings"
	"testing"

	"vornik.io/vornik/internal/chat"
)

// GitHub #1269: in a reply cut off at the output limit, /v1/responses said
// "incomplete" for the response and "completed" for the function call in it, so
// a client could run a call whose arguments were cut.
//
// Found at: review of #1269, by reading.
func TestResponses1269_ACutOffCallIsIncomplete(t *testing.T) {
	for finish, want := range map[string]string{"length": "incomplete", "tool_calls": "completed"} {
		for _, stream := range []string{"false", "true"} {
			srv := NewServer(WithChatProvider(&sseStub{model: "m", resp: sseResponse("", finish,
				chat.ToolCall{ID: "call_1", Type: "function", Function: chat.FunctionCall{Name: "Bash", Arguments: `{"cmd":`}})}))
			body := postResponses(context.Background(), t, srv, `{"input":"x","stream":`+stream+`}`).Body.String()
			item := `"name":"Bash","status":"` + want + `"`
			// The stream names the finished item twice: as it is done, and in the response.
			n := map[string]int{"false": 1, "true": 2}[stream]
			if got := strings.Count(body, item); got != n {
				t.Errorf("finish %s, stream %s: %d items with %s, want %d in\n%s", finish, stream, got, item, n, body)
			}
		}
	}
}
