package telegram

// GitHub #1417: a reminder asks its channel, when it is sent, whether the
// person still has access.

import (
	"strconv"
	"testing"

	"vornik.io/vornik/internal/conversation"
)

func TestMayStillRead1417(t *testing.T) {
	b, _ := newNotifyTestBot(t, users1406())
	for _, tc := range []struct {
		chat    int64
		project string
		want    bool
	}{
		{member1406, "p", true},
		{member1406, "q", false},
		{member1406, "", true}, // a note to oneself: no project is asked for
		{removed1406, "p", false},
		{removed1406, "", false},
		{unknown1406, "", false},
		{group1406, "p", true}, // several people read it
	} {
		session := strconv.FormatInt(tc.chat, 10)
		// The person named is ignored: a private chat is its person's.
		if got := conversation.MayStillRead(NewChannel(b), session, "telegram:71", tc.project); got != tc.want {
			t.Errorf("chat %s, project %q: %v, want %v", session, tc.project, got, tc.want)
		}
	}
	if conversation.MayStillRead(NewChannel(b), "no chat", "telegram:71", "p") {
		t.Error("a session that is no chat was let through")
	}
}
