package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"vornik.io/vornik/internal/decide"
)

// GitHub #1108 item 3 (review c7c8): candidate patches were read without a
// size bound. A patch over decidePatchReadCap is not run (tests mode) or is
// ineligible (cross_test), and the other candidates still run.
func TestDecide_PatchOverTheReadCapIsNotRun_1108Item3(t *testing.T) {
	repo := t.TempDir()
	gitRun(t, repo, "init", "-q")
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, repo, "add", ".")
	gitRun(t, repo, "commit", "-qm", "base")
	base := gitRun(t, repo, "rev-parse", "HEAD")
	stage := t.TempDir()
	big := filepath.Join(stage, "big.patch")
	pad := strings.Repeat("x", decidePatchReadCap)
	if err := os.WriteFile(big, []byte(diffOf(t, repo, "a.txt", "c\n")+pad), 0o644); err != nil {
		t.Fatal(err)
	}
	small := filepath.Join(stage, "small.patch")
	if err := os.WriteFile(small, []byte(diffOf(t, repo, "a.txt", "b\n")), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"", decide.ModeCrossTest} {
		out := t.TempDir()
		spec := DecideSpec{Repo: repo, BaseCommit: base, Command: "true", TimeoutSec: 5, MaxTotalSec: 60,
			CandidateName: "candidate.patch", OutDir: out, Mode: mode, Tests: []string{"*_test.sh"},
			Candidates: []DecideCandidate{{Branch: "attempt-1", Path: big}, {Branch: "attempt-2", Path: small}}}
		raw, _ := json.Marshal(spec)
		sp := filepath.Join(t.TempDir(), "spec.json")
		if err := os.WriteFile(sp, raw, 0o644); err != nil {
			t.Fatal(err)
		}
		d, _, err := decideAll(spec)
		if err != nil {
			t.Fatalf("mode %q: %v", mode, err)
		}
		c := d.Candidates[0]
		if c.Applied || c.Passed {
			t.Fatalf("mode %q: the oversized patch ran: %+v", mode, c)
		}
		if !strings.Contains(c.Exit+c.Ineligible, "cap") {
			t.Fatalf("mode %q: the record does not say the patch was over the cap: %+v", mode, c)
		}
		if !d.Candidates[1].Applied {
			t.Fatalf("mode %q: the other candidate did not run: %+v", mode, d.Candidates[1])
		}
	}
}
