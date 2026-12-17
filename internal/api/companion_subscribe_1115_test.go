package api

// GitHub #1115 stage 3: subscribe and unsubscribe behind the real MCP
// endpoint, with the real state machine on SQLite rows. Found at: design
// review (fe10 finding 5: only an agent admin key subscribes); tested at
// integration (the real handler), where a client would see a refusal.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/companionsub"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
)

type apiFakeFiler struct{ n int }

func (f *apiFakeFiler) File(context.Context, *persistence.APIKey, companionsub.Target) (string, string, error) {
	f.n++
	return "apr-test", f.ApprovalURL("apr-test"), nil
}

func (f *apiFakeFiler) ApprovalURL(id string) string {
	return "https://vornik.example/ui/approve/" + id
}

func (f *apiFakeFiler) Withdraw(context.Context, string) {}

const subscribeTestURL = "https://hooks.example/vornik"

func subscribeArgsOf(url string) map[string]any {
	return map[string]any{"url": url, "kinds": []string{"run"}}
}

// subscribeMakeAdmin makes the last seeded key an agent admin key of ns.
func subscribeMakeAdmin(repo *memAPIKeyRepo, ns string) {
	r := repo.rows[len(repo.rows)-1]
	r.AgentAdmin, r.AgentNamespace = true, ns
}

func subscribeServer(t *testing.T) (*Server, *memAPIKeyRepo, *apiFakeFiler, *sqlite.CompanionSubscriptionRepository) {
	t.Helper()
	srv, keyRepo, _ := newCompanionMCPServer(t)
	db := sqlitetest.Memory(t)
	subs := sqlite.NewCompanionSubscriptionRepository(db.DB)
	filer := &apiFakeFiler{}
	srv.companionSubscriber = &companionsub.Service{Subs: subs, Events: sqlite.NewCompanionEventRepository(db.DB), Filer: filer}
	return srv, keyRepo, filer, subs
}

func TestSubscribe1115_OrdinaryAndBrokerKeysRefused(t *testing.T) {
	srv, keyRepo, filer, _ := subscribeServer(t)
	plain, _ := seedCompanionKey(t, keyRepo, "alpha", nil)
	for _, tool := range []string{"subscribe", "unsubscribe"} {
		args := map[string]any{}
		if tool == "subscribe" {
			args = subscribeArgsOf(subscribeTestURL)
		}
		text, isErr := callTool(t, srv, plain, tool, args)
		assert.True(t, isErr, tool)
		assert.Contains(t, text, "SUBSCRIBE_NEEDS_AGENT_ADMIN", tool)
	}
	key, err := keyRepo.LookupActiveByHash(context.Background(), keyRepo.rows[len(keyRepo.rows)-1].KeyHash)
	require.NoError(t, err)
	for _, d := range srv.companionToolsFor(key) {
		assert.NotContains(t, []string{"subscribe", "unsubscribe"}, d.Name, "offered to an ordinary key")
	}

	bsrv, bkeys, _ := newBrokerMCPServer(t)
	bsrv.companionSubscriber = srv.companionSubscriber
	broker, _ := seedCompanionKey(t, bkeys, "broker-acme", nil)
	text, isErr := callTool(t, bsrv, broker, "subscribe", subscribeArgsOf(subscribeTestURL))
	assert.True(t, isErr)
	assert.Contains(t, text, "SUBSCRIBE_NEEDS_AGENT_ADMIN")
	assert.Zero(t, filer.n, "a refused subscribe filed a request")
}

func TestSubscribe1115_AgentAdminKeyBadURLAndTokenRefused(t *testing.T) {
	srv, keyRepo, filer, subs := subscribeServer(t)
	raw, _ := seedCompanionKey(t, keyRepo, "alpha", nil)
	subscribeMakeAdmin(keyRepo, "alpha")
	for url, code := range map[string]string{
		"http://127.0.0.1:8123/api/webhook/x": "SUBSCRIBE_BAD_URL",
		"http://192.168.1.10/hook":            "SUBSCRIBE_BAD_URL",
		"file:///etc/passwd":                  "SUBSCRIBE_BAD_URL",
	} {
		text, isErr := callTool(t, srv, raw, "subscribe", subscribeArgsOf(url))
		assert.True(t, isErr, url)
		assert.Contains(t, text, code, url)
	}
	text, isErr := callTool(t, srv, raw, "subscribe", map[string]any{"url": subscribeTestURL, "token": "x", "kinds": []string{"run"}})
	assert.True(t, isErr)
	assert.Contains(t, text, "SUBSCRIBE_TOKEN_NOT_ALLOWED")
	assert.Zero(t, filer.n)
	_, err := subs.GetByKey(context.Background(), keyRepo.rows[len(keyRepo.rows)-1].ID)
	assert.ErrorIs(t, err, persistence.ErrNotFound)
}

