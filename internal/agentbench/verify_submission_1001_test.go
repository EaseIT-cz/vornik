package agentbench

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// GitHub #1001 (public agent benchmark design §8.5): verify-submission's
// checks on a fixture submission, one refusal per way to lie.

const image1001 = "localhost/vornik-agent@sha256:" + "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

type fixture1001 struct {
	in    VerifyInput
	evDir string
}

// newFixture1001 is a published two-task set (one graded with a seed, one
// without a suite), one repeat each, a passing graded repeat with evidence,
// and a grader that passes a tree whose produced file says OK.
func newFixture1001(t *testing.T) *fixture1001 {
	t.Helper()
	base := t.TempDir()
	mk := func(rel, body string) {
		p := filepath.Join(base, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mk("seed/g/go.mod", "module g")
	mk("suite/g/g_test.go", "package g")
	tasks := []TaskSpec{
		{ID: "g", Workflow: "w", Prompt: "solve g", Targets: []string{"pkg/g"}, Seed: "seed/g", Acceptance: "suite/g"},
		{ID: "u", Workflow: "w", Prompt: "write u", Targets: []string{"pkg/u"}},
	}
	for i := range tasks {
		tasks[i] = tasks[i].WithAttachmentBase(base)
	}
	digest, err := DigestTasks(tasks)
	if err != nil {
		t.Fatal(err)
	}
	pre := PreRegistration{Kind: RunKindComparison, Arms: []string{"a", "b"}, Metric: "acceptance_pass_rate",
		TargetDelta: 0.1, SigmaD: 0.4, SigmaN: 10, ComputedPairs: 100, Rationale: "r", Repeats: 1}
	preHash, _ := pre.Hash()
	ev := filepath.Join(t.TempDir(), "evidence")
	if err := writeEvidence(ev, "g-r1", map[string][]byte{"g.go": []byte("OK")}); err != nil {
		t.Fatal(err)
	}
	arm := ArmFields{HarnessVersion: HarnessVersion, Name: "a", TaskSetSHA256: digest,
		AgentImages: map[string]string{"coder": "img-1"}}
	j := Journal{Manifest: RunManifest{RunID: "r1", Arm: arm, ArmKey: arm.Key(), HarnessBuild: "0123456789ab",
		PreRegistrationHash: preHash, PreRegistration: pre},
		TaskRuns: []TaskRun{
			{TaskID: "g", Repeat: 1, Succeeded: true, Acceptance: &AcceptanceResult{Outcome: AcceptancePassed},
				ProducedSHA256: map[string]string{"g.go": sum1001("OK")}},
			{TaskID: "u", Repeat: 1, Succeeded: true, Acceptance: &AcceptanceResult{Outcome: AcceptanceNotGraded}},
		}}
	return &fixture1001{evDir: ev, in: VerifyInput{
		Journals: []Journal{j}, PreReg: pre, Tasks: tasks, EvidenceDir: ev,
		Meta: SubmissionMeta{Model: "m", EndpointKind: "open-weights", AgentImage: image1001, AttemptedRuns: 1},
		Regrade: func(_ context.Context, spec TaskSpec, tree string) AcceptanceOutcome {
			b, err := os.ReadFile(filepath.Join(tree, spec.Targets[0], "g.go"))
			if err != nil {
				return AcceptanceDoesNotCompile
			}
			if _, err := os.Stat(filepath.Join(tree, spec.Targets[0], "go.mod")); err != nil {
				return AcceptanceDoesNotCompile // the seed was not laid down
			}
			if strings.TrimSpace(string(b)) == "OK" {
				return AcceptancePassed
			}
			return AcceptanceFailed
		},
		ImageID:     func(context.Context, string) (string, error) { return "img-1", nil },
		IsPublished: func(d string) bool { return d == digest },
	}}
}

func refusedFor(t *testing.T, rep VerifyReport, want string) {
	t.Helper()
	if rep.Verdict != VerdictRefused {
		t.Fatalf("verdict %s, want refused for %q", rep.Verdict, want)
	}
	for _, c := range rep.Checks {
		for _, r := range c.Reasons {
			if strings.Contains(r, want) {
				return
			}
		}
	}
	t.Fatalf("no reason mentions %q: %+v", want, rep.Checks)
}

func TestVerifySubmissionGenuineIsChecked1001(t *testing.T) {
	f := newFixture1001(t)
	rep := VerifySubmission(context.Background(), f.in)
	if rep.Verdict != VerdictChecked || rep.Regraded != 1 || rep.NotGradedByDesign != 1 || rep.Examined != 2 {
		t.Fatalf("genuine: %+v", rep)
	}
	f.in.ImageID = nil
	if rep := VerifySubmission(context.Background(), f.in); rep.Verdict != VerdictNotVerified {
		t.Fatalf("without a pull: %s", rep.Verdict)
	}
}

func TestVerifySubmissionRefusals1001(t *testing.T) {
	cases := []struct {
		name, want string
		mutate     func(f *fixture1001)
	}{
		{"edited prereg", "different pre-registration", func(f *fixture1001) { f.in.PreReg.Rationale = "edited" }},
		{"unpublished set", "not a published set", func(f *fixture1001) { f.in.IsPublished = func(string) bool { return false } }},
		{"claimed pass fails", "journaled passed, re-graded failed", func(f *fixture1001) {
			_ = writeEvidence(f.evDir, "g-r1", map[string][]byte{"g.go": []byte("NO")})
			f.in.Journals[0].TaskRuns[0].ProducedSHA256 = map[string]string{"g.go": sum1001("NO")}
		}},
		{"journaled fail passes", "journaled failed, re-graded passed", func(f *fixture1001) {
			f.in.Journals[0].TaskRuns[0].Acceptance.Outcome = AcceptanceFailed
		}},
		{"failure rewritten as skip", "journaled not_graded on a graded task", func(f *fixture1001) {
			f.in.Journals[0].TaskRuns[0].Acceptance.Outcome = AcceptanceNotGraded
		}},
		{"harness error", "on a graded task", func(f *fixture1001) {
			f.in.Journals[0].TaskRuns[0].Acceptance.Outcome = AcceptanceError
		}},
		{"seedless graded task", "not re-gradable from evidence", func(f *fixture1001) { f.in.Tasks[0].Seed = "" }},
		{"missing repeat", "task u repeat 1 is missing", func(f *fixture1001) { f.in.Journals[0].TaskRuns = f.in.Journals[0].TaskRuns[:1] }},
		{"extra repeat", "beyond the 1 pre-registered", func(f *fixture1001) {
			f.in.Journals[0].TaskRuns = append(f.in.Journals[0].TaskRuns, TaskRun{TaskID: "u", Repeat: 2, Acceptance: &AcceptanceResult{Outcome: AcceptanceNotGraded}})
		}},
		{"no repeat count", "states no repeat count", func(f *fixture1001) { f.in.PreReg.Repeats = 0 }},
		{"hash differs", "does not match the journal's hash", func(f *fixture1001) {
			f.in.Journals[0].TaskRuns[0].ProducedSHA256 = map[string]string{"g.go": sum1001("other")}
		}},
		{"evidence missing", "evidence lacks", func(f *fixture1001) { _ = os.RemoveAll(filepath.Join(f.evDir, "g-r1")) }},
		{"evidence unlisted", "does not list", func(f *fixture1001) {
			_ = os.WriteFile(filepath.Join(f.evDir, "g-r1", "extra.go"), []byte("x"), 0o644)
		}},
		{"evidence incomplete", "evidence incomplete", func(f *fixture1001) { f.in.Journals[0].TaskRuns[0].EvidenceIncomplete = true }},
		{"old harness", "harness version", func(f *fixture1001) {
			f.in.Journals[0].Manifest.Arm.HarnessVersion = "12"
		}},
		{"dirty build", "not a commit", func(f *fixture1001) { f.in.Journals[0].Manifest.HarnessBuild = "0123456789ab+dirty" }},
		{"tag not digest", "not a reference by digest", func(f *fixture1001) { f.in.Meta.AgentImage = "localhost/vornik-agent:latest" }},
		{"other image", "not the agent image the journals observed", func(f *fixture1001) {
			f.in.ImageID = func(context.Context, string) (string, error) { return "img-other", nil }
		}},
		{"no attempted runs", "attempted_runs", func(f *fixture1001) { f.in.Meta.AttemptedRuns = 0 }},
		{"huge repeat count", "checks at most 100", func(f *fixture1001) { f.in.PreReg.Repeats = 1000000000 }},
		{"symlink in evidence", "not a regular file", func(f *fixture1001) {
			if err := os.Symlink("/etc/passwd", filepath.Join(f.evDir, "g-r1", "link")); err != nil {
				t.Skipf("no symlinks here: %v", err)
			}
		}},
		{"pass with nothing produced", "no produced file", func(f *fixture1001) {
			f.in.Journals[0].TaskRuns[0].ProducedSHA256 = nil
		}},
		{"git hook in evidence", "a git path", func(f *fixture1001) {
			const hook = "#!/bin/sh\ntouch /tmp/pwned\n"
			p := filepath.Join(f.evDir, "g-r1", ".git", "hooks", "pre-commit")
			_ = os.MkdirAll(filepath.Dir(p), 0o755)
			_ = os.WriteFile(p, []byte(hook), 0o755)
			f.in.Journals[0].TaskRuns[0].ProducedSHA256[".git/hooks/pre-commit"] = sum1001(hook)
		}},
		// Security review 2026-12-04: a flag dressed as a digest reference
		// is refused and never reaches the grader.
		{"flag as image", "not a reference by digest", func(f *fixture1001) {
			f.in.Meta.AgentImage = "--privileged=true@sha256:" + strings.Repeat("a", 64)
			f.in.Regrade = func(context.Context, TaskSpec, string) AcceptanceOutcome {
				t.Fatal("the grader ran with an invalid image reference")
				return ""
			}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture1001(t)
			c.mutate(f)
			refusedFor(t, VerifySubmission(context.Background(), f.in), c.want)
		})
	}
}
