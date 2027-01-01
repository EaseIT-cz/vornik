---
sources:
    - path: internal/observability/metrics.go
      sha256: 234ef6f7682e18b68f3c23409f7bc920b2b90fe2615860b22f1a5cb032599b9d
    - path: internal/ui/spend.go
      sha256: 8e63d2466eee8aeeb8ebba5be1ec10a3686082bf00d476f6d8399874c16ff897
    - path: internal/reminders/metrics.go
      sha256: e29e3e85a10619b5038ebdf04c41e69c1362fa0fbb7010ae58a6264e2bccbd58
---
# Observability

vornik is built to run unattended, so it gives you several ways to see what it's
doing: a set of operator dashboards in the Web UI, and a Prometheus metrics
endpoint for your own monitoring stack.

## The dashboards

### Home

The Web UI landing page (`/ui/`) says what waits for you, what is unhealthy and
what happened. **Needs you** lists what waits, with its action: the first rows of the
inbox (approvals, questions, failed work), requests waiting on your approver
device, and the error checks of the last doctor report anyone ran, with its
age. Its count is the inbox's count. **Health** lists problems only: a spend
spike and readiness checks that are not ok. When nothing waits and nothing is
unhealthy, the page shows one line, "All clear".

**What happened** lists what Vornik did in the last 7 days, newest first, at
most 20 rows. Each row is a link and names its project and age:

- a job that is done, failed, was cancelled or waits for you;
- a [mission](missions.md) that reported, asks, sleeps or ended;
- a request that was approved or refused;
- a configuration change that could not be loaded.

Jobs of one mission (or one project) that end the same way within an hour of
each other are one row: "12 jobs done". Subtasks are left out unless they wait
for you. Of a mission you see its last question, not earlier ones. A failed load
of the configuration is shown until the next attempt or a restart.

You see only the projects you may open. Mission rows, requests decided on an
approver phone and the configuration row need the right to those pages. A row
says so when its text may repeat words from an outside source.

### Diagnostics

The overview under **Diagnostics** (`/ui/diagnostics`) keeps the statistics in
**At a glance**: task counts, spend over 24 hours, 7 and 30 days and the month,
the response cache's savings, active tasks and chats, a countdown to the next
[autonomy](autonomy.md) evaluation per project, the memory pipeline,
learning, the judge's last 24 hours, and the model leaderboard. Spend and
Projects show the spend windows and the autonomy countdown too. The same area
holds the engineering views: live runs, tasks, executions, memory and quality.

### Analysis

- **Spend** (`/ui/spend`, under **Results & cost**) — the cost deep-dive (below).
- **Trends** (`/ui/insights/trends`, under **Results & cost**) — daily throughput and success-rate over a
  trailing window, plus a recovery-events series when recovery tracking is
  wired.
