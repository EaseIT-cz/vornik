package registry

import (
	"strings"
	"testing"
	"time"
)

// cross_test mode (collaborative-steps design §2.6, GitHub #606).

func TestCrossTest_Refusals_606(t *testing.T) {
	cases := map[string]struct {
		mutate func(s *WorkflowStep, d *WorkflowStep)
		want   string
	}{
		"unknown mode": {func(_, d *WorkflowStep) { d.Decide.Mode = "vote" }, "not command or cross_test"},
		"cross_test without a command": {func(_, d *WorkflowStep) {
			d.Decide.Mode, d.Decide.Command, d.Decide.VerifierRole = DecideModeCrossTest, "", "reviewer"
		}, "needs a command"},
		// 3 candidates: 12 runs × 10m = 2h is the ceiling; 11m is above it.
		"cross_test over two hours": {func(_, d *WorkflowStep) { d.Decide.Mode, d.Decide.Timeout = DecideModeCrossTest, "11m" }, "2h"},
		"cross_test max_total below the runs": {func(_, d *WorkflowStep) {
			d.Decide.Mode, d.Decide.Timeout, d.Decide.MaxTotal = DecideModeCrossTest, "2m", "20m"
		}, "12 runs"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			wf := attemptsWF(tc.mutate)
			err := wf.expandAttempts("w.md")
			if err == nil {
				err = wf.Validate("w.md")
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err %v, want one naming %q", err, tc.want)
			}
		})
	}
}

func TestCrossTest_RunsAndMaxTotalByMode_606(t *testing.T) {
	cmd := &WorkflowDecide{Timeout: "2m"}
	cross := &WorkflowDecide{Timeout: "2m", Mode: DecideModeCrossTest}
	if cmd.Runs(3) != 3 || cross.Runs(3) != 12 || cross.Runs(5) != 30 {
		t.Fatalf("runs: command %d, cross %d/%d", cmd.Runs(3), cross.Runs(3), cross.Runs(5))
	}
	if cmd.EffectiveMaxTotal(3) != 6*time.Minute || cross.EffectiveMaxTotal(3) != 24*time.Minute {
		t.Fatalf("max_total: command %s, cross %s", cmd.EffectiveMaxTotal(3), cross.EffectiveMaxTotal(3))
	}
	// N = 5 in cross_test: 30 runs, so a 4m timeout is the most the 2h
	// ceiling allows.
	ok := &WorkflowDecide{Candidate: "c.patch", Command: "go test ./...", Timeout: "4m", Mode: DecideModeCrossTest}
	if msg := decideBlockProblem(ok, 5); msg != "" {
		t.Fatalf("5 × 4m in cross_test is allowed: %s", msg)
	}
	over := &WorkflowDecide{Candidate: "c.patch", Command: "go test ./...", Timeout: "5m", Mode: DecideModeCrossTest}
	if msg := decideBlockProblem(over, 5); !strings.Contains(msg, "2h") {
		t.Fatalf("5 × 5m in cross_test is refused: %q", msg)
	}
}

func TestDecideDefaults_TestsGuardAndProtected_606(t *testing.T) {
	has := func(list []string, g string) bool {
		for _, x := range list {
			if x == g {
				return true
			}
		}
		return false
	}
	for _, g := range []string{"**/test_*.py", "**/conftest.py", "**/__tests__/**"} {
		if !has(DefaultDecideTests, g) || !has(DefaultDecideProtected, g) {
			t.Fatalf("%s is a test location, protected in command mode", g)
		}
	}
	for _, g := range DefaultDecideGuard {
		if has(DefaultDecideTests, g) {
			t.Fatalf("guard glob %s must not be a test glob: a candidate could add it as evidence in cross_test", g)
		}
		if !has(DefaultDecideProtected, g) {
			t.Fatalf("guard glob %s is protected in command mode", g)
		}
	}
	if d := (&WorkflowDecide{}); !has(d.EffectiveTests(), "**/*_test.*") {
		t.Fatalf("EffectiveTests defaults to DefaultDecideTests")
	}
}
