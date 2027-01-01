package service

// GitHub #1406 (security review of batch 20): a mission's page is for
// administrators, and its reports and questions went to every Telegram user
// who may reach the project. Real are the bot, the container's wiring, the
// missions loop and SQLite; scripted are the model, the network and the clock.

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/authz"
	"vornik.io/vornik/internal/chatauth"
	"vornik.io/vornik/internal/persistence"
)

// to1406 is who got the messages, sorted.
func to1406(posts []post1378) (chats []string) {
	for _, p := range posts {
		chats = append(chats, p.chat)
	}
	slices.Sort(chats)
	return chats
}

func (w *talkWorld) reports1406(text string) {
	w.pass(25 * time.Hour) // the mission wakes
	w.then(calls("", "report_to_operator", map[string]any{"text": text}), w.waits(""))
	w.scan()
}

// alert1406 is the daemon's own alert that a task waits for a person.
func (w *talkWorld) alert1406(id string, mission *string) {
	w.c.operatorAlertNotifier().NotifySteeringRequired(w.ctx, &persistence.Task{ID: id, ProjectID: "beta", MissionID: mission,
		CreationSource: persistence.TaskCreationSourceAutonomous}, string(persistence.TaskStatusAwaitingInput))
}

func TestMissionMessages1406_GoToTheLinkedAdministrators(t *testing.T) {
	admin, member := fmt.Sprint(talkAdmin), fmt.Sprint(talkMember)
	down := resolver480{err: errors.New("the identity store is down")}

	t.Run("one administrator is linked", func(t *testing.T) {
		w := newTalkWorld(t, admins1378)
		m := w.mission("beta", "Water the garden")
		require.Equal(t, []string{admin}, to1406(w.new(func() { w.reports1406("The roses are dry."); w.scan() })))
		_, shown := w.c.missionFacts().Messages(w.ctx, "beta")
		require.Equal(t, []string{admin}, shown, "the page names who gets them")
		require.Equal(t, []string{admin}, to1406(w.new(func() { w.alert1406("task_mission", &m.ID) })))
		// Not a mission's: as before.
		require.Equal(t, []string{admin, member}, to1406(w.new(func() { w.alert1406("task_other", nil) })))

		// Who is an administrator cannot be read: nobody gets it, and it is kept.
		w.bot.SetIdentityShim(chatauth.New(down, nil, zerolog.Nop()))
		require.Empty(t, w.new(func() { w.reports1406("The tulips are dry."); w.scan() }))
		require.Empty(t, w.new(func() { w.alert1406("task_mission2", &m.ID) }))
		w.bot.SetIdentityShim(chatauth.New(admins1378, nil, zerolog.Nop()))
		w.pass(6 * time.Minute)
		got := w.new(w.scan)
		require.Equal(t, []string{admin}, to1406(got))
		require.Contains(t, got[0].text, "The tulips are dry.")
	})

	t.Run("nobody is linked as an administrator", func(t *testing.T) {
		w := newTalkWorld(t, resolver480{principals: map[string]*authz.Principal{"telegram:1002": user480Beta}})
		m := w.mission("beta", "Water the garden")
		require.Equal(t, []string{admin, member}, to1406(w.new(func() { w.reports1406("The roses are dry."); w.scan() })))
		require.Equal(t, []string{admin, member}, to1406(w.new(func() { w.alert1406("task_mission", &m.ID) })))
	})
}

var user480Beta = &authz.Principal{UserID: "u-user", Role: authz.RoleUser, Projects: []string{"beta"}}
