package dispatcher

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"vornik.io/vornik/internal/chat"
)

// scriptedModel answers in turn from a list and records what it was sent.
type scriptedModel struct {
	chat.Provider
	answers []chat.Message
	offered []string
	noTwin  []bool
	calls   int
}

func (m *scriptedModel) CompleteWithTools(ctx context.Context, _ []chat.Message, tools []chat.Tool) (*chat.ChatResponse, error) {
	m.offered = nil
	for _, t := range tools {
		m.offered = append(m.offered, t.Function.Name)
	}
	m.noTwin = append(m.noTwin, chat.ModelFallbackSkipped(ctx))
	r := &chat.ChatResponse{Model: "scripted"}
	r.Choices = append(r.Choices, struct {
		Index        int          `json:"index"`
		Message      chat.Message `json:"message"`
		FinishReason string       `json:"finish_reason"`
	}{Message: m.answers[min(m.calls, len(m.answers)-1)]})
	m.calls++
	return r, nil
}

func (m *scriptedModel) CompleteWithToolsStream(ctx context.Context, msgs []chat.Message, tools []chat.Tool, _ chat.StreamCallback) (*chat.ChatResponse, error) {
	return m.CompleteWithTools(ctx, msgs, tools)
}

func calls(names ...string) chat.Message {
	m := chat.Message{Role: "assistant"}
	for i, n := range names {
		m.ToolCalls = append(m.ToolCalls, chat.ToolCall{ID: n + string(rune('0'+i)), Type: "function", Function: chat.FunctionCall{Name: n, Arguments: "{}"}})
	}
	return m
}

func ownTestTool(name string) chat.Tool {
	return chat.Tool{Type: "function", Function: chat.ToolFunction{Name: name, Parameters: json.RawMessage(`{"type":"object"}`)}}
}

// GitHub #1230, design 10.3 and 10.6: an unattended turn offers and runs only
// what its filter allows, runs its own tools itself, stores each message
// before it goes on, and ends when it says so.
func TestUnattendedTurn_FilterStoreAndEnd_1230(t *testing.T) {
	model := &scriptedModel{answers: []chat.Message{calls("send_email", "create_task", "finish")}}
	a := NewAgent(model, nil, nil, nil, nil, WithMaxIterations(2))
	var order []string
	done := false
	turn := &UnattendedTurn{
		Allow: func(tool string) bool { return tool == "list_tasks" },
		Tools: []chat.Tool{ownTestTool("create_task"), ownTestTool("finish")},
		RunTool: func(_ context.Context, c chat.ToolCall) string {
			order = append(order, "run "+c.Function.Name)
			done = done || c.Function.Name == "finish"
			return "ok"
		},
		Store: func(_ context.Context, m chat.Message) (chat.Message, error) {
			order = append(order, "store "+m.Role+" "+m.Name)
			if m.Name == "send_email" && !strings.Contains(m.Content, "not available") {
				t.Errorf("a refused tool answered %q", m.Content)
			}
			return m, nil
		},
		Done: func() bool { return done }, MaxCalls: 5,
	}
	res := a.Process(context.Background(), Request{Project: "p", Unattended: turn, Messages: []chat.Message{{Role: "user", Content: "go"}}})
	if res.Err != nil {
		t.Fatal(res.Err)
	}
	if want := []string{"create_task", "finish", "list_tasks"}; !slices.Equal(model.offered, want) {
		t.Errorf("offered %v, want %v", model.offered, want)
	}
	want := []string{"store assistant ", "store tool send_email", "run create_task", "store tool create_task", "run finish", "store tool finish"}
	if !slices.Equal(order, want) {
		t.Errorf("order\n%v, want\n%v", order, want)
	}
	if model.calls != 1 || !model.noTwin[0] {
		t.Errorf("%d model calls (want 1), fallback off: %v", model.calls, model.noTwin)
	}
}

// A message that cannot be stored ends the turn before its tools run.
func TestUnattendedTurn_StoreFailureRunsNothing_1230(t *testing.T) {
	lost := errors.New("lost the lease")
	ran := false
	a := NewAgent(&scriptedModel{answers: []chat.Message{calls("create_task")}}, nil, nil, nil, nil)
	res := a.Process(context.Background(), Request{Project: "p", Messages: []chat.Message{{Role: "user", Content: "go"}}, Unattended: &UnattendedTurn{
		Allow: func(string) bool { return false }, Tools: []chat.Tool{ownTestTool("create_task")},
		RunTool: func(context.Context, chat.ToolCall) string { ran = true; return "" },
		Store:   func(_ context.Context, m chat.Message) (chat.Message, error) { return m, lost },
		Done:    func() bool { return false }, MaxCalls: 5,
	}})
	if !errors.Is(res.Err, lost) || ran {
		t.Fatalf("err %v, tool ran %v", res.Err, ran)
	}
}

// The turn's own bound of model calls holds, whatever the agent's is, and its
// end is told apart from a failure.
func TestUnattendedTurn_MaxCalls_1230(t *testing.T) {
	model := &scriptedModel{answers: []chat.Message{calls("look")}}
	a := NewAgent(model, nil, nil, nil, nil, WithMaxIterations(2))
	res := a.ProcessStreaming(context.Background(), Request{Project: "p", Messages: []chat.Message{{Role: "user", Content: "go"}}, Unattended: &UnattendedTurn{
		Allow: func(string) bool { return false }, Tools: []chat.Tool{ownTestTool("look")},
		RunTool: func(context.Context, chat.ToolCall) string { return "nothing new" },
		Store:   func(_ context.Context, m chat.Message) (chat.Message, error) { return m, nil },
		Done:    func() bool { return false }, MaxCalls: 3,
	}}, nil)
	if !IsTurnLimit(res.Err) || model.calls != 3 {
		t.Fatalf("err %v after %d calls, want the turn limit after 3", res.Err, model.calls)
	}
}
