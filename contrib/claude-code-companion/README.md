# vornik-companion (Claude Code plugin)

Async-offload companion for Claude Code. Delegate reviews, audits, validations,
research, and summarization to vornik-managed agents; results surface back via
a SessionStart hook so the loop closes without you context-switching.

Designed against the vornik companion contract documented in
`https://docs.vornik.io`. The same MCP tool
surface is client-generic, so a future Codex / opencode / Gemini-CLI adapter
plugs in without any vornik-side change.

## What you get

- **21 MCP tools** — the task surface `delegate`, `status`, `result`, `cancel`,
  `list`, `catalog`, `whoami`, `report_problem`; the LLD-22 RAG set `recall`, `remember`,
  `recent_memory`, `list_scopes`, `memory_correct`, `memory_list`; and the knowledge-skill set
  `skill_propose`, `skill_search`, `skill_get`, `skill_list`, `skill_approve`,
  `skill_reject`, `skill_set_global`.
- **20 slash commands** — every tool above that is worth a one-liner, exposed
  under the plugin namespace: `/vornik-companion:delegate`,
  `:peek`, `:status`, `:result`, `:review`, `:whoami`, `:recall <query>`,
  `:remember <note>`, `:upload`, `:rag-ingest`, `:memory-correct`,
  `:memory` (what Vornik remembers, a page at a time; `forget <id>`; `export`
  gives the link to download everything on your paired approver device),
  `:backlog-deposit`, and the `:skill-*` set. Run `/help` for the current list
  — it is authoritative.
- **`/backlog-deposit`** — file an off-scope finding into **this repository's
  own** backlog without derailing the task in hand, with dedup against every
  existing item and a secret scan over what you are about to commit. Runs
  entirely client-side (`scripts/vornik-backlog-deposit.sh`): the daemon must
  not write your checkout, and the daemon-side `backlog_deposit` tool renders
  one flattened line capped at 600 characters, which is the wrong shape for a
  backlog whose items carry tables and code references. Body arrives on stdin,
  so structure survives. A bug deposit can carry `--found-at <level>` (unit,
  integration, executor-e2e, e2e-lane, production, review): its regression
  test belongs at that level.
- **SessionStart hook** — pulls every task that completed since your
  last session ended **and** the most recently-touched RAG entries in
  the project. The host LLM opens each session knowing what the swarm
  finished AND what the project just learned, without having to ask.
- **Just-in-time recall nudge.** This is the `PreToolUse` hook on `Read`,
  `Grep` and `Glob`.
  - **When it fires:** on the third read into one subsystem (`internal/x`,
    `src/x`, `cmd/x`, `pkg/x` or `contrib/x`) with no successful `recall` in
    the last 15 minutes.
  - **What it says:** one line telling the model to recall that subsystem's
    design first.
  - **Limits:** it fires at most once per subsystem per session, never blocks
    a tool call, and makes no network call.
  - **What it stores:** only subsystem names and one timestamp, under the
    plugin's data directory.
  - **Tuning:** `VORNIK_NUDGE=off` disables it. `VORNIK_NUDGE_THRESHOLD`
    (default 3) and `VORNIK_NUDGE_RECALL_WINDOW_S` (default 900) tune it.
- **Just-in-time hints** (`hooks/hints.sh`, since 0.50.0). These run on
  `PostToolUse` and `PostToolUseFailure` for every tool, and on
  `UserPromptSubmit`.
  - **When they fire:** after a `git commit` (send the diff for review),
    after an edit to a design document (ingest it), and after a test run
    that failed (recall the symptom). A design edit counts whether it is
    made with `Write`/`Edit` or by a shell command (a heredoc, a redirection,
    `tee`, `sed -i`, `cp`, `mv`), which the hook reads from the command text
    and never runs. The hints come from the project's
    catalogue, which the daemon serves; the bundle carries a copy in
    `hooks/hints.json`.
  - **Limits:** each hint fires at most once per session, never blocks a
    tool call, and makes no network call on a tool event.
  - **What it stores:** hint ids and counters only, never a command, a path
    or output.
  - **What it reports:** at the next session start, for each earlier
    session's hint, whether the model called the hint's tool within 10
    calls. A hint followed in fewer than 2 of its last 10 firings turns off
    for 14 days.
  - **Tuning:** `VORNIK_HINTS=off` turns every hint off. Per project,
    `companion.hints: off` or `companion.mute: [<id>]` in the project
    config; `vornikctl companion hints -p <project>` lists them.
