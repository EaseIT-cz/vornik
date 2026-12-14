package cli

// GitHub #1062 D (agent-quality benchmark design, amendment 2026-12-09
// #1062 D): each run records what learning did; pilot-check stops a
// learning arm whose learning does not act; stamp-learning fills those
// counts into existing journals (copies), so a finished study can be
// replayed; compare refuses a learning claim for an arm that never acted.

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/spf13/cobra"

	"vornik.io/vornik/internal/agentbench"
)

var (
	benchPilotPreReg   string
	benchPilotArm      string
	benchStampOutDir   string
	benchAgentPilotCmd = &cobra.Command{
		Use:   "pilot-check <journal-or-dir>...",
		Short: "Judge a learning arm's pilot against the pre-registered learning floor",
		Long: `Reads the arm's measured journals in name order (warm-up journals skipped)
and judges the first learningGate.pilotRuns runs whose learning acts were
examined. An unexamined run is skipped, never read as zero.

Exit codes (a study driver branches on these, never on the text):
  0  not yet: fewer examined runs than the pilot needs
  1  usage error
  2  journal read error
  3  below the floor: stop the arm
  4  not examined: more runs skipped than the pilot size; stop the arm
  5  passed: stop running the check`,
		Args: cobra.MinimumNArgs(1),
		RunE: runBenchAgentPilotCheck,
	}
	benchAgentStampLearningCmd = &cobra.Command{
		Use:   "stamp-learning <journal-or-dir>...",
		Short: "Write copies of journals with each run's learning acts read from VORNIK_BENCH_DSN",
		Long: `Reads each journal, counts what learning did in each task run's executions
from the bench database (VORNIK_BENCH_DSN), and writes the stamped copy to
--out under the same file name. The originals are evidence and are never
rewritten.`,
		Args: cobra.MinimumNArgs(1),
		RunE: runBenchAgentStampLearning,
	}
)

func init() {
	benchAgentPilotCmd.Flags().StringVar(&benchPilotPreReg, "preregistration", "", "the study's pre-registration (with a learningGate)")
	benchAgentPilotCmd.Flags().StringVar(&benchPilotArm, "arm", "", "the learning arm to judge")
	benchAgentStampLearningCmd.Flags().StringVar(&benchStampOutDir, "out", "", "directory for the stamped copies")
	benchAgentCmd.AddCommand(benchAgentPilotCmd, benchAgentStampLearningCmd)
}

// stampLearningActs fills each task run's learning acts from the ledger. A
// failed read clears every run's counts and marks the journal not examined,
// as stampCallFailures does; unknown surfaces are named on w.
func stampLearningActs(ctx context.Context, store *agentbench.SQLTraceStore, journal *agentbench.Journal, w io.Writer) {
	unknownAll := map[string]bool{}
	for i := range journal.TaskRuns {
		acts, unknown, err := store.LearningActs(ctx, journal.TaskRuns[i].ExecutionIDs)
		if err != nil {
			for j := range journal.TaskRuns {
				journal.TaskRuns[j].LearningActs, journal.TaskRuns[j].LearningActsExamined = nil, false
			}
			journal.Manifest.LearningActsExamined = false
			_, _ = fmt.Fprintf(w, "WARNING: learning acts not examined: %v\n", err)
			return
		}
		journal.TaskRuns[i].LearningActs = acts
		journal.TaskRuns[i].LearningActsExamined = true
		for _, u := range unknown {
			unknownAll[u] = true
		}
	}
	journal.Manifest.LearningActsExamined = true
	if len(unknownAll) > 0 {
		names := make([]string, 0, len(unknownAll))
		for u := range unknownAll {
			names = append(names, u)
		}
		sort.Strings(names)
		_, _ = fmt.Fprintf(w, "NOTE: instinct application surfaces not counted as learning acts (not in the allowlist): %s\n",
			strings.Join(names, ", "))
	}
}

// journalFiles expands each path (a journal or a directory of them) into
// journal files in name order, skipping set-aside batches.
func journalFiles(paths []string) ([]string, error) {
	var out []string
	for _, p := range paths {
		st, err := os.Stat(filepath.Clean(p))
		if err != nil {
			return nil, err
		}
		if !st.IsDir() {
			out = append(out, p)
			continue
		}
		files, err := filepath.Glob(filepath.Join(p, "*.json"))
		if err != nil {
			return nil, err
		}
		sort.Strings(files)
		for _, f := range files {
			base := filepath.Base(f)
			if strings.HasSuffix(base, "-tasks.json") || strings.HasSuffix(base, ".wrong-model.json") || strings.HasSuffix(base, ".upstream.json") {
				continue
			}
			out = append(out, f)
		}
	}
	return out, nil
}

