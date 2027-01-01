package cli

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/trading"
	"vornik.io/vornik/internal/trading/backtest"
)

// GitHub #599. The history file comes from broker-ta's history module
// (python -m vornik_broker_ta.history); this command only reads it.
// Design: https://docs.vornik.io

var tradingCmd = &cobra.Command{
	Use:   "trading",
	Short: "Trading measurement tools",
}

var tradingBacktestCmd = &cobra.Command{
	Use:   "backtest",
	Short: "Replay the v2.1 rules over a history file and write the gauntlet report",
	Long: "Replay the ibkr-trader v2.1 entry rules over a daily history file written by\n" +
		"broker-ta's history module, under each exit and gate variant at 1x and 2x\n" +
		"costs, and write a Markdown report: R statistics, walk-forward by year, a\n" +
		"bootstrap, regime splits and a ±10% parameter jitter. Offline: no daemon,\n" +
		"database or broker is contacted.",
	Args: cobra.NoArgs,
	RunE: runTradingBacktest,
}

// GitHub #1158 (design, Amendment 2026-12-17).
var tradingRecoveryCmd = &cobra.Command{
	Use:   "recovery-test",
	Short: "Choose a recovery entry gate on one history and judge it on another",
	Long: "Choose the best of eight recovery entry settings on the tuning history, then\n" +
		"judge only that setting, the live rule and a same-day exit on the holdout by\n" +
		"a pass/fail rule fixed in the backtest design. Offline: no daemon, database\n" +
		"or broker is contacted, and no live setting changes.",
	Args: cobra.NoArgs,
	RunE: runTradingRecovery,
}

var tradingStrategiesCmd = &cobra.Command{
	Use:   "strategies",
	Short: "Print the strategy catalogue: what was tested and where it stands",
	Long: "Print every trading strategy that was tested, rejected ones included, with\n" +
		"its stage, its rule, its evidence and the config key that turns it on.\n" +
		"Offline: no daemon, database or broker is contacted.",
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		w := cmd.OutOrStdout()
		for _, s := range trading.Catalogue {
			if _, err := fmt.Fprintf(w, "%s  [%s, %s]\n  rule:     %s\n  evidence: %s\n  switch:   %s\n", s.ID, s.Kind, s.Stage, s.Rule, s.Evidence, s.Switch); err != nil {
				return err
			}
		}
		return nil
	},
}

var tradingAccountCmd = &cobra.Command{
	Use:   "account-replay",
	Short: "Replay the trader and the baseline sleeves on one account and write the report",
	Long: "Replay the swing trader and the hold-and-refresh baseline on one paper account,\n" +
		"with the policy, limits and baseline settings read from the live project files.\n" +
		"The trader runs twice: pausing on the account's net realised P&L (live) and on\n" +
		"its own (#1167). Writes a Markdown report. Offline: no daemon, database or\n" +
		"broker is contacted.",
	Args: cobra.NoArgs,
	RunE: runTradingAccount,
}

// GitHub #1694 (design, Amendment 2026-12-30).
var tradingLoosenCmd = &cobra.Command{
	Use:   "loosen-test",
	Short: "Judge more bullish trader settings against the live rule",
	Long: "Replay the live trader rule, read from the project file, and a fixed list of\n" +
		"looser settings on a short window, a recent and an early history, and judge each\n" +
		"by the pass rule in the backtest design. Offline: no daemon, database or broker\n" +
		"is contacted, and no live setting changes.",
	Args: cobra.NoArgs,
	RunE: runTradingLoosen,
}

