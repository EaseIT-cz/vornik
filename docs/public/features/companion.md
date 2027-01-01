---
sources:
    - path: internal/api/companion_artifacts.go
      sha256: 7d718e841d6e255ad1a22d0c06d83b3995e8b49a7a23795975eb22b94d8ffe9c
    - path: internal/api/companion_mcp.go
      sha256: f61b7ca90330c7cf45e6d386d209b397e8b474afb6e4fe61a0e5f6f4c2bf3448
    - path: contrib/claude-code-companion/.claude-plugin/plugin.json
      sha256: d51894c210ace1efa623b146a428da9923863bc0132dc0c84fd236433359cb98
    - path: contrib/codex-companion/.codex-plugin/plugin.json
      sha256: a5eed21205c9802ae9a04dc587a7a23a69139a8060cdb0807738813fa5388b53
---
# Companion plugin

!!! note "Community Edition"

    Included in the free, open-source **Community Edition**. See [Editions](../editions.md).


The vornik **companion** connects your host LLM session to a running vornik
daemon. It ships as a Claude Code plugin and as a Codex plugin; both use the
same companion MCP endpoint and scoped key model. It gives you two things
without leaving your coding session:

- **Project memory** — semantically recall what vornik knows about the repo
  you're in, and deposit notes back into that memory.
- **Async delegation** — hand long-running work (reviews, audits, research,
  bulk ingestion) to vornik's agents, then poll for the result — so the heavy
  lifting runs on vornik's compute instead of burning your editor's context.

The plugin talks to the daemon over MCP-over-HTTP and is gated by its own
scoped key, so it never needs your admin credentials.

## The tools

The companion exposes these MCP tools. Each refuses an argument it does not declare, naming it and the arguments it accepts, so a misspelt or unsupported argument is an error rather than silently ignored (daemons that advertise `companion-strict-args`). Two exceptions keep older `vornikctl bench` clients working: `recall` accepts and ignores `max_tokens` (a number), and `delegate` accepts `project` only when it names the key's own project, where the task runs anyway; any other `project` is refused. An argument sent twice in one call (`{"workflow":"a","workflow":"b"}`) is refused too, so the call that runs is always the call that is recorded.

| Tool | Purpose |
|------|---------|
| `recall` | semantic search over the project's memory (ranked snippets + provenance; each hit carries its author, below; optional `author_id` filter) |
| `remember` | deposit a note into the project's memory |
| `recent_memory` | the most recently learned chunks, newest first (each carries its author; optional `author_id` filter) |
| `list_scopes` | list the repo scopes the project's memory is partitioned into, and the live chunk count per author key |
| `memory_correct` | soft-refute a wrong or stale memory chunk, optionally storing the correction |
| `memory_list` | what the key's project memory holds, newest first, a page at a time (short id, age, source, origin, author, snippet), or a search; optional `author_id` filter; carries `export_url`, the link to the memory page on the paired approver device |
| `whoami` | show this key's project, the repo scope your calls resolve to right now, the database this daemon writes (so a destructive tool can verify its target instead of trusting a name you typed), the instance's role (`instance_role`: `production`, `test` or `dev` as the operator set it in config, or `unspecified`; models are told to trust it over the database, project or host name, and not to infer a role from those names when it is `unspecified`), and this project's embedding readiness — how much of its memory is semantically searchable, plus the embed-queue depth, so a caller can wait for ingest to finish instead of querying a half-indexed corpus. Also reports the daemon's build revision and its resolved embedding model, which a benchmark needs to attribute a run to a release and to an embedding space. And the key's spend: `budget_spent_usd` (lifetime, the figure the key's budget cap is checked against) and, for a capped key, `budget_remaining_usd`. A missing `budget_spent_usd` means the spend could not be read, never zero. |
| `report_problem` | build an anonymized problem report + prefilled issue URL for you to review and submit |
| `delegate` | queue an async task on vornik; returns a task id and a poll hint. For a broker workflow that proposes no writes, `max_age_seconds` (up to 900) reuses your own run of the same workflow with the same inputs started at most that long ago, instead of running it again (`reused: true`, `as_of`) |
| `call_ticket` | a one-use ticket for one `delegate` call by this key, valid for 5 minutes. The Claude Code plugin's `/upload` and `/rag-ingest` ask for one when Claude Code keeps the key from them (a key saved only in the plugin's options); they send the files with it. A ticket cannot call any other tool or mint another ticket; a key holds at most 10 unused |
| `status` | check a delegated task's status and attempt number; after a failed attempt it also names the step that failed and its error class, so you can see a retry is running. Outside a broker project a failed task's last error is included, redacted: a line that holds a secret reads `[withheld: secret]` (`result` returns it the same way). While the task runs it carries `progress`: the running step, its position (step 2 of 3) and when it started. A task held because an interrupted config change is waiting for the operator carries `paused`: the journal id, since when, and who resolves it (the operator, on their approver device or on the host; the assistant cannot); for a task your key started, `spent_usd` gives what its steps cost |
| `task_logs` | read and follow a task's live log (steps, tool calls, attempts), redacted, page by page with a cursor; a call can wait up to 25 s for the next event, returns at most 64 KiB, and reports `complete` when the task has finished. A retried task moves to its newest attempt by itself |
| `task_explain` | why a task failed: its failure class, each step's outcome, the failure-class playbook (cause and suggestions) and the last error, redacted. No model is called |
| `daemon_log` | agent admin keys only: recent daemon log events about your own projects (task lifecycle, MCP connections): time, level, component, ids, the MCP server, a closed code such as `auth_rejected` for a refused connection, and the event's message when it is one of Vornik's own fixed messages. No free text from your tasks. At most the last hour |
| `doctor` | agent admin keys only: which of your projects' MCP servers are not connected and why (a closed code), and the tasks that failed in the last 24 hours by class. Read-only |
| `result` | fetch a completed task's output inline; completed results include `execution_id` for retrieving that run's files, and `end_message` when the workflow says something about the way it ended, such as a part that is missing (left out for a broker workflow, a broker project, and every task read with a broker-project or agent admin key); while the task runs, the same `progress` as `status` |
| `list_artifacts` | list a completed run's permitted output files by `task_id` and `execution_id`; returns artifact IDs and metadata, never storage paths |
| `read_artifact` | read a permitted output by task, execution and artifact ID; text inline, binary as a short-lived download URL |
| `cancel` | cancel a task that hasn't finished, including one waiting on its child tasks or for input: stops its running execution, so no further step runs and the project's next task can start. A task awaiting approval is not cancelled here; it is approved or rejected |
| `reply` | answer a question your own task asked and resume it (`text` up to 4,000 characters; pass `checkpoint_id` to answer the question you saw). Not for approvals, budget or untrusted-content decisions, which the operator answers, nor for broker tasks |
| `subscribe` | agent admin keys only: register the key's one webhook for event notices, `{url, credential?, kinds}`. A new or changed URL or credential is approved on the paired phone first; changing only `kinds` applies at once. See "Event subscriptions" below |
| `unsubscribe` | agent admin keys only: delete the key's event subscription and withdraw any approval it waits on |
| `propose_schedule` | broker-project keys only: ask the user to let one of the key's workflows run on a schedule; the user approves it on the paired phone. See "Schedules a key proposes" below |
| `list_schedules` | broker-project keys only: this key's schedules, each with its state, next run and last run |
| `remove_schedule` | broker-project keys only: stop one of this key's schedules, or withdraw its proposal; no approval needed |
| `list` | list recent companion-created tasks for the project; an agent admin key may name another project of its own namespace with `project` (its slug or full id), or every project it can see with `project: "*"` (advertised as `companion-list-all-projects`). Each row carries its `task_type`. With `task_type`, `list` returns only this key's tasks with exactly that `task_type`, in any project and of any age (at most the newest 1000, with `truncated: true` when there are more), so an empty answer means no such task: give each run its own `task_type` to find it again after a lost answer (advertised as `companion-list-task-type`; not combined with `project`) |
| `catalog` | show which workflows this key may delegate to, with cost estimates and whether each can reach the network |
| `skill_propose` | propose a knowledge skill (instructional know-how) as a draft (needs `skill_write`) |
| `skill_search` | find the built-in skills, and with `skill_read` the project's active and trusted knowledge skills, by scope, domain, role |
| `skill_get` | fetch one skill's full body: a built-in (`builtin:<name>`) with any key, a project skill with `skill_read` |
| `skill_list` | enumerate knowledge skills by maturity for management (needs `skill_read`) |
| `skill_approve` | promote a draft skill to active — the human gate (needs `skill_admin`) |
| `skill_reject` | retire/revoke a knowledge skill (needs `skill_admin`) |
| `skill_set_global` | set/clear a skill's cross-project (global) reach (needs `skill_admin`) |

