package missions

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/persistence"
)

// Compaction (GitHub #1230; missions design 10.17), on the real loops with a
// scripted model.

func goodSummary(done string) chat.Message {
	return say("## Done\n- " + done + "\n**Decided and why**\n- none\nTRIED AND FAILED\n- none\n4. Open questions\nNext\n- go on\nWhat the operator said\n- none")
}

// talk stores n messages of size characters in the mission's transcript, as
// answers and events of an earlier turn, and leaves the mission due.
func (w *world) talk(m *persistence.Mission, n, size int, kinds ...string) {
	w.t.Helper()
	if len(kinds) == 0 {
		kinds = []string{persistence.MissionMessageEvent, persistence.MissionMessageAssistant}
	}
	held, err := w.missions.ClaimDue(w.ctx, w.now(), w.now().Add(time.Minute))
	require.NoError(w.t, err)
	require.Equal(w.t, m.ID, held.ID)
	msgs := make([]persistence.MissionMessage, n)
	for i := range msgs {
		msgs[i] = persistence.MissionMessage{Kind: kinds[i%len(kinds)], Content: fmt.Sprintf("note %04d ", i+1) + strings.Repeat("x", size), CreatedAt: w.now()}
	}
	require.NoError(w.t, w.missions.Append(w.ctx, m.ID, held.TurnNo, msgs, nil))
	require.NoError(w.t, w.missions.RenewLease(w.ctx, m.ID, held.TurnNo, w.now().Add(-time.Second)))
}

func (w *world) messagesOf(id string) []persistence.MissionMessage {
	w.t.Helper()
	msgs, err := w.missions.Messages(w.ctx, id)
	require.NoError(w.t, err)
	return msgs
}

// capture answers with msg and keeps what the model was given.
func capture(into *[]chat.Message, msg chat.Message) func(context.Context, []chat.Message) (chat.Message, error) {
	return func(_ context.Context, msgs []chat.Message) (chat.Message, error) {
		*into = msgs
		return msg, nil
	}
}

func text(msgs []chat.Message) string {
	var b strings.Builder
	for _, m := range msgs {
		b.WriteString(m.Role + ": " + m.Content + "\n")
	}
	return b.String()
}

// Over 60 % of the window: one call writes the summary, the turn goes on with
// it, the charter is the same, and the transcript only grew by the turn.
func TestMissionCompact_GoesOnWithASummary(t *testing.T) {
	w := newWorld(t)
	m := w.start(StartParams{})
	w.window = 40_000
	w.talk(m, 36, 2_500) // about 30,000 tokens
	before := len(w.messagesOf(m.ID))

	var asked, turn []chat.Message
	w.model.then(capture(&asked, goodSummary("watered row 7")), capture(&turn, say("ok")))
	w.scan()

	require.Equal(t, 2, w.model.callCount())
	require.Zero(t, w.model.tools[0], "the summary call is offered no tool")
	require.NotZero(t, w.model.tools[1])
	require.Contains(t, text(asked), "note 0001")
	require.NotContains(t, text(asked), "note 0036", "the last messages are not covered")
	got := w.get(m.ID)
	require.Contains(t, got.Summary, "watered row 7")
	require.EqualValues(t, 26, got.SummarySeq)
	require.Len(t, w.messagesOf(m.ID), before+1, "only the turn's answer was stored")

	require.Contains(t, turn[0].Content, systemPrompt(m.Charter, false, false))
	require.Equal(t, "user", turn[1].Role, "providers refuse a conversation that opens with the assistant")
	require.Contains(t, turn[1].Content, `source="mission_summary"`)
	require.Contains(t, turn[1].Content, "watered row 7")
	require.NotContains(t, text(turn), "note 0026")
	require.Contains(t, text(turn), "note 0027")
}

