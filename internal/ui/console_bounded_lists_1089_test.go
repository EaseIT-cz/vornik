package ui

// GitHub #1089, proposal 3 (ui-phone-first-design.md, "The change
// (2026-12-13, GitHub #1089, proposal 3): every list is bounded"): on a
// phone the inbox was 44,178 px, skills 24,885, workflows 22,385 and the
// proposals tab 18,029 (production, 2026-12-13). Found at: production.
// Regression test at: integration (the console handlers; the clamp and the
// filter count in headless Chromium at 390x844). Lower because:
// production's data is not in CI; fixtures large enough to show each bound
// stand in, and the phone probe re-measures production after deploy.

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/mocks"
)

func TestInboxRecentRequestsBounded_1089(t *testing.T) {
	now := time.Now()
	var seed []*persistence.Task
	for i := 0; i < 11; i++ {
		at := now.Add(-time.Duration(i) * time.Minute)
		seed = append(seed, &persistence.Task{ID: fmt.Sprintf("t-req%02d", i), ProjectID: "p1", Status: persistence.TaskStatusCompleted, CreatedAt: at, UpdatedAt: at})
	}
	srv := NewServer(WithTaskRepository(&mocks.MockTaskRepository{
		ListFunc: func(_ context.Context, f persistence.TaskFilter) ([]*persistence.Task, error) {
			return mocks.FilterTasks(seed, f), nil
		},
	}))
	rec := httptest.NewRecorder()
	srv.Inbox(rec, httptest.NewRequest(http.MethodGet, "/ui/inbox", nil))
	body := rec.Body.String()
	shown := map[string]bool{}
	for _, m := range regexp.MustCompile(`/ui/tasks/(t-req\d\d)`).FindAllStringSubmatch(body, -1) {
		shown[m[1]] = true
	}
	if len(shown) != 10 {
		t.Errorf("the inbox shows %d recent requests, want the 10 most recent", len(shown))
	}
	if shown["t-req10"] {
		t.Error("the oldest request is shown; the 10 most recent are")
	}
	if !strings.Contains(body, `href="/ui/results"`) || !strings.Contains(body, "See all results") {
		t.Error(`more than 10 recent requests must end in "See all results" linking to /ui/results`)
	}
}

func TestAdminSkillsCompactRows_1089(t *testing.T) {
	repo := newSkillRepoUI(t)
	ctx := context.Background()
	for i := 0; i < 12; i++ {
		m := persistence.SkillMaturityActive
		if i == 0 {
			m = persistence.SkillMaturityDraft
		}
		if err := repo.Create(ctx, &persistence.Skill{ID: fmt.Sprintf("s%02d", i), ProjectID: "p1", Name: fmt.Sprintf("skill-%02d", i),
			Description: "does a thing", Body: "# steps", BodySHA256: fmt.Sprintf("h%d", i), Maturity: m}); err != nil {
			t.Fatal(err)
		}
	}
	s := NewServer(WithSkillRepository(repo))
	rec := httptest.NewRecorder()
	s.AdminSkills(rec, httptest.NewRequest(http.MethodGet, "/admin/skills?maturity=all", nil))
	body := rec.Body.String()
	rows := regexp.MustCompile(`<details[^>]*data-skill-row[^>]*>`).FindAllString(body, -1)
	if len(rows) != 12 {
		t.Fatalf("%d skill rows are compact <details> rows, want all 12", len(rows))
	}
	open := 0
	for _, r := range rows {
		if strings.Contains(r, " open") {
			open++
		}
	}
	if open != 1 {
		t.Errorf("%d skill rows render open, want only the draft", open)
	}
	if !strings.Contains(body, `data-on-input="filter-list"`) || !strings.Contains(body, `data-filter-count`) {
		t.Error("the skills list has no filter box with a count")
	}
}