- **Tool budget** (`/ui/insights/tool-budget`, under **Manage**) — a histogram of how many tool
  calls executions actually use, plotted against the
  [complexity-tier budget](cost-and-caching.md#dynamic-per-role-tool-budgets),
  with mean / P50 / P95. Use it to tune budgets to reality.

### Health

Admin-gated health tabs under `/ui/admin/health/` cover the daemon's operational
state: **leases** (lease status and recent lease transitions — the surface for
diagnosing stuck or lost work), the stuck-execution **watchdog**, **MCP** server
reachability, **runtime** probes, and **cluster** leader/heartbeat status.

## Spend and cost-efficiency

The spend dashboard (`/ui/spend`) slices cost by window (24h / 7d / 14d / 30d),
project, source, task, role+model, and **API key**. Alongside total cost and
token counts it surfaces a few efficiency signals.

Embedding spend appears under the role **Memory · Embedder** and the source
**Memory embedding**. It is included in every rollup on the page — a deployment using a hosted embedder can see what
ingest and retrieval cost, not only what chat cost. The LLM reranker that
reorders recall candidates appears as **Memory · Reranker** (source **Memory
reranking**).

- **How each cost is known** — a line under the total splits it into charged by
  the provider, calculated from prices, and self-hosted; a table compares charged
  with calculated per model
  ([where a cost figure comes from](cost-and-caching.md#where-a-cost-figure-comes-from)).
- **Input ratio** — prompt tokens as a share of prompt and completion tokens.
  Input served from a provider's cache is not counted. A persistently high ratio
  flags context bloat.
- **Cache hit ratio** and **dollars saved** — how much the provider's
  [prompt caching](cost-and-caching.md) is actually saving, after the extra price
  of cache writes. The embedding cache
  and Vornik's own response cache have their own tiles.
- **Estimated token counts** — a `~` before a token figure means at least one
  call behind that line reported no token count, so the total is partly derived
  from text length rather than measured by the provider. Embedding backends
  differ here: an OpenAI-compatible endpoint reports usage and Bedrock Titan
  reports an input-token count, while Bedrock Cohere reports neither. The marker
  exists so an inferred number is never mistaken for a measured one when
  reconciling a provider bill.
- **Effective cost per success** and its **drift ratio** — cost per *useful*
  result (spend divided by successful outcomes), and how the recent window
  compares to a baseline. A cheap model that fails often can cost more per
  success than an expensive one that doesn't; the drift badge (green/amber/red)
  flags when that's getting worse. See
  [Cost and caching](cost-and-caching.md#effective-cost-per-success).

### Spend per API key

The **Spend per API key** table attributes LLM cost to the key that
authenticated the call, so you can see which integration is spending — a
companion session, a CI caller, a script hitting `POST /tasks`.

Read it as *per key*, not *per person*. A key is minted per (project, client,
session), so one teammate routinely holds several and each shows as its own row;
plenty of keys have no person behind them at all. Vornik's user accounts (admin
UI logins, sessions, approvals) are a separate concept and are not what this
table groups by.

An administrator sees every row. A project member sees the page's totals and the
rows of their own keys: the key they sign in with, or the keys bound to their
account. The [Adoption page](../security-model.md#identity-chat-channels-and-who-sees-what)
works the same way.

Rows land in **Unattributed** when the spend has no reliable key behind it:
dispatcher chat, memory background workers, the project wizard, UI authoring
assist, and the fix-it doctor. Also, since 2026-12-24, the write judge of taint
review mode `judge` (source **Write judge**), and since 2026-12-31 the checks
that a model answers and the rewrites `vornikctl` makes for an erasure. Those are shown as one bucket
rather than guessed at. Attribution starts at the migration that added it — spend recorded before
then stays unattributed, with no backfill.

A key's own **spend cap** (`vornikctl companion grant --budget-usd`) is a
narrower number than its row here: the cap counts spend on tasks the key
created, while the table also includes task-less calls the OpenAI-compatible
chat proxy attributes to it. Both resolve the key the same way; they differ only
in which rows they count.

A key at its cap is refused new work: a `delegate`, an agent-to-agent request
and, since 2027.1.0, a task made with `POST /projects/{project}/tasks` (402
`BUDGET_EXCEEDED`). It is also refused a retry of its finished work and a fork of a
run. Work that waits (paused, or for an approval or an answer) can still go on.
Since 2027.1.0 each task of the key that has not ended counts towards the cap too,
with the project's `budget.reservation_estimate_usd` (1 dollar when not set). So
requests at the same moment cannot all pass near the cap, and a key with 10
dollars left can have 10 such tasks open at once. The refusal says how many are
open. A key below its cap with no open task always gets one more.

!!! warning "Upgrade note: caps may start binding where they didn't"

    Before per-key attribution existed, the cap could only recognise a key
    through the marker left by companion `delegate`, so tasks a key created
    through the REST API (`POST /tasks`) were invisible to it — that spend was
    effectively uncapped. After upgrading, both paths count. A key whose cap
    looked like it had headroom may be at or over it, and its next `delegate`
    will be refused with `BUDGET_EXCEEDED`. Nothing is retroactively billed;
    only the gate's view widened. If you rely on caps, check
    `vornikctl companion keys` against the per-key rows on `/ui/spend` before
    upgrading and raise any cap that was sized against companion traffic alone.

From the CLI, `vornikctl memory cache-stats` reports cache effectiveness. (Note:
`vornikctl cpc` is the cross-project-call ledger, not a cost command — there is no
`vornikctl spend`.)

## Prometheus metrics

vornik exposes Prometheus metrics at **`/metrics`**. Enable the dedicated metrics
server and point your scraper at it:

```yaml
metrics:
  enabled: true
  addr: ":9090"            # dedicated metrics listener; scrape http://<host>:9090/metrics
  require_admin: false     # when true (with auth on), the main-port /metrics needs a token
  # scrape_token: "…"      # a read-only credential accepted alongside the admin key
```

`/metrics` is also mounted on the main API port. When you run with
[authentication](../features/auth.md) on and set `require_admin: true`, the
main-port endpoint requires the admin key or a dedicated scrape token; the
separate `metrics.addr` listener is the intended scrape target — bind it to a
trusted interface.

Every `/metrics` that answers without a credential (the dedicated listener
always, and the main-port endpoint unless `require_admin` is set with auth on)
serves only requests addressed to an IP address, `localhost`, the daemon's
public base URL host, or a name listed in `server.accepted_hosts`. This stops
a web page from reading your metrics through DNS rebinding. If your scraper
reaches vornik by another name (for example a compose service name such as
`vornik:9090`), add that name to `server.accepted_hosts`; otherwise the scrape
gets `403`.

The exported metrics cover, in plain terms:

- **Task and execution lifecycle** — active, started, completed, failed,
  cancelled, retried counts, and durations.
- **Queue, scheduling, and leases** — queue depth by status, how long tasks wait
  before running, leases acquired and expired, and recoveries of expired leases.
- **LLM cost and tokens** — dollar spend per project and per model, prompt and
  completion tokens, tool-calling iterations, what cache reads saved, and what
  cache writes cost above plain input.
- **Model quality** — per role and model: success rate, effective cost per
  success, and rates of parse failures, schema violations, refusals, and
  degenerate loops.
- **Tool calls, autonomy, and cross-project orchestration** — tool invocation
  counts, autonomy approval resolutions and configured caps, cross-project
  call and spawn counts, and outcomes of agent-recorded
  [backlog deposits](autonomy.md#backlog-autonomy-and-agent-deposits)
  (accepted, or rejected as a duplicate, a secret hit, over the per-task cap,
  or in cooldown).
- **Scheduled updates (task-kind reminders)** — task-kind fires per project,
  outcome deliveries by success/failure, fires skipped because the prior run
  was still going, delivery-time channel-send failures, outcomes that had
  nowhere to go (no channel resolver, the channel not configured, or a person who has
  no access to the project any more), stuck-`firing`
  rows the crash-recovery sweep reclaims, and updates released because their task
  ended without a notice. See the
  [vornikctl reference](../reference/vornikctl.md) (`reminders` group) for the
  `text` vs `task` kinds and pause/resume.
- **HTTP and process** — request counts, durations, in-flight requests, plus
  standard Go/process collectors.

OpenTelemetry tracing can be enabled alongside metrics with `tracing.enabled` and
`tracing.endpoint`.

See the [Configuration reference](../reference/configuration.md) for every
`metrics.*` key and default.
