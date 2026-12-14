package cli

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"vornik.io/vornik/internal/agentbench"
)

// GitHub #1002 (public agent benchmark design §9.2 C to E, §9.4): the
// result verbs and the table, on fixture directories.

func cmd1002() (*cobra.Command, *bytes.Buffer) {
	var out bytes.Buffer
	c := &cobra.Command{}
	c.SetOut(&out)
	c.SetErr(&out)
	return c, &out
}

// sub1002 writes a submission directory whose journal ran tasks a..e twice.
func sub1002(t *testing.T, root, id string, passes int) string {
	t.Helper()
	dir := filepath.Join(root, id)
	j := agentbench.Journal{Manifest: agentbench.RunManifest{RunID: id, StartedOn: "2026-12-01",
		Arm: agentbench.ArmFields{Models: map[string]string{"coder": "m"}, Scaffold: "swarm", TaskSetSHA256: "set"}}}
	for _, id := range []string{"a", "b", "c", "d", "e"} {
		for r := 1; r <= 2; r++ {
			out := agentbench.AcceptanceFailed
			if r <= passes {
				out = agentbench.AcceptancePassed
			}
			j.TaskRuns = append(j.TaskRuns, agentbench.TaskRun{TaskID: id, Repeat: r, Acceptance: &agentbench.AcceptanceResult{Outcome: out}})
		}
	}
	writeJSON1001(t, filepath.Join(dir, "journals", "r.json"), j)
	writeJSON1001(t, filepath.Join(dir, "prereg.json"), agentbench.PreRegistration{Repeats: 2})
	writeJSON1001(t, filepath.Join(dir, "submission.json"), agentbench.SubmissionMeta{Model: "m", EndpointKind: "open-weights", AttemptedRuns: 1})
	return dir
}

func verify1002(t *testing.T, subDir, resDir, verdict string) {
	t.Helper()
	tree, err := agentbench.SubmissionTreeHash(subDir)
	if err != nil {
		t.Fatal(err)
	}
	writeJSON1001(t, filepath.Join(resDir, agentbench.VerificationFile), agentbench.Verification{Verdict: verdict,
		VerifiedBy: "maint", Submitter: "alice", Model: "m", Scaffold: "swarm", TaskSetSHA256: "set", StartedOn: "2026-12-01", TreeSHA256: tree})
}

func TestWriteVerificationGoesToTheResultsDirectory1002(t *testing.T) {
	subDir, resDir := sub1002(t, t.TempDir(), "s", 2), filepath.Join(t.TempDir(), "s")
	sub, err := loadSubmission(subDir)
	if err != nil {
		t.Fatal(err)
	}
	verifyBy, verifySubmitter = "maint", "alice"
	if err := writeVerification(subDir, resDir, sub, agentbench.VerifyReport{Verdict: agentbench.VerdictChecked}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(subDir, agentbench.VerificationFile)); err == nil {
		t.Fatal("verification.json was written into the public submission")
	}
	var v agentbench.Verification
	if err := readJSONFile(filepath.Join(resDir, agentbench.VerificationFile), &v); err != nil {
		t.Fatal(err)
	}
	tree, _ := agentbench.SubmissionTreeHash(subDir)
	if v.TreeSHA256 != tree || v.VerifiedBy != "maint" || v.Submitter != "alice" || v.Scaffold != "swarm" || v.StartedOn != "2026-12-01" {
		t.Fatalf("recorded %+v", v)
	}
	if err := writeVerification(subDir, resDir, sub, agentbench.VerifyReport{Verdict: agentbench.VerdictChecked}); err == nil {
		t.Fatal("a second verification overwrote the first")
	}
}

func TestVerifyRefusesASymlinkedFile1002(t *testing.T) {
	dir := sub1002(t, t.TempDir(), "s", 2)
	if err := os.Symlink("/etc/hostname", filepath.Join(dir, "journals", "host.json")); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
	c, out := cmd1002()
	verifyMaxBytes, verifyWrite = 200<<20, false
	if err := runVerifySubmission(c, []string{dir}); ExitCodeOf(err) != 1 || !strings.Contains(out.String(), "not a regular file") {
		t.Fatalf("exit %d, output:\n%s", ExitCodeOf(err), out.String())
	}
}

