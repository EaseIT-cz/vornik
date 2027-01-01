package service

// GitHub #1406: `vornikctl account revoke` returns an account to "awaiting
// access: authenticated, sees nothing". The console and the API keep to that.
// On Telegram a linked account without a project resolved to no project list,
// which every chat check reads as "every project". Found while finding 3 of
// the review was fixed: a check at the send is worth nothing to an account
// whose access was revoked and which then passes every check.

import (
	"context"
	"net/http"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/authz"
	"vornik.io/vornik/internal/chatauth"
	"vornik.io/vornik/internal/conversation"
	"vornik.io/vornik/internal/dispatcher/dispatchertest"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
	"vornik.io/vornik/internal/telegram"
)

func TestAwaitingAccess1406_ALinkedAccountWithoutAProjectReachesNone(t *testing.T) {
	ctx := context.Background()
	const person int64 = 1406
	db := sqlitetest.Memory(t)
	repo := sqlite.NewIdentityRepository(db.DB)
	accounts := authz.NewAccounts(repo, sqlite.NewAdminAuditRepository(db.DB))
	actor := authz.Actor{Principal: "test", Source: "cli"}
	u, err := accounts.Create(ctx, authz.CreateRequest{DisplayName: "Member", Role: authz.RoleUser, Projects: []string{"alpha"}}, actor)
	require.NoError(t, err)
	_, err = repo.BindIdentity(ctx, &persistence.UserIdentity{ID: "i1", UserID: u.ID, Channel: "telegram", ExternalID: "1406", Display: "m"})
	require.NoError(t, err)

	bot, err := telegram.NewBot(telegram.BotConfig{Token: "t"}, nil, telegram.WithHTTPClient(&http.Client{Transport: okTransport{}}))
	require.NoError(t, err)
	bot.SetIdentityShim(chatauth.New(authz.NewService(repo), nil, zerolog.Nop()))
	model := dispatchertest.NewStatusModel(t)
	container480(t, model, bot)
	ask := func() error {
		return bot.Receiver().Receive(ctx, telegram.MessageToChannelMessage(&telegram.Message{
			ID: 1, ChatID: person, UserID: person, Text: "why did the task fail?", ProjectOverride: "alpha"}))
	}

	require.True(t, bot.UserCanAccessProject(person, "alpha"))
	require.False(t, bot.UserCanAccessProject(person, "beta"))
	require.NoError(t, ask())
	answered := len(model.ToolResults())
	require.NotZero(t, answered, "a member's question reads the task")

	require.NoError(t, accounts.Revoke(ctx, u.ID, actor))

	for _, project := range []string{"alpha", "beta"} {
		require.False(t, bot.UserCanAccessProject(person, project), project)
	}
	require.ErrorIs(t, ask(), conversation.ErrSpeakerUnknown)
	require.Len(t, model.ToolResults(), answered, "no tool ran for the revoked account")
}
