package chat

import (
	"encoding/json"
	"slices"
)

// ReplayableToolCalls returns calls whose arguments every provider accepts in
// a history: arguments that are not a JSON object become {}. Some providers
// refuse the whole conversation over one broken call (GitHub #1230).
func ReplayableToolCalls(calls []ToolCall) []ToolCall {
	out := slices.Clone(calls)
	for i := range out {
		var object map[string]json.RawMessage
		if json.Unmarshal([]byte(out[i].Function.Arguments), &object) != nil || object == nil {
			out[i].Function.Arguments = "{}"
		}
	}
	return out
}
