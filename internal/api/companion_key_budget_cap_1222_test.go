package api

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/apikey"
	"vornik.io/vornik/internal/auth"
	"vornik.io/vornik/internal/authsession"
	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
)

// GitHub #1222 (per-project API keys design, amendment 2026-12-21; operator
// request 2026-12-21: customers could not change a key's spending cap after
// minting). The cap is changed through PUT /api/v1/projects/{p}/keys/{kid}/budget,
// by anyone who may mint a companion key in that project, never by a key.

func budgetCapRig(t *testing.T) (*Server, *memAPIKeyRepo, *stubAdminAuditRepo, http.Handler) {
	t.Helper()
	srv, keyRepo, _ := newCompanionMCPServer(t)
	reg := registry.New()
	registry.SeedForTest(reg, map[string]*registry.Project{"companion-ana": {ID: "companion-ana"}, "companion-bob": {ID: "companion-bob"}})
	srv.projectRegistry = reg
	srv.sessionBackend = &stubSessionBackend{token: "ana-session", projects: []string{"companion-ana"}, role: auth.RoleUser, sessID: "s1", userID: "ana"}
	audit := &stubAdminAuditRepo{}
	srv.adminAuditRepo = audit
	srv.llmUsageRepo = stubUsageRepo{spend: 12.5}
	srv.featureIdentityRepo = anaOwnsHerKey{} // a member reads the spend of their own key only (#1407)
	cfg := &config.Config{}
	cfg.API.AuthEnabled = true
	return srv, keyRepo, audit, NewRouter(srv, cfg).Handler()
}

// anaOwnsHerKey binds akey-ana to the account the test session names.
type anaOwnsHerKey struct{ persistence.IdentityRepository }

func (anaOwnsHerKey) ListUsers(context.Context) ([]persistence.UserAdminView, error) {
	return []persistence.UserAdminView{{UserID: "ana", Identities: []persistence.UserIdentityRef{{Channel: "api_key", ExternalID: "akey-ana"}}}}, nil
}

func seedCappedCompanionKey(t *testing.T, repo *memAPIKeyRepo, project, id string) string {
	capUSD := 25.0 // every test starts from the console's default cap
	t.Helper()
	secret, err := apikey.Generate(project)
	require.NoError(t, err)
	require.NoError(t, repo.Create(context.Background(), &persistence.APIKey{ID: id, ProjectID: project, Name: id,
		KeyHash: apikey.Hash(secret), KeyPrefix: secret[:16], ClientKind: "claude-code", BudgetCapUSD: &capUSD, CreatedAt: time.Now().UTC()}))
	return secret
}

func sessionPut(h http.Handler, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPut, "http://localhost:8080"+path, bytes.NewReader([]byte(body)))
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	r.Header.Set("Origin", "http://localhost:8080")
	r.Header.Set("Content-Type", "application/json")
	r.AddCookie(&http.Cookie{Name: authsession.SessionCookieName, Value: "ana-session"})
	r.AddCookie(&http.Cookie{Name: authsession.CSRFCookieName, Value: authsession.CSRFToken("ana-session")})
	r.Header.Set("X-Vornik-CSRF", authsession.CSRFToken("ana-session"))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

