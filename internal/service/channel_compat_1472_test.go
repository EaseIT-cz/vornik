package service

// GitHub #1472, found at: review, observed at production.
// identity.channel_compat: strict was accepted and read by nothing: a chat
// sender on the old allowlist was admitted without a linked account, and with
// one whose access was taken away. Real are the configuration file, the
// container's shim, the account store on SQLite, the bot and the Slack webhook.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"vornik.io/vornik/internal/api"
	"vornik.io/vornik/internal/authz"
	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
)

// compat1472 is a daemon whose allowlists name one person per case.
type compat1472 struct {
	*talkWorld
	accounts *authz.Accounts
	ids      persistence.IdentityRepository
	slackIDs int
}

func load1472(t *testing.T, text string) *config.Config {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(path, []byte("api:\n  auth_enabled: false\n"+text), 0o600))
	cfg, err := config.LoadFromPath(path)
	require.NoError(t, err)
	return cfg
}

func newCompat1472(t *testing.T, identity string) *compat1472 {
	t.Helper()
	w := &compat1472{talkWorld: newTalkWorld(t, resolver480{})}
	w.c.Config.Identity = load1472(t, identity).Identity
	repo := sqlite.NewIdentityRepository(w.db.DB)
	w.c.repos.Identity = repo
	w.ids = repo
	w.accounts = authz.NewAccounts(repo, sqlite.NewAdminAuditRepository(w.db.DB))
	shim := w.c.chatAuthShim()
	require.NotNil(t, shim)
	w.bot.SetIdentityShim(shim)
	w.sl.SetIdentityShim(shim)
	return w
}

// link gives the Telegram member and the Slack member one account with the
// project each chat needs, and takes its access away when revoked.
func (w *compat1472) link(revoked bool) {
	w.t.Helper()
	actor := authz.Actor{Principal: "test", Source: "cli"}
	u, err := w.accounts.Create(w.ctx, authz.CreateRequest{DisplayName: "Member", Role: authz.RoleUser, Projects: []string{"alpha", "beta"}}, actor)
	require.NoError(w.t, err)
	for channel, id := range map[string]string{"telegram": fmt.Sprint(talkMember), "slack": "UMEMBER"} {
		_, err = w.ids.BindIdentity(w.ctx, &persistence.UserIdentity{ID: "i-" + channel, UserID: u.ID, Channel: channel, ExternalID: id, Display: "m"})
		require.NoError(w.t, err)
	}
	if revoked {
		require.NoError(w.t, w.accounts.Revoke(w.ctx, u.ID, actor))
	}
}

// reaches says whether a message of the person gets to the model. One that
// should get there has 20 s: with 700 ms a busy machine refused it (2027-01-01).
func (w *compat1472) reaches(send func(), admitted bool) bool {
	w.t.Helper()
	before := w.asked()
	send()
	wait := 700 * time.Millisecond
	if admitted {
		wait = 20 * time.Second
	}
	deadline := time.Now().Add(wait)
	for time.Now().Before(deadline) {
		if w.asked() > before {
			return true
		}
		time.Sleep(5 * time.Millisecond)
	}
	return false
}

func (w *compat1472) telegram() {
	w.update(talkMember, talkMember, "what is new?", map[string]any{})
}

func (w *compat1472) slack() {
	w.slackIDs++
	raw, _ := json.Marshal(map[string]any{"type": "event_callback", "team_id": "T1", "event_id": fmt.Sprintf("E1472-%d", w.slackIDs),
		"event": map[string]any{"type": "app_mention", "user": "UMEMBER", "channel": "C1", "ts": fmt.Sprintf("1800000001.%06d", w.slackIDs), "text": "<@UBOT> what is new?"}})
	w.slackSend("application/json", string(raw))
}

func TestChannelCompat1472_WhoIsAdmitted(t *testing.T) {
	const strict, legacy = "identity:\n  channel_compat: strict\n", "identity:\n  channel_compat: legacy\n"
	for _, tc := range []struct {
		name, config    string
		linked, revoked bool
		admitted        bool
	}{
		{"strict, no account", strict, false, false, false},
		{"strict, an account that lost its access", strict, true, true, false},
		{"strict, an account with access", strict, true, false, true},
		{"unset, no account", "", false, false, true},
		{"unset, an account that lost its access", "", true, true, true},
		{"unset beside other keys", "identity:\n  enabled: true\n  link_code_ttl: 5m\n", false, false, true},
		{"legacy, no account", legacy, false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newCompat1472(t, tc.config)
			if tc.linked {
				w.link(tc.revoked)
			}
			require.Equal(t, tc.admitted, w.reaches(w.telegram, tc.admitted), "Telegram")
			require.Equal(t, tc.admitted, w.reaches(w.slack, tc.admitted), "Slack")
		})
	}
}

