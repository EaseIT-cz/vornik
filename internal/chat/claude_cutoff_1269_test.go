package chat

import (
	"strings"
	"testing"

	bedrocktypes "github.com/aws/aws-sdk-go-v2/service/bedrockruntime/types"
)

// GitHub #1269. An answer call cut off before its first argument has the
// arguments {}, which is valid JSON, so the cut-off was reported as a finished
// answer.
//
// Found at: review of #1266, with captured replies.
func TestUnwrap1269_AnEmptyAnswerAtTheCapIsCutOff(t *testing.T) {
	for _, tc := range []struct {
		calls         []string
		finish        string
		want, wantFin string
	}{
		{[]string{"{}"}, "length", "{}", "length"},
		{[]string{""}, "length", "{}", "length"},
		{[]string{" { } "}, "length", " { } ", "length"},
		{[]string{`{"a":1}`, "{}"}, "length", `{"a":1}`, "stop"},
		{[]string{`{"a":1}`}, "length", `{"a":1}`, "stop"},
		{[]string{"{}"}, "tool_calls", "{}", "stop"}, // a schema may allow it
	} {
		resp := sseCalls1269(tc.finish, tc.calls...)
		unwrapAnswerCall(resp, "answer")
		if c := resp.Choices[0]; c.Message.Content != tc.want || c.FinishReason != tc.wantFin {
			t.Errorf("%q with %s: %q with %s, want %q with %s", tc.calls, tc.finish, c.Message.Content, c.FinishReason, tc.want, tc.wantFin)
		}
	}
}

func sseCalls1269(finish string, calls ...string) *ChatResponse {
	resp := &ChatResponse{}
	resp.Choices = append(resp.Choices, struct {
		Index        int     `json:"index"`
		Message      Message `json:"message"`
		FinishReason string  `json:"finish_reason"`
	}{FinishReason: finish})
	for _, args := range calls {
		resp.Choices[0].Message.ToolCalls = append(resp.Choices[0].Message.ToolCalls, ToolCall{Function: FunctionCall{Name: "answer", Arguments: args}})
	}
	return resp
}

// A full context window truncates the reply just as max_tokens does
// (Anthropic, "Stop reasons and fallback", read 2026-12-24). It was reported
// as "stop", or "tool_calls" with a call.
func TestClaude1269_AFullContextWindowIsACutOff(t *testing.T) {
	for name, block := range map[string]string{
		"text": `{"type":"text","text":"Half an ans"}`,
		"call": `{"type":"tool_use","id":"t","name":"file_write","input":{}}`,
	} {
		resp, err := parseClaudeMessagesSSE(strings.NewReader(
			"event: content_block_start\n"+`data: {"type":"content_block_start","index":0,"content_block":`+block+"}\n\n"+
				"event: content_block_stop\n"+`data: {"type":"content_block_stop","index":0}`+"\n\n"+
				"event: message_delta\n"+`data: {"type":"message_delta","delta":{"stop_reason":"model_context_window_exceeded"}}`+"\n\n"), nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := resp.Choices[0].FinishReason; got != "length" {
			t.Errorf("%s: finish reason %q, want length", name, got)
		}
	}
	if got := bedrockStopReasonToOpenAI(bedrocktypes.StopReasonModelContextWindowExceeded); got != "length" {
		t.Errorf("Bedrock: finish reason %q, want length", got)
	}
}
