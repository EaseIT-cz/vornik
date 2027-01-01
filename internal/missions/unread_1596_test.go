package missions

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
)

// What the operator wrote is unread until a turn has it, and is never in both
// lists: a page that loads between the two reads would show it twice
// (GitHub #1596).
func TestMission_UnreadUntilATurnHasIt(t *testing.T) {
	w := newWorld(t)
	m := w.start(StartParams{})
	require.NoError(t, w.svc.Say(w.ctx, m.ID, "Start with\nthe roses."))
	d, err := w.svc.Show(w.ctx, testProject, m.ID)
	require.NoError(t, err)
	require.Len(t, d.Unread, 1)
	require.Equal(t, "Start with\nthe roses.", d.Unread[0].Text)

	// The moment in between: the transcript has it, the inbox was read before.
	inbox := d.Unread[0]
	stored := persistence.MissionMessage{Kind: persistence.MissionMessageOperator, Content: w.svc.clean(operatorMessage(inbox))}
	require.True(t, w.svc.taken([]persistence.MissionMessage{stored}, inbox))

	w.model.then(ask("Which roses?"))
	w.scan()
	d, err = w.svc.Show(w.ctx, testProject, m.ID)
	require.NoError(t, err)
	require.Empty(t, d.Unread)
	require.Contains(t, w.transcript(m.ID), stored.Content, "a turn stores the form that taken compares")

	text, at, ok := OperatorWords(stored.Content)
	require.True(t, ok)
	require.Equal(t, inbox.Text, text)
	require.WithinDuration(t, inbox.CreatedAt, at, time.Second)
	_, _, ok = OperatorWords("The operator wrote at noon:\nHello")
	require.False(t, ok)
}
