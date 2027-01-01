package telegram

import (
	"context"
	"strconv"

	"vornik.io/vornik/internal/conversation"
	"vornik.io/vornik/internal/textutil"
)

// Telegram's side of talking to a mission (GitHub #1378; missions design
// 10.30). What is said and done is in internal/missiontalk.

var _ conversation.MissionChannel = (*Channel)(nil)

const (
	stillOnMission = "I could not take this chat off its mission, so nothing was switched. Please try again."
	// maxToastRunes is Telegram's limit for the answer to a button.
	maxToastRunes = 200
)

// SetMissionTalk wires the way to the missions; nil keeps it closed.
func (b *Bot) SetMissionTalk(t conversation.MissionTalk) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.missionTalk = t
}

func (b *Bot) missions() conversation.MissionTalk {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.missionTalk
}

// MissionSteerer implements conversation.MissionChannel: the person must be an
// administrator in their own private chat, as for a task they start there.
func (c *Channel) MissionSteerer(ctx context.Context, msg conversation.ChannelMessage) conversation.MissionSpeaker {
	who := conversation.MissionSpeaker{Private: msg.SpeakerID != "" && msg.SpeakerID == msg.SessionID, Projects: []string{}}
	userID, err := strconv.ParseInt(msg.SpeakerID, 10, 64)
	if err != nil || !who.Private || !c.bot.IsAllowed(userID) {
		return who
	}
	who.Account, who.Projects = c.bot.TaskPrincipal(ctx, msg), c.bot.AllowedProjectsForUser(userID)
	return who
}

// takeForMission gives a message to the mission it is for, before a file is
// fetched or a running turn of the assistant can take it.
func (b *Bot) takeForMission(ctx context.Context, msg *Message) bool {
	talk := b.missions()
	if talk == nil {
		return false
	}
	cm := MessageToChannelMessage(msg)
	cm.Text = b.exposure.Scrub(ctx, "telegram", cm.Text) // as for the assistant: no link code goes to a model
	return talk.Take(ctx, NewChannel(b), cm)
}

func missionPerson(chatID, userID int64) conversation.ChannelMessage {
	return conversation.ChannelMessage{Source: "telegram", SessionID: strconv.FormatInt(chatID, 10), SpeakerID: strconv.FormatInt(userID, 10)}
}

func (b *Bot) leaveMission(ctx context.Context, chatID int64) error {
	talk := b.missions()
	if talk == nil {
		return nil
	}
	err := talk.Leave(ctx, NewChannel(b), strconv.FormatInt(chatID, 10))
	if err != nil {
		b.logger.Error().Err(err).Int64("chat_id", chatID).Msg("telegram: a chat could not be taken off its mission")
	}
	return err
}

func (b *Bot) offerMission(ctx context.Context, chatID, userID int64, projectID string) {
	if talk := b.missions(); talk != nil {
		talk.Offer(ctx, NewChannel(b), missionPerson(chatID, userID), projectID)
	}
}

func (b *Bot) handleMissionCallback(ctx context.Context, chatID, userID, msgID int64, callbackID, data string) error {
	talk := b.missions()
	if talk == nil {
		return b.answerCallbackQuery(ctx, callbackID, "Missions are switched off.", false)
	}
	msg := missionPerson(chatID, userID)
	msg.ID = strconv.FormatInt(msgID, 10)
	refusal := talk.Press(ctx, NewChannel(b), msg, data)
	return b.answerCallbackQuery(ctx, callbackID, textutil.TruncateRunes(refusal, maxToastRunes), refusal != "")
}
