package ui

// GitHub #1244: at 390 px the project page scrolled sideways when a prompt
// under "Needs you" was long, and the "View" button left its card on the
// memory firewall page. TestConsolePagesFitAPhone_1089 loads the project page
// with no waiting task and does not load the firewall page, and a control
// that leaves its card need not widen the page.
// Found at: production (seen while rendering pages for #1102). Regression
// test at: integration (the console handlers in headless Chromium). Lower
// because: production's pages are not in CI.

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/memoryfirewall"
	"vornik.io/vornik/internal/persistence"
)

type longPolicyEvaluations struct {
	persistence.MemoryPolicyEvaluationRepository
}

func (longPolicyEvaluations) ListRecent(context.Context, string, string, time.Time, int) ([]memoryfirewall.EvaluationRow, error) {
	return []memoryfirewall.EvaluationRow{{
		ProjectID: "p1", ChunkID: strings.Repeat("0123456789abcdef", 4), RequestRole: "long-running-researcher", RequestPurpose: "operational",
		Decision: "deny_purpose", ReasonDetail: strings.Repeat("the purpose is not among the allowed ones; ", 6), EvaluatedAt: time.Now(),
	}}, nil
}

// leavesItsCardJS lists what the page width alone does not show: every control
// or text that is visible past the right edge of the card it sits in.
const leavesItsCardJS = `(() => {
  const out = [];
  for (const card of document.querySelectorAll('main .glass')) {
    const edge = card.getBoundingClientRect().right;
    for (const el of card.querySelectorAll('a, button, input, select, textarea, span, p, li, td')) {
      const r = el.getBoundingClientRect();
      if (r.width > 1 && r.right > edge + 1) out.push(el.tagName.toLowerCase() + ' "' + (el.innerText || el.name || '').trim().slice(0, 40) + '" ends ' + Math.round(r.right - edge) + ' px past its card');
    }
  }
  return JSON.stringify({Cards: document.querySelectorAll('main .glass').length, Out: out.slice(0, 5)});
})()`

func TestLongContentStaysInsideAPhone_1244(t *testing.T) {
	chrome := findHeadlessChrome(t)
	srv, _ := swarmEditServer(t, writeSwarmFixture(t))
	srv.sessionUser = func(*http.Request) string { return "" }
	long := []byte(`{"context":{"prompt":"` + strings.Repeat("Compare the three vendor quotes and tell me which one to accept. ", 12) + `"}}`)
	repo := overviewTaskRepo(2, 2)
	list := repo.ListFunc
	repo.ListFunc = func(ctx context.Context, f persistence.TaskFilter) ([]*persistence.Task, error) {
		tasks, err := list(ctx, f)
		for _, task := range tasks {
			task.Payload = long
		}
		return tasks, err
	}
	srv.taskRepo = repo
	srv.memoryPolicyEvaluations = longPolicyEvaluations{}
	mux := http.NewServeMux()
	// Mounted directly, past the admin gate, as console_pages_416_test does.
	mux.Handle("GET /ui/admin/memory/firewall", http.StripPrefix("/ui", http.HandlerFunc(srv.AdminMemoryFirewall)))
	mux.Handle("/", http.StripPrefix("/ui", srv.Handler()))
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	page := phonePageAt(t, chrome, 390)
	for i, pg := range []struct{ path, shows string }{
		{"/ui/projects/p1", `[data-needs-you-task] span[title]`},
		{"/ui/admin/memory/firewall", `main form button.v-btn--primary`},
		{"/ui/admin/memory/firewall?project_id=p1", `main table tbody tr`},
	} {
		page.navigate(t, ts.URL+pg.path)
		time.Sleep(300 * time.Millisecond) // wide tables become cards once the fonts settle
		var shown bool
		page.evalJSON(t, `JSON.stringify(!!document.querySelector('`+pg.shows+`'))`, &shown)
		if !shown {
			t.Errorf("%s: the fixture does not show %s, so the page was not examined", pg.path, pg.shows)
			continue
		}
		var fit phoneFit
		page.evalJSON(t, phoneFitJS, &fit)
		if fit.VW != 390 || fit.SW > fit.VW+1 {
			t.Errorf("%s: %.0f px wide on a %.0f px viewport; widest: %+v", pg.path, fit.SW, fit.VW, fit.Widest)
		}
		var inside struct {
			Cards int
			Out   []string
		}
		page.evalJSON(t, leavesItsCardJS, &inside)
		if inside.Cards == 0 {
			t.Errorf("%s: no card found; the check is vacuous", pg.path)
		}
		for _, o := range inside.Out {
			t.Errorf("%s: %s", pg.path, o)
		}
		if dir := os.Getenv("UI_SHOTS"); dir != "" { // look at the pages: UI_SHOTS=<dir>
			var shot struct{ Data []byte }
			if err := page.b.call(page.session, "Page.captureScreenshot", map[string]any{"format": "png", "captureBeyondViewport": true}, &shot); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("1244-%d.png", i)), shot.Data, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
}
