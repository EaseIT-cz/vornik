package slack

import (
	"context"
	"strings"

	"vornik.io/vornik/internal/conversation"
)

// Slack's side of talking to a mission (GitHub #1378; missions design 10.30).
// What is said and done is in internal/missiontalk.

var _ conversation.MissionChannel = (*Channel)(nil)

// MissionSteerer implements conversation.MissionChannel: the person must be an
// administrator in a direct message, and reaches the app's own project.
func (c *Channel) MissionSteerer(ctx context.Context, msg conversation.ChannelMessage) conversation.MissionSpeaker {
	who := conversation.MissionSpeaker{Private: isDirectMessageSession(msg.SessionID), Projects: []string{}}
	teamID, _, ok := SessionTeamChannel(msg.SessionID)
	inst := c.installationsByID[teamID]
	if !ok || inst == nil || !who.Private {
		return who
	}
	who.Account, who.Projects = c.TaskPrincipal(ctx, msg), []string{inst.projectID}
	return who
}

// typedHere reports whether the person wrote the whole text themselves: no
// shared message or file hangs on it and no line of it is a quotation. Slack
// sends a typed ">" as "&gt;".
func typedHere(ev *eventInner) bool {
	if len(ev.Attachments) > 0 || len(ev.Files) > 0 || ev.File != nil {
		return false
	}
	for line := range strings.Lines(ev.Text) {
		if line = strings.TrimSpace(line); strings.HasPrefix(line, "&gt;") || strings.HasPrefix(line, ">") {
			return false
		}
	}
	return true
}
