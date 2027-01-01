package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"text/tabwriter"
	"time"

	"github.com/rs/zerolog"
	"github.com/spf13/cobra"
	"vornik.io/vornik/internal/config"
	"vornik.io/vornik/internal/registry"
	"vornik.io/vornik/internal/retention"
)

// resolveConfigsDir picks the registry config dir using the same
// heuristics as the daemon's resolveRegistryConfigDir (and extends
// them for CLI paths that run without an explicit --config flag).
// Order:
//  1. $VORNIK_CONFIGS_DIR — explicit operator override.
//  2. configPath argument — {dir(configPath)}/configs, then dir(configPath).
//  3. $VORNIK_CONFIG env var — same derivation as (2).
//  4. Well-known operator paths: ~/.config/vornik/configs,
//     /etc/vornik/configs.
//  5. ./configs — last-resort "run from the repo root" form.
//
// Before this was extended, `vornikctl init swarm` + `vornikctl init
// project` would error out unless the operator happened to be in a
// directory with a configs/ subdir. Every other CLI command works
// from anywhere because it lets config.Load() do the discovery —
// init subcommands call this helper directly.
func resolveConfigsDir(configPath string) string {
	if env := os.Getenv("VORNIK_CONFIGS_DIR"); env != "" {
		if hasRegistryLayout(env) {
			return env
		}
	}
	candidates := []string{}
	addCandidatesFromConfigFile := func(path string) {
		if path == "" {
			return
		}
		base := filepath.Dir(path)
		candidates = append(candidates, filepath.Join(base, "configs"), base)
	}
	addCandidatesFromConfigFile(configPath)
	addCandidatesFromConfigFile(os.Getenv("VORNIK_CONFIG"))
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		candidates = append(candidates,
			filepath.Join(home, ".config", "vornik", "configs"),
		)
	}
	candidates = append(candidates,
		"/etc/vornik/configs",
		"configs",
	)
	for _, c := range candidates {
		if hasRegistryLayout(c) {
			return c
		}
	}
	return ""
}

func hasRegistryLayout(dir string) bool {
	for _, sub := range []string{"projects", "swarms", "workflows"} {
		if info, err := os.Stat(filepath.Join(dir, sub)); err != nil || !info.IsDir() {
			return false
		}
	}
	return true
}

var (
	retentionProject string
	retentionApply   bool
	retentionJSON    bool
)

var retentionCmd = &cobra.Command{
	Use:   "retention",
	Short: "Preview or apply retention pruning",
	Long: `Prune historical operational state older than the configured retention
windows. Defaults to preview mode — counts what would be pruned without
deleting anything. Add --apply to actually delete.

Windows default to:
  task_llm_usage  = 90 days
  tool_audit_log  = 180 days
  terminal tasks  = 60 days
  terminal execs  = 60 days
  artifacts       = 60 days  (DB + file on disk)

Minimum floor is 1 day regardless of config, and 180 days for
tool_audit_log (retention.tool_audit_floor_days).

Memory (project_memory_chunks) has no window by default. A memory class with a
period of its own expires by that period; memory_chunks_days, when set, also
deletes what is older.

Examples:
  vornikctl retention                          # preview all projects
  vornikctl retention --project family          # preview one project
  vornikctl retention --project family --apply  # actually prune family
`,
	RunE: runRetention,
}

func init() {
	retentionCmd.Flags().StringVar(&retentionProject, "project", "", "operate on a single project (default: all)")
	retentionCmd.Flags().BoolVar(&retentionApply, "apply", false, "actually delete rows (default: preview only)")
	retentionCmd.Flags().BoolVar(&retentionJSON, "json", false, "emit machine-readable JSON instead of a table")
	rootCmd.AddCommand(retentionCmd)
}

// retentionTimeout is two minutes for a preview. Applying deletes files one by
// one, on S3 with a request for each, so it gets an hour.
func retentionTimeout() time.Duration {
	if retentionApply {
		return time.Hour
	}
	return 2 * time.Minute
}

// filesCell shows a count, or that the file storage could not be read.
func filesCell(n int, notCounted bool) string {
	if notCounted {
		return "not counted"
	}
	return strconv.Itoa(n)
}

