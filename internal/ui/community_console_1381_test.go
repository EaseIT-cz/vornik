package ui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/auth"
)

// #1381: Community's navigation led a session with the role user to a dozen
// pages that refuse it, because every caller was taken for an administrator.
// The entries stay in the page for a caller with an API key; the script takes
// them from a session whose marker says user. TestEveryPageCommunity runs it.
func TestCommunityConsole1381_UserSessionLosesAdminEntries(t *testing.T) {
	const hides = "<span hidden data-nav-open-to-all>"
	nav := func(s *Server) string {
		var b strings.Builder
		require.NoError(t, s.templates.ExecuteTemplate(&b, "nav", map[string]any{"CurrentPage": "dashboard"}))
		return b.String()
	}
	assert.Contains(t, nav(NewServer(WithAllUICallersAdmin())), hides)
	assert.Contains(t, nav(NewServer()), "document.addEventListener('DOMContentLoaded', apply)", "the links below the menu too")
	assert.NotContains(t, nav(NewServer()), hides, "elsewhere the entries start hidden")
}

// #1381: Community has no credential store (#971), and still linked to its
// page, which answered 503.
func TestCommunityConsole1381_NoCredentialsPage(t *testing.T) {
	const link = `href="/ui/credentials"`
	tabs := func(s *Server) string {
		var b strings.Builder
		require.NoError(t, s.templates.ExecuteTemplate(&b, "keysAccessTabs", keysAccessTab("keys", true)))
		return b.String()
	}
	community, enterprise := NewServer(), NewServer(WithOperatorCredentials(&storeCreds623{}))
	assert.NotContains(t, tabs(community), link)
	assert.Contains(t, tabs(enterprise), link)

	rec := httptest.NewRecorder()
	community.Handler().ServeHTTP(rec, setupAuthRequest(http.MethodGet, "/ui/credentials", auth.RoleAdmin))
	assert.Equal(t, http.StatusNotFound, rec.Code)
}
