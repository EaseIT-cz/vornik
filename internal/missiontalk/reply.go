package missiontalk

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"vornik.io/vornik/internal/conversation"
	"vornik.io/vornik/internal/missions"
	"vornik.io/vornik/internal/persistence"
)

const (
	retryAfter = 5 * time.Minute
	// maxAnswerAge: an older answer is not sent any more.
	maxAnswerAge = 48 * time.Hour
)

// noticeSubject reads the mission's id from the subject of its own messages.
// The daemon writes that line; nothing of a model is in it.
var noticeSubject = regexp.MustCompile(`^(?:(Mission)|\S+ of mission) (msn_\S+) in project `)

// Notify sends what a mission says on its own (missions.Deps.Notify), with the
// question's choices as buttons, and remembers the message, so that a reply to
// it reaches the mission.
func (t *Talk) Notify(ctx context.Context, projectID, subject, body string) error {
	var m *persistence.Mission
	question := ""
	var buttons [][]conversation.MessageButton
	if found := noticeSubject.FindStringSubmatch(subject); found != nil {
		var err error
		if m, err = t.Store.Get(ctx, found[2]); err != nil {
			t.Log.Error().Err(err).Str("mission_id", found[2]).Msg("missiontalk: a mission's message goes out without buttons, and a reply to it will not reach the mission")
			m = nil
		} else if found[1] != "" {
			question, buttons = openQuestion(m), answerButtons(m)
		}
	}
	return t.Alert(ctx, projectID, subject, body, buttons, func(channel, sessionID, messageID string) {
		if m != nil {
			t.remember(ctx, channel, sessionID, messageID, m.ID, question)
		}
	})
}

// SendReplies sends the answers owed to chats (missions.Deps.Replies). A
// restart between the sending and its mark sends twice, and loses nothing.
func (t *Talk) SendReplies(ctx context.Context) {
	open, err := t.Store.OpenChatReplies(ctx, t.Now().Add(-maxAnswerAge))
	if err != nil {
		t.Log.Error().Err(err).Msg("missiontalk: could not read the answers to send")
		return
	}
	// One turn can have read several messages from one chat: one answer.
	groups := map[string][]persistence.MissionChatReply{}
	var order []string
	for _, r := range open {
		key := fmt.Sprintf("late:%d", r.ID)
		if r.ReadySeq != nil {
			key = fmt.Sprintf("%s|%s|%s|%d", r.MissionID, r.Channel, r.SessionID, *r.ReadySeq)
		}
		if len(groups[key]) == 0 {
			order = append(order, key)
		}
		groups[key] = append(groups[key], r)
	}
	for _, key := range order {
		if t.held(key) {
			continue
		}
		send := t.answer
		if groups[key][0].ReadySeq == nil {
			send = t.late
		}
		if err := send(ctx, groups[key]); err != nil {
			t.hold(key)
			t.Log.Warn().Err(err).Str("mission_id", groups[key][0].MissionID).Dur("retry_in", retryAfter).Msg("missiontalk: an answer could not be sent to its chat")
		}
	}
}

func (t *Talk) held(key string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.Now().Before(t.after[key]) {
		return true
	}
	delete(t.after, key)
	return false
}

func (t *Talk) hold(key string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.after == nil {
		t.after = map[string]time.Time{}
	}
	t.after[key] = t.Now().Add(retryAfter)
}

var errNoReader = errors.New("no channel owns the chat, or the person in it is no confirmed administrator now")

// to is the chat of a reply. The person is checked again: what a mission says
// is for administrators, and hours may have passed.
func (t *Talk) to(ctx context.Context, r persistence.MissionChatReply, m *persistence.Mission) (chat, error) {
	ch := conversation.ResolveForSession(t.Channels, r.Channel, r.SessionID)
	if ch == nil {
		return chat{}, errNoReader
	}
	c, ok := t.open(ctx, ch, conversation.ChannelMessage{Source: r.Channel, SessionID: r.SessionID, SpeakerID: r.Speaker})
	if !ok || c.refusal() != "" || !c.reaches(m.ProjectID) {
		return chat{}, errNoReader
	}
	return c, nil
}

// late tells a person once why their answer takes a while.
func (t *Talk) late(ctx context.Context, waiting []persistence.MissionChatReply) error {
	r := waiting[0]
	m, err := t.Store.Get(ctx, r.MissionID)
	if err != nil {
		return err
	}
	why := t.delay(m, r.Channel)
	if why == "" {
		return nil // it is on its way
	}
	c, err := t.to(ctx, r, m)
	if err != nil {
		return err
	}
	if _, err := t.post(ctx, c.ch, c.reply, "The mission "+title(m)+" has not answered yet. "+why, nil); err != nil {
		return err
	}
	return t.Store.MarkChatReplyTold(ctx, r.ID)
}

func (t *Talk) answer(ctx context.Context, ready []persistence.MissionChatReply) error {
	r := ready[0]
	ids := make([]int64, 0, len(ready))
	for _, one := range ready {
		ids = append(ids, one.ID)
	}
	m, err := t.Store.Get(ctx, r.MissionID)
	if err != nil {
		return err
	}
	msgs, err := t.Store.Messages(ctx, r.MissionID)
	if err != nil {
		return err
	}
	text := lastAnswer(msgs, *r.ReadySeq)
	question := openQuestion(m)
	if question != "" {
		// Only since the person wrote: a mission can ask the same thing again.
		shown, err := t.Store.QuestionShown(ctx, m.ID, r.Channel, place(r.SessionID), question, r.CreatedAt)
		if err != nil {
			return err
		}
		if shown {
			question = ""
			if text == "" { // the question was the answer
				return t.Store.MarkChatRepliesDelivered(ctx, ids, t.Now())
			}
		}
	}
	c, err := t.to(ctx, r, m)
	if err != nil {
		return err
	}
	if text, err = t.compose(ctx, m, text, question != ""); err != nil {
		return err
	}
	var buttons [][]conversation.MessageButton
	if question != "" {
		buttons = answerButtons(m)
	}
	id, err := t.post(ctx, c.ch, c.reply, text, buttons)
	if err != nil {
		return err
	}
	t.remember(ctx, r.Channel, r.SessionID, id, m.ID, question)
	return t.Store.MarkChatRepliesDelivered(ctx, ids, t.Now())
}

func (t *Talk) compose(ctx context.Context, m *persistence.Mission, answer string, withQuestion bool) (string, error) {
	text := "Mission " + title(m) + ":\n"
	switch {
	case answer != "":
		safe, outside, err := t.Missions.ForChat(ctx, m.ID, answer)
		if err != nil {
			return "", err
		}
		if outside {
			text += missions.AnswerWarning + "\n\n"
		}
		text += t.cut(m, safe, maxAnswerChars)
	case !withQuestion:
		text += "It has read your message and wrote no answer. It " + t.state(m) + ".\nMore: " + t.page(m)
	}
	if withQuestion {
		text += "\n\n" + t.questionText(m)
	}
	return text, nil
}

// lastAnswer is the last text the mission wrote after the operator's last words
// before upTo, the end of the turn that read them.
func lastAnswer(msgs []persistence.MissionMessage, upTo int64) (text string) {
	for _, m := range msgs {
		if m.Seq > upTo {
			break
		}
		switch m.Kind {
		case persistence.MissionMessageOperator:
			text = ""
		case persistence.MissionMessageAssistant:
			if s := strings.TrimSpace(m.Content); s != "" {
				text = s
			}
		}
	}
	return text
}
