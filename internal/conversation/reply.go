package conversation

import (
	"context"
	"strings"
)

// What a message replies to (GitHub #1382;
// task-lifecycle-conversational-design.md section 20). Both parts stay beside
// ChannelMessage.Text and never in it: commands, link codes, typed approvals
// and recorded answers read the person's own words only.

// ChannelSpecificAboutTaskID names the task an outbound message is about when a
// reply to it is for the assistant: progress, a report, a deliverable. A reply
// to a message with ChannelSpecificTaskID answers the task's open question on
// Telegram.
const ChannelSpecificAboutTaskID = "about_task_id"

// NameTask says which task an outbound message is about; a reply to it is for
// the assistant.
func (m *ChannelMessage) NameTask(taskID string) {
	if m.ChannelSpecific == nil {
		m.ChannelSpecific = map[string]string{}
	}
	m.ChannelSpecific[ChannelSpecificAboutTaskID] = taskID
}

// ChannelSpecificBotUserID is the assistant's own user id in this chat, "" when
// the platform did not say.
const ChannelSpecificBotUserID = "bot_user_id"

// QuotedAuthor is who wrote the message a person replied to.
type QuotedAuthor int

const (
	// QuotedOther is the zero value: whoever is not known is somebody else.
	QuotedOther QuotedAuthor = iota
	// QuotedAssistant is Vornik itself.
	QuotedAssistant
	// QuotedSpeaker is the person who now replies.
	QuotedSpeaker
)

// Quoted is the message a person replied to. Its text is untrusted whoever
// wrote it: the assistant's own messages repeat outside text.
type Quoted struct {
	Author QuotedAuthor
	Text   string
	// Part: the person marked this part of the message.
	Part bool
}

// AboutTask is the task a message is about.
type AboutTask struct {
	TaskID, ProjectID string
	// InThread: the task was named in the same thread, not by the message
	// replied to.
	InThread bool
	// Waiting: the task has an open question, and this message was not
	// recorded as the answer.
	Waiting bool
}

// QuotingChannel is a channel that can read the message a thread hangs on. It
// returns nil when there is none, when the assistant knows it already, and when
// it cannot be read.
type QuotingChannel interface {
	QuotedMessage(ctx context.Context, msg ChannelMessage) *Quoted
}

// TaskReplies recognises a message in a thread about a task.
type TaskReplies interface {
	// Take reports true when it dealt with the message, for example as the
	// answer to a question. Otherwise the assistant gets the message, and the
	// task it is about, nil for none.
	Take(ctx context.Context, ch Channel, msg ChannelMessage) (*AboutTask, bool)
}

// OwnWords is the text without the mention of the assistant that starts it in a
// shared channel, and with the characters as typed.
func OwnWords(msg ChannelMessage) string {
	text := strings.TrimSpace(msg.Text)
	if bot := msg.ChannelSpecific[ChannelSpecificBotUserID]; bot != "" {
		text = strings.TrimSpace(strings.TrimPrefix(text, "<@"+bot+">"))
	}
	return strings.NewReplacer("&lt;", "<", "&gt;", ">", "&amp;", "&").Replace(text)
}
