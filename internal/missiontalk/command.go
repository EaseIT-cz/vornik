package missiontalk

import (
	"context"
	"fmt"
	"strings"

	"vornik.io/vornik/internal/conversation"
	"vornik.io/vornik/internal/missions"
	"vornik.io/vornik/internal/persistence"
)

// word is the command of a channel. Slack's client keeps every message that
// opens with a slash for itself.
func word(channel string) string {
	if channel == "slack" {
		return "mission"
	}
	return "/mission"
}

func usage(channel string) string {
	w := word(channel)
	return fmt.Sprintf("%s (all missions), %s status, %s pause, %s resume, %s stop, %s leave", w, w, w, w, w, w)
}

// command reads "/mission …". The bare word "mission" is a command only in
// Slack, and only in one of the exact forms, because it is also how a sentence
// can begin.
func command(channel, text string) (args []string, ok bool) {
	fields := strings.Fields(text)
	if len(fields) == 0 {
		return nil, false
	}
	first, _, _ := strings.Cut(strings.ToLower(fields[0]), "@") // Telegram's /mission@bot
	args = fields[1:]
	if len(args) > 0 {
		args[0] = strings.ToLower(args[0])
	}
	if first == "/mission" {
		return args, true
	}
	return args, channel == "slack" && first == "mission" && known(args)
}

func known(args []string) bool {
	switch len(args) {
	case 0:
		return true
	case 1:
		return strings.HasPrefix(args[0], "msn_") || args[0] == "status" || args[0] == "pause" || args[0] == "resume" || args[0] == "stop" || args[0] == "leave"
	}
	return len(args) == 2 && args[0] == "stop" && strings.HasPrefix(args[1], "msn_")
}

func (t *Talk) command(ctx context.Context, c chat, args []string, about *persistence.MissionChatMessage) {
	if !known(args) {
		t.say(ctx, c, "I do not know this command. Nothing was sent to a mission. You can use: "+usage(c.ch.Name()))
		return
	}
	live, err := t.live(ctx, c, "")
	if err != nil {
		t.fail(ctx, c, err)
		return
	}
	if len(args) == 0 {
		t.list(ctx, c, live, about)
		return
	}
	confirmed := len(args) == 2 // "stop <id>": the id says that it is meant
	var id string
	switch {
	case confirmed:
		id = args[1]
	case strings.HasPrefix(args[0], "msn_"):
		id = args[0]
	case about != nil:
		id = about.MissionID
	case len(live) == 1:
		id = live[0].ID
	case len(live) == 0:
		t.say(ctx, c, "There is no live mission that you can steer from this chat.")
		return
	default:
		t.say(ctx, c, "Which mission? Choose one first: "+word(c.ch.Name()))
		return
	}
	m, err := t.steerable(ctx, c, id)
	if err != nil {
		t.fail(ctx, c, err)
		return
	}
	switch args[0] {
	case "status":
		t.status(ctx, c, m)
	case "pause":
		t.change(ctx, c, m, missions.ActionPause, "paused. It starts nothing new; jobs that run finish. To go on: "+word(c.ch.Name())+" resume",
			"not running, so there is nothing to pause")
	case "resume":
		t.change(ctx, c, m, missions.ActionResume, "going on", "not paused")
	case "stop":
		if confirmed {
			t.stop(ctx, c, m)
			return
		}
		t.sayOf(ctx, c, m, "", "End the mission "+title(m)+"? This is final, and its open jobs are cancelled. Tap the button, or send: "+
			word(c.ch.Name())+" stop "+m.ID, [][]conversation.MessageButton{{{Label: "End it for good", CallbackData: conversation.MissionButton + "stop:" + m.ID}}})
	default:
		t.bind(ctx, c, m)
	}
}

func (t *Talk) list(ctx context.Context, c chat, live []*persistence.Mission, about *persistence.MissionChatMessage) {
	if len(live) == 0 {
		t.say(ctx, c, "There is no live mission that you can steer from this chat. You talk to the project's assistant.")
		return
	}
	text := t.lines(live, c.ch.Name())
	for _, m := range live {
		if about != nil && about.MissionID == m.ID {
			text += "\nThis chat is about: " + title(m) + ". Back to the project's assistant: " + word(c.ch.Name()) + " leave"
		}
	}
	t.sayWith(ctx, c, text+"\nWhom do you want to talk to?", talkButtons(live))
}

