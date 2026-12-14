package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"vornik.io/vornik/internal/agentbench"
	"vornik.io/vornik/internal/spawn"
)

// podmanGrader grades a task's produced package with its hidden acceptance
// suite (benchmark LLD §12.24). The workspace HEAD is exported to a throwaway
// directory, the suite is copied into the target package, and go test runs
// INSIDE the agent image with no network: the code under test is
// agent-written and never runs on the host.
type podmanGrader struct {
	workspace string
	image     string
	// memoryLimit bounds the grading container, with no swap (GitHub #460);
	// 0 is unbounded. benchGrader sets it from oneSlotMemoryLimit.
	memoryLimit int64
	// run is the seam for the podman call.
	run func(ctx context.Context, name string, args ...string) ([]byte, error)
}

var _ agentbench.AcceptanceGrader = podmanGrader{}

const (
	acceptanceTestTimeout  = "4m"            // go test's own bound: a hang is the code's
	acceptanceOuterTimeout = 5 * time.Minute // podman's bound: past it, a harness fault
	acceptanceOutputLimit  = 4096
	// feedbackOutputLimit bounds what a bare baseline's second try is shown
	// (GitHub #650); the journal keeps acceptanceOutputLimit.
	feedbackOutputLimit = 64 << 10
	// pytestTimeoutSeconds is the inner bound of a Python suite, enforced
	// by coreutils timeout (exit 124): the image has no pytest-timeout.
	pytestTimeoutSeconds = "240"
)

func execCombined(ctx context.Context, name string, args ...string) ([]byte, error) {
	return exec.CommandContext(ctx, name, args...).CombinedOutput()
}

