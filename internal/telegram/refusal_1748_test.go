package telegram

import (
	"context"
	"fmt"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/authz"
	"vornik.io/vornik/internal/chatauth"
)

// GitHub #1748 (audit #1697): anybody can write to a bot, and each message of a
// person it does not know was answered.

const stranger1748, other1748 int64 = 91, 92

func bot1748(t *testing.T, linker AccountLinker) (*Bot, func(chatID, userID int64, text string) []string) {
	t.Helper()
	rec := newTelegramRecorder(t)
	bot := linkTestBot(t, rec, linker)
	bot.config.AllowUnlistedUsers = false
	bot.config.AllowedUsers = map[int64]UserAccess{adminChat497: {Allowed: true, Projects: []string{"*"}}}
	return bot, func(chatID, userID int64, text string) []string {
		t.Helper()
		before := len(rec.snapshot())
		require.NoError(t, bot.HandleMessage(context.Background(), &Message{ID: 1, ChatID: chatID, UserID: userID, Text: text}))
		var out []string
		for _, m := range rec.snapshot()[before:] {
			out = append(out, m.Text)
		}
		return out
	}
}

func TestRefusal1748_AStrangerIsAnsweredOnce(t *testing.T) {
	for name, chat := range map[string]int64{"private chat": 0, "group": groupChat497} {
		t.Run(name, func(t *testing.T) {
			_, say := bot1748(t, nil)
			in := func(user int64) int64 {
				if chat != 0 {
					return chat
				}
				return user
			}
			var answers []string
			for i := 0; i < 10; i++ {
				answers = append(answers, say(in(stranger1748), stranger1748, fmt.Sprintf("hello %d", i))...)
			}
			require.Len(t, answers, 1)
			require.Contains(t, answers[0], "not authorized")
			require.Len(t, say(in(other1748), other1748, "hello"), 1, "a second stranger still learns why")
			for i := 0; i < 3; i++ {
				require.Len(t, say(in(adminChat497), adminChat497, "/help"), 1, "an admitted person is not limited")
			}
		})
	}
}

// The person asks to be let in, and is, within the ten minutes.
func TestRefusal1748_WhoIsLetInIsAnsweredAtOnce(t *testing.T) {
	bot, say := bot1748(t, nil)
	require.Len(t, say(stranger1748, stranger1748, "/start"), 1)
	require.Empty(t, say(stranger1748, stranger1748, "/start"))
	bot.AddAllowedUser(stranger1748)
	require.Len(t, say(stranger1748, stranger1748, "/help"), 1)
}

type lateAccount1748 struct{ linked bool }

func (l *lateAccount1748) Resolve(context.Context, string, string) (*authz.Principal, error) {
	if !l.linked {
		return nil, authz.ErrUnknownIdentity
	}
	return &authz.Principal{UserID: "u", Role: authz.RoleUser}, nil // no project yet
}

// Another reason is told, though the first was told just now.
func TestRefusal1748_ANewReasonIsTold(t *testing.T) {
	bot, say := bot1748(t, &stubLinker{err: authz.ErrLinkCodeInvalid})
	account := &lateAccount1748{}
	bot.SetIdentityShim(chatauth.New(account, nil, zerolog.Nop()))
	require.Contains(t, say(stranger1748, stranger1748, "hello")[0], "/link <code>")
	account.linked = true
	second := say(stranger1748, stranger1748, "hello")
	require.Len(t, second, 1)
	require.Contains(t, second[0], "has no access to a project")
	require.Empty(t, say(stranger1748, stranger1748, "hello"))
}

// Link attempts come before the check of who writes. They count whichever kind
// of code is wired, and also when none is.
func TestRefusal1748_LinkAttemptsAreCounted(t *testing.T) {
	for name, tc := range map[string]struct {
		linker  AccountLinker
		otp     bool
		answers int
	}{
		"account codes":           {&stubLinker{err: authz.ErrLinkCodeInvalid}, false, 11},
		"only the profile's code": {nil, true, 11},
		"none":                    {nil, false, 2},
	} {
		t.Run(name, func(t *testing.T) {
			bot, say := bot1748(t, tc.linker)
			if tc.otp {
				bot.operatorProfiles, bot.operatorIdentityLinks = &noopProfiles{}, &noopLinks{}
			}
			var answers []string
			for i := 0; i < 40; i++ {
				answers = append(answers, say(stranger1748, stranger1748, "/link x")...)
			}
			require.Len(t, answers, tc.answers)
			require.Contains(t, answers[len(answers)-1], "Too many link attempts")
		})
	}
}
