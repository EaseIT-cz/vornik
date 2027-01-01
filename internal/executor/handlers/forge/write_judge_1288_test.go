package forge

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"vornik.io/vornik/internal/executor"
	forgeapi "vornik.io/vornik/internal/forge"
)

// describingGate reads the action, as the judge does.
type describingGate struct {
	text  string
	whole bool
}

func (g *describingGate) ReviewForgeWrite(_ context.Context, w executor.ForgeWrite) (*executor.TaintReviewSignal, error) {
	g.text, g.whole = w.Describe()
	return nil, &executor.WriteDeniedError{Sentence: "SENTENCE"}
}

// GitHub #1288: the judge sees every commit that would become public, also
// what a later commit takes back, and a deny pushes nothing.
func TestOpenChangeRequest1288_TheJudgeSeesEveryCommit(t *testing.T) {
	if _, err := execLookGit(); err != nil {
		t.Skip("git not installed")
	}
	dir := t.TempDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	gitInit(t, dir)
	gitRun(t, dir, "commit", "--allow-empty", "-m", "base")
	gitRun(t, dir, "branch", "-M", "main")
	gitRun(t, dir, "update-ref", "refs/remotes/origin/main", gitOut(t, dir, "rev-parse", "HEAD"))
	write("a.txt", "ADDED-THEN-REMOVED\n")
	gitRun(t, dir, "add", "a.txt")
	gitRun(t, dir, "commit", "-m", "FIRST-MESSAGE")
	write("a.txt", "final\n")
	gitRun(t, dir, "commit", "-am", "second")

	run := func() *describingGate {
		prov, gate := &fakeProvider{}, &describingGate{}
		h := NewOpenChangeRequestHandler(fakeResolver{p: prov}, fakeSource{dir: dir, sha: gitOut(t, dir, "rev-parse", "HEAD")}, nil, gate, realDiscloser())
		_, err := h.Execute(context.Background(), executor.SystemStepInput{Task: taskWithJob(forgeapi.ForgeJob{Repo: "o/r", Number: 7, DefaultBranch: "main", Title: "THE-TITLE"})})
		if err == nil || !strings.Contains(err.Error(), "SENTENCE") {
			t.Fatalf("a deny must fail the step: %v", err)
		}
		if prov.pushedBranch != "" {
			t.Fatal("a denied branch was pushed")
		}
		return gate
	}
	gate := run()
	for _, want := range []string{"o/r", "THE-TITLE", "FIRST-MESSAGE", "+ADDED-THEN-REMOVED", "+final"} {
		if !strings.Contains(gate.text, want) {
			t.Errorf("not shown: %s", want)
		}
	}
	if !gate.whole {
		t.Error("a text change can be shown whole")
	}

	write("b.bin", "\x00\x01\x02")
	gitRun(t, dir, "add", "b.bin")
	gitRun(t, dir, "commit", "-m", "binary")
	if run().whole {
		t.Error("a binary file cannot be shown")
	}
}
