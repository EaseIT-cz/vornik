package chat

import "testing"

func TestReplayableToolCalls1230(t *testing.T) {
	for in, want := range map[string]string{`{"a":1}`: `{"a":1}`, `{}`: `{}`, `{"a":`: `{}`, `[]`: `{}`, `null`: `{}`, ``: `{}`, `"x"`: `{}`} {
		calls := []ToolCall{{ID: "c", Function: FunctionCall{Name: "f", Arguments: in}}}
		if got := ReplayableToolCalls(calls)[0].Function.Arguments; got != want {
			t.Errorf("%q became %q, want %q", in, got, want)
		}
		if calls[0].Function.Arguments != in {
			t.Errorf("the caller's call was changed")
		}
	}
}
