package cli

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"vornik.io/vornik/internal/agentbench"
	"vornik.io/vornik/internal/decide"
)

// Benchmark design §12.54.2 (arm E, offline decider scoring): the labels
// each candidate gets, and where its base tree came from.
const (
	labelPass         = "pass"
	labelFail         = "fail"
	labelNotCompiled  = "not_compiled"
	labelNotApplied   = "not_applied"
	labelHarnessError = "harness_error"

	baseFromGit     = "git_archive"
	baseFromRebuild = "seed_rebuild"
	baseMissing     = "missing"
)

// deciderLabelFor is §12.54.2's closed map of the grader's outcomes. Anything
// not named (pipeline_failed, a future outcome) is a harness error: excluded
// and counted, never scored.
func deciderLabelFor(o agentbench.AcceptanceOutcome) string {
	switch o {
	case agentbench.AcceptancePassed:
		return labelPass
	case agentbench.AcceptanceFailed, agentbench.AcceptanceTimeout:
		return labelFail
	case agentbench.AcceptanceDoesNotCompile:
		return labelNotCompiled
	default:
		return labelHarnessError
	}
}

// candidateGrade is one candidate's label, with what it rests on.
type candidateGrade struct {
	Label      string                       `json:"label"`
	Outcome    agentbench.AcceptanceOutcome `json:"outcome,omitempty"`
	BaseSource string                       `json:"baseSource"`
	Detail     string                       `json:"detail,omitempty"`
}

// labelCandidate grades one candidate patch: the round's base tree, with the
// patch applied, through the same hidden-suite grader the measured runs used.
// The base is exported from the bench workspace by commit when it is still
// there (the workspace itself is never written); the harness replaces the
// workspace's history at every reset, so usually it is not, and the base is
// rebuilt by running that same reset for the task's repeat on a scratch
// repository (benchmark design §12.54.2, as built). The record says which.
func labelCandidate(ctx context.Context, g podmanGrader, spec agentbench.TaskSpec, repeat int, base, patchPath string) candidateGrade {
	suite, err := spec.AcceptanceDir()
	if err != nil || suite == "" || len(spec.Targets) != 1 {
		return candidateGrade{Label: labelHarnessError, BaseSource: baseMissing, Detail: fmt.Sprintf("task %q has no gradable suite or target", spec.ID)}
	}
	tmp, err := os.MkdirTemp("", "vornik-decider-label-")
	if err != nil {
		return candidateGrade{Label: labelHarnessError, Detail: err.Error()}
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	tree := filepath.Join(tmp, "tree")
	source := baseFromGit
	if err := exportRev(ctx, g.workspace, base, tree); err != nil {
		_ = os.RemoveAll(tree)
		source = baseFromRebuild
		if rerr := rebuildBase(ctx, spec, repeat, tree); rerr != nil {
			return candidateGrade{Label: labelHarnessError, BaseSource: baseMissing,
				Detail: fmt.Sprintf("base %s is gone (%v) and could not be rebuilt: %v", base, err, rerr)}
		}
	}
	apply := exec.CommandContext(ctx, "git", "apply", "--whitespace=nowarn", patchPath)
	apply.Dir = tree
	if out, err := apply.CombinedOutput(); err != nil {
		return candidateGrade{Label: labelNotApplied, BaseSource: source, Detail: strings.TrimSpace(string(out))}
	}
	res := g.gradeTree(ctx, spec, suite, tree, filepath.Join(tree, filepath.Clean(spec.Targets[0])))
	return candidateGrade{Label: deciderLabelFor(res.Outcome), Outcome: res.Outcome, BaseSource: source}
}

// rebuildBase writes into dir the tree the harness's workspace reset gives
// spec's repeat, by running that reset (gitWorkspace.Prepare) on a scratch
// repository: the same code, so the same tree, with no second copy of the
// reset's rules.
func rebuildBase(ctx context.Context, spec agentbench.TaskSpec, repeat int, dir string) error {
	scratch, err := os.MkdirTemp("", "vornik-decider-base-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(scratch) }()
	ws := filepath.Join(scratch, "workspace")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		return err
	}
	if _, err := (gitWorkspace{dir: ws}).Prepare(ctx, spec, repeat); err != nil {
		return fmt.Errorf("reset a scratch workspace for %s r%d: %w", spec.ID, repeat, err)
	}
	return exportHEAD(ctx, ws, dir)
}

// deciderLabelRecord is one line of labels.jsonl.
type deciderLabelRecord struct {
	TaskID         string `json:"taskId"`
	Repeat         int    `json:"repeat"`
	ParentTaskID   string `json:"parentTaskId"`
	Round          int    `json:"round"`
	Mode           string `json:"mode"`
	DecisionResult string `json:"decisionResult"`
	Winner         string `json:"winner,omitempty"`
	Branch         string `json:"branch"`
	Model          string `json:"model,omitempty"`
	// GraderImage and TaskSetSHA256 let a rerun be checked for identity
	// (§12.54.2).
	GraderImage   string `json:"graderImage"`
	TaskSetSHA256 string `json:"taskSetSha256"`
	candidateGrade
}

// labelProvenance is what every label line carries about how it was made.
type labelProvenance struct{ image, taskSetSHA256 string }

var (
	deciderLabelsTasks string
	deciderLabelsOut   string
	deciderLabelsCmd   = &cobra.Command{
		Use:   "decider-labels <journal-or-dir>...",
		Short: "Grade every candidate of an attempts arm with its task's hidden suite (arm E labels)",
		Long: `Benchmark design §12.54.2. For each task run in the journals, reads its
decision rounds from the bench database (VORNIK_BENCH_DSN), rebuilds each
round's base tree (from --workspace by commit, or, when the workspace's
reset has replaced that history, by running the same reset on a scratch
repository), applies each attempt's
candidate patch and grades it with the task's hidden suite (--tasks,
--acceptance-image), then writes one JSON line per candidate to --out.
Labels: pass, fail, not_compiled, not_applied, harness_error.`,
		Args: cobra.MinimumNArgs(1),
		RunE: runDeciderLabels,
	}
)

func init() {
	deciderLabelsCmd.Flags().StringVar(&deciderLabelsTasks, "tasks", "", "the task set the arm ran (its hidden suites grade the candidates)")
	deciderLabelsCmd.Flags().StringVar(&deciderLabelsOut, "out", "", "the labels file to write (JSON lines)")
	deciderLabelsCmd.Flags().StringVar(&benchAgentWorkspace, "workspace", "", "the bench workspace repository the arm ran in")
	deciderLabelsCmd.Flags().StringVar(&benchAgentAcceptanceImage, "acceptance-image", "", "the grader image the measured runs used")
	benchAgentCmd.AddCommand(deciderLabelsCmd)
}

func runDeciderLabels(cmd *cobra.Command, args []string) error {
	if deciderLabelsTasks == "" || deciderLabelsOut == "" || benchAgentWorkspace == "" || benchAgentAcceptanceImage == "" {
		return fmt.Errorf("--tasks, --out, --workspace and --acceptance-image are all required")
	}
	tasks, err := loadTaskSet(deciderLabelsTasks)
	if err != nil {
		return err
	}
	raw, err := os.ReadFile(deciderLabelsTasks)
	if err != nil {
		return err
	}
	prov := labelProvenance{image: benchAgentAcceptanceImage, taskSetSHA256: fmt.Sprintf("%x", sha256.Sum256(raw))}
	specs := map[string]agentbench.TaskSpec{}
	for _, t := range tasks {
		specs[t.ID] = t
	}
	files, err := journalFiles(args)
	if err != nil {
		return err
	}
	db, err := openBenchDB()
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	store := &agentbench.SQLTraceStore{DB: db, Dialect: agentbench.Postgres}
	g := podmanGrader{workspace: benchAgentWorkspace, image: benchAgentAcceptanceImage, memoryLimit: oneSlotMemoryLimit()}
	out, err := os.OpenFile(deciderLabelsOut, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("--out %s: %w (labels are evidence; it is never overwritten)", deciderLabelsOut, err)
	}
	defer func() { _ = out.Close() }()
	enc := json.NewEncoder(out)
	counts := map[string]int{}
	for _, f := range files {
		j, err := readJournalAnyPhase(f)
		if err != nil {
			return fmt.Errorf("%s: %w", filepath.Base(f), err)
		}
		for _, run := range j.TaskRuns {
			n, err := labelTaskRun(cmd.Context(), store, g, specs, prov, run, enc, counts)
			if err != nil {
				return fmt.Errorf("%s repeat %d: %w", run.TaskID, run.Repeat, err)
			}
			_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "%s r%d: %d candidate(s)\n", run.TaskID, run.Repeat, n)
		}
	}
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "labels: pass %d, fail %d, not_compiled %d, not_applied %d, harness_error %d; written to %s\n",
		counts[labelPass], counts[labelFail], counts[labelNotCompiled], counts[labelNotApplied], counts[labelHarnessError], deciderLabelsOut)
	return nil
}

