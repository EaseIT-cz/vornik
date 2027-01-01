package dispatcher

import (
	"context"
	"testing"

	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/conversation"
)

// GitHub #1473, found at: review, observed at production. Every turn reported
// its project as a new one, so a turn that ended late switched a chat back.

type toolOnce1473 struct {
	steerProbeProvider
	tool, args string
	always     bool
}

func (p *toolOnce1473) CompleteWithTools(_ context.Context, msgs []chat.Message, _ []chat.Tool) (*chat.ChatResponse, error) {
	p.calls = append(p.calls, msgs)
	r := &chat.ChatResponse{Model: "m"}
	msg := chat.Message{Role: "assistant", Content: "done"}
	if len(p.calls) == 1 || p.always {
		msg = chat.Message{Role: "assistant", ToolCalls: []chat.ToolCall{{ID: "c1", Type: "function", Function: chat.FunctionCall{Name: p.tool, Arguments: p.args}}}}
	}
	r.Choices = append(r.Choices, struct {
		Index        int          `json:"index"`
		Message      chat.Message `json:"message"`
		FinishReason string       `json:"finish_reason"`
	}{Message: msg})
	return r, nil
}

func (p *toolOnce1473) CompleteWithToolsStream(ctx context.Context, msgs []chat.Message, tools []chat.Tool, _ chat.StreamCallback) (*chat.ChatResponse, error) {
	return p.CompleteWithTools(ctx, msgs, tools)
}

func TestNewProject1473_OnlyAfterASwitch(t *testing.T) {
	for name, tc := range map[string]struct {
		tool, project, want string
		always              bool // the turn ends at its step limit
	}{
		"another tool":                  {tool: "list_projects", project: "beta"},
		"a switch":                      {tool: "switch_project", project: "beta", want: "beta"},
		"a switch, then the step limit": {tool: "switch_project", project: "beta", want: "beta", always: true},
		"a switch that is refused":      {tool: "switch_project", project: "gamma"},
	} {
		for _, streaming := range []bool{false, true} {
			t.Run(name, func(t *testing.T) {
				p := &toolOnce1473{tool: tc.tool, args: `{"project_id":"` + tc.project + `"}`, always: tc.always}
				a := NewAgent(p, nil, nil, nil, nil, WithMaxIterations(3))
				run := a.Process
				if streaming {
					run = func(ctx context.Context, r Request) Result {
						return a.ProcessStreaming(ctx, r, func(string) {})
					}
				}
				res := run(context.Background(), Request{Project: "alpha", AllowedProjects: []string{"alpha", "beta"}, Messages: []chat.Message{{Role: "user", Content: "go"}}})
				if res.Err != nil {
					t.Fatal(res.Err)
				}
				if res.NewProject != tc.want {
					t.Errorf("streaming %v: NewProject = %q, want %q", streaming, res.NewProject, tc.want)
				}
			})
		}
	}
}

func TestReceiver1473_TheStoreIsToldWhereTheTurnBegan(t *testing.T) {
	store := &stubSessionStore{session: Session{ActiveProject: "alpha", ProjectChoice: 7}}
	r := &ChannelReceiver{Channel: &stubChannel{name: "stub"}, Agent: &stubAgent{processResult: Result{Text: "ok", NewProject: "beta"}}, Sessions: store}
	if err := r.Receive(context.Background(), conversation.ChannelMessage{Source: "stub", SessionID: "s", Text: "go"}); err != nil {
		t.Fatal(err)
	}
	if want := (TurnStart{Project: "alpha", Choice: 7}); store.lastAppend.Began != want || store.lastAppend.NewProject != "beta" {
		t.Errorf("the store got %+v and %q", store.lastAppend.Began, store.lastAppend.NewProject)
	}
}
