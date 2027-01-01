package dispatcher

import (
	"fmt"
	"strings"

	"vornik.io/vornik/internal/chat"
)

// Until GitHub #1473 a switch_project stored the conversation of the project
// before it as the new project's own (conversation-channel design, "old
// conversations are cut").

// switchedText is the answer of switch_project. Its words differ from
// oldSwitchedText on purpose: they say that the turn was stored by code that
// keeps the conversations apart, so WithoutOldSwitch does not cut it. Do not
// give it the old words again.
func switchedText(project string) string {
	return fmt.Sprintf("The active project is now '%s'.", project)
}

// oldSwitchedText is the answer of switch_project before GitHub #1473.
func oldSwitchedText(project string) string {
	return fmt.Sprintf("Switched active project to '%s'.", project)
}

// WithoutOldSwitch returns the stored history of a project's conversation
// without what a switch to that project may have brought into it before GitHub
// #1473: everything up to the end of the turn of the last such switch.
func WithoutOldSwitch(history []chat.Message, project string) []chat.Message {
	old := oldSwitchedText(project)
	for i := len(history) - 1; i >= 0; i-- {
		if m := history[i]; m.Role != "tool" || m.Name != "switch_project" || m.Content != old {
			continue
		}
		i++
		for i < len(history) && !opensTurn(history[i]) {
			i++
		}
		return history[i:]
	}
	return history
}

// opensTurn reports whether a stored message began a turn. A steered message and
// the request to check an answer are user messages in the middle of one.
func opensTurn(m chat.Message) bool {
	return m.Role == "user" && !strings.HasPrefix(m.Content, steerPrefix) && !strings.HasPrefix(m.Content, hallucinationRetryLead)
}
