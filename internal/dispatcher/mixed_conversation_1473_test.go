package dispatcher

import (
	"testing"

	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/hallucination"
)

// GitHub #1473: which part of a stored conversation is cut, and that nothing
// written since the fix is.
func TestWithoutOldSwitch1473(t *testing.T) {
	user := func(text string) chat.Message { return chat.Message{Role: "user", Content: text} }
	says := chat.Message{Role: "assistant", Content: "x"}
	tool := func(name, text string) chat.Message { return chat.Message{Role: "tool", Name: name, Content: text} }
	toBeta := tool("switch_project", oldSwitchedText("beta"))
	retry := user(formatHallucinationRetryPrompt([]hallucination.Signal{{}}))
	for name, tc := range map[string]struct {
		history []chat.Message
		left    int // messages at the end that stay
	}{
		"a turn after the switch stays":          {[]chat.Message{user("a"), says, user("b"), toBeta, says, user("c"), says}, 2},
		"nothing after the switch":               {[]chat.Message{user("a"), toBeta, says}, 0},
		"the last of two switches counts":        {[]chat.Message{user("a"), toBeta, says, user("b"), toBeta, says, user("c")}, 1},
		"a steered message is the same turn":     {[]chat.Message{user("a"), toBeta, says, user(steerPrefix + "b"), says, user("c")}, 1},
		"a request to check is the same turn":    {[]chat.Message{user("a"), toBeta, says, retry, says, user("c")}, 1},
		"a switch to another project":            {[]chat.Message{user("a"), tool("switch_project", oldSwitchedText("alpha")), says}, 3},
		"a refused switch":                       {[]chat.Message{user("a"), tool("switch_project", "Project 'beta' not found."), says}, 3},
		"the same words from a person or a tool": {[]chat.Message{user(oldSwitchedText("beta")), tool("web_fetch", oldSwitchedText("beta")), says}, 3},
		"a switch stored since the fix":          {[]chat.Message{user("a"), tool("switch_project", switchedText("beta")), says}, 3},
		"an empty conversation":                  {nil, 0},
	} {
		t.Run(name, func(t *testing.T) {
			if got := len(WithoutOldSwitch(tc.history, "beta")); got != tc.left {
				t.Errorf("%d messages stay, want %d", got, tc.left)
			}
		})
	}
}
