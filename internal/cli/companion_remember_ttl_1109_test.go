package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// GitHub #1109 (LLD 22, amendment 2026-12-16): --remember-ttl-days reaches
// the grant as rememberDefaultTtlDays and is printed back.
func TestRunCompanionGrant1109_RememberTTLDaysForwardedAndPrinted(t *testing.T) {
	t.Cleanup(resetCompanionFlags)
	srv, captured := captureGrantRequest(t, `{
		"id":"k1","projectId":"household","clientKind":"household",
		"secret":"sk-vornik-household.xxx","keyPrefix":"sk-vornik-ho",
		"memoryRead":true,"memoryWrite":true,"rememberDefaultTtlDays":3650,
		"createdAt":"2026-12-16T10:00:00Z"
	}`)
	defer srv.Close()
	t.Setenv("VORNIK_API_URL", srv.URL)
	t.Setenv("VORNIK_API_KEY", "test-admin-key")

	companionGrantProject = "household"
	companionGrantClient = "household"
	companionGrantMemoryWrite = true
	companionGrantRememberTTLDays = 3650

	out, err := captureStdoutFunc(t, func() error { return runCompanionGrant(nil, nil) })
	require.NoError(t, err)
	var got map[string]any
	require.NoError(t, json.Unmarshal(*captured, &got))
	assert.EqualValues(t, 3650, got["rememberDefaultTtlDays"])
	assert.Contains(t, out, "3650 days")
}

// An older daemon ignores the field and mints a key whose notes expire after
// 30 days: revoke it rather than hand it out.
func TestRunCompanionGrant1109_RevokesWhenDaemonIgnoresRememberTTL(t *testing.T) {
	t.Cleanup(resetCompanionFlags)
	var deleted string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			deleted = r.URL.Path
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":"k-old","projectId":"household","clientKind":"household",
			"secret":"sk-vornik-household.xxx","keyPrefix":"sk-vornik-ho","memoryRead":true,"memoryWrite":true,
			"createdAt":"2026-12-16T10:00:00Z"}`))
	}))
	defer srv.Close()
	t.Setenv("VORNIK_API_URL", srv.URL)
	t.Setenv("VORNIK_API_KEY", "test-admin-key")

	companionGrantProject = "household"
	companionGrantClient = "household"
	companionGrantMemoryWrite = true
	companionGrantRememberTTLDays = 3650

	out, err := captureStdoutFunc(t, func() error { return runCompanionGrant(nil, nil) })
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--remember-ttl-days")
	assert.Equal(t, "/api/v1/projects/household/keys/k-old", deleted)
	assert.NotContains(t, out, "sk-vornik-household.xxx")
}
