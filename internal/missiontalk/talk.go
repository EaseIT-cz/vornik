// Package missiontalk lets a person talk to a mission from a chat (GitHub
// #1378; LLD https://docs.vornik.io, 10.30): one
// mechanism for every channel that knows who is an administrator. No model
// stands between the person and the mission.
package missiontalk

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog"

	"vornik.io/vornik/internal/aidisclosure"
	"vornik.io/vornik/internal/authz"
	"vornik.io/vornik/internal/conversation"
	"vornik.io/vornik/internal/missions"
	"vornik.io/vornik/internal/persistence"
)

// Talk implements conversation.MissionTalk.
type Talk struct {
	Missions *missions.Service
	Store    persistence.MissionRepository
	// Alert sends a mission's own message to the project's operators and calls
	// sent for each chat that got it.
	Alert func(ctx context.Context, projectID, subject, body string, buttons [][]conversation.MessageButton, sent func(channel, sessionID, messageID string)) error
	// Channels finds the channel an answer goes out on.
	Channels   conversation.NamedChannelResolver
	Disclosure *aidisclosure.Service
	// Origin is the console's public address, "" when none is configured.
	Origin string
	Now    func() time.Time
	Log    zerolog.Logger

	mu sync.Mutex
	// after holds back an answer that could not be sent.
	after map[string]time.Time
}

var _ conversation.MissionTalk = (*Talk)(nil)

const (
	maxListed     = 8  // missions with a button
	maxGoalChars  = 60 // of a mission's goal, where it names the mission
	maxLabelChars = 40
	markChars     = 8 // of a question's mark, in a button
	// Slack takes 3,000 characters in a message with buttons.
	maxAnswerChars   = 1_500
	maxQuestionChars = 1_000
)

const (
	groupRefusal = "A mission is steered in a private chat with me or on its page, because its answers are for administrators. Nothing was sent."
	adminRefusal = "Only an administrator steers a mission, and I could not confirm that this chat is linked to an administrator's account. Nothing was sent. To link it, make a link code under My account in the console."
	lookupFailed = "I could not read whether this chat talks to a mission, so I did nothing with your message. Please send it again in a moment."
	notTyped     = "Nothing was sent to the mission: it only gets what you type here yourself, not a forwarded message, a quotation or a file. Please write it in your own words."
	goneText     = "There is no such mission that you can steer from this chat. Nothing was sent."
	olderText    = "The mission no longer waits for the answer to this question. Nothing was sent."
)

// chat is one inbound message with what every step needs.
type chat struct {
	ch  conversation.Channel
	msg conversation.ChannelMessage
	who conversation.MissionSpeaker
	// session is where the chat is bound and answered; reply is where this
	// message is confirmed.
	session, reply string
}

func (t *Talk) open(ctx context.Context, ch conversation.Channel, msg conversation.ChannelMessage) (chat, bool) {
	steerable, ok := ch.(conversation.MissionChannel)
	if !ok || msg.SpeakerID == "" {
		return chat{}, false
	}
	return chat{ch: ch, msg: msg, who: steerable.MissionSteerer(ctx, msg), session: homeSession(msg.SessionID), reply: msg.SessionID}, true
}

// A Slack session is "<team>/<channel>#<thread>". A slash command has a session
// of its own and belongs to the top level of its channel.
const topLevel = "#main"

func homeSession(session string) string {
	if place, thread, ok := strings.Cut(session, "#"); ok && strings.HasPrefix(thread, "slash:") {
		return place + topLevel
	}
	return session
}

// sessions are the places where a message's chat can be bound: its thread, and
// the top level, which holds for every thread that is not bound itself.
func sessions(session string) []string {
	if top := place(session) + topLevel; strings.Contains(session, "#") && session != top {
		return []string{session, top}
	}
	return []string{session}
}

// place is the chat without its thread. Message ids are unique within it.
func place(session string) string {
	p, _, _ := strings.Cut(session, "#")
	return p
}

func (c chat) refusal() string {
	switch {
	case !c.who.Private:
		return groupRefusal
	case c.who.Account == "":
		return adminRefusal
	}
	return ""
}

func (c chat) reaches(projectID string) bool {
	return authz.ScopeAllows(c.who.Projects, projectID)
}

