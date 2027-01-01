package ui

// The operator's iPhone, 2026-12-25: the answers a job offers lay side by side
// and over each other on the home page and in Needs you, and the Close button
// of a mission's settings was under the clock and could not be tapped.
// Found at: production. Regression test at: integration (the console handlers
// in headless Chromium). Lower because: no iPhone runs in CI.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"vornik.io/vornik/internal/persistence"
)

// iPhoneAt is a 390 px page with the insets of an iPhone's status bar and
// home indicator.
func iPhoneAt(t *testing.T, chrome string) *cdpPage {
	t.Helper()
	page := phonePageAt(t, chrome, 390)
	if err := page.b.call(page.session, "Emulation.setSafeAreaInsetsOverride", map[string]any{"insets": map[string]any{"top": 47, "bottom": 34}}, nil); err != nil {
		t.Fatalf("this Chromium cannot emulate safe-area insets: %v", err)
	}
	return page
}

// phoneShot writes a screenshot when UI_SHOTS names a directory.
func phoneShot(t *testing.T, page *cdpPage, name string) {
	t.Helper()
	dir := os.Getenv("UI_SHOTS")
	if dir == "" {
		return
	}
	var shot struct{ Data []byte }
	if err := page.b.call(page.session, "Page.captureScreenshot", map[string]any{"format": "png"}, &shot); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name+".png"), shot.Data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestPhone_AnswersStandOnTopOfEachOther_1403(t *testing.T) {
	chrome := findHeadlessChrome(t)
	open := "cp1"
	task := &persistence.Task{ID: "t1", ProjectID: "p1", Status: persistence.TaskStatusAwaitingInput, OpenCheckpointID: &open}
	repo := newStatefulTaskRepo(task)
	repo.ListFunc = func(_ context.Context, f persistence.TaskFilter) ([]*persistence.Task, error) {
		if len(f.Statuses) == 0 {
			return nil, nil
		}
		return []*persistence.Task{task}, nil
	}
	srv := NewServer(WithTaskRepository(repo), WithTaskMessageRepository(&uiTcStubMsgRepo{
		checkpoint: &persistence.TaskMessage{ID: open, Metadata: []byte(`{"kind":"decision","options":[
			{"id":"a","label":"Retry with the fallback model and keep the present budget of two dollars"},
			{"id":"b","label":"Skip this source: https://example.com/a/very/long/address/that/has/no/space/in/it/at/all.html"},
			{"id":"c","label":"Stop the job"}]}`)},
	}))
	srv.sessionUser = func(*http.Request) string { return "" }
	ts := httptest.NewServer(http.StripPrefix("/ui", srv.Handler()))
	t.Cleanup(ts.Close)
	page := iPhoneAt(t, chrome)
	for _, path := range []string{"/ui/", "/ui/inbox"} {
		page.navigate(t, ts.URL+path)
		phoneShot(t, page, "1403"+strings.ReplaceAll(path, "/", "-"))
		var got []struct{ Top, Bottom, Left, Right, Over float64 }
		page.evalJSON(t, `JSON.stringify([...document.querySelectorAll('button[name=choice]')].map(b => {
			const r = b.getBoundingClientRect();
			return {Top: r.top, Bottom: r.bottom, Left: r.left, Right: r.right, Over: Math.max(b.scrollWidth - b.clientWidth, b.scrollHeight - b.clientHeight)};
		}))`, &got)
		if len(got) != 3 {
			t.Fatalf("%s shows %d answers, want 3", path, len(got))
		}
		for i, b := range got {
			if b.Over > 1 || b.Left < 0 || b.Right > 390 {
				t.Errorf("%s: answer %d leaves its button or the screen: %+v", path, i, b)
			}
			if i > 0 && b.Top < got[i-1].Bottom {
				t.Errorf("%s: answer %d stands beside or over the one before: %+v after %+v", path, i, b, got[i-1])
			}
		}
	}
}

func TestPhone_MissionSettingsCloseIsBelowTheClock_1403(t *testing.T) {
	chrome := findHeadlessChrome(t)
	g := newStartRig(t)
	m := g.mission("p1", "Fix the bugs labelled good-first-bug, one after the other.", nil)
	ts := httptest.NewServer(http.StripPrefix("/ui", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.srv.Handler().ServeHTTP(w, sessionContext1295(t, r, admin794))
	})))
	t.Cleanup(ts.Close)
	page := iPhoneAt(t, chrome)
	page.navigate(t, ts.URL+"/ui"+missionPath(m)+"?tab=rules")
	page.waitFor(t, func() bool {
		var modal bool
		page.evalJSON(t, `JSON.stringify(document.querySelector('#ml-settings').matches(':modal'))`, &modal)
		return modal
	})
	phoneShot(t, page, "1403-settings")
	var got struct{ Top, Scrolled float64 }
	page.evalJSON(t, `(() => {
		const d = document.querySelector('#ml-settings'), c = d.querySelector('.ml-settings__head a');
		d.scrollTop = 0; const top = c.getBoundingClientRect().top;
		d.scrollTop = 600; return JSON.stringify({Top: top, Scrolled: c.getBoundingClientRect().top});
	})()`, &got)
	if got.Top < 47 { // the inset iPhoneAt sets
		t.Errorf("Close starts at %.0f px, under the status bar of 47 px", got.Top)
	}
	if got.Scrolled < 47 {
		t.Errorf("after scrolling, Close is at %.0f px: out of reach", got.Scrolled)
	}
}
