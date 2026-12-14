package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"vornik.io/vornik/internal/auth"
	"vornik.io/vornik/internal/persistence"
)

// GitHub #1021 (the 2026.12.2 whole-change audit, reviews ce6f and 45de):
// the OAuth server mints nothing for a dead key, leaves no stray token when a
// mint fails half way, and counts a registration only once it is stored.

// flakyOAuth673 fails the store calls its flags name.
type flakyOAuth673 struct {
	persistence.CompanionOAuthRepository
	failRefreshInsert, failClientInsert bool
}

func (f *flakyOAuth673) CreateOAuthToken(ctx context.Context, t persistence.OAuthToken) error {
	if f.failRefreshInsert && t.Kind == persistence.OAuthTokenRefresh {
		return errors.New("disk full")
	}
	return f.CompanionOAuthRepository.CreateOAuthToken(ctx, t)
}

func (f *flakyOAuth673) CreateOAuthClient(ctx context.Context, c persistence.OAuthClient) error {
	if f.failClientInsert {
		return errors.New("disk full")
	}
	return f.CompanionOAuthRepository.CreateOAuthClient(ctx, c)
}

// withAudit rebuilds e's server with an audit recorder and store.
func (e *oauthEnv673) withAudit(store persistence.CompanionOAuthRepository) *memAdminAudit673 {
	a := &memAdminAudit673{}
	e.s = NewServer(WithConfig(e.cfg), WithCompanionOAuth(store), WithAPIKeyRepository(e.keys), WithAdminAuditRepository(a))
	e.mux = http.NewServeMux()
	e.s.registerCompanionOAuth(e.mux)
	return a
}

func (e *oauthEnv673) refreshWith(client, rt string) *httptest.ResponseRecorder {
	return e.form(oauthTokenPath, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {rt}, "client_id": {client}})
}

func refusedRow(rows []persistence.AdminAuditEntry) *persistence.AdminAuditEntry {
	for i := range rows {
		if rows[i].Action == "companion.oauth.refused" {
			return &rows[i]
		}
	}
	return nil
}

func TestCompanionOAuth1021_RefreshAgainstARevokedKeyIsRefused(t *testing.T) {
	e := newOAuthEnv673(t)
	audit := e.withAudit(e.repo)
	client := e.register()
	raw, keyID := e.code(client, time.Now().Add(time.Minute))
	first := decode673(t, e.exchange(client, raw))
	if err := e.keys.Revoke(context.Background(), keyID); err != nil {
		t.Fatal(err)
	}

	rec := e.refreshWith(client, first["refresh_token"].(string))
	if rec.Code != http.StatusBadRequest || decode673(t, rec)["error"] != "invalid_grant" {
		t.Fatalf("refresh on a revoked key: %d %s", rec.Code, rec.Body.String())
	}
	if _, has := decode673(t, rec)["access_token"]; has {
		t.Fatal("a token was minted for a revoked key")
	}
	tok, err := e.repo.OAuthTokenByHash(context.Background(), auth.HashOAuthToken(first["refresh_token"].(string)))
	if err != nil || tok.RevokedAt == nil {
		t.Fatalf("the family was not revoked: %+v %v", tok, err)
	}
	if refusedRow(audit.rows) == nil {
		t.Fatal("the refusal was not audited")
	}
}

func TestCompanionOAuth1021_ExchangeForAnExpiredKeyIsRefused(t *testing.T) {
	e := newOAuthEnv673(t)
	client := e.register()
	past := time.Now().Add(-time.Second)
	keyID := persistence.GenerateID("akey")
	if err := e.keys.Create(context.Background(), &persistence.APIKey{ID: keyID, ProjectID: "proj-c", Name: "connector",
		KeyHash: persistence.GenerateID("h"), KeyPrefix: "sk-vornik-y", ClientKind: "claude-connector", CreatedAt: time.Now().Add(-time.Hour), ExpiresAt: &past}); err != nil {
		t.Fatal(err)
	}
	raw := persistence.GenerateID("rawcode")
	if err := e.repo.CreateOAuthCode(context.Background(), persistence.OAuthCode{ID: persistence.GenerateID("ocd"),
		CodeHash: auth.HashOAuthToken(raw), ClientID: client, KeyID: keyID, RedirectURI: cb673,
		CodeChallenge: challenge673(verifier673), Resource: resource673, FamilyID: persistence.GenerateID("fam"),
		ExpiresAt: time.Now().Add(time.Minute), CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	rec := e.exchange(client, raw)
	if rec.Code != http.StatusBadRequest || decode673(t, rec)["error"] != "invalid_grant" {
		t.Fatalf("exchange for an expired key: %d %s", rec.Code, rec.Body.String())
	}
}

func TestCompanionOAuth1021_AFailedSecondInsertLeavesNoLiveToken(t *testing.T) {
	e := newOAuthEnv673(t)
	flaky := &flakyOAuth673{CompanionOAuthRepository: e.repo}
	e.withAudit(flaky)
	client := e.register()
	raw, keyID := e.code(client, time.Now().Add(time.Minute))
	flaky.failRefreshInsert = true

	if rec := e.exchange(client, raw); rec.Code != http.StatusInternalServerError {
		t.Fatalf("exchange with a failing refresh insert: %d", rec.Code)
	}
	grants, err := e.repo.OAuthGrantsForKey(context.Background(), keyID, time.Now())
	if err != nil || len(grants) != 0 {
		t.Fatalf("a live token outlived the failed mint: %v %v", grants, err)
	}
}

func TestCompanionOAuth1021_AFailedRegistrationKeepsItsSlot(t *testing.T) {
	e := newOAuthEnv673(t)
	flaky := &flakyOAuth673{CompanionOAuthRepository: e.repo, failClientInsert: true}
	e.withAudit(flaky)
	before := e.s.oauthLimits.windowCount
	rec := e.do(http.MethodPost, oauthRegisterPath, `{"client_name":"Claude","redirect_uris":["`+cb673+`"]}`, "application/json")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("register with a failing store: %d", rec.Code)
	}
	if e.s.oauthLimits.windowCount != before {
		t.Fatalf("a failed registration used a slot: %d -> %d", before, e.s.oauthLimits.windowCount)
	}
}

func TestCompanionOAuth1021_AReuseRowNamesThePresenter(t *testing.T) {
	e := newOAuthEnv673(t)
	audit := e.withAudit(e.repo)
	client := e.register()
	raw, _ := e.code(client, time.Now().Add(time.Minute))
	e.exchange(client, raw)
	e.exchange(client, raw)
	for _, r := range audit.rows {
		if r.Action == "companion.oauth.code_reuse" {
			if r.IP != "203.0.113.7" {
				t.Fatalf("reuse row address = %q", r.IP)
			}
			return
		}
	}
	t.Fatal("no code_reuse row")
}
