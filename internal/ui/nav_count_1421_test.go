package ui

import (
	"context"
	"net/http"
	"net/http/httptest"
	"regexp"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
)

// attentionReads counts the queries for what waits for a person.
type attentionReads struct {
	persistence.TaskRepository
	n int
}

func (c *attentionReads) List(ctx context.Context, f persistence.TaskFilter) ([]*persistence.Task, error) {
	if f.PageSize == inboxAttentionPageSize {
		c.n++
	}
	return c.TaskRepository.List(ctx, f)
}

var railBadge1421 = regexp.MustCompile(`class="[^"]*\brail-badge\b[^"]*"[^>]*>\s*(\d+)\s*<`)

func badges1421(page string) (out []string) {
	for _, m := range railBadge1421.FindAllStringSubmatch(page, -1) {
		out = append(out, m[1])
	}
	return out
}

// pageLoad1421 is a browser opening the address.
func pageLoad1421(path string) *http.Request {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("Accept", "text/html")
	req.Header.Set("Sec-Fetch-Mode", "navigate")
	req.Header.Set("Sec-Fetch-Dest", "document")
	return req
}

// GitHub #1421: the missions list and a mission's page showed no number at
// Needs you while a job waited. Every page says what the inbox says, for the
// projects of the person who asks, and counts once per page (two queries:
// what waits, and what failed today).
func TestNavCount1421_TheSameOnEveryPageInThePersonsScope(t *testing.T) {
	g := newMissionRig(t)
	reads := &attentionReads{TaskRepository: sqlite.NewTaskRepository(g.db.DB)}
	WithTaskRepository(reads)(g.srv)
	garden := g.mission("garden", "Water the garden.", nil)
	for _, m := range []*persistence.Mission{garden, garden, g.mission("assistant", "Sort the mail.", nil)} {
		g.task(m, "Buy a can", persistence.TaskStatusAwaitingInput, nil)
	}

	for _, who := range []struct {
		name  string
		as    keysSessionBackend
		want  string
		pages []string
	}{
		{"administrator", admin794, "3", []string{"/", "/inbox", "/missions", missionPath(garden), "/tasks", "/live", "/diagnostics", "/account", "/no-such-page"}},
		{"member of assistant", member754, "1", []string{"/inbox", "/tasks", "/live", "/diagnostics", "/account", "/missions"}},
	} {
		for _, path := range who.pages {
			reads.n = 0
			rec := httptest.NewRecorder()
			g.srv.Handler().ServeHTTP(rec, sessionContext1295(t, pageLoad1421(path), who.as))
			assert.Equal(t, []string{who.want, who.want}, badges1421(rec.Body.String()), "%s, %s (HTTP %d): rail and phone bar", who.name, path, rec.Code)
			assert.Equal(t, 2, reads.n, "%s, %s: queries for the count", who.name, path)
		}
	}
}

// A part of a page, and the page for signing in, ask nothing: the first is put
// in without its bar, and the second has no person whose projects limit the count.
func TestNavCount1421_NoQueryWithoutABar(t *testing.T) {
	g := newMissionRig(t)
	reads := &attentionReads{TaskRepository: sqlite.NewTaskRepository(g.db.DB)}
	WithTaskRepository(reads)(g.srv)
	m := g.mission("garden", "Water the garden.", nil)
	g.task(m, "Buy a can", persistence.TaskStatusAwaitingInput, nil)

	poll := httptest.NewRequest(http.MethodGet, missionPath(m), nil)
	poll.Header.Set("HX-Request", "true")
	g.srv.managedHosting = true // refuses this sign-in to the public, on a page with the bar
	refused := pageLoad1421("/login?method=key")
	for name, req := range map[string]*http.Request{
		"poll":            sessionContext1295(t, poll, admin794),
		"sign-in":         pageLoad1421("/login"),
		"refused sign-in": refused,
	} {
		reads.n = 0
		rec := httptest.NewRecorder()
		g.srv.Handler().ServeHTTP(rec, req)
		if req == refused {
			require.Equal(t, http.StatusNotFound, rec.Code, name)
			require.Contains(t, rec.Body.String(), "data-phone-bar", "the case is about a page with the bar")
		} else {
			require.Equal(t, http.StatusOK, rec.Code, name)
		}
		assert.Empty(t, badges1421(rec.Body.String()), name)
		assert.Zero(t, reads.n, name)
	}
}

// What the count costs a page on an installation with a long history.
func BenchmarkNavCount1421(b *testing.B) {
	t := &testing.T{}
	g := newMissionRig(t)
	seedHistory1421(b, g)
	req := sessionContext1295(t, httptest.NewRequest(http.MethodGet, "/missions", nil), admin794)
	b.ResetTimer()
	for b.Loop() {
		if n := g.srv.needsYouCount(req); n != 12 {
			b.Fatalf("count %d, want 12", n)
		}
	}
}

func seedHistory1421(b testing.TB, g *missionRig) {
	b.Helper()
	old := time.Now().UTC().Add(-72 * time.Hour)
	tx, err := g.db.Begin()
	require.NoError(b, err)
	for i := range 20_000 {
		status, at := "COMPLETED", old
		switch {
		case i < 12:
			status, at = "AWAITING_INPUT", old.Add(-time.Hour)
		case i < 2_000:
			status = "FAILED"
		}
		_, err := tx.Exec(`INSERT INTO tasks (id, project_id, status, creation_source, attempt, max_attempts, payload, created_at, updated_at)
			VALUES ('task_' || ?1, 'garden', ?2, 'USER', 1, 1, json_object('context', json_object('prompt', hex(zeroblob(1000)))), ?3, ?3)`,
			i, status, at.Format("2006-01-02T15:04:05.000000000Z"))
		require.NoError(b, err)
	}
	require.NoError(b, tx.Commit())
}

// Old failures neither count nor push a waiting task out of the read.
func TestNavCount1421_OldFailuresDoNotHideWhatWaits(t *testing.T) {
	g := newMissionRig(t)
	seedHistory1421(t, g)
	page := g.get("/inbox")
	assert.Equal(t, []string{"12", "12"}, badges1421(page))
	assert.NotContains(t, page, "may not be shown")
}
