package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

	"github.com/spf13/cobra"
)

// doctorCheck mirrors the daemon's DoctorCheck for pretty-printing. It is also
// the second declaration site for host-check fields, beside hostdoctor.Check
// (doctorHostChecks maps one onto the other field by field), so a field added
// to a host check must be added to both, or it never reaches the output.
type doctorCheck struct {
	Name    string   `json:"name"`
	Status  string   `json:"status"`
	Message string   `json:"message"`
	Items   []string `json:"items,omitempty"`
	Fixed   int      `json:"fixed,omitempty"`
	// Removed: the "<project>/<task>" worktrees an orphan_worktrees fix
	// deleted, whose git side vornikctl cleans on the host.
	Removed []string `json:"removed,omitempty"`
}

type doctorReport struct {
	Timestamp string        `json:"timestamp"`
	Checks    []doctorCheck `json:"checks"`
	Summary   string        `json:"summary"`
	// DaemonRevision is the daemon's build revision, for the host
	// image-freshness check.
	DaemonRevision string `json:"daemon_revision,omitempty"`
	// DaemonVersion and DaemonUID are for --fix of the agent image (#1291).
	DaemonVersion string `json:"daemon_version,omitempty"`
	DaemonUID     *int   `json:"daemon_uid,omitempty"`
}

// doctorDaemon is what the daemon says about itself for the host checks.
type doctorDaemon struct {
	Revision string
	Version  string
	UID      *int
}

func (r doctorReport) daemon() doctorDaemon {
	return doctorDaemon{Revision: r.DaemonRevision, Version: r.DaemonVersion, UID: r.DaemonUID}
}

var (
	doctorFix     bool
	doctorJSON    bool
	doctorOffline bool
)

