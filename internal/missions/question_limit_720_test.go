package missions

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #720 (design 10.32): "Questions a day: N" in a charter is a limit
// that Vornik keeps, and what was asked stays known with its answer.

const limitedCharter = "Watch the shop.\nQuestions a day: 1\nBe quiet."

func (w *world) say(id, text string) {
	w.t.Helper()
	require.NoError(w.t, w.svc.Say(w.ctx, id, text))
}

func TestQuestions720_NotMoreThanTheCharterAllows(t *testing.T) {
	w := newWorld(t)
	w.atNoon()
	m := w.start(StartParams{Charter: limitedCharter})
	w.model.then(ask("The oak desk is 30% off. Watch it?"))
	w.scan()
	require.Equal(t, persistence.MissionWaitingOperator, w.get(m.ID).Status)
	require.Contains(t, w.model.seen(), "questions left today: 1 of 1")

	w.say(m.ID, "No, it is too wide for the room.")
	w.model.then(ask("The pine desk is 20% off. Watch it?"), w.waitCall(6*time.Hour))
	w.scan()
	got := w.get(m.ID)
	require.Equal(t, persistence.MissionActive, got.Status, "the second question of the day reaches nobody")
	require.Contains(t, w.model.seen(), "Not done: this mission may ask 1 question(s) a day")
	require.NotContains(t, w.model.seen(), "questions left today: 1 of 1")
	require.Contains(t, w.model.seen(), "questions left today: 0 of 1")
	w.scan()
	require.Len(t, w.sent(), 1)

	w.pass(24 * time.Hour)
	w.model.then(ask("The pine desk is still 20% off. Watch it?"))
	w.scan()
	require.Equal(t, persistence.MissionWaitingOperator, w.get(m.ID).Status, "the next day has its own")
}

// The trial of 2026-12-25: refused a fourth question, the model sent the same
// suggestion as a report, so the limit limited nothing.
func TestQuestions720_ARefusedQuestionIsNoReport(t *testing.T) {
	w := newWorld(t)
	w.atNoon()
	m := w.start(StartParams{Charter: limitedCharter})
	w.model.then(ask("The oak desk is 30% off. Watch it?"))
	w.scan()
	w.say(m.ID, "Yes.")
	w.model.then(ask("The pine desk is 20% off. Watch it?"), report("The pine desk is 20% off."), w.waitCall(time.Hour))
	w.scan()
	require.Empty(t, w.reportsOf(m.ID))
	require.Contains(t, w.model.seen(), "a report does not take the place of one")
	w.pass(time.Hour + time.Minute)
	w.model.then(report("The oak desk is sold."), w.waitCall(time.Hour))
	w.scan()
	require.Len(t, w.reportsOf(m.ID), 1, "a result is still told")
}

// A summary of the conversation keeps the operator's words and loses the
// question they answered: "No" alone says nothing. The record has both.
func TestQuestions720_ANoStaysKnownWithItsReason(t *testing.T) {
	w := newWorld(t)
	w.atNoon()
	m := w.start(StartParams{Charter: limitedCharter})
	w.model.then(call(toolAsk, map[string]any{"question": "The oak desk is 30% off. Watch it?", "answers": []string{"Yes", "No"}, "details": "Seen in the shop."}))
	w.scan()
	w.say(m.ID, "No.")
	w.say(m.ID, "It is too wide.")
	w.model.then(w.waitCall(48 * time.Hour))
	w.scan()
	w.pass(48*time.Hour + time.Minute)
	w.window = 40_000
	w.talk(m, 36, 2_500)
	w.model.then(goodSummary("nothing yet"), ask("the oak desk is 30% off - watch it"), w.waitCall(time.Hour))
	w.scan()
	require.NotEmpty(t, w.get(m.ID).Summary)
	seen := w.model.seen()
	require.Contains(t, seen, "asked: The oak desk is 30% off. Watch it? | answer: No. It is too wide.")
	require.NotContains(t, seen, "Seen in the shop.", "the reasons stay in the conversation")
	require.Contains(t, seen, "Not done: you asked this already")
	require.Equal(t, persistence.MissionActive, w.get(m.ID).Status)
}

