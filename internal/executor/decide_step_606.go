package executor

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
	"strings"
	"time"

	"vornik.io/vornik/internal/decide"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/untrusted"
)

// The decide step (collaborative-steps design §2.2, §2.2a, GitHub #606). It
// runs through the agent-step path: with tests, as an agent container in the
// branches' role image whose task.json carries a `decide` block, so the
// entrypoint runs the no-model decider instead of the agent loop; without
// tests, as an ordinary agent step on the verifier role.

const (
	decideModeEnv   = "VORNIK_STEP_MODE"
	decideModeValue = "decide"
	// decideStepSlack is added to max_total for the step's own timeout:
	// unpacking the base and the parent-side commit.
	decideStepSlack = "5m"
)

// decideEnvAllowed are the only variables a decide container keeps: no model
// endpoint or key, no daemon URL or credential, no project secret (whose
// names are arbitrary, hence an allowlist), only what running a project's
// tests needs.
// Exact names only: a prefix such as "GO" would also pass
// GOOGLE_APPLICATION_CREDENTIALS (security review, 2026-12-10).
var decideEnvAllowed = []string{"VORNIK_STEP_MODE", "VORNIK_TASK_ID", "VORNIK_EXECUTION_ID", "VORNIK_PROJECT_ID",
	"WORKSPACE", "TZ", "LANG", "LC_ALL", "HOME", "PATH", "TMPDIR", "SSL_CERT_FILE", "SSL_CERT_DIR",
	// Toolchain caches a test run may need, set by the dependency provisioning.
	"GOPATH", "GOMODCACHE", "GOCACHE", "GOFLAGS", "GOPROXY", "GONOSUMDB", "GOPRIVATE", "GOTOOLCHAIN",
	"NODE_PATH", "NPM_CONFIG_CACHE", "PYTHONPATH", "PIP_CACHE_DIR", "CARGO_HOME", "RUSTUP_HOME"}

// decideEnv returns the allowlisted subset of env.
func decideEnv(env map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range env {
		keep := false
		for _, a := range decideEnvAllowed {
			keep = keep || k == a
		}
		upper := strings.ToUpper(k)
		if strings.Contains(upper, "KEY") || strings.Contains(upper, "TOKEN") || strings.Contains(upper, "SECRET") || strings.Contains(upper, "PASSWORD") {
			keep = false
		}
		// A value carrying URL credentials (a proxy with user:pass@) is
		// dropped whatever its name.
		if keep && !hasURLUserinfo(v) {
			out[k] = v
		}
	}
	return out
}

// decideAsAgentStep turns a decide step into the agent step that runs it, and
// returns the decider spec (nil on the verifier path).
func (e *Executor) decideAsAgentStep(ctx context.Context, task *persistence.Task, stepID string, step registry.WorkflowStep, state *executionState) (registry.WorkflowStep, map[string]any, error) {
	d := step.Decide
	base := state.ParallelBase
	if d == nil || base == nil {
		return step, nil, fmt.Errorf("decide step %q has no fan-out record; it must be the join of a parallel step", stepID)
	}
	children, err := e.decideChildren(ctx, task, base)
	if err != nil {
		return step, nil, err
	}
	run := step
	run.Type = "agent"
	if d.Command == "" {
		// The verifier path: candidates go into the prompt, each wrapped as
		// untrusted, not as raw staged files (design §2.2).
		run.Role = d.VerifierRole
		run.Prompt = e.verifierPrompt(ctx, step.Prompt, d.Candidate, base, children)
		run.StageChildArtifacts = false
		return run, nil, nil
	}
	if base.BaseCommit == "" {
		// Without the fan-out's base the attempts may have started from
		// different trees, and comparing them would mean nothing.
		return step, nil, fmt.Errorf("decide step %q: the fan-out recorded no base commit (git failed at fan-out); the attempts cannot be compared", stepID)
	}
	run.Role = base.Role
	run.Prompt = "Decide among the attempts' candidates by running the workflow's tests."
	run.StageChildArtifacts = true
	run.StageChildArtifactsInclude = candidateGlob(d.Candidate)
	n := len(base.BranchIDs)
	run.Timeout = (d.EffectiveMaxTotal(n) + mustDuration(decideStepSlack)).String()
	cands := make([]map[string]any, 0, len(base.BranchIDs))
	for i, b := range base.BranchIDs {
		c := map[string]any{"branch": b, "model": base.Models[i], "path": ""}
		if child, ok := children[b]; ok {
			if staged, _ := e.childCandidate(ctx, child, d.Candidate); staged != "" {
				c["path"] = path.Join("artifacts", "in", staged)
			}
		}
		cands = append(cands, c)
	}
	spec := map[string]any{
		"base_commit":    base.BaseCommit,
		"command":        d.Command,
		"timeout_s":      int(d.EffectiveTimeout().Seconds()),
		"max_total_s":    int(d.EffectiveMaxTotal(n).Seconds()),
		"protected":      d.EffectiveProtected(),
		"candidate_name": d.Candidate,
		"candidates":     cands,
	}
	if d.IsCrossTest() {
		// design §2.6: each candidate's implementation runs against the
		// other candidates' tests.
		spec["mode"] = registry.DecideModeCrossTest
		spec["tests"] = d.EffectiveTests()
		run.Prompt = "Decide among the attempts' candidates by cross-testing: each implementation against the others' tests."
	}
	return run, spec, nil
}

