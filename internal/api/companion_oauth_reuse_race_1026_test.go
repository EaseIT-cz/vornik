package api

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"
)

// GitHub #1026 (LLD 25, amended 2026-12-05): a reuse whose revoke runs
// before the winner stores its tokens must still end the sign-in. Found as
// a flake of TestCompanionOAuth673_ConcurrentExchangeRevokesTheFamily under
// the full suite's load; the seam makes the interleaving deterministic.

// holdWinner makes the next winning claim wait at the seam until release is
// called; claimed is closed when it gets there.
func holdWinner(e *oauthEnv673) (claimed chan struct{}, release func()) {
	claimed, gate := make(chan struct{}), make(chan struct{})
	once := false
	e.s.oauthAfterClaim = func() {
		if once {
			return
		}
		once = true
		close(claimed)
		<-gate
	}
	return claimed, func() { close(gate) }
}

// raceWinner runs the winner's request up to the seam, runs the loser's
// whole request, then lets the winner mint, and returns the winner's answer.
func raceWinner(t *testing.T, e *oauthEnv673, winner, loser func() *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	t.Helper()
	claimed, release := holdWinner(e)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- winner() }()
	select {
	case <-claimed:
	case <-time.After(10 * time.Second):
		t.Fatal("the winner never reached the seam")
	}
	if rec := loser(); rec.Code != http.StatusBadRequest {
		t.Fatalf("the loser's reuse answered %d, want 400", rec.Code)
	}
	release()
	return <-done
}

func TestCompanionOAuth1026_CodeReuseBeforeTheWinnerMintsEndsTheSignIn(t *testing.T) {
	e := newOAuthEnv673(t)
	client := e.register()
	raw, _ := e.code(client, time.Now().Add(time.Minute))
	rec := raceWinner(t, e, func() *httptest.ResponseRecorder { return e.exchange(client, raw) },
		func() *httptest.ResponseRecorder { return e.exchange(client, raw) })
	if rec.Code == http.StatusOK && e.live(decode673(t, rec)["access_token"].(string)) {
		t.Fatal("the winner's token stayed live although the code was reused before it was minted")
	}
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("winner answered %d, want 400 invalid_grant", rec.Code)
	}
}

func TestCompanionOAuth1026_RefreshReuseBeforeTheWinnerMintsEndsTheSignIn(t *testing.T) {
	e := newOAuthEnv673(t)
	client := e.register()
	raw, _ := e.code(client, time.Now().Add(time.Minute))
	first := decode673(t, e.exchange(client, raw))
	rt := first["refresh_token"].(string)
	refresh := func() *httptest.ResponseRecorder {
		return e.form(oauthTokenPath, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {rt}, "client_id": {client}})
	}
	rec := raceWinner(t, e, refresh, refresh)
	if rec.Code == http.StatusOK && e.live(decode673(t, rec)["access_token"].(string)) {
		t.Fatal("the winner's token stayed live although the refresh token was reused before it was minted")
	}
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("winner answered %d, want 400 invalid_grant", rec.Code)
	}
}
