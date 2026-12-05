package agentbench

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// GitHub #1001 (public agent benchmark design §8.2 item 1): the files a task
// produced are hashed recursively, a symlink is listed and not followed, and
// a repeat over the copy cap keeps its hashes but copies nothing.

func writeTree1001(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for rel, body := range files {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func sum1001(s string) string {
	h := sha256.Sum256([]byte(s))
	return "sha256:" + hex.EncodeToString(h[:])
}

func TestHashProduced1001(t *testing.T) {
	dir := writeTree1001(t, map[string]string{"main.go": "package x", "sub/util.go": "package sub", "main_test.go": "package x // pipeline test"})
	if err := os.Symlink("/etc/passwd", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	p, err := HashProduced(dir, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Hashes) != 3 || p.Hashes["sub/util.go"] != sum1001("package sub") || p.Hashes["main.go"] != sum1001("package x") {
		t.Fatalf("hashes = %v", p.Hashes)
	}
	if string(p.Files["main_test.go"]) != "package x // pipeline test" {
		t.Error("a produced pipeline test is part of the evidence")
	}
	if len(p.NonRegular) != 1 || p.NonRegular[0] != "link" {
		t.Errorf("non-regular = %v: a symlink is listed, never followed", p.NonRegular)
	}
	if p.Incomplete {
		t.Error("under the cap the evidence is complete")
	}
}

func TestHashProducedOverTheCap1001(t *testing.T) {
	dir := writeTree1001(t, map[string]string{"a.go": strings.Repeat("x", 600), "b.go": strings.Repeat("y", 600)})
	p, err := HashProduced(dir, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if !p.Incomplete || p.Files != nil || len(p.Hashes) != 2 {
		t.Fatalf("over the cap: incomplete=%v files=%d hashes=%d; want hashes kept, nothing copied", p.Incomplete, len(p.Files), len(p.Hashes))
	}
}

func TestHashProducedMissingTarget1001(t *testing.T) {
	p, err := HashProduced(filepath.Join(t.TempDir(), "absent"), 1<<20)
	if err != nil || len(p.Hashes) != 0 || p.Incomplete {
		t.Fatalf("a missing target produced nothing: %+v %v", p, err)
	}
}

type evidenceGrader1001 struct{ produced ProducedFiles }

func (g evidenceGrader1001) Grade(context.Context, TaskSpec) AcceptanceResult {
	p := g.produced
	return AcceptanceResult{Outcome: AcceptancePassed, Produced: &p}
}

func TestRunnerJournalsAndWritesEvidence1001(t *testing.T) {
	ev := t.TempDir()
	g := evidenceGrader1001{produced: ProducedFiles{
		Hashes: map[string]string{"main.go": sum1001("package x"), "sub/u.go": sum1001("package sub")},
		Files:  map[string][]byte{"main.go": []byte("package x"), "sub/u.go": []byte("package sub")},
	}}
	r := &Runner{Tasks: &fakeTasks{}, Traces: &fakeTraces{}, Workspace: &fakeWorkspace{}, Grader: g, EvidenceDir: ev}
	cfg := validConfig()
	cfg.Tasks = []TaskSpec{{ID: "t1", Prompt: "scratch/t", Targets: []string{"scratch/t"}, Acceptance: "testdata/acceptance/graded"}}
	j, err := r.Run(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	run := j.TaskRuns[0]
	if run.ProducedSHA256["main.go"] != sum1001("package x") || run.EvidenceIncomplete {
		t.Fatalf("journaled = %+v incomplete=%v", run.ProducedSHA256, run.EvidenceIncomplete)
	}
	got, err := os.ReadFile(filepath.Join(ev, fmt.Sprintf("t1-r%d", run.Repeat), "sub", "u.go"))
	if err != nil || string(got) != "package sub" {
		t.Fatalf("evidence copy = %q %v", got, err)
	}

	// Over the cap: the hashes are journaled, nothing is written, the repeat is incomplete.
	g.produced.Files, g.produced.Incomplete = nil, true
	ev2 := t.TempDir()
	r = &Runner{Tasks: &fakeTasks{}, Traces: &fakeTraces{}, Workspace: &fakeWorkspace{}, Grader: g, EvidenceDir: ev2}
	j, err = r.Run(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if run := j.TaskRuns[0]; !run.EvidenceIncomplete || len(run.ProducedSHA256) != 2 {
		t.Fatalf("over the cap: %+v", run)
	}
	if entries, _ := os.ReadDir(ev2); len(entries) != 0 {
		t.Fatalf("an incomplete repeat wrote evidence: %v", entries)
	}
}

// A produced path or a task name that would escape the evidence directory
// is refused, and a symlink an earlier run left is not followed.
func TestWriteEvidenceRefusesEscape1001(t *testing.T) {
	if err := writeEvidence(t.TempDir(), "t1-r1", map[string][]byte{"../escape.go": []byte("x")}); err == nil {
		t.Fatal("a path escaping the evidence directory must be refused")
	}
	if err := writeEvidence(t.TempDir(), "../t1-r1", map[string][]byte{"a.go": []byte("x")}); err == nil {
		t.Fatal("a task name escaping the evidence directory must be refused")
	}
	dir, outside := t.TempDir(), t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dir, "t1-r1")); err != nil {
		t.Fatal(err)
	}
	if err := writeEvidence(dir, "t1-r1", map[string][]byte{"a.go": []byte("x")}); err != nil {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Fatal("evidence was written through a symlink an earlier run left")
	}
}

// Review 80a1 F5: exactly at the cap the files are kept.
func TestHashProducedAtTheCap1001(t *testing.T) {
	dir := writeTree1001(t, map[string]string{"a.go": strings.Repeat("x", 500), "b.go": strings.Repeat("y", 500)})
	p, err := HashProduced(dir, 1000)
	if err != nil || p.Incomplete || len(p.Files) != 2 {
		t.Fatalf("at the cap: incomplete=%v files=%d err=%v", p.Incomplete, len(p.Files), err)
	}
}

// Review 80a1 F3: a failed evidence write marks the repeat incomplete with
// the reason and does not stop the run.
func TestRunnerKeepsGoingWhenEvidenceCannotBeWritten1001(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "a-file")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	g := evidenceGrader1001{produced: ProducedFiles{Hashes: map[string]string{"a.go": sum1001("x")}, Files: map[string][]byte{"a.go": []byte("x")}}}
	r := &Runner{Tasks: &fakeTasks{}, Traces: &fakeTraces{}, Workspace: &fakeWorkspace{}, Grader: g, EvidenceDir: blocker}
	cfg := validConfig()
	cfg.Tasks = []TaskSpec{{ID: "t1", Prompt: "scratch/t", Targets: []string{"scratch/t"}, Acceptance: "testdata/acceptance/graded"}}
	j, err := r.Run(context.Background(), cfg)
	if err != nil {
		t.Fatalf("a failed evidence write stopped the run: %v", err)
	}
	if run := j.TaskRuns[0]; !run.EvidenceIncomplete || run.EvidenceError == "" || len(run.ProducedSHA256) != 1 {
		t.Fatalf("run = %+v", run)
	}
}

// Review 80a1 F6: a journal written before #1001 still loads.
func TestJournalWithoutProducedFieldsLoads1001(t *testing.T) {
	old := `{"manifest":{"runId":"r"},"taskRuns":[{"taskId":"t1","repeat":1,"succeeded":true}]}`
	j, err := ReadJournal(strings.NewReader(old))
	if err != nil {
		t.Fatal(err)
	}
	if len(j.TaskRuns) != 1 || j.TaskRuns[0].ProducedSHA256 != nil {
		t.Fatalf("got %+v", j.TaskRuns)
	}
}
