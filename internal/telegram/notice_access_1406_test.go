package telegram

// GitHub #1406 (security review of batch 20): a completion notice, with the
// password a tool issued, went to every private chat that watched the task.
// Access was checked when the person asked, not when the notice was sent, so a
// person removed while the task ran still got the password.

import (
	"context"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
)

const (
	member1406  int64 = 71
	removed1406 int64 = 72 // still listed, switched off
	unknown1406 int64 = 73 // taken off the list
	other1406   int64 = 74 // another project only
	group1406   int64 = -1406
)

func users1406() map[int64]UserAccess {
	return map[int64]UserAccess{
		member1406:  {Allowed: true, Projects: []string{"p"}},
		removed1406: {Allowed: false, Projects: []string{"p"}},
		other1406:   {Allowed: true, Projects: []string{"q"}},
	}
}

func TestNotice1406_APersonWithoutAccessGetsNoNoticeAndNoPassword(t *testing.T) {
	for _, verbosity := range []string{"short", "full"} {
		t.Run(verbosity, func(t *testing.T) {
			b, rec := newNotifyTestBot(t, users1406())
			b.taskCredentialRepo = credRepo518()
			watchers := newMemWatcherRepo()
			b.watcherRepo = watchers
			for _, chat := range []int64{member1406, removed1406, unknown1406, other1406, group1406} {
				_ = watchers.Watch(context.Background(), "t1", chat)
				b.setVerbosity(chat, verbosity)
			}

			b.NotifyTaskCompleted(context.Background(),
				&persistence.Task{ID: "t1", ProjectID: "p", Status: persistence.TaskStatusCompleted}, true, "published the page")

			got := map[int64]string{}
			for _, m := range rec.snapshot() {
				got[m.ChatID] += m.Text
			}
			if !strings.Contains(got[member1406], credValue518) {
				t.Errorf("the member lost the password: %q", got[member1406])
			}
			if got[group1406] == "" || strings.Contains(got[group1406], credValue518) {
				t.Errorf("the group's notice changed: %q", got[group1406])
			}
			for _, chat := range []int64{removed1406, unknown1406, other1406} {
				if got[chat] != "" {
					t.Errorf("chat %d has no access to the project and got %q", chat, got[chat])
				}
			}
			if left, _ := watchers.GetWatchers(context.Background(), "t1"); len(left) != 0 {
				t.Errorf("watchers left behind: %v", left)
			}
		})
	}
}

// The assistant's own follow-up reads the task's result to the chat, so it is
// checked too.
func TestFollowup1406_APersonWithoutAccessGetsNoAnswer(t *testing.T) {
	for chat, want := range map[int64]bool{member1406: true, removed1406: false, unknown1406: false, other1406: false, group1406: true} {
		b := newBareTestBot(t, BotConfig{Token: "t", AllowedUsers: users1406()})
		r := &handleMessageReceiver{done: make(chan struct{}, 1)}
		b.SetReceiver(r)
		b.RegisterFollowup(chat, "t1", "p")

		b.triggerFollowup(&persistence.Task{ID: "t1", ProjectID: "p"}, true, "published the page")

		wait := 2 * time.Second
		if !want {
			wait = 200 * time.Millisecond
		}
		if got := r.waitReceive(t, wait); got != want {
			t.Errorf("chat %d: follow-up ran = %v, want %v", chat, got, want)
		}
	}
}