func (g podmanGrader) Grade(ctx context.Context, spec agentbench.TaskSpec) agentbench.AcceptanceResult {
	suite, err := spec.AcceptanceDir()
	if err != nil || suite == "" || len(spec.Targets) != 1 {
		return acceptanceHarnessError(fmt.Errorf("task %q has no gradable suite or target: %v", spec.ID, err))
	}
	tmp, err := os.MkdirTemp("", "vornik-acceptance-")
	if err != nil {
		return acceptanceHarnessError(err)
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	tree := filepath.Join(tmp, "tree")
	if err := exportHEAD(ctx, g.workspace, tree); err != nil {
		return acceptanceHarnessError(err)
	}
	pkg := filepath.Join(tree, filepath.Clean(spec.Targets[0]))
	// GitHub #1001 (public agent benchmark design §8.2 item 1): read what
	// the agents produced before gradeTree removes the pipeline's tests and
	// copies the hidden suite in. Every outcome after the export carries it.
	produced, err := agentbench.HashProduced(pkg, agentbench.EvidenceCapBytes)
	if err != nil {
		return acceptanceHarnessError(fmt.Errorf("read the produced files: %w", err))
	}
	res := g.gradeTree(ctx, spec, suite, tree, pkg)
	res.Produced = &produced
	return res
}

// gradeTree grades the exported tree: the suite language, the pipeline's
// tests removed, the hidden suite copied in, the sandboxed run.
func (g podmanGrader) gradeTree(ctx context.Context, spec agentbench.TaskSpec, suite, tree, pkg string) agentbench.AcceptanceResult {
	suiteFiles, err := agentbench.SuiteFiles(suite)
	if err != nil {
		return acceptanceHarnessError(err)
	}
	lang, err := suiteLanguage(suiteFiles)
	if err != nil {
		return acceptanceHarnessError(fmt.Errorf("task %q: %w", spec.ID, err))
	}
	if lang == "python" {
		return g.gradePython(ctx, spec, tree, pkg, suiteFiles)
	}
	if goFiles, _ := filepath.Glob(filepath.Join(pkg, "*.go")); len(goFiles) == 0 {
		return agentbench.AcceptanceResult{Outcome: agentbench.AcceptanceDoesNotCompile,
			Output: fmt.Sprintf("the package %s is missing at the workspace HEAD", spec.Targets[0])}
	}
	if len(suiteFiles) == 0 {
		return acceptanceHarnessError(fmt.Errorf("acceptance suite %s has no .go files", suite))
	}
	if spec.Seed != "" {
		if err := removePipelineGoTests(pkg, suiteFiles); err != nil {
			return acceptanceHarnessError(err)
		}
	}
	for _, f := range suiteFiles {
		data, err := os.ReadFile(f)
		if err != nil {
			return acceptanceHarnessError(err)
		}
		if err := os.WriteFile(filepath.Join(pkg, filepath.Base(f)), data, 0o644); err != nil {
			return acceptanceHarnessError(err)
		}
	}
	runCtx, cancel := context.WithTimeout(ctx, acceptanceOuterTimeout)
	defer cancel()
	run := g.run
	if run == nil {
		run = execCombined
	}
	argv := append([]string{"run", "--rm", "--network=none", "--pull=never", "--userns=keep-id"},
		spawn.MemoryLimitFlags(g.memoryLimit)...)
	argv = append(argv, "--entrypoint", "go",
		"-v", tree+":/work:z", "-w", "/work/"+filepath.ToSlash(filepath.Clean(spec.Targets[0])),
		"-e", "GOFLAGS=-mod=mod", "-e", "GOPROXY=off", "-e", "GOWORK=off", "-e", "GOCACHE=/tmp/gocache",
		g.image, "test", "-count=1", "-timeout="+acceptanceTestTimeout,
		// Only the suite's tests run: the agent's own tests must compile, but
		// a failing one is not the independent grade.
		"-run=^TestAcceptance_", "./...")
	out, err := run(runCtx, "podman", argv...)
	res := classifyAcceptance(runCtx, string(out), err)
	res.FeedbackOutput = feedbackOutput(string(out), res.Outcome)
	return res
}

// feedbackOutput is what a bare baseline's second try may be shown: the
// untruncated output of a model failure, capped at feedbackOutputLimit.
func feedbackOutput(out string, outcome agentbench.AcceptanceOutcome) string {
	if outcome == agentbench.AcceptancePassed {
		return ""
	}
	if len(out) <= feedbackOutputLimit {
		return out
	}
	// Cut on a rune boundary, so the payload sent back stays valid UTF-8
	// (review-20261116-8777 F7).
	cut := feedbackOutputLimit
	for cut > 0 && !utf8.RuneStart(out[cut]) {
		cut--
	}
	return out[:cut] + "\n[truncated]"
}

// classifyAcceptance maps go test's result onto the §12.24 outcomes.
func classifyAcceptance(ctx context.Context, out string, err error) agentbench.AcceptanceResult {
	res := agentbench.AcceptanceResult{Output: truncateAcceptance(out)}
	var exitErr *exec.ExitError
	code := -1
	if errors.As(err, &exitErr) {
		code = exitErr.ExitCode()
	}
	switch {
	case err == nil:
		return agentbench.AcceptanceResult{Outcome: agentbench.AcceptancePassed}
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		res.Outcome = agentbench.AcceptanceError // the OUTER bound: a harness fault
	case strings.Contains(out, "panic: test timed out"):
		res.Outcome = agentbench.AcceptanceTimeout
	case strings.Contains(out, "[build failed]") || strings.Contains(out, "[setup failed]"):
		res.Outcome = agentbench.AcceptanceDoesNotCompile
	case code == 125 || code == 126 || code == 127 || strings.Contains(err.Error(), "exit status 125") || strings.HasPrefix(strings.TrimSpace(out), "Error:"):
		res.Outcome = agentbench.AcceptanceError // podman itself failed
	case strings.Contains(out, "--- FAIL"):
		res.Outcome = agentbench.AcceptanceFailed
	default:
		// No failing test in the output: not something the model can be
		// charged with.
		res.Outcome = agentbench.AcceptanceError
	}
	return res
}

func acceptanceHarnessError(err error) agentbench.AcceptanceResult {
	return agentbench.AcceptanceResult{Outcome: agentbench.AcceptanceError, Output: truncateAcceptance(err.Error())}
}

func truncateAcceptance(s string) string {
	if len(s) <= acceptanceOutputLimit {
		return s
	}
	return s[:acceptanceOutputLimit] + "\n[truncated]"
}

// exportHEAD writes the workspace's committed HEAD (never the working tree)
// into dir. git and tar are harmless on the host; only the tests run sandboxed.
func exportHEAD(ctx context.Context, workspace, dir string) error {
	return exportRev(ctx, workspace, "HEAD", dir)
}

// exportRev writes the tree of one revision of workspace into dir, through
// git archive, so the workspace itself is never touched.
func exportRev(ctx context.Context, workspace, rev, dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tar := dir + ".tar"
	if out, err := exec.CommandContext(ctx, "git", "-C", workspace, "archive", "--format=tar", "-o", tar, rev).CombinedOutput(); err != nil {
		return fmt.Errorf("git archive: %w: %s", err, out)
	}
	if out, err := exec.CommandContext(ctx, "tar", "-xf", tar, "-C", dir).CombinedOutput(); err != nil {
		return fmt.Errorf("tar: %w: %s", err, out)
	}
	return os.Remove(tar)
}

// acceptanceLine is the rollup's descriptive acceptance line (§12.24): the
// denominator is every repeat, "graded" excludes not_graded, and harness
// errors are never counted as model failures.
func acceptanceLine(j agentbench.Journal) string {
	total, graded, passed, harness := 0, 0, 0, 0
	byOutcome := map[agentbench.AcceptanceOutcome]int{}
	for _, run := range j.TaskRuns {
		if run.Acceptance == nil {
			continue
		}
		total++
		byOutcome[run.Acceptance.Outcome]++
		switch run.Acceptance.Outcome {
		case agentbench.AcceptanceNotGraded:
		case agentbench.AcceptanceError:
			harness++
		default:
			graded++
			if run.Acceptance.Outcome == agentbench.AcceptancePassed {
				passed++
			}
		}
	}
	if total == 0 {
		return "not graded (no acceptance suites or no --acceptance-image; descriptive only, §12.24)"
	}
	return fmt.Sprintf("graded %d of %d, passed %d (failed %d, timeout %d, does not compile %d, pipeline failed %d), harness errors %d (not graded); descriptive, n=%d",
		graded, total, passed, byOutcome[agentbench.AcceptanceFailed], byOutcome[agentbench.AcceptanceTimeout],
		byOutcome[agentbench.AcceptanceDoesNotCompile], byOutcome[agentbench.AcceptancePipelineFailed], harness, graded)
}

// acceptancePassRateMetric is the hidden-test pass rate, the figure a model
// comparison most needs (GitHub #1000): passed over graded task runs, harness
// errors and not-graded runs excluded, as acceptanceLine counts them.
const acceptancePassRateMetric = "acceptance_pass_rate"

// acceptancePassRate returns passed/graded and whether any run was graded.
func acceptancePassRate(j agentbench.Journal) (float64, bool) {
	graded, passed := 0, 0
	for _, run := range j.TaskRuns {
		if run.Acceptance == nil {
			continue
		}
		switch run.Acceptance.Outcome {
		case agentbench.AcceptanceNotGraded, agentbench.AcceptanceError:
		default:
			graded++
			if run.Acceptance.Outcome == agentbench.AcceptancePassed {
				passed++
			}
		}
	}
	if graded == 0 {
		return 0, false
	}
	return float64(passed) / float64(graded), true
}

// compareMetricDelta is rollupMetricDelta plus the metrics read from the
// journals themselves rather than their rollups.
func compareMetricDelta(metric string, a, b agentbench.Journal, ra, rb agentbench.Rollup) (float64, string, error) {
	if metric == acceptancePassRateMetric {
		av, aok := acceptancePassRate(a)
		bv, bok := acceptancePassRate(b)
		if !aok || !bok {
			return 0, "", fmt.Errorf("acceptance pass rate is not defined in both journals: an arm graded no task (no suites or no --acceptance-image)")
		}
		return bv - av, "acceptance pass rate", nil
	}
	return rollupMetricDelta(metric, ra, rb)
}

// callFailuresLine is the rollup's and compare's line on failed model calls
// (GitHub #996, agent-quality benchmark design §12.46.6): how many task runs
// hit upstream errors, the counts by code, and the other call errors; or
// that the record was not examined, which is not the same as none.
func callFailuresLine(j agentbench.Journal) string {
	if !j.Manifest.CallFailuresExamined {
		return "not examined (the bench daemon has no failed-call record)"
	}
	upstream, other := map[string]int{}, map[string]int{}
	hit := 0
	for _, run := range j.TaskRuns {
		if len(run.UpstreamErrors) > 0 {
			hit++
		}
		for c, n := range run.UpstreamErrors {
			upstream[c] += n
		}
		for c, n := range run.OtherCallErrors {
			other[c] += n
		}
	}
	if hit == 0 && len(other) == 0 {
		return fmt.Sprintf("none in %d task runs", len(j.TaskRuns))
	}
	line := fmt.Sprintf("%d of %d task runs hit upstream errors", hit, len(j.TaskRuns))
	if len(upstream) > 0 {
		line += " (" + codeCounts(upstream) + ")"
	}
	if len(other) > 0 {
		line += "; other call errors: " + codeCounts(other)
	}
	return line
}

// codeCounts renders code counts sorted by code: "A 2, B 1".
func codeCounts(m map[string]int) string {
	codes := make([]string, 0, len(m))
	for c := range m {
		codes = append(codes, c)
	}
	sort.Strings(codes)
	parts := make([]string, 0, len(codes))
	for _, c := range codes {
		parts = append(parts, fmt.Sprintf("%s %d", c, m[c]))
	}
	return strings.Join(parts, ", ")
}
