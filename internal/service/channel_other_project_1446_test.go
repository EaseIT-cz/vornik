package service

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/chat"
	"vornik.io/vornik/internal/conversation"
	"vornik.io/vornik/internal/dispatcher"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/sessionstore"
	"vornik.io/vornik/internal/slack"
)

// siblings1446 is a stored thread that is also its channel's only neighbour.
type siblings1446 struct{ row1446 }

func (r *siblings1446) ListByPrefix(context.Context, string, string, int) ([]*persistence.ChannelSession, error) {
	return []*persistence.ChannelSession{r.row}, nil
}

// GitHub #1446: an app, a mailbox or a repository that moved to another project
// does not take the old project's conversations with it.
func TestChannels1446_AStoredChatOfAnotherProject(t *testing.T) {
	const thread = "T1/C1#1700000000.000100"
	for _, of := range []string{"alpha", "", "beta"} { // the stored chat's project; the channel serves beta
		history, err := json.Marshal([]chat.Message{{Role: "user", Content: "q"}, {Role: "assistant", Content: secret1446}})
		require.NoError(t, err)
		persister := func() *sessionstore.Persister {
			return sessionstore.New(&siblings1446{row1446{row: &persistence.ChannelSession{SessionID: thread, ActiveProject: of, History: history, Version: 1}}}, "k", zerolog.Nop())
		}
		sl := func() *slackSessionStore {
			s := newSlackSessionStore(nil, "beta")
			s.SetPersister(persister())
			return s
		}
		em, gh := newEmailSessionStore(nil, "beta", nil), newGitHubSessionStore(nil, "beta")
		em.SetPersister(persister())
		gh.SetPersister(persister())
		want := 0
		if of == "beta" {
			want = 2
		}
		for name, store := range map[string]dispatcher.SessionStore{"slack": sl(), "email": em, "github": gh} {
			got, err := store.Load(context.Background(), conversation.ChannelMessage{SessionID: thread, Text: "x"})
			require.NoError(t, err)
			require.Len(t, got.History, want, "%s, a chat of %s", name, of)
			require.Equal(t, "beta", got.ActiveProject)
		}
		read, err := sl().ReadThread(context.Background(), thread)
		require.NoError(t, err)
		require.Len(t, read, want, "the tool that reads a thread, a chat of %s", of)
		require.Equal(t, want > 0, sl().ThreadEngaged(context.Background(), thread), "a chat of %s", of)
		digest := sl().threadDigestBlock(context.Background(), "T1/C1#"+slack.ChannelSessionThreadRoot)
		require.Equal(t, want > 0, digest != "", "the digest of the channel's threads, a chat of %s", of)
		inherited := sl().inheritedChannelHistory(context.Background(), conversation.ChannelMessage{SessionID: thread, Text: "x", ChannelSpecific: map[string]string{ThreadParentIsBotKey: "true"}})
		require.Len(t, inherited, want, "the channel's own chat, a chat of %s", of)
	}
}
