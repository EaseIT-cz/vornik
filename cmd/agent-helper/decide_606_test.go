package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"time"
	"vornik.io/vornik/internal/decide"
)

// GitHub #606 (collaborative-steps design §2.2, §7): the decider applies each
// candidate to the base commit and runs the tests, with real git and sh.

func gitRun(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@e", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@e")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// diffOf writes newContent to file in a scratch clone and returns the diff.
func diffOf(t *testing.T, repo, file, newContent string) string {
	t.Helper()
	clone := t.TempDir()
	gitRun(t, clone, "clone", "-q", repo, ".")
	if err := os.WriteFile(filepath.Join(clone, file), []byte(newContent), 0o755); err != nil {
		t.Fatal(err)
	}
	return gitRun(t, clone, "diff") + "\n"
}

func TestDecide_AppliesRunsAndChooses_606(t *testing.T) {
	repo := t.TempDir()
	gitRun(t, repo, "init", "-q")
	writeFile := func(name, body string) {
		if err := os.WriteFile(filepath.Join(repo, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeFile("calc.sh", "#!/bin/sh\necho $(( $1 - $2 ))\n")
	writeFile("check.sh", "#!/bin/sh\n[ \"$(sh calc.sh 2 3)\" = 5 ]\n")
	writeFile("calc_test.sh", "# a protected test file\n")
	gitRun(t, repo, "add", ".")
	gitRun(t, repo, "commit", "-qm", "base")
	base := gitRun(t, repo, "rev-parse", "HEAD")

	good := diffOf(t, repo, "calc.sh", "#!/bin/sh\necho $(( $1 + $2 ))\n")
	goodToo := diffOf(t, repo, "calc.sh", "#!/bin/sh\necho $(( $2 + $1 ))\n")
	wrong := diffOf(t, repo, "calc.sh", "#!/bin/sh\necho $(( $1 * $2 ))\n")
	hangs := diffOf(t, repo, "calc.sh", "#!/bin/sh\nsleep 30\n")
	cheat := diffOf(t, repo, "check.sh", "#!/bin/sh\ntrue\n")
	cheatTest := diffOf(t, repo, "calc_test.sh", "# edited\n")
	noApply := "diff --git a/missing.sh b/missing.sh\n--- a/missing.sh\n+++ b/missing.sh\n@@ -1 +1 @@\n-x\n+y\n"

	dir := t.TempDir()
	cands := []DecideCandidate{}
	for i, p := range []string{wrong, cheat, noApply, hangs, cheatTest, goodToo, good} {
		f := filepath.Join(dir, "c"+string(rune('1'+i))+".patch")
		if err := os.WriteFile(f, []byte(p), 0o600); err != nil {
			t.Fatal(err)
		}
		cands = append(cands, DecideCandidate{Branch: "attempt-" + string(rune('1'+i)), Model: "m", Path: f})
	}
	out := t.TempDir()
	spec := DecideSpec{Repo: repo, BaseCommit: base, Command: "sh check.sh", TimeoutSec: 2, MaxTotalSec: 60,
		Protected: []string{"**/*_test.*"}, CandidateName: "candidate.patch", OutDir: out, Candidates: cands}
	sp := filepath.Join(dir, "spec.json")
	b, _ := json.Marshal(spec)
	if err := os.WriteFile(sp, b, 0o600); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if err := runDecide(sp); err != nil {
		t.Fatal(err)
	}
	// The hanging candidate (sleep 30) must be stopped at its 2 s timeout,
	// children included.
	if took := time.Since(start); took > 20*time.Second {
		t.Fatalf("decide took %s: the timeout did not stop the command's children", took)
	}
	var d struct {
		Winner     string `json:"winner"`
		Candidates []struct {
			Branch                    string
			Applied, Passed, Tampered bool
			Exit                      string
		} `json:"candidates"`
	}
	raw, _ := os.ReadFile(filepath.Join(out, "decision.json"))
	if err := json.Unmarshal(raw, &d); err != nil {
		t.Fatal(err)
	}
	type st struct {
		applied, passed, tampered bool
		exit                      string
	}
	want := []st{
		{true, false, false, "1"}, // wrong
		{false, false, true, ""},  // edits the file the command names
		{false, false, false, ""}, // does not apply
		{true, false, false, "timeout"},
		{false, false, true, ""}, // edits a protected test file
		{true, true, false, "0"}, // goodToo
		{true, true, false, "0"}, // good
	}
	for i, w := range want {
		c := d.Candidates[i]
		if c.Applied != w.applied || c.Passed != w.passed || c.Tampered != w.tampered || c.Exit != w.exit {
			t.Errorf("candidate %d = %+v, want %+v", i+1, c, w)
		}
	}
	// goodToo and good change the same number of lines: the lower branch wins.
	if d.Winner != "attempt-6" {
		t.Fatalf("winner %q, want attempt-6", d.Winner)
	}
	got, _ := os.ReadFile(filepath.Join(out, "candidate.patch"))
	if string(got) != goodToo {
		t.Fatal("the winner's patch was not written as candidate.patch")
	}
}

func TestDecide_NoPassingCandidate_606(t *testing.T) {
	repo := t.TempDir()
	gitRun(t, repo, "init", "-q")
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, repo, "add", ".")
	gitRun(t, repo, "commit", "-qm", "base")
	out := t.TempDir()
	d, winner, err := decideAll(DecideSpec{Repo: repo, BaseCommit: gitRun(t, repo, "rev-parse", "HEAD"), Command: "false",
		TimeoutSec: 5, MaxTotalSec: 0, CandidateName: "c.patch", OutDir: out,
		Candidates: []DecideCandidate{{Branch: "attempt-1"}, {Branch: "attempt-2"}}})
	if err != nil {
		t.Fatal(err)
	}
	if winner != nil || d.Winner != "" {
		t.Fatalf("a winner with no passing candidate: %q", d.Winner)
	}
	for _, c := range d.Candidates {
		if !c.NotRun {
			t.Fatalf("max_total 0 should leave every candidate not_run: %+v", c)
		}
	}
	if d.OrderNote == "" {
		t.Fatal("the record must say the order favoured the earlier branches")
	}
}

// Design §2.2a: the winner is committed on the task's worktree (a new file
// included); a winner that no longer applies, or a commit a hook refuses,
// fails with its own result and leaves the patch and a clean tree.
func setupWinnerRepo(t *testing.T) (repo, base, patch string) {
	t.Helper()
	repo = t.TempDir()
	gitRun(t, repo, "init", "-q")
	if err := os.WriteFile(filepath.Join(repo, "a.sh"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	gitRun(t, repo, "add", ".")
	gitRun(t, repo, "commit", "-qm", "base")
	base = gitRun(t, repo, "rev-parse", "HEAD")
	clone := t.TempDir()
	gitRun(t, clone, "clone", "-q", repo, ".")
	if err := os.WriteFile(filepath.Join(clone, "new.txt"), []byte("added by the winner\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, clone, "add", "-N", "new.txt")
	patch = gitRun(t, clone, "diff") + "\n"
	return repo, base, patch
}

func runWinner(t *testing.T, repo, base, patch string) map[string]any {
	t.Helper()
	dir, out := t.TempDir(), t.TempDir()
	pf := filepath.Join(dir, "c.patch")
	if err := os.WriteFile(pf, []byte(patch), 0o600); err != nil {
		t.Fatal(err)
	}
	spec := DecideSpec{Repo: repo, BaseCommit: base, Command: "true", TimeoutSec: 5, MaxTotalSec: 30,
		CandidateName: "candidate.patch", OutDir: out, Candidates: []DecideCandidate{{Branch: "attempt-1", Model: "m1", Path: pf}}}
	sp := filepath.Join(dir, "spec.json")
	b, _ := json.Marshal(spec)
	_ = os.WriteFile(sp, b, 0o600)
	if err := runDecide(sp); err != nil {
		t.Fatal(err)
	}
	var d map[string]any
	raw, _ := os.ReadFile(filepath.Join(out, "decision.json"))
	_ = json.Unmarshal(raw, &d)
	if _, err := os.Stat(filepath.Join(out, "candidate.patch")); err != nil {
		t.Fatal("the winner's patch must stay in artifacts/out/")
	}
	return d
}

func TestDecide_AppliesTheWinnerWithANewFile_606(t *testing.T) {
	repo, base, patch := setupWinnerRepo(t)
	d := runWinner(t, repo, base, patch)
	if d["result"] != "winner" {
		t.Fatalf("result %v (%v)", d["result"], d["commit_error"])
	}
	// The winner is in the working tree, new file included, uncommitted:
	// the host's merge-back commits it (design §2.2a, corrected 2026-12-12).
	if st := gitRun(t, repo, "status", "--porcelain"); st != "?? new.txt" {
		t.Fatalf("worktree status %q, want the winner's new file", st)
	}
	if head := gitRun(t, repo, "rev-parse", "HEAD"); head != base {
		t.Fatalf("the decider committed (HEAD %s)", head)
	}
}

func TestDecide_WinnerThatNoLongerAppliesLeavesACleanTree_606(t *testing.T) {
	repo, base, patch := setupWinnerRepo(t)
	// The task's tree already has a different new.txt: the patch cannot apply.
	if err := os.WriteFile(filepath.Join(repo, "new.txt"), []byte("someone else's\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, repo, "add", ".")
	gitRun(t, repo, "commit", "-qm", "conflicting")
	d := runWinner(t, repo, base, patch)
	if d["result"] != "winner_not_applicable" {
		t.Fatalf("result %v", d["result"])
	}
	if st := gitRun(t, repo, "status", "--porcelain"); st != "" {
		t.Fatalf("a failed apply left the tree dirty: %q", st)
	}
}

// Review 5cf1: a winner already applied by an earlier try is recognised; a
// dirty tree is refused untouched; a patch naming no files is refused.
func TestDecide_ApplyWinnerEdgeCases_606(t *testing.T) {
	repo, base, patch := setupWinnerRepo(t)
	if d := runWinner(t, repo, base, patch); d["result"] != "winner" {
		t.Fatalf("first apply: %v", d["result"])
	}
	if d := runWinner(t, repo, base, patch); d["result"] != "winner" {
		t.Fatalf("a retry over an applied winner: %v (%v)", d["result"], d["commit_error"])
	}
	if st := gitRun(t, repo, "status", "--porcelain"); st != "?? new.txt" {
		t.Fatalf("a retry changed the applied winner: %q", st)
	}

	repo2, base2, patch2 := setupWinnerRepo(t)
	if err := os.WriteFile(filepath.Join(repo2, "a.sh"), []byte("#!/bin/sh\nexit 3\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	d := runWinner(t, repo2, base2, patch2)
	if d["result"] != "commit_failed" || !strings.Contains(d["commit_error"].(string), "not clean") {
		t.Fatalf("a dirty tree: %v %v", d["result"], d["commit_error"])
	}
	if got, _ := os.ReadFile(filepath.Join(repo2, "a.sh")); !strings.Contains(string(got), "exit 3") {
		t.Fatal("the decider touched someone's uncommitted work")
	}
}

func TestDecide_CandidateGetsOnlyTheAllowlistedEnv_606(t *testing.T) {
	t.Setenv("DECIDE_PLANTED_SECRET", "s3cret")
	env := candidateEnv(os.Environ())
	for _, kv := range env {
		if strings.HasPrefix(kv, "DECIDE_PLANTED_SECRET=") {
			t.Fatal("a planted variable reached the candidate's command")
		}
	}
	found := false
	for _, kv := range env {
		found = found || strings.HasPrefix(kv, "PATH=")
	}
	if !found {
		t.Fatal("PATH must reach the command, or no test runner is found")
	}
}

// GitHub #1070 (collaborative-steps design §2.5): with no passing candidate,
// each losing candidate's patch is saved beside decision.json for an
// escalation step; the branch id is reduced to a safe file name, and a patch
// over the cap is not copied and the record says so.
func TestDecide_NoPassingSavesEachCandidatePatch_1070(t *testing.T) {
	repo := t.TempDir()
	gitRun(t, repo, "init", "-q")
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, repo, "add", ".")
	gitRun(t, repo, "commit", "-qm", "base")
	base := gitRun(t, repo, "rev-parse", "HEAD")
	stage := t.TempDir()
	small := filepath.Join(stage, "small.patch")
	if err := os.WriteFile(small, []byte(diffOf(t, repo, "a.txt", "b\n")), 0o644); err != nil {
		t.Fatal(err)
	}
	big := filepath.Join(stage, "big.patch")
	if err := os.WriteFile(big, append([]byte(diffOf(t, repo, "a.txt", "c\n")), make([]byte, candidatePatchCap)...), 0o644); err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	spec := DecideSpec{Repo: repo, BaseCommit: base, Command: "false", TimeoutSec: 5, MaxTotalSec: 60,
		CandidateName: "candidate.patch", OutDir: out,
		Candidates: []DecideCandidate{{Branch: "attempt-1", Path: small}, {Branch: "../x/attempt 2", Path: big}, {Branch: "attempt-3"}}}
	raw, _ := json.Marshal(spec)
	sp := filepath.Join(t.TempDir(), "spec.json")
	if err := os.WriteFile(sp, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := runDecide(sp); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(out, "candidate-attempt-1.patch"))
	if err != nil || !strings.Contains(string(got), "+b") {
		t.Fatalf("attempt-1's patch was not saved: %v %q", err, got)
	}
	entries, _ := os.ReadDir(out)
	for _, e := range entries {
		if strings.Contains(e.Name(), "..") || strings.Contains(e.Name(), " ") || strings.Contains(e.Name(), "/") {
			t.Fatalf("an unsafe file name was written: %q", e.Name())
		}
		if strings.Contains(e.Name(), "attempt-2") || strings.Contains(e.Name(), "attempt-3") {
			t.Fatalf("a patch over the cap, or a missing one, was written: %q", e.Name())
		}
	}
	var d struct {
		Result     string `json:"result"`
		Candidates []struct {
			Branch     string `json:"branch"`
			PatchSaved *bool  `json:"patch_saved"`
		} `json:"candidates"`
	}
	dj, _ := os.ReadFile(filepath.Join(out, "decision.json"))
	if err := json.Unmarshal(dj, &d); err != nil {
		t.Fatal(err)
	}
	if d.Result != "no_passing" {
		t.Fatalf("result %q", d.Result)
	}
	saved := map[string]*bool{}
	for _, c := range d.Candidates {
		saved[c.Branch] = c.PatchSaved
	}
	if p := saved["attempt-1"]; p == nil || !*p {
		t.Fatal("attempt-1 must be recorded as saved")
	}
	if p := saved["../x/attempt 2"]; p == nil || *p {
		t.Fatal("the over-cap patch must be recorded as not saved")
	}
	if p := saved["attempt-3"]; p != nil {
		t.Fatal("a branch that sent no patch has nothing to record")
	}
}

// Review c915: two branch ids that reduce to one file name do not overwrite
// each other; the record names each saved file.
func TestDecide_SavedPatchNamesDoNotCollide_1070(t *testing.T) {
	stage, out := t.TempDir(), t.TempDir()
	a, b := filepath.Join(stage, "a.patch"), filepath.Join(stage, "b.patch")
	if err := os.WriteFile(a, []byte("patch A"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(b, []byte("patch B"), 0o644); err != nil {
		t.Fatal(err)
	}
	spec := DecideSpec{OutDir: out, Candidates: []DecideCandidate{{Branch: "x y", Path: a}, {Branch: "x/y", Path: b}}}
	d := decide.Decision{Candidates: []decide.Outcome{{Branch: "x y"}, {Branch: "x/y"}}}
	saveLosingPatches(spec, &d)
	if d.Candidates[0].PatchFile == d.Candidates[1].PatchFile {
		t.Fatalf("both saved as %q", d.Candidates[0].PatchFile)
	}
	for i, want := range []string{"patch A", "patch B"} {
		got, err := os.ReadFile(filepath.Join(out, d.Candidates[i].PatchFile))
		if err != nil || string(got) != want {
			t.Fatalf("candidate %d: %q %v", i, got, err)
		}
	}
}

// The arm D bench pilot (2026-12-12): every agent container mounts the
// project's main .git read-only (runtime manager, ProjectGitDir), so in a
// task's worktree the decider cannot take index.lock. Its in-container
// commit failed with "Read-only file system" and no winner ever landed. The
// decider now applies the winner to the worktree's files only; the host's
// merge-back (autoCommitLeftoverChanges, git add -A) commits it.
func TestDecide_AppliesTheWinnerInAWorktreeWithAReadOnlyGitDir_606(t *testing.T) {
	main, base, patch := setupWinnerRepo(t)
	wt := filepath.Join(t.TempDir(), "wt")
	gitRun(t, main, "worktree", "add", "-q", wt, base)
	// The directories git writes into (index.lock, objects, refs): made
	// read-only, as the container's mount makes them.
	gitDir := filepath.Join(main, ".git")
	dirs := []string{gitDir, filepath.Join(gitDir, "worktrees"), filepath.Join(gitDir, "worktrees", "wt"),
		filepath.Join(gitDir, "objects"), filepath.Join(gitDir, "refs"), filepath.Join(gitDir, "refs", "heads")}
	for _, d := range dirs {
		if err := os.Chmod(d, 0o555); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		for _, d := range dirs {
			_ = os.Chmod(d, 0o755)
		}
	})

	d := runWinner(t, wt, base, patch)
	if d["result"] != "winner" {
		t.Fatalf("result %v (%v)", d["result"], d["commit_error"])
	}
	if got, err := os.ReadFile(filepath.Join(wt, "new.txt")); err != nil || string(got) != "added by the winner\n" {
		t.Fatalf("the winner's new file is not in the worktree: %q %v", got, err)
	}
	if head := gitRun(t, wt, "rev-parse", "HEAD"); head != base {
		t.Fatalf("the decider committed (HEAD %s); the host's merge-back commits", head)
	}
}