The `skill_*` tools are the client surface of the daemon-owned **knowledge-skill
store**: instructional know-how authored from any client (a proven procedure, a
hard-won gotcha) that, once approved, is served to swarm roles and every
companion client. They are distinct from the `SWARM-SKILL.md` capability skills
(workflow + roles) and share no storage with project memory. A proposed skill
lands as a `draft` and never fires until an operator with a `skill_admin` key
approves it. A skill can also be marked **global** (`skill_propose global:true`
or `skill_set_global`) so it injects into every project's roles, not just its
home project — the way a procedure captured in your companion project reaches
the autonomy roles. See [Knowledge skills](knowledge-skills.md).

Skill responses include the current `version`, `proposed_at`, and
`proposal_date_estimated` (true when a legacy proposal date is estimated).
After reviewing a `skill_get` response, send that version as
`expected_version` to `skill_approve` or `skill_reject`. A superseded
revision is refused without changing the newer proposal. Omitting
`expected_version` keeps compatibility with older MCP callers by selecting
the current revision when handling the request; it cannot ensure that this
is the revision you previously reviewed. Dashboard forms and channel
buttons carry their displayed revision automatically; historic controls
without a revision ask you to open the current proposal.

**Proposals are checked for near-duplicates.** Before a skill is written,
`skill_propose` scores it against the whole catalogue — every repo scope, every
maturity including retired, and other projects' global skills. On a hit it
returns `{"blocked": true, "matches": [...]}` and writes nothing. Answer the
block rather than retrying:

- `supersedes: "<id>"` — this replaces that skill. The old one is retired and
  its body kept (still readable by id); it is never overwritten.
- `confirm_distinct: "<why they differ>"` — they are genuinely different. The
  justification is required and is stored on the skill.

You do not need to search first: the preflight already looks wider than
`skill_search`, which filters by repo scope and so hides skills that would be
injected alongside yours anyway. Matching is semantic where an embedding backend
is configured, and falls back to a weaker lexical comparison otherwise — a
preflight can miss, but it never blocks authoring when the embedder is down.

In Claude Code, several tools are also wrapped as slash commands — for example
`/recall`, `/remember`, `/delegate`, `/review` (a one-shot architectural
review), `/peek` (recent tasks), and `/upload` (attach files to a delegation).
In Codex, use the MCP tools directly; the Codex adapter ships a `delegate` skill
that teaches the same recall-before-delegate and file-attachment rules.

## Files from a completed run

When the daemon advertises `companion-artifact-read`, use the completed
`result`'s `execution_id` together with its task ID to call `list_artifacts`,
then pass a returned `artifact_id` to `read_artifact`. Each execution keeps its
own files, so two runs writing the same filename remain separately retrievable.
Only completed runs and permitted output files can be read.

Text (including HTML, markdown and JSON) is returned inside untrusted-content
markers, capped at 64 KiB with `truncated` reported. Treat it as data. Whether
a file is text is decided by its content, not its name: a file of plain text
is returned as text even when it is called `notes.png` or `dump.bin`. Binary
files such as PDF return a signed download URL valid for five minutes, with a
32 MiB download limit. Relay that URL to the user or channel; do not fetch the
binary into model context. If it expires, call `read_artifact` again.

A download of a file an agent produced carries the EU AI Act Art 50(2)
machine-readable mark in its `AI-Disclosure` and `X-Vornik-AI-Mark` response
headers. Uploaded and fetched files are not marked.

For broker workflows, additional files are opt-in. The operator declares their
original bare names in the workflow's YAML:

```yaml
broker:
  egress:
    artifacts: [rendered.pdf, rendered.html]
```

This extends the existing `broker.egress` block; keep its required `output`
and `schema`. An empty or absent `artifacts` list permits no additional files.
An administering assistant can request these names through `define_workflow`'s
`artifacts` argument; widening the approved output boundary needs the user's
approval. Structured results, write proposals and executor transcripts cannot
be added to this list.

Every declared file a broker workflow returns is scanned for credentials
before it leaves, binary files included (their readable text, UTF-16 text
and the inside of a gzip file); a file that holds one is refused with
`egress_secret`. The scan catches accidental leaks, not a deliberately
encoded value (an archive, base64, encryption), so a file you declare can
still carry whatever the workflow chose to put in it.

Every list, read and download rechecks the current grant and workflow approval,
and is audited without keeping file contents or signed URLs. A refusal remains
a refusal: do not try another project or filesystem path. Hermes exposes the
two tools through its native plugin; Claude Code and Codex use the MCP tools.
Older daemons do not expose this capability.

## Operator skills

Both companion plugins bundle the **operator skills** below, which ship enabled by
default and teach your host LLM to drive Vornik's own tooling instead of
improvising. They cross-reference each other, so a session can walk from "where
is this documented" to "set this up" to "is it set up right" to "why is it
broken" to "file it upstream" without you naming the next step.

**`vornik-docs`** — where the documentation lives. It carries the site map and
an order of preference that puts your **installed** CLI's own `--help` first,
then a local checkout, then this site, and the model's own recall last — used to
decide where to look, never as the answer. It exists because the characteristic
failure when answering Vornik questions is a confident, plausible, nonexistent
config key or CLI flag, and that failure is expensive: unknown keys are
frequently ignored, so you get no error and the setting silently does nothing.
The skill also states where the docs deliberately stop, so an honest gap is
reported rather than filled in.

**`configure-vornik`** — configuring a deployment: daemon settings, projects,
swarms, workflows, models, secrets, channels. It leads with the config
hazards that silently no-op an otherwise correct change. The registry tree
holding `projects/`, `swarms/`, and `workflows/` is resolved by a *fallback
chain*, not one environment variable, and `vornikctl`'s chain differs from
the daemon's — so a file can be perfectly valid and still sit in a directory
the daemon never reads. `VORNIK_CONFIGS_DIR` is honoured only when the
directory already contains all three subdirectories; otherwise it is skipped
with no error at all. The skill then pins the apply loop — validate with
`vornikctl doctor`, `vornikctl config reload`, then **confirm** with
`vornikctl config reload-status`, where validation errors actually surface —
and the restart-versus-reload boundary: systemd resolves the daemon's
environment only at start, so unit and env-file edits need a restart.
Most settings in the config file need one too.

It also helps you choose a model for every assistant role and every memory
step, the knowledge graph included. It lists what each one uses now, suggests
one with the reason, asks before any work goes to a remote provider, tests the
model with one call, and then switches it and checks.

**`develop-with-memory`** (Claude Code, Codex, and Hermes with a memory key) —
changing code in any repository: recall before reading code, design before
changing it, keep memory current. Every `recall` answer carries a
`design_record`: how many of the hits returned are design-class (spec or
decision) chunks stored with this repository's scope and not produced by a
workflow (a review of a design is not the design). When chunks with no scope
crowd the results and none of the repository's own designs made the cut,
Vornik counts again with the strict scope and says what that found. The skill trusts only
those as the repository's design, so a project with few written designs is
never told a design exists because another repository's ranked highly. Where
there is none, it offers to write an as-built record of the part being
changed, from its code, configuration and measured behaviour, have it reviewed
(`companion-doc-review`), and only then ingest it with the repository's scope,
one part at a time rather than in a whole-repository crawl. In Claude Code,
`VORNIK_DESIGN_FIRST=off` leaves the design-first rules out for a repository
that keeps its designs elsewhere.

**`validate-install`** — checking a deployment against the
[reference architecture](../reference/reference-architecture.md): the expected
shape of a healthy install, and where yours diverges. Strictly read-only, which
matters more than it sounds — `POST /api/v1/config/reload` looks like the natural
way to ask whether the registry is valid, and it answers by *applying* the tree,
so an audit could push a half-edited file into service. The skill's discipline is
**configured versus observed**: a config value is a statement of intent, never
evidence of behaviour, so it reads the daemon's resolved state from the boot log
and then the usage ledger that proves the subsystem actually ran. Findings are
split by severity, because the failure mode of a validator is noise — absence of
an optional subsystem is never reported, and neither are your names or model
choices.