// Take implements conversation.MissionTalk.
func (t *Talk) Take(ctx context.Context, ch conversation.Channel, msg conversation.ChannelMessage) bool {
	c, ok := t.open(ctx, ch, msg)
	if !ok {
		return false
	}
	args, isCommand := command(ch.Name(), msg.Text)
	about, bound, err := t.target(ctx, c)
	if err != nil {
		t.Log.Error().Err(err).Str("channel", ch.Name()).Msg("missiontalk: could not read which mission a chat talks to")
		if c.refusal() != "" && !isCommand {
			return false // whoever may not steer cannot have meant a mission
		}
		t.say(ctx, c, lookupFailed)
		return true
	}
	if !isCommand && about == nil {
		return false
	}
	if isCommand && len(args) == 1 && args[0] == "leave" { // gives a right back, so it needs none
		t.leave(ctx, c)
		return true
	}
	if why := c.refusal(); why != "" {
		if bound {
			why += " To talk to the project's assistant again: " + word(ch.Name()) + " leave"
		}
		t.say(ctx, c, why)
		return true
	}
	if !msg.Typed {
		text, buttons := untyped(msg)
		t.sayWith(ctx, c, text, buttons)
		return true
	}
	if isCommand {
		t.command(ctx, c, args, about)
		return true
	}
	if strings.HasPrefix(strings.TrimSpace(msg.Text), "/") {
		t.say(ctx, c, "I do not know this command, and I did not send it to the mission. Commands of the mission: "+usage(ch.Name()))
		return true
	}
	t.send(ctx, c, about, ownWords(ch.Name(), msg.Text), msg.ID)
	return true
}

// target is the mission a message is about: the one that sent the message it
// replies to, else the one the chat is bound to.
func (t *Talk) target(ctx context.Context, c chat) (about *persistence.MissionChatMessage, bound bool, err error) {
	for _, id := range []string{c.msg.InReplyTo, c.msg.ThreadID} {
		if id == "" {
			continue
		}
		m, err := t.Store.ChatMessage(ctx, c.ch.Name(), place(c.session), id)
		if err == nil || !errors.Is(err, persistence.ErrNotFound) {
			return m, false, err
		}
	}
	for _, session := range sessions(c.session) {
		b, err := t.Store.BoundChat(ctx, c.ch.Name(), session)
		if err == nil {
			return &persistence.MissionChatMessage{MissionID: b.MissionID}, true, nil
		}
		if !errors.Is(err, persistence.ErrNotFound) {
			return nil, false, err
		}
	}
	return nil, false, nil
}

// untyped refuses words that are not surely the person's own. A transcript is
// shown, to copy; the button keeps the channel from speaking it.
func untyped(msg conversation.ChannelMessage) (string, [][]conversation.MessageButton) {
	if msg.ChannelSpecific["voice.inbound"] == "true" && strings.TrimSpace(msg.Text) != "" {
		return "Nothing was sent to the mission: speech can be misheard, so it only gets typed words. This is what I understood, to copy and correct:\n\n" + msg.Text,
			[][]conversation.MessageButton{{{Label: "Talk to the assistant", CallbackData: conversation.MissionButton + "leave:"}}}
	}
	return notTyped, nil
}

// ownWords undoes what the channel did to the characters of a typed text.
func ownWords(channel, text string) string {
	if channel == "slack" {
		return strings.NewReplacer("&lt;", "<", "&gt;", ">", "&amp;", "&").Replace(text)
	}
	return text
}

