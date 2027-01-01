package registry

import (
	"reflect"
	"testing"
)

// GitHub #1818: the chat says which step gets a person's change.
func TestNextAgentSteps(t *testing.T) {
	w := &Workflow{Entrypoint: "plan", Steps: map[string]WorkflowStep{
		"plan":    {Type: "plan", OnSuccess: "ok"},
		"ok":      {Type: "approval", OnSuccess: "write"},
		"write":   {Type: "agent", OnSuccess: "review", OnFail: "repair"},
		"review":  {Type: "agent", OnSuccess: "publish", Gates: []WorkflowGate{{Target: "write"}}},
		"publish": {Type: "system", OnSuccess: "done"},
		"repair":  {Type: "agent", OnSuccess: "done"},
		"split":   {Type: "parallel", Join: "write"},
		"loop":    {Type: "gate", OnSuccess: "loop"},
	}, Terminals: map[string]WorkflowTerminal{"done": {}}}
	for _, tc := range []struct {
		at     string
		want   []string
		mayEnd bool
	}{
		{"plan", []string{"write"}, false}, // through a step that runs no model
		{"write", []string{"review"}, false},
		{"review", []string{"write"}, true}, // sent back, or published
		{"publish", nil, true},
		{"split", []string{"write"}, false},
		{"loop", nil, false},
		{"done", nil, true},
	} {
		got, mayEnd := w.NextAgentSteps(tc.at)
		if !reflect.DeepEqual(got, tc.want) || mayEnd != tc.mayEnd {
			t.Errorf("after %s: %v, may end %v; want %v, %v", tc.at, got, mayEnd, tc.want, tc.mayEnd)
		}
	}
}