func runRetention(cmd *cobra.Command, args []string) error {
	cfg, configPath, err := loadConfig()
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), retentionTimeout())
	defer cancel()

	backend, err := openDatabase(ctx, cfg.Database)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer func() { _ = backend.Close() }()

	// Load the registry so project-level overrides apply. Discover the
	// config dir the same way the daemon does: VORNIK_CONFIGS_DIR env,
	// then a "configs/" sibling of the main config file, then "configs"
	// relative to cwd.
	reg := registry.New()
	reg.SetAgentModelCatalogue(cfg.AgentAdmin.ModelIDs()) // §18.6 item 2: judge agent roles as the daemon does
	configsDir := resolveConfigsDir(configPath)
	if configsDir == "" {
		return fmt.Errorf("could not locate configs/ directory (set VORNIK_CONFIGS_DIR or run from repo root)")
	}
	warnings, err := reg.LoadUsable(configsDir)
	if err != nil {
		return fmt.Errorf("load registry from %s: %w", configsDir, err)
	}
	if len(warnings) > 0 { // GitHub #1551: the daemon's own sweep goes on too
		fmt.Fprintf(os.Stderr, "warning: the configuration has faults; a project that is left out for one is not swept here:\n%v\n", errors.Join(warnings...))
	}

	toolAuditFloor, floorWarning := retention.ResolveToolAuditFloor(cfg.Retention.ToolAuditFloorDays, cfg.Retention.ToolAuditFloorOverride, cfg.Retention.ToolAuditFloorOverrideBasis)
	if floorWarning != "" {
		fmt.Fprintln(os.Stderr, "warning: "+floorWarning)
	}
	defaults := retentionDefaults(cfg, toolAuditFloor)

	db, err := retentionDB(backend)
	if err != nil {
		return err
	}
	files, err := openArtifactFiles(ctx, cfg, reg.EmailAttachmentDirs)
	if err != nil {
		return err
	}
	sweeper := retention.New(db, zerolog.New(zerolog.NewConsoleWriter()).With().Timestamp().Logger(), retention.WithFiles(files))

	projects := reg.ListProjects()
	if retentionProject != "" {
		filtered := projects[:0]
		for _, p := range projects {
			if p != nil && p.ID == retentionProject {
				filtered = append(filtered, p)
			}
		}
		if len(filtered) == 0 {
			return fmt.Errorf("project %q not found", retentionProject)
		}
		projects = filtered
	}
	if len(projects) == 0 {
		fmt.Println("no projects configured")
		return nil
	}

	type projectCounts struct {
		Project             string `json:"project"`
		LLMUsage            int    `json:"llm_usage"`
		ToolAudit           int    `json:"tool_audit"`
		AgentAdminRefusals  int    `json:"agent_admin_refusals"`
		RecallAudit         int    `json:"memory_retrieval_audit"`
		AutonomyEvaluations int    `json:"autonomy_evaluations"` // GitHub #870
		ToolChecks          int    `json:"intent_verdicts"`      // GitHub #1454
		Tasks               int    `json:"tasks"`
		Executions          int    `json:"executions"`
		Artifacts           int    `json:"artifacts"`
		ArtifactFiles       int    `json:"artifact_files"`
		// Failed: the file could not be removed, and the row stayed. Not
		// counted: a preview whose file storage did not answer.
		ArtifactFilesFailed    int  `json:"artifact_files_failed"`
		ArtifactFilesUncounted bool `json:"artifact_files_not_counted,omitempty"`
		TaskMessages           int  `json:"task_messages"`
		MemoryChunks           int  `json:"memory_chunks"`
		MemoryIngestAudit      int  `json:"memory_ingest_audit"`
		MemoryPolicyEvalAllow  int  `json:"memory_policy_eval_allow"`
		MemoryPolicyEvalBlock  int  `json:"memory_policy_eval_block"`
		// ChatAuditLog is genuinely per project (the prune is project-scoped).
		// step_prompts and chat_system_prompts are NOT — see globalCounts.
		ChatAuditLog int `json:"chat_audit_log"`
		// Restricted counts, by table, rows past their window that stay because
		// a person's restriction covers them (GitHub #1474).
		Restricted map[string]int `json:"kept_restricted,omitempty"`
		Error      string         `json:"error,omitempty"`
	}
	// The content-addressed prompt stores are pruned BY REFERENCE, not by
	// project: a body is shared across projects when its bytes are, so the
	// sweeper's count for them is a property of the whole database that each
	// per-project pass reports again. Rendering it in the per-project table
	// made a column an operator would sum — 6 unreferenced bodies read as 48
	// across eight projects. Reported once, below the table, instead.
	//
	// PREVIEW takes the max and APPLY the sum, and the difference is real: in
	// preview every pass measures the same untouched set, so they are all the
	// same number; under --apply the first pass deletes them and the rest
	// legitimately find nothing, so the sum is what was actually removed.
	var globalStepPrompts, globalChatPrompts, globalLLMExchanges, globalLLMCallFailures, globalOutcomes int
	globalRunRows := map[string]int{}
	rows := make([]projectCounts, 0, len(projects))
	for _, p := range projects {
		policy := retentionProjectPolicy(p, defaults)

		var (
			counts retention.Counts
			sErr   error
		)
		if retentionApply {
			counts, sErr = sweeper.Sweep(ctx, policy)
		} else {
			counts, sErr = sweeper.Preview(ctx, policy)
		}
		row := projectCounts{
			Project:                p.ID,
			LLMUsage:               counts.TaskLLMUsage,
			ToolAudit:              counts.ToolAudit,
			AgentAdminRefusals:     counts.AgentAdminRefusals,
			RecallAudit:            counts.MemoryRetrievalAudit,
			AutonomyEvaluations:    counts.AutonomyEvaluations,
			ToolChecks:             counts.IntentVerdicts,
			Tasks:                  counts.Tasks,
			Executions:             counts.Executions,
			Artifacts:              counts.Artifacts,
			ArtifactFiles:          counts.ArtifactFiles,
			ArtifactFilesFailed:    counts.ArtifactFilesFailed,
			ArtifactFilesUncounted: counts.ArtifactFilesUncounted,
			TaskMessages:           counts.TaskMessages,
			MemoryChunks:           counts.MemoryChunks,
			MemoryIngestAudit:      counts.MemoryIngestAudit,
			MemoryPolicyEvalAllow:  counts.MemoryPolicyEvalAllow,
			MemoryPolicyEvalBlock:  counts.MemoryPolicyEvalBlock,
			ChatAuditLog:           counts.ChatAuditLog,
			Restricted:             counts.Restricted,
		}
		globalStepPrompts = accumulateGlobal(globalStepPrompts, counts.StepPrompts, retentionApply)
		globalChatPrompts = accumulateGlobal(globalChatPrompts, counts.ChatSystemPrompts, retentionApply)
		globalLLMExchanges = accumulateGlobal(globalLLMExchanges, counts.LLMExchanges, retentionApply)
		globalLLMCallFailures = accumulateGlobal(globalLLMCallFailures, counts.LLMCallFailures, retentionApply)
		globalOutcomes = accumulateGlobal(globalOutcomes, counts.StepOutcomesEmptied, retentionApply)
		for table, n := range counts.RunRows {
			globalRunRows[table] = accumulateGlobal(globalRunRows[table], n, retentionApply)
		}
		if sErr != nil {
			row.Error = sErr.Error()
			if !retentionJSON {
				fmt.Fprintf(os.Stderr, "warn: project %s: %v\n", p.ID, sErr)
			}
		}
		rows = append(rows, row)
	}
	if retentionApply {
		if err := backend.Flush(ctx); err != nil {
			return fmt.Errorf("the rows are deleted, but a power loss now could bring them back: %w", err)
		}
	}

	if retentionJSON {
		// Structured output for pipelines — includes per-project errors
		// in-band so wrapper scripts don't have to multiplex stderr.
		out := struct {
			Applied  bool            `json:"applied"`
			Global   globalCounts    `json:"global"`
			Projects []projectCounts `json:"projects"`
		}{
			Applied: retentionApply,
			Global: globalCounts{
				StepPrompts:       globalStepPrompts,
				ChatSystemPrompts: globalChatPrompts,
				LLMExchanges:      globalLLMExchanges,
				LLMCallFailures:   globalLLMCallFailures,

				StepOutcomesEmptied: globalOutcomes,
				RunRows:             globalRunRows,
			},
			Projects: rows,
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(out)
	}

	if retentionApply {
		fmt.Println("applying retention — rows will be deleted, with their artifact files.")
	} else {
		fmt.Println("preview only — no changes. use --apply to actually prune.")
	}
	fmt.Println()
	tw := tabwriter.NewWriter(os.Stdout, 2, 4, 2, ' ', 0)
	if _, err := fmt.Fprintln(tw, "project\tllm_usage\taudit\trefusals\trecall_audit\tautonomy_evals\ttool_checks\ttasks\texecutions\tartifacts\tfiles\tfiles_failed\ttask_msgs\tmem_chunks\tingest_audit\tfw_eval_allow\tfw_eval_block\tchat_audit"); err != nil {
		return fmt.Errorf("write header: %w", err)
	}
	for _, row := range rows {
		if _, err := fmt.Fprintf(tw, "%s\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%s\t%d\t%d\t%d\t%d\t%d\t%d\t%d\n",
			row.Project, row.LLMUsage, row.ToolAudit, row.AgentAdminRefusals, row.RecallAudit, row.AutonomyEvaluations, row.ToolChecks, row.Tasks,
			row.Executions, row.Artifacts, filesCell(row.ArtifactFiles, row.ArtifactFilesUncounted), row.ArtifactFilesFailed,
			row.TaskMessages, row.MemoryChunks, row.MemoryIngestAudit,
			row.MemoryPolicyEvalAllow, row.MemoryPolicyEvalBlock,
			row.ChatAuditLog); err != nil {
			return fmt.Errorf("write row: %w", err)
		}
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	for _, row := range rows {
		if len(row.Restricted) == 0 {
			continue
		}
		_, _ = fmt.Fprintf(os.Stdout, "\n%s: kept past their window, because a person's restriction (GDPR Art 18) covers them:\n ", row.Project)
		for _, table := range slices.Sorted(maps.Keys(row.Restricted)) {
			_, _ = fmt.Fprintf(os.Stdout, "  %s %d", table, row.Restricted[table])
		}
		_, _ = fmt.Fprintln(os.Stdout)
	}
	// Printed once, and said to be global, because it is: these bodies are
	// shared across projects and pruned by reference.
	_, _ = fmt.Fprintf(os.Stdout,
		"\ncontent-addressed prompt bodies nothing references (GLOBAL, not per project):\n"+
			"  step_prompts %d  •  chat_system_prompts %d  •  llm_exchanges (execution gone) %d  •  llm_call_failures (execution gone) %d\n",
		globalStepPrompts, globalChatPrompts, globalLLMExchanges, globalLLMCallFailures)
	_, _ = fmt.Fprintf(os.Stdout, "\nrows whose run or task is gone (GLOBAL, not per project):\n"+
		"  execution_step_outcomes emptied of texts, figures kept %d", globalOutcomes)
	for _, table := range slices.Sorted(maps.Keys(globalRunRows)) {
		_, _ = fmt.Fprintf(os.Stdout, "  •  %s %d", table, globalRunRows[table])
	}
	_, _ = fmt.Fprintln(os.Stdout)
	return nil
}

// accumulateGlobal folds one project pass's count of a GLOBAL prune into the
// running total, and the two modes genuinely differ:
//
//   - preview: every pass measures the same untouched set, so they all report
//     the same number and the answer is that number, not its multiple;
//   - apply: the first pass deletes the set and later passes legitimately find
//     nothing, so the sum is what was actually removed.
//
// Summing in preview is the defect this replaces: six unreferenced prompt
// bodies rendered as forty-eight across eight projects.
func accumulateGlobal(running, pass int, applied bool) int {
	if applied {
		return running + pass
	}
	return max(running, pass)
}

// globalCounts are the sweeper results that belong to the database rather than
// to any one project.
type globalCounts struct {
	StepPrompts       int `json:"step_prompts"`
	ChatSystemPrompts int `json:"chat_system_prompts"`
	LLMExchanges      int `json:"llm_exchanges"`
	LLMCallFailures   int `json:"llm_call_failures"`
	// StepOutcomesEmptied and RunRows: rows whose run or task is gone (GitHub
	// #1450). An outcome row loses its texts and stays; the others are deleted.
	StepOutcomesEmptied int            `json:"step_outcomes_emptied"`
	RunRows             map[string]int `json:"run_rows"`
}

// retentionDefaults is the daemon-wide default policy `vornikctl retention`
// sweeps with: the shared builder the daemon uses too (#334 audit
// 2026-10-14; the hand-written copy here had lost MemoryEvictionAuditDays).
func retentionDefaults(cfg *config.Config, toolAuditFloor int) retention.Policy {
	return retention.DefaultsFromConfig(cfg.Retention, toolAuditFloor)
}

// retentionProjectPolicy resolves one project's policy over defaults.
func retentionProjectPolicy(p *registry.Project, defaults retention.Policy) retention.Policy {
	return retention.Resolve(p.ID, retention.ProjectOverrides(p.Retention), defaults)
}