**`troubleshoot-vornik`** — diagnosing a deployment that is down, degraded,
or failing tasks, routed by symptom. Daemon down goes to
`vornikctl doctor --offline`, the static escape hatch that needs no running
daemon. Degraded goes to `vornikctl doctor` and `doctor feature`. A failed
task goes to `vornikctl task explain` and then `vornikctl playbook show
<CLASS>` — the failure-class corpus that already carries a written
remediation for the error the executor stamped. The skill also states plainly
which findings `--fix` can repair and which are diagnostic only, so you don't
get sent in a circle.

**`report-problem`** — filing an **anonymized** Vornik problem report (a bug,
a crash, a misbehaving swarm, or an install failure) as a prefilled
`github.com/EaseIT-cz/vornik` issue. The work is done by the deterministic
`vornikctl report` CLI (rich diagnostics when the daemon is up, `--offline`
static checks when it is down) plus the quickstart installer's own failure URL
for pre-daemon install errors; the skill is the guardrail — review the
anonymized body before submitting, and you file it under your own GitHub
account (nothing is ever posted automatically).

**`vornik-admin`**: working as an administering assistant. It is in the Claude Code, Codex and Hermes bundles. It applies only to an assistant connected with an **agent admin key**, which can set up its own projects, workflows and connections in its own namespace, with you approving each change on your phone.

The skill tells the assistant to:
- start with `describe_installation`;
- build teams, not individuals: a project is a domain, a workflow is a capability, and the swarm is a team of roles, each with only the tools its job needs;
- hand work between steps only through files under `artifacts/out/`, with only the last step writing `result.json`;
- never ask for or accept a credential in chat (it calls `request_credential`, and you enter the value on your phone);
- say plainly what you are about to approve;
- treat every write as a proposal you approve one by one;
- declare an MCP server's transport: streamable HTTP by default, `"transport": "sse"` for an SSE server, and ask you rather than guess when a server does not answer streamable HTTP;
- ask which account to use when you have two at one provider, and give each its own connection label and credential name;
- stay inside its namespace.

Vornik also serves the same text to such a key directly: in the MCP `initialize` instructions (`server/discover`, for apps on MCP 2026-07-28) and as `describe_installation`'s `how_to_work`. So an assistant without the bundle, such as Claude Desktop, still gets it. No other key ever sees it.

**Working alongside Vornik.** Every companion connection, except one bound to a broker project, also receives a short set of working rules in its MCP `initialize` instructions (or `server/discover`, on MCP 2026-07-28): delegate the user's work to Vornik first (unless doing it yourself is quicker, it depends on what only your session holds, or the user asked you not to), never wait idle and never delegate just to stay busy, never send a secret or personal data to a workflow, check what comes back, recall before delegating, and write side problems and the user's ideas down instead of chasing them. The `delegate` skill in the Claude Code and Codex bundles opens with the same text, and the Claude Code SessionStart hook plants it again after each compaction. A memory-only key skips the two delegation rules. A broker key gets none of it: a broker serves one request, and the `vornik-broker` skill already says how.

## Project memory and repo scope

`recall` and `remember` operate on the memory of the vornik **project** your key
is bound to. Because one project can back several repositories, every note
carries a **repo scope** — a token derived from the repo you're working in. A
recall returns matches for the current scope plus anything marked
cross-cutting, so two repos served by the same project don't pollute each
other's results. Claude Code resolves the scope from your checkout's git remote
in its SessionStart hook. Codex's SessionStart hook does not do this, so its `delegate`
skill and plugin prompt give the model a command that prints the same token, to
pass explicitly as `repo_scope` on every memory call.

A user name, password or token in the clone address
(`https://user:token@host/owner/repo`) is left out: the scope is
`host/owner/repo`. Plugins before Claude Code 0.56.2, Codex 0.48.2, Cursor 0.5.2
and opencode 0.4.2 kept `user:token` in it. If your address held a credential,
replace that credential; notes stored under the old scope are no longer found
until an operator moves them with `vornikctl memory scope retag`.

As a backstop for clients without an automatic injector, a companion key can be
minted with a **default repo scope** (`vornikctl companion grant --repo-scope
<token>`). When set, the daemon stamps that scope on any `recall` / `remember` /
`recent_memory` / `delegate` call that omits `repo_scope`, so a forgotten
argument can't silently land a note un-scoped. An explicit per-call `repo_scope`
still overrides the key default — keep passing it on a key reused across repos.

Three scope values are worth distinguishing:

- a **specific token** (`github.com/<org>/<repo>`) — the note is scoped to that
  repo; a recall in a different repo won't see it.
- `"*"` — **cross-cutting**. The note applies across every repo the project
  serves and surfaces in every scoped recall. Use it for project-wide material
  like coding standards, policies, and operator-wide conventions:
  `remember(content="…", repo_scope="*", class="policy")`. It works from any key
  (an explicit `repo_scope` always overrides the key default).
- **NULL** (no scope) — the legacy/uncategorized bucket for notes ingested
  before repo scopes existed. A non-strict recall still surfaces NULL-scoped
  notes across scopes (a migration-grace fallthrough), but `strict_scope=true`
  drops them. Don't deliberately deposit NULL for project-wide notes — use
  `"*"` instead; NULL is meant to be promoted out of via the retag CLI.

`recall` matches the current scope plus `"*"` plus (when `strict_scope` is off)
NULL-scoped notes. `strict_scope=true` narrows to the current scope plus `"*"`
only — handy for spotting NULL-scoped leaks or confirming a scope is actually
populated.

The scope holds on every path a recall can take, including the extra rounds
Vornik runs when a first search finds too little: those rounds look further
within your scope, never outside it. The same scope applies to `memory_correct`
with a `wrong_claim`: it searches what a default `recall` from that repository
shows, so a claim made in one repository never refutes another repository's
note. The memory hint a `delegate` returns is drawn from the same scope.

A `wrong_claim` never refutes a correction an earlier `memory_correct`
stored, even when the claim matches it best. The result lists every match it
passed over in `skipped`, with the reason (`protected_correction`,
`below_floor`, `over_cap`), so the assistant can refute one deliberately with
`chunk_ids`. Pass `dry_run: true` to see what a claim would refute without
changing anything. A `correction` is stored the way `remember` stores a
note, through the same checks (a credential in it is redacted), and the
result says whether it was stored (`correction_decision`).

```text
/recall how does the scheduler lease tasks?
/remember the broker API rejects fractional shares with error 10243 — keep shares whole
```

**Documents or reviews.** Memory holds your documents and also the reviews that
workflows wrote about them, and `recall` searches both. To get only one kind, pass
`class`: `spec` returns documents, `decision` returns reviews and rulings. Without
`class` nothing is left out.

Notes go through vornik's full ingest pipeline (secret scanning, dedup, policy),
and large content should be sent through the ingest workflow rather than a single
`remember` call.

A note's `class` is a label. Whatever class you give it (`spec`, `decision` or
another), a `remember` note lands unverified, at companion confidence (at most
0.3), and expires: after the class's own lifetime, or 30 days for `spec` and
`decision`, unless you set `ttl_days`. A note never becomes verified or part of
the design record on its own. To make a design authoritative, ingest the document
through the ingest workflow.

### Re-ingesting a document

When you change a document and ingest it again, recall should serve the new
version, not both. Claude's `/rag-ingest` sends each file's path within its git
repository (`docs/design/index.md`, say) along with the bytes. That path is
the document's identity: ingesting the same path again, in the same repo
scope, retires the earlier versions, and recall serves only the newest. Two
different files that share a name, such as two `index.md` files, stay
separate because their paths differ.

`/rag-ingest` takes the repo scope from the repository that holds the files,
not from the directory you run it in. It refuses an upload that mixes files
from two repositories, or a repository with loose files, and names the scopes
it found, so each repository's files land under their own scope. A file
outside any repository is ingested as before, with no path. Codex, staging
files by hand, sends the same `path` field on each input artifact, with the
repository's `repo_scope`. A path is an identity only within a scope, so
Vornik refuses a delegation that sends a `path` without a repo scope (unless
the key or the project has a default scope).

### Where an ingested document is verified

A document a companion ingests is verified against its repository: Vornik
keeps its own read-only clone of each repository (commits and trees, no
files) and checks that the uploaded bytes are the file on the default branch.
A recall hit says `verified`, `unavailable: …` (the repository could not be
reached, so the document is trusted as an upload) or `unverified: …` (for
example a draft not yet pushed; it is re-checked automatically).