// decideChildren maps branch id to the child task that ran it, for this
// fan-out's attempt only.
func (e *Executor) decideChildren(ctx context.Context, task *persistence.Task, base *ParallelBaseState) (map[string]*persistence.Task, error) {
	all, err := e.taskRepo.GetChildren(ctx, task.ID)
	if err != nil {
		return nil, fmt.Errorf("decide: list the attempts: %w", err)
	}
	out := map[string]*persistence.Task{}
	for _, c := range filterParallelChildren(all, base.StepID, base.Attempt) {
		if b := payloadBranchID(c.Payload); b != "" && c.Status == persistence.TaskStatusCompleted {
			out[b] = c
		}
	}
	return out, nil
}

// verifierPrompt builds the verifier's prompt: the workflow's own prompt (or
// a fixed rubric), then each candidate wrapped as untrusted.
func (e *Executor) verifierPrompt(ctx context.Context, own, candidate string, base *ParallelBaseState, children map[string]*persistence.Task) string {
	var b strings.Builder
	if own != "" {
		b.WriteString(own)
	} else {
		b.WriteString("Several attempts produced a candidate for the same task. Choose the one most likely correct. ")
		b.WriteString("Output JSON {\"winner\": \"<branch id>\", \"reasons\": [\"...\"]} naming exactly one branch.")
	}
	for i, br := range base.BranchIDs {
		child, ok := children[br]
		if !ok {
			continue
		}
		body := e.childOutputText(ctx, child, candidate)
		fmt.Fprintf(&b, "\n\n%s", untrusted.WrapLabeled(fmt.Sprintf("candidate %s (model %s)", br, base.Models[i]), body))
	}
	return b.String()
}

// decideCandidateTextMax bounds one candidate's text in the verifier prompt.
const decideCandidateTextMax = 64 * 1024

// childOutputText reads one child's candidate artifact from the store,
// bounded; "" when it has none.
func (e *Executor) childOutputText(ctx context.Context, child *persistence.Task, candidate string) string {
	_, src := e.childCandidate(ctx, child, candidate)
	if src == "" {
		return ""
	}
	path, done, err := e.localStoredFile(ctx, child.ProjectID, src)
	if err != nil {
		e.logger.Warn().Err(err).Str("task_id", child.ID).Msg("decide: a candidate's file could not be read")
		return ""
	}
	defer done()
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	b, _ := io.ReadAll(io.LimitReader(f, decideCandidateTextMax))
	return string(b)
}

// candidateGlob stages a candidate under the name the store keeps it as:
// every step output is saved as <stem>-<YYYYMMDD>-<4 hex><ext>
// (disambiguateArtifactName), so "*candidate.patch" matched nothing (design
// §2.2, corrected 2026-12-12; found by the #606 arm D bench pilot).
func candidateGlob(candidate string) string {
	stem, ext := splitArtifactStem(candidate)
	return stem + "*" + ext
}

// childCandidate finds a child's candidate among the artifacts of its
// latest completed execution: the one whose original name is the declared
// candidate. It returns that artifact's staged name (<child>-<stored name>)
// and its store path; both "" when the child wrote no candidate.
func (e *Executor) childCandidate(ctx context.Context, child *persistence.Task, candidate string) (staged, sourcePath string) {
	entries, _ := e.gatherChildArtifacts(ctx, []*persistence.Task{child}, candidateGlob(candidate))
	prefix := childShortID(child.ID) + "-"
	for _, en := range entries {
		if OriginalArtifactName(strings.TrimPrefix(en["name"], prefix)) == candidate {
			return en["name"], en["sourcePath"]
		}
	}
	return "", ""
}

// payloadBranchID reads the branch id the fan-out stamped on an attempt.
func payloadBranchID(payload json.RawMessage) string {
	var p struct {
		BranchID string `json:"branch_id"`
	}
	if json.Unmarshal(payload, &p) != nil {
		return ""
	}
	return p.BranchID
}

func mustDuration(s string) time.Duration {
	d, err := time.ParseDuration(s)
	if err != nil {
		panic(err)
	}
	return d
}

// recordDecideOutcome counts a decide step's result and its candidates from
// the decision.json it harvested (design §2.3). Best-effort: no record, no
// count.
func (e *Executor) recordDecideOutcome(ctx context.Context, task *persistence.Task, plan *executionPlan) {
	for _, out := range plan.stepOutputArtifacts {
		if OriginalArtifactName(out["name"]) != "decision.json" {
			continue
		}
		raw, err := e.readStoredFile(ctx, task.ProjectID, out["sourcePath"])
		if err != nil {
			return
		}
		var d decide.Decision
		if json.Unmarshal(raw, &d) != nil {
			return
		}
		e.metrics.RecordDecide(task.ProjectID, d.Result, candidateStatuses(d))
		return
	}
	// The container ended without a record (killed, crashed): counted, so a
	// decide step that never decided is visible.
	e.metrics.RecordDecide(task.ProjectID, "no_record", nil)
}

// candidateStatuses maps each candidate to its metric status.
func candidateStatuses(d decide.Decision) []string {
	out := make([]string, 0, len(d.Candidates))
	for _, c := range d.Candidates {
		switch {
		case c.NotRun:
			out = append(out, "not_run")
		case c.Tampered:
			out = append(out, "tampered")
		case !c.Applied:
			out = append(out, "not_applied")
		case c.Exit == "timeout":
			out = append(out, "timeout")
		case c.Passed:
			out = append(out, "passed")
		default:
			out = append(out, "failed")
		}
	}
	return out
}

// hasURLUserinfo reports whether v contains a URL with credentials
// (scheme://user[:pass]@host).
func hasURLUserinfo(v string) bool {
	for _, part := range strings.Split(v, ",") {
		if i := strings.Index(part, "://"); i >= 0 {
			rest := part[i+3:]
			if j := strings.IndexAny(rest, "/?#"); j >= 0 {
				rest = rest[:j]
			}
			if strings.Contains(rest, "@") {
				return true
			}
		}
	}
	return false
}
