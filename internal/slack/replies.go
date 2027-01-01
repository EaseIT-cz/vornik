package slack

import (
	"context"
	"time"

	"vornik.io/vornik/internal/conversation"
	"vornik.io/vornik/internal/secrets"
	"vornik.io/vornik/internal/taskcred"
)

// Slack's side of replies (GitHub #1382; task-lifecycle-conversational-design.md
// section 20). What a reply does is in internal/taskreply.

var _ conversation.QuotingChannel = (*Channel)(nil)

// quoteTimeout bounds the read of a thread's first message. Without an answer
// the turn runs without the quotation.
const quoteTimeout = 5 * time.Second

// SetSent binds what is told each text message that Slack took. Call it before
// Start.
func (c *Channel) SetSent(sent func(ctx context.Context, msg conversation.ChannelMessage, ts string)) {
	c.sent = sent
}

// SetSecretsDetector binds what redacts a quotation. Call it before Start.
func (c *Channel) SetSecretsDetector(d secrets.Detector) { c.secretsDetector = d }

// QuotedMessage implements conversation.QuotingChannel: the message a thread
// hangs on, for the first message the assistant gets in that thread. Later
// turns have it in their history. A file or a voice message does not say which
// user the assistant is, so it gets none.
func (c *Channel) QuotedMessage(ctx context.Context, msg conversation.ChannelMessage) *conversation.Quoted {
	teamID, channelID, root, err := parseSlackSessionID(msg.SessionID)
	inst := c.installationsByID[teamID]
	bot := msg.ChannelSpecific[conversation.ChannelSpecificBotUserID]
	if err != nil || inst == nil || bot == "" || msg.ThreadID == "" || msg.ThreadID != root || resolveThreadTs(root) == "" || c.threadEngaged(ctx, msg.SessionID) {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, quoteTimeout)
	defer cancel()
	text, user, err := c.fetchSlackMessage(ctx, inst, channelID, root)
	if err != nil {
		c.logger.Warn().Err(err).Str("channel", channelID).Msg("slack: the message a thread hangs on could not be read; the assistant is not shown it")
		return nil
	}
	// A value that a task issued is for the person, not for the model (#1383).
	text = c.exposure.Scrub(ctx, channelName, taskcred.BeforeValues(text))
	if c.secretsDetector != nil {
		text = string(secrets.Redact([]byte(text), c.secretsDetector.Scan([]byte(text))))
	}
	q := &conversation.Quoted{Text: text}
	switch user {
	case "":
	case bot:
		q.Author = conversation.QuotedAssistant
	case msg.SpeakerID:
		q.Author = conversation.QuotedSpeaker
	}
	return q
}