// The second summary is made from the first one, whole.
func TestMissionCompact_TheOldSummaryIsReadWhole(t *testing.T) {
	w := newWorld(t)
	m := w.start(StartParams{})
	w.window = 40_000
	long := strings.Repeat("y", 11_000) + " the last fact"
	w.talk(m, 40, 2_500)
	w.model.then(goodSummary(long), say("ok"))
	w.scan()
	require.Contains(t, w.get(m.ID).Summary, "the last fact")

	w.pass(7 * time.Hour)
	w.talk(m, 40, 2_500)
	var asked []chat.Message
	w.model.then(capture(&asked, goodSummary("both")), say("ok"))
	w.scan()
	require.Contains(t, text(asked), "the last fact")
	require.Contains(t, w.get(m.ID).Summary, "both")
}

// A history larger than the window is worked off in steps, and no call is
// over half of the window.
func TestMissionCompact_InSteps(t *testing.T) {
	w := newWorld(t)
	m := w.start(StartParams{})
	w.window = 40_000
	w.talk(m, 120, 2_500) // about 100,000 tokens
	last, steps := int64(0), 0
	for range maxIdleTurns {
		var first, second []chat.Message
		w.model.mu.Lock()
		w.model.script = nil
		w.model.mu.Unlock()
		w.model.then(capture(&first, goodSummary("step")), capture(&second, say("ok")))
		w.scan()
		w.pass(7 * time.Hour)
		seq := w.get(m.ID).SummarySeq
		if second == nil { // the rest fits: no summary was asked for
			require.Equal(t, last, seq)
			break
		}
		steps++
		require.LessOrEqual(t, estimateMessages(first), w.window/2, "the summary call reads at most half of the window")
		require.LessOrEqual(t, estimateMessages(second), w.window*6/10)
		require.Contains(t, second[1].Content, "mission_summary")
		require.Contains(t, text(second), "note 0120")
		require.Greater(t, seq, last)
		last = seq
	}
	require.GreaterOrEqual(t, steps, 3)
	require.GreaterOrEqual(t, last, int64(90))
}

// A text that is no summary keeps the old one and is counted; the turn runs
// on the cut conversation; the third parks, and the operator's words start
// the count again.
func TestMissionCompact_BadSummaries(t *testing.T) {
	for name, tc := range map[string]struct {
		bad        any
		validation bool // refused for length or heading: asked again once in the turn
	}{
		"no heading": {say("all fine"), true},
		"too long":   {goodSummary(strings.Repeat("z", maxSummaryChars)), true},
		"a tool":     {create("plain"), false},
		"an error":   {errors.New("the model is away"), false},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			m := w.start(StartParams{})
			w.window = 40_000
			w.talk(m, 40, 2_500, persistence.MissionMessageEvent)
			for i := 1; i < maxSummaryFailures; i++ {
				var turn []chat.Message
				if tc.validation {
					w.model.then(tc.bad, tc.bad, capture(&turn, say("ok")))
				} else {
					w.model.then(tc.bad, capture(&turn, say("ok")))
				}
				w.scan()
				got := w.get(m.ID)
				require.Equal(t, i, got.SummaryFailures)
				require.Empty(t, got.Summary)
				require.Zero(t, got.FailedTurns, "a failed summary is no failed turn")
				require.Contains(t, text(turn), leftOut)
				require.Contains(t, text(turn), "note 0040")
				w.pass(7 * time.Hour)
			}
			if tc.validation {
				w.model.then(tc.bad, tc.bad)
			} else {
				w.model.then(tc.bad)
			}
			w.scan()
			require.Equal(t, persistence.MissionWaitingOperator, w.get(m.ID).Status)
			w.scan()
			require.Contains(t, w.sent()[len(w.sent())-1], "summary failed")
			require.Empty(t, w.tasksOf(m.ID))

			require.NoError(t, w.svc.Say(w.ctx, m.ID, "try again"))
			require.Zero(t, w.get(m.ID).SummaryFailures)
		})
	}
}