func TestKeyBudgetCap1222_AProjectUserSetsAndClearsIt(t *testing.T) {
	_, repo, audit, h := budgetCapRig(t)
	seedCappedCompanionKey(t, repo, "companion-ana", "akey-ana")

	rec := sessionPut(h, "/api/v1/projects/companion-ana/keys/akey-ana/budget", `{"budgetCapUsd": 40}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var out struct {
		BudgetCapUSD   *float64 `json:"budgetCapUsd"`
		BudgetSpentUSD *float64 `json:"budgetSpentUsd"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out))
	require.Equal(t, 40.0, *out.BudgetCapUSD)
	require.Equal(t, 12.5, *out.BudgetSpentUSD, "the spend shown is the one the gate counts")
	k, _ := repo.GetByID(context.Background(), "akey-ana")
	require.Equal(t, 40.0, *k.BudgetCapUSD)
	require.Len(t, audit.rows, 1)
	require.Equal(t, "companion.key.budget_cap", audit.rows[0].Action)
	require.Contains(t, audit.rows[0].Before, "25")
	require.Contains(t, audit.rows[0].After, "40")

	rec = sessionPut(h, "/api/v1/projects/companion-ana/keys/akey-ana/budget", `{"budgetCapUsd": null}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	k, _ = repo.GetByID(context.Background(), "akey-ana")
	require.Nil(t, k.BudgetCapUSD, "null clears the cap")
}

func TestKeyBudgetCap1222_Refusals(t *testing.T) {
	_, repo, _, h := budgetCapRig(t)
	seedCappedCompanionKey(t, repo, "companion-ana", "akey-ana")
	seedCappedCompanionKey(t, repo, "companion-bob", "akey-bob")

	for _, body := range []string{`{"budgetCapUsd": 0}`, `{"budgetCapUsd": -1}`, `{}`, `{"budgetCapUsd": "x"}`} {
		rec := sessionPut(h, "/api/v1/projects/companion-ana/keys/akey-ana/budget", body)
		require.Equal(t, http.StatusBadRequest, rec.Code, "%s: %s", body, rec.Body.String())
	}
	// Another project's key, through this project's path or its own.
	rec := sessionPut(h, "/api/v1/projects/companion-ana/keys/akey-bob/budget", `{"budgetCapUsd": 99}`)
	require.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())
	rec = sessionPut(h, "/api/v1/projects/companion-bob/keys/akey-bob/budget", `{"budgetCapUsd": 99}`)
	require.GreaterOrEqual(t, rec.Code, 400, rec.Body.String())
	k, _ := repo.GetByID(context.Background(), "akey-bob")
	require.Equal(t, 25.0, *k.BudgetCapUSD, "a refused change landed")
}

// A key never raises a cap: a companion key is refused by its allowlist, a
// plain key by C3.
func TestKeyBudgetCap1222_NoKeyMayChangeACap(t *testing.T) {
	_, repo, _, h := budgetCapRig(t)
	companion := seedCappedCompanionKey(t, repo, "companion-ana", "akey-ana")
	plainSecret, err := apikey.Generate("companion-ana")
	require.NoError(t, err)
	require.NoError(t, repo.Create(context.Background(), &persistence.APIKey{ID: "akey-plain", ProjectID: "companion-ana", Name: "plain",
		KeyHash: apikey.Hash(plainSecret), KeyPrefix: plainSecret[:16], CreatedAt: time.Now().UTC()}))

	agentSecret, err := apikey.Generate("companion-ana")
	require.NoError(t, err)
	require.NoError(t, repo.Create(context.Background(), &persistence.APIKey{ID: "akey-agent", ProjectID: "companion-ana", Name: persistence.TaskKeyNamePrefix + "task_1222",
		KeyHash: apikey.Hash(agentSecret), KeyPrefix: agentSecret[:16], CreatedAt: time.Now().UTC()}))

	a2aSecret, err := apikey.Generate("companion-ana")
	require.NoError(t, err)
	require.NoError(t, repo.Create(context.Background(), &persistence.APIKey{ID: "akey-a2a", ProjectID: "companion-ana", Name: "a2a",
		KeyHash: apikey.Hash(a2aSecret), KeyPrefix: a2aSecret[:16], AllowedWorkflows: []string{"wf"}, CreatedAt: time.Now().UTC()}))

	for name, secret := range map[string]string{"companion": companion, "plain": plainSecret, "agent": agentSecret, "a2a": a2aSecret} {
		r := httptest.NewRequest(http.MethodPut, "/api/v1/projects/companion-ana/keys/akey-ana/budget", bytes.NewReader([]byte(`{"budgetCapUsd": 1000}`)))
		r.Header.Set("Authorization", "Bearer "+secret)
		r.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		require.Equal(t, http.StatusForbidden, rec.Code, "%s key: %s", name, rec.Body.String())
	}
	k, _ := repo.GetByID(context.Background(), "akey-ana")
	require.Equal(t, 25.0, *k.BudgetCapUSD)
}

// The setter refuses what JSON cannot carry but a form or CLI value can.
func TestSetCompanionKeyBudgetCap1222_NonFiniteAndRevoked(t *testing.T) {
	repo := &memAPIKeyRepo{}
	ctx := context.Background()
	seedCappedCompanionKey(t, repo, "p", "akey-1")
	k, _ := repo.GetByID(ctx, "akey-1")
	r := httptest.NewRequest(http.MethodPut, "/", nil)
	for _, v := range []float64{math.NaN(), math.Inf(1), math.Inf(-1), 0, -3} {
		v := v
		require.Error(t, SetCompanionKeyBudgetCap(ctx, repo, nil, k, &v, "t", "test", r), "%v accepted", v)
	}
	now := time.Now()
	k.RevokedAt = &now
	ok := 10.0
	require.ErrorIs(t, SetCompanionKeyBudgetCap(ctx, repo, nil, k, &ok, "t", "test", r), ErrKeyRevoked, "a revoked key was changed")
}

// The companion key list carries the spend the gate counts.
func TestCompanionKeysList1222_CarriesTheSpend(t *testing.T) {
	_, repo, _, h := budgetCapRig(t)
	seedCappedCompanionKey(t, repo, "companion-ana", "akey-ana")
	r := httptest.NewRequest(http.MethodGet, "http://localhost:8080/api/v1/companion/keys?projectId=companion-ana", nil)
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	r.AddCookie(&http.Cookie{Name: authsession.SessionCookieName, Value: "ana-session"})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), `"budgetSpentUsd":12.5`)

	// A revoked key carries no spend (code review 15ff F4).
	require.NoError(t, repo.Revoke(context.Background(), "akey-ana"))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, r.Clone(r.Context()))
	require.NotContains(t, rec.Body.String(), "budgetSpentUsd", rec.Body.String())
}

// Without the usage ledger the spend is omitted, never shown as 0, and the
// change still lands (design review 55d0 finding 1).
func TestKeyBudgetCap1222_NoLedgerOmitsTheSpend(t *testing.T) {
	srv, repo, _, h := budgetCapRig(t)
	srv.llmUsageRepo = nil
	seedCappedCompanionKey(t, repo, "companion-ana", "akey-ana")
	rec := sessionPut(h, "/api/v1/projects/companion-ana/keys/akey-ana/budget", `{"budgetCapUsd": 30}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.NotContains(t, rec.Body.String(), "budgetSpentUsd")
}