// send puts the person's words into the mission's inbox.
func (t *Talk) send(ctx context.Context, c chat, about *persistence.MissionChatMessage, text, messageID string) {
	m, err := t.steerable(ctx, c, about.MissionID)
	if err != nil {
		t.fail(ctx, c, err)
		return
	}
	if m.Status == persistence.MissionStopped {
		t.say(ctx, c, "This mission is stopped and reads nothing more. Nothing was sent. To talk to the project's assistant: "+word(c.ch.Name())+" leave")
		return
	}
	failing := m.State(t.Now()).Kind == persistence.MissionStateFailing
	delay := ""
	if !failing { // else the message makes it try now, and late tells when that fails
		delay = t.delay(m, c.ch.Name())
	}
	added, err := t.act(ctx, c, m, missions.Action{Kind: missions.ActionSay, Text: text, Question: about.Question,
		Chat: &persistence.MissionChatReply{Reference: "chat:" + c.ch.Name() + ":" + c.session + ":" + messageID, Channel: c.ch.Name(),
			SessionID: c.session, Speaker: c.msg.SpeakerID, Author: c.who.Account, Told: delay != ""}})
	if err != nil {
		t.fail(ctx, c, err)
		return
	}
	if !added.Changed {
		return // the channel delivered it twice
	}
	switch {
	case delay != "":
	case m.LeaseExpiresAt != nil && m.LeaseExpiresAt.After(t.Now()):
		delay = "It is in the middle of a step and reads this after it."
	case failing:
		delay = missions.SaidNotes[persistence.MissionStateFailing]
	default:
		delay = "Its answer comes here."
	}
	t.sayOf(ctx, c, m, "", "Sent to the mission "+title(m)+". "+delay, nil)
}

// act is one action of a person, on the same path as the mission's page.
func (t *Talk) act(ctx context.Context, c chat, m *persistence.Mission, a missions.Action) (missions.Outcome, error) {
	out, err := t.Missions.Act(ctx, m.ProjectID, m.ID, a)
	t.Log.Info().Err(err).Str("mission_id", m.ID).Str("action", a.Kind).Str("by", c.who.Account).Str("channel", c.ch.Name()).
		Bool("changed", out.Changed).Msg("missiontalk: a person steered a mission from a chat")
	return out, err
}

// steerable reads a mission the person may steer from this chat;
// persistence.ErrNotFound covers "no such" and "not yours" alike.
func (t *Talk) steerable(ctx context.Context, c chat, id string) (*persistence.Mission, error) {
	m, err := t.Store.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if !c.reaches(m.ProjectID) {
		return nil, persistence.ErrNotFound
	}
	return m, nil
}

func (t *Talk) fail(ctx context.Context, c chat, err error) { t.say(ctx, c, t.failure(err)) }

func (t *Talk) failure(err error) string {
	switch {
	case errors.Is(err, persistence.ErrNotFound):
		return goneText
	case errors.Is(err, persistence.ErrMissionStopped):
		return "The mission is stopped. Nothing was sent."
	case errors.Is(err, missions.ErrQuestionChanged):
		return "The mission asks something newer now. Nothing was sent: please answer its latest question."
	case errors.Is(err, missions.ErrInvalid):
		return "Nothing was sent: " + strings.TrimPrefix(err.Error(), missions.ErrInvalid.Error()+": ") + "."
	}
	t.Log.Error().Err(err).Msg("missiontalk: an action from a chat failed")
	return "That did not work, and I do not know whether the mission got it. Look at its page before you repeat it."
}

// Leave implements conversation.MissionTalk.
func (t *Talk) Leave(ctx context.Context, ch conversation.Channel, sessionID string) error {
	_, err := t.unbind(ctx, ch, homeSession(sessionID))
	return err
}

func (t *Talk) unbind(ctx context.Context, ch conversation.Channel, session string) (was bool, err error) {
	for _, s := range sessions(session) {
		one, err := t.Store.UnbindChat(ctx, ch.Name(), s)
		if err != nil {
			return was, err
		}
		was = was || one
	}
	return was, nil
}

func (t *Talk) leave(ctx context.Context, c chat) {
	was, err := t.unbind(ctx, c.ch, c.session)
	switch {
	case err != nil:
		t.fail(ctx, c, err)
	case was:
		t.say(ctx, c, "You talk to the project's assistant again. The mission goes on.")
	default:
		t.say(ctx, c, "You talk to the project's assistant.")
	}
}