func TestReproductionDraw1002(t *testing.T) {
	dir, res := sub1002(t, t.TempDir(), "s", 2), filepath.Join(t.TempDir(), "s")
	tasks := []agentbench.TaskSpec{{ID: "a"}, {ID: "b"}, {ID: "c"}}
	if err := drawReproduction(dir, res, tasks, "set", "maint"); err == nil || !strings.Contains(err.Error(), "not checked") {
		t.Fatalf("without a verification: %v", err)
	}
	// A verification.json inside the public submission is not a result.
	verify1002(t, dir, dir, agentbench.VerdictChecked)
	if err := drawReproduction(dir, res, tasks, "set", "maint"); err == nil {
		t.Fatal("a verification inside the submission was trusted")
	}
	_ = os.Remove(filepath.Join(dir, agentbench.VerificationFile))
	verify1002(t, dir, res, agentbench.VerdictRefused)
	if err := drawReproduction(dir, res, tasks, "set", "maint"); err == nil {
		t.Fatal("a refused submission was drawn")
	}
	_ = os.Remove(filepath.Join(res, agentbench.VerificationFile))
	verify1002(t, dir, res, agentbench.VerdictChecked)
	if err := drawReproduction(dir, res, tasks, "other", "maint"); err == nil || !strings.Contains(err.Error(), "task set") {
		t.Fatalf("a different task set: %v", err)
	}
	if err := drawReproduction(dir, res, tasks, "set", "maint"); err != nil {
		t.Fatal(err)
	}
	var d agentbench.ReproductionDraw
	b, _ := os.ReadFile(filepath.Join(res, agentbench.ReproductionFile))
	if err := json.Unmarshal(b, &d); err != nil || len(d.Sample) != 3 || len(d.Seed) != 64 || agentbench.CheckDraw(d) != nil || d.DrawnBy != "maint" || d.DrawnOn == "" {
		t.Fatalf("draw %+v (%v)", d, err)
	}
	if err := drawReproduction(dir, res, tasks, "set", "maint"); err == nil {
		t.Fatal("a second draw overwrote the first")
	}
	// An edit after verification refuses the draw.
	dir2, res2 := sub1002(t, t.TempDir(), "s2", 2), filepath.Join(t.TempDir(), "s2")
	verify1002(t, dir2, res2, agentbench.VerdictChecked)
	_ = os.WriteFile(filepath.Join(dir2, "prereg.json"), []byte(`{"repeats":3}`), 0o644)
	if err := drawReproduction(dir2, res2, tasks, "set", "maint"); err == nil || !strings.Contains(err.Error(), "changed since") {
		t.Fatalf("changed tree: %v", err)
	}
}

