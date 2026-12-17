package api

// GitHub #1109 (LLD 22, amendment 2026-12-16): a companion key may carry a
// default expiry for remember. A household voice assistant's model does not
// pass ttl_days reliably, so its notes expired after the 30-day class
// default; the key's default now applies when a call passes none.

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

	"vornik.io/vornik/internal/apikey"
	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/persistence"
)

func seedKeyWithRememberTTL1109(t *testing.T, repo *memAPIKeyRepo, projectID string, ttlDays int) string {
	t.Helper()
	raw, err := apikey.Generate(projectID)
	require.NoError(t, err)
	require.NoError(t, repo.Create(context.Background(), &persistence.APIKey{
		ID: "akey-house-" + projectID, ProjectID: projectID, Name: "household",
		KeyHash: apikey.Hash(raw), KeyPrefix: apikey.DisplayPrefix(raw),
		ClientKind: "household", MemoryRead: true, MemoryWrite: true,
		RememberDefaultTTLDays: ttlDays, CreatedAt: time.Now().UTC(),
	}))
	return raw
}

func TestCompanionRemember1109_KeyDefaultAppliesWhenTTLDaysOmitted(t *testing.T) {
	srv, keyRepo, _ := newCompanionMCPServer(t)
	fc := &fakeMemoryCompanion{}
	srv.memoryCompanion = fc
	raw := seedKeyWithRememberTTL1109(t, keyRepo, "household", 3650)

	callCompanionTool(t, srv, raw, "remember", map[string]any{"content": "the boiler service is in March"})

	require.Len(t, fc.rememberCalls, 1)
	assert.Equal(t, 3650, fc.rememberCalls[0].TTLDays, "an omitted ttl_days takes the key's default")
}

func TestCompanionRemember1109_CallTTLDaysWinsOverKeyDefault(t *testing.T) {
	srv, keyRepo, _ := newCompanionMCPServer(t)
	fc := &fakeMemoryCompanion{}
	srv.memoryCompanion = fc
	raw := seedKeyWithRememberTTL1109(t, keyRepo, "household", 3650)

	callCompanionTool(t, srv, raw, "remember", map[string]any{"content": "the plumber comes on Friday", "ttl_days": 7})

	require.Len(t, fc.rememberCalls, 1)
	assert.Equal(t, 7, fc.rememberCalls[0].TTLDays, "the call's own ttl_days wins")
}

func TestCompanionRemember1109_KeyWithoutDefaultKeepsClassDefault(t *testing.T) {
	srv, keyRepo, _ := newCompanionMCPServer(t)
	fc := &fakeMemoryCompanion{}
	srv.memoryCompanion = fc
	raw := seedKeyWithRememberTTL1109(t, keyRepo, "household", 0)

	callCompanionTool(t, srv, raw, "remember", map[string]any{"content": "a note with the class default expiry"})

	require.Len(t, fc.rememberCalls, 1)
	assert.Equal(t, 0, fc.rememberCalls[0].TTLDays, "0 leaves the class default (30 days for a companion note)")
}

func TestCompanionGrant1109_StoresAndEchoesRememberDefaultTTL(t *testing.T) {
	srv, repo := newCompanionServer(t)
	raw, _ := json.Marshal(companionGrantRequest{ProjectID: "alpha", ClientKind: "household", MemoryWrite: true, RememberDefaultTTLDays: 3650})
	rec := httptest.NewRecorder()
	srv.CompanionGrant(rec, withAuthDisabled(httptest.NewRequest(http.MethodPost, "/api/v1/companion/grant", strings.NewReader(string(raw)))))

	require.Equal(t, http.StatusCreated, rec.Code, "body=%s", rec.Body.String())
	var resp companionGrantResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	assert.Equal(t, 3650, resp.RememberDefaultTTLDays)
	require.Len(t, repo.rows, 1)
	assert.Equal(t, 3650, repo.rows[0].RememberDefaultTTLDays)
}

func TestCompanionGrant1109_RefusesRememberDefaultTTLOutOfRange(t *testing.T) {
	for _, bad := range []int{-1, rememberMaxTTLDays + 1} {
		srv, repo := newCompanionServer(t)
		raw, _ := json.Marshal(companionGrantRequest{ProjectID: "alpha", ClientKind: "household", MemoryWrite: true, RememberDefaultTTLDays: bad})
		rec := httptest.NewRecorder()
		srv.CompanionGrant(rec, withAuthDisabled(httptest.NewRequest(http.MethodPost, "/api/v1/companion/grant", strings.NewReader(string(raw)))))
		assert.Equal(t, http.StatusBadRequest, rec.Code, "value %d: body=%s", bad, rec.Body.String())
		assert.Contains(t, rec.Body.String(), "rememberDefaultTtlDays")
		assert.Empty(t, repo.rows, "value %d: no key is created", bad)
	}
}

func TestOAuthMember1109_EntryRememberDefaultTTLIsStoredOnTheKey(t *testing.T) {
	e := newHouseholdEnv1112(t, config.CompanionOAuthMemberDefault{Project: "proj-j", MemoryRead: true, MemoryWrite: true,
		RememberDefaultTTLDays: 3650})
	k, _ := approve1112(t, e)
	if k.RememberDefaultTTLDays != 3650 {
		t.Fatalf("the key carries the entry's default expiry: got %d", k.RememberDefaultTTLDays)
	}
}

// The OAuth consent hash covers the whole member entry, so changing an
// entry's default expiry between showing the consent page and approving it
// is refused as a changed entry (LLD 22 amendment, "What it costs"; review
// round 1 F4). The same property makes a page left open across the upgrade
// that added the field fail once.
func TestMemberEntryHash1109_CoversTheRememberDefault(t *testing.T) {
	e := &config.CompanionOAuthMemberDefault{Project: "p", MemoryWrite: true}
	before := memberEntryHash(e)
	e.RememberDefaultTTLDays = 3650
	assert.NotEqual(t, before, memberEntryHash(e),
		"a changed default expiry must change the consent hash")
}
