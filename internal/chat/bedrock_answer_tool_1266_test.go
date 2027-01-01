package chat

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime"
	bedrockdoc "github.com/aws/aws-sdk-go-v2/service/bedrockruntime/document"
	bedrocktypes "github.com/aws/aws-sdk-go-v2/service/bedrockruntime/types"
)

// GitHub #1266 (Bedrock conversion design, amendment 2026-12-24): Bedrock
// forced the answer tool on every model, and the newest Claude models answer
// 400 to a forced tool.
//
// Found at: review of #1263, by documentation. No test can reach Bedrock;
// these check the request, which decides the answer.

func TestBedrock1266_TheAnswerToolIsForcedOnlyWhereThatWorks(t *testing.T) {
	for model, forced := range map[string]bool{
		// Refuse a forced tool.
		"global.anthropic.claude-opus-5-6": false, "anthropic.claude-opus-5-5": false,
		"us.anthropic.claude-sonnet-5-6": false, "jp.anthropic.claude-sonnet-5-5": false,
		"us.anthropic.claude-fable-5-2": false, "global.anthropic.claude-mythos-5-1": false,
		"arn:aws:bedrock:us-east-1:123456789012:inference-profile/us.anthropic.claude-opus-5-6": false,
		// Not known here.
		"eu.anthropic.claude-opus-6-v1:0": false,
		// Take one.
		"anthropic.claude-opus-5": true, "au.anthropic.claude-opus-5": true, "us.anthropic.claude-fable-5": true,
		"eu.anthropic.claude-sonnet-5-v1:0": true, "global.anthropic.claude-haiku-5-5": true,
		"us.anthropic.claude-opus-4-8": true, "global.anthropic.claude-opus-4-6-v1": true,
		"us.anthropic.claude-haiku-4-5-20251001-v1:0": true, "anthropic.claude-3-haiku-20240307-v1:0": true,
		"arn:aws:bedrock:us-east-1:123456789012:inference-profile/us.anthropic.claude-opus-5": true,
		// Other families, and an id that does not name its model, as before.
		"amazon.nova-pro-v1:0": true, "zai.glm-5": true,
		"arn:aws:bedrock:us-east-1:123456789012:application-inference-profile/abc": true,
	} {
		in, err := (&BedrockProvider{model: model}).buildConverseInput(schemaCtx1263(""), hi1259, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(in.ToolConfig.Tools) != 1 {
			t.Errorf("%s: %d tools, want the answer tool offered", model, len(in.ToolConfig.Tools))
		}
		if got := in.ToolConfig.ToolChoice != nil; got != forced {
			t.Errorf("%s: tool_choice %T, want forced=%v", model, in.ToolConfig.ToolChoice, forced)
		}
	}
}

// answeringBedrock1266 answers Converse with content; its ConverseStream only
// notes that it was called.
type answeringBedrock1266 struct {
	content  []bedrocktypes.ContentBlock
	in       *bedrockruntime.ConverseInput
	streamed bool
}

func (c *answeringBedrock1266) Converse(_ context.Context, in *bedrockruntime.ConverseInput, _ ...func(*bedrockruntime.Options)) (*bedrockruntime.ConverseOutput, error) {
	c.in = in
	return &bedrockruntime.ConverseOutput{StopReason: bedrocktypes.StopReasonToolUse, Output: &bedrocktypes.ConverseOutputMemberMessage{
		Value: bedrocktypes.Message{Role: bedrocktypes.ConversationRoleAssistant, Content: c.content}}}, nil
}

func (c *answeringBedrock1266) ConverseStream(context.Context, *bedrockruntime.ConverseStreamInput, ...func(*bedrockruntime.Options)) (*bedrockruntime.ConverseStreamOutput, error) {
	c.streamed = true
	return nil, errors.New("no stream here")
}

func answerBlock1266(ok bool) bedrocktypes.ContentBlock {
	name, id := "answer", "t"
	return &bedrocktypes.ContentBlockMemberToolUse{Value: bedrocktypes.ToolUseBlock{Name: &name, ToolUseId: &id,
		Input: bedrockdoc.NewLazyDocument(map[string]any{"ok": ok})}}
}

// The remark before the call is not part of the answer, and a streamed call
// is held to the schema like a plain one: ConverseStream was sent no schema.
func TestBedrock1266_AnUnforcedAnswer(t *testing.T) {
	remark := &bedrocktypes.ContentBlockMemberText{Value: "Here it is."}
	for _, tc := range []struct {
		name    string
		content []bedrocktypes.ContentBlock
		want    string
	}{
		{"a remark, then the call", []bedrocktypes.ContentBlock{remark, answerBlock1266(true)}, `{"ok":true}`},
		{"two calls", []bedrocktypes.ContentBlock{answerBlock1266(false), answerBlock1266(true)}, `{"ok":true}`},
		{"text", []bedrocktypes.ContentBlock{&bedrocktypes.ContentBlockMemberText{Value: `{"ok":false}`}}, `{"ok":false}`},
	} {
		for _, stream := range []bool{false, true} {
			c := &answeringBedrock1266{content: tc.content}
			p := &BedrockProvider{model: "global.anthropic.claude-opus-5-6", client: c}
			var resp *ChatResponse
			var err error
			var streamed string
			if stream {
				resp, err = p.CompleteWithToolsStream(schemaCtx1263(""), hi1259, nil, func(sofar string) { streamed = sofar })
			} else {
				resp, err = p.Complete(schemaCtx1263(""), hi1259)
			}
			if err != nil {
				t.Fatal(err)
			}
			if m := resp.Choices[0].Message; m.Content != tc.want || len(m.ToolCalls) != 0 || !strings.HasPrefix(tc.want, streamed) {
				t.Errorf("%s stream=%v: %q, %d calls, streamed %q; want %q alone", tc.name, stream, m.Content, len(m.ToolCalls), streamed, tc.want)
			}
			if c.streamed || c.in.ToolConfig == nil {
				t.Errorf("%s stream=%v: the schema was not sent (ConverseStream called: %v)", tc.name, stream, c.streamed)
			}
		}
	}
	// Another family keeps streaming: it may refuse the forced tool.
	c := &answeringBedrock1266{content: []bedrocktypes.ContentBlock{remark}}
	if _, err := (&BedrockProvider{model: "zai.glm-5", client: c}).CompleteWithToolsStream(schemaCtx1263(""), hi1259, nil, nil); err != nil || !c.streamed {
		t.Errorf("another family: err %v, ConverseStream called %v, want it called", err, c.streamed)
	}
}

// Two calls of the answer tool in one reply were handed on as tool calls,
// which no caller can run. The last one with valid JSON is the answer.
func TestUnwrap1263_SeveralAnswerCalls(t *testing.T) {
	for _, tc := range []struct {
		calls  []string
		finish string
		want   string
		after  string
	}{
		{[]string{`{"a":1}`, `{"a":2}`}, "tool_calls", `{"a":2}`, "stop"},
		{[]string{`{"a":1}`, `{"a":`}, "length", `{"a":1}`, "stop"}, // only the second was cut off
		{[]string{`{"a":`}, "length", `{"a":`, "length"},            // for the output-cap check
		{[]string{`{"a":`}, "tool_calls", `{"a":`, "stop"},          // for the schema check
	} {
		resp := &ChatResponse{}
		resp.Choices = append(resp.Choices, struct {
			Index        int     `json:"index"`
			Message      Message `json:"message"`
			FinishReason string  `json:"finish_reason"`
		}{Message: Message{Content: "remark"}, FinishReason: tc.finish})
		for _, args := range tc.calls {
			resp.Choices[0].Message.ToolCalls = append(resp.Choices[0].Message.ToolCalls, ToolCall{Function: FunctionCall{Name: "answer", Arguments: args}})
		}
		ok := unwrapAnswerCall(resp, "answer")
		if c := resp.Choices[0]; !ok || c.Message.Content != tc.want || len(c.Message.ToolCalls) != 0 || c.FinishReason != tc.after {
			t.Errorf("%v: %v %+v, want %q alone and finish %q", tc.calls, ok, c, tc.want, tc.after)
		}
	}
}

// A forced reply starts with the answer tool, so a call that carries the
// caller's own tools must leave Claude free to use them (review of #1266).
func TestClaude1266_TheCallersToolsStayUsable(t *testing.T) {
	own := []Tool{{Type: "function", Function: ToolFunction{Name: "file_read"}}}
	for _, stream := range []bool{false, true} {
		c := &answeringBedrock1266{content: []bedrocktypes.ContentBlock{answerBlock1266(true)}}
		p := &BedrockProvider{model: "us.anthropic.claude-opus-4-7", client: c} // takes a forced tool
		var err error
		if stream {
			_, err = p.CompleteWithToolsStream(schemaCtx1263(""), hi1259, own, nil)
		} else {
			_, err = p.CompleteWithTools(schemaCtx1263(""), hi1259, own)
		}
		if err != nil {
			t.Fatal(err)
		}
		if cfg := c.in.ToolConfig; len(cfg.Tools) != 2 || cfg.ToolChoice != nil {
			t.Errorf("Bedrock stream=%v: %d tools, tool_choice %T; want both tools and no forcing", stream, len(cfg.Tools), cfg.ToolChoice)
		}
	}
	// Another family is forced as before.
	in, err := (&BedrockProvider{model: "amazon.nova-pro-v1:0"}).buildConverseInput(schemaCtx1263(""), hi1259, own)
	if err != nil || in.ToolConfig.ToolChoice == nil {
		t.Errorf("another family: err %v, want the tool forced", err)
	}

	raw, err := NewClaudeSubscriptionClient("claude-opus-4-7").buildRequestBodyCtx(schemaCtx1263(""), hi1259, own, claudeAccountInfo{}, "s")
	if err != nil {
		t.Fatal(err)
	}
	if body := string(raw); strings.Contains(body, `"tool_choice"`) || !strings.Contains(body, `"file_read"`) || !strings.Contains(body, `"answer"`) {
		t.Errorf("subscription: want both tools and no forcing, got %s", body)
	}
}

// A call cut off at max_tokens must reach the agent as "length": it does not
// run a cut-off call (#1252; 09-agent-runtime-contract.md §8.4). The Claude
// stream parser reported "tool_calls" when the call's block was closed.
func TestClaude1266_ACutOffCallKeepsLength(t *testing.T) {
	resp, err := parseClaudeMessagesSSE(strings.NewReader("event: content_block_start\n"+
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"t","name":"answer","input":{}}}`+"\n\n"+
		"event: content_block_delta\n"+
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"ok\":"}}`+"\n\n"+
		"event: content_block_stop\n"+`data: {"type":"content_block_stop","index":0}`+"\n\n"+
		"event: message_delta\n"+`data: {"type":"message_delta","delta":{"stop_reason":"max_tokens"}}`+"\n\n"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := resp.Choices[0].FinishReason; got != "length" {
		t.Errorf("finish reason %q, want length", got)
	}
	unwrapAnswerCall(resp, "answer")
	if c := resp.Choices[0]; c.FinishReason != "length" || c.Message.Content != `{"ok":` {
		t.Errorf("after the unwrap: %+v, want the cut-off text and length", c)
	}
}