func TestReproductionCompareAndTable1002(t *testing.T) {
	subRoot, resRoot := t.TempDir(), t.TempDir()
	dir, res := sub1002(t, subRoot, "2026-12-01-m-swarm", 2), filepath.Join(resRoot, "2026-12-01-m-swarm")
	verify1002(t, dir, res, agentbench.VerdictChecked)
	var seed [32]byte
	ids := []string{"a", "b", "c", "d", "e"}
	writeJSON1001(t, filepath.Join(res, agentbench.ReproductionFile), agentbench.ReproductionDraw{
		Seed: hex.EncodeToString(seed[:]), TaskIDs: ids, Sample: agentbench.DrawSample(ids, seed), DrawnOn: "2026-11-30"})
	repro := sub1002(t, t.TempDir(), "repro", 2)
	rj := filepath.Join(repro, "journals", "r.json")
	for _, bad := range []string{"../evil", "bob-", "-bob", "a--b", strings.Repeat("a", 40)} {
		if err := compareReproduction(dir, res, []string{rj}, bad, "maint"); err == nil {
			t.Fatalf("login %q was accepted", bad)
		}
	}
	if err := compareReproduction(dir, res, []string{rj}, "bob", "maint"); err != nil {
		t.Fatal(err)
	}
	if err := compareReproduction(dir, res, []string{rj}, "Alice", "maint"); err != nil {
		t.Fatal(err)
	}
	if err := compareReproduction(dir, res, []string{rj}, "bob", "maint"); err == nil {
		t.Fatal("a second comparison by the same reproducer on the same day overwrote the first")
	}
	// One submission with no results; one changed since verification; one
	// carrying a forged verification.json of its own (review 5ba8 F1).
	sub1002(t, subRoot, "2026-11-01-x-swarm", 1)
	changed := sub1002(t, subRoot, "2026-10-01-y-swarm", 1)
	verify1002(t, changed, filepath.Join(resRoot, "2026-10-01-y-swarm"), agentbench.VerdictChecked)
	_ = os.WriteFile(filepath.Join(changed, "submission.json"), []byte(`{"model":"other"}`), 0o644)
	forged := sub1002(t, subRoot, "2026-09-01-z-swarm", 2)
	verify1002(t, forged, forged, agentbench.VerdictChecked)

	rows, err := loadResultsRows(subRoot, resRoot)
	if err != nil {
		t.Fatal(err)
	}
	levels := map[string]string{}
	for _, r := range rows {
		levels[r.ID] = r.Level
	}
	want := map[string]string{
		"2026-12-01-m-swarm": agentbench.ReproReproduced,
		"2026-11-01-x-swarm": agentbench.LevelUnverified,
		"2026-10-01-y-swarm": "unverified (changed since verification)",
		"2026-09-01-z-swarm": agentbench.LevelUnverified,
	}
	for id, w := range want {
		if levels[id] != w {
			t.Errorf("%s: level %q, want %q", id, levels[id], w)
		}
	}
	table := agentbench.RenderResultsTable(rows)
	for _, w := range []string{"n=5", "by bob", "not counted"} {
		if !strings.Contains(table, w) {
			t.Errorf("table lacks %q:\n%s", w, table)
		}
	}
	// A malformed result file in this repo fails the build with its path.
	_ = os.WriteFile(filepath.Join(res, agentbench.ReproductionsDir, "zed-2026-12-31.json"), []byte("{"), 0o644)
	if _, err := loadResultsRows(subRoot, resRoot); err == nil || !strings.Contains(err.Error(), "zed-2026-12-31.json") {
		t.Fatalf("a malformed result file: %v", err)
	}
}

func TestResultsTableRefusesASymlinkedVerification1002(t *testing.T) {
	subRoot, resRoot := t.TempDir(), t.TempDir()
	dir := sub1002(t, subRoot, "s", 2)
	target := filepath.Join(t.TempDir(), "v.json")
	tree, _ := agentbench.SubmissionTreeHash(dir)
	writeJSON1001(t, target, agentbench.Verification{Verdict: agentbench.VerdictChecked, TreeSHA256: tree})
	_ = os.MkdirAll(filepath.Join(resRoot, "s"), 0o755)
	if err := os.Symlink(target, filepath.Join(resRoot, "s", agentbench.VerificationFile)); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
	if _, err := loadResultsRows(subRoot, resRoot); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("a symlinked verification.json: %v", err)
	}
}

func TestWriteTableIntoPage1002(t *testing.T) {
	p := filepath.Join(t.TempDir(), "results.md")
	page := "# R\n\n" + submissionsStart + "\nold\n" + submissionsEnd + "\n\nafter\n"
	_ = os.WriteFile(p, []byte(page), 0o644)
	if err := writeTableInto(p, "| new |\n"); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(p)
	if !strings.Contains(string(b), submissionsStart+"\n| new |\n"+submissionsEnd) || strings.Contains(string(b), "old") || !strings.Contains(string(b), "after") {
		t.Fatalf("page:\n%s", b)
	}
	_ = os.WriteFile(p, []byte("# no markers\n"), 0o644)
	if err := writeTableInto(p, "x"); err == nil {
		t.Fatal("a page without markers must be refused")
	}
}
