package ui

// GitHub #1089 (found by the console audit; measured on production
// 2026-12-12, ui-phone-first-design.md "the console on a phone, as built"):
// 14 of 55 console pages were wider than a 390 px phone. This check loads
// console pages over the real console handler in headless Chromium at the
// phone's size and fails a page whose viewport is not 390 px (no viewport
// meta) or whose document is wider than the viewport. Regression test at:
// integration (the console handler in a real browser). Lower because:
// production's data is not available in CI; fixtures reproduce the
// measured causes, and the test names which production overflows it
// examined.

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
)

type phoneFit struct {
	VW, SW float64
	Widest []struct {
		El    string
		Right float64
		Text  string
	}
}

const phoneFitJS = `(() => {
  const vw = innerWidth, de = document.documentElement;
  const wide = [];
  for (const el of document.body.querySelectorAll('*')) {
    const r = el.getBoundingClientRect();
    if (r.width === 0 || r.right <= vw + 1) continue;
    wide.push({El: el.tagName.toLowerCase() + (el.className && typeof el.className === 'string' ? '.' + el.className.trim().split(/\s+/).slice(0, 3).join('.') : ''),
      Right: Math.round(r.right), Text: (el.innerText || '').trim().slice(0, 50)});
  }
  wide.sort((a, b) => b.Right - a.Right);
  return JSON.stringify({VW: vw, SW: de.scrollWidth, Widest: wide.slice(0, 4)});
})()`

// phoneFitPages are the pages the check examines, each with the production
// overflow it reproduces (ui-phone-first-design.md, the 14-row table).
//
// reproduced records whether the fixture reproduced the overflow before the
// fix (the first run, 2026-12-12): a page that fits in the fixture anyway
// is still checked, but the test does not claim it covers that overflow.
var phoneFitPages = []struct {
	path, production string
	status           int
	reproduced       bool
}{
	{"/ui/projects/p1", "project overview (684 px)", http.StatusOK, true},
	// The configuration panels moved here from the overview (#1089, proposal 1).
	{"/ui/projects/p1/settings", "project settings (new page)", http.StatusOK, false},
	{"/ui/projects/p1/config/form", "project config form (693 px)", http.StatusOK, true},
	{"/ui/projects/p1/config", "project config (519 px)", http.StatusOK, true},
	{"/ui/projects/p1/artifacts", "project artifacts (550 px)", http.StatusOK, true},
	{"/ui/swarms/edit-swarm/edit?projectId=p1", "swarm editor (472 px)", http.StatusOK, true},
	{"/ui/workflows/w1/edit?projectId=p1", "workflow editor (504 px)", http.StatusOK, true},
	{"/ui/audit", "audit (542 px)", http.StatusOK, true},
	// Mounted directly, past the admin gate, as console_pages_416_test does.
	{"/ui/admin/blackbox", "black box (926 px)", http.StatusOK, true},
	// The fixture has one project, so the spend filter row is short and fits.
	{"/ui/spend", "spend (496 px)", http.StatusOK, false},
	// The three error pages: their before-state (bare text, no viewport) is
	// shown by TestConsoleErrorPages_*; here they must fit.
	{"/ui/account", "account, 401 (980 px)", http.StatusUnauthorized, true},
	{"/ui/settings/approvers", "approvers, 403 (980 px)", http.StatusForbidden, true},
	{"/ui/projects/p1/panels/no-such-panel", "admin proposals and mcp, 404 (980 px)", http.StatusNotFound, true},
}

type oneTriggerRepo struct {
	persistence.WorkflowHealingTriggerRepository
}

func (oneTriggerRepo) List(context.Context, persistence.HealingTriggerListFilter) ([]*persistence.HealingTrigger, error) {
	now := time.Now()
	return []*persistence.HealingTrigger{{
		ID: "trig_1", ProjectID: "p1", WorkflowID: "w1", TriggerClass: "success_rate_drop", MetricName: "success_rate",
		BaselineStart: now.Add(-14 * 24 * time.Hour), BaselineEnd: now.Add(-7 * 24 * time.Hour),
		ComparisonStart: now.Add(-7 * 24 * time.Hour), ComparisonEnd: now, BaselineValue: 0.9,
	}}, nil
}