// Offer implements conversation.MissionTalk.
func (t *Talk) Offer(ctx context.Context, ch conversation.Channel, msg conversation.ChannelMessage, projectID string) {
	c, ok := t.open(ctx, ch, msg)
	if !ok || c.refusal() != "" || !c.reaches(projectID) {
		return
	}
	live, err := t.live(ctx, c, projectID)
	if err != nil {
		t.Log.Error().Err(err).Str("project_id", projectID).Msg("missiontalk: could not look for a project's missions")
		return
	}
	if len(live) == 0 {
		return
	}
	text := "This project has a mission: "
	if len(live) > 1 {
		text = "This project has missions:\n"
	}
	t.sayWith(ctx, c, text+t.lines(live, ch.Name())+"\nYou talk to the project's assistant now. Do you want to talk to a mission instead?",
		append(talkButtons(live), []conversation.MessageButton{{Label: "Stay with the assistant", CallbackData: conversation.MissionButton + "leave:"}}))
}

// live lists the missions that have not ended, "" for every project the person
// reaches here.
func (t *Talk) live(ctx context.Context, c chat, projectID string) ([]*persistence.Mission, error) {
	all, err := t.Store.ListAll(ctx)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(all, func(m *persistence.Mission) bool {
		return m.Status == persistence.MissionStopped || !c.reaches(m.ProjectID) || projectID != "" && m.ProjectID != projectID
	}), nil
}

func (t *Talk) lines(live []*persistence.Mission, channel string) string {
	var b strings.Builder
	for _, m := range live[:min(maxListed, len(live))] {
		fmt.Fprintf(&b, "%s in %s: %s\n", title(m), m.ProjectID, t.state(m))
	}
	if more := len(live) - maxListed; more > 0 {
		fmt.Fprintf(&b, "%d more: %s <id>, with the id from its page\n", more, word(channel))
	}
	return b.String()
}

func talkButtons(live []*persistence.Mission) (rows [][]conversation.MessageButton) {
	for _, m := range live[:min(maxListed, len(live))] {
		rows = append(rows, []conversation.MessageButton{{Label: "Talk to: " + shorten(goal(m), maxLabelChars), CallbackData: conversation.MissionButton + "talk:" + m.ID}})
	}
	return rows
}

// Press implements conversation.MissionTalk.
func (t *Talk) Press(ctx context.Context, ch conversation.Channel, msg conversation.ChannelMessage, data string) string {
	c, ok := t.open(ctx, ch, msg)
	if !ok {
		return goneText
	}
	action, payload, _ := strings.Cut(strings.TrimPrefix(data, conversation.MissionButton), ":")
	if action == "leave" {
		t.leave(ctx, c)
		return ""
	}
	if why := c.refusal(); why != "" {
		return why
	}
	id, rest, _ := strings.Cut(payload, ":")
	m, err := t.steerable(ctx, c, id)
	if err != nil {
		return t.failure(err)
	}
	switch action {
	case "talk":
		t.bind(ctx, c, m)
	case "stop":
		t.stop(ctx, c, m)
	case "answer":
		number, mark, _ := strings.Cut(rest, ":")
		n, err := strconv.Atoi(number)
		answers := missions.QuestionOf(m.Notice).Answers
		if m.Status != persistence.MissionWaitingOperator || mark != missions.QuestionMark(m)[:markChars] || err != nil || n < 1 || n > len(answers) {
			return olderText
		}
		t.send(ctx, c, &persistence.MissionChatMessage{MissionID: m.ID, Question: missions.QuestionMark(m)},
			fmt.Sprintf("I choose answer %d of your question: %q", n, answers[n-1]), msg.ID+":"+number)
	default:
		return olderText
	}
	return ""
}

// answerButtons are the choices of the question a mission waits with. A
// question that may repeat outside text has none: a tap would send an outsider's
// words in the operator's name.
func answerButtons(m *persistence.Mission) (rows [][]conversation.MessageButton) {
	if m.Status != persistence.MissionWaitingOperator || strings.HasPrefix(m.Notice, missions.OutsideWarning) {
		return nil
	}
	for i, a := range missions.QuestionOf(m.Notice).Answers {
		rows = append(rows, []conversation.MessageButton{{Label: fmt.Sprintf("%d. %s", i+1, shorten(a, maxLabelChars)),
			CallbackData: fmt.Sprintf("%sanswer:%s:%d:%s", conversation.MissionButton, m.ID, i+1, missions.QuestionMark(m)[:markChars])}})
	}
	return rows
}