Repositories on github.com, gitlab.com, bitbucket.org and codeberg.org are
cloned with no configuration. For a self-hosted forge, list it in
`config.yaml`:

```yaml
memory:
  provenance:
    forges:
      - name: corp-gitlab
        kind: gitlab              # github, gitlab, gitea, forgejo or git
        scope_prefix: gitlab.example.com/8443   # how the repo scope starts
        base_url: https://gitlab.example.com:8443
        token: "${CORP_GITLAB_READ_TOKEN}"       # or token_file: /path
        allowed_projects: [team-a]               # empty = every project
        max_repo_depth: 3                        # GitLab subgroups
```

- `scope_prefix` is written the way the repo scope is: a port in the remote
  URL becomes a path segment (`gitlab.example.com/8443/group/repo`).
- Use a read-only token (GitLab `read_repository` and `read_api`; Gitea and
  Forgejo `read:repository`). It is used only by the daemon, never handed to
  an agent, and only for the projects in `allowed_projects`.
- A GitHub repository is also cloned with a project's own GitHub App
  installation when that project's `github:` block names the repository's
  owner.
- When a repository cannot be cloned (too large, or the clone fails), a
  `github`, `gitlab`, `gitea` or `forgejo` forge is asked through its API
  instead; a document verified that way reads `verified (forge API)`.
- `replace_default_hosts: true` stops cloning from the four public hosts.
- These settings are read when the daemon starts; restart it after a change.

`vornikctl doctor` (check `memory_provenance_clone`) lists the configured
forges and every repository refused in the last day, with the fix.

Documents ingested before paths existed carry only a file name. Re-ingest them
with a current plugin, then retire the old versions with
`vornikctl memory supersede-legacy-documents -p <project> --scope <scope> --root <checkout>`.
It is a dry run until you add `--apply`, and it leaves alone any name that more
than one file in the checkout shares.

### Keeping repository docs current in memory

A project can mirror parts of its repository into its memory, so that docs
stay current without anyone re-ingesting them. List path prefixes in the
project's configuration:

```yaml
repo_scope: github.com/acme/widgets
memory:
  mirror_paths: [docs/public/, docs/guides/]
```

Once an hour, after Vornik fetches the default branch into its clone, it
ingests every Markdown file under those prefixes whose current version it
has not ingested yet. Each file is read from the clone, so it is `verified`
like a companion ingest of the same file. The new version replaces the old
one. A file deleted or changed on the branch has its old version withdrawn
by the same hourly check.

- A file whose front matter says `disclosure: never` is kept out. So is a
  file whose front matter does not parse, and a file that lists
  `disclosureExclude` sections, because mirroring it whole would include
  them. Versions of such a file that the project already holds leave its
  memory too, also those you ingested by hand.
- For a project that only your own team can ask, set
  `mirror_marked_files: true` beside `mirror_paths`: the marked files are
  mirrored as well, whole, excluded sections included, and everyone who can ask
  the project can then read them. Never set it on a project that answers customers.
  Switched off again, those files leave the memory after the next restart or
  when they change; switched on once more, each comes back when it next
  changes.
- A file over 512 KiB is skipped, and at most 200 files are ingested per
  project per hour; the rest follow in the next pass.
- Text the ingest gates refuse is quarantined as usual, and is tried again
  only when the file changes.
- `vornikctl doctor` (check `memory_provenance_clone`) shows each mirroring
  project's last pass, file counts by outcome, and warns when a file failed
  or the clone could not be read. The metric is
  `vornik_memory_mirror_files_total{project_id,outcome}`.
- `mirror_paths` needs `repo_scope`, and each entry ends in `/`. It is read
  on every pass, so a config reload applies a change.

### Digging harder when the fast answer misses

`recall` is tuned for interactive use: one search pass, ranked by fusing semantic
and keyword matches, back in well under a second. When that misses something you
are confident is in there, pass `sufficient` to switch to the slower,
higher-quality retrieval mode:

```text
/recall sufficient=true which design covers the fork-bomb PID limit
```

In that mode a language model re-orders the hits by relevance. It costs an extra
model call and takes noticeably longer, which is why it is off by default. It
works only when the operator has turned the reranker on
(`memory.reranker.enabled`); without it you get the ordinary order. The answer's
`retrieval_method` says which you got: `context-assembly+rerank` or
`context-assembly`.

### Dating a note

By default a note is filed under the moment you deposited it, and `recall`'s
date filters match on that. When you are recording something that *happened* at
a different time — an incident from last March, a decision taken in Q1, a
meeting note written up a week later — pass `event_time` so date-filtered recall
finds it by when it happened rather than by when you stored it:

```text
/remember event_time=2026-03-14 the ibgateway warm-up outage traced to a stale session cookie
```

It accepts `YYYY-MM-DD` or full RFC3339. Leave it off when you don't know, and
recall falls back to the deposit time exactly as before. A value that isn't a
date is rejected rather than quietly ignored, so a typo can't file the note
under the wrong clock without telling you.

This matters most for bulk ingests: a whole document set deposited in one pass
shares a single deposit timestamp, so without `event_time` a query like "what
changed in July" matches all of it or none of it.

## Delegation

`delegate` hands a job to vornik and returns immediately with a task id and an
estimated time — you keep working while a swarm agent does the task on vornik's
infrastructure. `status` and `result` poll it. Because the work happens on
vornik and `result` returns only the final output artifact, a long review or
audit doesn't consume your editor's token budget. File-bearing workflows must
receive files as `inputArtifacts`; Claude's `/upload` command wraps that flow,
while Codex should call `delegate` directly with base64 `inputArtifacts`. When
the target workflow declares `require_input_artifacts`, the daemon stages your
upload as a raw file rather than extracting it into project memory first — so
the agent reads exactly the bytes you sent, and no client has to opt into that
behaviour.

An upload that cannot fit the reviewing agent's context is refused at delegate
time rather than part-way through the run. The refusal says how much you sent,
how many prompt tokens that is, and what the budget was:

```
ARTIFACTS_EXCEED_CONTEXT: 248 KB of staged artifacts is about 84718 prompt
tokens, against a usable budget of 41808 of the reviewer's 100000-token context
```

The remedy is to split the upload — one delegation per subsystem or per file —
and to quote what the agent needs from a large document inline in the prompt
instead of attaching the whole thing. This is worth refusing early because the
alternative is what used to happen: the agent runs, spends its budget, and then
fails on its output contract, so you pay for a review you do not get.

The check applies only to workflows where an agent reads the upload. An
ingest workflow with no agent step, such as `companion-rag-ingest`, stores each
file directly and is exempt, so a large document can be ingested whole.

One note on `/upload`'s output, because its failure used to be quiet. A run that
completed prints `VORNIK_UPLOAD_END` as its last line; output without that
marker means the command was cut before it ran and there is no task to poll,
however much the rest of it looks like a success. Backticks in a prompt used to
cause exactly that and no longer do (bundle 0.24.0) — the commands' shell blocks
are fenced, so a backtick is ordinary text. A line consisting of three backticks
still closes a fence, which is what the marker is there to catch.

The shipped delegation workflows include:

- **architectural review** — a second opinion on a diff, PR, or design doc
  (handy as a pre-merge gate),
- **test-coverage audit**, **doc review**, **data validation**,
- **research gather** and **report summarize**,
- **contract review** — a contract's legal substance, read as the
  counterparty's lawyer would (below), and
- **RAG ingest** — bulk-load files into the project's memory.

`catalog` lists exactly which of these your key is allowed to run. A key
minted with a `--workflows` list never gains a workflow added later: to use
a new one, mint a key that lists it, or one without `--workflows`.
A key with a list also lists, reads, watches and cancels only tasks of the
listed workflows; for any other task it gets "not found" (since 2027.1.0).

**Contract review** answers what a doc review does not: is this the right
instrument, or is it doing another contract's job; what is each party's
regulatory role (GDPR controller, processor or sub-processor, sector
secrecy); do the data flows, places of processing and sub-processors match
what the contract promises; what would the other side refuse; and where do
we over-commit. Attach the contract **and** its context: the counterparty's
profile, the proposal, and your own legal records (sub-processor list,
decision log). It also searches the project's memory for those records,
and says when it found none. The contract goes to the model your
`complex` tier names, which may be a remote provider; the review is not
stored in project memory. It is not legal advice, and it says when human
counsel must read the contract. When you're
about to delegate something vornik may already know, `delegate` can surface a
hint from memory first, so you don't spend compute re-deriving it.