// A refused summary is asked again once in the same turn, with its text,
// reason, length and limit: too long, then right, goes on with no failure
// counted (GitHub #1779).
func TestMissionCompact_TooLongThenRight(t *testing.T) {
	w := newWorld(t)
	m := w.start(StartParams{})
	w.window = 40_000
	w.talk(m, 40, 2_500, persistence.MissionMessageEvent)
	bad := goodSummary(strings.Repeat("z", maxSummaryChars))
	var retry, turn []chat.Message
	w.model.then(bad, capture(&retry, goodSummary("shortened")), capture(&turn, say("ok")))
	w.scan()
	require.Equal(t, 3, w.model.callCount())
	got := w.get(m.ID)
	require.Zero(t, got.SummaryFailures)
	require.Contains(t, got.Summary, "shortened")
	require.Equal(t, persistence.MissionActive, got.Status)
	require.Contains(t, text(retry), strings.Repeat("z", 1000), "the refused text is given back")
	require.Contains(t, text(retry), `source="refused_summary"`, "the refused text is wrapped as untrusted")
	require.Contains(t, text(retry), fmt.Sprintf("%d characters, over %d", utf8.RuneCountInString(bad.Content), maxSummaryChars), "the reason, length and limit")
	require.Contains(t, text(retry), `Under "What the operator said" keep every instruction that still holds, in the operator's words.`)
	require.Contains(t, text(turn), "shortened")
}

// A heading missing is refused the same way, and the retry can fix it.
func TestMissionCompact_MissingHeadingThenRight(t *testing.T) {
	w := newWorld(t)
	m := w.start(StartParams{})
	w.window = 40_000
	w.talk(m, 40, 2_500, persistence.MissionMessageEvent)
	var retry []chat.Message
	w.model.then(say("all fine"), capture(&retry, goodSummary("headed")), say("ok"))
	w.scan()
	require.Equal(t, 3, w.model.callCount())
	got := w.get(m.ID)
	require.Zero(t, got.SummaryFailures)
	require.Contains(t, got.Summary, "headed")
	require.Contains(t, text(retry), "all fine")
	require.Contains(t, text(retry), `the summary has no heading "Done"`)
	require.Contains(t, text(retry), fmt.Sprintf("%d characters", utf8.RuneCountInString("all fine")))
}

// Too long twice in one turn counts as one refusal, not two.
func TestMissionCompact_TooLongTwiceCountsOnce(t *testing.T) {
	w := newWorld(t)
	m := w.start(StartParams{})
	w.window = 40_000
	w.talk(m, 40, 2_500, persistence.MissionMessageEvent)
	bad := goodSummary(strings.Repeat("z", maxSummaryChars))
	w.model.then(bad, bad, say("ok"))
	w.scan()
	require.Equal(t, 3, w.model.callCount())
	got := w.get(m.ID)
	require.Equal(t, 1, got.SummaryFailures)
	require.Empty(t, got.Summary)
	require.Equal(t, persistence.MissionActive, got.Status)
}

// Three turns each refused twice park the mission, as before the retry.
func TestMissionCompact_ThreeRefusedTurnsPark(t *testing.T) {
	w := newWorld(t)
	m := w.start(StartParams{})
	w.window = 40_000
	w.talk(m, 40, 2_500, persistence.MissionMessageEvent)
	bad := goodSummary(strings.Repeat("z", maxSummaryChars))
	for i := 1; i < maxSummaryFailures; i++ {
		w.model.then(bad, bad, say("ok"))
		w.scan()
		require.Equal(t, i, w.get(m.ID).SummaryFailures)
		w.pass(7 * time.Hour)
	}
	w.model.then(bad, bad)
	w.scan()
	require.Equal(t, persistence.MissionWaitingOperator, w.get(m.ID).Status)
}

// The model says too long although the estimate fits: one compaction, one
// more try, then the mission parks.
func TestMissionCompact_TheModelRefuses(t *testing.T) {
	refusal := errors.New("maximum context length is 4000 tokens")
	for _, helps := range []bool{true, false} {
		w := newWorld(t)
		m := w.start(StartParams{})
		w.talk(m, 40, 100)
		w.model.then(refusal, goodSummary("short"))
		if helps {
			w.model.then(say("ok"))
		} else {
			w.model.then(refusal)
		}
		w.scan()
		require.Equal(t, 3, w.model.callCount())
		if helps {
			require.Equal(t, persistence.MissionActive, w.get(m.ID).Status)
		} else {
			require.Equal(t, persistence.MissionWaitingOperator, w.get(m.ID).Status)
		}
	}
}

