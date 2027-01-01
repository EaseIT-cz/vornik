package repotest

import (
	"errors"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// The chats that talk to a mission (GitHub #1378; design 10.30).

func missionChats(t *testing.T, f *missionFixture) {
	a, b := f.mission(t), f.mission(t)
	bound := func(session string) string {
		c, err := f.Missions.BoundChat(f.ctx, "telegram", session)
		if errors.Is(err, persistence.ErrNotFound) {
			return ""
		}
		if err != nil || c.BoundBy != "user:u1" || !c.CreatedAt.Equal(f.now) {
			t.Fatalf("%+v (%v)", c, err)
		}
		return c.MissionID
	}
	for _, m := range []*persistence.Mission{a, b} {
		if err := f.Missions.BindChat(f.ctx, persistence.MissionChat{Channel: "telegram", SessionID: "7", MissionID: m.ID, BoundBy: "user:u1", CreatedAt: f.now}); err != nil {
			t.Fatal(err)
		}
	}
	if got := bound("7"); got != b.ID {
		t.Fatalf("a second choice replaces the first: %q", got)
	}
	if got := bound("8"); got != "" {
		t.Fatalf("another chat is bound: %q", got)
	}
	for _, want := range []bool{true, false} {
		if was, err := f.Missions.UnbindChat(f.ctx, "telegram", "7"); err != nil || was != want {
			t.Fatalf("unbind: %v (%v), want %v", was, err, want)
		}
	}
	if got := bound("7"); got != "" {
		t.Fatalf("still bound to %q", got)
	}

	msg := persistence.MissionChatMessage{Channel: "telegram", Chat: "7", MessageID: "41", MissionID: a.ID, Question: "mark", CreatedAt: f.now}
	for range 2 {
		if err := f.Missions.RememberChatMessage(f.ctx, msg); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := f.Missions.ChatMessage(f.ctx, "telegram", "7", "41"); err != nil || *got != msg {
		t.Fatalf("%+v (%v)", got, err)
	}
	if _, err := f.Missions.ChatMessage(f.ctx, "telegram", "8", "41"); !errors.Is(err, persistence.ErrNotFound) {
		t.Fatalf("message ids are per chat: %v", err)
	}
	for question, want := range map[string]bool{"mark": true, "other": false} {
		if shown, err := f.Missions.QuestionShown(f.ctx, a.ID, "telegram", "7", question, f.now); err != nil || shown != want {
			t.Fatalf("%s: %v (%v)", question, shown, err)
		}
	}
	if shown, err := f.Missions.QuestionShown(f.ctx, a.ID, "telegram", "7", "mark", f.now.Add(time.Second)); err != nil || shown {
		t.Fatalf("shown before, not since: %v (%v)", shown, err)
	}
}

func (f *missionFixture) openReplies(t *testing.T, since time.Time) []persistence.MissionChatReply {
	t.Helper()
	rows, err := f.Missions.OpenChatReplies(f.ctx, since)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func missionChatReplies(t *testing.T, f *missionFixture) {
	m := f.mission(t)
	turn := f.claim(t, f.now)
	from := persistence.MissionChatReply{MissionID: m.ID, Reference: "chat:telegram:7:41", Channel: "telegram", SessionID: "7",
		Speaker: "7", Author: "user:u1", CreatedAt: f.now}
	for _, want := range []bool{true, false} {
		if added, err := f.Missions.AddChatMessage(f.ctx, "hello", from); err != nil || added != want {
			t.Fatalf("added %v (%v), want %v", added, err, want)
		}
	}
	evs := f.events(t, m.ID)
	if len(evs) != 1 || evs[0].Kind != persistence.MissionEventOperator || evs[0].Text != "hello" {
		t.Fatalf("one message, one event: %+v", evs)
	}
	active := persistence.MissionTurnEnd{Status: persistence.MissionActive}

	// The turn that runs did not read it: its end answers nothing.
	f.endTurn(t, turn, active)
	rows := f.openReplies(t, f.now)
	if len(rows) != 1 || rows[0].ReadySeq != nil || rows[0].Told || rows[0].Speaker != "7" || rows[0].Author != "user:u1" || rows[0].SessionID != "7" || !rows[0].CreatedAt.Equal(f.now) {
		t.Fatalf("%+v", rows)
	}
	if err := f.Missions.MarkChatReplyTold(f.ctx, rows[0].ID); err != nil {
		t.Fatal(err)
	}
	if rows = f.openReplies(t, f.now); len(rows) != 0 {
		t.Fatalf("told and not ready: %+v", rows)
	}

	// A turn that read it and failed answers nothing either; the next one does.
	turn = f.claim(t, f.now)
	if err := f.Missions.Append(f.ctx, m.ID, turn.TurnNo, []persistence.MissionMessage{
		{Kind: persistence.MissionMessageOperator, Content: "hello", CreatedAt: f.now}}, []int64{evs[0].ID}); err != nil {
		t.Fatal(err)
	}
	later := f.now.Add(time.Minute)
	f.endTurn(t, turn, persistence.MissionTurnEnd{Status: persistence.MissionActive, NextWakeAt: &later, NotBefore: &later, FailedTurns: 1})
	if rows = f.openReplies(t, f.now); len(rows) != 0 {
		t.Fatalf("a failed turn answered: %+v", rows)
	}
	turn = f.claim(t, later)
	end := active
	end.Messages = []persistence.MissionMessage{{Kind: persistence.MissionMessageAssistant, Content: "hi", CreatedAt: later}}
	f.endTurn(t, turn, end)
	rows = f.openReplies(t, later)
	if len(rows) != 1 || rows[0].ReadySeq == nil || *rows[0].ReadySeq != 2 {
		t.Fatalf("%+v", rows)
	}
	if old := f.openReplies(t, later.Add(time.Second)); len(old) != 0 {
		t.Fatalf("an answer from before is still sent: %+v", old)
	}

	// Later turns do not move the end of the answer.
	if err := f.Missions.AddOperatorMessage(f.ctx, m.ID, "go on", later); err != nil {
		t.Fatal(err)
	}
	turn = f.claim(t, later.Add(time.Hour))
	f.endTurn(t, turn, end)
	if rows = f.openReplies(t, later); len(rows) != 1 || *rows[0].ReadySeq != 2 {
		t.Fatalf("%+v", rows)
	}
	if err := f.Missions.MarkChatRepliesDelivered(f.ctx, []int64{rows[0].ID}, later); err != nil {
		t.Fatal(err)
	}
	if rows = f.openReplies(t, later); len(rows) != 0 {
		t.Fatalf("delivered twice: %+v", rows)
	}

	from.Reference = "chat:telegram:7:42"
	if _, err := f.Missions.AddChatMessage(f.ctx, "more", from); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Missions.Stop(f.ctx, m.ID, later); err != nil {
		t.Fatal(err)
	}
	if rows = f.openReplies(t, f.now); len(rows) != 0 {
		t.Fatalf("a stopped mission owes nothing: %+v", rows)
	}
	from.Reference = "chat:telegram:7:43"
	if added, err := f.Missions.AddChatMessage(f.ctx, "x", from); added || !errors.Is(err, persistence.ErrMissionStopped) {
		t.Fatalf("%v (%v)", added, err)
	}
}
