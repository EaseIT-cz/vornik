package telegram

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/authz"
	"vornik.io/vornik/internal/chatauth"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
)

// resolver1702 knows some accounts, one of them disabled, and may be down.
type resolver1702 struct {
	fakeResolver
	down bool
}

func (r resolver1702) Resolve(ctx context.Context, channel, id string) (*authz.Principal, error) {
	if r.down {
		return nil, errors.New("database is down")
	}
	if id == "15" {
		return nil, authz.ErrUserDisabled
	}
	return r.fakeResolver.Resolve(ctx, channel, id)
}

// people1702 are the persons of the tests below, each with telegram.allowed_users
// as it would name them. mayAdminister says who is an administrator.
func people1702(rig *callbackRig, down, strict bool) (users map[int64]string) {
	everything := UserAccess{Allowed: true, Projects: []string{"*"}}
	rig.bot.config.AllowedUsers = map[int64]UserAccess{
		10: everything,
		11: {Allowed: true, Projects: []string{"p"}},
		12: {Allowed: false, Projects: []string{"*"}},
		13: everything, 14: everything, 15: everything, 16: everything,
	}
	shim := chatauth.New(resolver1702{down: down, fakeResolver: fakeResolver{linked: map[string]*authz.Principal{
		"telegram:13": {UserID: "root", Role: authz.RoleAdmin, Projects: []string{"*"}},
		"telegram:14": {UserID: "ana", Role: authz.RoleUser, Projects: []string{"*"}},
		"telegram:16": {UserID: "new", Role: authz.RoleUser},
		"telegram:17": {UserID: "ops", Role: authz.RoleAdmin, Projects: []string{"*"}},
	}}}, chatauth.NewMetrics(prometheus.NewRegistry()), zerolog.Nop())
	shim.SetStrict(func() bool { return strict })
	rig.bot.SetIdentityShim(shim)
	return map[int64]string{
		10: "the operator, no linked account", 11: "admitted for one project", 12: "switched off in the list",
		13: "a linked administrator", 14: "a linked user of every project", 15: "a disabled account",
		16: "an account without a project", 17: "a linked administrator who is not listed", 99: "a stranger",
	}
}

func TestMayAdminister1702(t *testing.T) {
	for _, c := range []struct {
		name         string
		down, strict bool
		want         map[int64]bool
	}{
		{"normal", false, false, map[int64]bool{10: true, 13: true, 17: true}},
		{"strict", false, true, map[int64]bool{13: true, 17: true}},
		{"the accounts cannot be read", true, false, nil},
	} {
		rig := newCallbackRig(t)
		for id, who := range people1702(rig, c.down, c.strict) {
			require.Equal(t, c.want[id], rig.bot.mayAdminister(context.Background(), id), "%s: %s", c.name, who)
		}
	}
	// No accounts at all, and a bot that admits everybody.
	rig := newCallbackRig(t)
	require.True(t, rig.bot.IsAllowed(5))
	require.False(t, rig.bot.mayAdminister(context.Background(), 5), "allow_unlisted_users makes nobody an administrator")
	rig.bot.config.AllowedUsers = map[int64]UserAccess{5: {Allowed: true, Projects: []string{"*"}}}
	require.True(t, rig.bot.mayAdminister(context.Background(), 5), "the operator of an installation without accounts")
}

// GitHub #1702 (audit #1697): everybody whom telegram.allowed_users admitted,
// also for one project, got the drafts of every project and could approve them.
func TestSkillReview1702_OnlyAnAdministratorReviews(t *testing.T) {
	ctx := context.Background()
	repo := sqlite.NewSkillRepository(sqlitetest.Memory(t).DB)
	_, err := repo.Upsert(ctx, &persistence.Skill{ID: "wide", ProjectID: "other", Name: "deploy", Body: "one", IsGlobal: true})
	require.NoError(t, err)
	maturity := func() string {
		sk, err := repo.GetByID(ctx, "wide")
		require.NoError(t, err)
		return sk.Maturity
	}
	rig := newCallbackRig(t)
	rig.bot.skillRepo = repo

	// While nobody can be told, the draft stays new.
	people1702(rig, true, false)
	rig.bot.sendSkillReviewDigest(ctx)
	require.Empty(t, rig.callsTo("sendMessage"))

	users := people1702(rig, false, false)
	rig.bot.sendSkillReviewDigest(ctx)
	got := map[string]bool{}
	for _, m := range rig.callsTo("sendMessage") {
		for _, id := range []string{"10", "11", "12", "13", "14", "15", "16", "17", "99"} {
			if strings.Contains(string(m.body), `"chat_id":`+id+`,`) {
				got[id] = true
			}
		}
	}
	require.Equal(t, map[string]bool{"10": true, "13": true}, got, "who got the drafts")

	draft := maturity()
	for id, who := range users {
		if id == 10 || id == 13 || id == 17 {
			continue
		}
		for _, action := range []string{"approve", "reject"} {
			require.NoError(t, rig.bot.handleSkillCallback(ctx, "cb", id, action, "wide:1"))
			require.Equal(t, draft, maturity(), "%s by %s", action, who)
		}
	}
	require.NoError(t, rig.bot.handleSkillCallback(ctx, "cb", 10, "approve", "wide:1"))
	require.Equal(t, persistence.SkillMaturityActive, maturity())
}
