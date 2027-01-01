package chat

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	bedrocktypes "github.com/aws/aws-sdk-go-v2/service/bedrockruntime/types"
)

// GitHub #1234: only the system prompt was marked, so a workflow step paid
// for its whole history again on every turn.

func toolCallNamed(id string) ToolCall {
	var tc ToolCall
	raw := fmt.Sprintf(`{"id":%q,"type":"function","function":{"name":"file_read","arguments":"{}"}}`, id)
	if err := json.Unmarshal([]byte(raw), &tc); err != nil {
		panic(err)
	}
	return tc
}

// conversation1234 is a step after n tool turns, two parallel calls each.
func conversation1234(n int) []Message {
	in := []Message{{Role: "system", Content: "role"}, {Role: "user", Content: "task"}}
	for i := range n {
		a, b := fmt.Sprintf("a%d", i), fmt.Sprintf("b%d", i)
		in = append(in,
			Message{Role: "assistant", Content: "looking", ToolCalls: []ToolCall{toolCallNamed(a), toolCallNamed(b)}},
			Message{Role: "tool", ToolCallID: a, Content: "one"},
			Message{Role: "tool", ToolCallID: b, Content: "two"})
	}
	return in
}

// claudeMarks returns the marked blocks as "message.block", and the count in
// the whole body.
func claudeMarks(t *testing.T, in []Message, tools []Tool, mode string) (marks []string, total int) {
	t.Helper()
	ctx := WithRequestCacheStrategy(context.Background(), &CacheStrategy{Mode: mode})
	c := &ClaudeSubscriptionClient{model: "claude-opus-5-6"}
	raw, err := c.buildRequestBodyCtx(ctx, in, tools, claudeAccountInfo{}, "s")
	if err != nil {
		t.Fatal(err)
	}
	var body struct {
		System   []map[string]any `json:"system"`
		Messages []struct {
			Content []map[string]any `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	for _, b := range body.System {
		if b["cache_control"] != nil {
			total++
		}
	}
	for i, m := range body.Messages {
		for j, b := range m.Content {
			if b["cache_control"] != nil {
				marks = append(marks, fmt.Sprintf("%d.%d", i, j))
				total++
			}
		}
	}
	return marks, total
}

func bedrockMarks(t *testing.T, in []Message, model, mode string, hasTools bool) (marks []string) {
	t.Helper()
	_, msgs, err := openAIMessagesToBedrockWithCache(in, &CacheStrategy{Mode: mode}, model, hasTools)
	if err != nil {
		t.Fatal(err)
	}
	for i, m := range msgs {
		for j, b := range m.Content {
			if _, ok := b.(*bedrocktypes.ContentBlockMemberCachePoint); ok {
				marks = append(marks, fmt.Sprintf("%d.%d", i, j))
			}
		}
	}
	return marks
}

func TestCacheConversation1234_TheMarksMoveWithTheConversation(t *testing.T) {
	tools := []Tool{{}}
	for _, c := range []struct {
		name            string
		in              []Message
		tools           []Tool
		mode            string
		claude, bedrock []string
	}{
		{"first turn with tools", conversation1234(0), tools, CacheModeAuto, []string{"0.0"}, []string{"0.1"}},
		{"second turn", conversation1234(1), tools, CacheModeAuto, []string{"0.0", "2.1"}, []string{"0.1", "2.2"}},
		{"fourth turn", conversation1234(3), tools, CacheModeAuto, []string{"4.1", "6.1"}, []string{"4.2", "6.2"}},
		{"closing turn, no tools", conversation1234(1), nil, CacheModeAuto, nil, nil},
		{"one-off call", conversation1234(0), nil, CacheModeAuto, nil, nil},
		{"prefix, the old name of auto (#1330)", conversation1234(1), tools, cacheModePrefix, []string{"0.0", "2.1"}, []string{"0.1", "2.2"}},
		{"off", conversation1234(1), tools, CacheModeOff, nil, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, total := claudeMarks(t, c.in, c.tools, c.mode)
			if !slices.Equal(got, c.claude) {
				t.Errorf("claude marks %v, want %v", got, c.claude)
			}
			if total > 4 {
				t.Errorf("%d marks; the API refuses more than 4", total)
			}
			if got := bedrockMarks(t, c.in, cacheCapableModel, c.mode, len(c.tools) > 0); !slices.Equal(got, c.bedrock) {
				t.Errorf("bedrock marks %v, want %v", got, c.bedrock)
			}
		})
	}
}

// Each request marks the place where the one before it wrote.
func TestCacheConversation1234_TheNextRequestMarksThePreviousWrite(t *testing.T) {
	for n := range 4 {
		before, _ := claudeMarks(t, conversation1234(n), []Tool{{}}, CacheModeAuto)
		after, _ := claudeMarks(t, conversation1234(n+1), []Tool{{}}, CacheModeAuto)
		if written := before[len(before)-1]; !slices.Contains(after, written) {
			t.Errorf("turn %d wrote at %s; turn %d marks %v", n, written, n+1, after)
		}
	}
}

// A forced answer ends the step, so nothing would read what it writes.
func TestCacheConversation1234_AForcedAnswerIsNotMarked(t *testing.T) {
	ctx := WithRequestCacheStrategy(context.Background(), &CacheStrategy{Mode: CacheModeAuto})
	ctx = WithRequestResponseFormatStruct(ctx, &ResponseFormat{Type: "json_schema",
		JSONSchema: &ResponseJSONSchema{Name: "r", Schema: json.RawMessage(`{"type":"object"}`)}})
	c := &ClaudeSubscriptionClient{model: "claude-opus-5-6"}
	raw, err := c.buildRequestBodyCtx(ctx, conversation1234(1), []Tool{{}}, claudeAccountInfo{}, "s")
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(raw), "cache_control"); n != 1 {
		t.Errorf("%d marks, want the system mark alone", n)
	}
}

// A model that refuses cache points fails the whole call (2026-06-13).
func TestCacheConversation1234_OnlyClaudeOnBedrockGetsThem(t *testing.T) {
	for _, model := range []string{"moonshotai.kimi-k2.5", "zai.glm-5", "eu.amazon.nova-pro-v1:0"} {
		if got := bedrockMarks(t, conversation1234(2), model, CacheModeAuto, true); got != nil {
			t.Errorf("%s got marks %v", model, got)
		}
	}
}
