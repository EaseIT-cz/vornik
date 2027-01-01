package telegram

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"

	"vornik.io/vornik/internal/conversation"
	"vornik.io/vornik/internal/dispatcher"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/secrets"
	"vornik.io/vornik/internal/taskcred"
	"vornik.io/vornik/internal/taskreply"
)

// What a message replies to (GitHub #1382;
// task-lifecycle-conversational-design.md section 20).

// repliedMessage is the message a person replied to.
type repliedMessage struct {
	ID   int64 `json:"message_id"`
	From struct {
		ID int64 `json:"id"`
	} `json:"from"`
	Text     string `json:"text,omitempty"`
	Caption  string `json:"caption,omitempty"`
	Document *struct {
		FileName string `json:"file_name,omitempty"`
	} `json:"document,omitempty"`
	// Any of these is set when the sender is not the one who wrote it.
	ForwardOrigin json.RawMessage `json:"forward_origin,omitempty"`
	ForwardDate   int64           `json:"forward_date,omitempty"`
	ViaBot        json.RawMessage `json:"via_bot,omitempty"`
	SenderChat    json.RawMessage `json:"sender_chat,omitempty"`
}

// messageQuote is the part of a message that the person marked.
type messageQuote struct {
	Text string `json:"text"`
}

// quotedMessage is what the update says about the message replied to, nil when
// there is no text to show.
func (b *Bot) quotedMessage(replied *repliedMessage, marked *messageQuote, speaker int64) *conversation.Quoted {
	q := &conversation.Quoted{}
	if replied != nil {
		q.Text = replied.Text
		if q.Text == "" {
			q.Text = replied.Caption
		}
		q.Text = taskcred.BeforeValues(q.Text)
		if replied.Document != nil && replied.Document.FileName != "" {
			q.Text = strings.TrimSpace(q.Text + "\nFile: " + replied.Document.FileName)
		}
		others := len(replied.ForwardOrigin) > 0 || replied.ForwardDate != 0 || len(replied.ViaBot) > 0 || len(replied.SenderChat) > 0
		switch id := replied.From.ID; {
		case others || id == 0:
		case id == b.ownID():
			q.Author = conversation.QuotedAssistant
		case id == speaker:
			q.Author = conversation.QuotedSpeaker
		}
	}
	if marked != nil && strings.TrimSpace(marked.Text) != "" {
		part := taskcred.BeforeValues(marked.Text)
		// A marked part of the text after a value's mark is not shown.
		if replied == nil || !strings.Contains(replied.Text, taskcred.Mark) || strings.Contains(q.Text, strings.TrimSpace(part)) {
			q.Text, q.Part = part, true
		}
	}
	if strings.TrimSpace(q.Text) == "" {
		return nil
	}
	return q
}

// ownID is the bot's user id, the part of its token before the colon; 0 when
// the token has another form.
func (b *Bot) ownID() int64 {
	head, _, _ := strings.Cut(b.config.Token, ":")
	id, _ := strconv.ParseInt(head, 10, 64)
	return id
}

// replyForModel is what the message replies to, without link codes and secrets.
// quotedMessage has cut off a value that the bot sent for a task.
func (b *Bot) replyForModel(ctx context.Context, msg *Message) (*conversation.Quoted, *conversation.AboutTask) {
	if msg.Quoted == nil {
		return nil, msg.About
	}
	q := *msg.Quoted
	q.Text = b.exposure.Scrub(ctx, "telegram", q.Text)
	if b.secretsDetector != nil {
		q.Text = string(secrets.Redact([]byte(q.Text), b.secretsDetector.Scan([]byte(q.Text))))
	}
	return &q, msg.About
}

// steeringText is what a message brings into a running turn, and the part of it
// that the person typed: "" when they typed none of it (GitHub #1818).
func (b *Bot) steeringText(ctx context.Context, msg *Message) (text, typed string) {
	text = strings.TrimSpace(b.exposure.Scrub(ctx, "telegram", msg.Text))
	if text == "" {
		return "", ""
	}
	if MessageToChannelMessage(msg).Typed {
		typed = text
	}
	cm := conversation.ChannelMessage{}
	cm.Quoted, cm.About = b.replyForModel(ctx, msg)
	if who := groupSender(msg); who != "" {
		text = "From: " + who + "\n\n" + text
	}
	return text + dispatcher.ReplyContext(cm), typed
}

// WithTaskNotices wires the record of messages about tasks; nil knows none.
func WithTaskNotices(n *taskreply.Notices) BotOption {
	return func(b *Bot) { b.taskNotices = n }
}

// rememberNotice records a completion or failure notice. A reply to it is for the
// assistant; it does not run the task again.
func (b *Bot) rememberNotice(ctx context.Context, chatID, messageID int64, taskID string) {
	b.taskNotices.Remember(ctx, persistence.TaskChatMessage{Channel: "telegram", Chat: strconv.FormatInt(chatID, 10),
		MessageID: strconv.FormatInt(messageID, 10), TaskID: taskID})
}

// takeTaskReply deals with a reply to a message about a task: it answers the
// question that the message asked while that is open, else it goes on to the
// assistant with the task named. True means done.
func (b *Bot) takeTaskReply(ctx context.Context, msg *Message) bool {
	notice, err := b.taskNotices.Find(ctx, "telegram", strconv.FormatInt(msg.ChatID, 10), strconv.FormatInt(msg.ReplyToMessageID, 10))
	if err != nil {
		b.logger.Error().Err(err).Int64("chat_id", msg.ChatID).Msg("telegram: could not read which task a reply is about")
		b.ackReply(ctx, msg, taskreply.Unreadable)
		return true
	}
	if notice == nil {
		return false
	}
	if b.taskRepo == nil {
		return false
	}
	task, err := b.taskRepo.Get(ctx, notice.TaskID)
	if err != nil || task == nil {
		return false
	}
	if notice.ToTask && task.OpenCheckpointID != nil && b.taskMessageRepo != nil {
		if !b.mayReplyToTask(ctx, msg, task) {
			return true
		}
		if handled, _ := b.answerOpenQuestion(ctx, msg, task, notice.CheckpointID); handled {
			return true
		}
	}
	if !b.UserCanAccessProject(msg.UserID, task.ProjectID) {
		return false
	}
	msg.About = &conversation.AboutTask{TaskID: task.ID, ProjectID: task.ProjectID, Waiting: task.OpenCheckpointID != nil}
	return false
}
