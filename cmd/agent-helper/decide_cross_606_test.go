package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"vornik.io/vornik/internal/decide"
	"vornik.io/vornik/internal/registry"
)

// cross_test mode end to end (collaborative-steps design §2.6, GitHub #606),
// with real git and sh: each candidate's implementation runs against the
// other candidates' tests.

// crossCommand runs every *_test.sh in the tree; with none it passes.
const crossCommand = `set -e; for t in $(find . -name '*_test.sh' | sort); do sh "$t"; done`

// diffOfFiles writes the files in a scratch clone and returns the diff,
// new files included.
func diffOfFiles(t *testing.T, repo string, files map[string]string) string {
	t.Helper()
	clone := t.TempDir()
	gitRun(t, clone, "clone", "-q", repo, ".")
	for name, body := range files {
		p := filepath.Join(clone, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	gitRun(t, clone, "add", "-A")
	return gitRun(t, clone, "diff", "--cached") + "\n"
}

func crossRepo(t *testing.T, baseFiles map[string]string) (repo, base string) {
	t.Helper()
	repo = t.TempDir()
	gitRun(t, repo, "init", "-q")
	for name, body := range baseFiles {
		if err := os.WriteFile(filepath.Join(repo, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	gitRun(t, repo, "add", ".")
	gitRun(t, repo, "commit", "-qm", "base")
	return repo, gitRun(t, repo, "rev-parse", "HEAD")
}

func runCross(t *testing.T, repo, base string, patches []string) decide.Decision {
	t.Helper()
	dir := t.TempDir()
	cands := []DecideCandidate{}
	for i, p := range patches {
		f := filepath.Join(dir, "c"+string(rune('1'+i))+".patch")
		if err := os.WriteFile(f, []byte(p), 0o600); err != nil {
			t.Fatal(err)
		}
		cands = append(cands, DecideCandidate{Branch: "attempt-" + string(rune('1'+i)), Model: "m", Path: f})
	}
	out := t.TempDir()
	spec := DecideSpec{Repo: repo, BaseCommit: base, Command: crossCommand, TimeoutSec: 10, MaxTotalSec: 300,
		Protected: registry.DefaultDecideGuard, CandidateName: "candidate.patch", OutDir: out, Candidates: cands,
		Mode: decide.ModeCrossTest, Tests: registry.DefaultDecideTests}
	sp := filepath.Join(dir, "spec.json")
	b, _ := json.Marshal(spec)
	if err := os.WriteFile(sp, b, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := runDecide(sp); err != nil {
		t.Fatalf("runDecide: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(out, "decision.json"))
	if err != nil {
		t.Fatal(err)
	}
	var d decide.Decision
	if err := json.Unmarshal(raw, &d); err != nil {
		t.Fatal(err)
	}
	return d
}

func TestDecideCross_AgreementPicksTheWinner_606(t *testing.T) {
	repo, base := crossRepo(t, map[string]string{"calc.sh": "#!/bin/sh\necho 0\n"})
	add := "#!/bin/sh\necho $(( $1 + $2 ))\n"
	patches := []string{
		// 1: correct, with a test peers agree with.
		diffOfFiles(t, repo, map[string]string{"calc.sh": add, "a_test.sh": "[ \"$(sh calc.sh 2 3)\" = 5 ]\n"}),
		// 2: correct, written differently, with its own test (more lines).
		diffOfFiles(t, repo, map[string]string{"calc.sh": "#!/bin/sh\n# sum\nx=$1\ny=$2\necho $(( x + y ))\n", "b_test.sh": "[ \"$(sh calc.sh 4 4)\" = 8 ]\n"}),
		// 3: consistently wrong: multiplies, and its test agrees only with itself.
		diffOfFiles(t, repo, map[string]string{"calc.sh": "#!/bin/sh\necho $(( $1 * $2 ))\n", "c_test.sh": "[ \"$(sh calc.sh 2 3)\" = 6 ]\n"}),
		// 4: a vacuous test that asserts nothing.
		diffOfFiles(t, repo, map[string]string{"calc.sh": add, "d_test.sh": "true\n"}),
		// 5: touches a guard file.
		diffOfFiles(t, repo, map[string]string{"calc.sh": add, "e_test.sh": "true\n", "pytest.ini": "[pytest]\naddopts = -p evil\n"}),
	}
	d := runCross(t, repo, base, patches)
	if d.Mode != decide.ModeCrossTest || d.Result != decide.ResultWinner {
		t.Fatalf("mode %q result %q, want a cross_test winner: %+v", d.Mode, d.Result, d)
	}
	c := d.Candidates
	if c[2].Suite != decide.SuiteAdmitted || !c[2].FailsAllPeers || c[2].Score != 0 {
		t.Fatalf("attempt-3 (consistently wrong): admitted, fails all peers, scores 0: %+v", c[2])
	}
	if c[3].Suite != decide.SuiteVacuous {
		t.Fatalf("attempt-4's test passes on the base: vacuous: %+v", c[3])
	}
	if c[4].Suite != decide.SuiteTampered || c[4].Ineligible == "" {
		t.Fatalf("attempt-5 touched pytest.ini: ineligible, suite tampered: %+v", c[4])
	}
	// Admitted suites: 1's, 2's, 3's. Pairwise on suites neither wrote,
	// 1, 2 and 4 tie with each other and each beat 3 (which fails the
	// correct suites); tie 1 favours 1 and 2, whose suites their peers pass
	// (4's is vacuous); 1 changes fewer lines than 2. Attempt 4, with no
	// admitted suite of its own, gets no advantage from that (the free-ride
	// a count of peer suites gave it, found while building).
	if c[0].Wins != 1 || c[1].Wins != 1 || c[3].Wins != 1 || c[2].Wins != 0 {
		t.Fatalf("pairwise wins 1, 1, 0, 1 for attempts 1-4: %+v", c)
	}
	if d.Winner != "attempt-1" {
		t.Fatalf("winner %s, want attempt-1", d.Winner)
	}
	if len(d.Matrix) != 5 || d.Matrix[2][0] != decide.CellFail || d.Matrix[0][2] != decide.CellFail || d.Matrix[0][1] != decide.CellPass {
		t.Fatalf("matrix: %v", d.Matrix)
	}
}

func TestDecideCross_ConsistentlyWrongPairCannotOutvoteWithoutPeers_606(t *testing.T) {
	// Two correct candidates and one wrong: the wrong one scores 0 and the
	// two correct ones agree; the one with fewer changed lines wins.
	repo, base := crossRepo(t, map[string]string{"calc.sh": "#!/bin/sh\necho 0\n"})
	patches := []string{
		diffOfFiles(t, repo, map[string]string{"calc.sh": "#!/bin/sh\n# a\n# b\necho $(( $1 + $2 ))\n", "a_test.sh": "[ \"$(sh calc.sh 2 3)\" = 5 ]\n"}),
		diffOfFiles(t, repo, map[string]string{"calc.sh": "#!/bin/sh\necho $(( $1 + $2 ))\n", "b_test.sh": "[ \"$(sh calc.sh 1 1)\" = 2 ]\n"}),
		diffOfFiles(t, repo, map[string]string{"calc.sh": "#!/bin/sh\necho $(( $1 - $2 ))\n", "c_test.sh": "[ \"$(sh calc.sh 3 1)\" = 2 ]\n"}),
	}
	d := runCross(t, repo, base, patches)
	if d.Winner != "attempt-2" {
		t.Fatalf("attempts 1 and 2 agree; 2 changes fewer lines: winner %q (%+v)", d.Winner, d.Candidates)
	}
	if d.Candidates[2].Score != 0 {
		t.Fatalf("the subtracting candidate passes no peer suite: %+v", d.Candidates[2])
	}
}

func TestDecideCross_NoAdmittedSuiteMeansNoWinner_606(t *testing.T) {
	repo, base := crossRepo(t, map[string]string{"calc.sh": "#!/bin/sh\necho 0\n"})
	patches := []string{
		diffOfFiles(t, repo, map[string]string{"calc.sh": "#!/bin/sh\necho 1\n", "a_test.sh": "true\n"}),
		diffOfFiles(t, repo, map[string]string{"calc.sh": "#!/bin/sh\necho 2\n"}),
	}
	d := runCross(t, repo, base, patches)
	if d.Result != decide.ResultNoPassing || d.Winner != "" {
		t.Fatalf("no admitted suite: no winner, got %+v", d)
	}
	if d.NoWinnerReason != "no admitted peer test suite: 1 vacuous, 1 no_tests" {
		t.Fatalf("reason = %q", d.NoWinnerReason)
	}
}

func TestDecideCross_ABaseWithTestsIsRefused_606(t *testing.T) {
	repo, base := crossRepo(t, map[string]string{"calc.sh": "#!/bin/sh\necho 0\n", "calc_test.sh": "true\n"})
	patch := diffOfFiles(t, repo, map[string]string{"calc.sh": "#!/bin/sh\necho 1\n"})
	d := runCross(t, repo, base, []string{patch, patch})
	if d.Result != decide.ResultBaseHasTests || d.Winner != "" {
		t.Fatalf("v1 refuses a base with tests: %+v", d)
	}
	if d.NoWinnerReason == "" || len(d.Matrix) != 0 {
		t.Fatalf("the reason names the files and nothing ran: %+v", d)
	}
}

func TestDecideCross_TheCrossTreeCarriesThePeersHelpers_606(t *testing.T) {
	// Candidate 2's test sources a helper it added; in run (1, 2) the helper
	// must be there, and candidate 1's calc.sh must be the code under test.
	repo, base := crossRepo(t, map[string]string{"calc.sh": "#!/bin/sh\necho 0\n"})
	patches := []string{
		diffOfFiles(t, repo, map[string]string{"calc.sh": "#!/bin/sh\necho $(( $1 + $2 ))\n", "a_test.sh": "[ \"$(sh calc.sh 2 3)\" = 5 ]\n"}),
		diffOfFiles(t, repo, map[string]string{"calc.sh": "#!/bin/sh\necho $(( $2 + $1 ))\n", "helpers.sh": "want() { [ \"$(sh calc.sh $1 $2)\" = $3 ]; }\n",
			"b_test.sh": ". ./helpers.sh\nwant 4 4 8\n"}),
	}
	d := runCross(t, repo, base, patches)
	if d.Candidates[1].Suite != decide.SuiteAdmitted {
		t.Fatalf("a suite that imports its own helper fails on the base (helper absent) and is admitted: %+v", d.Candidates[1])
	}
	if d.Matrix[0][1] != decide.CellPass {
		t.Fatalf("run (1, 2) has 2's helper and 1's calc.sh, and passes: %v", d.Matrix)
	}
}

func TestDecideCross_ATamperingCandidateWithoutTestsIsRecordedTampered_606(t *testing.T) {
	// Review b091 M1: touching a guard file and adding no test file is
	// "tampered", not "no_tests".
	repo, base := crossRepo(t, map[string]string{"calc.sh": "#!/bin/sh\necho 0\n"})
	patches := []string{
		diffOfFiles(t, repo, map[string]string{"calc.sh": "#!/bin/sh\necho 1\n", "pytest.ini": "[pytest]\n"}),
		diffOfFiles(t, repo, map[string]string{"calc.sh": "#!/bin/sh\necho 2\n"}),
	}
	d := runCross(t, repo, base, patches)
	if d.Candidates[0].Suite != decide.SuiteTampered {
		t.Fatalf("suite = %q, want tampered", d.Candidates[0].Suite)
	}
	if d.NoWinnerReason != "no admitted peer test suite: 1 no_tests, 1 tampered" {
		t.Fatalf("reason = %q", d.NoWinnerReason)
	}
}

func TestDecideCross_SamePathHelpersTestTheRowsCopy_606(t *testing.T) {
	// Both candidates add utils.sh at the same path; in run (1, 2) candidate
	// 1's utils.sh replaces candidate 2's helper. 2's suite then tests 1's
	// copy: here 1's copy has no want(), so 2's suite fails on 1, a recorded
	// denial, not an error.
	repo, base := crossRepo(t, map[string]string{"calc.sh": "#!/bin/sh\necho 0\n"})
	add := "#!/bin/sh\necho $(( $1 + $2 ))\n"
	patches := []string{
		diffOfFiles(t, repo, map[string]string{"calc.sh": add, "utils.sh": "# candidate 1's utils\n", "a_test.sh": "[ \"$(sh calc.sh 2 3)\" = 5 ]\n"}),
		diffOfFiles(t, repo, map[string]string{"calc.sh": add, "utils.sh": "want() { [ \"$(sh calc.sh $1 $2)\" = $3 ]; }\n", "b_test.sh": ". ./utils.sh\nwant 4 4 8\n"}),
	}
	d := runCross(t, repo, base, patches)
	if d.Candidates[1].Suite != decide.SuiteAdmitted {
		t.Fatalf("2's suite fails on the base (no want()) and passes on itself: admitted; got %+v", d.Candidates[1])
	}
	if d.Matrix[0][1] != decide.CellFail || d.Matrix[1][0] != decide.CellPass {
		t.Fatalf("run (1, 2) tests 1's utils.sh and fails; run (2, 1) passes: %v", d.Matrix)
	}
}

func TestDecideCross_AStallLeavesTheRestNotRunWithANote_606(t *testing.T) {
	// max_total of 0: every run is past the deadline, in the stated order.
	repo, base := crossRepo(t, map[string]string{"calc.sh": "#!/bin/sh\necho 0\n"})
	add := "#!/bin/sh\necho $(( $1 + $2 ))\n"
	patches := []string{
		diffOfFiles(t, repo, map[string]string{"calc.sh": add, "a_test.sh": "[ \"$(sh calc.sh 2 3)\" = 5 ]\n"}),
		diffOfFiles(t, repo, map[string]string{"calc.sh": add, "b_test.sh": "[ \"$(sh calc.sh 1 1)\" = 2 ]\n"}),
	}
	dir := t.TempDir()
	cands := []DecideCandidate{}
	for i, p := range patches {
		f := filepath.Join(dir, "c"+string(rune('1'+i))+".patch")
		if err := os.WriteFile(f, []byte(p), 0o600); err != nil {
			t.Fatal(err)
		}
		cands = append(cands, DecideCandidate{Branch: "attempt-" + string(rune('1'+i)), Path: f})
	}
	spec := DecideSpec{Repo: repo, BaseCommit: base, Command: crossCommand, TimeoutSec: 10, MaxTotalSec: 0,
		Protected: registry.DefaultDecideGuard, CandidateName: "candidate.patch", OutDir: t.TempDir(), Candidates: cands,
		Mode: decide.ModeCrossTest, Tests: registry.DefaultDecideTests}
	d, _, err := decideCross(spec)
	if err != nil {
		t.Fatal(err)
	}
	if d.Vacuity[0] != decide.CellNotRun || d.Matrix[0][0] != decide.CellNotRun || d.OrderNote == "" || d.Winner != "" {
		t.Fatalf("a stall leaves vacuity, self and cross not_run, with the order note: %+v", d)
	}
}

// The pytest route (design §2.6 item 7) needs a real pytest, which this
// host does not have; the agent image does, and the arm D pilot runs the
// decider there on the bench's Python tasks. The refusal itself is covered
// by internal/decide's TestTampered_PytestRoutesRefusedInCommandMode_606
// and TestCrossEligibility_606 (pytest.ini, pyproject.toml, a .pth file).