var doctorCmd = &cobra.Command{
	Use:   "doctor",
	Short: "Diagnose and repair common issues",
	Long: `Run diagnostic checks against the vornik daemon and optionally fix issues.

Operational state:
  stale_leases          Tasks stuck in LEASED/RUNNING with expired leases
  orphaned_watchers     Telegram watchers for tasks already completed/failed
  stuck_executions      Executions in RUNNING/PENDING for over 1 hour
  task_state_audit      Terminal tasks with leaked lease fields

Schema & storage:
  config_validation     Validate all project/swarm/workflow YAML configs
  workflow_swarm_compat Flag (project, workflow) pairs whose swarm can't satisfy the workflow's roles, and roles asked for subtasks they may not create
  role_prompt_sanity    Lint swarm role prompts: tool refs vs allowedTools, output shape, untrusted_content awareness
  project_tool_list
                        Projects whose permissions.allowedTools takes tools from their
                        roles: names the project, the roles and the tools
  forge_features        Forge features a project has switched on that its forge (GitHub
                        or GitLab) does not have: names the project, the key and the feature
  eval_suite_lint       Parse configs/evals/*.json; flag suites with missing/incompatible project/workflow/swarm
  database_schema       Verify expected tables and indexes exist (incl. 2026.4.11+ additions)
  orphan_fk_rows        Detect orphan audit / watcher rows referencing missing tasks (cost-ledger rows are kept, reported)
  orphan_worktrees      .worktrees/ subdirs of finished tasks (--fix removes them) and of unknown tasks (reported, never removed)
  preserved_work        Work a failed merge-back pinned to refs/vornik/preserved/ (recover or let expire)
  config_crlf           Config files with CRLF line endings (UI YAML-writer drift); --fix normalizes to LF
  config_template_drift Deployed configs that lack what this version's templates ship (preserve-existing
                        upgrades never apply a template fix); needs the installer's .templates baseline

Host (run by vornikctl on this host, not by the daemon — they need podman,
skopeo or systemctl, and no daemon request may run a program):
  podman_config         Check podman availability and rootless configuration
  agent_images          Verify agent images referenced in swarm configs are available
  agent_image_uid       Compare the agent image's baked uid with the keep-id mapping
  image_freshness       Deployment images vs the daemon's build (release record); --fix installs the release's agent image
  agent_image_release   What the daemon's own check of the agent image found and did (packaged installs)

Runtime:
  project_folders_shared  Several live worker nodes, and nobody said that they share the project folders
                        (runtime.project_workspace_shared)
  agent_daemon_reach    Agent containers can reach the daemon: a loopback server.address
                        refuses every role that is not daemon-only. Warns when
                        runtime.default_network shares this host's network with the agents,
                        or is not set, which gives them the internet
  env_file_freshness    Flag EnvironmentFile= entries modified after daemon
                        start (systemd reads them only at ExecStart, so
                        post-edit secrets are invisible until restart)

Security:
  api_security_posture  Flag API auth disabled with non-loopback listen address
  api_key_strength      Detect weak / placeholder API keys
  db_credential_strength Database password that is a known default, the test lane's pair, or the role/database name; states how many it examined
  db_listen_exposure    Postgres listening on a non-loopback address of this host (the firewall is not examined); states how many sockets it examined
  db_pool_headroom      This daemon's PostgreSQL pool against the server's max_connections and the connections other clients hold (database.max_open_conns); SKIPPED when the role cannot see other roles' sessions
  credential_reuse      One secret serving two purposes (database, operator API, LLM provider, ...); states how many it examined, never prints a value
  secrets_permissions   Secrets files/dirs with world-readable permissions
  config_secret_hygiene Config.yaml plaintext secrets or loose permissions (recommends ${ENV_VAR})
  chat_senders_without_access Telegram and Slack allowlist entries whose linked account is disabled or has no access, while the allowlist still admits them (identity.channel_compat: legacy); states how many it examined, names nobody
  redaction_seams       Secret scanning of chat_audit_log, chat_system_prompts, step_prompts, task_messages, execution_step_outcomes signals and memory_retrieval_audit queries before persist; warns when off, with rows written and unscanned since boot
  synthetic_voice_replies Voice replies with synthesised speech (AI Act Art 50(2)): off by default; warns when on (accepted single-layer marking, with its basis) or when asked for without the acknowledgement
  secret_store_key      The key of the stored credentials and MCP sign-ins: missing or wrong while any exist is an error
  credentials_in_env_files Secrets the config uses still in a plaintext env file (move them with vornikctl credential import-env), in both a file and the store, or shadowed; states how many it examined, never a value
  approver_devices      Agent approvals: a warning when an agent namespace exists with no paired device or no push
  agent_namespace_budget Agent namespaces whose project budgets sum above the approved ceiling, naming the waiting cover request
  agent_model_catalogue Agent role models: agent_admin.models entries not offered to agent roles (no route, a command-line provider, or remote without an exact price)
  agent_connections_cgnat Approved agent API and MCP servers resolving to CGNAT 100.64.0.0/10 (a Tailscale peer); ERROR for each not on private_api_hosts, which the dial refuses; states how many it examined
  agent_private_hosts_unused agent_admin.private_api_hosts entries no approved agent connection uses (reach an agent could still ask for); states how many it examined
  push_credential_not_sent Approved schedules and event subscriptions that push without their stored credential, because the address is http; names the host and the project or namespace; states how many it examined
  memory_provenance_clone Daemon-only provenance clones (memory.provenance_clone): usable or refused, and the sweep's last fetch of the trusted branch
  agent_refusal_burst   Agent namespaces with 20 or more refused agent-admin calls in the last hour (a loop or a probe); states how many it examined
  memory_sensitivity_cap Roles with memorySearch.maxSensitivity: how many of their project's chunks carry each tier and how many the cap admits; warns when a cap admits none
  a2a_corpus_walk       A2A caller keys whose tasks retrieved more than 500 distinct memory chunks in the last 24 hours; names the key and count, never the chunks; states how many it examined
  control_plane_restore_reload The last config reload the control plane made and could not confirm (rejected, timed out, or stuck), with its remedy; ERROR until a later one succeeds
  reminders_undelivered Reminders that expired undelivered (three failed sends, a task that could not be created, or a schedule that could not re-arm) and were due in the last 7 days; states how many it examined
  agent_change_stays_applied Agent-admin changes refused to the agent whose rollback failed and that are still applied (last 30 days); states how many it examined

Models:
  model_health          Role-pinned models with high recent failure rate or
                        degenerate output; RECOMMENDS the role's modelFallback
                        (diagnostic only — never auto-switches a model)
  model_calls_live      Model calls failing SINCE DAEMON START, per (model, call
                        site). Covers EVERY call site, including the memory
                        workers (classifier/titler/reranker/graph) that
                        model_health does not enumerate. One HTTP 410 (the
                        provider retired the model) is reported at once:
                        ERROR while a role or tier still uses it
  model_route_coverage  Role-pinned models that don't resolve to a chat
                        model_route prefix or are missing from pricing.yaml
  chat_model_fallback   chat.model with no twin in chat.router.model_fallbacks,
                        or a twin on the same provider (one quota for both)
  model_tiers           What each model tier roles name resolves to; warns on
                        a tier or role mapping that cannot take effect. A role
                        on the setup model is never a warning
  role_output_cap       A role model with a declared reasoning level, or a
                        fallback with no model_limits entry of its own, whose
                        output cap (after the route's cap) is under 32768; or a
                        size set for the model or role that the route's cap
                        lowers to under 32768
  role_thinking_cap     A role model's thinking cap that is not below its reply
                        limit, or that has no reasoning level beside it
  write_judge           Projects in taint-lineage mode judge whose judge is not
                        of another model family than the models that work
  independent_checkers  Workflow steps with independent_of whose model is not of
                        another family than that of the steps they check

Cost & budget:
  pricing_coverage      Models in swarm configs missing from pricing.yaml
  pricing_drift         Prices disagreeing with the pinned upstream snapshot
  autonomy_budget_guard Autonomy-enabled projects with no hard $ cap
  budget_utilisation    Projects at ≥80%% of daily or monthly hard cap
  dispatcher_role       When telegram.dispatcher_project_id is set,
                        the chosen project's swarm should declare a
                        "dispatcher" role so dashboard role+model
                        aggregation rows align with the swarm catalogue.

Use --fix to automatically repair stale_leases, orphaned_watchers,
stuck_executions, task_state_audit, orphan_fk_rows, orphan_worktrees,
secrets_permissions, and dispatcher_role findings. It also replaces an agent
image that is not the one of the daemon's release (image_freshness): it
downloads the release's image by its signed digest and keeps the old one as
vornik-agent:previous. Run it as the user that runs the daemon. Schema, runtime,
security posture, pricing, and budget checks are diagnostic only
because they require operator config changes or external runtime actions.

With API authentication enabled, daemon-backed doctor requires an admin-class
API key. A plain project or agent key is not sufficient. Use --offline when
the daemon is unavailable or admin credentials are not configured locally.`,
	RunE: runDoctor,
}