func (t *Talk) bind(ctx context.Context, c chat, m *persistence.Mission) {
	if m.Status == persistence.MissionStopped {
		t.say(ctx, c, "The mission "+title(m)+" is stopped, so nobody reads there any more.")
		return
	}
	err := t.Store.BindChat(ctx, persistence.MissionChat{Channel: c.ch.Name(), SessionID: c.session, MissionID: m.ID, BoundBy: c.who.Account, CreatedAt: t.Now()})
	if err != nil {
		t.fail(ctx, c, err)
		return
	}
	w := word(c.ch.Name())
	text := fmt.Sprintf("You talk to the mission %s now (project %s, %s). What you type here goes to it word for word.\nBack to the project's assistant: %s leave\nAlso: %s status, %s pause, %s stop",
		title(m), m.ProjectID, t.state(m), w, w, w, w)
	t.sayWithQuestion(ctx, c, m, text)
}

func (t *Talk) status(ctx context.Context, c chat, m *persistence.Mission) {
	d, err := t.Missions.Show(ctx, m.ProjectID, m.ID)
	if err != nil {
		t.fail(ctx, c, err)
		return
	}
	text := fmt.Sprintf("Mission %s (project %s): %s.\nOpen jobs: %d. Tokens today: %d of %d.\nMore: %s",
		title(m), m.ProjectID, t.state(m), len(d.OpenTasks), d.TokensToday, m.DailyTokenLimit, t.page(m))
	t.sayWithQuestion(ctx, c, m, text)
}

// sayWithQuestion adds the question the mission waits with, and its choices.
func (t *Talk) sayWithQuestion(ctx context.Context, c chat, m *persistence.Mission, text string) {
	question := openQuestion(m)
	if question != "" {
		text += "\n\n" + t.questionText(m)
	}
	t.sayOf(ctx, c, m, question, text, answerButtons(m))
}

// questionText is the question as a chat shows it.
func (t *Talk) questionText(m *persistence.Mission) string {
	text := missions.WithoutError(m.Notice)
	if strings.HasPrefix(text, missions.OutsideWarning) {
		text = missions.PlainText(text)
	}
	return "It asks:\n" + t.cut(m, text, maxQuestionChars)
}

// cut shortens a long text and says where the rest is.
func (t *Talk) cut(m *persistence.Mission, text string, limit int) string {
	if short := shorten(text, limit); short != text {
		return short + "\n\nThe whole text: " + t.page(m)
	}
	return text
}

func (t *Talk) change(ctx context.Context, c chat, m *persistence.Mission, kind, done, not string) {
	out, err := t.act(ctx, c, m, missions.Action{Kind: kind})
	switch {
	case err != nil:
		t.fail(ctx, c, err)
	case out.Changed:
		t.sayOf(ctx, c, m, "", "The mission "+title(m)+" is "+done+".", nil)
	default:
		t.sayOf(ctx, c, m, "", "The mission "+title(m)+" is "+not+". It "+t.state(out.Mission)+".", nil)
	}
}

func (t *Talk) stop(ctx context.Context, c chat, m *persistence.Mission) {
	out, err := t.act(ctx, c, m, missions.Action{Kind: missions.ActionStop})
	if err != nil {
		t.fail(ctx, c, err)
		return
	}
	text := "The mission " + title(m) + " was stopped already."
	if out.Changed {
		text = "The mission " + title(m) + " is ended, and its open jobs are cancelled."
		if out.Note != "" {
			text = out.Note
		}
	}
	bound, err := t.Store.BoundChat(ctx, c.ch.Name(), c.session)
	if err == nil && bound.MissionID == m.ID {
		if err = t.Leave(ctx, c.ch, c.session); err == nil {
			text += " You talk to the project's assistant again."
		}
	}
	t.say(ctx, c, text)
}