// A failed spend read omits the spend too (code review 58c7 F6).
func TestKeyBudgetCap1222_FailedSpendReadOmitsTheSpend(t *testing.T) {
	srv, repo, _, h := budgetCapRig(t)
	srv.llmUsageRepo = stubUsageRepo{err: context.DeadlineExceeded}
	seedCappedCompanionKey(t, repo, "companion-ana", "akey-ana")
	rec := sessionPut(h, "/api/v1/projects/companion-ana/keys/akey-ana/budget", `{"budgetCapUsd": 30}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.NotContains(t, rec.Body.String(), "budgetSpentUsd")
}

// GitHub #1407: a project member reads what their own key spent and not what a
// colleague's key spent, in the list and in the answer to a cap change.
func TestCredentialUse1407_TheAPIAnswersOwnSpendOnly(t *testing.T) {
	_, repo, _, h := budgetCapRig(t)
	seedCappedCompanionKey(t, repo, "companion-ana", "akey-ana")
	seedCappedCompanionKey(t, repo, "companion-ana", "akey-other")
	r := httptest.NewRequest(http.MethodGet, "http://localhost:8080/api/v1/companion/keys?projectId=companion-ana", nil)
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	r.AddCookie(&http.Cookie{Name: authsession.SessionCookieName, Value: "ana-session"})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var list companionKeyListResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &list))
	require.Len(t, list.Keys, 2)
	for _, k := range list.Keys {
		if k.ID == "akey-ana" {
			require.NotNil(t, k.BudgetSpentUSD, "their own key's spend is missing")
		} else {
			require.Nil(t, k.BudgetSpentUSD, "a colleague's spend is shown")
			require.NotNil(t, k.BudgetCapUSD, "the cap stays")
		}
	}
	// Until #1714 the answer hid the spend but changed the colleague's cap.
	rec = sessionPut(h, "/api/v1/projects/companion-ana/keys/akey-other/budget", `{"budgetCapUsd": 40}`)
	require.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
	require.NotContains(t, rec.Body.String(), "budgetSpentUsd")
}
