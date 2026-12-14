package ui

// GitHub #1089, proposal 7 (ui-phone-first-design.md, "prose is not
// monospace; spend is not coloured"). Found at: production (the #1089
// audit). Regression test at: integration (the templates' source).
// Lower because: the finding is a styling choice in the template text, which
// the source check pins exactly.

import (
	"os"
	"regexp"
	"testing"
)

func TestGoalProseAndSpendInk_1089(t *testing.T) {
	read := func(f string) string {
		b, err := os.ReadFile("templates/" + f)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	pd := read("project_detail.html")
	if regexp.MustCompile(`<dd class="[^"]*font-mono[^"]*">\{\{\.Project\.Autonomy\.Goal\}\}`).MatchString(pd) {
		t.Error("the autonomy goal, prose, renders in monospace")
	}
	if regexp.MustCompile(`(7d|30d|MTD) <span class="[^"]*text-(accent|purple)-`).MatchString(pd) {
		t.Error("the spend panel colours its amounts")
	}
	if regexp.MustCompile(`text-2xl font-bold \{\{if \$isPurple\}\}text-purple`).MatchString(read("_partials.html")) {
		t.Error("spendCard colours its figure")
	}
	// Positive pins: the new classes, and the colours that keep a meaning.
	for name, re := range map[string]*regexp.Regexp{
		"the goal in the body face (text-sm, ink)": regexp.MustCompile(`<dd class="text-sm text-ink-200[^"]*">\{\{\.Project\.Autonomy\.Goal\}\}`),
		"the panel's MTD amount in ink":            regexp.MustCompile(`MTD <span class="text-ink-200 `),
		"a loss still red":                         regexp.MustCompile(`lt \.Trading\.UnrealisedPLUSD 0\.0\}\}text-rose-`),
	} {
		if !re.MatchString(pd) {
			t.Errorf("project_detail.html: missing %s", name)
		}
	}
	if !regexp.MustCompile(`text-2xl font-bold text-ink-100 tabular-nums">\{\{fmtUSD2 \.USD\}\}`).MatchString(read("_partials.html")) {
		t.Error("spendCard's figure is not ink")
	}
	if !regexp.MustCompile(`saved[^<]*</dt>\s*<dd class="[^"]*text-emerald-`).MatchString(read("diagnostics_overview.html")) {
		t.Error("diagnostics' $ saved lost its colour")
	}
}

// GitHub #1089, proposal 5: back links name the page's place in the
// navigation; Accounts and Regulatory record sit under Manage.
func TestBackLinksNameNavParent_1089(t *testing.T) {
	for _, f := range []string{"operator_accounts.html", "operator_regulatory.html"} {
		b, err := os.ReadFile("templates/" + f)
		if err != nil {
			t.Fatal(err)
		}
		if !regexp.MustCompile(`href="/ui/manage"[^>]*>← Manage<`).Match(b) {
			t.Errorf("%s: the back link does not go to Manage", f)
		}
	}
	files, _ := os.ReadDir("templates")
	for _, e := range files {
		b, _ := os.ReadFile("templates/" + e.Name())
		if regexp.MustCompile(`>← Dashboard<`).Match(b) {
			t.Errorf("%s: a back link reads \"← Dashboard\"", e.Name())
		}
	}
}

// GitHub #1089, proposal 7: section headings on the pages the audit names
// read in sentence case, not tracked capitals ("IDENTITY", "YOUR
// REQUESTS"); the #753 type scale sets their size.
func TestSectionHeadingsSentenceCase_1089(t *testing.T) {
	heading := regexp.MustCompile(`<h[23]\b[^>]*\b(uppercase|tracking-(wide|wider|widest))\b[^>]*>`)
	// Dropping uppercase from a heading typed in capitals would still show
	// capitals: the source text must be sentence case too.
	capsText := regexp.MustCompile(`<h[23][^>]*>[A-Z][A-Z ]{3,}<`)
	for _, f := range []string{"inbox.html", "project_config_form.html", "swarm_edit.html", "workflow_edit.html", "swarms_new.html", "workflows_new.html", "project_brief.html"} {
		b, err := os.ReadFile("templates/" + f)
		if err != nil {
			t.Fatal(err)
		}
		if m := heading.FindAll(b, -1); len(m) > 0 {
			t.Errorf("%s: %d section heading(s) in tracked capitals, e.g. %s", f, len(m), m[0])
		}
		if m := capsText.Find(b); m != nil {
			t.Errorf("%s: a section heading is typed in capitals: %s", f, m)
		}
	}
}