// measuredPilotRuns reads the arm's measured runs, in order.
func measuredPilotRuns(paths []string) ([]agentbench.PilotRun, error) {
	files, err := journalFiles(paths)
	if err != nil {
		return nil, err
	}
	var runs []agentbench.PilotRun
	for _, f := range files {
		j, err := readJournalAnyPhase(f)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", filepath.Base(f), err)
		}
		if j.Manifest.Phase == agentbench.PhaseWarmup {
			continue
		}
		for _, r := range j.TaskRuns {
			runs = append(runs, agentbench.PilotRun{Examined: r.LearningActsExamined, Acts: r.LearningActs})
		}
	}
	return runs, nil
}

func runBenchAgentPilotCheck(cmd *cobra.Command, args []string) error {
	if benchPilotPreReg == "" || benchPilotArm == "" {
		return &exitCodeError{agentbench.PilotUsage, "--preregistration and --arm are required"}
	}
	preReg, err := loadPreRegistration(benchPilotPreReg)
	if err != nil {
		return &exitCodeError{agentbench.PilotUsage, err.Error()}
	}
	if err := preReg.Validate(); err != nil {
		return &exitCodeError{agentbench.PilotUsage, err.Error()}
	}
	g := preReg.LearningGate
	if g == nil || !containsString(g.Arms, benchPilotArm) {
		return &exitCodeError{agentbench.PilotUsage, fmt.Sprintf("arm %q has no learning gate in this pre-registration", benchPilotArm)}
	}
	runs, err := measuredPilotRuns(args)
	if err != nil {
		return &exitCodeError{agentbench.PilotReadError, err.Error()}
	}
	res := agentbench.PilotVerdict(*g, runs)
	_, _ = fmt.Fprintln(cmd.OutOrStdout(), res.Summary)
	if res.Code == agentbench.PilotNotYet {
		return nil
	}
	return &exitCodeError{res.Code, res.Summary}
}

func runBenchAgentStampLearning(cmd *cobra.Command, args []string) error {
	if strings.TrimSpace(benchStampOutDir) == "" {
		return fmt.Errorf("--out is required: journals are evidence and are never rewritten in place")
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
	if err := os.MkdirAll(benchStampOutDir, 0o700); err != nil {
		return err
	}
	for _, f := range files {
		out := filepath.Join(benchStampOutDir, filepath.Base(f))
		if filepath.Clean(out) == filepath.Clean(f) {
			return fmt.Errorf("--out would overwrite %s", f)
		}
		j, err := readJournalAnyPhase(f)
		if err != nil {
			return fmt.Errorf("%s: %w", filepath.Base(f), err)
		}
		stampLearningActs(cmd.Context(), store, &j, cmd.ErrOrStderr())
		if err := writeAgentBenchArtifact(out, j); err != nil {
			return err
		}
	}
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "stamped %d journal(s) into %s\n", len(files), benchStampOutDir)
	return nil
}

// learningClaimRefusal is compare's check (design item 4): for a gated arm,
// a learning claim is refused when any measured run was not examined or the
// acted share is below the floor. Empty when the claim may stand.
func learningClaimRefusal(j agentbench.Journal) string {
	g := j.Manifest.PreRegistration.LearningGate
	arm := j.Manifest.Arm.Name
	if g == nil || !containsString(g.Arms, arm) || j.Manifest.Phase == agentbench.PhaseWarmup {
		return ""
	}
	acted, unexamined := 0, 0
	for _, r := range j.TaskRuns {
		switch {
		case !r.LearningActsExamined:
			unexamined++
		case agentbench.RunActed(r.LearningActs):
			acted++
		}
	}
	if unexamined > 0 {
		return fmt.Sprintf("%s: learning activity not examined for %d runs; no learning claim", arm, unexamined)
	}
	if len(j.TaskRuns) == 0 {
		return ""
	}
	share := float64(acted) / float64(len(j.TaskRuns))
	if share < g.MinActedShare-1e-9 {
		return fmt.Sprintf("%s: learning did not act: acted share %.2f, pre-registered floor %.2f; no learning claim", arm, share, g.MinActedShare)
	}
	return ""
}

// readJournalAnyPhase reads a journal of any phase. loadJournal refuses a
// warm-up journal because it is never scored; the pilot skips one and the
// stamp records one, neither scores it.
func readJournalAnyPhase(path string) (agentbench.Journal, error) {
	f, err := os.Open(filepath.Clean(path))
	if err != nil {
		return agentbench.Journal{}, fmt.Errorf("open journal: %w", err)
	}
	defer func() { _ = f.Close() }()
	return agentbench.ReadJournal(f)
}

func containsString(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