// What the product writes from a configuration that does not set the key must
// not set it: strict would then refuse everybody at the next start.
func TestChannelCompat1472_UnsetStaysUnsetWhenRendered(t *testing.T) {
	cfg := load1472(t, "")
	raw, err := yaml.Marshal(cfg.Identity)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "strict")
	var again config.IdentityConfig
	require.NoError(t, yaml.Unmarshal(raw, &again))
	require.True(t, again.LegacyCompat())
}

// A reload applies the key to the running channels, both ways.
func TestChannelCompat1472_AReloadApplies(t *testing.T) {
	w := newCompat1472(t, "")
	require.True(t, w.reaches(w.telegram, true))
	for _, step := range []struct {
		config   string
		admitted bool
	}{{"identity:\n  channel_compat: strict\n", false}, {"", true}} {
		w.c.stagedConfig = load1472(t, step.config)
		w.c.applyHotConfig()
		require.Equal(t, step.admitted, w.reaches(w.telegram, step.admitted), step.config)
		require.Equal(t, step.admitted, w.reaches(w.slack, step.admitted), step.config)
	}
}

// Notices to the people of telegram.allowed_users follow the same rule: who is
// refused as a sender is not told about writes, budgets or drafts either.
func TestChannelCompat1472_NoticesFollow(t *testing.T) {
	for _, tc := range []struct {
		name, config string
		to           []string
	}{
		{"unset", "", []string{fmt.Sprint(talkAdmin), fmt.Sprint(talkMember)}},
		{"strict", "identity:\n  channel_compat: strict\n", []string{fmt.Sprint(talkMember)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newCompat1472(t, tc.config)
			w.link(false)
			var to []string
			for _, p := range w.new(func() {
				require.NoError(t, w.bot.NotifyBrokerActionsPending(w.ctx, "beta", "t1", 1, "https://console.example/inbox"))
			}) {
				to = append(to, p.chat)
			}
			require.ElementsMatch(t, tc.to, to)
			require.ElementsMatch(t, tc.to, func() (ids []string) {
				for _, id := range w.bot.OperatorChatIDsForProject("beta") {
					ids = append(ids, fmt.Sprint(id))
				}
				return ids
			}())
		})
	}
}

// Doctor counts the allowlist entries whose account was refused access.
func TestChannelCompat1472_DoctorCounts(t *testing.T) {
	w := newCompat1472(t, "")
	w.c.Config.Telegram.Enabled = true
	w.c.Config.Telegram.AllowedUsers = map[string]config.UserAccess{
		fmt.Sprint(talkMember): {Allowed: true, Projects: []string{"beta"}}, fmt.Sprint(talkAdmin): {Allowed: true}, "3003": {}, "someone": {Allowed: true}}
	count := func() api.ChatAllowlistSenders {
		t.Helper()
		got, err := w.c.chatAllowlistSenders(w.ctx)
		require.NoError(t, err)
		return got
	}
	before := count()
	require.Zero(t, before.NoAccess)
	require.Equal(t, before.Examined, before.Unlinked, "nobody is linked yet")
	require.GreaterOrEqual(t, before.Examined, 2)
	w.link(true)
	after := count()
	require.Equal(t, before.Examined, after.Examined)
	require.Positive(t, after.NoAccess)
	require.Equal(t, after.Examined, after.NoAccess+after.Unlinked)
	require.False(t, after.Strict)

	_, err := w.db.ExecContext(w.ctx, `DROP TABLE user_identities`)
	require.NoError(t, err)
	_, err = w.c.chatAllowlistSenders(w.ctx)
	require.Error(t, err)
	require.NotContains(t, err.Error(), "00", "the report names nobody")
}

// While the accounts cannot be read, strict refuses also a linked person, and
// the unset key lets the allowlist decide, as before.
func TestChannelCompat1472_AnOutageDoesNotOpenStrict(t *testing.T) {
	for config, admitted := range map[string]bool{"identity:\n  channel_compat: strict\n": false, "": true} {
		w := newCompat1472(t, config)
		w.link(false)
		require.True(t, w.reaches(w.telegram, true), config)
		_, err := w.db.ExecContext(w.ctx, `DROP TABLE user_identities`)
		require.NoError(t, err)
		said := w.new(func() { require.Equal(t, admitted, w.reaches(w.telegram, admitted), config) })
		require.Equal(t, admitted, w.reaches(w.slack, admitted), config)
		if !admitted {
			require.Len(t, said, 1)
			require.Contains(t, said[0].text, "I can't check your access right now")
		}
	}
}