func init() {
	doctorCmd.Flags().BoolVar(&doctorFix, "fix", false, "Automatically repair detected issues")
	doctorCmd.Flags().BoolVar(&doctorJSON, "json", false, "Output in JSON format")
	doctorCmd.Flags().BoolVar(&doctorOffline, "offline", false,
		"Run static checks WITHOUT the daemon (config parse, DB reachability, migration state, recent journal errors) — the escape hatch when the daemon won't start")
	rootCmd.AddCommand(doctorCmd)
}

func runDoctor(cmd *cobra.Command, args []string) error {
	if doctorOffline {
		return runDoctorOffline(cmd)
	}
	client := ClientFromEnv()

	path := "/api/v1/doctor"
	if doctorFix {
		path += "?fix=true"
	}

	resp, err := client.Post(path, nil)
	if err != nil {
		return fmt.Errorf("failed to connect to vornik: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return ParseAPIError(resp)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("failed to read response: %w", err)
	}

	var report doctorReport
	if err := json.Unmarshal(body, &report); err != nil {
		return fmt.Errorf("failed to parse response: %w", err)
	}

	// --fix: the daemon removed orphan worktree directories; git's side of
	// each is cleaned here, on the host (process-spawn law, S2).
	if doctorFix {
		if removed := removedWorktrees(report); len(removed) > 0 {
			for _, note := range doctorWorktreeGitCleanup(removed) {
				fmt.Fprintf(os.Stderr, "orphan_worktrees: %s\n", note)
			}
		}
	}

	// --json passes the daemon's body through (indented) rather than
	// re-encoding doctorCheck: the mirror declares only what pretty-print
	// needs, and re-encoding it dropped `kept` (orphan-FK ledger design F7,
	// 2026-09-24) — and would drop any field the daemon adds later. The decode
	// above stays: it is the validity guard, so a malformed body fails here
	// instead of being forwarded. The host checks are spliced into the raw body
	// in place of the daemon's host_checks pointer.
	if doctorJSON {
		body, err = mergeHostChecksJSON(doctorContext(cmd), body, report.daemon())
		if err != nil {
			return fmt.Errorf("failed to merge host checks: %w", err)
		}
		var out bytes.Buffer
		if err := json.Indent(&out, body, "", "  "); err != nil {
			return fmt.Errorf("failed to format response: %w", err)
		}
		out.WriteByte('\n')
		_, err := os.Stdout.Write(out.Bytes())
		return err
	}

	report = mergeHostChecks(doctorContext(cmd), report)

	// Pretty-print
	for _, check := range report.Checks {
		icon := statusIcon(check.Status)
		line := fmt.Sprintf("%s  %-22s %s", icon, check.Name, check.Message)
		if check.Fixed > 0 {
			line += fmt.Sprintf("  [fixed %d]", check.Fixed)
		}
		fmt.Println(line)

		for _, item := range check.Items {
			fmt.Printf("     %s\n", item)
		}
	}

	fmt.Println()
	fmt.Println(report.Summary)

	// Exit 1 when any check is an issue. OK and SKIPPED are not issues, the
	// rule the summary follows (doctor skipped-vs-OK design, #867). The
	// report already said what failed, so the error prints nothing. Upper-cased
	// as statusIcon does, so the exit code agrees with the display (review 0ed7).
	for _, check := range report.Checks {
		if s := strings.ToUpper(check.Status); s != "OK" && s != "SKIPPED" {
			return &exitCodeError{code: 1}
		}
	}

	return nil
}

func statusIcon(status string) string {
	switch strings.ToUpper(status) {
	case "OK":
		return "OK "
	case "WARNING":
		return "!! "
	case "ERROR":
		return "ERR"
	case "SKIPPED":
		return "-- "
	default:
		return "?  "
	}
}
