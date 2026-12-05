package auth

import (
	"context"
	"errors"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/repotest"
)

// GitHub #673 (LLD 25 F2.7): a vo_at_ bearer is looked up by hash and stands
// for its companion key; anything else is not this backend's to judge.

const resource673 = "https://vornik.example/api/v1/mcp/companion"

type tokens673 map[string]*persistence.OAuthToken

func (m tokens673) ActiveOAuthAccessToken(_ context.Context, hash string, _ time.Time) (*persistence.OAuthToken, error) {
	if t, ok := m[hash]; ok {
		cp := *t
		return &cp, nil
	}
	return nil, persistence.ErrNotFound
}

type fixture673 struct {
	tokens  tokens673
	keys    keysByID792
	enabled bool
	b       *CompanionOAuthBackend
}

func newFixture673() *fixture673 {
	f := &fixture673{
		tokens: tokens673{HashOAuthToken("vo_at_good"): {ID: "oat1", KeyID: "akey-conn", ClientID: "oac1",
			Resource: resource673, Kind: persistence.OAuthTokenAccess}},
		keys: keysByID792{"akey-conn": {ID: "akey-conn", ProjectID: "proj", Name: "connector",
			ClientKind: "claude-connector", CreatedAt: time.Now()}},
		enabled: true,
	}
	f.b = NewCompanionOAuthBackend(CompanionOAuthBackendConfig{
		Tokens: f.tokens, Keys: f.keys, Admit: NewDBKeysBackend(nil, nil),
		Enabled:  func() bool { return f.enabled },
		Resource: func() string { return resource673 },
	})
	return f
}

func (f *fixture673) auth(token string) (*Identity, error) {
	return f.b.Authenticate(context.Background(), Credential{BearerToken: token, Path: "/api/v1/mcp/companion"})
}

func TestCompanionOAuth673_ALiveTokenIsItsKey(t *testing.T) {
	f := newFixture673()
	id, err := f.auth("vo_at_good")
	if err != nil {
		t.Fatalf("live token refused: %v", err)
	}
	row, _ := id.Extra[ExtraDBKeyRow].(*persistence.APIKey)
	if row == nil || row.ID != "akey-conn" || id.BoundProjectID != "proj" {
		t.Fatalf("identity %+v row %+v", id, row)
	}
}

func TestCompanionOAuth673_OtherBearersAreNotItsToJudge(t *testing.T) {
	f := newFixture673()
	for _, tok := range []string{"", "sk-vornik-abc", "eyJ.a.b", "vo_rt_refresh"} {
		if _, err := f.auth(tok); !errors.Is(err, ErrNoCredential) {
			t.Errorf("%q: %v, want ErrNoCredential (fall through to the other backends)", tok, err)
		}
	}
}

// Every one of these is a 401 (ErrUnauthorized), never a fall-through to a
// key backend.
func TestCompanionOAuth673_EachFailureIsRefused(t *testing.T) {
	cases := map[string]func(f *fixture673) string{
		"unknown token": func(*fixture673) string { return "vo_at_unknown" },
		"feature off": func(f *fixture673) string {
			f.enabled = false
			return "vo_at_good"
		},
		"another resource": func(f *fixture673) string {
			f.tokens[HashOAuthToken("vo_at_good")].Resource = "https://elsewhere.example/api/v1/mcp/companion"
			return "vo_at_good"
		},
		"key gone": func(f *fixture673) string {
			delete(f.keys, "akey-conn")
			return "vo_at_good"
		},
		"not a companion key": func(f *fixture673) string {
			f.keys["akey-conn"].ClientKind = ""
			return "vo_at_good"
		},
		"key revoked": func(f *fixture673) string {
			at := time.Now()
			f.keys["akey-conn"].RevokedAt = &at
			return "vo_at_good"
		},
	}
	for name, mut := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFixture673()
			tok := mut(f)
			if _, err := f.auth(tok); !errors.Is(err, ErrUnauthorized) {
				t.Fatalf("%v, want ErrUnauthorized", err)
			}
		})
	}
}

func TestHashOAuthToken673_IsSHA256Hex(t *testing.T) {
	// sha256("abc")
	if got := HashOAuthToken("abc"); got != "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" {
		t.Fatalf("got %s", got)
	}
}

// The double keeps the registered miss contract (misscontract.go).
func TestTokensDouble673_MissContract(t *testing.T) {
	repotest.AssertMiss(t, "CompanionOAuthRepository.ActiveOAuthAccessToken", func() (*persistence.OAuthToken, error) {
		return tokens673{}.ActiveOAuthAccessToken(context.Background(), "absent", time.Now())
	})
}
