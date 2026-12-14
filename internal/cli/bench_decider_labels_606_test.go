package cli

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"vornik.io/vornik/internal/agentbench"
)

// Benchmark design §12.54.2 (arm E): every candidate is graded once with the
// task's hidden suite, and the grader's outcome maps through a closed table
// to a label.
func TestDeciderLabel_ClosedOutcomeMap_606(t *testing.T) {
	cases := map[agentbench.AcceptanceOutcome]string{
		agentbench.AcceptancePassed:         labelPass,
		agentbench.AcceptanceFailed:         labelFail,
		agentbench.AcceptanceTimeout:        labelFail,
		agentbench.AcceptanceDoesNotCompile: labelNotCompiled,
		agentbench.AcceptanceError:          labelHarnessError,
		agentbench.AcceptanceNotGraded:      labelHarnessError,
		agentbench.AcceptancePipelineFailed: labelHarnessError,
		agentbench.AcceptanceOutcome("x"):   labelHarnessError,
	}
	for outcome, want := range cases {
		if got := deciderLabelFor(outcome); got != want {
			t.Errorf("%s: got %s, want %s", outcome, got, want)
		}
	}
}

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@e"}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// labelFixture builds a bench workspace with a base commit, a task set with
// a Go suite, and three candidate patches: one correct, one wrong, one that
// does not apply to the base.
func labelFixture(t *testing.T) (ws, base string, spec agentbench.TaskSpec, patches map[string]string) {
	t.Helper()
	ws = t.TempDir()
	gitIn(t, ws, "init", "-q")
	pkg := filepath.Join(ws, "calc")
	if err := os.MkdirAll(pkg, 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(p, s string) {
		t.Helper()
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(pkg, "calc.go"), "package calc\n\nfunc Add(a, b int) int { return 0 }\n")
	gitIn(t, ws, "add", ".")
	gitIn(t, ws, "commit", "-qm", "base")
	base = gitIn(t, ws, "rev-parse", "HEAD")

	set := t.TempDir()
	if err := os.MkdirAll(filepath.Join(set, "suite"), 0o755); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(set, "suite", "calc_test.go"), "package calc\n")
	if err := os.MkdirAll(filepath.Join(set, "seed"), 0o755); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(set, "seed", "calc.go"), "package calc\n\nfunc Add(a, b int) int { return 0 }\n")
	spec = agentbench.TaskSpec{ID: "pg-go-calc", Acceptance: "suite", Seed: "seed", Targets: []string{"calc"}}.WithAttachmentBase(set)

	patches = map[string]string{}
	mk := func(name, body string) {
		t.Helper()
		write(filepath.Join(pkg, "calc.go"), body)
		diff := gitIn(t, ws, "diff") + "\n"
		gitIn(t, ws, "checkout", "-q", "--", "calc/calc.go")
		p := filepath.Join(set, name+".patch")
		write(p, diff)
		patches[name] = p
	}
	mk("correct", "package calc\n\nfunc Add(a, b int) int { return a + b }\n")
	mk("wrong", "package calc\n\nfunc Add(a, b int) int { return a * b }\n")
	notApplying := filepath.Join(set, "stale.patch")
	write(notApplying, "--- a/calc/calc.go\n+++ b/calc/calc.go\n@@ -1,3 +1,3 @@\n package calc\n \n-func Add(x, y int) int { return 7 }\n+func Add(x, y int) int { return 8 }\n")
	patches["stale"] = notApplying
	return ws, base, spec, patches
}

// fakeSuite stands in for podman: it passes when the mounted tree's calc.go
// adds, and fails like go test otherwise.
func fakeSuite(_ context.Context, _ string, args ...string) ([]byte, error) {
	for i, a := range args {
		if a == "-v" && i+1 < len(args) {
			tree := strings.SplitN(args[i+1], ":", 2)[0]
			src, err := os.ReadFile(filepath.Join(tree, "calc", "calc.go"))
			if err != nil {
				return []byte("Error: no tree"), errors.New("exit status 125")
			}
			if strings.Contains(string(src), "return a + b") {
				return []byte("ok calc"), nil
			}
			return []byte("--- FAIL: TestAcceptance_Add"), errors.New("exit status 1")
		}
	}
	return []byte("Error: no mount"), errors.New("exit status 125")
}

func TestDeciderLabelCandidate_GradesEachPatchOnItsBase_606(t *testing.T) {
	ws, base, spec, patches := labelFixture(t)
	g := podmanGrader{workspace: ws, image: "img", run: fakeSuite}
	for name, want := range map[string]string{"correct": labelPass, "wrong": labelFail, "stale": labelNotApplied} {
		got := labelCandidate(context.Background(), g, spec, 1, base, patches[name])
		if got.Label != want || got.BaseSource != baseFromGit {
			t.Errorf("%s: got %+v, want label %s from %s", name, got, want, baseFromGit)
		}
	}
	// The workspace is untouched: grading never writes the bench repository.
	if st := gitIn(t, ws, "status", "--porcelain"); st != "" {
		t.Fatalf("grading changed the workspace: %q", st)
	}
}

// The harness replaces the workspace's history at every reset, so the
// round's base commit is usually gone (seen on arm D's pilot 6: all nine
// candidates' bases). The base is then rebuilt by the harness's own reset on
// a scratch repository, graded the same way, and recorded as rebuilt.
func TestDeciderLabelCandidate_AGoneBaseIsRebuiltFromTheSeed_606(t *testing.T) {
	ws, _, spec, patches := labelFixture(t)
	g := podmanGrader{workspace: ws, image: "img", run: fakeSuite}
	gone := "0123456789abcdef0123456789abcdef01234567"
	for name, want := range map[string]string{"correct": labelPass, "wrong": labelFail, "stale": labelNotApplied} {
		got := labelCandidate(context.Background(), g, spec, 1, gone, patches[name])
		if got.Label != want || got.BaseSource != baseFromRebuild {
			t.Errorf("%s: got %+v, want label %s from %s", name, got, want, baseFromRebuild)
		}
	}
}

// A task the reset cannot rebuild (no seed directory) is a harness error,
// counted and excluded, never scored.
func TestDeciderLabelCandidate_AnUnrebuildableBaseIsAHarnessError_606(t *testing.T) {
	ws, _, spec, patches := labelFixture(t)
	spec.Seed = "no-such-seed"
	g := podmanGrader{workspace: ws, image: "img", run: fakeSuite}
	got := labelCandidate(context.Background(), g, spec, 1, "0123456789abcdef0123456789abcdef01234567", patches["correct"])
	if got.Label != labelHarnessError || got.BaseSource != baseMissing {
		t.Fatalf("got %+v", got)
	}
}