- **`recall_hint` on every `delegate`** — when the key carries
  `memory_read`, the daemon runs a bounded semantic-neighbour check
  on the delegate prompt and attaches the strongest hits to the
  response. The host LLM surfaces "vornik already knows X — still
  delegate?" before swarm compute starts.
- **Seven skills:**
  - `delegate` — when to reach for the companion rather than spending
    Claude's own tokens on a long task, and the "recall before delegate"
    rule that keeps memory-redundant work off the swarm.
  - `develop-with-memory` — changing code in any repository: recall
    before reading code, design before changing it, keep memory current.
    It reads each recall's `design_record` (the design-class hits stored
    with this repository's scope) instead of assuming a design exists, and
    where there is none it offers an as-built record of the part being
    changed, reviewed with `companion-doc-review`, then ingested with the
    repository's scope. The SessionStart hook prints it at every session
    start and after compaction; `VORNIK_DESIGN_FIRST=off` leaves the
    design-first rules out for one repository.
  - `vornik-docs` — where the documentation lives, with the real site map
    and the rule that the installed CLI's own `--help` outranks recall.
    Guards against the characteristic failure: a confident, plausible,
    nonexistent config key.
  - `configure-vornik` — configuring a deployment: finding the config
    tree the daemon actually reads, scaffolding projects and swarms, the
    validate → reload → confirm loop, and choosing a model for every role
    and memory step.
  - `validate-install` — checking a deployment against the published
    reference architecture: strictly read-only, resolved state over
    configured state, and a severity split that keeps absent optional
    subsystems out of the report.
  - `troubleshoot-vornik` — diagnosing a deployment that is down,
    degraded, or failing tasks, routing by symptom through the doctor,
    the failure-class playbook, and task post-mortems.
  - `report-problem` — filing an anonymized bug, crash, or install
    failure as a prefilled `github.com/EaseIT-cz/vornik` issue the user
    reviews and submits themselves.

  The last four form the operator lifecycle and cross-reference each
  other: validate → configure to fix a divergence, configure →
  troubleshoot when a change doesn't take, troubleshoot → report when the
  diagnostic ladder bottoms out. `validate-install` starts from the
  reference shape and looks for divergence; `troubleshoot-vornik` starts
  from a symptom and works toward a cause.

## Prerequisites

1. A running vornik daemon. The `companion-v1` and `companion-mcp` capability
   flags must both be `true`:
   ```
   curl $VORNIK_URL/api/v1/capabilities | jq '.features'
   ```
2. A companion project. The shipped template gets you there in one command
   — note `vornikctl init project` takes the project ID positionally;
   the `--param` flag is for additional template parameters beyond the ID:
   ```
   vornikctl init project --template companion companion-$USER
   ```
   The template materialises into your deployed configs tree. Post-2026-05-27
   `make install` ships the companion-* workflows alongside the template, so
   a fresh install resolves cleanly. If your install pre-dates that, copy
   `configs/workflows/companion-*.md` from the vornik repo into your
   deployed configs/workflows/ dir manually.
3. A companion-scoped API key (the bearer Claude Code will use):
   ```
   vornikctl companion grant \
       --project=companion-$USER \
       --client=claude-code \
       --label=$(hostname)/$USER \
       --workflows=companion-architectural-review,companion-test-coverage-audit,companion-doc-review,companion-contract-review,companion-data-validation,companion-research-gather,companion-report-summarize,companion-rag-ingest \
       --budget-usd=25 \
       --memory-all
   ```
   Copy the printed `sk-vornik-companion-<user>....` secret — it's shown
   once.

   `--memory-all` grants both `recall` and `remember` (LLD 22).
   Use `--memory-read` alone if you only want the host LLM to query
   the RAG store, not deposit into it. Omitting both keeps the key
   delegate-only (the pre-LLD-22 default).

## Install

Two paths. Use `--plugin-dir` for quick local-dev (no marketplace, just point
Claude at the directory); skip ahead to the marketplace section once you want
the plugin to persist across sessions without a flag.

### Local-dev: `--plugin-dir`

```bash
# Set the environment variables the plugin's .mcp.json references.
# Put these in your shell profile (~/.zshrc, ~/.bashrc) so every Claude Code
# session inherits them.
export VORNIK_URL="http://localhost:8080"
export VORNIK_COMPANION_TOKEN="sk-vornik-companion-example.xxxx"   # captured above

# Point Claude Code at this plugin directory for the session.
claude --plugin-dir /path/to/vornik/contrib/claude-code-companion
```

Inside the session, run `/help` and verify the plugin's skills show up under
the `vornik-companion:` namespace.

### Persistent install: via the vornik marketplace

