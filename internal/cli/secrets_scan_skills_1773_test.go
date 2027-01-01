package cli

// GitHub #1773: `vornikctl secrets scan-history` read neither saved skills nor
// their archived versions, and its report did not say so. The Postgres half is
// secrets_scan_skills_1773_integration_test.go.

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/persistence/sqlite"
	"vornik.io/vornik/internal/persistence/sqlite/sqlitetest"
)

func runSkillScanSuite1773(t *testing.T, env scanEnv, repo persistence.SkillRepository, admin persistence.AdminAuditRepository, project string) {
	t.Helper()
	ctx := context.Background()
	t.Cleanup(func() {
		_, _ = env.db.Exec(`DELETE FROM project_skill_versions WHERE skill_id IN (SELECT id FROM project_skills WHERE project_id LIKE $1)`, project+"%")
		_, _ = env.db.Exec(`DELETE FROM project_skills WHERE project_id LIKE $1`, project+"%")
		_, _ = env.db.Exec(`DELETE FROM admin_audit WHERE target = $1`, project)
	})
	save := func(proj, name, body string, tags ...string) string {
		t.Helper()
		now := time.Now().UTC()
		if _, err := repo.Upsert(ctx, &persistence.Skill{ID: proj + "-" + name, ProjectID: proj, Name: name, Description: "how to " + name,
			Body: body, BodySHA256: "sha-" + name, Tags: tags, Maturity: "draft", Version: 1, CreatedAt: now, UpdatedAt: now, ProposedAt: now}); err != nil {
			t.Fatalf("save skill %s: %v", name, err)
		}
		return proj + "-" + name
	}
	live := save(project, "live", "export GH="+gh414)
	tagged := save(project, "tagged", "nothing here", "ci", aws414)
	archived := save(project, "archived", "export GH="+gh414)
	save(project, "archived", "export GH=<token>") // the second version replaces the first
	clean := save(project, "clean", "curl -H \"Authorization: token=$TOKEN\" https://x.test")
	other := save(project+"-other", "live", "export GH="+gh414)

	type row struct{ body, sha, maturity string }
	read := func(id string) (r row) {
		t.Helper()
		if err := env.db.QueryRow(`SELECT body, body_sha256, maturity FROM project_skills WHERE id = $1`, id).Scan(&r.body, &r.sha, &r.maturity); err != nil {
			t.Fatal(err)
		}
		return r
	}
	before := read(live)

	run := func(change func(*run1451)) string {
		t.Helper()
		r := newRun1451(t, env, admin, project)
		change(&r)
		if err := r.run(ctx); err != nil {
			t.Fatal(err)
		}
		return r.out.String()
	}
	// --apply with every rule: the most this command may do.
	report := run(func(r *run1451) { r.sel = ruleSelection{spec: ruleSpecAll, all: true} })
	for _, want := range []string{
		"project_skills: scanned 4 row(s), 2 contained secret-shaped value(s), 0 redacted",
		"project_skill_versions: scanned 1 row(s), 1 contained secret-shaped value(s), 0 redacted",
		"REPORT ONLY",
		"skill " + live + " version 1 (draft), body",
		"skill " + tagged + " version 1 (draft), tags",
		"skill " + archived + " version 1 (archived), body",
		"github_pat",
	} {
		if !strings.Contains(report, want) {
			t.Errorf("the report lacks %q:\n%s", want, report)
		}
	}
	for _, not := range []string{"skill " + clean + " ", "skill " + other + " ", "skill " + archived + " version 2", gh414, aws414} {
		if strings.Contains(report, not) {
			t.Errorf("the report must not contain %q:\n%s", not, report)
		}
	}
	if after := read(live); after != before {
		t.Errorf("SECURITY: --apply changed a stored skill, whose approval is bound to its hash: %+v, was %+v", after, before)
	}

	asJSON := run(func(r *run1451) { r.apply, r.asJSON = false, true })
	var out struct {
		Targets map[string]struct {
			ReportOnly bool           `json:"report_only"`
			Found      []string       `json:"found"`
			Counts     map[string]int `json:"counts_by_type"`
		} `json:"targets"`
	}
	if err := json.Unmarshal([]byte(asJSON), &out); err != nil {
		t.Fatal(err)
	}
	if s := out.Targets["project_skills"]; !s.ReportOnly || len(s.Found) != 2 || s.Counts["github_pat"] != 1 {
		t.Errorf("JSON: %+v", s)
	}
	if strings.Contains(asJSON, gh414) {
		t.Error("the JSON report prints a matched value")
	}

	// --since leaves out what was last written before it.
	report = run(func(r *run1451) { r.apply, r.since = false, time.Now().Add(time.Hour) })
	if want := "project_skills: scanned 0 row(s)"; !strings.Contains(report, want) {
		t.Errorf("--since: the report lacks %q:\n%s", want, report)
	}
}

func TestScanHistory1773_ReportsSkills_SQLite(t *testing.T) {
	db := sqlitetest.Memory(t)
	runSkillScanSuite1773(t, sqliteScanEnv(db.DB), sqlite.NewSkillRepository(db.DB), sqlite.NewAdminAuditRepository(db.DB), "scan1773-lite")
}
