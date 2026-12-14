package cli

// GitHub #1062 E (agent-quality benchmark design, amendment 2026-12-10
// #1062 E): `bench agent learn` drives the bench daemon's instinct worker
// every N completed warm-up runs. The reproduce script calls it after each
// warm-up task batch; the command decides from the journals and learn.json,
// so a restarted script neither skips a tick nor repeats more than one.

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"

	"vornik.io/vornik/internal/agentbench"
)

var (
	benchLearnRunDir   string
	benchLearnEvery    int
	benchAgentLearnCmd = &cobra.Command{
		Use:   "learn",
		Short: "Tick the bench daemon's instinct worker every N completed warm-up runs",
		Long: `Counts the completed warm-up runs in --run-dir's journals and, when --every
more have completed since the last tick, asks the bench daemon for one
instinct tick (POST /api/v1/admin/bench/instinct-tick). --every must equal
the daemon's bench.learning.instinct_every. Journals an intent before the
call and the result after in <run-dir>/learn.json; an intent left without a
result by a crash is ticked again at its run count. Stops at the freeze.
Needs VORNIK_API_URL (the bench daemon) and VORNIK_API_KEY (its admin key).`,
		Args: cobra.NoArgs,
		RunE: runBenchAgentLearn,
	}
)

func init() {
	benchAgentLearnCmd.Flags().StringVar(&benchLearnRunDir, "run-dir", "", "the arm's warm-up run directory (journals, learn.json)")
	benchAgentLearnCmd.Flags().IntVar(&benchLearnEvery, "every", 0, "completed warm-up runs per tick; must equal bench.learning.instinct_every")
	benchAgentCmd.AddCommand(benchAgentLearnCmd)
}

func runBenchAgentLearn(cmd *cobra.Command, _ []string) error {
	if benchLearnRunDir == "" || benchLearnEvery <= 0 {
		return fmt.Errorf("--run-dir and a positive --every are required")
	}
	ap := &autopilot{c: ClientFromEnv()}
	var st struct {
		InstinctEvery int  `json:"instinct_every"`
		Frozen        bool `json:"frozen"`
	}
	if err := ap.call(http.MethodGet, "/api/v1/admin/bench/learned-state", nil, &st); err != nil {
		return fmt.Errorf("read the learned state: %w", err)
	}
	if st.InstinctEvery != benchLearnEvery {
		return fmt.Errorf("--every %d, but the daemon's bench.learning.instinct_every is %d: the script and the daemon must agree", benchLearnEvery, st.InstinctEvery)
	}
	path := filepath.Join(benchLearnRunDir, "learn.json")
	state, err := readLearnState(path)
	if err != nil {
		return err
	}
	runs, err := completedWarmupRuns(benchLearnRunDir)
	if err != nil {
		return err
	}
	due, at, resume := agentbench.LearnDue(runs, state, benchLearnEvery)
	if !due {
		_, _ = fmt.Fprintf(cmd.OutOrStdout(), "learn: %d warm-up runs, no tick due\n", runs)
		return nil
	}
	if !resume {
		state.Events = append(state.Events, agentbench.LearnEvent{At: time.Now().UTC(), Step: agentbench.LearnStepIntent, Runs: at})
		if err := writeLearnState(path, state); err != nil {
			return err
		}
	}
	var rep struct {
		Ran             bool  `json:"ran"`
		OutcomesScanned int   `json:"outcomes_scanned"`
		WindowCapped    bool  `json:"window_capped"`
		Applied         int   `json:"applied"`
		EvidenceAdded   int   `json:"evidence_added"`
		Distilled       int   `json:"distilled"`
		DurationMS      int64 `json:"duration_ms"`
	}
	if err := ap.call(http.MethodPost, "/api/v1/admin/bench/instinct-tick", nil, &rep); err != nil {
		var apiErr *APIError
		if errors.As(err, &apiErr) && apiErr.Code == "LEARNING_FROZEN" {
			state.Events = append(state.Events, agentbench.LearnEvent{At: time.Now().UTC(), Step: agentbench.LearnStepStop, Runs: at, Detail: "learning frozen"})
			if werr := writeLearnState(path, state); werr != nil {
				return werr
			}
			_, _ = fmt.Fprintln(cmd.OutOrStdout(), "learn: learning is frozen; no more ticks")
			return nil
		}
		return fmt.Errorf("instinct tick at %d warm-up runs: %w (the intent stays in learn.json; the next call ticks it again)", at, err)
	}
	state.Events = append(state.Events, agentbench.LearnEvent{At: time.Now().UTC(), Step: agentbench.LearnStepTick, Runs: at,
		Ran: rep.Ran, Outcomes: rep.OutcomesScanned, Capped: rep.WindowCapped, Applied: rep.Applied,
		Evidence: rep.EvidenceAdded, Distilled: rep.Distilled, DurationMS: rep.DurationMS})
	if err := writeLearnState(path, state); err != nil {
		return err
	}
	ticks, distilled, capped, secs := agentbench.LearnTotals(state)
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "learn: tick at %d warm-up runs: %d outcomes, %d applied, %d evidence, %d distilled, %d ms%s; totals: %d ticks, %d distilled, %d capped, driven_tick_seconds_total %.1f\n",
		at, rep.OutcomesScanned, rep.Applied, rep.EvidenceAdded, rep.Distilled, rep.DurationMS, map[bool]string{true: ", WINDOW CAPPED", false: ""}[rep.WindowCapped],
		ticks, distilled, capped, secs)
	return nil
}

// completedWarmupRuns counts the task runs in the run directory's journals.
func completedWarmupRuns(dir string) (int, error) {
	files, err := journalFiles([]string{dir})
	if err != nil {
		return 0, err
	}
	n := 0
	for _, f := range files {
		if filepath.Base(f) == "learn.json" || filepath.Base(f) == "autopilot.json" {
			continue
		}
		j, err := readJournalAnyPhase(f)
		if err != nil {
			return 0, fmt.Errorf("%s: %w", filepath.Base(f), err)
		}
		if j.Manifest.Phase != agentbench.PhaseWarmup {
			continue // a measured journal left in the directory is not a warm-up run (review b77b)
		}
		n += len(j.TaskRuns)
	}
	return n, nil
}

func readLearnState(path string) (agentbench.LearnState, error) {
	var st agentbench.LearnState
	b, err := os.ReadFile(filepath.Clean(path))
	if errors.Is(err, os.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	if err := json.Unmarshal(b, &st); err != nil {
		return st, fmt.Errorf("parse %s: %w", path, err)
	}
	return st, nil
}

// writeLearnState writes learn.json through a temporary file, so a crash
// leaves the old file or the new one, never half of one.
func writeLearnState(path string, st agentbench.LearnState) error {
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