**Vornik agents cannot browse.** An agent can only act through the tools its
role grants, and most companion roles hold nothing that reaches the network —
so handing one a URL gets you a fluent answer assembled from nothing at all.
`catalog` reports this per workflow as `network_access`, either `none` or
`possible`, next to the description. A `delegate` whose prompt contains a URL
is refused outright when the target workflow is `none`, rather than queued and
reported as under way.

To get external pages into project memory, fetch them in your editor with its
own web tools, save them as local files, and send those files to the
**RAG ingest** workflow — `/upload` in Claude Code, or `delegate` with base64
`inputArtifacts` in Codex. If a URL in your prompt is incidental — a link
quoted for context in a diff you want reviewed — pass
`acknowledge_workflow_cannot_fetch: true` and the delegation proceeds.

## Broker projects: a front-end agent without the keys

The companion can also serve a **front-end agent**, a conversational assistant
such as Hermes Agent that your users talk to all day. The pattern is privilege
separation: the front agent holds **no credentials** for your mailbox, CRM or
accounts. Vornik holds them. When the front agent needs something from those
systems, it runs a **broker workflow** on Vornik and gets back a distilled
result. It never gets raw access or raw content.

A **broker project** is an ordinary project with `broker: true`. Everything
about it is stricter:

- **Broker workflows only.** A key on a broker project can run only workflows
  that declare a `broker:` block, and a broker workflow runs nowhere except in
  a broker project.
- **An answer that asks.** A workflow whose answer asks the person something
  sets `expects_reply: true` in its `egress` block. `catalog` lists it, and
  `result`'s `egress` block always carries it (true or false), so a voice
  client can listen for a reply instead of announcing. Vornik keeps no
  conversation state: the reply is a new turn. An agent that sets it through
  `define_workflow` needs the user's approval on their phone.
- **Typed inputs, no prompt.** A broker workflow declares an `input_schema`.
  `delegate` takes `inputs` that must match it, and refuses a free-text
  `prompt`. Every string input must be bounded (`enum`, a date or time
  `format`, or `pattern` with `maxLength`), or be marked `x-untrusted: true`
  with a `maxLength` of 512 or less. All untrusted strings together may carry
  at most 1024 characters. Untrusted values reach the broker's agent wrapped as
  data, never as instructions.
- **A document in, as a declared input.** A top-level input may be declared
  `{type: string, x-untrusted-document: {max_bytes: N, media_type: T}}`, with
  `T` one of `text/plain`, `text/markdown` or `text/x-diff` and `N` at most
  262,144 bytes (two such inputs per workflow, 524,288 bytes together). The
  front agent passes the text as the input's value; `delegate` refuses it if
  it is larger, not valid UTF-8, or holds a NUL. The text is never put into
  the prompt: each step finds it as a read-only file at
  `artifacts/in/<property>.<ext>`, labelled as untrusted data, and `result`
  never returns it. `inputArtifacts` stay refused.
- **One document out.** `result` returns only the file named in
  `egress.output`, validated against `egress.schema` and capped at
  `egress.max_bytes` (at most 64 KiB). No other artifact of the task is
  returned, a document that is too large is refused rather than truncated, and
  `status` reports a closed `error_class` instead of the raw error text. Every
  string in the document is scanned for injection phrasing and, by default,
  wrapped as third-party data.
- **No memory, no skills.** Keys on a broker project cannot use `recall`,
  `remember` or the skill tools, and `vornikctl companion grant` refuses to
  grant them there. Give the front agent its long-term memory in a separate
  project, with a key minted `--no-delegate`.
- **Read-only tools, declared.** Each MCP server a broker workflow uses must be
  marked `broker_read_only: true` in the project, with an explicit
  `allowed_tools` list, and the workflow's roles must name each tool exactly.
  Vornik cannot check that a server's tools only read; that flag is your
  statement that they do.

A minimal setup, with two keys in two projects:

```bash
# the project that holds the mail server, with broker: true in its config
# (configs/examples/broker-mail.yaml is a complete example)
vornikctl companion grant -p broker-mail --client hermes --workflows mail-digest,mail-reply --budget-usd 5
# the front agent's memory, which can never delegate
vornikctl companion grant -p assistant-memory --client hermes --memory-all --no-delegate
```

`result` accepts `wait_seconds` (up to 25): the call is held open until the
task finishes or the time runs out, so a chat agent does not have to poll.

**Completion push.** A harness that can receive a webhook passes
`notify: {url, token}` to `delegate` (when the daemon advertises
`companion-push`). Vornik then POSTs `{task_id, state}` when the task ends
(`COMPLETED`, `FAILED`, `CANCELLED`, or `CLOSED` for one closed while it waited),
and `{task_id, action_id, action, state}` when a proposed write changes state.
While the task waits on you it also POSTs `{task_id, state: "input-required",
checkpoint_id}` once per question it asks, and `{task_id, state:
"approval-required"}` when it waits for an approval (approvals stay on the
paired phone). Two questions have different `checkpoint_id`s; dedupe on
`(task_id, state, checkpoint_id)`, and ignore an `input-required` for a task
you have already seen end.
To answer, call `reply {task_id, text, checkpoint_id}` (when the daemon
advertises `companion-reply`): `status` shows the question as
`open_question`, and passing its `checkpoint_id` makes sure you answer the
question you saw. When the question offers to abort, the text `abort` or
`abort: <reason>` ends the task, and `reply` returns the status `CANCELLED`.
`reply` works only on a task your key started, and not on
a broker task; approvals are given on the paired phone.

**Schedules a key proposes.** A key of a broker project can ask for one of its
workflows to run on a schedule (when the daemon advertises
`companion-schedules`):

```
propose_schedule {workflow: "morning-brief", cron: "0 7 * * *",
                  timezone: "Europe/Prague", inputs: {"topic": "calendar"},
                  until: "2027-06-30T00:00:00Z",
                  notify: {url: "https://hooks.example/vornik"}}
```

- **Approval.** The answer carries an `approval_url`. The user sees the
  workflow, the schedule in words, the next three runs, the inputs, the end
  and the push address on the paired phone. Nothing runs before the user
  approves, and what runs is exactly what was approved. Without a paired phone
  the proposal is refused. One that nobody decides expires after 7 days.
- **Changes.** A schedule never changes. Propose the new one with
  `replaces: "<id>"`: the old one runs until the new one is approved.
- **Stopping.** The key calls `remove_schedule`. The user opens *Scheduled
  runs* from the phone's Approvals page and taps Stop. Both take effect from
  the next run.
- **The key's grant.** Every run checks the key again. When the operator
  takes the workflow from the key, revokes the key or disables its owner, the
  schedule stops running and shows as `blocked`. It runs again only if the
  grant returns; a revoked key's schedules never do. Rotating the key keeps its
  schedules.
- **Limits.** At most hourly; 10 active schedules and 3 waiting proposals for
  one key; 10 proposals an hour; inputs up to 2048 bytes. Inputs that look
  like a credential are refused. Runs count against the key's budget cap
  and the project's budget and task limits, as delegated runs do.
- **Runs.** `list_schedules` names each schedule's last run, and `list` with
  the schedule's id as `task_type` lists its runs; read one with `status` and
  `result`. `list` without `task_type` does not show them. A run missed by
  more than 15 minutes, because the daemon was down, is skipped.
- **Push.** `notify` takes a URL only and sends no bearer. The body is a
  delegated task's, plus `schedule`, the workflow id.
- **Agent admin keys** give a workflow its `schedule` with `define_workflow`
  instead. `agent_admin.enabled: false` turns both off.

**Scheduled runs push too.** An agent's `define_workflow` schedule may name
a push target, `notify: {url, credential}`, approved on the phone with the
schedule. Each run it starts then pushes like a delegated task, and the
body adds `schedule` (the workflow id). `credential` names a credential of
the agent's namespace that holds the bearer token (request it with
`request_credential`); until it is set, the pushes carry no bearer. It must be
the push's own: a credential that a connection uses is refused, and so is a
credential with an `http` URL. The approval says that the credential is sent,
and to which host.
Pushes carry ids and closed states only, with `Authorization: Bearer <token>`
if you gave one; fetch anything else with `status` or `result`. A push can
arrive twice or report only the latest state, so treat it as a prompt to
check, not as the record. Delivery is retried on later passes and survives a
daemon restart. After 10 failed passes (at least 5 minutes) a push is given
up, and that also survives a restart; the task's next state is pushed again,
and the doctor's `companion_push_abandoned` check names what was given up. The response to `delegate` says `"push": "registered"`, or
`"not_registered"` if the webhook could not be stored (the task still runs;
poll it). A `notify` the daemon refuses creates no task.