func labelTaskRun(ctx context.Context, store *agentbench.SQLTraceStore, g podmanGrader, specs map[string]agentbench.TaskSpec,
	prov labelProvenance, run agentbench.TaskRun, enc *json.Encoder, counts map[string]int) (int, error) {
	spec, ok := specs[run.TaskID]
	if !ok {
		return 0, fmt.Errorf("task %q is not in --tasks", run.TaskID)
	}
	rounds, err := store.DeciderRounds(ctx, run.ExecutionIDs)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, r := range rounds {
		raw, err := os.ReadFile(r.DecisionPath)
		if err != nil {
			return n, fmt.Errorf("read %s: %w", r.DecisionPath, err)
		}
		var d decide.Decision
		if err := json.Unmarshal(raw, &d); err != nil {
			return n, fmt.Errorf("parse %s: %w", r.DecisionPath, err)
		}
		for _, c := range r.Candidates {
			grade := labelCandidate(ctx, g, spec, run.Repeat, d.BaseCommit, c.PatchPath)
			rec := deciderLabelRecord{TaskID: run.TaskID, Repeat: run.Repeat, ParentTaskID: r.ParentTaskID, Round: r.Round,
				Mode: d.Mode, DecisionResult: d.Result, Winner: d.Winner, Branch: c.Branch, Model: c.Model,
				GraderImage: prov.image, TaskSetSHA256: prov.taskSetSHA256, candidateGrade: grade}
			if err := enc.Encode(rec); err != nil {
				return n, err
			}
			counts[grade.Label]++
			n++
		}
	}
	return n, nil
}
