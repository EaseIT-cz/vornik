package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// revokeTrouble1542 is a store whose caller hangs up at the moment of a
// revocation, and which then fails so many times.
type revokeTrouble1542 struct {
	persistence.CompanionOAuthRepository
	hangUp context.CancelFunc
	fails  int
}

func (r *revokeTrouble1542) RevokeOAuthFamily(ctx context.Context, family string, now time.Time) error {
	r.hangUp()
	if err := ctx.Err(); err != nil {
		return err
	}
	if r.fails > 0 {
		r.fails--
		return errors.New("database is locked")
	}
	return r.CompanionOAuthRepository.RevokeOAuthFamily(ctx, family, now)
}

// GitHub #1542: a reused refresh token means it leaked, and its family ends. A
// caller that hung up, or one failed write, left the newest token working.
func TestCompanionOAuth1542_ALeakedFamilyEndsAlthoughTheCallerHangsUp(t *testing.T) {
	e := newOAuthEnv673(t)
	client := e.register()
	raw, _ := e.code(client, time.Now().Add(time.Minute))
	first := decode673(t, e.exchange(client, raw))
	form := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {first["refresh_token"].(string)}, "client_id": {client}}
	second := decode673(t, e.form(oauthTokenPath, form))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e.s.companionOAuth = &revokeTrouble1542{CompanionOAuthRepository: e.repo, hangUp: cancel, fails: 1}
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, oauthTokenPath, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	e.mux.ServeHTTP(httptest.NewRecorder(), req)
	if e.live(second["access_token"].(string)) {
		t.Fatal("the leaked sign-in's newest token still works")
	}
}

// A revocation that cannot be stored must not be answered as done (RFC 7009 2.2.1).
func TestCompanionOAuth1542_AFailedRevocationIsNotReportedAsDone(t *testing.T) {
	e := newOAuthEnv673(t)
	client := e.register()
	raw, _ := e.code(client, time.Now().Add(time.Minute))
	tok := decode673(t, e.exchange(client, raw))["access_token"].(string)
	e.s.companionOAuth = &revokeTrouble1542{CompanionOAuthRepository: e.repo, hangUp: func() {}, fails: 99}
	if rec := e.form(oauthRevokePath, url.Values{"token": {tok}}); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("the token still works and the answer is %d", rec.Code)
	}
	e.s.companionOAuth = e.repo
	if rec := e.form(oauthRevokePath, url.Values{"token": {"vo_at_unknown"}}); rec.Code != http.StatusOK {
		t.Fatalf("an unknown token: %d, want 200", rec.Code)
	}
}