func TestSubscribe1115_AgentAdminSubscribesAndWhoamiShowsNoToken(t *testing.T) {
	srv, keyRepo, filer, _ := subscribeServer(t)
	raw, _ := seedCompanionKey(t, keyRepo, "alpha", nil)
	subscribeMakeAdmin(keyRepo, "alpha")
	key, err := keyRepo.LookupActiveByHash(context.Background(), keyRepo.rows[len(keyRepo.rows)-1].KeyHash)
	require.NoError(t, err)
	var offered []string
	for _, d := range srv.companionToolsFor(key) {
		offered = append(offered, d.Name)
	}
	assert.Subset(t, offered, []string{"subscribe", "unsubscribe"})

	text, isErr := callTool(t, srv, raw, "subscribe", map[string]any{"url": subscribeTestURL, "credential": "HOOK_TOKEN", "kinds": []string{"run", "approval"}})
	require.False(t, isErr, text)
	var res companionsub.Result
	require.NoError(t, json.Unmarshal([]byte(text), &res))
	assert.Equal(t, "awaiting_approval", res.Effect)
	assert.Equal(t, "apr-test", res.RequestID)
	assert.Equal(t, 1, filer.n)

	text, isErr = callTool(t, srv, raw, "whoami", map[string]any{})
	require.False(t, isErr, text)
	var who struct {
		Subscription map[string]any `json:"subscription"`
	}
	require.NoError(t, json.Unmarshal([]byte(text), &who))
	assert.Equal(t, "pending_approval", who.Subscription["state"])
	assert.Equal(t, "HOOK_TOKEN", who.Subscription["credential"])
	assert.NotContains(t, text, "secret://", "whoami shows the credential name only")

	text, isErr = callTool(t, srv, raw, "unsubscribe", map[string]any{})
	require.False(t, isErr, text)
	assert.JSONEq(t, `{"deleted":true}`, text)
	text, _ = callTool(t, srv, raw, "whoami", map[string]any{})
	assert.False(t, strings.Contains(text, `"subscription"`), text)
}

func TestSubscribe1115_NotOfferedWithoutAPushLoop(t *testing.T) {
	srv, keyRepo, _ := newCompanionMCPServer(t)
	raw, _ := seedCompanionKey(t, keyRepo, "alpha", nil)
	subscribeMakeAdmin(keyRepo, "alpha")
	key, err := keyRepo.LookupActiveByHash(context.Background(), keyRepo.rows[len(keyRepo.rows)-1].KeyHash)
	require.NoError(t, err)
	for _, d := range srv.companionToolsFor(key) {
		assert.NotEqual(t, "subscribe", d.Name)
	}
	text, isErr := callTool(t, srv, raw, "subscribe", subscribeArgsOf(subscribeTestURL))
	assert.True(t, isErr)
	assert.Contains(t, text, "SUBSCRIBE_UNAVAILABLE")
	assert.False(t, srv.featureFlags()["companion-subscribe"])
}

// Operator decision 2026-12-16: rotating a key carries its subscription to
// the new key. Found at: review (stage 1's as-built note: rotation revoked
// the old key and so deleted its subscription); tested at integration: the
// real rotate handler on SQLite. The agent admin key's rotation also
// succeeds now: its replacement is created in the transaction that revokes
// it (one live agent admin key per namespace, migration 210).
func TestRotateAPIKey1115_CarriesTheSubscription(t *testing.T) {
	db := sqlitetest.Memory(t)
	keys := sqlite.NewAPIKeyRepository(db.DB)
	subs := sqlite.NewCompanionSubscriptionRepository(db.DB)
	ctx := context.Background()
	prior := &persistence.APIKey{ID: "akey-old", ProjectID: "hermes--home", Name: "agent-admin-hermes", KeyHash: "h-old",
		KeyPrefix: "sk-vornik-xx", CreatedAt: time.Now().UTC(), ClientKind: "hermes", AgentAdmin: true, AgentNamespace: "hermes"}
	require.NoError(t, keys.Create(ctx, prior))
	require.NoError(t, subs.Upsert(ctx, persistence.CompanionSubscription{APIKeyID: prior.ID, URL: subscribeTestURL,
		TokenFrom: "secret://hermes/HOOK", Kinds: []string{"approval"}, Cursor: 5, State: "active"}))

	s := newAPIKeyServer(keys)
	rec := httptest.NewRecorder()
	s.RotateAPIKey(rec, httptest.NewRequest(http.MethodPost, "/api/v1/projects/hermes--home/keys/akey-old/rotate", nil), prior.ID)
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	var out struct {
		ID string `json:"id"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out))

	moved, err := subs.GetByKey(ctx, out.ID)
	require.NoError(t, err, "the new key has no subscription")
	assert.Equal(t, int64(5), moved.Cursor)
	assert.Equal(t, "active", moved.State)
	_, err = subs.GetByKey(ctx, prior.ID)
	assert.ErrorIs(t, err, persistence.ErrNotFound)
	old, err := keys.GetByID(ctx, prior.ID)
	require.NoError(t, err)
	assert.NotNil(t, old.RevokedAt, "the old key is still live")
}