func init() {
	l := tradingLoosenCmd.Flags()
	l.String("configs", "", "configs directory holding projects/ (the daemon's live tree) (required)")
	l.String("trader", "ibkr-trader", "the swing trader's project id")
	l.String("recent", "", "recent history JSONL from python -m vornik_broker_ta.history (required)")
	l.String("early", "", "early history JSONL (required)")
	l.String("window-from", "", "first day of the short window, YYYY-MM-DD (required)")
	l.String("out", "", "Markdown report to write (required)")
	for _, name := range []string{"configs", "recent", "early", "window-from", "out"} {
		_ = tradingLoosenCmd.MarkFlagRequired(name)
	}
	tradingCmd.AddCommand(tradingLoosenCmd)
	tradingCmd.AddCommand(tradingStrategiesCmd)
	a := tradingAccountCmd.Flags()
	a.String("configs", "", "configs directory holding projects/ (the daemon's live tree, e.g. ~/.config/vornik/configs) (required)")
	a.String("trader", "ibkr-trader", "the swing trader's project id")
	a.String("baseline", "ibkr-baseline", "the hold-and-refresh project's id")
	a.String("history", "", "trader history JSONL from python -m vornik_broker_ta.history, built for exactly the sleeve's symbols (required)")
	a.String("baseline-history", "", "baseline history JSONL from python -m vornik_broker_ta.baseline_history (required)")
	a.String("out", "", "Markdown report to write (required)")
	for _, name := range []string{"configs", "history", "baseline-history", "out"} {
		_ = tradingAccountCmd.MarkFlagRequired(name)
	}
	tradingCmd.AddCommand(tradingAccountCmd)
	f := tradingBacktestCmd.Flags()
	f.String("history", "", "history JSONL file from python -m vornik_broker_ta.history (required)")
	f.String("out", "", "Markdown report to write (required)")
	f.Int("bootstrap", 10000, "bootstrap resamples")
	f.Int64("seed", 1, "bootstrap seed")
	f.Bool("skip-jitter", false, "skip the ±10% parameter jitter (it reruns the history ~16 times)")
	_ = tradingBacktestCmd.MarkFlagRequired("history")
	_ = tradingBacktestCmd.MarkFlagRequired("out")
	tradingCmd.AddCommand(tradingBacktestCmd)
	r := tradingRecoveryCmd.Flags()
	r.String("tune", "", "history JSONL file the setting is chosen on (required)")
	r.String("holdout", "", "history JSONL file the chosen setting is judged on (required)")
	r.String("out", "", "Markdown report to write (required)")
	r.Int("bootstrap", 10000, "bootstrap resamples")
	r.Int64("seed", 1, "bootstrap seed")
	for _, name := range []string{"tune", "holdout", "out"} {
		_ = tradingRecoveryCmd.MarkFlagRequired(name)
	}
	tradingCmd.AddCommand(tradingRecoveryCmd)
	rootCmd.AddCommand(tradingCmd)
}

func runTradingBacktest(cmd *cobra.Command, _ []string) error {
	f := cmd.Flags()
	histPath, _ := f.GetString("history")
	outPath, _ := f.GetString("out")
	n, _ := f.GetInt("bootstrap")
	seed, _ := f.GetInt64("seed")
	skip, _ := f.GetBool("skip-jitter")
	h, _, err := loadHistory(histPath)
	if err != nil {
		return err
	}
	out, err := os.Create(outPath) //nolint:gosec // an operator-named local file
	if err != nil {
		return err
	}
	if err := backtest.Report(out, h, backtest.Options{Bootstrap: n, Seed: seed, SkipJitter: skip}); err != nil {
		_ = out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "wrote %s (%d sessions)\n", outPath, len(h.Sessions))
	return nil
}

// loadHistory reads a history file and returns it with the file's SHA-256.
func loadHistory(path string) (*backtest.History, string, error) {
	raw, err := os.ReadFile(path) //nolint:gosec // an operator-named local file
	if err != nil {
		return nil, "", err
	}
	h, err := backtest.Load(bytes.NewReader(raw))
	if err != nil {
		return nil, "", fmt.Errorf("%s: %w", path, err)
	}
	sum := sha256.Sum256(raw)
	return h, hex.EncodeToString(sum[:]), nil
}

