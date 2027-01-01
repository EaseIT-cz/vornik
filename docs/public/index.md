---
hide:
  - navigation
  - toc
---
# Vornik

Vornik runs teams of AI agents on your own machine. You define projects,
each with a swarm of agents and one or more workflows, and give it tasks.
Vornik queues them and runs each step in its own sealed container. It checks
each result against your rules, saves it, and asks you before anything
sensitive happens. The work is asynchronous: it keeps running when
you walk away.

## Start

- **Let your coding agent install it.** Tell Claude Code, Codex or Cursor:
  "Install Vornik by following https://docs.vornik.io/getting-started/agent/".
  The agent runs each step, checks it, and stops for the steps that stay yours:
  `sudo` for missing packages, and typing your model key.
- **Or do it yourself**: [Getting Started](getting-started/index.md) installs
  the daemon, creates your first project and runs a task end to end.

[![Vornik architecture. Who asks: chat (Telegram, Slack, email), the web console and CLI, a paired phone that approves sensitive actions, AI assistants (Claude Code, Codex, Hermes) and automation (API, webhooks, schedules). Your host holds the trusted, deterministic Vornik control plane: dispatch and queue, workflows, policy and budgets, approvals, memory, the secrets vault, the egress guard, and audit and cost. Below it, untrusted, non-deterministic agent containers, one per task step: no network unless the role opts in, a per-task key, capabilities dropped, and tools and models reached through the daemon over a unix socket. Beside them, the PostgreSQL database for state, memory and audit. Vornik calls models (local or cloud), tools and APIs, and GitHub; the daemon or the gateway adds the keys, and agents get only the secrets you grant. Runs on your hardware; models propose, code decides; secrets sealed and redacted; every step audited.](assets/vornik-architecture.svg)](assets/vornik-architecture.svg)

## Six building blocks

| Block | What it does |
|---|---|
| **Model gateway** | Every model call goes through the daemon: local or cloud models, a [tier for each role](guides/model-tiers.md), [hard spending caps](guides/cost-and-caching.md) per project, and dynamic tool budgets per role. |
| **Sandbox** | Each step runs in its own container, [without a network](features/zero-egress.md) when you set `daemon-only`. The daemon makes the outbound calls. |
| **Workflows** | Multi-step tasks on a durable queue. A step that fails is [recovered](guides/recovery.md), and a restart loses no work. |
| **Credential boundary** | Model keys and service passwords stay in the daemon. Agents get the results of a call, [never the credential](security-model.md#where-each-credential-lives). |
| **Memory** | [Project memory](features/memory-rag.md) and [knowledge skills](features/knowledge-skills.md) carry what one task learned into the next, behind a [memory firewall](features/memory-rag.md) that applies your policy. |
| **Approvals** | You approve [on your paired phone](guides/approvals.md). |

![Models propose, the daemon decides. The models, in a non-deterministic layer, plan, write and choose among their allowed tools. The deterministic layer around them decides tool grants, budgets, output schemas, approvals, network, credentials, redaction and audit.](assets/vornik-control-plane.svg)

A model's answer is a proposal. The daemon is ordinary deterministic code, and it decides
whether the proposal takes effect: may this role call that tool, may the task
spend more, does the output match its schema, must a person approve it?
How each check works: [Security model](security-model.md).

## The life of a task

![The life of a task in six steps. Ask: from chat, the console, an assistant, a schedule, a webhook or a standing goal. Route: you or the chat dispatcher pick the project and workflow, and the task waits in a durable queue. Run: each step runs a role in its own container; models propose and the daemon checks. Approve, when needed: sensitive actions wait for you on your paired phone. Deliver: results are saved as artifacts and sent back where you asked. Remember: the audit trail, the cost and, if enabled, memory carry into the next task, which is yours or one a project starts itself. A restart loses no work: unfinished tasks are recovered.](assets/vornik-task-cycle.svg)

Work arrives from chat ([Telegram, Slack, email](guides/conversation-channels.md)), the web console, the CLI,
[your coding agent](features/companion.md), a schedule, a webhook or
[GitHub](features/github.md) or [GitLab](features/gitlab.md). A project can also pursue a standing goal on a
schedule, within budgets, rate limits and approval gates:
[autonomy](guides/autonomy.md). For a goal of days or weeks whose next step depends on
the last one, start a [mission](guides/missions.md).

After the task, three things help the next one:

- an [audit trail](features/blackbox.md): one replayable record of every task;
- [workflow repair](features/self-healing.md): when a workflow keeps
  failing, Vornik proposes a fix, trials it, and you decide whether it goes
  live;
- [learned patterns](features/instinct.md): advice mined from past tasks, each
  with a confidence score.

## Questions

**How much work is it to host?**
One command on Linux with rootless Podman. It builds the daemon in a
throwaway container, starts PostgreSQL in a container, and runs the daemon as
a user service. On macOS the installer first creates a small Linux VM and
runs the same install inside it: [Getting Started](getting-started/index.md).
Backups and upgrades are yours. An upgrade is one script, `vornik-update.sh`,
which backs up the database first:
[UPDATING.md](https://github.com/EaseIT-cz/vornik/blob/main/deployments/podman/UPDATING.md).

**Which models can it use?**
Any model behind an OpenAI-compatible endpoint, cloud or local, including
self-hosted open-weight models. Each role can use a different model:
[model tiers](guides/model-tiers.md).

**Where does my data go?**
Into your database, on your machine. It leaves your network only to services
you configure: model providers, chat platforms, forges, MCP servers. With
local models and no outside services, nothing leaves, so Vornik suits
data-sensitive and air-gapped sites. No Vornik-run cloud holds your data:
[compliance](compliance.md).

**What stops an agent doing something I did not want?**
The agent has no network and no credentials of its own. The daemon checks
each tool call, budget and output, and asks you before sensitive actions.
Every step is recorded, and people sign in with
[role-based access](features/auth.md). The threat model and each control:
[Security model](security-model.md).

**Is it open source?**
The Community Edition is open source under AGPL-3.0 and is the complete
core. The Enterprise Edition adds capabilities on top, with commercial
support: [editions](editions.md).

## Find your way around

- **[Concepts](concepts/index.md)**: projects, swarms, roles, workflows,
  tasks, delegation and memory, and the
  [architecture](concepts/architecture.md) behind them.
- **[Features](features/blackbox.md)**: each building block and feature on
  this page, and how to enable it.
- **[Guides](guides/index.md)**: how-tos for running Vornik day to day.
- **[Reference](reference/index.md)**: every
  [configuration key](reference/configuration.md), every key of the
  [project](reference/project-file.md), [swarm](reference/swarm-file.md)
  and [workflow](reference/workflow-file.md) files, every
  [environment variable](reference/environment.md) and every
  [`vornikctl` command](reference/vornikctl.md).
- **[Troubleshooting](troubleshooting/index.md)**: when something will not
  start or a task gets stuck.

<!-- summary-reviewed-through: 2027.1.0 -->