type longIDAuditRepo struct {
	persistence.ToolAuditRepository
}

func (longIDAuditRepo) List(context.Context, persistence.ToolAuditFilter) ([]*persistence.ToolAuditEntry, error) {
	return []*persistence.ToolAuditEntry{{
		ID: "audit_1", ProjectID: "p1", TaskID: "companion:akey_20260627081806_1a5a16795e00d56f",
		ToolName: "recall", Outcome: "ok", CreatedAt: time.Now(),
	}}, nil
}

func TestConsolePagesFitAPhone_1089(t *testing.T) {
	chrome := findHeadlessChrome(t)
	srv, _ := swarmEditServer(t, writeSwarmFixture(t))
	srv.sessionUser = func(*http.Request) string { return "" } // a browser-session install, nobody signed in
	// As deep as production's /var/home/<user>/.local/share/vornik/projects.
	srv.projectWorkspaceRoot = filepath.Join(t.TempDir(), "home", "operator", ".local", "share", "vornik", "projects")
	srv.auditRepo = longIDAuditRepo{}
	srv.healingTriggerRepo = oneTriggerRepo{}
	mux := http.NewServeMux()
	mux.Handle("GET /ui/admin/blackbox", http.StripPrefix("/ui", http.HandlerFunc(srv.AdminBlackBox)))
	mux.Handle("/", http.StripPrefix("/ui", srv.Handler()))
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	page := startCDP(t, chrome).newPage(t)
	if err := page.b.call(page.session, "Emulation.setDeviceMetricsOverride", map[string]any{"width": 390, "height": 844, "deviceScaleFactor": 3, "mobile": true}, nil); err != nil {
		t.Fatalf("viewport override: %v", err)
	}
	if err := page.b.call(page.session, "Emulation.setSafeAreaInsetsOverride", map[string]any{"insets": map[string]any{"top": 47, "bottom": 34}}, nil); err != nil {
		t.Fatalf("this Chromium cannot emulate safe-area insets: %v", err)
	}

	var examined, notReproduced, notExamined []string
	for _, pg := range phoneFitPages {
		resp, err := http.Get(ts.URL + pg.path)
		if err != nil {
			t.Fatalf("%s: %v", pg.path, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != pg.status {
			notExamined = append(notExamined, pg.production+": the fixture answers "+resp.Status)
			continue
		}
		page.navigate(t, ts.URL+pg.path)
		var fit phoneFit
		page.evalJSON(t, phoneFitJS, &fit)
		if pg.reproduced {
			examined = append(examined, pg.production)
		} else {
			notReproduced = append(notReproduced, pg.production)
		}
		if fit.VW != 390 {
			t.Errorf("%s (%s): the viewport is %.0f px, not 390: no viewport meta", pg.path, pg.production, fit.VW)
			continue
		}
		if fit.SW > fit.VW+1 {
			var culprits []string
			for _, w := range fit.Widest {
				culprits = append(culprits, fmt.Sprintf("%s right=%.0f %s", w.El, w.Right, strings.ReplaceAll(w.Text, "\n", " ")))
			}
			if len(culprits) == 0 {
				culprits = []string{"no single element is past the edge (a margin or a pseudo-element widens the page)"}
			}
			t.Errorf("%s (%s): %.0f px wide on a 390 px phone; furthest past the edge:\n  %s", pg.path, pg.production, fit.SW, strings.Join(culprits, "\n  "))
		}
	}
	t.Logf("checked %d pages; production overflows reproduced and checked (%d of 14): %s; checked but not reproduced by the fixture: %s",
		len(examined)+len(notReproduced), len(examined), strings.Join(examined, "; "), strings.Join(notReproduced, "; "))
	for _, n := range notExamined {
		t.Errorf("not examined: %s", n)
	}
}