func runTradingRecovery(cmd *cobra.Command, _ []string) error {
	f := cmd.Flags()
	tunePath, _ := f.GetString("tune")
	holdoutPath, _ := f.GetString("holdout")
	outPath, _ := f.GetString("out")
	n, _ := f.GetInt("bootstrap")
	seed, _ := f.GetInt64("seed")
	if n < 1 {
		return fmt.Errorf("--bootstrap must be at least 1, got %d", n)
	}
	tune, tuneSHA, err := loadHistory(tunePath)
	if err != nil {
		return err
	}
	holdout, holdoutSHA, err := loadHistory(holdoutPath)
	if err != nil {
		return err
	}
	if tuneSHA == holdoutSHA {
		return fmt.Errorf("--tune and --holdout are the same data")
	}
	var b bytes.Buffer
	if err := backtest.RecoveryReport(&b, tune, holdout, backtest.RecoveryOptions{Bootstrap: n, Seed: seed, TuneSHA: tuneSHA, HoldoutSHA: holdoutSHA}); err != nil {
		return err
	}
	if err := os.WriteFile(outPath, b.Bytes(), 0o600); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "wrote %s\n", outPath)
	return nil
}

func runTradingLoosen(cmd *cobra.Command, _ []string) error {
	f := cmd.Flags()
	configs, _ := f.GetString("configs")
	id, _ := f.GetString("trader")
	recentPath, _ := f.GetString("recent")
	earlyPath, _ := f.GetString("early")
	from, _ := f.GetString("window-from")
	outPath, _ := f.GetString("out")
	projects, err := registry.LoadProjects(configs)
	if err != nil {
		return err
	}
	p := projects[id]
	if p == nil {
		return fmt.Errorf("project %q is not in %s/projects, or the loader rejected its file", id, configs)
	}
	recent, recentSHA, err := loadHistory(recentPath)
	if err != nil {
		return err
	}
	early, earlySHA, err := loadHistory(earlyPath)
	if err != nil {
		return err
	}
	var buf bytes.Buffer
	if err := backtest.LoosenReport(&buf, backtest.LoosenInput{
		Policy: p.Trading.EnginePolicy(), Caps: p.Trading.EngineCaps(), Sleeve: p.Trading.EntryPolicy.AllowedSymbols,
		Recent: recent, Early: early, RecentSHA: recentSHA, EarlySHA: earlySHA, WindowFrom: from,
	}); err != nil {
		return err
	}
	if err := os.WriteFile(outPath, buf.Bytes(), 0o600); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "wrote %s\n", outPath)
	return nil
}

func runTradingAccount(cmd *cobra.Command, _ []string) error {
	f := cmd.Flags()
	configs, _ := f.GetString("configs")
	traderID, _ := f.GetString("trader")
	baselineID, _ := f.GetString("baseline")
	histPath, _ := f.GetString("history")
	basePath, _ := f.GetString("baseline-history")
	outPath, _ := f.GetString("out")
	// The loader applies the sleeve rules that span projects and skips a
	// file it rejects, so a missing id is refused here by name.
	projects, err := registry.LoadProjects(configs)
	if err != nil {
		return err
	}
	trader, baseline := projects[traderID], projects[baselineID]
	for id, p := range map[string]*registry.Project{traderID: trader, baselineID: baseline} {
		if p == nil {
			return fmt.Errorf("project %q is not in %s/projects, or the loader rejected its file", id, configs)
		}
	}
	th, tsha, err := loadHistory(histPath)
	if err != nil {
		return err
	}
	raw, err := os.ReadFile(basePath) //nolint:gosec // an operator-named local file
	if err != nil {
		return err
	}
	bh, err := backtest.LoadBaseline(bytes.NewReader(raw))
	if err != nil {
		return fmt.Errorf("%s: %w", basePath, err)
	}
	bsum := sha256.Sum256(raw)
	in := backtest.AccountInput{
		TraderID: traderID, BaselineID: baselineID,
		TraderPolicy: trader.Trading.EnginePolicy(), TraderCaps: trader.Trading.EngineCaps(),
		TraderSleeve: trader.Trading.EntryPolicy.AllowedSymbols,
		Baseline:     baseline.Trading.HoldRefresh, BaselinePauseUSD: baseline.Trading.EntryPolicy.DailyLossPauseUSD,
		TraderHistory: th, BaselineHistory: bh, TraderSHA: tsha, BaselineSHA: hex.EncodeToString(bsum[:]),
	}
	var buf bytes.Buffer
	if err := backtest.AccountReport(&buf, in); err != nil {
		return err
	}
	if err := os.WriteFile(outPath, buf.Bytes(), 0o600); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "wrote %s\n", outPath)
	return nil
}
