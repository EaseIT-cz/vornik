package ui

// GitHub #1089, proposal 5 (ui-phone-first-design.md, "one spend page";
// operator decision 2026-12-13). Found at: production (the #1089 audit:
// spend on four pages with four windows). Regression test at: integration
// (the console handlers).

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func pageBody(t *testing.T, h http.HandlerFunc, path string) string {
	t.Helper()
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest(http.MethodGet, path, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("%s: status %d", path, rec.Code)
	}
	return rec.Body.String()
}

func TestOneSpendPage_1089(t *testing.T) {
	srv, _ := swarmEditServer(t, writeSwarmFixture(t))
	if b := pageBody(t, srv.Dashboard, "/"); strings.Count(b, `href="/ui/spend?window=24h"`) < 2 || !strings.Contains(b, ">See spend</a>") {
		t.Error("Home's spend number and its See spend line do not both link to Spend over 24 hours")
	}
	diag := pageBody(t, srv.DiagnosticsOverview, "/diagnostics")
	if !strings.Contains(diag, `href="/ui/spend?window=24h"`) {
		t.Error("Diagnostics' spend card does not link to Spend over 24 hours")
	}
	for _, gone := range []string{"Spend · 7 days", "Spend · 30 days", "Month-to-date"} {
		if strings.Contains(diag, gone) {
			t.Errorf("Diagnostics still shows %q; the Spend page has it", gone)
		}
	}
	pageBody(t, srv.Results, "/results")
	// The fixture renders no Results table, so the column, the link and the
	// chart are checked in the template.
	rt, err := os.ReadFile("templates/results.html")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rt), ">Cost</th>") || strings.Contains(string(rt), `printf "$%.2f" .Cost`) {
		t.Error("Results still has a Cost column")
	}
	if !strings.Contains(string(rt), `href="/ui/spend?window=14d"`) || strings.Contains(string(rt), `template "barChart"`) {
		t.Error("Results does not link its 14-day sentence to Spend, or still draws the daily chart")
	}
	spend := pageBody(t, srv.Spend, "/spend?window=14d")
	if !strings.Contains(spend, `data-spend-window="14d" aria-pressed="true"`) || !strings.Contains(spend, "14 days") {
		t.Error("/ui/spend?window=14d does not select 14 days")
	}
	// What left the other pages is on Spend: month to date in the top row,
	// cost per assistant as the by-project breakdown.
	if !strings.Contains(spend, "Month-to-date") {
		t.Error("/ui/spend does not show month to date")
	}
	if st, err := os.ReadFile("templates/spend.html"); err != nil || !strings.Contains(string(st), "{{if .ByProject}}") {
		t.Error("/ui/spend has no by-project breakdown")
	}
	if b := pageBody(t, srv.Spend, "/spend?window=bogus"); !strings.Contains(b, `data-spend-window="7d" aria-pressed="true"`) {
		t.Error("an unknown window does not fall back to 7 days")
	}
}
