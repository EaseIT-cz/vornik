package registry

import (
	"fmt"
	"path"
	"strings"
	"time"
)

// Collaborative steps, stage 1 (design https://docs.vornik.io
// 2026-12-10-collaborative-steps-design.md §2, GitHub #606): a `parallel`
// step's `attempts` block expands into N branches of one role and prompt,
// one model each, and a `type: decide` join chooses among their candidates
// by running the workflow's tests.

// Attempt and decide bounds (design §2.1, §2.2).
const (
	maxAttempts            = 5
	decideTimeoutDefault   = 10 * time.Minute
	decideMaxTotalCeiling  = 2 * time.Hour
	attemptBranchIDPrefix  = "attempt-"
	decideCandidateMaxPath = 128
)

// WorkflowAttempts declares N attempts at the same work: one branch per model
// in Models, or Count branches on the role's own model.
type WorkflowAttempts struct {
	Role     string   `yaml:"role" doc:"Role that runs every attempt."`
	Prompt   string   `yaml:"prompt,omitempty" doc:"The instruction given to each attempt; empty uses the step's prompt."` // empty: the step's prompt
	Models   []string `yaml:"models,omitempty" doc:"Models to try the same work on, one attempt each."`
	Count    int      `yaml:"count,omitempty" doc:"Number of attempts on the role's own model, when models is empty."`
	Workflow string   `yaml:"workflow,omitempty" doc:"Sub-workflow each attempt runs under. Empty runs a single-agent attempt."`
}

// WorkflowDecide configures a decide step.
type WorkflowDecide struct {
	// Candidate is the file each branch writes to artifacts/out/.
	Candidate string `yaml:"candidate" doc:"Names the file under artifacts/out/ that each branch writes for the decide step."`
	// Command is the evidence: run in each candidate's tree. Empty: the
	// verifier role decides.
	Command string `yaml:"command,omitempty" doc:"The evidence command to run in each candidate's tree. Empty means the verifier role decides instead."`
	// Timeout bounds one candidate's command; "" = 10m.
	Timeout string `yaml:"timeout,omitempty" doc:"Bounds one candidate's command. Empty defaults to 10 minutes."`
	// MaxTotal bounds the whole step; "" = N × Timeout.
	MaxTotal string `yaml:"max_total,omitempty" doc:"Bounds the whole decide step as a duration. Empty defaults to N times the per-candidate timeout."`
	// Protected lists globs a candidate may not add, edit or delete; empty =
	// DefaultDecideProtected.
	Protected []string `yaml:"protected,omitempty" doc:"Lists globs for files a candidate may not add, edit, or delete. Empty uses the default decide protection set."`
	// VerifierRole decides when Command is empty.
	VerifierRole string `yaml:"verifier_role,omitempty" doc:"Names the role that decides when command is empty."`
	// Mode is "command" (the default: the candidates' trees run Command over
	// protected tests) or "cross_test" (design §2.6: each candidate's
	// implementation runs against the other candidates' tests).
	Mode string `yaml:"mode,omitempty" doc:"Selects command (the default), where each candidate's tree runs command over protected tests, or cross_test, where each candidate's implementation runs against the other candidates' tests."`
	// Tests lists the globs that make a changed file a test file in
	// cross_test; empty = DefaultDecideTests.
	Tests []string `yaml:"tests,omitempty" doc:"Lists the globs that classify a changed file as a test file in cross_test mode. Empty uses the default decide test globs."`
}

// The decide modes.
const (
	DecideModeCommand   = "command"
	DecideModeCrossTest = "cross_test"
)

// DefaultDecideTests are the test-discovery locations (design §2.2 step 0,
// extended in §2.6 item 7 with pytest's files, which the first list missed).
var DefaultDecideTests = []string{"**/*_test.*", "**/*.test.*", "**/*_spec.*", "**/test_*.py", "**/conftest.py",
	"**/test/**", "**/tests/**", "**/__tests__/**", "**/testdata/**"}

// DefaultDecideGuard are test-runner configuration and start-up hooks
// (design §2.6 item 7): a candidate that changes one can make tests pass
// without a test file, for example a pytest plugin loaded with
// `addopts = -p <module>`. Never evidence, in any mode.
var DefaultDecideGuard = []string{"**/pytest.ini", "**/pyproject.toml", "**/setup.cfg", "**/tox.ini",
	"**/sitecustomize.py", "**/usercustomize.py", "**/*.pth"}

// DefaultDecideProtected is command mode's default: the test locations and
// the guard files.
var DefaultDecideProtected = append(append([]string{}, DefaultDecideTests...), DefaultDecideGuard...)

// EffectiveTimeout resolves the per-candidate timeout.
func (d *WorkflowDecide) EffectiveTimeout() time.Duration {
	if v, err := time.ParseDuration(d.Timeout); err == nil && v > 0 {
		return v
	}
	return decideTimeoutDefault
}

// IsCrossTest reports whether the step decides by cross-testing.
func (d *WorkflowDecide) IsCrossTest() bool { return d.Mode == DecideModeCrossTest }

// Runs is how many commands the step runs for n candidates: n in command
// mode; n + n² in cross_test (n vacuity, n self, n(n-1) cross; design §2.6).
func (d *WorkflowDecide) Runs(n int) int {
	if d.IsCrossTest() {
		return n + n*n
	}
	return n
}