// Without an identity store the shim is still there, so a reload to strict
// cannot leave the allowlists open.
func TestChannelCompat1472_StrictWithoutAnAccountStore(t *testing.T) {
	w := newCompat1472(t, "")
	w.c.repos.Identity, w.c.chatShim, w.c.chatShimOnce = nil, nil, sync.Once{}
	w.bot.SetIdentityShim(w.c.chatAuthShim())
	require.True(t, w.reaches(w.telegram, true))
	w.c.stagedConfig = load1472(t, "identity:\n  channel_compat: strict\n")
	w.c.applyHotConfig()
	require.False(t, w.reaches(w.telegram, false))
}

// identity.link_code_ttl decides how long a code lives; it was always 10 minutes.
func TestChannelCompat1472_LinkCodeLifetime(t *testing.T) {
	w := newCompat1472(t, "identity:\n  link_code_ttl: 5m\n")
	w.c.repos.LinkCodes = sqlite.NewLinkCodeRepository(w.db.DB)
	w.c.repos.AdminAudit = sqlite.NewAdminAuditRepository(w.db.DB)
	acc := w.c.newAccountsService(w.c.repos.Identity)
	actor := authz.Actor{Principal: "test", Source: "cli"}
	u, err := acc.Create(w.ctx, authz.CreateRequest{DisplayName: "Member", Role: authz.RoleUser, Projects: []string{"beta"}}, actor)
	require.NoError(t, err)
	lifetime := func() time.Duration {
		t.Helper()
		_, err := w.db.ExecContext(w.ctx, `DELETE FROM link_codes`)
		require.NoError(t, err)
		before := time.Now()
		_, err = acc.IssueLinkCode(w.ctx, u.ID, actor)
		require.NoError(t, err)
		codes, err := w.c.repos.LinkCodes.OutstandingLinkCodes(w.ctx, u.ID)
		require.NoError(t, err)
		require.Len(t, codes, 1)
		return codes[0].ExpiresAt.Sub(before).Round(time.Minute)
	}
	require.Equal(t, 5*time.Minute, lifetime())
	w.c.stagedConfig = load1472(t, "identity:\n  link_code_ttl: 20m\n")
	w.c.applyHotConfig()
	require.Equal(t, 20*time.Minute, lifetime(), "after a reload")
	require.Equal(t, 20*time.Minute, acc.LinkCodeTTL(), "what the pages quote")
}

// Until 2027.1.0 any duration was accepted and ignored. A daemon with 24h in its
// file must still start: it issues codes of an hour and says so.
func TestChannelCompat1472_ALinkCodeTTLOutsideTheBoundsStarts(t *testing.T) {
	root := t.TempDir()
	cfg := load1472(t, fmt.Sprintf(`server:
  address: 127.0.0.1:0
database:
  driver: sqlite
  path: %s
storage:
  artifacts_path: %s
node:
  profile: ui
  serve_api: true
identity:
  link_code_ttl: 24h
`, filepath.Join(root, "vornik.db"), filepath.Join(root, "artifacts")))
	for _, dir := range []string{"projects", "swarms", "workflows"} {
		require.NoError(t, os.MkdirAll(filepath.Join(root, "configs", dir), 0o755))
	}
	t.Setenv("VORNIK_CONFIGS_DIR", filepath.Join(root, "configs"))
	c, err := newUnitTestContainer(t, cfg, "")
	require.NoError(t, err)
	acc := c.newAccountsService(c.repos.Identity)
	actor := authz.Actor{Principal: "test", Source: "cli"}
	u, err := acc.Create(t.Context(), authz.CreateRequest{DisplayName: "Member", Role: authz.RoleAdmin}, actor)
	require.NoError(t, err)
	_, err = acc.IssueLinkCode(t.Context(), u.ID, actor)
	require.NoError(t, err)
	codes, err := c.repos.LinkCodes.OutstandingLinkCodes(t.Context(), u.ID)
	require.NoError(t, err)
	require.Len(t, codes, 1)
	require.InDelta(t, time.Hour, time.Until(codes[0].ExpiresAt), float64(time.Minute))

	const says = `identity.link_code_ttl: "24h" is outside 1m to 1h, so 1h is used`
	var log bytes.Buffer
	c.Logger = zerolog.New(&log)
	c.logIdentityWarnings(cfg)
	var line struct{ Level, Message string }
	require.NoError(t, json.Unmarshal(log.Bytes(), &line), "one line: %s", log.String())
	require.Equal(t, "warn", line.Level)
	require.Equal(t, says, line.Message)

	req := httptest.NewRequest(http.MethodPost, "/api/v1/doctor", nil)
	req.Host = "127.0.0.1"
	rec := httptest.NewRecorder()
	c.HTTPServer.Handler.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var report struct {
		Checks []struct {
			Name, Status string
			Items        []string
		}
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &report))
	for _, check := range report.Checks {
		if check.Name == "config_undeclared_keys" {
			require.Equal(t, "WARNING", check.Status)
			require.Contains(t, check.Items, says)
			return
		}
	}
	t.Fatal("the doctor did not run config_undeclared_keys")
}