func openQuestion(m *persistence.Mission) (mark string) {
	if m.Status == persistence.MissionWaitingOperator && m.Notice != "" {
		return missions.QuestionMark(m)
	}
	return ""
}

func goal(m *persistence.Mission) string {
	g, _, _ := strings.Cut(strings.TrimSpace(m.Charter), "\n")
	return g
}

func title(m *persistence.Mission) string { return "“" + shorten(goal(m), maxGoalChars) + "”" }

func shorten(text string, limit int) string {
	if in := []rune(text); len(in) > limit {
		return strings.TrimSpace(string(in[:limit-1])) + "…"
	}
	return text
}

func (t *Talk) page(m *persistence.Mission) string {
	if t.Origin == "" {
		return "the mission's page in the console"
	}
	return strings.TrimRight(t.Origin, "/") + "/ui/missions/" + url.PathEscape(m.ProjectID) + "/" + url.PathEscape(m.ID)
}

// state says in a few words what the mission does.
func (t *Talk) state(m *persistence.Mission) string {
	switch state := m.State(t.Now()); state.Kind {
	case persistence.MissionStateStopped:
		return "stopped"
	case persistence.MissionStatePaused:
		return "paused"
	case persistence.MissionStateAsks:
		return "waits for your answer"
	case persistence.MissionStateFailing:
		return "is held up. " + strings.TrimSuffix(state.Failing, ".")
	case persistence.MissionStateThinks:
		return "is thinking"
	case persistence.MissionStateLimit:
		return "sleeps at a limit until " + persistence.MissionClock(*state.Until)
	case persistence.MissionStateSleeps:
		return "waits for its jobs, or until " + persistence.MissionClock(*state.Until)
	}
	return "active"
}

// delay says why an answer takes a while, "" when nothing holds it back.
func (t *Talk) delay(m *persistence.Mission, channel string) string {
	switch state := m.State(t.Now()); {
	case state.Kind == persistence.MissionStatePaused:
		return "It is paused and reads this when you resume it: " + word(channel) + " resume"
	case state.Kind == persistence.MissionStateFailing && state.Until != nil:
		return state.Failing + " Your message is kept, and it answers when that works."
	case state.Kind == persistence.MissionStateLimit:
		return "It has reached a limit and sleeps until " + persistence.MissionClock(*state.Until) + ". It answers after that."
	}
	return ""
}

func (t *Talk) say(ctx context.Context, c chat, text string) { t.sayWith(ctx, c, text, nil) }

func (t *Talk) sayWith(ctx context.Context, c chat, text string, buttons [][]conversation.MessageButton) {
	if _, err := t.post(ctx, c.ch, c.reply, text, buttons); err != nil {
		t.Log.Warn().Err(err).Str("channel", c.ch.Name()).Msg("missiontalk: a reply to a person could not be sent")
	}
}

// sayOf is sayWith for a message that a person can reply to.
func (t *Talk) sayOf(ctx context.Context, c chat, m *persistence.Mission, question, text string, buttons [][]conversation.MessageButton) {
	id, err := t.post(ctx, c.ch, c.reply, text, buttons)
	if err != nil {
		t.Log.Warn().Err(err).Str("channel", c.ch.Name()).Str("mission_id", m.ID).Msg("missiontalk: a reply to a person could not be sent")
		return
	}
	t.remember(ctx, c.ch.Name(), c.reply, id, m.ID, question)
}

func (t *Talk) post(ctx context.Context, ch conversation.Channel, session, text string, buttons [][]conversation.MessageButton) (string, error) {
	return conversation.SendDisclosed(ctx, t.Disclosure, ch, conversation.ChannelMessage{Source: ch.Name(), SessionID: session, Text: text, Buttons: buttons}, false)
}

func (t *Talk) remember(ctx context.Context, channel, session, messageID, missionID, question string) {
	if messageID == "" {
		return
	}
	err := t.Store.RememberChatMessage(ctx, persistence.MissionChatMessage{Channel: channel, Chat: place(session), MessageID: messageID,
		MissionID: missionID, Question: question, CreatedAt: t.Now()})
	if err != nil {
		t.Log.Error().Err(err).Str("mission_id", missionID).Msg("missiontalk: a mission's message was not remembered; a reply to it will not reach the mission")
	}
}
