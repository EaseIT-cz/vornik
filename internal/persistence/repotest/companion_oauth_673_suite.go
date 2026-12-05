package repotest

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
)

// GitHub #673 (LLD 25 F2.3 to F2.8): the companion OAuth tables' contract on
// both drivers. A code or refresh token is claimed exactly once, even by
// concurrent claims; an access token is live only while it and its key are;
// a family, a key and a client revoke as units; idle clients are deleted
// with their tokens.

type oauth673 struct {
	t    *testing.T
	repo persistence.CompanionOAuthRepository
	keys persistence.APIKeyRepository
	ctx  context.Context
	now  time.Time
}

func (s oauth673) key() string {
	s.t.Helper()
	id := uniqueID("akey-673")
	if err := s.keys.Create(s.ctx, &persistence.APIKey{ID: id, ProjectID: "proj-673", Name: "connector", KeyHash: uniqueID("h673"),
		KeyPrefix: "sk-vornik-x", ClientKind: "claude-connector", CreatedAt: s.now}); err != nil {
		s.t.Fatalf("create key: %v", err)
	}
	return id
}

func (s oauth673) client() string {
	s.t.Helper()
	id := uniqueID("oac")
	if err := s.repo.CreateOAuthClient(s.ctx, persistence.OAuthClient{ID: id, Name: "Claude",
		RedirectURIs: []string{"https://claude.ai/api/mcp/auth_callback"}, CreatedAt: s.now}); err != nil {
		s.t.Fatalf("create client: %v", err)
	}
	return id
}

func (s oauth673) token(kind, clientID, keyID, family string, expires time.Time) persistence.OAuthToken {
	s.t.Helper()
	tok := persistence.OAuthToken{ID: uniqueID("oat"), TokenHash: uniqueID("th"), Kind: kind, ClientID: clientID, KeyID: keyID,
		Resource: "https://vornik.example/api/v1/mcp/companion", FamilyID: family, FamilyStartedAt: s.now,
		ExpiresAt: expires, CreatedAt: s.now}
	if err := s.repo.CreateOAuthToken(s.ctx, tok); err != nil {
		s.t.Fatalf("create token: %v", err)
	}
	return tok
}

// RunCompanionOAuthSuite runs the contract.
func RunCompanionOAuthSuite(t *testing.T, repo persistence.CompanionOAuthRepository, keys persistence.APIKeyRepository) {
	s := oauth673{t: t, repo: repo, keys: keys, ctx: context.Background(), now: time.Now().UTC().Truncate(time.Second)}
	t.Run("a client round-trips; an unknown one is not found", s.clientRoundTrip)
	t.Run("a code is claimed once; the second claim returns it with ErrOAuthConsumed", s.codeOnce)
	t.Run("of concurrent refresh claims exactly one wins (LLD 25 F2.6, review 5e50 F4)", s.concurrentRefresh)
	t.Run("of concurrent code claims exactly one wins, and every loser gets the row (review 3ff0 F1)", s.concurrentCode)
	t.Run("an access token is live only while it, and its key, are", s.accessLiveness)
	t.Run("a family revokes as one; the key and one client revoke their tokens", s.revocation)
	t.Run("an idle client goes with its tokens; one with a live token stays", s.idleClients)
}

func (s oauth673) clientRoundTrip(t *testing.T) {
	s.t = t // helpers fail this subtest, not the parent
	id := s.client()
	got, err := s.repo.GetOAuthClient(s.ctx, id)
	if err != nil || got.Name != "Claude" || len(got.RedirectURIs) != 1 || got.RedirectURIs[0] != "https://claude.ai/api/mcp/auth_callback" {
		t.Fatalf("got %+v, %v", got, err)
	}
	if _, err := s.repo.GetOAuthClient(s.ctx, "oac-missing"); !errors.Is(err, persistence.ErrNotFound) {
		t.Fatalf("missing client: %v", err)
	}
}