**Event subscriptions.** An agent admin key can register one webhook that
hears about its whole namespace, not one task (when the daemon advertises
`companion-subscribe`):

```
subscribe {url: "https://hooks.example/vornik", credential: "HOOK_TOKEN",
           kinds: ["approval", "action", "run", "inbox", "credential", "connection"]}
```

- **Who may subscribe.** Only an agent admin key, because its new target is
  approved on the paired phone. Any other key is refused with
  `SUBSCRIBE_NEEDS_AGENT_ADMIN`. `credential` names a credential of the
  key's namespace that holds the bearer; its value is read at each send, so
  a rotated credential reaches the subscription. A token value is refused,
  and so are a connection's credential and a credential with an `http` URL.
- **Approval.** The first `subscribe`, and any later one with a new URL or
  credential, answers `awaiting_approval` with an `approval_url`. Nothing is
  sent to a URL before the user approves it there. While a new URL waits,
  the approved one keeps receiving; if the user rejects the new URL, or the
  request expires after 7 days, the old one stays. A rejected or expired
  first request deletes the subscription. `unsubscribe` deletes it at any
  time, and so does revoking the key; rotating the key carries it over.
- **The body.** One POST per event: `{event_id, kind, state, subject_id,
  project_id?}`, ids and closed states only. `subject_id` is the approval
  request id, action id, task id, credential name or connection name.
  `project_id` is absent for approvals and credentials.
- **What a key sees.** Approvals and credentials of its own namespace;
  actions, runs, inbox items and connections of its namespace's projects.
  Never another namespace's events, and never a kind it did not subscribe.
  A new subscription starts at the newest event: no backlog.