// EffectiveMaxTotal resolves the step bound for n candidates.
func (d *WorkflowDecide) EffectiveMaxTotal(n int) time.Duration {
	if v, err := time.ParseDuration(d.MaxTotal); err == nil && v > 0 {
		return v
	}
	return time.Duration(d.Runs(n)) * d.EffectiveTimeout()
}

// EffectiveTests resolves the test globs cross_test splits by.
func (d *WorkflowDecide) EffectiveTests() []string {
	if len(d.Tests) > 0 {
		return d.Tests
	}
	return DefaultDecideTests
}

// EffectiveProtected resolves the protected globs.
func (d *WorkflowDecide) EffectiveProtected() []string {
	if len(d.Protected) > 0 {
		return d.Protected
	}
	return DefaultDecideProtected
}

// expandAttempts turns every `attempts` block into branches. It runs before
// Validate, so the existing parallel contract applies to the result.
func (w *Workflow) expandAttempts(filename string) error {
	for id, step := range w.Steps {
		a := step.Attempts
		if a == nil {
			continue
		}
		field := fmt.Sprintf("steps.%s.attempts", id)
		fail := func(msg string) error { return WorkflowValidationError{File: filename, Field: field, Message: msg} }
		switch {
		case step.Type != "parallel":
			return fail("attempts is valid only on a parallel step")
		case len(step.Branches) > 0:
			return fail("give attempts or branches, not both")
		case a.Role == "":
			return fail("attempts needs a role")
		case (len(a.Models) > 0) == (a.Count > 0):
			return fail("give exactly one of attempts models or count")
		}
		n := a.Count
		if len(a.Models) > 0 {
			n = len(a.Models)
		}
		if n > maxAttempts {
			return fail(fmt.Sprintf("attempts may run at most %d branches, got %d", maxAttempts, n))
		}
		prompt := a.Prompt
		if prompt == "" {
			prompt = step.Prompt
		}
		branches := make([]WorkflowBranch, n)
		for i := range branches {
			branches[i] = WorkflowBranch{ID: fmt.Sprintf("%s%d", attemptBranchIDPrefix, i+1), Role: a.Role, Prompt: prompt, Workflow: a.Workflow}
			if len(a.Models) > 0 {
				branches[i].Model = a.Models[i]
			}
		}
		step.Branches = branches
		w.Steps[id] = step
	}
	return nil
}

// validateDecideSteps checks every decide step: it is the join of a parallel
// step, and its decide block is complete and bounded.
func (w *Workflow) validateDecideSteps(filename string) error {
	joinOf := map[string]WorkflowStep{}
	for _, s := range w.Steps {
		if s.Type == "parallel" && s.Join != "" {
			joinOf[s.Join] = s
		}
	}
	for id, step := range w.Steps {
		if step.Type != "decide" {
			continue
		}
		field := fmt.Sprintf("steps.%s.decide", id)
		fail := func(msg string) error { return WorkflowValidationError{File: filename, Field: field, Message: msg} }
		par, ok := joinOf[id]
		if !ok {
			return fail("a decide step is valid only as the join of a parallel step")
		}
		if step.Decide == nil {
			return fail("a decide step needs a decide block")
		}
		if msg := decideBlockProblem(step.Decide, len(par.Branches)); msg != "" {
			return fail(msg)
		}
	}
	return nil
}

// decideBlockProblem returns what is wrong with a decide block for n
// candidates, or "".
func decideBlockProblem(d *WorkflowDecide, n int) string {
	c := path.Clean(d.Candidate)
	if d.Candidate == "" || len(d.Candidate) > decideCandidateMaxPath || c != d.Candidate || strings.Contains(c, "/") || strings.HasPrefix(c, ".") {
		return "decide.candidate must be a plain file name in artifacts/out/, such as candidate.patch"
	}
	switch d.Mode {
	case "", DecideModeCommand:
	case DecideModeCrossTest:
		if d.Command == "" {
			return "decide.mode cross_test needs a command: it is how each test suite is run"
		}
	default:
		return fmt.Sprintf("decide.mode %q is not command or cross_test", d.Mode)
	}
	if d.Command == "" && d.VerifierRole == "" {
		return "decide needs a command (the tests) or a verifier_role"
	}
	if d.Timeout != "" {
		if v, err := time.ParseDuration(d.Timeout); err != nil || v <= 0 {
			return fmt.Sprintf("decide.timeout %q is not a duration", d.Timeout)
		}
	}
	if d.MaxTotal != "" {
		v, err := time.ParseDuration(d.MaxTotal)
		if err != nil || v <= 0 {
			return fmt.Sprintf("decide.max_total %q is not a duration", d.MaxTotal)
		}
		if v < time.Duration(d.Runs(n))*d.EffectiveTimeout() {
			return fmt.Sprintf("decide.max_total %s is below %d runs × timeout %s; later runs could never start", v, d.Runs(n), d.EffectiveTimeout())
		}
	}
	if d.EffectiveMaxTotal(n) > decideMaxTotalCeiling {
		return fmt.Sprintf("decide would run for up to %s, above the 2h ceiling", d.EffectiveMaxTotal(n))
	}
	return ""
}
