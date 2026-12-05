package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"vornik.io/vornik/internal/agentbench"
)

// GitHub #1001 (public agent benchmark design §8.5): the command reads a
// submission directory, maps each verdict to its exit code, and measures the
// size before anything else.

func writeJSON1001(t *testing.T, p string, v any) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(v)
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestLoadSubmission1001(t *testing.T) {
	dir := t.TempDir()
	pre := agentbench.PreRegistration{Kind: agentbench.RunKindComparison, Repeats: 1, Rationale: "r"}
	writeJSON1001(t, filepath.Join(dir, "prereg.json"), pre)
	writeJSON1001(t, filepath.Join(dir, "submission.json"), agentbench.SubmissionMeta{Model: "m", AttemptedRuns: 1})
	writeJSON1001(t, filepath.Join(dir, "journals", "a.json"), agentbench.Journal{Manifest: agentbench.RunManifest{RunID: "r1"}})
	sub, err := loadSubmission(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(sub.journals) != 1 || sub.preReg.Repeats != 1 || sub.meta.Model != "m" || sub.evidence != filepath.Join(dir, "evidence") {
		t.Fatalf("loaded %+v", sub)
	}
	if _, err := loadSubmission(t.TempDir()); err == nil {
		t.Fatal("a directory without prereg.json must be refused")
	}
}

func TestVerifyExitCodes1001(t *testing.T) {
	for verdict, want := range map[string]int{agentbench.VerdictChecked: 0, agentbench.VerdictRefused: 1,
		agentbench.VerdictNotVerified: 2, verdictUnchecked: 3} {
		var out bytes.Buffer
		err := reportVerification(&out, agentbench.VerifyReport{Verdict: verdict,
			Checks: []agentbench.VerifyCheck{{Name: "1 x", OK: verdict != agentbench.VerdictRefused, Reasons: []string{"why"}}}})
		if got := ExitCodeOf(err); got != want {
			t.Errorf("%s: exit %d, want %d", verdict, got, want)
		}
		if !strings.Contains(out.String(), "verdict: "+verdict) {
			t.Errorf("%s: output lacks the verdict:\n%s", verdict, out.String())
		}
	}
}

func TestSubmissionOverTheSizeCapIsUnchecked1001(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "big"), bytes.Repeat([]byte("x"), 2048), 0o644); err != nil {
		t.Fatal(err)
	}
	over, size, err := overSize(dir, 1024)
	if err != nil || !over || size != 2048 {
		t.Fatalf("over=%v size=%d err=%v", over, size, err)
	}
}
