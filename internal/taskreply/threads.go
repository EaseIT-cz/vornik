package taskreply

import (
	"context"
	"errors"
	"strings"

	"vornik.io/vornik/internal/aidisclosure"
	"vornik.io/vornik/internal/chatorigin"
	"vornik.io/vornik/internal/conversation"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/steering"
	"vornik.io/vornik/internal/taskcancel"
)

const (
	notYours = "Only the person who started this task from this chat can answer its question here. Nothing was recorded. It can be answered on the task's page in the web UI."
	notTyped = "Nothing was recorded: an answer is only what you type here yourself, without a quotation. Please write it in your own words."
)

// Tasks is what an answer needs of the tasks.
type Tasks interface {
	chatorigin.TaskGetter
	steering.TaskTransitioner
}

// Threads deals with replies on Slack, where a thread is a reply to its first
// message (section 20.4).
type Threads struct {
	Notices    *Notices
	Tasks      Tasks
	Messages   steering.CheckpointStore
	Audit      chatorigin.ChatAuditLookup
	Waker      steering.Waker
	Teardown   taskcancel.Teardown // the executor; nil without one
	Disclosure *aidisclosure.Service
}

var _ conversation.TaskReplies = (*Threads)(nil)

// Take implements conversation.TaskReplies.
func (t *Threads) Take(ctx context.Context, ch conversation.Channel, msg conversation.ChannelMessage) (*conversation.AboutTask, bool) {
	chat, thread := place(msg.SessionID)
	if thread == "" {
		return nil, false
	}
	notice, err := t.Notices.Find(ctx, ch.Name(), chat, thread)
	inThread := err == nil && notice == nil
	if inThread {
		notice, err = found(t.Notices.Store.LastInThread(ctx, ch.Name(), chat, thread))
	}
	if err != nil {
		t.Notices.Log.Error().Err(err).Str("channel", ch.Name()).Msg("taskreply: could not read which task a thread is about")
		t.say(ctx, ch, msg, Unreadable)
		return nil, true
	}
	if notice == nil {
		return nil, false
	}
	task, err := t.Tasks.Get(ctx, notice.TaskID)
	if err != nil || task == nil {
		if err != nil && !errors.Is(err, persistence.ErrNotFound) {
			t.Notices.Log.Error().Err(err).Str("task_id", notice.TaskID).Msg("taskreply: could not read the task a thread is about")
			t.say(ctx, ch, msg, Unreadable)
			return nil, true
		}
		return nil, false
	}
	ours := task.ProjectID != "" && task.ProjectID == msg.ChannelSpecific[conversation.ChannelSpecificProjectID]
	if task.OpenCheckpointID != nil && notice.CheckpointID != "" && len(msg.Attachments) == 0 {
		if ack := t.answer(ctx, ch, msg, task, notice, ours, inThread); ack != "" {
			t.say(ctx, ch, msg, ack)
			return nil, true
		}
	}
	if !ours {
		return nil, false // the app does not reach this project, so its task is not named
	}
	return &conversation.AboutTask{TaskID: task.ID, ProjectID: task.ProjectID, InThread: inThread, Waiting: task.OpenCheckpointID != nil}, false
}

// answer records the message as the answer to the task's open question and
// returns what to say; "" when it is no answer.
func (t *Threads) answer(ctx context.Context, ch conversation.Channel, msg conversation.ChannelMessage, task *persistence.Task,
	notice *persistence.TaskChatMessage, ours, inThread bool) string {
	text := ownWords(msg)
	speaker := ch.Name() + ":" + msg.SpeakerID
	mayAnswer := ours && msg.SpeakerID != "" && chatorigin.StartedBy(ctx, task, t.Tasks, t.Audit, speaker)
	older := notice.CheckpointID != *task.OpenCheckpointID
	if inThread && (older || !mayAnswer || !msg.Typed || !t.isOption(ctx, task, text)) {
		return "" // a talk in a thread, not a reply to the question
	}
	switch {
	case !mayAnswer:
		return notYours
	case older:
		return steering.OlderQuestion
	case !msg.Typed:
		return notTyped
	}
	ack, err := steering.NewAnswerer(t.Messages, t.Tasks, t.Waker, t.Teardown).AnswerInWords(ctx, task, text, speaker, "slack_reply",
		map[string]any{"session_id": msg.SessionID, "message_id": msg.ID})
	if err != nil && !errors.Is(err, steering.ErrNoOpenCheckpoint) {
		t.Notices.Log.Error().Err(err).Str("task_id", task.ID).Msg("taskreply: an answer could not be recorded")
	}
	return ack
}

func (t *Threads) isOption(ctx context.Context, task *persistence.Task, text string) bool {
	cp, err := t.Messages.GetOpenCheckpoint(ctx, task.ID)
	return err == nil && cp != nil && steering.ExactChoice(cp.Metadata, text) != ""
}

func (t *Threads) say(ctx context.Context, ch conversation.Channel, msg conversation.ChannelMessage, text string) {
	if _, err := conversation.SendDisclosed(ctx, t.Disclosure, ch, conversation.ChannelMessage{Source: ch.Name(), SessionID: msg.SessionID, Text: text}, false); err != nil {
		t.Notices.Log.Warn().Err(err).Str("channel", ch.Name()).Msg("taskreply: a reply to a person could not be sent")
	}
}

// ownWords is the text without the mention of the assistant that starts it in a
// shared channel, and with the characters as typed.
func ownWords(msg conversation.ChannelMessage) string {
	text := strings.TrimSpace(msg.Text)
	if bot := msg.ChannelSpecific[conversation.ChannelSpecificBotUserID]; bot != "" {
		text = strings.TrimSpace(strings.TrimPrefix(text, "<@"+bot+">"))
	}
	return strings.NewReplacer("&lt;", "<", "&gt;", ">", "&amp;", "&").Replace(text)
}
