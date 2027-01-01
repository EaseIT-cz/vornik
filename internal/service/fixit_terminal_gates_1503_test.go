package service

// GitHub #1503 (found at review): the repair chat offered to turn on the
// configuration assistant and the architect consultation. The click always
// failed, and its advice was to upgrade the daemon. Design:
// fix-it-doctor-design.md §5.3b.

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/featuredoctor"
	"vornik.io/vornik/internal/fixitdoctor"
)

func TestFixIt1503_GatesForTheTerminalAreNotOffered(t *testing.T) {
	covered := 0
	for _, f := range featuredoctor.Registry() {
		if f.ID != "config-assistant" && f.ID != "architect-consult" {
			continue
		}
		covered++
		command := "vornikctl doctor feature enable " + f.ID + " --apply"
		for _, action := range []fixitdoctor.ProposedAction{
			{Kind: fixitdoctor.ActionKindConfigApplyGate, Label: "Turn it on", Params: map[string]string{"key": f.Gates[0].Key}},
			{Kind: fixitdoctor.ActionKindConfigApply, Label: "Turn it on", Params: map[string]string{"key": f.Gates[0].Key, "value": "true"}},
		} {
			t.Run(f.ID+"/"+string(action.Kind), func(t *testing.T) {
				w := newWorld1440(t, true)
				id, page := w.chat(t, "admin", action)
				require.Contains(t, page, command)
				require.NotContains(t, page, "Turn it on", "the page still offers it")

				// A chat from before this change still holds the offer.
				old, err := json.Marshal(fixitdoctor.FixItEnvelope{Message: "Try this.", Actions: []fixitdoctor.ProposedAction{action}})
				require.NoError(t, err)
				_, err = w.db.Exec(`UPDATE fixit_sessions SET last_envelope = ?`, string(old))
				require.NoError(t, err)
				answer := w.apply(t, "admin", id, "")
				require.Contains(t, answer, command)
				require.NotContains(t, answer, "upgrade the daemon")
				now, err := os.ReadFile(w.c.ConfigPath)
				require.NoError(t, err)
				require.Equal(t, config1440, string(now))
			})
		}
	}
	require.Equal(t, 2, covered)
}