- **Delivery.** In event order, at least once: dedupe on `event_id`. Each
  POST is tried twice per pass with a 10 s timeout, redirects refused,
  through the same address guard as other pushes (allowed private ranges
  come from the key's home project). A failed event stops that
  subscription's pass and is retried every pass; other subscriptions and
  task pushes go on. After 7 days of failures the subscription is
  `disabled`; `subscribe` again with the same URL resumes it from where it
  stopped.
- **Gap.** Events are kept 7 days, whether or not `retention.enabled` is set. A subscriber that falls further behind
  receives one `{kind: "gap", state: "events_lost", from_event_id,
  to_event_id}` naming the lost window, then the events after it; re-read
  state with `list_my_setup`, `status` or `list`.
- `whoami` and `list_my_setup` show the subscription: `state`
  (`pending_approval`, `active`, `disabled`), `kinds`, `url`, `pending_url`,
  the credential name and `failing_since`, never a token. The doctor check
  `companion_subscriptions` names failing, disabled and stuck ones.
  `push_credential_not_sent` names each schedule and subscription that pushes
  without its credential because its address is `http`: set it up again with
  an `https` address.

Pushes go to public addresses only, unless the project lists the private
range the receiver lives in:

```yaml
companion_push:
  # RFC 1918, fd00::/8-style unique-local, or 100.64.0.0/10 (Tailscale and
  # similar overlays). List the narrowest range that reaches your agent: in
  # some clouds 100.64.0.0/10 fronts provider-internal services.
  allowed_cidrs: ["192.168.1.0/24"]
```

Loopback and link-local addresses are always refused, redirects are refused,
and a hostname is judged by the address it resolves to when Vornik connects.

**Upgrading.** Nothing changes for existing keys or plugins until you set
`broker: true` on a project. Deploy the new daemon before you add that flag:
an older daemon rejects a project file containing it. Plugins detect support
through the `companion-broker` and `companion-result-wait` flags in
`/api/v1/capabilities` and fall back on an older daemon. `vornikctl companion
grant --no-delegate` refuses to hand out a key from a daemon too old to honour
the flag: it revokes the key and tells you to upgrade.

**Offering a key fewer tools.** Every tool a client is offered costs it
prompt space on every turn. `vornikctl companion grant --tools
recall,remember` makes a key that is offered, and may call, only those
tools (each must be one its other settings allow; any other call answers
`TOOL_NOT_ALLOWED`). An OAuth member entry takes the same list as `tools:`.
Like `--no-delegate`, `--tools` revokes a key from a daemon too old to
honour it.

**A longer default life for notes.** A note saved with `remember` expires
after 30 days unless the call passes `ttl_days`. A client that will not
pass it on every call, such as a voice assistant, can be given a key-wide
default: `vornikctl companion grant --remember-ttl-days 3650`, or
`remember_default_ttl_days: 3650` on an OAuth member entry. The value is 0
(the 30-day default) to 3650 days. A call's own `ttl_days` still wins. It
changes only how long a note lasts, not how far it is trusted. Like
`--tools`, the flag revokes a key from a daemon too old to honour it.

**What this does and does not promise.** The front agent never holds the
credential and never sees content outside the declared egress schema. That is
not the same as "nothing sensitive reaches it": a summary of a sensitive email
is itself sensitive. Injection phrasing in the source data is reduced and
labelled, not made impossible, which is why a broker workflow cannot write
anything on its own: at most it proposes a write that a person approves (see
below). If you ever set `broker: false` on a broker project
again, run `vornikctl memory wipe --project <project>` first. The project's
memory holds summaries of every broker task, and without the flag they become
recallable.

### Proposed writes: a person approves every one

A broker workflow may **propose** a write, such as a reply to an email,
instead of performing it. The workflow declares each kind of write under
`broker.proposes`: the MCP tool that performs it and an `args_schema` bounding
the arguments the agent drafts. The agent writes a proposal file; it never
holds the tool. After the task completes, the proposal appears in `/inbox` as a
**Needs approval** card showing the tool, the requesting key and the complete
arguments, with the fields a model drafted from third-party content flagged.
**Approve & send** binds to exactly those arguments, and the daemon then calls
the tool once. Nothing retries a write: if the daemon cannot tell whether a
call reached the vendor, the action is left `unknown` for an operator, who
checks and records the outcome with `vornikctl broker-action resolve`.

Writes are off unless you turn them on. They need:

- `broker.writes: on` in the daemon config (default `off`; while off, a
  workflow that proposes is refused at `delegate` with
  `BROKER_WRITES_DISABLED`, and read-only workflows keep working);
- an MCP server in the broker project declared `broker_write: true`, listing
  the tool in `allowed_tools` (see [MCP tools](../guides/mcp-tools.md)).

The front agent sees each proposed write in `result` and `status` as an
`actions` list of `{action_id, action, state, expires_at}`, never the
arguments and never the tool's response. `state` is one of
`pending_approval`, `approved`, `executing`, `executed`, `failed`, `rejected`,
`expired`, `unknown`, `proposal_missing` and `proposal_invalid`. `catalog`
lists each workflow's `proposes` as `{action, tool}`, and the daemon
advertises `companion-broker-actions` in `/api/v1/capabilities` while writes are
on. If the action store cannot be read, `result` and `status` for a proposing
workflow fail with a retryable error rather than report no actions. An
unapproved proposal expires after its `approval_ttl` (default 24 hours).
When a Telegram bot is configured, operators get a message with the project,
the task and a link to `/inbox`: no arguments, and no way to decide from
Telegram.

The shipped reference is the `mail-reply` workflow: it finds one message,
drafts a reply the operator reviews in `/inbox`, and returns only whether the
message was found and a one-line summary of the draft.
`configs/examples/broker-mail.yaml` declares the send-capable server it needs.

**Hermes Agent** has a ready-made plugin in `contrib/hermes-companion/`. It
adds the broker tools, a skill teaching Hermes when to use them, a hook that
announces finished tasks, and a `vornik` memory provider. Since 0.8.0 an entry
Hermes removes from its own memory is forgotten in Vornik too (refuted, so no
longer recalled; the record stays until retention or the operator erases it),
and `/vornik-memory` and `/vornik-forget <id>` let the user see what Vornik
keeps and forget one item. Since 0.11.3 a line Hermes forgot and later adds
again is recalled again, while an item forgotten with `/vornik-forget` or
corrected as wrong stays forgotten even if the same text is stored again (a
reworded note is a new memory). Since 0.15.0, `/vornik-memory` pages
through everything Vornik keeps and `/vornik-memory export` prints the link
to the approver device's memory page.

**Who wrote a memory.** Every chunk records the id of the key that
deposited it, set by the daemon from the authenticated key; a workflow's
chunks record the key that created the task. Results show the key's current
name and id: `author` and `author_id` for a deposit, `requested_by` and
`requested_by_id` for a workflow's output, which an agent wrote at that
key's request. No chunk stores a copy of a name, so renaming a key changes
what every result shows, and a deleted key, or a key of another project,
reads as unknown. A `remember` call cannot set or change any of this: an
`author` or `author_id` argument is refused. `recall`, `recent_memory` and
`memory_list` take an `author_id` filter, which matches a key id, never a
name; on `recall`, and on `memory_list` with a `query`, it applies to the
top 50 hits, and both report how many of those it withheld
(`author_withheld`). `list_scopes` returns `authors`: each key's id, current
name and live chunk count. Key names reach every reader of the project,
models included, so name keys without personal names if that matters to
you; `companion.author_attribution: false` hides authorship from every
result and stops recording it (the read side takes effect after a
restart). Chunks written before this was recorded were backfilled where one
key's deposit matched the chunk exactly, or where a workflow's task named
its creator.

**Seeing and exporting memory, from any assistant.** `memory_list` works the
same for Claude Code, Codex and Hermes: it lists what Vornik's memory holds
for the key's own project, never another project, and never what a broker
workflow learned. To forget an item, the assistant calls `memory_correct` with
its id and `reason: "forget_command"`. The full export is a download on the
memory page of your paired approver device (`/ui/approve/memory`), as JSON or
Markdown, and never passes through the model. That page also lists what your
broker workflows learned, which you can read and forget there but not export.
Forgetting stops every assistant from recalling the item; the record stays
until retention removes it or the operator erases it, and an assistant's own
memory file is not changed. Setting Hermes up, including Hermes and Vornik
under separate OS users, is in [Set up Hermes with Vornik](../guides/hermes-setup.md).

The shipped reference is the `mail-digest` workflow with the `broker-swarm`
swarm: a digest of recent mail carrying sender domain, time, category, whether
it needs a reply and a one-line summary, and never a body or an address.

## Setting it up

This is the setup for a **coding assistant** (Claude Code, Codex). For
Hermes, or any other front-end agent, use the broker setup in
[Set up Hermes with Vornik](../guides/hermes-setup.md) instead: the key
below grants developer workflows and the knowledge-skill store, which a
front-end agent should not have.

For **Claude Desktop and Cowork**, mint the key the same way, then follow
[Use Vornik from Claude Desktop and Cowork](../guides/claude-desktop.md): one
command connects them, with no Node and no token in Claude's config.

For **any other agent** (Gemini CLI, opencode, Cursor and others), follow
[Use Vornik from any agent](../guides/any-agent.md): `vornikctl companion
connect generic --print` prints the MCP entry to paste, and `vornikctl
companion instructions --write AGENTS.md` gives the agent Vornik's working
rules.

On the **daemon** side, an operator prepares a companion project and mints a
**companion-scoped key** (a plain API key won't be accepted on the companion
endpoint). Each companion key may make 5 requests a second, with bursts of
up to 50; past that the endpoint answers 429 with `Retry-After`. Change or
turn off that default with `api.rate_limit.companion_key` (`rps`, `burst`,
`off`) in `config.yaml`:

```bash
# confirm the daemon advertises the companion capabilities
curl "$VORNIK_URL/api/v1/capabilities"

# mint a scoped key (printed once) — memory + knowledge-skill capable
vornikctl companion grant \
    --project companion-$USER \
    --client claude-code \
    --workflows companion-architectural-review,companion-rag-ingest \
    --budget-usd 5 --memory-all --skill-all
```

`--memory-all` and `--skill-all` are the recommended default for a companion
project: they grant RAG (`remember`/`recall`) and the full knowledge-skill
store (`skill_read`/`write`/`admin`) so you can capture and approve procedures
without a second grant. Narrow them per key — e.g. `--skill-read --skill-write`
(propose but not self-approve), or drop `--skill-all` entirely for a
delegate-only key. `--memory-all` = `--memory-read --memory-write`.

Use `--client codex` instead when minting a key for the Codex plugin. For Codex
(no SessionStart scope injector), add `--repo-scope github.com/<org>/<repo>` so
memory calls that omit `repo_scope` inherit the right scope by default.

The key's allowed workflows, spend cap, and memory + skill permissions are
enforced server-side from the key itself — never from the request. The spend cap
counts what the key has spent across the tasks it created, including tasks it
created through the REST API rather than `delegate`; the per-key row on
[`/ui/spend`](../guides/observability.md#spend-per-api-key) is the same
attribution, over a wider set of rows. A task of the key that has not ended counts too,
with the project's `budget.reservation_estimate_usd` (1 dollar when not set), so
a key cannot queue work far over its cap. A key with 10 dollars left can have 10
such tasks open; the next one is refused with `BUDGET_EXCEEDED` until one ends
or is cancelled. A key below its cap with no open task always gets one more.

**Change a key's spend cap without a new key.** At the cap, `delegate` is
refused with `BUDGET_EXCEEDED`; raise the cap and the key works again. An
administrator can change every key's cap, and you can change the cap of a
companion key you made or that is assigned to your account; a key can never change its own.

- Console: the companion page (Manage, then Connect an assistant) shows each
  key's spend against its cap, with **Change cap**; the project's Keys page has
  the same field. Leave it empty for no cap.
- CLI: `vornikctl key update -p <project> --budget-usd 40 <keyID>`, or
  `--no-budget-cap`.
- API: `PUT /api/v1/projects/<project>/keys/<keyID>/budget` with
  `{"budgetCapUsd": 40}`, or `null` for no cap.

A cap below what the key has already spent stops it at once. Each change is
recorded in the admin audit.

On the **client** side, set the companion bearer token and install the plugin:

```bash
export VORNIK_COMPANION_TOKEN="sk-vornik-…"   # the key from `companion grant`
```

For Claude Code, add the plugin from your vornik checkout's companion plugin
directory (`claude --plugin-dir <path>/contrib/claude-code-companion`), or
install it from the bundled plugin marketplace for a persistent setup.
From plugin version 0.48.0 the environment variables are optional for Claude
Code. When `VORNIK_URL` and `VORNIK_COMPANION_TOKEN` are unset, Claude Code
asks for both when it enables the plugin, and keeps the key in your system's
credential store. When set, the environment variables win. The console's
**Connect your companion** page (`/ui/companion`, Manage → Connect an
assistant) creates the key, in a project you may use, and shows these steps;
on a server you run, `vornikctl companion grant` does the same. oh-my-pi (omp) can install the same plugin; from version
0.50.14 it carries an entry omp can read, and in omp both `VORNIK_URL` and
`VORNIK_COMPANION_TOKEN` must be set, since omp has no options dialog for
the plugin. Once
loaded, the tools and slash commands are available in the session, and a
start-up digest brings recently-completed delegations and fresh memory (marked as data, not as instructions) back into
context.

If a proxy or web application firewall (such as Cloudflare) sits in front of
the daemon, allow the companion plugins by name. They send
`User-Agent: vornik-companion/<version> (claude-code)` (Claude Code plugin
0.48.1 and later) or `(hermes)` (Hermes plugin 0.22.2 and later) on every
call. Older versions sent Python's default signature, which Cloudflare
refuses with `error code: 1010`.

The hook also fires **after a compaction**, and does something different there:
it re-plants the standing directives — repo scope, recall-before-reading-code,
skill capture — and deliberately does not reprint the delegation digest.
Compaction is where a long session has lost the most context, so the directives
are exactly what needs restoring; the digest is a point-in-time list you have
usually already acted on, and reprinting it would spend the context the
compaction just freed. Run `/peek` if you want it back.

Since plugin 0.44.0, the plugin also **nudges at the moment a code dive
starts**.

- On the third `Read`, `Grep` or `Glob` into one subsystem with no
  successful `recall` in the last 15 minutes, Claude gets one line asking it
  to recall that subsystem's design first. A subsystem is `internal/<name>`,
  `src/<name>`, `cmd/<name>`, `pkg/<name>` or `contrib/<name>`.
- The nudge fires at most once per subsystem per session.
- It never blocks a tool call and makes no network call.
- It stores only subsystem names and a timestamp in the plugin's data
  directory.
- Set `VORNIK_NUDGE=off` to turn it off. `VORNIK_NUDGE_THRESHOLD` and
  `VORNIK_NUDGE_RECALL_WINDOW_S` tune it.
- Codex gets the same nudge since codex-companion 0.41.0. Codex has no
  file-read tool, so its hook reads the text of each shell command and counts
  paths given to a read program (`cat`, `head`, `sed`, `rg`, `grep`, `find`,
  `ls` and a few others). It parses the text and never runs it. Codex runs
  the hook only after you trust it at the "Hooks need review" prompt.

Since plugin 0.50.0, Claude Code also gets **just-in-time hints** from the
project's hint catalogue.

- After a `git commit`, Claude is asked to send the diff for review. After
  an edit to a design document, it is asked to ingest the document; that
  includes a design written by a shell command (a heredoc, a redirection,
  `tee`, `sed -i`, `cp` or `mv`), which the hook reads from the command
  text and never runs. After a
  test run that failed, it is asked to recall the symptom first.
- Each hint fires at most once per session, never blocks a tool call, and
  makes no network call on a tool event. The hooks store hint ids and
  counters only, never a command, a path or output.
- At the next session start the plugin fetches the catalogue and reports,
  for each earlier hint, whether Claude called the hint's tool within 10
  calls. A hint followed in fewer than 2 of its last 10 firings turns off
  for 14 days in that project.
- Turn hints off with `VORNIK_HINTS=off`, or per project with
  `companion.hints: off`; mute one with `companion.mute: [<id>]`.
  `vornikctl companion hints -p <project>` lists each hint's state and
  follow rate.
- Codex gets the same hints since codex-companion 0.45.0, from the same
  script. Codex gives a hook no exit status, so a failed test run is
  recognised from its output, and a failed commit still shows the review
  hint. Codex runs the new hooks once you trust them.
- Hermes gets them since its plugin 0.23.0, with the memory key set, from
  a Python port of the same rules held to the same test cases. A hint is
  added to the result of the call that fired it, marked as Vornik's, and
  only hints Hermes can act on are shown. Hermes also gets Vornik's
  standing rules in each new session's system prompt, and, when it edited
  files and is about to finish with a hint not followed, one request to
  follow it or say why not. See
  [Hermes setup → What Vornik teaches Hermes](../guides/hermes-setup.md#5-what-vornik-teaches-hermes-plugin-0230-and-later).

For Codex, install `codex-companion` from the bundled Codex marketplace at
`<path>/.agents/plugins/marketplace.json`, or load the plugin directly from
`<path>/contrib/codex-companion`. Do not install the Claude marketplace at
`<path>/.claude-plugin/marketplace.json` into Codex; that package carries the
Claude manifest and will not register the companion MCP server in Codex. The
Codex plugin exposes the same MCP server, a Codex-native `delegate` skill and
the nudge and hint hooks, but no Claude-only slash commands and no start-up digest. The bundled Codex MCP
entry targets `http://localhost:8080`; for a remote daemon, override the MCP
entry locally:

```bash
codex mcp add vornik \
  --url <remote>/api/v1/mcp/companion \
  --bearer-token-env-var VORNIK_COMPANION_TOKEN
```

Keep the repo plugin portable: do not put host-specific URLs or shell-style
expressions such as `${VORNIK_URL:-http://localhost:8080}` into the plugin
`.mcp.json`. Codex does not expand that syntax and will fail before the MCP
handshake. If the local override supplies the remote daemon URL, disable only
the plugin-bundled MCP server in `~/.codex/config.toml` while leaving the plugin
itself enabled so its skill remains available:

```toml
[plugins."codex-companion@vornik".mcp_servers.vornik]
enabled = false
```

## From a GitHub Actions job, without a stored secret

A workflow can call the companion with the ID token GitHub issues to its run
instead of a key's secret, so nothing secret is stored in the repository.
You bind a key to one workflow file on one branch. The key's project,
workflows, budget, expiry and revocation apply as usual. It works with
github.com, not with GitHub Enterprise Server.

**1. Make the key and the trust.** On the Vornik host, for the repository
`acme/app` and a Vornik at `https://vornik.example.org`:

```bash
vornikctl companion grant -p ci-review --client github-actions \
    --workflows companion-architectural-review --budget-usd 10 --oidc-only
vornikctl companion trust-github --key <key id> -p ci-review \
    --repo acme/app --repo-id "$(gh api repos/acme/app --jq .id)" \
    --ref refs/heads/main --workflow .github/workflows/vornik-review.yml \
    --audience https://vornik.example.org
```

`--oidc-only` never prints the key's secret. `--audience` is the public
`https://` address of your Vornik, and the workflow must ask for exactly the
same text. Without the flag it is the address `vornikctl` itself uses, which on
the host is usually `http://localhost:8080` and is refused.

**2. Add the workflow** as `.github/workflows/vornik-review.yml` on `main`. It
reviews the last commit and prints the result:

```yaml
name: Vornik review
on:
  push:
    branches: [main]
  workflow_dispatch:

permissions:
  contents: read
  id-token: write # lets the job ask GitHub for its ID token

jobs:
  review:
    runs-on: ubuntu-latest
    timeout-minutes: 30
    env:
      VORNIK_URL: https://vornik.example.org
    steps:
      - uses: actions/checkout@v4
        with:
          fetch-depth: 2
      - name: Review the last commit
        run: |
          set -euo pipefail
          # call TOOL ARGUMENTS_JSON: prints the tool's answer. It asks for a
          # new token each time, because a token lasts only minutes.
          call() {
            local token answer
            token=$(curl -fsS -H "Authorization: bearer $ACTIONS_ID_TOKEN_REQUEST_TOKEN" \
              "$ACTIONS_ID_TOKEN_REQUEST_URL&audience=$VORNIK_URL" | jq -er .value)
            answer=$(jq -n --arg tool "$1" --argjson args "$2" \
                '{jsonrpc:"2.0",id:1,method:"tools/call",params:{name:$tool,arguments:$args}}' |
              curl -fsS -H "Authorization: Bearer $token" -H 'Content-Type: application/json' \
                -d @- "$VORNIK_URL/api/v1/mcp/companion")
            jq -er 'if .error or .result.isError then error(tostring) else .result.content[0].text end' <<<"$answer"
          }
          call whoami '{}'
          git show --stat --patch HEAD > full.diff
          head -c 60000 full.diff > change.diff # a longer change is cut
          args=$(jq -n --rawfile diff change.diff \
            '{workflow:"companion-architectural-review",prompt:("Review this change:\n" + $diff)}')
          task=$(call delegate "$args" | jq -er .task_id)
          while true; do
            out=$(call result "{\"task_id\":\"$task\",\"wait_seconds\":25}")
            if jq -e .complete <<<"$out" >/dev/null; then break; fi
            sleep 5
          done
          jq -r '.artifacts[]?.content // empty' <<<"$out"
          jq -e '.status == "COMPLETED"' <<<"$out" >/dev/null
```

**3. Check it.** Run the workflow by hand from `main`: `whoami` prints the
key's project, and `vornikctl companion trusts -p ci-review` shows when the
trust last served a request. Run it from another branch: the first call fails
with a 401.

**What must match.** The repository's numeric id and its name, the ref, the
workflow file, the audience and the event (by default `push`, `schedule`,
`workflow_dispatch`) must all match exactly. A run on another branch, a fork or
a pull request gets a 401. After you rename the repository, make a new trust.
The 401 never says why; the Vornik log does, on a line that says
`GitHub Actions token refused`. Wait 30 seconds before you retry a 401: 15
within 5 minutes lock the runner's address out for 15 minutes.

**What to know before you trust a workflow:**

- Anyone who can push to the branch can use the key. For a tag
  (`--ref refs/tags/<tag>`) that is anyone who can move the tag. Protect it.
- A re-run uses the workflow file of its original commit, for up to 30 days.
  After you fix a flaw in the workflow, remove the trust and use a new file
  name if an old version must not run again.
- Only `pull_request_target` serves a pull request, and only when you name it
  with `--event`. It runs the default branch's workflow file, so name it only
  for a workflow that never runs the pull request's code.
- A GitHub environment on the job is not checked, so its approval rules do not
  protect the key by themselves.
- Someone who reads a token from a job's log can use the key until that token
  expires.

`vornikctl companion untrust <trust id> -p ci-review` removes a trust, and
revoking the key ends all of them; both take effect on the next request.
