package service

import (
	"context"
	"time"

	"vornik.io/vornik/internal/conversation"
	"vornik.io/vornik/internal/missiontalk"
	"vornik.io/vornik/internal/slack"
)

// newMissionTalk wires the way from a chat to a mission (GitHub #1378; missions
// design 10.30). buildMissions gives it the missions service.
func (c *Container) newMissionTalk() *missiontalk.Talk {
	return &missiontalk.Talk{
		Store: c.repos.Missions,
		Alert: func(ctx context.Context, projectID, subject, body string, buttons [][]conversation.MessageButton, sent func(channel, sessionID, messageID string)) error {
			return c.operatorAlertNotifier().SendProjectWritten(ctx, c.AIDisclosure, projectID, subject, body, buttons, sent)
		},
		Channels:   &containerChannelResolver{c: c},
		Disclosure: c.AIDisclosure,
		Origin:     c.Config.PublicOrigin(),
		Now:        func() time.Time { return time.Now().UTC() },
		Log:        c.Logger.With().Str("component", "missiontalk").Logger(),
	}
}

// missionTalkForReceiver is nil, and no typed nil, while missions are off.
func (c *Container) missionTalkForReceiver() conversation.MissionTalk {
	if c.missionTalk == nil {
		return nil
	}
	return c.missionTalk
}

// pressSlackMission does what a button of a mission's Slack message says.
func (c *Container) pressSlackMission(ctx context.Context, tap slack.Interaction) string {
	session := tap.TeamID + "/" + tap.ChannelID + "#" + slack.ChannelSessionThreadRoot
	ch := c.slackChannelForSession(session)
	if ch == nil {
		return "No app of this workspace owns this chat. Nothing was sent."
	}
	return c.missionTalk.Press(ctx, ch, conversation.ChannelMessage{Source: "slack", SessionID: session, SpeakerID: tap.UserID, ID: tap.MessageTS}, tap.ActionValue)
}