// A daemon that dies between the summary's answer and its store asks again. A
// turn that lost the mission stores none.
func TestMissionCompact_Interrupted(t *testing.T) {
	w := newWorld(t)
	m := w.start(StartParams{})
	w.window = 40_000
	w.talk(m, 40, 2_500)
	before := len(w.messagesOf(m.ID))
	w.model.then(func(context.Context, []chat.Message) (chat.Message, error) {
		runtime.Goexit()
		return chat.Message{}, nil
	})
	w.scan()
	require.Empty(t, w.get(m.ID).Summary)
	require.Len(t, w.messagesOf(m.ID), before)
	w.restart()
	w.pass(3 * time.Minute)
	w.model.then(goodSummary("second try"), say("ok"))
	w.scan()
	require.Contains(t, w.get(m.ID).Summary, "second try")

	other := newWorld(t)
	lost := other.start(StartParams{})
	other.window = 40_000
	other.talk(lost, 40, 2_500)
	other.model.then(func(ctx context.Context, _ []chat.Message) (chat.Message, error) {
		_, err := other.missions.Pause(ctx, lost.ID, other.now())
		require.NoError(t, err)
		return goodSummary("lost"), nil
	})
	other.scan()
	require.Equal(t, 1, other.model.callCount(), "the summary was written, and the turn went no further")
	require.Empty(t, other.get(lost.ID).Summary)
	require.Zero(t, other.get(lost.ID).SummaryFailures)
}

// However much the operator writes, the context fits and holds the newest
// words; before the first compaction it holds all of them.
func TestMissionCompact_OperatorsWords(t *testing.T) {
	w := newWorld(t)
	m := w.start(StartParams{})
	w.talk(m, 20, 1_000, persistence.MissionMessageOperator)
	var turn []chat.Message
	w.model.then(capture(&turn, say("ok")))
	w.scan()
	require.Contains(t, text(turn), "note 0001", "20,000 characters and no summary: nothing may be missing")

	w.window = 40_000
	w.pass(7 * time.Hour)
	w.talk(m, 980, 1_000, persistence.MissionMessageOperator)
	turn = nil
	w.model.then(say("no summary"), say("no summary"), capture(&turn, say("ok")))
	w.scan()
	// The 4 tokens of the first message's frame are not in the turn's own count.
	// The state names the day, so the size moves with it: 24,001 on 2026-12-26.
	require.LessOrEqual(t, estimateMessages(turn), w.window*6/10+4)
	require.Contains(t, text(turn), "note 0980")
}

// A long history is cut in one pass over sizes, not one per message, and no
// result stays without its call.
func TestMissionCompact_CutsALongHistory(t *testing.T) {
	w := newWorld(t)
	w.window = 40_000
	s := &turn{s: w.svc, m: &persistence.Mission{Charter: "c"}}
	history := make([]persistence.MissionMessage, 20_000)
	for i := range history {
		history[i] = persistence.MissionMessage{Seq: int64(i + 1), Kind: persistence.MissionMessageTool, Content: strings.Repeat("r", 1_500)}
		if i%4 == 0 {
			history[i].Kind = persistence.MissionMessageAssistant
		}
	}
	began := time.Now()
	msgs, used := s.cut("rules", history, "state")
	require.Less(t, time.Since(began), 10*time.Second)
	require.True(t, s.fits(used))
	require.Greater(t, used, w.window*5/10, "no more than needed is left out")
	require.Equal(t, leftOut, msgs[0].Content)
	require.Equal(t, "assistant", msgs[1].Role)
}