func TestControlPlaneProposalsCompactAndCounted_1089(t *testing.T) {
	repo := newProposalRepoUI(t)
	for i := 0; i < 60; i++ {
		seedProposal(t, repo, fmt.Sprintf("cp-%02d", i), fmt.Sprintf("proposal %02d", i), persistence.ProposalStatusDraft, false, "operator")
	}
	s := NewServer(WithProposalStore(repo))
	body := getCPProposals(t, s, "")
	rows := regexp.MustCompile(`<details[^>]*data-proposal-row[^>]*>`).FindAllString(body, -1)
	if len(rows) != 50 {
		t.Fatalf("%d proposals are compact <details> rows on page 1, want 50", len(rows))
	}
	for _, r := range rows {
		if strings.Contains(r, " open") {
			t.Fatal("a proposal row renders open in the list")
		}
	}
	if !strings.Contains(body, "Showing 1–50 of 60") {
		t.Error(`the proposals pager does not say "Showing 1–50 of 60"`)
	}
	page2 := getCPProposals(t, s, "&page=2")
	if n := len(regexp.MustCompile(`<details[^>]*data-proposal-row`).FindAllString(page2, -1)); n != 10 || !strings.Contains(page2, "Showing 51–60 of 60") {
		t.Errorf("page 2 shows %d rows; want 10 and \"Showing 51–60 of 60\" (every page of a must-act list is reachable)", n)
	}
	focused := getCPProposals(t, s, "&proposal=cp-07")
	if !regexp.MustCompile(`<details[^>]*data-proposal-row[^>]* open`).MatchString(focused) {
		t.Error("the single-proposal view does not render its row open")
	}
	if !strings.Contains(focused, `name="proposal" value="cp-07"`) {
		t.Error("the single-proposal view's forms do not carry the proposal id")
	}
	form := url.Values{"id": {"cp-07"}, "action": {"reject"}, "proposal": {"cp-07"}}
	req := httptest.NewRequest(http.MethodPost, "/ui/admin/control-plane", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	s.AdminControlPlane(rec, req)
	if loc := rec.Header().Get("Location"); !strings.Contains(loc, "proposal=cp-07") {
		t.Errorf("an action from the single-proposal view returns to %q, not to that proposal", loc)
	}
}

// The clamp and the filter count, measured in a browser at phone width.
func TestConsoleBoundedListsInBrowser_1089(t *testing.T) {
	chrome := findHeadlessChrome(t)
	repo := newSkillRepoUI(t)
	for i := 0; i < 12; i++ {
		name := fmt.Sprintf("skill-%02d", i)
		if i < 3 {
			name = fmt.Sprintf("needle-%02d", i)
		}
		if err := repo.Create(context.Background(), &persistence.Skill{ID: fmt.Sprintf("s%02d", i), ProjectID: "p1", Name: name, Description: "d",
			Body: "# b", BodySHA256: fmt.Sprintf("h%d", i), Maturity: persistence.SkillMaturityActive}); err != nil {
			t.Fatal(err)
		}
	}
	root := writeSwarmFixture(t)
	long := strings.Repeat("A workflow description long enough to run many lines on a phone. ", 14)
	if err := os.WriteFile(filepath.Join(root, "workflows", "wlong.md"), []byte("---\nworkflowId: wlong\ndescription: \""+long+"\"\nentrypoint: build\nsteps:\n  build:\n    type: agent\n    prompt: \"do work\"\n    role: lead\n    on_success: done\nterminals:\n  done:\n    status: COMPLETED\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	srv, _ := swarmEditServer(t, root)
	srv.skillRepo = repo
	mux := http.NewServeMux()
	mux.Handle("GET /ui/admin/skills", http.StripPrefix("/ui", http.HandlerFunc(srv.AdminSkills)))
	mux.Handle("/", http.StripPrefix("/ui", srv.Handler()))
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	page := startCDP(t, chrome).newPage(t)
	if err := page.b.call(page.session, "Emulation.setDeviceMetricsOverride", map[string]any{"width": 390, "height": 844, "deviceScaleFactor": 3, "mobile": true}, nil); err != nil {
		t.Fatal(err)
	}

	page.navigate(t, ts.URL+"/ui/admin/skills?maturity=all")
	var count string
	page.evalJSON(t, `(() => {
		const box = document.querySelector('[data-on-input="filter-list"]');
		if (!box) { return JSON.stringify('no filter box'); }
		box.value = 'needle'; box.dispatchEvent(new Event('input', {bubbles: true}));
		const c = document.querySelector('[data-filter-count]');
		if (c && c.getAttribute('aria-live') !== 'polite') { return JSON.stringify('count is not an aria-live region'); }
		const a = c ? c.textContent.trim() : 'no count';
		box.value = 'zzz'; box.dispatchEvent(new Event('input', {bubbles: true}));
		return JSON.stringify(a + '|' + (c ? c.textContent.trim() : ''));
	})()`, &count)
	if count != "3 of 12 shown|No skills match" {
		t.Errorf(`the skills filter count reads %q, want "3 of 12 shown|No skills match"`, count)
	}

	page.navigate(t, ts.URL+"/ui/workflows")
	var lines float64
	page.evalJSON(t, `(() => {
		const card = document.querySelector('a[href="/ui/workflows/wlong/edit"]');
		const d = card && [...card.querySelectorAll('div')].find(e => e.textContent.startsWith('A workflow description long'));
		if (!d) { return '-1'; }
		const lh = parseFloat(getComputedStyle(d).lineHeight); const h = d.getBoundingClientRect().height;
		return String(Math.round(h / lh));
	})()`, &lines)
	if lines < 1 || lines > 2 {
		t.Errorf("a long workflow description is %.0f lines tall on a phone, want at most 2", lines)
	}
}