For a permanent install (no `--plugin-dir` flag every time), use the
marketplace shipped at `.claude-plugin/marketplace.json` in the vornik
repo root. Inside Claude Code:

```
> /plugin marketplace add /path/to/vornik
> /plugin install vornik-companion@vornik
```

After that every future Claude session sees the plugin without any
flag. Refresh after a `git pull` of the vornik repo with:

```
> /plugin marketplace update vornik
```

The marketplace and the plugin's `.claude-plugin/plugin.json` both
lint clean under the official validator:

```
$ claude plugin validate /path/to/vornik
$ claude plugin validate /path/to/vornik/contrib/claude-code-companion
```

## MCP wiring

The plugin's `.mcp.json` takes each value from your environment first, then
from the plugin's options:

```json
{
  "mcpServers": {
    "vornik": {
      "type": "http",
      "url": "${VORNIK_URL:-${user_config.vornik_url}}/api/v1/mcp/companion",
      "headers": {
        "Authorization": "Bearer ${VORNIK_COMPANION_TOKEN:-${user_config.companion_token}}"
      },
      "headersHelper": "${CLAUDE_PLUGIN_ROOT}/scripts/vornik-auth.sh ${user_config.companion_auth} --header-json"
    }
  }
}
```

- **The environment wins when set.** `VORNIK_URL` and
  `VORNIK_COMPANION_TOKEN` work as before.
- **Without them, the options apply.** When Claude Code enables the plugin,
  it asks for:
  - `vornik_url` (default `http://localhost:8080`);
  - `companion_token`, which it keeps in your system's credential store,
    not in a file you edit or in your shell history.

  A hosted instance's companion page (`/ui/companion`) leads you through
  this.
- **A key kept only in the options reaches the commands through a ticket.**
  Claude Code gives a sensitive option to the MCP connection, never to a
  slash command. So with no `VORNIK_COMPANION_TOKEN`, `/upload` and
  `/rag-ingest` ask Vornik for a one-use call ticket with the `call_ticket`
  tool, valid for one `delegate` call within 5 minutes, and send your files
  with it on a second run. `/remember` and `/memory-correct` pass the call
  to the MCP tool of the same name. The ticket is visible to the assistant
  and, for a moment, in one command line; set `VORNIK_COMPANION_TOKEN` to
  skip the step.
- **The slash commands.** `/upload`, `/rag-ingest`, `/remember` and
  `/memory-correct` run in Claude's shell, which gets no option values. So
  the SessionStart hook passes a value from the options on to that shell
  (`CLAUDE_ENV_FILE`), and only when:
  - the value came from the options, not the environment;
  - it has the expected shape: an http(s) URL, and a key of letters,
    digits, `_` and `-`.

  If it cannot, it says so, and the commands need the two variables in
  your shell.
- **To rotate the token,** re-export it (or change the option), and start
  a fresh session.

### Sign in without a key (`companion_auth: signin`)

On Linux and macOS a machine can sign in through the browser instead of
holding a companion key:

1. Run `vornikctl companion login`. It prints an address and a short code;
   open the address on any device, sign in and approve.
2. Set the plugin's **Sign-in method** option (`companion_auth`) to
   `signin`, or export `VORNIK_COMPANION_AUTH=signin` in the shell that
   starts Claude Code.
3. Start a new session.

The MCP entry's `headersHelper`, the hooks and the slash commands then take
a current token from `vornikctl companion token`, which refreshes itself;
`vornikctl` must be on the `PATH`. With `key` (or the option empty and no
`VORNIK_COMPANION_AUTH`) nothing changes: the key above is used and no
helper output replaces it. If the sign-in cannot be used, the session's
context says why and Vornik's tools report that the server needs
authentication; run `vornikctl companion login` again. Sign-in uses the
default key file only: run `vornikctl companion login` without `--name`.

### oh-my-pi (omp)

oh-my-pi installs this plugin too (`/plugin install vornik-companion@vornik`),
but it cannot expand the nested default above. From 0.50.14 the plugin
carries a second entry for omp, in `.omp-plugin/plugin.json`, which omp
reads first and Claude Code ignores:

```json
"url": "${VORNIK_URL:-http://localhost:8080}/api/v1/mcp/companion",
"Authorization": "Bearer ${VORNIK_COMPANION_TOKEN}"
```

omp has no options dialog for it, so set both variables in the
environment omp starts from. Without `VORNIK_COMPANION_TOKEN` omp sends
the placeholder and Vornik answers 401.

## Try it

In a Claude Code session, with the plugin loaded:

```
> /vornik-companion:delegate companion-architectural-review "Review this diff..."
```

Claude calls the `delegate` MCP tool; you get a `task_id` back immediately.
On your **next session** the SessionStart hook will list any tasks that
completed in between and inject a digest. You can also pull a result
mid-session:

```
> /vornik-companion:result <task_id>
```

Or list everything outstanding:

```
> /vornik-companion:peek
```

Running several sessions a day against different projects/repos? Check
which RAG project/scope the current session is using:

```
> /vornik-companion:whoami
```

## Workflows shipped on the vornik side

The `companion` project template wires seven workflows out of the box. Each
is a one-step delegation that drops `artifacts/out/<file>.md` for your
inspection. The exact prompts live under
`configs/workflows/companion-*.md` in the vornik repo — edit those, not
this plugin, when you want to tune behaviour.

| Workflow | Use for |
|---|---|
| `companion-architectural-review` | Second-opinion on a diff or PR |
| `companion-test-coverage-audit` | Gap analysis on touched files |
| `companion-doc-review` | Freshness + clarity + link-rot |
| `companion-contract-review` | A contract's legal substance, as the counterparty's lawyer would read it: the right instrument, each party's regulatory role, data flows, what they would refuse, where we over-commit. Attach the contract **and** the context (counterparty profile, proposal, your legal records). Not legal advice; it says when counsel must read it. |
| `companion-data-validation` | Schema + anomaly checks on a dataset |
| `companion-research-gather` | Sourced research on a topic |
| `companion-report-summarize` | Distill long input into an exec brief |
| `companion-rag-ingest` | **Async bulk ingest of documents into project RAG memory.** The host LLM uploads files via `inputArtifacts` (or the `/rag-ingest` slash command — which is the recommended entry point); the executor stages each file into the agent container at `/app/workspace/artifacts/in/<name>`. The `rag-ingester` role reads its source list from `context.inputArtifacts`, copies each entry to `artifacts/out/`, and the executor's `ingestOutputArtifacts` hook commits them through the full `IngestText` pipeline (gate stack, embedding, classifier). Use this for batches larger than the 64 KiB cap on the synchronous `remember()` MCP tool, or anywhere you want operator-controlled provenance (`producer_role=rag-ingester`, classifier-assigned `content_class`). Backed by the `companion-ingest` swarm preset (`vornikctl init swarm <name> --template companion-ingest`) which adds the `rag-ingester` role to the standard reviewer / analyst / summarizer trio. |

## Troubleshooting

**Plugin doesn't show up after `claude --plugin-dir <path>`**
Check that the manifest lives at `<path>/.claude-plugin/plugin.json` (not at
`<path>/plugin.json` directly). Run `claude --plugin-dir <path>` again with
`/help` and look for entries under the `vornik-companion:` namespace. If the
namespace is missing, the manifest path is wrong.

**`/plugin` shows it disabled or missing after rsync into `~/.claude/plugins/`**
Claude Code doesn't scan `~/.claude/plugins/` for bare directories — it
discovers plugins via marketplaces. Either use `--plugin-dir` for this
session, or set up a local marketplace.

**Capabilities endpoint shows `companion-mcp: false`**
The daemon is missing one of `apiKeyRepo`, `taskRepo`, `taskCreator`, or
`projectRegistry`. That usually means the daemon is running in test mode
or a partial wiring. Check the daemon startup logs.

**`bearer token is not a companion-scoped key`**
Your key was minted via `vornikctl key create` rather than `vornikctl
companion grant`. The companion MCP server only accepts keys with a
non-NULL `client_kind` column.

**`workflow X not in this key's allowedWorkflows`**
Add the workflow to the grant or mint a new key with a broader allowlist.
`vornikctl companion grant ... --workflows=workflow-1,workflow-2,...`.

**Tasks don't appear in `/vornik-companion:peek`**
By design, `list()` only surfaces tasks created via the companion MCP
(i.e. `creation_source = COMPANION`) and within the last 14 days. Use
`/vornik-companion:status <id>` to look up an older task by ID.

## What's deliberately NOT in this plugin (yet)

- **Pre-write validation hook** — opt-in shadow `delegate()` fired by
  `PreToolUse(Write|Edit)`. Phase-2 work.
- **Reverse-direction A2A** — letting vornik workflow steps call back
  into Claude Code as a remote agent. Phase-3 work.
- **Cost-aware autosizing** — automatic model-tier selection per
  workflow based on accept/reject signals. Phase-4 work.

See `https://docs.vornik.io` in the
vornik repo for the full roadmap.
