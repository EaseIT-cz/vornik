package auth

import (
	"context"
	"errors"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/repotest"
)

// GitHub #1227 (LLD 25, Amendment 2026-12-21): a vo_tk_ bearer is a one-use
// ticket for one tool call by its key; anything else is not this backend's
// to judge.

type tickets1227 map[string]*persistence.CompanionCallTicket

func (m tickets1227) ConsumeCallTicket(_ context.Context, hash string, _ time.Time) (*persistence.CompanionCallTicket, error) {
	t, ok := m[hash]
	if !ok || t.UsedAt != nil {
		return nil, persistence.ErrNotFound
	}
	now := time.Now()
	t.UsedAt = &now
	cp := *t
	return &cp, nil
}

type fixture1227 struct {
	tickets tickets1227
	keys    keysByID792
	b       *CompanionTicketBackend
}

func newFixture1227() *fixture1227 {
	f := &fixture1227{
		tickets: tickets1227{HashOAuthToken("vo_tk_good"): {KeyID: "akey-cc", Tool: "delegate"}},
		keys: keysByID792{"akey-cc": {ID: "akey-cc", ProjectID: "proj", Name: "companion",
			ClientKind: "claude-code", CreatedAt: time.Now()}},
	}
	f.b = NewCompanionTicketBackend(CompanionTicketBackendConfig{Tickets: f.tickets, Keys: f.keys, Admit: NewDBKeysBackend(nil, nil)})
	return f
}

func (f *fixture1227) auth(token string) (*Identity, error) {
	return f.b.Authenticate(context.Background(), Credential{BearerToken: token, Path: "/api/v1/mcp/companion"})
}

func TestCompanionTicket1227_ALiveTicketIsItsKeyOnce(t *testing.T) {
	f := newFixture1227()
	id, err := f.auth("vo_tk_good")
	if err != nil {
		t.Fatalf("live ticket refused: %v", err)
	}
	row, _ := id.Extra[ExtraDBKeyRow].(*persistence.APIKey)
	if row == nil || row.ID != "akey-cc" || id.BoundProjectID != "proj" {
		t.Fatalf("identity %+v row %+v", id, row)
	}
	if tool, _ := id.Extra[ExtraCompanionTicketTool].(string); tool != "delegate" {
		t.Fatalf("ticket tool %q, want delegate", tool)
	}
	if _, err := f.auth("vo_tk_good"); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("second use: %v, want ErrUnauthorized", err)
	}
}

func TestCompanionTicket1227_OtherBearersAreNotItsToJudge(t *testing.T) {
	f := newFixture1227()
	for _, tok := range []string{"", "sk-vornik-abc", "vo_at_access", "eyJ.a.b"} {
		if _, err := f.auth(tok); !errors.Is(err, ErrNoCredential) {
			t.Errorf("%q: %v, want ErrNoCredential", tok, err)
		}
	}
}

func TestCompanionTicket1227_EachFailureIsRefused(t *testing.T) {
	cases := map[string]func(f *fixture1227) string{
		"unknown ticket": func(*fixture1227) string { return "vo_tk_unknown" },
		"key gone": func(f *fixture1227) string {
			delete(f.keys, "akey-cc")
			return "vo_tk_good"
		},
		"not a companion key (review 576c)": func(f *fixture1227) string {
			f.keys["akey-cc"].ClientKind = ""
			return "vo_tk_good"
		},
		"key revoked": func(f *fixture1227) string {
			at := time.Now()
			f.keys["akey-cc"].RevokedAt = &at
			return "vo_tk_good"
		},
		"not wired": func(f *fixture1227) string {
			f.b = NewCompanionTicketBackend(CompanionTicketBackendConfig{})
			return "vo_tk_good"
		},
	}
	for name, mut := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFixture1227()
			tok := mut(f)
			if _, err := f.auth(tok); !errors.Is(err, ErrUnauthorized) {
				t.Fatalf("%v, want ErrUnauthorized", err)
			}
		})
	}
}

// The double keeps the registered miss contract (misscontract.go).
func TestTicketsDouble1227_MissContract(t *testing.T) {
	repotest.AssertMiss(t, "CompanionCallTickets.ConsumeCallTicket", func() (*persistence.CompanionCallTicket, error) {
		return tickets1227{}.ConsumeCallTicket(context.Background(), "absent", time.Now())
	})
}
