package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"vornik.io/vornik/internal/agentbench"
)

// stamp-models fills a journal's observed models from the bench ledger and
// recomputes its arm key. It exists for journals written while the stamp
// could not find an attempts arm's models (GitHub #606, arm D, 2026-12-13):
// their arm key stayed PARTIAL, so a resume re-ran them and the closing
// merge refused them. Nothing is re-scored: records, verdicts, task scores
// and harnessBuild are carried over unchanged. Like rescore, it writes a new
// file and never overwrites the original.

var benchAgentStampModelsOut string

var benchAgentStampModelsCmd = &cobra.Command{
	Use:   "stamp-models <journal>",
	Short: "Fill a journal's observed models from the bench ledger; scores unchanged",
	Long: "Fill a journal's observed models (manifest.arm.models) from the bench\n" +
		"ledger named by VORNIK_BENCH_DSN, and recompute its arm key.\n\n" +
		"For journals whose models the run could not stamp, which left the arm key\n" +
		"PARTIAL. Records, verdicts, task scores and harnessBuild are not changed:\n" +
		"the models are what the ledger recorded when the run happened. Writes the\n" +
		"result to --out; the original stays as it is.",
	Args: cobra.ExactArgs(1),
	RunE: runBenchAgentStampModels,
}

func init() {
	benchAgentCmd.AddCommand(benchAgentStampModelsCmd)
	benchAgentStampModelsCmd.Flags().StringVar(&benchAgentStampModelsOut, "out", "",
		"write the stamped journal here (required; must differ from the input)")
}

func runBenchAgentStampModels(cmd *cobra.Command, args []string) error {
	db, err := openBenchDB()
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	store := &agentbench.SQLTraceStore{DB: db, Dialect: agentbench.Postgres}
	return stampModelsFile(cmd.Context(), store, args[0], benchAgentStampModelsOut, cmd.OutOrStdout())
}

func stampModelsFile(ctx context.Context, store *agentbench.SQLTraceStore, in, out string, w interface{ Write([]byte) (int, error) }) error {
	if out == "" || out == in {
		return fmt.Errorf("--out is required and must differ from the input: the original journal stays as it is")
	}
	journal, err := loadJournal(in)
	if err != nil {
		return err
	}
	if len(journal.Manifest.Arm.Models) > 0 {
		return fmt.Errorf("%s already records models %v; nothing to stamp", in, journal.Manifest.Arm.Models)
	}
	stampObservedModels(ctx, store, &journal)
	if len(journal.Manifest.Arm.Models) == 0 {
		return fmt.Errorf("%s: the ledger holds no model rows for its %d execution(s) or their child tasks; nothing written",
			in, len(journal.Records))
	}
	blob, err := json.MarshalIndent(journal, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(out, append(blob, '\n'), 0o600); err != nil {
		return fmt.Errorf("write %s: %w", out, err)
	}
	_, _ = fmt.Fprintf(w, "stamped %s -> %s: models %v, arm key %s, partial %v\n",
		in, out, journal.Manifest.Arm.Models, journal.Manifest.ArmKey, journal.Manifest.ArmPartial)
	return nil
}