func (s oauth673) codeOnce(t *testing.T) {
	s.t = t // helpers fail this subtest, not the parent
	c := persistence.OAuthCode{ID: uniqueID("ocd"), CodeHash: uniqueID("ch"), ClientID: s.client(), KeyID: s.key(),
		RedirectURI: "https://claude.ai/api/mcp/auth_callback", CodeChallenge: "chal", Resource: "res",
		FamilyID: uniqueID("fam"), ExpiresAt: s.now.Add(time.Minute), CreatedAt: s.now}
	if err := s.repo.CreateOAuthCode(s.ctx, c); err != nil {
		t.Fatal(err)
	}
	got, err := s.repo.ConsumeOAuthCode(s.ctx, c.CodeHash, s.now)
	if err != nil || got.FamilyID != c.FamilyID || got.CodeChallenge != "chal" || !got.ExpiresAt.Equal(c.ExpiresAt) {
		t.Fatalf("first claim: %+v, %v", got, err)
	}
	again, err := s.repo.ConsumeOAuthCode(s.ctx, c.CodeHash, s.now)
	if !errors.Is(err, persistence.ErrOAuthConsumed) || again == nil || again.FamilyID != c.FamilyID {
		t.Fatalf("second claim: %+v, %v", again, err)
	}
	if _, err := s.repo.ConsumeOAuthCode(s.ctx, "no-such-hash", s.now); !errors.Is(err, persistence.ErrNotFound) {
		t.Fatalf("unknown code: %v", err)
	}
}

func (s oauth673) concurrentRefresh(t *testing.T) {
	s.t = t // helpers fail this subtest, not the parent
	rt := s.token(persistence.OAuthTokenRefresh, s.client(), s.key(), uniqueID("fam"), s.now.Add(time.Hour))
	const n = 8
	var wg sync.WaitGroup
	var mu sync.Mutex
	wins, used := 0, 0
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := s.repo.ConsumeOAuthRefreshToken(s.ctx, rt.TokenHash, s.now)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				wins++
			case errors.Is(err, persistence.ErrOAuthConsumed):
				used++
			default:
				t.Errorf("claim: %v", err)
			}
		}()
	}
	wg.Wait()
	if wins != 1 || used != n-1 {
		t.Fatalf("wins %d, already-used %d", wins, used)
	}
}

func (s oauth673) accessLiveness(t *testing.T) {
	s.t = t // helpers fail this subtest, not the parent
	client, key := s.client(), s.key()
	at := s.token(persistence.OAuthTokenAccess, client, key, uniqueID("fam"), s.now.Add(time.Hour))
	got, err := s.repo.ActiveOAuthAccessToken(s.ctx, at.TokenHash, s.now)
	if err != nil || got.KeyID != key || got.ClientID != client {
		t.Fatalf("live token: %+v, %v", got, err)
	}
	if _, err := s.repo.ActiveOAuthAccessToken(s.ctx, at.TokenHash, s.now.Add(time.Hour).Add(time.Second)); !errors.Is(err, persistence.ErrNotFound) {
		t.Fatalf("expired token served: %v", err)
	}
	rt := s.token(persistence.OAuthTokenRefresh, client, key, uniqueID("fam"), s.now.Add(time.Hour))
	if _, err := s.repo.ActiveOAuthAccessToken(s.ctx, rt.TokenHash, s.now); !errors.Is(err, persistence.ErrNotFound) {
		t.Fatalf("a refresh token served as access: %v", err)
	}
	if err := s.keys.Revoke(s.ctx, key); err != nil {
		t.Fatal(err)
	}
	if _, err := s.repo.ActiveOAuthAccessToken(s.ctx, at.TokenHash, s.now); !errors.Is(err, persistence.ErrNotFound) {
		t.Fatalf("a token of a revoked key served: %v", err)
	}
}

