package ui

// GitHub #1089, proposal 5 (ui-phone-first-design.md, "one button style per
// role"). Found at: production (the #1089 audit: emoji on saturated blocks,
// an unreadable orange Close as heavy as Compose, destructive actions that
// post without asking). Regression test at: integration (the rendered
// proposals tab and skills page) and the template source.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"

	"vornik.io/vornik/internal/persistence"
)

var buttonGlyphs = regexp.MustCompile(`<button[^>]*>[^<]*(✅|❌|🗑|↩|▶|⬆|✔|🚫)`)

func TestActionButtonsHaveNoGlyphs_1089(t *testing.T) {
	for _, f := range []string{"admin_control_plane.html", "admin_skills.html"} {
		raw, err := os.ReadFile("templates/" + f)
		if err != nil {
			t.Fatal(err)
		}
		if m := buttonGlyphs.FindString(string(raw)); m != "" {
			t.Errorf("%s: a button label starts with a glyph: %s", f, m)
		}
	}
	raw, err := os.ReadFile("templates/task_detail.html")
	if err != nil {
		t.Fatal(err)
	}
	if regexp.MustCompile(`(?s)action="/ui/tasks/\{\{\.Task\.ID\}\}/close" class="contents"[^>]*>\s*<button[^>]*bg-amber`).MatchString(string(raw)) {
		t.Error("the phone bar's Close still has an amber fill")
	}
	if !regexp.MustCompile(`action="/ui/tasks/\{\{\.Task\.ID\}\}/close" class="contents" data-confirm=`).MatchString(string(raw)) {
		t.Error("the phone bar's Close lost its confirmation")
	}
}

// formsWithButtons returns each <form>…</form> that holds a button.
func formsWithButtons(body string) []string {
	body = regexp.MustCompile(`(?s)<script\b.*?</script>|<style\b.*?</style>`).ReplaceAllString(body, "")
	return regexp.MustCompile(`(?s)<form\b.*?</form>`).FindAllString(body, -1)
}

func checkDangerConfirms(t *testing.T, page, body string) {
	t.Helper()
	danger := 0
	for _, f := range formsWithButtons(body) {
		if !strings.Contains(f, "v-btn--danger") {
			continue
		}
		danger++
		open, _, _ := strings.Cut(f, ">")
		if !strings.Contains(open, "data-confirm=") {
			t.Errorf("%s: a danger button's form posts without a confirmation: %s", page, open)
		}
	}
	if danger == 0 {
		t.Errorf("%s: no button uses v-btn--danger", page)
	}
	if !strings.Contains(body, "v-btn--primary") {
		t.Errorf("%s: no button uses v-btn--primary", page)
	}
}

func TestProposalAndSkillButtonRoles_1089(t *testing.T) {
	repo := newProposalRepoUI(t)
	seedProposal(t, repo, "cp-1", "a change", persistence.ProposalStatusDraft, true, "operator")
	checkDangerConfirms(t, "proposals", getCPProposals(t, NewServer(WithProposalStore(repo)), ""))

	skills := newSkillRepoUI(t)
	if err := skills.Create(context.Background(), &persistence.Skill{ID: "s1", ProjectID: "p1", Name: "a-skill", Description: "d",
		Body: "# b", BodySHA256: "h", Maturity: persistence.SkillMaturityDraft}); err != nil {
		t.Fatal(err)
	}
	if err := skills.Create(context.Background(), &persistence.Skill{ID: "s2", ProjectID: "p1", Name: "b-skill", Description: "d",
		Body: "# b", BodySHA256: "h2", Maturity: persistence.SkillMaturityActive}); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	NewServer(WithSkillRepository(skills)).AdminSkills(rec, httptest.NewRequest(http.MethodGet, "/admin/skills?maturity=all", nil))
	checkDangerConfirms(t, "skills", rec.Body.String())
	if !strings.Contains(rec.Body.String(), "v-btn--secondary") {
		t.Error("skills: Make global is not a secondary button")
	}
}
