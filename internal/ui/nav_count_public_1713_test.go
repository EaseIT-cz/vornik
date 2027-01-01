package ui

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/api"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
)

// GitHub #1713: /ui/static/ is public, and the 404 page of a missing file
// there has the bar. It showed a stranger how much waits in all projects, and
// ran the inbox queries on each request. The requests go through the daemon's
// own auth middleware, as they do in production.
func TestNavCount1713_AStrangerReadsNoNumberAndRunsNoQuery(t *testing.T) {
	g := newMissionRig(t)
	reads := &attentionReads{TaskRepository: sqlite.NewTaskRepository(g.db.DB)}
	WithTaskRepository(reads)(g.srv)
	g.task(g.mission("garden", "Water the garden.", nil), "Buy a can", persistence.TaskStatusAwaitingInput, nil)

	load := func(authOn bool, path, key string) *httptest.ResponseRecorder {
		h := api.AuthMiddleware(api.AuthConfig{Enabled: authOn, StaticAPIKeys: map[string][]string{"sk-operator": nil}})(
			http.StripPrefix("/ui", g.srv.Handler()))
		req := pageLoad1421("/ui" + path)
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		reads.n = 0
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	for _, path := range []string{"/static/no-such-file", "/static/", "/login?method=key"} {
		rec := load(true, path, "")
		assert.Empty(t, badges1421(rec.Body.String()), "%s (HTTP %d)", path, rec.Code)
		assert.Zero(t, reads.n, "%s: queries", path)
	}
	require.Contains(t, load(true, "/static/no-such-file", "").Body.String(), "data-phone-bar", "the case is about a page with the bar")

	// The operator's own key, and an installation without sign-in, keep the number.
	assert.Equal(t, []string{"1", "1"}, badges1421(load(true, "/no-such-page", "sk-operator").Body.String()), "operator's key")
	assert.Equal(t, []string{"1", "1"}, badges1421(load(false, "/no-such-page", "").Body.String()), "auth off")
}