func (s oauth673) revocation(t *testing.T) {
	s.t = t // helpers fail this subtest, not the parent
	client, key := s.client(), s.key()
	fam := uniqueID("fam")
	a1 := s.token(persistence.OAuthTokenAccess, client, key, fam, s.now.Add(time.Hour))
	r1 := s.token(persistence.OAuthTokenRefresh, client, key, fam, s.now.Add(time.Hour))
	other := s.token(persistence.OAuthTokenAccess, client, key, uniqueID("fam"), s.now.Add(time.Hour))
	if err := s.repo.RevokeOAuthFamily(s.ctx, fam, s.now); err != nil {
		t.Fatal(err)
	}
	if _, err := s.repo.ActiveOAuthAccessToken(s.ctx, a1.TokenHash, s.now); !errors.Is(err, persistence.ErrNotFound) {
		t.Fatalf("revoked family's access token served: %v", err)
	}
	if got, err := s.repo.OAuthTokenByHash(s.ctx, r1.TokenHash); err != nil || got.RevokedAt == nil {
		t.Fatalf("refresh token not revoked with its family: %+v, %v", got, err)
	}
	if _, err := s.repo.ActiveOAuthAccessToken(s.ctx, other.TokenHash, s.now); err != nil {
		t.Fatalf("another family was revoked: %v", err)
	}

	grants, err := s.repo.OAuthGrantsForKey(s.ctx, key, s.now)
	if err != nil || len(grants) != 1 || grants[0].ClientID != client || grants[0].ClientName != "Claude" {
		t.Fatalf("grants %+v, %v", grants, err)
	}
	ok, err := s.repo.RevokeOAuthClientForKey(s.ctx, key, client, s.now)
	if err != nil || !ok {
		t.Fatalf("revoke client: %v %v", ok, err)
	}
	if ok, _ := s.repo.RevokeOAuthClientForKey(s.ctx, key, client, s.now); ok {
		t.Fatal("a second revoke found live tokens")
	}
	if grants, _ := s.repo.OAuthGrantsForKey(s.ctx, key, s.now); len(grants) != 0 {
		t.Fatalf("grants after revoke: %+v", grants)
	}

	k2 := s.key()
	t2 := s.token(persistence.OAuthTokenAccess, client, k2, uniqueID("fam"), s.now.Add(time.Hour))
	if err := s.repo.RevokeOAuthForKey(s.ctx, k2, s.now); err != nil {
		t.Fatal(err)
	}
	if _, err := s.repo.ActiveOAuthAccessToken(s.ctx, t2.TokenHash, s.now); !errors.Is(err, persistence.ErrNotFound) {
		t.Fatalf("token served after its key's revocation: %v", err)
	}
}

func (s oauth673) idleClients(t *testing.T) {
	s.t = t // helpers fail this subtest, not the parent
	idle, busy := s.client(), s.client()
	key := s.key()
	dead := s.token(persistence.OAuthTokenAccess, idle, key, uniqueID("fam"), s.now.Add(-time.Minute))
	s.token(persistence.OAuthTokenAccess, busy, key, uniqueID("fam"), s.now.Add(time.Hour))
	n, err := s.repo.DeleteIdleOAuthClients(s.ctx, s.now.Add(time.Second), s.now)
	if err != nil || n < 1 {
		t.Fatalf("deleted %d, %v", n, err)
	}
	if _, err := s.repo.GetOAuthClient(s.ctx, idle); !errors.Is(err, persistence.ErrNotFound) {
		t.Fatalf("idle client kept: %v", err)
	}
	if _, err := s.repo.OAuthTokenByHash(s.ctx, dead.TokenHash); !errors.Is(err, persistence.ErrNotFound) {
		t.Fatalf("idle client's token kept: %v", err)
	}
	if _, err := s.repo.GetOAuthClient(s.ctx, busy); err != nil {
		t.Fatalf("a client with a live token was deleted: %v", err)
	}
	if err := s.repo.TouchOAuthClient(s.ctx, busy, s.now); err != nil {
		t.Fatal(err)
	}
}

func (s oauth673) concurrentCode(t *testing.T) {
	s.t = t // helpers fail this subtest, not the parent
	c := persistence.OAuthCode{ID: uniqueID("ocd"), CodeHash: uniqueID("ch"), ClientID: s.client(), KeyID: s.key(),
		RedirectURI: "https://claude.ai/api/mcp/auth_callback", CodeChallenge: "chal", Resource: "res",
		FamilyID: uniqueID("fam"), ExpiresAt: s.now.Add(time.Minute), CreatedAt: s.now}
	if err := s.repo.CreateOAuthCode(s.ctx, c); err != nil {
		t.Fatal(err)
	}
	const n = 8
	var wg sync.WaitGroup
	var mu sync.Mutex
	wins, used := 0, 0
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := s.repo.ConsumeOAuthCode(s.ctx, c.CodeHash, s.now)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				wins++
			case errors.Is(err, persistence.ErrOAuthConsumed) && got != nil && got.FamilyID == c.FamilyID:
				used++
			default:
				t.Errorf("claim: %+v, %v", got, err)
			}
		}()
	}
	wg.Wait()
	if wins != 1 || used != n-1 {
		t.Fatalf("wins %d, already-used with the row %d", wins, used)
	}
}
