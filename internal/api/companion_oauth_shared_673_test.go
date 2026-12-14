package api

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #673 slice 4b2 (LLD 25): the grant list and the revoke are one
// implementation, shared by slice 4b1's API and the console pages.

func TestCompanionOAuthGrantRows_SortedAcrossKeysWithoutSecrets(t *testing.T) {
	e := newGrantsEnv673(t)
	kb, ka := e.key("p1", "sk-vornik-bbb"), e.key("p1", "sk-vornik-aaa")
	cb := e.grant(kb, "Claude B")
	ca := e.grant(ka, "Claude A")

	rows, err := CompanionOAuthGrantRows(context.Background(), e.repo, []*persistence.APIKey{kb, ka}, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].KeyPrefix != "sk-vornik-aaa" || rows[0].ClientID != ca || rows[1].ClientID != cb {
		t.Fatalf("rows = %+v, want aaa's client then bbb's", rows)
	}
	if rows[0].ClientName != "Claude A" || rows[0].KeyID != ka.ID || rows[0].KeyLabel != "label-sk-vornik-aaa" {
		t.Fatalf("row fields = %+v", rows[0])
	}
}

func TestRevokeCompanionOAuthGrant_AuditsOnceWithPrincipalAndAddress(t *testing.T) {
	e := newGrantsEnv673(t)
	k := e.key("p1", "sk-vornik-rv1")
	keep := e.grant(k, "Keep")
	gone := e.grant(k, "Gone")
	r := httptest.NewRequest("POST", "/ui/projects/p1/keys/oauth-revoke", nil)
	r.RemoteAddr = "198.51.100.40:5555"

	revoked, err := RevokeCompanionOAuthGrant(context.Background(), e.repo, e.audits, k, gone, "console:alice", "ui", r, time.Now().UTC())
	if err != nil || !revoked {
		t.Fatalf("revoke = %v, %v; want true, nil", revoked, err)
	}
	if len(e.audits.rows) != 1 {
		t.Fatalf("audit rows = %d, want 1", len(e.audits.rows))
	}
	a := e.audits.rows[0]
	if a.Action != "companion.oauth.revoked" || a.Principal != "console:alice" || a.Source != "ui" || a.Target != gone || a.IP != "198.51.100.40" ||
		!strings.Contains(a.After, "sk-vornik-rv1") || strings.Contains(strings.ToLower(a.After), "token") {
		t.Fatalf("audit row = %+v", a)
	}
	rows, _ := CompanionOAuthGrantRows(context.Background(), e.repo, []*persistence.APIKey{k}, time.Now().UTC())
	if len(rows) != 1 || rows[0].ClientID != keep {
		t.Fatalf("after revoke rows = %+v, want only the kept client", rows)
	}
}

func TestRevokeCompanionOAuthGrant_NoOpWritesNoRow(t *testing.T) {
	e := newGrantsEnv673(t)
	k := e.key("p1", "sk-vornik-rv2")
	r := httptest.NewRequest("POST", "/x", nil)

	revoked, err := RevokeCompanionOAuthGrant(context.Background(), e.repo, e.audits, k, "oac_made_up", "console:alice", "ui", r, time.Now().UTC())
	if err != nil || revoked {
		t.Fatalf("revoke of a made-up client = %v, %v; want false, nil", revoked, err)
	}
	if len(e.audits.rows) != 0 {
		t.Fatalf("audit rows = %d, want 0 for a no-op", len(e.audits.rows))
	}
}

func TestCompanionOAuthOn_FollowsTheLiveSwitch(t *testing.T) {
	e := newGrantsEnv673(t)
	if !e.s.CompanionOAuthOn() {
		t.Fatal("on with companion.oauth enabled and a public URL")
	}
	e.cfg.Companion.OAuth.Enabled = false
	if e.s.CompanionOAuthOn() {
		t.Fatal("still on after companion.oauth.enabled went false")
	}
}
