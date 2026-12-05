package agentbench

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// GitHub #1002 (public agent benchmark design §9.2 D, E and §9.4): the
// submission tree hash and the results table.

func TestSubmissionTreeHash1002(t *testing.T) {
	dir := t.TempDir()
	write := func(rel, body string) {
		p := filepath.Join(dir, rel)
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("journals/a.json", "{}")
	write("prereg.json", "{}")
	write("evidence/g-r1/g.go", "OK")
	h1, err := SubmissionTreeHash(dir)
	if err != nil {
		t.Fatal(err)
	}
	// A file named like a result inside a submission is part of it (§9.5).
	write(VerificationFile, `{"verdict":"checked"}`)
	if h2, _ := SubmissionTreeHash(dir); h2 == h1 {
		t.Fatal("a verification.json inside a submission was left out of its hash")
	}
	_ = os.Remove(filepath.Join(dir, VerificationFile))
	// An edit to the submission, or a renamed file, changes it.
	write("evidence/g-r1/g.go", "NO")
	if h3, _ := SubmissionTreeHash(dir); h3 == h1 {
		t.Fatal("an edited evidence file kept the hash")
	}
	write("evidence/g-r1/g.go", "OK")
	_ = os.Rename(filepath.Join(dir, "prereg.json"), filepath.Join(dir, "prereg2.json"))
	if h4, _ := SubmissionTreeHash(dir); h4 == h1 {
		t.Fatal("a renamed file kept the hash")
	}
	_ = os.Rename(filepath.Join(dir, "prereg2.json"), filepath.Join(dir, "prereg.json"))
	// Retargeting a symlink changes it (review 5ba8 F3).
	link := filepath.Join(dir, "journals", "b.json")
	if err := os.Symlink("a.json", link); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
	h5, _ := SubmissionTreeHash(dir)
	_ = os.Remove(link)
	_ = os.Symlink("../prereg.json", link)
	if h6, _ := SubmissionTreeHash(dir); h6 == h5 {
		t.Fatal("a retargeted symlink kept the hash")
	}
}

func row1002(id string, v *Verification, treeOK bool, repros ...ReproductionRecord) ResultsRow {
	return BuildResultsRow(id, v, treeOK, repros)
}

func checked1002(on string) *Verification {
	return &Verification{Verdict: VerdictChecked, VerifiedBy: "maint", Submitter: "alice", Model: "m",
		Scaffold: "swarm", TaskSetSHA256: "abcdef0123456789", TaskSetCutDate: "2026-11-01", StartedOn: on, HarnessBuild: "0123456789ab"}
}

func TestResultsRowLevels1002(t *testing.T) {
	if r := row1002("a", nil, true); r.Level != LevelUnverified {
		t.Fatalf("no verification.json: %+v", r)
	}
	ref := checked1002("2026-12-01")
	ref.Verdict = VerdictRefused
	if r := row1002("a", ref, true); r.Level != "unverified (refused)" {
		t.Fatalf("refused: %+v", r)
	}
	if r := row1002("a", checked1002("2026-12-01"), false); r.Level != "unverified (changed since verification)" {
		t.Fatalf("changed: %+v", r)
	}
	if r := row1002("a", checked1002("2026-12-01"), true); r.Level != VerdictChecked || r.VerifiedBy != "maint" {
		t.Fatalf("checked: %+v", r)
	}
	self := ReproductionRecord{ReproductionResult: ReproductionResult{Verdict: ReproNotReproduced, NotCountedReason: "own identity"}, Reproducer: "alice", ComparedOn: "2026-12-05"}
	good := ReproductionRecord{ReproductionResult: ReproductionResult{Verdict: ReproReproduced, Counted: true, N: 28, Lo: -0.05, Hi: 0.08}, Reproducer: "bob", ComparedOn: "2026-12-04"}
	r := row1002("a", checked1002("2026-12-01"), true, self, good)
	if r.Level != ReproReproduced || !strings.Contains(r.Reproduction, "n=28") || !strings.Contains(r.Reproduction, "not counted") {
		t.Fatalf("the counted reproduction sets the level, the self one is shown: %+v", r)
	}
	drift := ReproductionRecord{ReproductionResult: ReproductionResult{Verdict: ReproInconclusive, Counted: true, ModelMayHaveChanged: true, N: 20}, Reproducer: "bob", ComparedOn: "2026-12-20"}
	if r := row1002("a", checked1002("2026-12-01"), true, good, drift); r.Level != "inconclusive (the model may have changed)" {
		t.Fatalf("the newest counted reproduction wins, with the drift note: %+v", r)
	}
	// A refused reproduction never sets the level.
	bad := ReproductionRecord{ReproductionResult: ReproductionResult{Verdict: ReproRefused, Counted: true}, Reproducer: "carol", ComparedOn: "2026-12-30"}
	if r := row1002("a", checked1002("2026-12-01"), true, bad); r.Level != VerdictChecked {
		t.Fatalf("a refused reproduction set the level: %+v", r)
	}
	// An unverified row ignores reproductions.
	if r := row1002("a", checked1002("2026-12-01"), false, good); r.Level != "unverified (changed since verification)" {
		t.Fatalf("a changed row took a reproduction's level: %+v", r)
	}
}

func TestRenderResultsTable1002(t *testing.T) {
	if got := RenderResultsTable(nil); !strings.Contains(got, "No community submissions yet") || strings.Contains(got, "|") {
		t.Fatalf("empty: %q", got)
	}
	old := row1002("2026-11-02-m-swarm", checked1002("2026-11-02"), true)
	newer := row1002("2026-12-01-m-swarm", checked1002("2026-10-01"), true)
	got := RenderResultsTable([]ResultsRow{old, newer})
	lines := strings.Split(strings.TrimSpace(got), "\n")
	if len(lines) != 4 || !strings.Contains(lines[2], "2026-11-02") {
		t.Fatalf("newest run first, header plus two rows:\n%s", got)
	}
	if !strings.Contains(lines[3], "yes") || !strings.Contains(lines[2], "no") {
		t.Fatalf("began-before-cut column:\n%s", got)
	}
	if !strings.Contains(got, "abcdef012345") || strings.Contains(got, "abcdef0123456789") {
		t.Fatalf("task set digest at 12 characters:\n%s", got)
	}
	// A cell is inert: no raw HTML, no link, no emphasis on the published page.
	v2 := checked1002("2026-12-01")
	v2.Model = `<img src=x onerror=alert(1)> [click](javascript:alert(1)) *x* ~~y~~ $z$`
	cell := RenderResultsTable([]ResultsRow{row1002("x", v2, true)})
	for _, bad := range []string{"<img", "](javascript", "*x*", "~~y~~", "$z$"} {
		if strings.Contains(cell, bad) {
			t.Fatalf("a submitted model name reached the page as %q:\n%s", bad, cell)
		}
	}
	// A cell cannot break the table.
	v := checked1002("2026-12-01")
	v.Model = "evil | model\nrow"
	if t2 := RenderResultsTable([]ResultsRow{row1002("x", v, true)}); strings.Count(strings.TrimSpace(t2), "\n") != 2 {
		t.Fatalf("a cell broke the table:\n%s", t2)
	}
}