// The halving in cut is right only if leaving out one more message never makes
// the context longer, also when that message moves to the operator's words and
// pushes an older one out. Compared with trying every length.
func TestMissionCompact_CutFindsTheFirstThatFits(t *testing.T) {
	w := newWorld(t)
	kinds := []string{persistence.MissionMessageOperator, persistence.MissionMessageAssistant, persistence.MissionMessageTool,
		persistence.MissionMessageOperator, persistence.MissionMessageEvent}
	for seed := range 40 {
		w.window = 12_000 + 700*seed
		s := &turn{s: w.svc, m: &persistence.Mission{Charter: "c", Summary: "old", SummarySeq: int64(seed % 9)}}
		history := make([]persistence.MissionMessage, 60)
		for i := range history {
			history[i] = persistence.MissionMessage{Seq: int64(i + 1), Kind: kinds[(i*7+seed)%len(kinds)],
				Content: strings.Repeat("w", (i*7919+seed*104729)%7_500)}
			if history[i].Kind == persistence.MissionMessageTool {
				history[i].Content = "r" // so that only leaving out helps
			}
		}
		covered, rest := s.split(history)
		_, last := s.assemble("rules", operatorWords(covered), rest, leftOut, "state")
		want := -1
		for gone := range len(rest) + 1 {
			_, used := s.assemble("rules", operatorWords(append(append([]persistence.MissionMessage{}, covered...), rest[:gone]...)), rest[gone:], leftOut, "state")
			require.LessOrEqual(t, used, last, "seed %d: longer after leaving out %d", seed, gone)
			last = used
			if want < 0 && s.fits(used) && (gone == len(rest) || rest[gone].Kind != persistence.MissionMessageTool) {
				want = used
			}
		}
		_, used := s.cut("rules", history, "state")
		if want >= 0 {
			require.Equal(t, want, used, "seed %d", seed)
		}
	}
}

// The kept part never starts with a tool result.
func TestMissionCompact_KeepsCallsWithTheirResults(t *testing.T) {
	w := newWorld(t)
	s := &turn{s: w.svc, m: &persistence.Mission{Charter: "c"}}
	history := make([]persistence.MissionMessage, 30)
	for i := range history {
		history[i] = persistence.MissionMessage{Seq: int64(i + 1), Kind: persistence.MissionMessageTool, Content: "r"}
	}
	for _, i := range []int{0, 5, 14} {
		history[i].Kind = persistence.MissionMessageAssistant
	}
	require.Len(t, s.toCover(history), 14, "20 would leave a result without its call")

	w.window = 200 // less than the prompt: nothing fits, nothing is half covered
	require.Empty(t, s.toCover(history))
}

func TestMissionCompact_StoresNoSecret(t *testing.T) {
	w := newWorld(t)
	m := w.start(StartParams{})
	w.window = 40_000
	w.talk(m, 40, 2_500)
	secret := "ghp_" + strings.Repeat("aB3dE6gH9", 4)
	w.model.then(goodSummary("the token is "+secret), say("ok"))
	w.scan()
	got := w.get(m.ID)
	require.NotEmpty(t, got.Summary)
	require.NotContains(t, got.Summary, secret)
}

// mission_history finds what the summary covers, whole, page by page, and
// only in this mission.
func TestMissionHistory(t *testing.T) {
	w := newWorld(t)
	other := w.start(StartParams{Charter: "another mission"})
	w.talk(other, 1, 10)
	w.scan()
	w.pass(time.Minute)
	m := w.start(StartParams{})
	w.talk(m, 45, 3_000)
	s := &turn{s: w.svc, m: w.get(m.ID)}

	got := s.history(w.ctx, "NOTE 0003", 0)
	require.Contains(t, got, "#3, turn 1")
	require.Contains(t, got, strings.Repeat("x", 3_000), "whole, not as the summary call read it")
	require.Contains(t, got, `source="mission_history"`)
	require.Contains(t, got, "1 shown")

	seen, from := 0, int64(0)
	for range 20 {
		page := s.history(w.ctx, "note", from)
		require.LessOrEqual(t, utf8.RuneCountInString(page), historyChars+300)
		seen += strings.Count(page, "note 00")
		i := strings.Index(page, "ask again with from ")
		if i < 0 {
			break
		}
		_, err := fmt.Sscanf(page[i:], "ask again with from %d", &from)
		require.NoError(t, err)
	}
	require.Equal(t, 45, seen)
	require.Equal(t, "No message of this mission matches.", s.history(w.ctx, "not there", 0))
}

func TestStart_RefusesASmallWindow(t *testing.T) {
	w := newWorld(t)
	w.window = minWindow - 1
	_, err := w.svc.Start(w.ctx, StartParams{ProjectID: testProject, Charter: "c"})
	require.ErrorIs(t, err, ErrInvalid)
	require.ErrorContains(t, err, "at least 40000")
}