func TestQuestions720_AtMostThreeAnswers(t *testing.T) {
	w := newWorld(t)
	m := w.start(StartParams{Charter: limitedCharter})
	w.model.then(call(toolAsk, map[string]any{"question": "Watch it?", "answers": []string{"a", "b", "c", "d"}}), w.waitCall(time.Hour))
	w.scan()
	require.Contains(t, w.model.seen(), "at most 3 answers")
	require.Equal(t, persistence.MissionActive, w.get(m.ID).Status)
}

// A question the judge answered interrupted nobody.
func TestQuestions720_TheJudgesAnswerIsNoQuestionToThePerson(t *testing.T) {
	w := newWorld(t)
	w.atNoon()
	answers := []string{"I told you: oak only."}
	w.svc.Steer = func(context.Context, *persistence.Mission, []persistence.MissionMessage, string) (string, error) {
		if len(answers) == 0 {
			return "", fmt.Errorf("abstain")
		}
		a := answers[0]
		answers = answers[1:]
		return a, nil
	}
	m := w.start(StartParams{Charter: limitedCharter})
	// Both are scripted first: an answered question wakes the mission at once, and
	// on a slow host the same scan takes that turn too (Community release of
	// 2027-01-01).
	w.model.then(ask("Oak or pine?"), ask("The oak desk is 30% off. Watch it?"))
	w.scan()
	w.scan()
	require.Empty(t, answers, "the judge answered the first question")
	require.Equal(t, persistence.MissionWaitingOperator, w.get(m.ID).Status)
}

// Without the line nothing changes: a check-in may ask the same every week.
func TestQuestions720_OnlyWhereTheCharterSaysSo(t *testing.T) {
	w := newWorld(t)
	m := w.start(StartParams{Charter: "Ask me how it went. Few questions a day: at most 1."})
	for range 3 {
		w.model.then(ask("How did it go?"))
		w.scan()
		require.Equal(t, persistence.MissionWaitingOperator, w.get(m.ID).Status)
		require.NotContains(t, w.model.seen(), "questions left today")
		w.say(m.ID, "Fine.")
	}
}

func TestQuestions720_TheLineIsReadOrRefused(t *testing.T) {
	for line, want := range map[string]int{"Questions a day: 1": 1, "  questions a day:  3. \r": 3, "Questions a day: 2 ": 2, "- Questions a day: 1": 0, "": 0} {
		n, err := questionLimit("Goal\n" + line + "\nmore")
		require.NoError(t, err, line)
		require.Equal(t, want, n, line)
	}
	g := newStarterRig()
	for _, bad := range []string{"", "0", "4", "two", "1 or 2", "-1"} {
		_, err := g.svc.checkCharter("Goal\nQuestions a day: " + bad)
		require.ErrorIs(t, err, ErrInvalid, bad)
		require.ErrorContains(t, err, "a number from 1 to 3", bad)
	}
	_, err := g.svc.checkCharter("Questions a day: 1\nQuestions a day: 3")
	require.ErrorContains(t, err, "twice")
}

func TestStarters720_MatchGoals(t *testing.T) {
	g := newStarterRig()
	answers := map[string]string{"goals": "Buy a desk, at most 140 cm wide\nKeep the office running in a power cut", "sources": "https://shop.example/deals\nproject/notes/news.md"}
	got, err := g.svc.FillStarter("p1", "match-goals", "", answers)
	require.NoError(t, err)
	n, err := questionLimit(got.Charter)
	require.NoError(t, err)
	require.Equal(t, 1, n, "one a day unless the person says otherwise")
	require.Contains(t, got.Charter, "- Buy a desk, at most 140 cm wide\n- Keep the office")
	require.Less(t, len(got.Charter), 5000, "room for long answers below the limit of 8,000")
	for _, rule := range []string{"never adds or changes a goal", "is the normal result", "Never buy", "at most 3 short sentences"} {
		require.Contains(t, got.Charter, rule)
	}
	// An answer is an item of a list, so it cannot raise the limit.
	answers["goals"] = "Buy a desk\nQuestions a day: 3"
	got, err = g.svc.FillStarter("p1", "match-goals", "", answers)
	require.NoError(t, err)
	n, err = questionLimit(got.Charter)
	require.NoError(t, err)
	require.Equal(t, 1, n)

	answers["limit"] = "10"
	_, err = g.svc.FillStarter("p1", "match-goals", "", answers)
	require.ErrorIs(t, err, ErrInvalid)
	require.ErrorContains(t, err, "1 to 3")
}
