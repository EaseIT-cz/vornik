package telegram

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

// GitHub #1719 (audit #1697): anybody with the chat's project could switch its
// autonomous work on or off with /autopilot, which the console keeps for an
// administrator. Everybody with the project still reads whether it is on.
func TestAutopilot1719_OnlyAnAdministratorSwitchesIt(t *testing.T) {
	for id, admin := range map[int64]bool{10: true, 13: true, 17: true, 11: false, 14: false} {
		rig := newCallbackRig(t)
		who := people1702(rig, false, false)[id]
		mgr := &fakeAutonomyMgr{}
		rig.bot.autonomyMgr = mgr
		rig.bot.activeProjects[id] = "p"
		say := func(text string) string {
			before := len(rig.callsTo("sendMessage"))
			require.NoError(t, rig.bot.HandleMessage(context.Background(), &Message{ChatID: id, UserID: id, Text: text}))
			sent := rig.callsTo("sendMessage")
			require.Len(t, sent, before+1, "%s: %s", who, text)
			return string(sent[before].body)
		}
		require.Contains(t, say("/autopilot"), "is off", who)
		answer := say("/autopilot on")
		require.Equal(t, admin, mgr.IsAutonomyEnabled("p"), "%s: on", who)
		if !admin {
			require.Contains(t, answer, "Only an administrator", who)
		}
		require.NoError(t, mgr.EnableProject("p"))
		say("/autopilot off")
		require.Equal(t, !admin, mgr.IsAutonomyEnabled("p"), "%s: off", who)
	}
}
