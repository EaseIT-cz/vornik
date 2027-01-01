// Package taskreply knows which task a message in a chat is about, and deals
// with what people reply to it (GitHub #1382;
// task-lifecycle-conversational-design.md section 20).
package taskreply

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/conversation"
	"vornik.io/vornik/internal/persistence"
)

// Unreadable answers a reply when the record cannot be read. The assistant must
// not get what may be the answer to a question.
const Unreadable = "I could not read which task this is about, so I did nothing with your message. Please send it again in a moment."

const storeTimeout = 5 * time.Second

// Notices records the messages about tasks that left for a chat. A nil one
// knows none.
type Notices struct {
	Store persistence.TaskChatMessageRepository
	Log   zerolog.Logger
}

// Remember records one message. A failure is only logged: the message is out.
func (n *Notices) Remember(ctx context.Context, m persistence.TaskChatMessage) {
	if n == nil || m.TaskID == "" || m.MessageID == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), storeTimeout)
	defer cancel()
	if err := n.Store.Remember(ctx, m); err != nil {
		n.Log.Error().Err(err).Str("channel", m.Channel).Str("task_id", m.TaskID).
			Msg("taskreply: a message about a task was not recorded; a reply to it will not name the task")
	}
}

// Sent records a delivered message when it names a task.
func (n *Notices) Sent(ctx context.Context, channel string, msg conversation.ChannelMessage, messageID string) {
	m := persistence.TaskChatMessage{Channel: channel, MessageID: messageID,
		TaskID: msg.ChannelSpecific[conversation.ChannelSpecificTaskID], CheckpointID: msg.ChannelSpecific[conversation.ChannelSpecificCheckpointID]}
	m.Chat, m.Thread = place(msg.SessionID)
	m.ToTask = m.TaskID != ""
	if !m.ToTask {
		m.TaskID = msg.ChannelSpecific[conversation.ChannelSpecificAboutTaskID]
	}
	n.Remember(ctx, m)
}

// Find returns what a message was about, nil when it was about no task.
func (n *Notices) Find(ctx context.Context, channel, chat, messageID string) (*persistence.TaskChatMessage, error) {
	if n == nil || messageID == "" {
		return nil, nil
	}
	return found(n.Store.Get(ctx, channel, chat, messageID))
}

func found(m *persistence.TaskChatMessage, err error) (*persistence.TaskChatMessage, error) {
	if errors.Is(err, persistence.ErrNotFound) {
		return nil, nil
	}
	return m, err
}

// place splits a session into the chat and its thread. Slack's session is
// "<team>/<channel>#<thread>"; "main" and "slash:<user>" are no threads.
func place(session string) (chat, thread string) {
	chat, thread, _ = strings.Cut(session, "#")
	if thread == "main" || strings.HasPrefix(thread, "slash:") {
		thread = ""
	}
	return chat, thread
}
