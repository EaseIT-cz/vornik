---
sources:
    - path: docs/release-notes
      sha256: b7fa9e5e0adac1101ab3fcce7b73d6cad69a2900bf6838e0e8c694e9b8bc0980
---
# Release Notes

A curated, reverse-chronological summary of user-facing changes in vornik.
Each entry highlights what changed for you as an operator — new features,
behavior changes, and notable fixes. Internal-only changes are omitted.

!!! tip "Upgrading"
    New configuration keys are additive and default to the previous behavior,
    so upgrades generally require no config changes. Always take a backup
    before upgrading. A few releases ask you to restart the daemon to pick up
    new behavior; those are called out below.

---

## 2027.1.0 — Coanda

*Draft: this release is not out yet; sections are added as work lands.*

## 2026.12.7 — Cifa

People who use a project, not only its administrators, can edit its workflows and swarms. Every model an Ollama or OpenAI-compatible client such as Home Assistant is offered now works. A companion key saved in the Claude Code plugin's settings works for every command. The database moves to a pinned image, and backups run every day.

**Before upgrading:** the update moves the database to a pinned image and installs a daily backup timer; read the upgrade requirements below.

### Upgrade requirements

- **Upgrading installs a daily backup.** The updater adds a timer that writes a restorable archive every night into `~/vornik-backups` and keeps 7. An existing `vornik-backup` unit is left alone. Turn it off with `systemctl --user disable --now vornik-backup.timer`.
- **Upgrading moves the database to a pinned image** (Postgres 16.16 on Debian 13, pgvector 1.0.0). An install on the older image gets its text indexes rebuilt and its collation refreshed during the update, about two minutes while the service is stopped. Do not re-run the quickstart to update: it refuses to move an existing database to another image. On Helm, a post-upgrade check fails the upgrade until the rebuild is done; the chart README says how.

### New features

- **Backups run every day.** The installer and the updater add a daily backup that is checked before it is kept; `vornikctl doctor` warns when the newest is more than a day old.

- **Connecting Vornik in claude.ai or chatgpt.com gives the assistant the plugins' know-how.** How to configure and troubleshoot Vornik, report a problem, check an install, delegate work and capture knowledge skills: the assistant finds these with `skill_search` and reads them with `skill_get`, no plugin needed. See [Knowledge skills](../features/knowledge-skills.md#built-in-skills).

- **Opening your Vornik address in a browser goes to the sign-in page** instead of a password popup. Ollama-compatible clients that check the address with their key still get "Ollama is running", and connected apps are unchanged.

- **Change a key's spending cap.** The console shows what each assistant key has spent against its cap and lets you change the cap without creating a new key; you also choose the cap when you create one.

### Fixes

- **People who use a project, not only administrators, can open and edit its workflows and swarms.** They change the text the agents read: names, descriptions and prompts. Their first save gives the project its own copy, so a shared workflow stays as it was for every other project.

- **A companion key saved in the Claude Code plugin's settings works for every command.** `/upload` and `/rag-ingest` get a one-use ticket from Vornik and send your files with it; `/remember` and `/memory-correct` go through Vornik's tools. You no longer need to export the key by hand. Update the plugin to 0.55.0.

- **Every model Vornik offers to an Ollama or OpenAI-compatible client, such as Home Assistant, now works when you pick it.** A model only a provider's catalogue offered used to fail. To shorten the list, set `chat.router.client_list_providers` to the providers you want shown; models from the others are still served by name.

- **Research reports cite only sources the assistant actually read**, instead of web links it could not open.

- **Every assistant connected to Vornik gets the same, complete advice on when and how to hand it work.** Update the companion plugin (Claude Code 0.55.0, Codex 0.47.0, Cursor 0.4.0, OpenCode 0.3.0).

- **Agents can run under Podman's `keep-id:uid=N,gid=M` user namespace.** The configuration no longer refuses it, and agents run as the user it names.

- **An assistant that repeats the same request is stopped cheaply** instead of being sent a large result again each time until the task fails.

- **A research task uses the web tool it has been given** instead of answering that it has no web access.

- **The details you give a task reach the assistant doing the work.** A workflow can name the inputs it reads (such as a research topic), and they reach every step. The research workflow reads `topic` and `constraints`.

- **Anyone who can sign in to the console can create a companion key.** Manage → Connect an assistant (`/ui/companion`) now serves every signed-in user, on every install, in a project they may use. Before, only a managed instance's owner could reach it, and nothing linked it. An unknown console address now shows a "not found" page instead of the dashboard.

- **The setup page's memory step works right after you connect a model.** Test embedding and Save memory no longer wait for a page reload.

- **`vornikctl doctor` finds an agent run-as user that makes every task fail.** On rootless Podman a `runtime.run_as_user` that does not match the daemon's user is now an error with its fix, and a config reload says when such a change needs a restart.

- **Projects whose roles use the web scraper can reach it.** Where the scraper runs, installing or updating registers it, and new research and documentation projects can use its read-only tools. `vornikctl doctor` names projects that cannot reach a tool their roles name, and `vornikctl doctor --fix` connects them to the scraper.

- **A project created from a template works, or is not created.** If the new project cannot be loaded, the console now removes it and says why, instead of showing a project whose configuration check is red.

- **Memory search no longer hides chunks after a partial restore.** Chunks restored without their index records stay searchable.

- **The Claude Code plugin's commands work on a Python with no root certificates**, as on a python.org Python on macOS. They verify against the system trust store; verification is never turned off.

- **The Artifacts page works on a system install**, instead of answering "Project workspace path not configured" while tasks run.

- **The agent install guide asks whether you already have a Vornik** before installing, and connects to an existing one instead of installing a second.

- **The legal pack is updated:** privacy notice 1.4, terms 1.1, sub-processors 1.1.

### The name

**Cifa,** the eighth and last release under the name before the 2027 line, Coanda, begins in January. CIFA is *Calculatorul Institutului de Fizică Atomică*, the computer of the Institute of Atomic Physics at Măgurele, near Bucharest. Victor Toma's CIFA-1, commissioned in April 1957, was Romania's first electronic computer, and it ran only about two hours a day for two years before it was scrapped. Its line lived on: CIFA-2 in 1959, CIFA-3 in 1961 and CIFA-4 in 1962, and Bulgaria's first computer, Vitosha, was built on the CIFA-3 model. A line that ends well hands its work to the next; this release closes the year's line the same way.

## 2026.12.6 — Cifa

A bug-fix release. Claude and ChatGPT connectors added with the instance's bare address now work after sign-in, instead of failing every request. The weekly grooming run writes nothing when its checks fail. Every issue opens with what the customer gets.

**Before upgrading:** with app sign-in on, an unauthenticated `POST /` now answers with the sign-in challenge instead of asking for a password; requests that carry a credential answer as before.

### Upgrade requirements

- **With `companion.oauth` on, an unauthenticated `POST /` answers with the Bearer sign-in challenge,** where it answered Basic. Every request that carries a credential answers as before.

### The name

**Cifa,** a seventh release under the name, a bug-fix release before the 2027 line begins. CIFA is *Calculatorul Institutului de Fizică Atomică*, the computer of the Institute of Atomic Physics at Măgurele, near Bucharest; CIFA-1, commissioned in April 1957, was Romania's first electronic computer. It had about 1,500 vacuum tubes, a 512-word magnetic-drum memory and 16 instructions. Its builders kept a small machine answering whoever came to use it; this release keeps the door open for an app that knocks at the instance's front door instead of the side entrance.

### New features

- **Every issue says what the customer gets.** The issue templates ask first for one plain-words line saying what the people who use the product get from the work. The weekly grooming run adds that line, with the AI-disclosure notice, to an open issue that has none, and never replaces a line a person wrote. Turn it on with `forge.issues.customer_lines_enabled` and a per-run cap; GitHub only for now.
- **A delegated task's cost.** The companion `status` tool now returns `spent_usd`, what the task's own steps cost, to the key that started it.

### Fixes

- **An app connected with the instance's bare address works.** Claude or ChatGPT added as `https://<instance>` signed in, then failed every request. The bare address now serves the connector to an app that signed in; the documented full address keeps working.
- **The weekly grooming run writes nothing when its checks failed.** A run whose checking step stopped early still posted status comments from unchecked lines, some saying a fix had not shipped when it had. A deterministic step now sits between the check and every write and fails the run when the check did not complete. Status comments say a fix shipped only when the check confirmed it.

## 2026.12.5 — Cifa

A hosted install can now be finished from a browser alone: the admin console is on by default, and setup restarts Vornik itself instead of asking for a shell command. The ChatGPT connector signs in again. Vornik reviews GitLab merge requests and records their pipelines. Your companion can review a contract for its legal substance.

**Before upgrading:** the admin console turns on unless your config says `admin.enabled: false`. One migration backfills a column on the memory table: run the upgrade in a quiet window. A companion key minted with a `--workflows` list cannot use the new contract review until you mint one that lists it.

### Upgrade requirements

- **The admin console is on by default.** An install whose config never set `admin.enabled` serves `/ui/admin/` to administrators after the upgrade; before, it answered 404. To keep it off, set `admin.enabled: false` before restarting.
- **The packaged systemd units set `VORNIK_RESTART_ON_EXIT=1`,** so setup can restart Vornik itself. An install running a copied or edited unit keeps its copy: add the line, or a drop-in that sets it, or setup keeps asking for a manual restart.
- **Migration 282 backfills `project_memory_chunks.author_key_id` in one pass.** On one production database that touched 34,488 of 322,892 chunks in a 493 MB table. Migrations 283 and 284 are additive.
- **Contract review needs a key that lists it.** A companion key minted with a `--workflows` list cannot use `companion-contract-review` until you mint a key that lists it, or one without `--workflows`. Existing companion projects need the workflow and its `contract-reviewer` role added; projects created from the companion template after the upgrade have both.

### The name

**Cifa,** a sixth release under the name, added after 2026.12.4 was announced as the last of 2026. CIFA is *Calculatorul Institutului de Fizică Atomică*, the computer of the Institute of Atomic Physics at Măgurele, near Bucharest; CIFA-1, commissioned in April 1957, was Romania's first electronic computer. It had about 1,500 vacuum tubes, a 512-word magnetic-drum memory and 16 instructions. Its builders kept a small machine running for real work; this release keeps a hosted install working for an administrator who has only a browser.

### New features

- **GitLab merge requests and pipelines.** Vornik reviews GitLab merge requests (findings as discussions on the diff lines, approvals, comment commands, replies in the thread), turns labelled issues into merge requests, and records pipeline outcomes. A finished pipeline is read back from GitLab before it is recorded, so a retried one never leaves a stale result, and Vornik's verdict appears as a commit status. Works with gitlab.com and self-managed GitLab; measured against GitLab CE 19.7.0. See [Forge on GitLab](../features/gitlab.md).
- **Setup restarts Vornik itself.** Under the Enterprise system unit, applying setup restarts the daemon instead of telling you to run `systemctl --user restart vornik`, a command that was wrong for a system service and impossible without a shell. The console's restart banner offers a restart button where the daemon is supervised, and otherwise names the command for the unit it actually runs under.
- **Who wrote a memory.** Every memory records the key that saved it, or the key whose workflow wrote it, and the memory tools show that key's current name and filter by it. Only the key's id is stored, so renaming or deleting a key changes or removes the name everywhere; `companion.author_attribution: false` turns it off. Contributed by @veaceslav-mindru.
- **Lessons proved by replay (Enterprise).** Turn on `instinct.admission.replay_verified` and an instinct lesson reaches agents only after replays prove it: the failed task runs twice with the lesson and twice with a placebo, from the code it started on, and the lesson is admitted when both runs with it pass the tests and neither run without it does. It is off by default.
- **Contract review for companions.** `companion-contract-review` reads a contract the way the counterparty's lawyer would: is it the right instrument; each party's regulatory role (GDPR controller, processor or sub-processor, sector secrecy); whether the data flows, places of processing and sub-processors match what it promises; what the other side would refuse; where you over-commit; and where it contradicts your own legal records. Attach the contract and its context. It has no network access, the contract goes to the model of your `complex` tier, and the review is not stored in project memory. It is not legal advice, and it says when a lawyer must read the contract. Every connected agent is told to send a contract here rather than to a document review. On a non-disclosure agreement that five document reviews had passed, it found six of the seven problems the counterparty's lawyer raised, and the seventh in part.

### Fixes

- **The ChatGPT connector signs in again.** ChatGPT now describes itself as preferring `private_key_jwt` while still supporting `none`, and Vornik refused it as a confidential client. A client that supports `none` is now accepted and signs in as a public client with PKCE, as before; one that supports only confidential methods is still refused. Checked by hand with the ChatGPT website on 2026-12-18.
- **The admin console is reachable on a fresh install.** `/ui/admin/`, the control plane and the agents page answered 404 until `admin.enabled` was set by hand, so a hosted administrator could not connect an agent.
- **A failed database migration stops the daemon from starting.** On PostgreSQL a migration that failed, or a database newer than the binary, was logged as a warning and the daemon served on the old schema. It now exits with the error, as on SQLite, and the service manager restarts it, so a passing problem heals and a lasting one is in the journal.
- **Cleanups that need no setting run on every install.** With `retention.enabled` off (the default) nothing was pruned, including stored push targets with their bearer tokens and companion events. Expired sessions and keys, used pairing and sign-in codes, settled push targets and companion events older than 7 days are now removed whatever that setting says; it still governs everything else.
- **A push given up stays given up.** A webhook that failed 10 times was tried 10 more times after every restart, for up to 7 days. The give-up is now recorded; the task's next state is still pushed, and `vornikctl doctor` names what was given up.
- **`vornikctl migrate-ce` takes an inventory first,** carries everything Community runs on, and refuses on a gap instead of stopping part-way.
- **Stored errors are quoted, and owner links containing `/` or `\` are refused** (Community code-scanning alerts 213 and 217 to 219).

**Known issues.** Two crossing push deliveries for one merge request can leave the review that is running reading the older head. A task that resumes and waits again within 30 seconds, without a new question, does not get the second push. Rotating an agent admin key while its event subscription waits for approval leaves the subscription pending; unsubscribe and subscribe again.

## 2026.12.4 — Cifa

Your assistant now hears from Vornik when something needs it: a task that asks a question or waits for an approval tells it, it can answer the question in place, scheduled runs report their end, and an agent's key can subscribe one webhook to everything its namespace does. A key can be offered only the tools it needs. Every configuration parameter is now in the reference. A workflow whose last step failed no longer multiplies into a tree of identical retries.

**Benchmark: agent quality on a small model.** On Qwen4-35B-A3B on one RTX 3090, Enterprise instincts came close to Community's three attempts chosen by cross-testing on hidden tests (54.0% of runs against 56.6%, a gap the study cannot separate) on less than a quarter of their tokens (1.22M per run against 4.94M). Both lean above the 51.8% of Vornik with Enterprise features off; three attempts complete significantly more tasks (97.8% against 92.7%). Instincts also used fewer tokens than the baseline on 85 of 137 tasks (8.6% fewer per run on average). The runs had dynamic tool budgets, speed-aware timeouts and optional work off for the local model. Results, the pre-registered test and what it does not show: [Results by release](../benchmarks/results.md#agent-quality-on-a-small-model-three-attempts-instincts-and-the-baseline-2026-12).

**Before upgrading:** if an OAuth member entry lists no `workflows`, its app's next key cannot start tasks (see below). One migration removes duplicate judge verdicts on PostgreSQL, keeping the newest per task; take the usual backup. The other migrations are additive or drop duplicate indexes.

### Upgrade requirements

- **An OAuth member entry with no `workflows` now gives the app a key that cannot start tasks.** Before, such an entry's key could start any workflow in its project. Keys already given out keep their rights until you revoke them: `vornikctl key list -p <project>` shows them and `vornikctl key revoke <keyID> -p <project>` revokes one; the person's next approval gives the app the narrowed key. The daemon names each affected entry in its log at start. List `workflows` on an entry whose app should start tasks, and upgrade every daemon that shares the config before relying on this.
- **Database migrations.** On PostgreSQL, one migration deletes duplicate judge verdicts, keeping one per task (the newest, the one the console already showed), and then makes the task unique, as it always was on SQLite. Another drops indexes that a database first built from the initial schema held twice; each drop takes a lock of milliseconds. The rest add two columns to `api_keys` and three tables for event subscriptions.
- **Set `instance_role`** (`production`, `test` or `dev`) at the top of `config.yaml`, so `whoami` tells models what the instance is instead of leaving them to guess from a database name. Unset, it reports `unspecified`; any other value stops the daemon at start, and a change takes a restart.
- **Delete `chat.system_prompt` from `config.yaml`** if you set it. Nothing ever read it, so it never reached a model. The file still loads; the daemon warns at start and `vornikctl doctor` lists it under `config_undeclared_keys`.
- **Stored push targets are deleted when no push can use them.** With retention on, a push address and its bearer token are deleted 7 days after their task ends and its actions settle. Before, they were kept for good.
- **The research-gather workflow refuses questions that need the web.** It has no web access, so it answers `NEEDS WEB ACCESS` instead of citing sources from the model's own recall, and no longer saves its findings to project memory. Send web research to a workflow that can fetch pages.
- **Claude Code users on companion plugin 0.51: update to 0.52.1.** Claude Code 2.1.346 refused 0.51's MCP entry, so the companion tools were missing.
- **A push target an A2A client set on a reminder's task** is now served by the companion pusher, in the companion envelope `{task_id, state}`, instead of the A2A one. We know of no client that does this.

### The name

**Cifa,** the fifth release under the name. CIFA is *Calculatorul Institutului de Fizică Atomică*, the computer of the Institute of Atomic Physics at Măgurele, near Bucharest; CIFA-1, commissioned in April 1957, was Romania's first electronic computer. It had about 1,500 vacuum tubes, a 512-word magnetic-drum memory, 31-bit words and 16 instructions, and it managed about 50 operations a second. It ran about two hours a day for some two years, then was scrapped; nothing of it survives. Its builders made a small machine do real work, which is what this release's benchmark asks of a small model on one graphics card.

### New features

**Assistants that hear from Vornik**

- **Hear when a task needs you**: a delegated task that asks a question pushes `input-required` (with the question's `checkpoint_id`) to its `notify` URL, and `approval-required` while it waits for an approval.
- **Answer in place**: `reply {task_id, text, checkpoint_id}` answers a question your own task asked and resumes it; `status` shows the open question. It cannot answer an approval, a budget raise or an untrusted-content decision, and it does not reach broker tasks.
- **Scheduled runs tell your app**: an agent's schedule can name a push target, approved with it on the phone; each run then pushes when it ends, needs input or waits for an approval, naming its schedule.
- **One webhook for everything an assistant's namespace does**: an agent admin key can `subscribe {url, credential?, kinds}` to approvals, broker actions, runs, inbox items, credentials and connections (advertised as `companion-subscribe`). You approve each new URL on the paired phone before anything is sent to it. Each event is one POST of ids and closed states, in order; the doctor check `companion_subscriptions` names a failing one.
- **An answer that asks says so**: a broker workflow can declare `expects_reply: true`, so a voice assistant listens for the reply without its wake word. An agent that sets it needs your approval on the phone.

**Companion keys**

- **Offer a key only the tools it needs**: `vornikctl companion grant --tools recall,remember`, or `tools:` on an OAuth member entry. Each tool offered costs a client prompt space on every turn.
- **Notes that last**: `vornikctl companion grant --remember-ttl-days 3650` (or `remember_default_ttl_days:` on an OAuth member entry) gives a key's notes a default life of up to 3,650 days, for a client such as a voice assistant that does not pass `ttl_days` on every call.
- **`whoami` reports spend and role**: the key's spend and, for a capped key, what remains of its budget; and the instance's `instance_role`, which models are told to trust over names.
- **Find a task you lost track of**: `list` returns each task's `task_type`, and `list {task_type}` finds your key's own task by it, however old.
- **Home Assistant connects with one setting**: `companion.oauth.redirect_presets: [home-assistant]` allows its sign-in callback without retyping Claude's and ChatGPT's.

**Documentation and diagnosis**

- **Every configuration parameter is documented**: the daemon's config, the project, swarm and workflow files, and the environment variables, each with its default, and a release check keeps it so.
- **The doctor finds a step that can never pass**: a step that must write a file, run by a role with no file-writing tool, is reported by `workflow_swarm_compat` and logged at start.
- **The doctor warns about a reasoning model's output cap**: `role_output_cap` flags a role model with a reasoning level and a cap under 32,768 tokens, and an output-cap failure names the model, whether it was the fallback, and the setting that chose the cap.

### Fixes

- **One failed step no longer becomes ten tasks.** A failed task got a checkpoint continuation for every retried attempt, and a line of continuations reached four instead of three. Now a failed task gets one continuation, which receives the failed run's output files, and the line stops at three.
- **Deep research no longer calls a page it read "not read"** because a URL it guessed for the same page answered 404.
- **PR review findings always carry their explanation**, and the review states Vornik's own count of the findings it posted.
- **Slack with two apps in one workspace**: completion notices, reminders, turn status and operator alerts went through the first app and failed for the other app's conversations. Each now goes through the app that owns the conversation.
- **Rotating an agent admin key works.** It failed before, because a namespace may hold one live agent admin key; the new key is now created in the transaction that revokes the old one, and keeps its event subscription.
- **A failed attempt's release is retried**, logged and counted, so a task no longer waits out its lease after a lost release.
- **An unknown step type's error lists every valid type**, `decide` included.
- **Security hardening:** the Slack bot token's file check admits Slack's API host only over https; the decide step reads a candidate patch through a 4 MiB cap, and its parser no longer stops at a very long line, which could hide a change to a protected test file; an app's approval mints a key only for the entry the consent page showed; a tool name from an MCP server reaches a request header only when it is a valid tool name.

---

**Known issues.** A task that resumes and waits again within 30 seconds, without a new question, does not get the second push; its status still shows the wait. Rotating an agent admin key while its event subscription waits for approval leaves the subscription pending; unsubscribe and subscribe again. Push targets and companion events are pruned only with retention turned on (off by default).

## 2026.12.3 — Cifa

Vornik is now an MCP server that every major AI client can sign in to with OAuth: command-line clients sign in with a loopback callback, a machine signs in from any browser with a short code, and the Claude Code plugin can take its token from `vornikctl` instead of a companion key. The endpoint negotiates the protocol version and speaks MCP 2026-07-28 beside the older revisions. Agents can look at web pages, and a workflow can try up to five models at once and keep the one that passes the tests.

**One change needs action before upgrading:** a migration builds two indexes for the project page's counts, and writes to those tables wait while it builds — seconds on a small memory table, longer on a larger one. Run the upgrade in a quiet window; the rest of this release's migrations are additive.

### The name

**Cifa,** the fourth release under the name. CIFA is *Calculatorul Institutului de Fizică Atomică*, the computer of the Institute of Atomic Physics at Măgurele, near Bucharest; CIFA-1, Romania's first electronic computer, was commissioned in April 1957. Victor Toma (1922–2008) designed it; its logic design, begun in 1953, was presented at a symposium in Dresden in 1955. The team went on to CIFA-2 (1959), CIFA-3 (1961) and CIFA-4 (1962), and Bulgaria's first computer, Vitosha, was built on the CIFA-3 model. One machine started a line of computers; this release connects one server to every major AI client.

### New features

**AI clients and sign-in**

- **Vornik speaks MCP 2026-07-28**, the stateless revision with no handshake, next to the earlier revisions on the same address. Apps on 2025-11-25 and before see no change.
- **The MCP endpoint negotiates the protocol version** (2024-11-05, 2025-06-18, 2025-11-25) instead of always answering 2024-11-05.
- **ChatGPT and VS Code can sign in with their own client description.** A client may identify itself by the https address of a client metadata document instead of registering first. Vornik fetches and checks it, and its redirect address must still be on your allowlist. On by default; turn it off with `companion.oauth.client_metadata_documents: false`.
- **A connected app's repo scope is chosen when you connect it**, and you can change it later on your account page.
- **Cursor connects with one setting:** `companion.oauth.redirect_presets: [cursor]` (with `allow_loopback_redirects`), instead of retyping the whole list of allowed return addresses.
- **Use the Claude Code plugin without a companion key.** Run `vornikctl companion login` (a browser sign-in) and set the plugin's Sign-in method to `signin`; the plugin then takes a current token from vornikctl, which refreshes itself. With the default nothing changes.
- **A machine can sign in from any browser with a short code** (RFC 8628): `vornikctl companion login` shows the code, you approve it in any browser, and the command holds the token.
- **`vornikctl doctor feature mcp-oauth`** checks your public sign-in address the way an app sees it: the discovery documents, the sign-in challenge and the certificate's expiry.
- **New guide: [Connect AI apps with OAuth sign-in](../guides/connectors.md).** Which apps work (Claude, ChatGPT, Codex CLI, Gemini CLI, VS Code, Cursor), the setting each needs, and how to connect, revoke and fix a failed sign-in. Every app in it signs in against Vornik in an automated test on each build.
- **The consent page looks like the rest of the console.**
- **The connector is called "Vornik MCP"** in the apps that show a name.
- **ChatGPT and Codex sign in with their stable callback**, and command-line clients (Codex CLI, Gemini CLI, Cursor, Claude Code) can sign in once you set `companion.oauth.allow_loopback_redirects: true`. ChatGPT's callback is allowed by default.
- **Each sign-in re-checks its callback against your current allowlist**, so removing a callback takes effect at once.

**Agents and workflows**

- **Agents can look at web pages.** A new scraper tool, `web_screenshot`, captures a URL or a page the agent wrote as images: the viewport, the full page in tiles, one element or a region. The next workflow step's model receives them as images, so a design workflow can capture in one step and review in the next. It needs the new agent and scraper images.
- **Several attempts at once, the tests choose.** A `parallel` step's `attempts` block runs up to 5 attempts at the same work, each on its own model, and a decide step runs the project's tests on each candidate without a model, keeping the passing one with the smallest change. Only the winner reaches the project; a candidate that touches test files is refused. Needs the new agent image.
- **Cheap models first, a stronger one when they fail.** When no attempt passes, the follow-up step receives the decision record and each failed attempt's patch, so a stronger model starts from what was tried and why its tests failed. Needs the new agent image.

**Learning and self-healing**

- **Instincts that only say "retry" are no longer promoted.** A lesson like "retrying the step resolved the timeout failure" is just the plain retry rate, so it stays a candidate. Lessons already active keep working until you demote them with `vornikctl instinct demote --shape retry-resolved` (`--dry-run` lists them first). A tool-swap lesson now also counts every kind of step failure against it, not only `failed`, and is promoted only when it beats the success rate of comparable steps that did not swap by 15 points on at least 40 cases each. `vornikctl instinct show` prints that comparison; the metric `vornik_instinct_base_rate_gate_total` counts the verdicts.
- **Retry exploration (opt-in, off by default).** With `instinct.consumers.retry_exploration: true`, a learned recovery lesson that is not yet proven is shown on half of the matching step retries and withheld on the other half. A lesson is promoted only when the retries that saw it beat those that did not by 15 points on at least 40 cases each, and is demoted if it later falls below that. The text is scanned and marked as untrusted in the prompt. The metric `vornik_instinct_retry_exploration_total` counts shown, withheld and blocked lessons.
- **Learning studies stop early when learning does not act.** A benchmark pre-registration can declare a `learningGate`: the share of runs in which learning must act, derived from the effect the study wants to see. `vornikctl bench agent run` now records what learning did on each run, `vornikctl bench agent pilot-check` stops an arm whose pilot falls below the floor, and `compare` refuses a learning claim for an arm that never acted. Replayed on the last learning study, it would have stopped both learning arms after 15 runs instead of five days.
- **Self-healing sees a steady failure rate (opt-in).** The detector's rules compare two windows, so a workflow that fails at a constant rate never fired them. With `blackbox.chronic_failure.enabled: true`, it opens a `chronic_failure` trigger when 30% or more of a workflow's executions fail, over 7 days and over the last 24 hours, at most once a week per workflow.
- **Benchmark learning studies learn per task, not per hour.** With `bench.learning.instinct_every: N` on a bench instance, the instinct worker learns after every N warm-up runs, driven by `vornikctl bench agent learn` (the reproduce script's `--learn-every`), instead of every 30 minutes. A faster model no longer gets fewer chances to learn.

**Models and connections**

- **Bedrock models that need an inference profile now work, and the model list shows only models you can call.** Newer Bedrock models (Claude 4.6 and later, OpenAI, xAI, Kimi, GLM) failed with a bare 502 because Bedrock serves them only through an inference profile. Vornik now uses your region's profile (a global one only with `chat.router.bedrock.allow_global_inference_profiles: true`, since it can send prompts to any AWS region). The list leaves out legacy, provisioned-only and variant IDs, and a model that cannot be served answers 404 `MODEL_NOT_AVAILABLE` instead of 502.
- **Set a model's sampling once, and it is sent with every request.** `runtime.agent_llm.model_limits.<model>.sampling` takes `temperature`, `top_p`, `top_k`, `min_p` and the penalties. Before, Vornik sent none, so moving a model to another engine silently changed its sampling. A value a request sets itself still wins. OpenAI-compatible endpoints only.
- **Size the database pool per daemon.** `database.max_open_conns` and `database.max_idle_conns` set how many PostgreSQL connections a daemon opens (defaults 25 and 5), so several daemons can share one server. The doctor's new `db_pool_headroom` check compares the pool with the server's limit and what other clients hold.
- **A daemon with chat turned on but no working chat says so.** If the chat key is missing, `/readyz` now answers not ready and the startup log names the missing setting and the files it belongs in. Before, the daemon reported ready and chat stayed off silently. On Community Edition the startup log also stops mentioning a credential store, which that edition does not have, and names any empty settings instead.
- **The Claude Code plugin works however Vornik is connected.** Its skills and commands name Vornik's tools by their plain names, so they work through the plugin, a claude.ai connector or a server you added.

**Issue grooming**

- **Grooming limits in the project form.** The project settings form has an "Issue grooming limits" section for the four per-run limits (issue reads, label writes, comments, close proposals). The switches that turn a grooming write on stay in the project file, so enabling one remains a deliberate edit.
- **A grooming run can read every issue.** `forge.issues.max_reads_per_run` raises one task's issue-read allowance above the default 100 calls (the shipped housekeeping project sets 200); the data limit is unchanged. A run that is refused a listing now stops paging and reports how many issues it did not reach, instead of retrying until it fails.
- **Weekly grooming reaches every issue, oldest-updated first.** Its listing asked for later pages in a way the tool ignored, so each run saw only the newest 30 issues; it now pages through all of them, starting with the ones untouched longest. The issue tool now refuses an argument it does not know, by name, instead of dropping it, and can sort by last update.

### Fixes

**Security**

- **Security: the Slack bot token is sent only to Slack.** A shared image or voice message's download URL now has to be an https Slack address before the bot token is attached. Before, a file whose download URL pointed elsewhere received the token.
- **Security fix:** GitHub's new App installation tokens are now detected and redacted wherever Vornik checks for secrets.
- **Security fix:** the live task page can no longer be made to touch the JavaScript object prototype through an id in its event stream, and log lines can no longer be forged through an approver-device request id.

**Replays**

- **A Black Box replay no longer teaches the learning layer.** A replay changes one variable on purpose, yet its step outcomes, memory retrievals and instinct applications were read as evidence: they were counted in instinct mining and lift measurement, averaged into quality trends and configuration advice, and kept unused memory from being proposed for pruning. Those reads now skip replay tasks and their children, and a replay records no instinct application. The judge still scores a replay, so the compare view keeps its verdict.
- **A Black Box replay no longer acts outside itself.** Only a replay's agent tool calls were held back; its system steps (posting a review, indexing into memory), project calls and approval steps ran live, and on success a replay merged its work into the project and notified chat channels. Those steps are now refused and take their failure route, the success-path effects are skipped, and a replay's children are replays too. Read-only steps still run.
- **Replay overrides apply only to replays.** A task that carried a model, prompt, budget, tool-result or memory override had those overrides honoured whoever created it, so a submitter could set them on their own task. They now apply only to replays Vornik creates; any other task with such a block keeps the replay's restrictions and ignores the overrides.

**Reliability**

- **A finished app sign-in says it finished.** A long detour at GitHub
  between Vornik's sign-in and its consent page could end on "This sign-in
  expired" although the connection had worked. A sign-in in progress now
  lasts 30 minutes, asking again for one that finished says the app is
  connected, and one that did expire says why and what to do next.

- **`vornikctl leader-lock release` works on Community.** The doctor recommends it for an orphaned leader lock, and on Community the command was refused as an Enterprise feature. An admin-class key now releases an expired lock in both editions.
- **The doctor no longer warns about shipped review workflows.** `workflow_onfail_masking` warned on six optional steps of four workflows Vornik ships. A system step whose failure routes exactly like its success is now treated as optional; an agent step of that shape is still flagged.
- **Model comparisons start again.** `agentbench-reproduce.sh --compare-models` was refused at every arm by its own configuration check, and its model probe failed on reasoning models that refuse a 4-token reply. The check now accepts the pinned swarm exactly as `pin-swarm` wrote it, and the probe sends a 64-token request and says when the endpoint refused the request rather than the model.
- **A parallel branch runs in the role it names.** A branch, or an attempts entry, that names no workflow ran the project's default workflow, so its role changed nothing. It now runs one agent step in that role with the branch prompt, as documented. A branch that should run a pipeline names it with `workflow`.
- **A connector you vet reaches the phone on a config reload.** A connectors file written after the daemon started was ignored until a restart, though the example says a reload is enough. A file that does not load keeps the previous connectors, and `vornikctl config reload` names the error.
- **The phone's Connectors and Standing approvals pages say why they are empty.** The Connectors page no longer claims Vornik ships reviewed connectors: your operator vets them. The Standing page says when a grant is offered.
- **The reference `mail-reply` workflow allows standing approvals.** Approving one reply can also allow more replies to that same address for up to 7 days and 20 sends, without showing each one.
- **The OAuth audit trail is complete on PostgreSQL.** Sign-in, refresh, refusal and revocation rows were silently dropped there.
- **A sign-in that loses a race to reuse its token still ends.**
- **OAuth discovery probes answer 404, not 401**, so a client is not told to log in where Vornik serves nothing.
- **An Enterprise sign-in during a config reload no longer crashes.** A member default removed between the consent decision and the key mint is refused instead of crashing, and an unset one says connecting apps is not set up rather than "not a member".
- More > Manage > Projects is the menu name again.

### Upgrade requirements

- **Run the upgrade in a quiet window.** Migration 276 builds two indexes for the project page's counts, and writes to those tables wait while it builds: seconds on a small memory table, longer on a larger one. Nothing else to do; the rest of this release's migrations are additive.

---

## 2026.12.2 — Cifa

Several GitHub Apps on one install; Claude Code and Codex can use Vornik as
their model endpoint; a data-subject request now reaches chat history,
documents and task messages, and a restriction withholds them; self-hosted
models on llama.cpp work with Qwen-style chat templates.

**One change needs action before upgrading:** a hand-made `github_app`
project beside a registered GitHub App must name its own App (see Upgrade
requirements). An additive migration records each GitHub repository
binding's App.

### The name

**Cifa,** the third release under the name. CIFA-1, built at the Institute
of Atomic Physics at Măgurele, near Bucharest, was Romania's first
electronic computer, commissioned in April 1957. Victor Toma (1922–2008)
began its logic design in 1953 and presented it at a symposium in Dresden
in 1955. One machine became a line: CIFA-2 followed in 1959, CIFA-3 in 1961
and CIFA-4 in 1962. A release that turns one GitHub App into several fits a
name that turned one computer into a series.

### New features

**GitHub**

- **Several GitHub Apps per install.** A private GitHub App installs only on
  its owner's account, so reviewing a personal account's repositories and an
  organisation's takes one App each. The GitHub page now lists every App,
  offers **Create another GitHub App**, and forgets one App without touching
  the others. Every App must be on the same GitHub (github.com or one GitHub
  Enterprise server). Changes apply at once, with no restart.
- **Only allowed accounts can install an App.** An install by any account
  other than the App's owner, or one listed in its `allowed_accounts`, sets
  up nothing.
- **Each App acts only on its own repositories.** A delivery from one App
  for another App's repository is refused, and a forgotten App's
  repositories stop being reviewed until it is registered again.
- **An issues-only project can groom several repositories.** Its
  `forge.issues.repos` may name more than one repository, as long as all
  are bound to one App and one installation; the token is scoped to exactly
  those repositories.
- **The grooming report's write counts come from the daemon's audit.** It
  used to print the model's own tally, which undercounted (31 label writes
  where the audit logged 50).

**Models and connections**

- **Claude Code and Codex can use Vornik as their model endpoint.** Vornik
  serves the Anthropic Messages API (`/v1/messages`, with `count_tokens`) and
  the OpenAI Responses API (`/v1/responses`), buffered and streamed, beside
  chat completions. Each call goes through the same path as chat
  completions: the key's project scope, model routing, the usage and audit
  records, and the AI output mark. Tool calls arrive whole after the text,
  reasoning is not returned, and Responses are stateless. Tools Vornik
  cannot serve, such as Codex's sub-agent tools and a hosted web search, are
  dropped from the request rather than refused. Guide:
  [Use Vornik as the model endpoint](../guides/model-endpoint.md).
- **Assistants can connect REST APIs that sign in with OAuth 2.0.** An
  assistant's `add_api` can now connect a service whose tokens expire, such
  as Withings or Google's health APIs. You register an app with the
  provider, enter its client secret and sign in on your phone; Vornik stores
  the token and renews it. The approval names the API, the sign-in page and
  the host the client secret is sent to.

**Data protection**

- **A data-subject search reaches more of what Vornik holds.** The console's
  search for records that name a person used to read only memory records. It
  also finds the name in the assistant's operator profiles and in
  chat-session history, voice calls included as their transcripts. The
  search lists recall queries and autonomy decisions that name the person;
  its free-text search proposes chat turns, task messages and the text of
  uploaded documents, each confirmed one at a time; it reports how many
  documents it did not read and why, and never reads a row under another
  person's active restriction.
- **A restriction reaches conversations, task messages and extracted
  documents.** Once linked to a restricted data subject, those records are
  withheld from the lead's prompt, from an agent's read of its task, from the
  document tools and from support bundles. Each says how many it withheld.
  For a checkpoint linked to a restricted subject, Telegram and the other
  channels that receive steering notifications get a notice that it is
  restricted in place of its question.
  A restricted session or profile is kept out of the assistant's dispatcher,
  and the Black Box trace leaves out a recall query about a restricted
  person. The console still shows them, marked "restricted (Art 18)", and
  the restriction report lists them as withheld.
- **Erasing a person named in an operator's profile keeps the profile.** The
  person's identifiers are masked in the profile's notes and structured
  fields, the result is checked clean, and the change waits for review
  unless applied directly. Until now the erasure planned a redaction and
  then refused to carry it out, leaving the profile as it was.
- **The erasure report names what erasure cannot reach.** Recall queries
  and autonomy decisions that mention the person cannot be linked to them,
  so erasure does not change them; the report now lists each one.
- **Every `vornikctl subject` command records who ran it** in the admin
  audit, so the controller can show who handled whose data and when.
- **The data-subject search says when it needs running again.** When a
  restriction is lifted, a request whose free-text search ran while it hid
  rows shows a "search again" note, and the lift command lists those
  requests. A completed erasure can be one of them.
- **A post-quantum readiness statement is published.** The
  [post-quantum page](../post-quantum.md) lists where Vornik chooses a
  cryptographic algorithm and where it inherits one, and what it does
  today. The hybrid key exchange stays on, and the verification of an AI
  output mark accepts a new algorithm without a format change.

**Benchmarks**

- **Every agent benchmark task set and its tests are public, and releases
  no longer wait on the agent benchmark.** The task sets are in the
  public repository, beside the benchmark. The benchmark becomes a
  model-comparison tool anyone can run, and a release is no longer held for
  an agent benchmark result.
- **A two-model comparison is one command.**
  `scripts/agentbench-reproduce.sh --compare-models A B` runs the same task
  set on two models. Guide:
  [Run a model comparison](../guides/run-a-model-comparison.md).
- **Anyone can submit, check and reproduce a benchmark result.** A run
  records its task set's cut date and every upstream model failure by
  class, so a batch an outage hit can be re-run. `report` says when a run
  began before the cut. `vornikctl bench agent verify-submission`
  checks a submission, a reproduction by another account raises its level,
  and the results page lists the community submissions. See
  [Submit a result](../benchmarks/submit.md).
- **The agent learning study is published, as measured.** On a small
  open-weight model run locally (`gemma-4-26b-a4b`, one GPU), neither
  instincts nor workflow healing made a difference the study could confirm.
  Instincts leaned towards 19% fewer tokens per run and 4 points more
  hidden tests passed, both inside noise; healing moved nothing; with both
  on, the result was no better than the baseline. The study was
  pre-registered and stopped on 2026-12-04; the next one runs on a
  different model. See [Results](../benchmarks/results.md).
- **The results page leads with what is current.** It opens with the
  newest study and shows each benchmark's latest result, with charts where
  the long per-release tables were; every earlier row moved, unchanged, to
  [Results history](../benchmarks/results-history.md). It also says that
  memory retrieval has not been measured since 2026.11.7.

**Operations**

- **The doctor reports an MCP server whose calls keep failing.** A new
  `mcp_call_failures` check warns when three calls in a row to one
  project's server time out or lose their connection, with the last
  successful call and the remedy. Before, a server that stayed connected
  while every call timed out was reported as healthy everywhere.
- **The doctor reports a model whose chat template refuses requests.** A
  new `model_template_refusals` check lists each model whose template
  refused a request since the daemon started: the template variable Vornik
  learned from the refusal, or how many refusals there were, with the
  setting to fix it.

### Fixes

**Self-hosted models**

- **A Qwen-style model on llama.cpp no longer fails calls that ask for a
  reasoning level.** Its chat template refuses a level unless its own
  variable (`enable_thinking`) comes with it, and the server answered 500.
  Vornik now learns the variable from that refusal, retries once, and sends
  it from then on until restart; set
  `runtime.agent_llm.model_limits.<model>.reasoning_template_variable` to
  the template's variable (`enable_thinking` for Qwen) to make it permanent.
- **A model server's template error no longer marks the model down.** When a
  server refused a request while rendering its chat template, five refusals
  opened the model's circuit and failed the agents' next steps on that
  model. The refusal is now treated as a request error: the circuit breaker
  does not open (the model is not marked down), agent steps skip the infra
  retries and try the role's fallback model, and the chat proxy answers `400 TEMPLATE_REJECTED` naming the
  setting to check.
- **A step result with an undefined JSON escape is read, not failed.** A
  model that writes `\[` inside a JSON string made the result unreadable,
  and the run ended at the test gate instead of going back for a fix. The
  result is now read again with the escape repaired.
- **A model's reasoning level now applies to the daemon's own chat calls.**
  `runtime.agent_llm.model_limits.<model>.reasoning` reached agent roles
  only; the operator chat, dispatcher, autonomy and the other in-daemon
  callers ran at the model's default reasoning. A call that carries no level
  now gets the model's. If you set `reasoning` for a model, these calls now
  send it, as do agent requests whose role sets no level. A model set to
  `high` for agent work makes the dispatcher reason at `high` too.

**Reliability**

- **A web fetch that hangs no longer blocks a project for hours.** A page
  that never finished loading held its project's fetch slot until the
  scraper restarted (five hours on 2026-12-04), while the health check
  reported healthy. Every scraper tool call now has a deadline, and waiting
  for a slot is bounded. A stuck fetch is recycled, and the health check
  fails while one is stuck, so the scraper is restarted. The compose
  deployment already checks the scraper's `/healthz` and picks this up with
  the rebuilt image. A host that runs the scraper from
  `contrib/systemd/vornik-scraper.service` copies the new unit to get the
  check.
- **A task no longer fails because the database was busy when it started.**
  Under heavy write load, SQLite can time out while the daemon records a new
  run. The task then failed and spent an attempt it never used. It now goes
  back to the queue with its attempt kept. A failure that repeats three
  times in a row fails the task as before, so a real fault still shows.
  `vornik_scheduler_dispatch_not_started_total` counts these.
- **A slow apply in the console no longer says the change was rolled
  back.** On a loaded host an apply could outlast the console's 30-second
  limit, and the control-plane page and the MCP tools page said the change
  had been rejected and rolled back. They now say the apply did not finish
  in time and point to the Proposals tab, which shows whether it applied.
- **A failure on the model's output limit is named as such.** `task
  explain` named the project budget cap for a step cut off at the model's
  output token limit; the class now comes from the agent's recorded stop,
  and a log line no longer decides it.

**Install and editions**

- **A self-hosted RPM install starts.** The generated config copied the
  example's API socket path, which belongs to a developer's login, and the
  package's system user could not create it. The socket now goes under the
  unit's runtime directory.
- **A managed upgrade no longer rolls back a healthy new version.** While
  the new version waits to be released, the previous process's leader
  locks expire, and the doctor reported that as an error, so the upgrade
  rolled back. It is now a warning.
- **A daemon on SQLite no longer retries a Postgres connection forever.**
  It tried to listen for config reloads on a Postgres that was not there
  and logged a failure every few seconds. The broadcast is off on SQLite.

- **Generated output is marked from the first start, in both editions.** The
  key that signs AI output marks was created only with the first stored
  operator credential, so Community Edition, which has no credential store,
  sent output unmarked. The daemon now creates `secrets/store.key` at its
  first start; back it up as you would on Enterprise.
- **Community Edition says the credential store is Enterprise.** `vornikctl
  credential import-env` and the doctor's `credentials_in_env_files` check no
  longer advise moving secrets into a store Community does not have; on
  Community, secrets stay in the env files. `import-env --apply` no longer
  ends by saying the daemon's values equal the stored ones when it stored
  nothing.
- **A generated config no longer points at a LAN address.** The example
  config set `external_base_url` to a private address, and a config
  generated from it inherited that address. The example now leaves it
  commented out.
- **The updater finds a codenamed installed release.** From 2026.12.0 a
  release-note heading carries a codename, and `vornik-update.sh --check`
  could not find the installed release, so it showed every
  upgrade-requirements box back to 2026.10 and asked to acknowledge an
  upgrade with none. It now matches the version. The updater runs this
  check from the installed copy, so the first upgrade off 2026.12.0 or
  2026.12.1 still shows every box: none of them applies to those releases.

**Command line, plugins and sidecars**

- **A `vornikctl` error prints the error only.** A runtime error, such as a
  daemon that cannot be reached, printed the command's whole usage text
  after it, which read as a mistyped command.
- **The companion plugins carry the new `add_api` guidance and a Claude Code
  fix.** The Cursor and OpenCode bundles' vornik-admin
  skill carries the new guidance for connecting a REST API that signs in
  with OAuth 2.0 (`add_api`), as the other bundles already did, and the
  Claude Code plugin's MCP server now connects in oh-my-pi, whose settings
  reader could not expand the plugin's default address. The Claude Code
  plugin is at 0.50.14 and the Hermes plugin at 0.23.7.
- **The Python sidecars (Enterprise) pin two dependencies whose new
  releases broke them,** among them `opentelemetry-api` below 1.46, which
  FastAPI cannot call.

### Upgrade requirements

- **A hand-made `github_app` project beside a registered App must name its
  own `app_id`.** The webhook now picks each App's secret by its id. A block
  with no `app_id`, or one naming the registered App, refuses to load; switch
  it to `use_registration: true` or give it its own App's id. Installs
  without such a block change nothing.

## 2026.12.1 — Cifa

Two behaviours change on their own: `vornikctl config reload` exits 1 when
the daemon rejects a reload (it used to exit 0), and an additive migration
records which provider received each model call.

### The name

**Cifa,** the second release under the name. CIFA-1, the computer of the
Institute of Atomic Physics at Măgurele, near Bucharest, was Romania's
first electronic computer, commissioned in April 1957. Victor Toma
(1922–2008) began its logic design in 1953, and the design was presented at
a symposium in Dresden in 1955, two years before the machine ran. It was
not the end of the line: Toma's team built CIFA-2 in 1959, CIFA-3 in 1961
and CIFA-4 in 1962, and Bulgaria's first computer, Vitosha, followed the
CIFA-3 model. A small release that fixes what the first one started fits
the name.

### New features

- **Weekly backlog grooming.** A housekeeping project can label issues and
  leave a dated status comment on every stale one, unattended, within
  per-run caps; the closes it proposes wait for your approval on your phone.
  New `forge.issues` keys bound each write.

- **Reports name who received a person's data.** A data subject's export,
  erasure and rectification plans and restriction report list the model
  providers that received calls built from their rows.

- **Claude Desktop Extension and `vornikctl` for Windows.** Each Enterprise
  release attaches a Claude Desktop bundle for macOS with its own signed
  checksum, and `vornikctl` builds for Windows.

### Fixes

- **No false "needs a restart" warning after a one-click App onboarding,**
  and `config reload`'s warning no longer prints the usage text.

- **Replacing your GitHub App takes effect without a restart.** After
  "Forget this App" and a new App, deliveries were refused until the daemon
  restarted. Vornik now also checks your App's installations on GitHub
  every five minutes, so a repository whose installation message was lost
  is set up anyway, and a forgotten App's repositories stop being routed.

- **The weekly grooming project can reach its repository.** Its issue
  tools failed with "Forge provider unavailable" when the repository also
  had a review project; they now work, with a token limited to that one
  repository.

- **Weekly grooming handles a tracker of about 250 open issues.** It reads
  short issue excerpts, writes its working files a page at a time, and keeps
  its label writes and comments within their own per-run caps; a dry run on
  251 open issues completed on its first attempt.

- **A project with an OAuth-connected MCP server can be saved from the
  project form.** Saving any field failed with "unsupported patch value
  type".

- **A step that runs out of budget says so.** It fails as a budget stop
  instead of a schema error.

### Known limits

- **One GitHub App per install.** Registering an organisation's App
  replaces your personal account's, whose repositories then stop being
  reviewed. Several Apps per install are planned for the next release.

- **A grooming report's count of label writes can be lower than what was
  written.** It is the model's own tally; Vornik's audit log has the exact
  count, and the next release makes the report read it.

## 2026.12.0 — Cifa

The first release of the 2026.12 line leads with new users: your coding
agent can install Vornik from one page, and a run of it on a clean install
found five first-install faults, all fixed here.

No upgrade step is needed. One is optional: to let an existing personal
assistant answer short questions in its reply, add `answer` first under
`adaptiveCandidateWorkflows` in your `configs/projects/assistant-project.yaml`
(the upgrade adds the workflow but keeps your project file; `vornikctl
doctor` names the difference). Three behaviours change on their own: a daemon
whose database is still starting now waits up to 60 seconds before it gives
up (so a database that is down for good takes up to 70 seconds longer to
report), and the setup page's personal-assistant card now names
`assistant-project`, the project the installer ships. If you created a
project called `assistant` from that card, it stays; choose it again with
"Or use an assistant you already have". And the `publish` and
`research-and-publish` workflows no longer ship: they needed a publishing
service that a Vornik install does not include. If you use them, your
installed copies stay as they are.

### The name

**Cifa.** CIFA stands for *Calculatorul Institutului de Fizică Atomică*,
the computer of the Institute of Atomic Physics at Măgurele, near
Bucharest. CIFA-1 was Romania's first electronic computer. Victor Toma
(1922–2008) began its logic design in 1953, and it was commissioned in April
1957: about 1,500 vacuum tubes, a 512-word magnetic-drum memory, 31-bit
words, 16 instructions and about 50 operations a second. It ran about two
hours a day for two years and was then scrapped; no part survives. Toma's
team went on to CIFA-2 (1959), CIFA-3 (1961) and CIFA-4 (1962), and
Bulgaria's first computer, Vitosha, was built on the CIFA-3 model.

### New features

- **Install Vornik with your coding agent.** Tell Claude Code, Codex or
  Cursor: "Install Vornik by following
  https://docs.vornik.io/getting-started/agent/". The page is the
  repository's own agent runbook: each step is a command and a check, and
  the agent stops for the steps that stay yours (`sudo`, your model key).
  It first checks whether Vornik is already set up, and asks the daemon to
  restart itself instead of running a shell command.
- **Memory without an embedding service.** Memory can now be on with
  keyword search alone, so your coding agent's `remember` and `recall` work
  on a fresh install; add an embedding endpoint later for semantic recall.
  The agent install runbook turns it on, and the setup page offers it as
  "Keyword search only".
- **A new landing page**: what Vornik does in plain words, six building
  blocks, and answers to five questions: how much work it is to host, which
  models it uses, where your data goes, what stops an agent, and whether it
  is open source.
- **Streaming from the OpenAI-compatible endpoint.** Ask for `stream: true`
  and Vornik's `/v1/chat/completions` sends the reply as it is written, so
  a client that only streams no longer needs an adapter in between.
- **Where a person's data came from.** A data-subject export names each
  item's origin (date, task, file or channel) and the date it was linked
  to the person. `vornikctl subject provenance` shows where one person's
  data came from, or which people came in through one file, for your
  Art 14 notices.
- **Roles use memory.** Every role's instructions now say when to search
  the project's memory, and the doctor's warnings about roles that never
  mention it are gone.

### Fixes

- **The App review's check run shows the AI-disclosure notice once,** not
  twice.

- **An Ollama-compatible stream fails cleanly.** An error mid-reply ends
  the stream the way Ollama's own server does, instead of looking like a
  finished reply, and text is never sent twice.

- **A first install no longer reports "installation failed".** The daemon
  could start while PostgreSQL was still initialising in its container, and
  the installer stopped on that first failed start, although the daemon came
  up seconds later. The daemon now waits for a starting database.
- **Applying the setup no longer leaves the daemon stopped.** Asked to
  restart by the setup page or the agent runbook, the daemon exited with
  status 0, which systemd does not restart. It now exits with a restartable
  status and is back in about 10 seconds.
- **The setup page's personal-assistant step works on a fresh install.** It
  tried to create a second copy of the assistant the installer already
  ships.
- **The agent runbook works against a fresh install.** It now sends the
  install's API key, uses the shipped assistant, and reads a task's answer
  with `vornikctl task tail`.
- **Deep research finishes with its report.** It used to end with a
  publishing step that failed on an install without a separate publishing
  service, so the task was marked failed although the report was written.
- **The personal assistant answers a short question in its reply.** Asked
  to explain something in three sentences, it used to produce a document
  and report that the document existed. It now answers, and still writes a
  document when you ask for one.
- **`vornikctl doctor` no longer prints "Error:" and its usage text** when
  it finds warnings; it still exits 1, so scripts see the same result.
- **The installer says when a host cannot run Vornik's containers.** Inside
  an unprivileged container (LXC, OpenVZ) it now stops at once and says
  why, instead of failing minutes later at the build.
- **Sandbox tools work with the published agent image** on a host whose
  user id is not 1000.
- **Workflow repair proposals use the evidence of the failed runs**, so the
  configuration assistant can ground a fix in what actually went wrong.

---

## 2026.11.8

!!! warning "Upgrade requirements"
    - **Tailnet addresses are now private**. Vornik treats
      carrier-grade NAT, 100.64.0.0/10, where Tailscale assigns addresses,
      like a LAN range. An agent project's API or MCP server on a tailnet
      peer stops working until its host is on
      `agent_admin.private_api_hosts`, and its URL must be https. Before
      upgrading, add to that list the host of each agent connection on a
      tailnet (one whose host is a `*.ts.net` name or resolves into
      100.64.0.0/10). For a connection whose URL is a 100.x address, list
      the address. After
      upgrading, `vornikctl doctor` reports `agent_connections_cgnat` as an
      ERROR naming each such connection still unlisted; list its host or
      remove the connection.
    - **Other daemon clients lose tailnet reach with no list to restore
      it:** an OIDC issuer, a broker URL or a Bedrock image URL on a
      100.64.0.0/10 address is refused. A hub probe target there needs
      `integrations.allowed_hosts`. Self-hosted model endpoints keep their
      tailnet reach, and a model on a tailnet peer still needs its approval
      as a remote one. On a managed instance, a customer's own model
      endpoint on that range is refused, as a LAN one already was.
    - **An approval waiting at the upgrade can be refused once**. An agent's request to connect an API or MCP server now
      records whether `agent_admin.private_api_hosts` gave it intranet
      reach, and the apply refuses it if that changed after filing. A
      request filed before the upgrade records none, so if its host is on
      the list it is refused when approved, with "the operator's list of
      intranet hosts changed after you were asked"; the agent asks again
      and the new approval names the host.
    - **A quickstart install keeps its old service unit until you replace
      it.** The shipped unit is now `Type=notify`, so systemd waits for the
      daemon to report ready and a boot that hangs is restarted after 300 s
      instead of showing as running forever. The updater never rewrites
      your unit: an install made by an older quickstart keeps
      `Type=simple`, and the update warns and names the command. To get the
      bounded start, install the shipped unit:
      `install -m 0644 deployments/podman/systemd/vornik.service ~/.config/systemd/user/vornik.service && systemctl --user daemon-reload`
      (from your checkout).

### New features

- **An agent's jobs can share a memory, and a job can start the next one**.
  - **Before:** each project an agent such as Hermes built for a job kept
    its own memory, which nothing else could read. The venue-scouting job's
    results never reached the enrichment job unless Hermes copied them by
    hand.
  - **Shared memory, by opt-in:** a project created or updated with
    `shared_memory` reads and writes the namespace's shared memory
    (`<namespace>--home`); you approve joining on your phone. Every other
    project's memory stays sealed, so a job that reads private data never
    feeds one that reaches the web.
  - **Handover:** a workflow can declare `hand_over` in `define_workflow`.
    When it completes, it starts another workflow of the namespace and hands
    it chosen output files as document inputs. You approve the hand-over on
    your phone. A loop is refused; a chain stops after three hand-overs from
    one delegation. Each attempt is counted on
    `vornik_agent_handovers_total`.
  - **For the agent:** `describe_installation` now lists the five ways to
    lay out projects (`patterns`), and the admin guidance and tool
    descriptions say the same.
  - The agent's own memory is unchanged: it stays where its memory key is.
    Existing job memory stays in each project; to keep it after a project
    joins the shared memory, move it with `vornikctl memory reassign`.

- **Start the daemon held, then release it**. A
  `start-held` marker file in the data directory makes the next start
  serve its listeners without starting any work: no scheduler, autonomy,
  channel polling or task leases. `/readyz` answers 503 `"status":"held"`
  with its checks, so an upgrade can verify the new version before it
  touches anything. `vornikctl daemon release` reloads the config files,
  removes the marker and starts work; a release that fails stays held or
  exits, and the marker decides. A hold past its deadline (30 minutes by
  default) stays held, reports `overdue` and alerts once. While held,
  webhooks get 503. After a release the daemon redelivers the GitHub App
  deliveries that failed while it was held, up to 200, and
  `GET /api/v1/daemon/hold` reports how many it could not. On a managed
  instance, `managed-upgrade` now starts the new version held, checks
  `/readyz` and doctor, and releases it; a held version that fails those
  checks is rolled back before it has done any work.

- **Intranet hosts per project, by address, port or pinned addresses**. An `agent_admin.private_api_hosts` item may now be an IP
  address (`10.0.0.5`, a 100.x tailnet address, IPv6) or carry a port
  (`nas.lan:8443`), which limits it to that port. An item may also be a
  mapping with `host`, `addresses` (the addresses or CIDRs the host may
  resolve to: anything else is refused, public or private) and `projects`
  (the agent projects it serves). Plain names keep serving every agent
  project; name projects when more than one exists. The approval names
  the host and any pins and records the grant; a restart that changes
  the grant before the approval applies makes the apply refuse.
  `describe_installation` lists the hosts an agent's projects may reach,
  and `vornikctl doctor` (`agent_private_hosts_unused`) warns about an
  entry no approved connection uses. A listed host's private reach now
  holds on the URL's own port only, and its client follows redirects to
  its own origin only: a server that redirected to another port or to
  plain http on itself is refused there.

- **Shipped roles name a model tier, not a model**. The
  swarms and project templates Vornik ships no longer pin Bedrock or Ollama
  models. Each role names a tier instead (`complex`, `coding`, `standard`,
  `trivial` or `vision`), and every tier runs on your setup model until you
  map it. Map tiers in `runtime.agent_llm.tiers`, or apply a shipped
  provider profile with `vornikctl models profile apply bedrock` or
  `ollama-cloud`. `vornikctl models tiers` shows what each role runs on.
  Setup names the profile that matches your endpoint, and a managed
  instance sets tiers from its catalogue through `setup/managed`
  (operations API 1.6.0). An installed instance keeps its own swarm files,
  models included. Guide: [Choose the models your roles run on](../guides/model-tiers.md).

- **opencode connects to Vornik in one command**. `vornikctl
  companion connect opencode` checks a companion key and stores it in a file
  only you can read. It then writes into opencode's config directory:
  - an MCP entry that runs Vornik's bridge (no opencode config holds the key);
  - a plugin that adds Vornik's working rules and a session digest to the
    system prompt;
  - the companion skills, as `skills/vornik-*`.
  `doctor --client opencode` checks the install, and `disconnect opencode`
  removes it. Tested live with opencode 1.14.37. The plugin uses an opencode
  hook marked experimental, and `doctor` warns when your opencode version
  differs from the tested one. Guide: [opencode](../guides/opencode.md).
- **The App review measures itself**. A canary run gives the
  review a generated diff of planted fake secrets and decoys, then scores
  what it caught instead of posting. It posts nothing and calls GitHub for
  nothing. Schedule it weekly with autonomy's cron mode, and set floors after
  four measured runs; with no floors set it only reports. See
  [Forge](../features/forge.md#measuring-the-review-the-canary).
- **PR reviews read scanner results as SARIF**. When your
  pipeline uploads a `.sarif` file as its CI artifact, a review shows one
  line per finding: level, rule, file, line and message. The App review's
  triager merges these with the reviewers' findings, and a finding still
  posts only on a line the pull request adds. Code snippets and fingerprints,
  which can hold the secret a scanner found, are never shown.
- **Cursor connects to Vornik in one command**. `vornikctl
  companion connect cursor` checks a companion key, stores it in a file only
  you can read, and installs a Cursor plugin: an MCP entry that runs
  Vornik's bridge (no Cursor config holds the key), an always-applied rule
  with Vornik's working rules, the companion skills, and a session hook that
  adds your delegations and recent memory to a new chat. Tested against
  Vornik's companion endpoint as installed; not yet in a live Cursor
  session. Guide: [Use Vornik from Cursor](../guides/cursor.md).
- **Autonomy can observe before it acts**. With
  `autonomy.observe: true`, a project's autonomy loop runs as usual, records
  what it would have started (`WOULD_START`, with the prompt) and starts
  nothing. The project page counts the last 7 days' proposals and shows the
  latest five; `vornikctl autonomy evaluations --outcome WOULD_START` lists
  them all. New projects start in observe mode; existing projects keep
  acting, because an absent key means `false`. Guide:
  [Observe first](../guides/autonomy.md#observe-first).
- **Each agent role can set how much its model reasons**.
  `reasoning: off | low | medium | high` on a swarm role, or on a model's
  `runtime.agent_llm.model_limits` entry, is sent to the provider in its
  own form. A model that refuses the setting is retried once without it;
  a Bedrock model that refuses only `off` (GLM 5.3) gets `low` instead.
  `vornik_chat_reasoning_requests_total{model, requested, applied}`
  counts the calls on the OpenAI-compatible routes. Measured on Ollama
  Cloud `glm-5.3-flash`: `off` took a small answer from 41 to 6 completion
  tokens.
- **Each companion key has a request limit**. A companion key
  may make 5 requests a second, with bursts of up to 50; past that the
  companion endpoint answers 429 with `Retry-After`. A leaked key or a
  client stuck in a loop no longer calls as fast as the daemon answers.
  Change or turn off the default with `api.rate_limit.companion_key`
  (`rps`, `burst`, `off`). A key whose own row sets a limit keeps it.
- **A GitHub Actions job can call the companion without a stored secret**. Bind a companion key to one workflow with `vornikctl
  companion trust-github`; the job then authenticates with the ID token
  GitHub issues to its run. Every claim must match exactly (repository id
  and name, ref, workflow file, event, audience), and a run on another
  branch, a fork or a pull request gets a 401. `vornikctl companion grant
  --oidc-only` mints a key whose secret is never printed.
- **Secret findings in stored artifacts are counted**.
  `vornik_artifact_secret_findings_total{type, outcome}` counts each one as
  `rewritten`, `stored` (detect mode) or `dropped` (a heuristic rule, which
  never rewrites an artifact), so you can see how often each rule fires.
- **Any agent that speaks MCP can use Vornik**. `vornikctl
  companion connect generic --print` checks a companion key, stores it in a
  file only you can read, and prints the MCP entry to paste, never the key.
  `vornikctl companion instructions --write AGENTS.md` gives the agent
  Vornik's working rules. Measured on 2026-11-20: Gemini CLI and opencode
  each stored, recalled and refuted a note and delegated a task, in about
  100 seconds; neither gets a session digest. Grant such a key with
  `--repo-scope`: without one, an agent with no Vornik hooks stores its
  notes unscoped. Guide: [Use Vornik from any agent](../guides/any-agent.md).
- **Task, execution and lease IDs are shown short in the console**. Every page shows `T-fee9`, `X-a1b2` and `L-9c4d` instead
  of the full ID, which took a line of its own on a phone. Hover over a
  short ID, or open its link, for the full one. Instincts (`I-fee9`) and
  control-plane proposals (`P-fee9`) are short too, and an approver device
  shows `dev_…` and its last 6 characters, as on the phone.
  IDs you chose (projects, workflows, swarms), a detail page's own ID, and
  data subject request and incident IDs stay whole.
- **`setup/status` reports a restart generation**.
  `pending_generation` counts the settings saved that need a restart, and
  `loaded_generation` the count the running process started with. When
  they differ, a restart is still owed, even if one already happened while
  the change was being saved. Operations API 1.5.0.

### Fixes

- **A re-run of an incomplete erasure, rectification or restriction keeps
  every run's report.** A re-run used to overwrite the first run's stored
  report, so after it nothing recorded what the first run had erased or
  corrected. The stored report now keeps the latest run at the top, plus
  the run number and every earlier run's report, oldest first. A report
  stored before this release reads as run 1.

- **`vornikctl memory recheck-urls` never probes a private or metadata
  address.** It kept its own list of private addresses, which missed a
  cloud metadata address and several encoded forms of blocked addresses,
  so it could learn whether hosts at those addresses were alive. It now
  uses Vornik's one list of private addresses, checked before the request,
  at each redirect and at connect time.

- **An oversized OIDC key set is named in the log, not cut off silently.**
  A key set over 1 MiB used to be truncated, so every GitHub Actions token
  was refused with only a JSON parse error as the logged cause. The log
  now says the key set is over the 1 MiB cap. Tokens are still refused,
  as before; only the reason changed.

- **The skill distiller treats recalled memory as untrusted.** A step that
  only searched memory was accepted as safe, so web text that had reached
  project memory could feed a distilled skill. Such a step is now judged
  by what its searches returned: fetched web content, or anything the
  distiller cannot check, keeps it out of a skill.

- **A model is checked before it is saved.** Saving a role's model or a
  tier mapping now makes one live test call through the instance's router
  (15 s timeout). A model that does not answer is refused with the
  provider's reason and nothing is written; one that answers without
  tools is saved with a warning. On a managed instance, a model outside
  the instance's catalogue is refused everywhere it can be saved, and a
  step that resolves to one fails before its container starts.

- **The doctor reports a retired model at once.** A model that answers
  HTTP 410 used to show only through a failure rate, after enough calls,
  and the message did not say it was gone. `model_calls_live` now lists
  gone models first, with no minimum number of calls, and names each role
  that still points at one.

- **The adaptive router sees the project's workflows, and one "none" is
  not final.** The router was not shown the candidate workflows with
  their descriptions, so it could misjudge, and a first "none" failed the
  task. Its prompt now lists every candidate with its description, and a
  first "none" gets one corrective retry; a second "none" still fails as
  `ROUTE_NO_FIT`.

- **Autonomy's first evaluation after a restart waits for the leader
  election.** It used to run before the election had started, so a due
  evaluation could be refused after its model call was already paid for,
  and a replica without the lease ran it too. It now runs after the
  election, on the leader only.

- **A `run_workers: false` node runs no leader-only work.** Such a node
  used to act as if it were always the leader, so a UI node could run the
  autonomy loop and the retention sweeper beside the worker node.
  Retention now deletes only from worker nodes. Single-node installs are
  unchanged.

- **Autonomy proposals follow a retention window.** Rows recording
  autonomy's decisions were never pruned, and a proposed task's prompt
  can name a person. They now expire with the tool-audit window
  (`tool_audit_days`), and `vornikctl retention` shows them as
  `autonomy_evals`. The record of processing lists them as autonomy
  proposals.

- **The doctor's retention check states the defaults that apply.** With
  retention on and no window set, it said the sweeper prunes nothing. In
  fact the compiled defaults apply: tasks, executions and artifacts after
  60 days, LLM usage and chat audit after 90, tool audit after 180. The
  check now lists them, names the data with no default (memory chunks and
  task messages), and still warns, because the defaults were not chosen
  for your purposes.

- **Healing can repair a shared workflow, and a one-model install is told
  why it gets no candidates.** A healing request could not read a
  workflow outside the project's own files, so it answered "the file does
  not exist". It can now read and propose an edit to the workflow its
  trigger names; the edit still needs a passing trial and your
  promotion. When the config assistant and its judge share a model, every
  candidate is refused; a new doctor row, `healing_judge_family`, and a
  start-up warning now say so and name `config_assistant.judge_model`.

- **A healing replay keeps its link to the task it replays.** The link
  was written before the replay's execution existed, so it was lost on
  every replay and a warning fired each time. It is now written when the
  execution starts.

- **Instincts learn from real tool errors, and work on SQLite.** A tool
  call was counted as failed whenever its output contained a word like
  "error", so reading source code counted as a failure and tool-swap
  instincts were learned with no counter-evidence. Only an error the
  daemon observed now counts, and a swap in a failed step counts against
  the instinct; the instincts learned by the old rule are retired. On
  SQLite, budget instincts could not be stored at all; the table is
  rebuilt once to accept every kind.

- **An agent that rewrites a file with the same content is told nothing
  changed.** Such a write used to answer "wrote N bytes", and the model
  wrote again until the loop detector stopped it. It now writes nothing
  and says the file already holds exactly that content.

- **A failure caused by the output cap is no longer reported as a missing
  role.** The failure explainer matched the word "role" in the output-cap
  message's advice and showed the missing-role remedy. It now matches only
  the messages a missing role produces.

- **`vornikctl` treats a command run from automation as non-interactive.**
  Four commands mistook `/dev/null` for a terminal: `auth login` printed a
  typing hint, `agent connect --api-key-stdin` refused an empty key,
  `init project` printed prompts, and `daemon operations-credentials`
  refused to write to `/dev/null`. Each now checks for a real terminal.


- **A failed web chat reply no longer shows the error text**.
  When a reply failed before any words appeared, the chat page showed
  "Chat dispatch failed:" and the raw error, to every viewer, including
  project members who are not operators. That error can carry the model
  provider's response, its address or part of a key. The page now shows
  the same notice Telegram does ("Sorry, I could not answer: the model call
  failed. Please try again."), and the error goes to the daemon log.

- **Slack says when it could not answer**. A Slack message
  whose reply failed got no answer at all; the error went only to the
  daemon log. Slack now posts the same notice as Telegram and the web chat,
  where the answer would have gone, at most once per conversation per hour.
  It never shows the error text. A failed `/vornik` command gets the notice
  at channel level, where its answer would have posted. Notices are counted
  on `vornik_channel_failure_notices_total{channel="slack"}`.

- **A tool result the output guard cannot scan is withheld visibly**. If the scanner failed, the model already got an empty
  result instead of the unscanned text, but nothing was logged and the
  code said the opposite. The model is now told the result was withheld,
  the turn carries a `scan_failed` guard warning, and the failure is
  counted on `vornik_dispatcher_output_guard_scan_panics_total`.

- **A hand-over finds the file the first job wrote**. Vornik
  stores each output under a dated name (`enrich-20261125-a8f2.md`), and
  the hand-over looked for the plain name (`enrich.md`), so every
  hand-over was refused with "the job finished without" the file. It now
  matches the name the job wrote.

- **An assistant's hand-over request no longer fails after you approve it**. An assistant could name a hand-over file by its bare name
  (`enrich.md`), the form a workflow's output list uses. Vornik showed the
  request for approval and then refused it while applying it, so the phone
  said "Could not be applied". A bare name is now completed to
  `artifacts/out/enrich.md`, and any other path that cannot be applied is
  refused when the assistant asks, before it reaches your phone.

- **A benchmark batch that could not be verified is re-run, not skipped**. A step that failed before its container started was read
  as a run with no image identity, so its batch could not be verified and
  the pass stopped at its end. Such a step is no longer counted as a run,
  and a batch whose journal cannot be verified is re-run on resume.

- **A rejected healing candidate no longer blocks the next one**. A workflow can have one pending proposal at a time.
  Rejecting a candidate left its proposal pending, so every later
  candidate for that workflow failed with "workflow already has a pending
  proposal". Rejecting a candidate now rejects its pending proposal too.
  The benchmark autopilot rejects a candidate whose trial failed.

- **The config assistant retries once when its reply is cut off**. A reasoning model can spend its whole output budget
  thinking and never answer. The assistant now asks again once, one
  reasoning level lower (high to medium, medium to low, low to off), and
  refuses `ASSISTANT_REPLY_TRUNCATED` only if the retry is cut off too.

- **Every workflow step sees every earlier step's files**.
  A step was handed only the previous step's `artifacts/out/` files, while
  workflows built through the admin tools tell each step that earlier
  steps' files are there. In a four-step workflow, step 4 could not read
  what step 1 or step 2 wrote. Every later step now receives them; a file
  a later step rewrites is handed on in its newest version. An automatic
  resume restages the files of every step it carries over.

- **A workflow resumed after a pause still has its earlier steps' files**. After an approval, a wait for child tasks or a daemon
  restart, the next step started without the files the steps before the
  pause had written. It now finds them, as an uninterrupted run does.

- **A git command stopped at its time limit takes its child processes with
  it**. Vornik killed only `git`, so a transport or
  `index-pack` it had started could keep running, hold the command open and
  keep writing in the repository. Vornik now stops the whole process group.
  Git's own background maintenance is left alone, as before.

- **Telegram task control**:
  - `/inbox` points each task to `/status <id>`. Before, it pointed to
    `/task`, which does not exist.
  - The assistant's own retry re-queues a task the way `/retry` does:
    atomically, failed, cancelled or completed alike.
  - The assistant can no longer cancel a task that is waiting for your
    approval; answer the approval instead.
  - A database error is no longer quoted in a reply; the reply says the
    action could not be done right now.

- **An agent's API call says when the API answered with an error**.
  - **Before:** `query_api` handed a workflow role only the API's response
    body. A redirect or error with an empty body reached the role as an
    empty result, so a role reported "no results" for a call that had
    failed. `list_apis` showed only the API's host, so a role could not
    tell that the base URL already included a path such as `/res/v1`, and
    repeated it.
  - **Now:** an answer that is not a 2xx starts with `HTTP <status> from
    provider "<name>".`. A redirect also says that `query_api` does not
    follow redirects and that paths are relative to the base URL.
    `list_apis` shows an agent API's full base URL, path included.
  - **What you might see:** error answers in a role's tool results now
    carry this first line. Successful answers are unchanged.

- **A model endpoint counts as local only when Vornik can reach it** (security).
  - **Before:** an agent model endpoint whose address was an IPv6 form
    carrying a private IPv4 address (NAT64, 6to4, IPv4-compatible), or a
    link-local address, counted as local. It skipped the device approval
    a remote model needs, and every call to it was then refused.
  - **Now:** an endpoint is local only when the model guard admits it:
    loopback or a private LAN address. Those shapes now count as remote
    and need an approval; calls to them are still refused.

- **The configuration assistant reports a cut-off reply instead of "no
  change"**.
  - **Before:** a reasoning model that spent its whole output budget
    thinking returned an empty reply. The assistant read that as its
    final answer and refused with NO_CHANGE and no reason. Self-healing
    counted that as a producer failure, the same as a timeout.
  - **Now:** a reply cut off at the output-token limit is refused as
    `ASSISTANT_REPLY_TRUNCATED`, naming the tokens spent and the remedy.
    A NO_CHANGE carries the assistant's reason, or says it gave none, and
    self-healing answers it with 422 `HEALING_NO_CHANGE`: the assistant
    found nothing to fix. The new `config_assistant.reasoning` (`off`,
    `low`, `medium`, `high`) sets the reasoning level asked of the
    assistant's model on every call.

- **`vornikctl doctor` exits 0 when the only non-OK checks are SKIPPED**.
  - **Before:** a SKIPPED check, such as a feature that is not wired,
    made the command exit 1, although its summary listed no issue.
    Scripts read that as a failure.
  - **Now:** it exits 0 when every check is OK or SKIPPED, and 1 when any
    check is WARNING, ERROR or an unknown status. `--json` still exits 0
    and `--offline` still exits 1 on a failed check.

- **Every address guard refuses what the daemon's guard refuses** (security).
  - **Before:** A2A webhooks, companion push and the scraper kept their own
    lists of private addresses. Each admitted some address the daemon's
    dial guard refuses: 0.0.0.0/8, 255.255.255.255, multicast (the
    scraper's image and calendar fetches), and IPv6 forms that carry a
    private IPv4 address, such as 64:ff9b::a9fe:a9fe (169.254.169.254
    through a NAT64 translator). A companion push range opened with
    `companion_push.allowed_cidrs` also reached the cloud metadata address
    inside it (100.100.100.200, fd00:ec2::254, fd20:ce::254).
  - **Now:** each guard decides by the daemon's one list, and an
    `allowed_cidrs` range never opens a metadata address. The scraper's
    `encode_image` and `ical_events`, and the `web_fetch` check before a
    page loads, refuse the same ranges as `web_submit`: also documentation,
    benchmarking and reserved addresses, and every NAT64, 6to4 and Teredo
    address.
  - **What you might see:** a push, webhook or scraper fetch to such an
    address now fails with a refusal. No supported target uses one.

- **A config change that fails to apply no longer hides a bad reload**.
  - **Before:** when an approved change failed, Vornik reverted the files
    and reloaded, but it ignored that reload's result, and no reload had a
    time limit.
  - **Now:** every reload the control plane makes is bounded at 10 seconds.
    One that fails, times out or is stuck is logged and shown by
    `vornikctl doctor` (`control_plane_restore_reload`), with the remedy:
    fix the file and reload, or restart.
- **A reminder that cannot be delivered retries, then says so**.
  - **Before:** a reminder whose send failed stayed "firing" forever. It was
    never delivered, never retried and never reported.
  - **Now, a text reminder** is tried three times: at its time, one minute
    later, and five minutes after that. Then a one-shot reminder becomes
    `expired` with its last error, and a recurring one moves on to its next
    occurrence.
  - **A scheduled-task reminder** is not retried, because a retry could
    start the task twice.
  - **To find them:** `vornikctl doctor` lists reminders that expired
    undelivered in the last seven days (`reminders_undelivered`).

- **CI artifact content reaches a review as text, masked**.
  GitHub serves an artifact as a ZIP. Forge had stored the ZIP's bytes as
  the "excerpt", so a review saw binary instead of your plan or report. Forge
  now unpacks the archive, and it masks secret-shaped values with the
  daemon's secret detector before storing anything. With `secrets.enabled`
  off, the content is withheld and the review says so. A row stored before
  this release is shown as withheld.

- **The daemon names config keys it does not read**. At
  start it logs each key in `config.yaml` that no setting declares, and
  `vornikctl doctor` reports them (`config_undeclared_keys`). The removed
  `chat.thinking_enabled` and `chat.thinking_budget` had been accepted
  silently, so a config that set them read as "thinking off" while it did
  nothing.
- **`vornikctl restore --clean` no longer empties the database when the
  restore fails**. The clean and the replay now run in one
  transaction, so a failed restore leaves the database as it was, and the
  vector extension is kept rather than dropped.
- **A managed upgrade no longer fails at its install step**.
  `--accept-eula` no longer prompts on a non-terminal standard input, and a
  failed acceptance's last error line is now in the upgrade's reason
  instead of being discarded.
- **A Community release no longer stops when an upstream source archive
  disappears**. The release rebuilds the agent image's
  third-party source archive from the previous release's copy, checking
  every file against its pinned checksum; 2026.11.7's run had failed when
  `microsoft/onnxruntime` stopped answering.
- **An agent that writes a file with the bytes it already holds is told
  so**. `file_write` writes nothing and answers that the file
  already holds exactly this content, so the agent goes on instead of
  writing again. In the 2026-11 agent benchmark, 18 of 196 runs were
  stopped by the loop guard for repeating that write. Takes effect with
  this release's agent image.
- **A step that runs out of time says so**. Its error now
  reads "step X ran out of its 30m0s time budget (the container was
  stopped)", or names the execution's wall-clock cap, instead of "failed
  waiting for container: podman wait timed out", which read as a host
  fault. The failure class does not change.

---

## 2026.11.7

!!! warning "Upgrade requirements"
    - **GitHub tokens now reach only the repositories a project names**. Each token the daemon mints for a GitHub App is scoped
      to the project's `repo` (or a `github_app` block's `repo_allowlist`).
      A project naming a repository the App installation does not cover
      used to get an installation-wide token; it now gets none, and its
      reviews, pushes and replies fail. Before upgrading, check that every
      repository your projects name is listed under the App installation's
      *Repository access* on GitHub.
    - **`vornikctl github-token` needs `--repo` or `--unscoped`.** A script
      that calls it with neither now stops with an error. Pass
      `--repo owner/name` (repeatable) for the repositories the token is
      for.
    - **A hand-made GitHub block may not use the instance's App key**. A `github`, `forge.github` or `github_app` block whose
      key file is the key of the App created from the console is refused
      when the configuration loads. Move such a project to
      `use_registration: true`, which takes the App and installation from
      the console's registration.

### Features

- **Use Vornik from AWS DevOps Agent**. An AWS DevOps Agent
  investigation can recall your team's incident memory and the procedures
  an operator approved in Vornik. With a wider key, it can also store its
  finding and hand follow-up work to a sandboxed workflow. Register your
  Vornik's companion endpoint in the agent's console, and allowlist the
  tools your key lists. The
  [AWS DevOps Agent guide](../guides/aws-devops-agent.md) has the two key
  profiles and how to reach Vornik privately or over HTTPS.
- **A companion key is offered only the tools it may call**.
  `tools/list` used to show every memory and skill tool to every key, and
  refused the ones outside the key's scopes only when they were called. It
  now lists only what the key's scopes allow. A key granted `--memory-all
  --skill-all` sees the same tools as before.
- **A read-only key for AWS DevOps Agent on a Vornik-hosted instance**. **Connect your companion** gains *Connect AWS DevOps
  Agent*, which mints a key that reads memory and approved skills only.
  The key table now shows what each key can do.
- **HTTPS from the installer**. On a host with a public DNS
  name and Caddy installed, `VORNIK_PUBLIC_HOSTNAME=<name>` makes the
  quickstart put Caddy in front of the daemon, with a certificate from
  Let's Encrypt over port 443 only. Caddy adds no credential: people sign
  in with their own keys, and the login lockout sees each person's real
  address. Thanks to Veaceslav Mindru, whose community pull request this
  builds on.
- **Vornik 101**. A short guide to where Vornik fits, with an
  optional lab that connects Claude Code and finishes one task. Written by
  Veaceslav Mindru.
- **A companion review opens with its verdict**. The review
  workflows lead with GREEN or NOT GREEN and a numbered list of actions.
- **Community pull requests are credited where they land**.
  The public repository is written by an export, not by merges. A ported
  community change now carries its author as co-author on the public sync
  commit, and the export closes the pull request with a link.
- **Create the GitHub App from the console**. Integrations →
  *Review pull requests with GitHub* creates the instance's GitHub App
  through GitHub's App-manifest flow: GitHub fills in the permissions and
  events, and Vornik keeps the key and webhook secret. You never paste a
  key. It needs the instance's public `https` address
  (`server.public_base_url` or `auth.external_base_url`).
- **Installing the App sets up review**. Each repository you
  install the App on gets a review project of its own, with no YAML. The
  GitHub page lists the repositories and can pause one.
- **The admin tools set concurrency and role limits**.
  `update_project` sets how many of a project's tasks run at once, and
  `define_swarm` sets a role's output tokens and tool steps. Each value is
  capped by a new `agent_admin` key, and a raise needs approval on your
  phone.

- **A pull-request review that is good by default**. For a project set up by installing the App, secrets are masked
  before any model sees the diff, findings must quote the diff they are
  about, a review team reads it, and the result posts as a neutral check
  run with inline comments on the lines found. A large diff is read in
  parts, and the review says which files it did not reach.
- **Manage approver phones from the console**. Manage →
  *Approver phones* lists the phones that approve sensitive actions, pairs
  a new one with a code, and revokes or removes one. It needs a signed-in
  browser session; an owner may pair a further phone but not revoke the
  last one.
- **A managed instance's owner sees more, and changes nothing they should
  not**. The owner reads the instance's swarms and
  workflows, and sees and disconnects a project's MCP sign-in on its MCP
  tools page.
- **Measure what learning adds, on the agent benchmark**.
  A learning study runs one model in four arms: alone, with instincts,
  with self-healing workflows, and with both. Each arm learns on a
  warm-up part of a task set and is measured on a held-out part, with
  learning frozen in between and the learned state recorded. `bench agent
  compare` accepts the arms when the pre-registration names the new
  `learning` axis. The bench-only switches (`bench.learning`) are refused
  on any daemon that is not a benchmark instance. The benchmark's harness
  version is now 13, so its results do not compare with version 12's.

### Fixed

- **A pull-request review never publishes a secret it can recognise** (from a community contribution by Veaceslav Mindru). The
  posted text is scanned, the quoted request and any CI notice included, and
  each credential-shaped value, HTTP Basic credentials among them, is
  replaced by `[REDACTED:<type>]`. An empty diff, or one over 1 MiB, is no
  longer reviewed as if it were the whole change: that review step fails
  with the reason, and nothing is posted. Reviews are pinned to the commit they reviewed.
- **An agent's task key reads only its own task's messages**.
  It could read a sibling task's messages in the same project.
- **A repeated run is told what the earlier one did**. When a
  task runs again after a restart, an interrupted run or a failure, its
  first agent step now lists the tools the earlier run called and is asked
  to check before repeating anything outside the workspace (a push, a pull
  request, a comment, a message). Tool names are listed, never their
  arguments.
- **Agents no longer repeat an identical edit until the run is stopped**. A `file_edit` that changes nothing is refused, and a miss
  says why the text did not match (whitespace, or where it differs).
- **Reviews and dev runs fail less often for the wrong reason**. The analyst must name its pinned test cases, so a missing
  list is retried instead of failing the run; a write that carries the end
  of a tool call is refused, so a review file never keeps the model's next
  turn.
- **Phone approvals**. An approved change outlives the
  phone's request, a written change is never rejected afterwards, and a
  failed apply can be dismissed or retried on the phone and in the console.
- **Memory**. A knowledge-graph entity stored without a
  vector during an embedder outage is embedded once the embedder is back.
- **Managed hosting**. An owner who brings their own key can
  enable memory, and types one endpoint for chat and embeddings.
- **Community Edition**. Six Community features that answered
  only on Enterprise now answer on Community Edition.
- **Regression detection**. The baseline is the seven days
  before the day compared, so a one-day regression is no longer diluted.
- **Codex pricing**. The shipped price table has the Codex
  models' cached-input rates.
- **An upgrade prices new models**. Your `pricing.yaml` was
  copied once at install and never took a model added to the shipped
  table, so that model's spend was charged at the default rate. Now an
  unedited `pricing.yaml` follows the release, and an edited one gains the
  shipped rows it lacks under a `# Added by config-deploy` line. No row you
  have is changed, and the upgrade lists the models whose prices you set
  differently. The previous file is kept as `.pricing.yaml.pre-merge`.
  `vornikctl doctor` names any shipped model your file still lacks.
- **The setup guide finishes on Community Edition**. With
  `api.auth_enabled: true`, step 2 (*Choose what it is for*) answered
  every option with "Could not create it: This is an Enterprise Edition
  feature". The project-template routes now work in both editions, for
  the same operator callers as before.


## 2026.11.6

!!! warning "Upgrade requirements"
    - **Codex subscription users: add the new price rows by hand.** This
      release adds prices for `gpt-6-luna`, `gpt-5.6-terra` and
      `gpt-5.6-luna` to the shipped `configs/pricing.yaml`. An upgrade does
      not yet add new shipped rows to your own `pricing.yaml`, so until you
      copy them in, those models are charged at the `default` rate. Copy the
      three rows into `~/.config/vornik/configs/pricing.yaml`, then run
      `vornikctl config reload`; `vornikctl models list --provider
      codex-subscription` then shows them priced.

### What's new

- **Bring your own model on a managed instance.** An owner who signs up
  without a provided model connects their own OpenAI-compatible provider on
  a new Model provider page. Vornik checks the provider before saving,
  stores the key encrypted and never shows it again, and records each change.
  A fresh managed instance now opens on this page instead of a setup page
  the owner could not use.
- **More of the console for a managed instance's owner.** The owner can grant
  an MCP server's tools to their assistants, and read the operator console's
  observation pages (never change anything there), with those pages in their
  menu.
- **The agent benchmark is open.** Its task sets, answer keys,
  pre-registrations and reproduce script now ship in the Community edition,
  so anyone can re-run a published result. New: 69 Aider Polyglot exercises
  (Go and Python) and `vornikctl bench agent bare`, which measures the same
  model working alone, so the gain from Vornik's pipeline can be measured.
- **Docs at a glance.** The docs open with an architecture picture of what
  Vornik is and does, plus new figures for the life of a task, where each
  credential lives, trust boundaries and access control.

### Security

- **An approved agent MCP server may reach an intranet host**, only one the
  operator lists in `agent_admin.private_api_hosts`, only over https, and
  never loopback, link-local or metadata addresses; each server is still
  approved on your phone. Managed instances refuse the setting.
- **Sign-in works with strict OpenID providers** that accept the client id
  only in the request form.
- **Revoked keys and unpaired devices leave the lists**, and can be removed.

### Fixes

- A provisioned managed instance's agents now reach the daemon, and a fresh
  instance's doctor reports no false errors.
- A managed upgrade checks the new package's dependencies before it stops
  anything.
- Home opens as fast as the other pages; every menu item has its own icon.
- Web chat: a task the chat started reports its result back into the chat,
  replies sit in bubbles, and the chat fits a phone without zooming.
- A request card in Needs you leads with what was asked.
- A chat settings change now says it needs a restart, instead of claiming it
  applied live.
- `/var/lib/vornik` belongs to the service user, including after a restore.
- The Codex subscription's default model, prices and model list follow the
  current Codex models.

---

## 2026.11.5

### What's new

- **A redesigned web console.** The console opens in a calmer light look by
  default (dark is still an option), with larger, clearer type and cleaner
  charts. Navigation is now organised around what you came to do: **Home**,
  **Ask**, **Needs you**, and **Results & cost**, with Manage and Diagnostics one
  layer down.
- **A new Home page.** Home shows a greeting, an Ask box, what needs your
  attention, today's done count, what you spent in the last 24 hours, your next
  scheduled run, and recently finished work — instead of eleven engineering
  views.
- **Results & cost.** A new page shows what got done and what it cost over the
  last 14 days, in one line, one chart, and a table by assistant.
- **A phone-friendly bar.** On a phone the bottom bar is now five tabs — Home,
  Ask, Needs you, Results, More — with Manage, Diagnostics, theme, account and
  sign-out in a More sheet. The theme switch is now reachable on a phone.
- **Chat that works like chat.** Sending a message shows it at once, runs the
  turn in the background, and streams the reply in as it is written. A dropped
  connection no longer cancels the turn, and Stop keeps what was written.
- **Mint your own project keys.** On a managed instance the owner can now mint
  and revoke project API keys from the console, with no shell.
- **First run from the browser.** A new self-hosted install can get to a first
  answer from the setup page without running a shell command.

### Security

- **Secrets are encrypted at rest.** Project integration secrets (passwords,
  signing secrets, webhook secrets) and configuration placeholders are now stored
  in the encrypted credential store instead of plaintext files.
- **Operator credentials from the CLI.** `vornikctl credential list | set NAME |
  remove NAME` manages operator credentials; `set` reads from stdin only. A
  credential value is never logged or echoed.
- **Slack allowlists apply without a restart.** Adding or removing an allowed
  sender or channel now takes effect on a config reload; removing Slack from a
  project closes the channel immediately.
- **Dependency update.** OpenTelemetry was updated to 1.47.0, fixing two reported
  vulnerabilities in the SDK and trace packages.

### Fixes

- **The project settings form refuses a duration with no unit.** A poll
  interval saved as `20` (instead of `20m`) used to fall back silently to five
  minutes; the form now refuses it and says what it expects, such as `20m` or
  `1h`.
- **Web chat no longer promises to report back.** The assistant used to say
  "I'll report back" in the web chat, which cannot yet deliver a later message.
  It now waits for a short task within the reply, or points you to the task's
  page.
- **`doctor fallback_rungs` no longer hides a live fault.** A fallback model that
  failed before reaching the model, or whose last-failure time was unknown, could
  be cleared as fixed when the model worked elsewhere. It now stays at ERROR
  unless the failure was genuinely on the model path.
- **A broker fill is retried while the broker runs.** A fill the daemon failed to
  save used to wait until the broker restarted; it is now retried periodically.
- **Containers recover after a network outage.** The scraper and gateway
  containers now detect when they have no route out and restart themselves.
- **The adoption board counts chat turns and tool calls**, so a chat-first
  project is no longer invisible in the activity totals.
- **Companion hints: no slow match on long commands.** The rule that spots a
  `git commit` after variable assignments now matches in linear time in the
  Hermes plugin (it could take minutes on a crafted long command). The Claude
  Code and Codex hooks get the same rule. Plugins 0.23.3 (Hermes), 0.50.10
  (Claude Code) and 0.45.8 (Codex).
- **Hermes in Docker: mount your project outside the home.** The Hermes plugin
  refuses files in its home directory; in the Docker image the home is
  `/opt/data`. The README now tells Docker users to mount the project as its own
  volume. Hermes 0.23.4.

## 2026.11.4

### Security

- **Go 1.26.11.** The daemon, the CLI and the images are built with Go
  1.26.11, which fixes GO-2026-6859 in `net/http`, reported by govulncheck
  against 1.26.10.

### Fixes

- **The Enterprise packages ship the registry and project templates**. The RPM and deb installed no `configs/` tree, so a fresh
  package install had no registry and the daemon stopped at start ("no
  registry config directory found"). The package now carries the shipped
  swarms, workflows, role library and project templates, and installs them
  into `/etc/vornik/configs` on install and on upgrade, as the daemon's
  user, keeping files you edited. A registry you keep directly in
  `/etc/vornik` is left alone.
- **A managed instance can rewrite its own configuration**.
  Managed setup patches the configuration file as the daemon's user, which
  could not write beside the root-owned file. Provisioning now gives the
  daemon its configuration file and lets it write in `/etc/vornik`, while
  the files root owns there stay out of its reach.
- **`vornikctl playbook show` resolves the codes doctor prints**. `doctor` names error codes such as `UPSTREAM_RATE_LIMITED`;
  `playbook show` answered "Unrecognised failure class" for them. It now
  shows the entry that covers the code and says it resolved it.
- **`doctor fallback_rungs` stops alarming about fixed problems**. A fallback model removed from the configuration, or one that has
  worked since its last failure, kept the check at ERROR for up to 30 days.
  The check now compares its 30-day history against the current
  configuration and the model's own recent successes.

- **Companion hint hooks hold their claims on every host**.
  The Claude Code and Codex hint hooks and the recall nudges claimed a slot
  with `mkdir` and relied on one concurrent caller winning. On Ubuntu 26.04,
  whose `mkdir` is uutils coreutils 0.10.0, more than one caller won in 13
  of 200 measured rounds. A claim is now a file opened with `O_EXCL` (bash
  noclobber), atomic whatever `mkdir` the host has. Plugins 0.50.7 (Claude
  Code) and 0.45.5+codex.20261109.
- **Hermes companion 0.23.1: delegations never upload credential files**
  (Hermes catalogue review). `vornik_companion_delegate` read any regular
  file in the task's workspace, so a model naming `.env`, or `auth.json`
  in the Hermes home, sent it to Vornik, where an ingest could store it.
  It now refuses `.env` and its variants, `.envrc`, and anything under the
  Hermes home, as Hermes's own `read_file` does. Where Hermes does not say
  where the task's workspace is, it refuses instead of reading the process
  directory.
- **Companion hint hooks: no slow match on long commands.** The rule that
  spots a `git commit` after variable assignments could take minutes on a
  crafted ~400-character command in the Hermes plugin; it now matches in
  linear time. The Claude Code and Codex hooks get the same rule (they were
  never slow). Plugins 0.23.1 (Hermes), 0.50.8 (Claude Code) and
  0.45.6+codex.20261111.

## 2026.11.3

### Security

- **The Ollama-compatible API no longer forwards a provider's error text**. `/api/chat` and `/api/generate` used to answer a provider
  error with the provider's own text, which could hold the upstream account
  name and links. They now answer as the OpenAI-compatible proxy does: a
  class code and a fixed or daemon-built message. The provider's text goes
  to the daemon log. A buffered error now carries its class status (400,
  429 or 503) where it was always 502.
- **The companion's recall nudge no longer keeps state in a shared temp
  path**. It uses the plugin's data directory, else your own
  runtime directory, else it stays silent, and refuses a symlinked or foreign
  state directory. Claude Code plugin 0.50.4, Codex plugin 0.45.2.
- **Mirrored files re-marked `never` leave the corpus**. A
  file mirrored into a project's memory and later marked `disclosure: never`
  (or given excluded sections, or broken front matter) now has its chunks
  retired in the next pass. A corpus rollback does not restore them.
- **Agent read tools cannot be raced out of the workspace**.
  `file_read` and `read_many_files` open through the workspace root and check
  the opened file, as the write tools do. A symlink that stays inside the
  workspace still works. Ships in the agent image.
- **The config assistant refuses tokenised calendar URLs**.
  A Google Calendar secret address, an Outlook published calendar or an
  iCloud public calendar URL anywhere in a project's files, prose included,
  is now a secret-hygiene finding. Other providers' feeds are not
  recognised. Move such URLs into a secret.
- **Memory catches a short unlabeled credential**. A random
  24 to 39 character token with mixed case and digits and no label is now
  redacted on its way into memory; a Google Places ID is left alone.

### Improvements

- **Vornik guides how Hermes works**. With the memory key,
  the Hermes plugin (0.23.0) carries Vornik's standing rules in each new
  session's prompt, hints at the moment of need (review after a commit,
  ingest after a design, recall after a failed test), and one check before
  finishing, as Claude Code and Codex have. The Hermes memory key is now
  granted the review and ingest workflows; see the Hermes setup guide.
- **A guide to publishing your own A2A expert**: publishing,
  caller keys, the answer policy, the retrieval policy, and why the
  expert's memory is the boundary.
- **Claude Desktop and Cowork connect with one command**.
  `vornikctl companion connect claude-desktop` stores the key in a file only
  you can read and adds the built-in bridge to Claude Desktop's config: no
  Node, no token in that file. `vornikctl companion doctor --client claude-desktop`
  names each failure and its fix.
- **The overview says what needs you first**. Needs you (the
  inbox's first rows with their actions, approver-device requests, the last
  doctor report's errors), then health problems only, or one "All clear"
  line. The statistics stay below, as At a glance.

### Fixes

- **Only the leader runs the watchdog's startup scan**, so a
  daemon joining a multi-daemon install no longer repeats the leader's sweep.
- **A chunk the embed DLQ could not take is retried, not lost**. It keeps its queue row instead of being released, whether
  the embed call failed or its vector could not be stored or came back
  empty or the wrong size.
- **A cancelled migration run no longer leaves its lock held**, so the next daemon to start does not wait on it.
- **A task message and its counters are written together on SQLite**, as on PostgreSQL.
- **Two knowledge-graph updates of one edge keep both sources on SQLite**.
- **A reset to origin keeps the clone's uncommitted changes**. They are saved to a `refs/vornik/discarded/*-dirty-*` ref first;
  recover them with `git stash apply <ref>`.
- **Workflow proposals are applied and rolled back by the config writer
  only**. A refusal writes nothing and answers 409
  (`APPLY_IN_PROGRESS` or `WRITER_FENCED`).
- **The memory recall audit has a retention horizon**: the
  tool-call audit's window, at least 180 days unless that floor is
  overridden, once retention is enabled (it is off by default).
- **A retry the model circuit rejected keeps its attempt**,
  so tasks released together after an outage no longer run out of attempts
  on rejects.
- **Tool grants and API audits name the right role in every workflow**, not the default workflow's.
- **The web scraper says when its network is down**, instead
  of reporting an SSRF-guard refusal.
- **Admin UI edits wait for other configuration changes**,
  so a UI save and a control-plane apply cannot overwrite each other.
- **The backlog refresh keeps the clone's local work**:
  local-only commits and uncommitted changes are saved to
  `refs/vornik/discarded/*` refs before the reset, as a task-start reset
  does.
- **Deleting a project on some S3-compatible stores deletes every object**, not only the first 1,000; a delete that cannot finish is
  reported as incomplete.
- **Secret checks no longer reveal a secret's length**: the
  `/metrics` scrape token and the broker's internal key are compared as
  fixed-length digests.
- **A parent waiting on its children no longer counts as needing you**: the row stays in the inbox, uncounted, and the overview
  can say "All clear".
- **Doctor counts calls made with a model override**, so its
  per-model failure counts include them.
- **Failed embeddings back off longer each time**, up to 24
  hours, instead of every 10 minutes.
- **Placeholder text is easier to read on the light theme**:
  it meets 4.5:1 contrast in both themes.
- **The benchmark grader and the scraper login browser have a memory
  limit**: half the host's memory, no swap.
- **Memory recall queries are scanned for secrets before they are stored**, like chat transcripts and task messages.
- **The design-edit hint sees DESIGN.md**, whatever the case of
  the name (companion plugins 0.50.5 and 0.45.3).
- **Config changes are refused on a daemon that is not the config writer**: on a multi-daemon install they answer 409 and write
  nothing; a single daemon is not affected.
- **A config reload no longer drops a project whose file it cannot read**: the project keeps its previous configuration, the
  other changes apply, and `vornikctl config reload` exits non-zero with the
  warning.
- **A restart no longer refills the knowledge graph's retry budget**: the count of a chunk's uncounted provider-error retries is
  stored with the chunk.
- **The canary guard runs where it can roll back**: on the
  daemon that holds the config-writer lease.
- **The lead reads a long thread's newest messages**. On a
  thread over 50 messages the lead now sees the latest ones, the operator's
  newest directive included.
- **An approved change that cannot apply no longer deadlocks its project**. A verified revert frees the namespace; an approval whose
  effect keeps failing is recorded failed after 60 attempts (about an hour).
- **A closed approval says which task above it was cancelled**. The inbox shows it for 24 hours, and a stale Telegram button
  answers with the reason instead of "already handled".
- **Agent benchmark tasks no longer see earlier tasks' work in git**. Each repeat now starts on a one-commit history, and the
  earlier history moves to an archive no agent can read. Harness version 11;
  journals from harness 10 and 11 do not compare.
- **A hand-configured rootless install runs its first agent task**. With `userns_mode` empty, rootless Podman now starts agents with
  keep-id; `server.address: ":8080"` gives agents a reachable callback URL;
  and the new doctor check `agent_daemon_reach` flags a loopback listen
  address that agents cannot reach.
- **An empty git repository is bootstrapped**. A project
  directory made with `git init` and no commit gets a seed commit, instead of
  failing every task at merge.
- **The agent benchmark runs unattended past a failed task**. A failed task's leftover files are archived instead of stopping the
  next task, and the reset commit no longer needs a git identity on the host.
- **A pipeline failure is no longer graded as a compile failure**. A benchmark task that failed before its code reached the workspace
  is graded `pipeline_failed`, not `does_not_compile`. Pass rates do not
  change.
- **A memory version pushed and then replaced is labelled out of date**. It was labelled as a draft awaiting its push for good. A
  document redacted on upload now says so, instead of the same false label.
- **Doctor's fallback advice no longer depends on read order**. `model_health` lists every fallback the roles pinning a model name,
  with the number of roles for each. It also counts roles with no fallback,
  and roles whose fallback is the model itself. Before, it kept the first
  role it read, so two runs could disagree.
- **Doctor names a provider's usage limit instead of blaming the model**. A failed call no longer counts as "degenerate output" in
  `model_health`: the token median reads only calls that reached the model.
  An upstream usage or rate limit now reaches the agent as
  `429 UPSTREAM_RATE_LIMITED` instead of a generic `502 PROVIDER_ERROR`.
  The message is fixed; the provider's text is never forwarded. Doctor counts
  these failures and names the account's limit as the cause. External
  OpenAI-compatible callers see a 429 where they saw a 502.

---

## 2026.11.2

!!! warning "Upgrade requirements"
    - **A database API key is bound by its flags on every route.** A key
      minted with `vornikctl key create` reads project memory only with
      `memory_read` and writes it only with `memory_write`; with a workflow
      list it reaches only the A2A routes of those workflows; and it can no
      longer create, list or change keys. Use a static key, an admin key or
      the console for key management. Agent keys, companion keys, static keys
      and console sessions are unchanged.
    - **A workflow output reference that can never work is refused when the
      workflow loads.** `${outputs.<step>.<field>}` naming a `gate`,
      `approval` or `parallel` step, the step itself, or (in a
      payload) a step that does not exist used to load and then fail, or turn
      into an empty string, on every run; so did one in a non-agent step's
      prompt. A daemon holding such a workflow would not start, so the
      updater's preflight now refuses the upgrade and names the file. Check
      with `vornikctl workflow validate <dir>`.
    - **An A2A caller key is limited by default.** A key with a workflow list
      and no rate limit of its own now gets 1 request per second, burst 10, on
      its A2A routes (429 over it). A key's own `rate_limit_rps` and
      `rate_limit_burst` replace the default. Each task such a key submits
      also counts against its `budget_cap_usd` (402 once reached) and the
      workflow's `a2a.dailyQuotaPerKey`, 50 per key per UTC day unless set
      (429 once reached).
    - **Read these boxes yourself for this upgrade.** From 2026.11.2 on,
      `vornik-update.sh` prints the upgrade requirements of every release you
      are upgrading across and will not run unattended until you pass
      `--ack-upgrade-requirements=<target>` (with `--yes`, an acknowledgement
      alone is not enough). The upgrade TO 2026.11.2 still runs the older
      updater, which neither shows them nor knows the flag.

- **One access decision for every operator route** (security). The config
  journal, in-flight, MCP OAuth and agent-grant routes now use the same
  operator check as the rest: a project-scoped key gets 404 instead of 403,
  and a caller with no key gets 403 `OPERATOR_CAPABILITY_REQUIRED`. The two
  memory-firewall policy routes, which answered 400 to everyone, now work.
- **A project-scoped key no longer reads global instincts** (security). A
  scoped caller sees only its project's instincts; a global one is 404.
- **An A2A caller key is bounded** (security). Its tasks are now
  attributed to it, so its budget cap and the daily quota see them; spend
  before this release was not attributed and does not count. A submit whose
  spend or count cannot be read is refused (503). The doctor check
  `a2a_corpus_walk` names a caller key whose A2A tasks retrieved more than
  500 distinct memory chunks in the last 24 hours. It reports the key and the
  count, never the chunks, and blocks nothing.
- **A role can be capped at a sensitivity tier** (security).
  `memorySearch.maxSensitivity: public` keeps the role's search to two kinds
  of chunk: chunks an operator set public, and files under
  `memory.public_source_prefixes` (default `docs/public/`) that the daemon
  checked against the trusted branch. A chunk with no tier counts as
  confidential. The doctor check `memory_sensitivity_cap` states what each
  capped role can retrieve.
- **The A2A consult hop limit is enforced** (security).
  `a2a.consult.max_hops` was read but not applied; a consult chain now stops
  at it.
- **Cancelling a reminder from the chat needs your confirmation**
  (security), as cancelling a task already did.
- **Chat: a running turn can be stopped and steered.** In Telegram, `/stop`
  ends what the assistant is doing in that chat and lists the tasks it had
  started; `/stop tasks` cancels those too. A message you send while your
  own turn runs now joins it at its next step ("Got it, I'll take that into
  account."), instead of waiting until the turn ends; in a group, another
  member's message still waits and runs as their own turn.
- **Chat: one status line instead of a line per tool call.** A turn shows
  one line, edited in place above the reply, with the current activity,
  the time so far and a count per activity, and removes it when the answer
  lands. Slack's placeholder shows the same line.
- **Chat: long work is scheduled as a task.** The assistant now treats
  research across several sources, multi-step work or a written document as
  a task in a project that can run it, and answers in the chat only what one
  or two lookups settle. It makes at most 4 web or consult lookups in one
  turn, and no longer polls task status in a loop. The project list it sees
  names what each project can run, so it picks a project by capability, not
  by a name that matches the topic.
- **Chat: smaller prompts on long conversations.** Large tool results the
  model has already used (from earlier turns, or older than the turn's two
  newest tool steps) are sent shortened to their first 1,600 characters. A
  typical five-call turn sends about 40% less to the model; saved
  conversations keep the full results.
- **Chat fails over when the model is out of quota** (fix). `chat.model`
  now routes by its model prefix like every other model call, so setting a
  Bedrock model as `chat.model` reaches Bedrock even when
  `chat.router.default` names another provider. A reply answered by the
  backup model says so in one line. The new doctor check
  `chat_model_fallback` warns when `chat.model` has no backup in
  `chat.router.model_fallbacks`, or one on the same provider.
- **A routed task that fits no workflow says so** (fix). The adaptive router
  may now answer that none of the project's workflows fits; the task fails
  at once with `ROUTE_NO_FIT`, naming the project's workflows and what the
  task needs, instead of being forced into the closest misfit. Take the
  `route` prompt change into a deployed `configs/workflows/adaptive.md`
  (`config_template_drift` lists it); the router works without it.
- **The doctor no longer reads the routing model as always failing** (fix).
  A route step that handed its task to a workflow was never recorded as a
  success, so `vornikctl doctor` reported the adaptive router's model at a
  100% failure rate and advised switching it. A step that delegates is now
  recorded `ok`; the warning clears within a day of upgrading.
- **A task whose subtasks were all cancelled ends CANCELLED** (fix), and its
  completion notice reports that, instead of reporting success.
- **Output a person can review** (new). Every agent is told how to write
  for a person: answer first, short sentences, exact references, no
  unstated hedges. A swarm or a single role can switch this off with
  `suppressedGuidanceBlocks` (`writing-style`). The doc, architectural and
  GitHub review workflows report readability findings, each with the quoted
  passage, a problem class and a rewrite that keeps every fact. A review
  can withhold approval when its subject cannot be reviewed in reasonable
  time. A new system step, `text.readability`, measures words, sentence
  length, hedges and vague references. Its word lists are English only.
  On one deployment, 20 architecture reviews before and 20 after: mean
  sentence length fell from 17.1 to 10.0 words.
- **Approval notifications on the phone** (new). A paired approver device
  can turn on browser notifications at `/ui/approve/push`, so an install
  with no chat or e-mail alerts still hears of a waiting request. A
  notification says only that a request is waiting, never what it asks,
  and is encrypted to the device. It needs an https public origin. On iPhone
  and iPad it works only from a Home Screen web app (iOS 16.4 or later).
- **Companion hints** (new). `GET /api/v1/companion/hints` serves the
  project's hint catalogue to companion keys, and two project settings turn
  hints off or mute single ones (`companion.hints`, `companion.mute`). The
  daemon also records, per project, whether each hint was followed, and
  turns off for 14 days a hint followed in fewer than 2 of its last 10
  firings. `vornikctl companion hints -p <project>` lists each hint's state
  and follow rate. The Claude Code (0.50.3) and Codex (0.45.1) plugins show
  the hints: after a commit, after a design edit, and after a failed test
  run, each at most once per session. Codex recognises a failed test run
  from its output, since it gives hooks no exit status.
- **Repository paths can be mirrored into project memory** (new). A project
  can list repository paths whose documents are ingested into its memory
  and kept current; a document is mirrored only if its disclosure mark
  allows it, and an unreadable or partial mark fails closed.
- **A project key given to an A2A caller can no longer read the project's
  memory or keys** (security). Before, a key narrowed to one workflow was
  still a full key on the REST API of its project.
- **Add MCP tokens without a shell.** A `secret://NAME` reference now
  resolves from the daemon's environment, then from credentials you enter on
  **Admin → Keys & access → Credentials** (`/ui/credentials`) or type in the control plane's MCP form. Values are
  stored encrypted, never shown again, and every change is audited; saving
  registers a server that was waiting for its token, with no restart.
- **The updater shows what to do before an upgrade** (fix). `vornik-update.sh`
  prints the "Upgrade requirements" of every release between the installed one
  and the target, read from the target's notes, before it changes anything.
  It continues only after you type the target's name, or, with `--yes`, after
  `--ack-upgrade-requirements=<target>`. `--check` prints them too.
- **Companion plugins work behind Cloudflare** (fix). The Claude Code plugin
  (0.48.1) and the Hermes plugin (0.22.2) name themselves on every call, as
  `vornik-companion/<version>`. Python's default signature was refused by
  Cloudflare with `error code: 1010`, so `/upload` failed for a daemon behind
  it. A proxy or firewall in front of the daemon should allow that name.
- **Every step that produces a result is readable by later steps** (fix).
  `${outputs.<step>.<field>}` now resolves for `plan`, `spawn_project` and
  `a2a_call` steps, not only `agent` and `system`. A step that runs again and
  fails no longer leaves its previous result readable.
- **A later agent step can read a system step's output** (fix). A step prompt
  can now reference a system step's result with `${outputs.<step>.<field>}`,
  for example `${outputs.fetch_diff.diff}` in a review workflow's second agent
  step. Before, such a reference passed validation and failed every run with
  `prompt reference unresolved`, so only the agent step directly after the
  system step saw the diff. A value longer than 256 KiB is cut, and the prompt
  says so. The value is otherwise inserted as-is: wrap it in your own
  delimiters and tell the model it is data, because a pull request's author
  controls a diff's text.

---

## 2026.11.1

!!! warning "Upgrade requirements"
    - **Back up `~/.config/vornik/secrets/store.key` beside the database,
      never inside its backup.** Every MCP OAuth token and every credential
      a tool hands to a task is now sealed with it; on first start the
      daemon seals the existing rows once. Without the key, sealed secrets
      must be entered again. Daemons that share one database must share the
      key file and upgrade together. **An older release cannot read the
      upgraded tables**: the way back is the database backup taken before
      upgrading.
    - **Model clients ignore `HTTP_PROXY` and `HTTPS_PROXY`.** A chat or
      embedding provider reachable only through a proxy is unreachable after
      this upgrade; the daemon logs each proxy variable it ignores. Bedrock
      is unaffected.
    - **Spoken replies are off by default.** An install with text-to-speech
      answers voice messages in text. To keep spoken replies, set
      `voice.synthetic_replies: true`, `voice.synthetic_replies_ack: true`
      and a `voice.synthetic_replies_ack_basis` naming who accepted that the
      audio carries no embedded watermark, and why.
    - **A swarm role can no longer set the daemon's agent environment keys**
      (`VORNIK_API_URL`, `VORNIK_LLM_ENDPOINT`, `VORNIK_MEM_URL`,
      `VORNIK_API_KEY`, `VORNIK_LLM_API_KEY`, `VORNIK_PROJECT_ID`,
      `VORNIK_TASK_ID`, `VORNIK_EXECUTION_ID`), in `runtime.envVars` or
      `named_secrets`. Such a swarm file fails to load, naming the role and
      key. No shipped swarm sets one.
    - **`vornikctl subject erase` may ask for a residual assessment**: a plan
      that leaves a person's data inside other participants' messages needs
      `--residual-assessment` and `--assessed-by`.
    - **A sign-in started before the upgrade fails once** (every login now
      carries a PKCE cookie); signing in again works.

EU AI Act marking, a stricter console and stricter outbound connections.

- **AI-generated output is marked, and anyone can check it** (EU AI Act
  Art 50(2), due 2 December 2026). On by default on an install with a
  secret store key.
  - A signed mark in every channel that can carry one: API and web chat
    response headers, email headers, a hidden comment on GitHub texts,
    Slack message metadata, document metadata. A ledger record of every
    mark, which is the only mark on Telegram, agent files and voice.
  - Anyone can look up a content hash, verify a mark and fetch the public
    keys, without an account; answers carry no content, task, project or
    channel. How it works, its limits and how to check:
    [AI transparency](../ai-transparency.md#how-ai-generated-output-is-marked).
  - Visible changes: GitHub texts end with a hidden HTML comment, and mail
    carries `Auto-Submitted: auto-generated`, so mail systems send no
    automatic replies to it.
- **Security.**
  - The console runs only its own scripts: its Content-Security-Policy
    admits an inline script only by the hash of its exact text, with no
    `'unsafe-inline'` or `'unsafe-eval'` for scripts. Inline styles are
    still allowed.
  - The chat and embedding clients dial through the SSRF guard: a model
    endpoint on, or redirecting to, a link-local or cloud-metadata address
    is refused; local and LAN model servers keep working. Every guard now
    refuses the cloud metadata addresses, IPv6 ones included.
  - Chat notices (Telegram, Slack, email) show a task's error and status
    text scrubbed to everyone except an admin-linked user in a private chat.
  - A credential a tool issues during a task reaches private Telegram chats
    only, and is kept out of the tool audit.
  - A task whose role cannot be resolved gets no MCP tools (403, counted on
    `vornik_mcp_gate_refused_total`).
  - Removing an MCP connection deletes its stored sign-in.
  - Agent containers can run with a read-only root filesystem and a PID
    limit (`runtime.agent_read_only_root`, `runtime.agent_pids_limit`, off
    by default). On the 90-task agent benchmark this showed no measurable
    effect on pass rate or energy.
- **Compliance.**
  - Data-subject request deadlines count one calendar month from receipt
    (GDPR Art 12(3)), not 30 days from when the command ran.
  - An erased chat session stays erased: a later save can no longer write
    it back, on any node.
- **Memory.** Companion documents verify on self-hosted forges (GitLab,
  Gitea, Forgejo, GitHub Enterprise, plain git) listed under
  `memory.provenance.forges`; a repository too large to clone is checked
  through the forge's API. On upgrade each automatic clone is made once more.
- **Benchmarks.** An open-weight model on one GPU is published:
  `gemma-4-26b-a4b` on one RTX 3090 passed 89 to 90 of 90 agent tasks, for
  €1.34 to €1.40 of electricity per run. [Results](../benchmarks/results.md).
- **Reliability.** A schema-constrained retry no longer fails on llama.cpp
  (HTTP 400); all configuration writes share one lock, so two writes can no
  longer lose an update.
- **Console.** Standing explanations on the reporting pages moved into an ⓘ
  tooltip that opens on hover, focus or tap.
- **Companions.** The Claude Code plugin (0.48.0) takes its key from Claude
  Code's options dialog, which keeps it in the system credential store.
- The web scraper identifies itself as `vornik-agent/<release>`.

## 2026.10.7

!!! warning "Upgrade requirements"
    - **Existing installs: give the database its own password.** A fresh
      quickstart generates a per-install database password. An install that
      kept a volume with no known password now stops and writes nothing,
      instead of continuing on the shipped default, and the bundled compose
      files refuse to start without `POSTGRES_PASSWORD`. Three doctor
      checks report a weak, reused or network-exposed database credential:
      `db_credential_strength`, `db_listen_exposure` and `credential_reuse`.
    - **The operator surface needs an admin-class key** (403
      `OPERATOR_CAPABILITY_REQUIRED`). This covers config reads and reload,
      the memory firewall, operator profiles, the operator audit,
      control-plane changes, setup and the project wizard. Add any
      `api.api_keys` entry that needs them to `admin.allowed_keys`. Auth-off
      installs and the quickstart key are already admin-class.
    - **Logs and error text follow the key's scope.** A project-scoped key
      reads a scrubbed view of its own project's logs, explain output and
      error fields. An unscoped key that is not admin-class reads none
      (403 `PROJECT_SCOPE_REQUIRED`).
    - **Agent keys reach only the routes the agent image calls,** and get
      403 `AGENT_KEY_NOT_OPERATOR` on every other route.
    - **Operator-typed URLs dial through the SSRF guard,** redirects refused:
      the MCP Test probe, MCP OAuth, the GitHub App API base and broker
      fetches. Add a LAN or loopback server's hostname to
      `integrations.allowed_hosts`.
    - **With auth off, the daemon answers only its own names.** When
      `api.auth_enabled` is false (including `api.auth_dry_run`), the HTTP
      listener refuses, with 403, a request whose `Host` is not an IP
      address, `localhost`, `host.containers.internal`, the host of
      `server.public_base_url` or `auth.external_base_url`, or a name listed
      in the new `server.accepted_hosts`. This stops a web page from reading
      daemon answers through DNS rebinding. A cross-site POST is refused
      too, and `Sec-Fetch-Site: none` no longer counts as same-origin.
      If you reach an auth-off daemon by a LAN name, for example the
      machine's hostname or a router DNS name, add that name to
      `server.accepted_hosts`. Installs with auth on are unchanged.
    - **Generic webhook sources accept only the project's own repositories.**
      Set `webhooks.sources[].repos` to choose; `["*"]` accepts every
      repository. An event from another repository is answered 200,
      filtered, and recorded as `repo_not_in_scope`.
    - **A tool the MCP classifier calls mutating is never approved as a
      read,** and an approved read tool whose server later marks it as
      changing things is suspended until you approve it again on the device.
      Agent read servers are listed again every
      `mcp.agent_read_relist_interval` (default 15m).
    - **Agent containers get no swap** (`--memory-swap` equals `--memory`).
      Raise `runtime.agent_memory_limit` if a role needs more memory.
      **Pull or rebuild the `vornik-agent` image:** its local MCP fallback is
      removed, and MCP tools are discovered only through the daemon.
    - **Companion notes no longer verify themselves.** A companion's
      `remember` of a decision or spec is stored unverified, with a finite
      lifetime. A companion-delegated ingest is verified when its bytes match
      the committed file at the same path on the repository's trusted branch
      (its default branch unless the project names another). List the
      hash ids of your own admin keys in `admin.operator_key_ids` so the
      tasks they start count as yours.
    - **Derived copies of transcripts expire:** black-box traces after 1 day,
      project gists after 7 days, and of `vornik-update.sh` database dumps
      the newest 2 are kept (keys under `retention.*`). Copy any dump you
      want to keep before upgrading.
    - **The console no longer loads a third-party CDN,** and it sends a
      Content-Security-Policy that allows no source outside its own origin.
    - **`vornikctl task list` shows 20 tasks by default and says so;** use
      `--limit`, `--all`, `--offset` or `--active`. `/ui/tasks` pages past
      100 rows.
    - **Building from source needs Go 1.26.10.**

A security release, and memory you can trust across repositories.

- **Security.**
  - Agent keys are confined to the agent routes, and an agent can no longer
    post as the operator or cancel and retry other tasks.
  - Logs, error text, step output and chat status tools serve a scrubbed view
    to non-admin callers. The scrubber sees through layered encodings.
  - The post-mortem explainer sends only the scrubbed log to its model
    provider.
  - Only a running task's own agent may summarize its thread, and a summary
    never hides an operator message. A conversation's author is the signed-in
    caller, never a client-supplied id.
  - The untrusted-content wrapper escapes in a form the model sees, and agent
    memory search wraps every writer-controlled field.
  - A memory correction from a companion can no longer refute the operator's
    own correction.
  - Control-plane crash recovery no longer mistakes an apply's own writes for
    drift, and every rollback holds the config-writer lock.
  - Every transcript write is scanned for secrets before it is stored, and
    `vornikctl secrets scan-history` covers task messages and step signals.
- **Memory.**
  - Provenance verification works with no configuration for every
    repository a project ingests from on github.com, gitlab.com,
    bitbucket.org or codeberg.org. The daemon keeps its own blob-less clone
    of each one, and a repository it cannot clone keeps its earlier trust,
    labelled unavailable. A file ingested before it is pushed is checked again
    over the following hour.
  - Each companion recall hit carries a `provenance` label: verified,
    unavailable, or why it is unverified.
  - `repo_scope` holds on every recall path.
  - Damaged text never becomes a memory chunk, and the doctor's
    `memory_text_damage` check finds any already stored.
  - Knowledge-graph extraction no longer quarantines a chunk for a split
    character, an unknown resolver id or a transient provider error.
    `vornikctl memory regraph --quarantined` re-queues the quarantined ones.
- **Compliance.**
  - The GDPR Art 15 transcript export covers every text column, withholds
    third parties' fields and redacts secrets.
  - An Art 17 erasure also evicts the black-box trace cache.
  - The doctor watches the Art 12(3) response deadline.
- **Reliability.**
  - A retry after `MODEL_UNHEALTHY` waits until the model's circuit can
    admit a call.
  - Cancelling a parent ends every unfinished descendant, paused and
    awaiting ones included, and a resume that races a cancel does nothing.
  - A model provider that never answers no longer hangs its caller, and a
    CLI provider's timeout kills its whole process group.
  - Silent-failure sites in fifteen subsystems now log and count what they
    drop.
  - Deleting a project now removes its rows from every project table.
- **Scheduled work can start from the latest code.** A project that sets
  `workspace.refresh_before_work: true` has its workspace reset to
  `origin/<branch>` before each task from a task-kind reminder, a broker
  schedule or autonomy, the same reset a forge task already gets. Commits
  that exist only in the workspace are kept in a `refs/vornik/discarded/*`
  ref. `workspace.refresh_branch` picks the branch (default: the
  workspace's current branch). Every attempt is counted in
  `vornik_executor_workspace_refresh_total{project, source, outcome}`. Off
  by default, and refused together with `autonomy.mode: backlog`, which
  refreshes on its own. See [Autonomy](../guides/autonomy.md#refreshing-the-workspace-before-scheduled-work).
- **Companions.** Claude Code 0.47.4, Codex 0.43.2 and Hermes 0.22.1. The
  plugins ship develop-with-memory guidance that adapts to projects with
  few written designs. Outside a git repository they send no repository
  scope.
- **Operator commands and console.** `vornikctl task list` pages, with a
  PARENT column. `/ui/tasks` pages past 100 rows. The task page shows
  Pause on desktop and Cancel on mobile. The footer links to these release
  notes. `vornik-update.sh` runs the doctor, as it said it did.

## 2026.10.6

!!! warning "Upgrade requirements"
    - **`vornikctl subject resolve-kg` needs `--request <request-id>`** naming
      a verified request for the same subject.
    - **Task input is staged only from the task's own project's artifacts.** A
      deployment with no artifact store stages no task input.
    - **A failed per-task key mint refuses the step** instead of starting the
      agent with the static key.
    - **Media extraction accepts 15 container formats** (mov, matroska, ogg,
      mp3, wav, flac, aac, avi, asf, mpegts, mpeg, flv, aiff, amr, caf); any
      other format fails extraction.
    - **Building from source needs Go 1.26.9** (`go 1.26.0`, `toolchain go1.26.9`).
    - **`retention.graph_quarantine_days` (including `-1`, a legal hold) and
      `memory_eviction_audit_days` are now honoured.** Before this release
      quarantined knowledge-graph rows were swept at 30 days and
      `vornikctl retention --apply` used 365 days for eviction-audit rows,
      whatever was configured.
    - **Tool audit rows are kept at least 180 days.** A lower
      `retention.tool_audit_days` behaves as 180 unless you set
      `tool_audit_floor_override` with `tool_audit_floor_override_basis`.
    - **The skill distiller drafts a skill only from a task it can prove read
      no third-party content**, so expect few or no automatic drafts.
    - **New bounds:** stdio MCP calls stop at the server's `timeout_seconds`
      (default 120 s); podman run and pull stop at `runtime.image_timeout`
      (default 15 m) and other podman verbs at 60 s; email and GitHub chat
      turns stop at 10 m, and the email is then marked seen.
    - **`scheduler.execution_timeout`** is now read as the ceiling for a
      workflow with no `maxWallClock` (empty means none).
    - **The unix socket serves only the agent routes**, `POST /api/v1/doctor`
      and daemon-scope fix-it sessions need an admin-class key, and A2A peers
      receive only the lifecycle view of live events.
    - **Forge issue close and label writes** need
      `forge.issues.writes_without_approval: true`.
    - **Metrics:** `vornik_chat_requests_total{status="error"}` no longer
      includes timeouts and cancels (now `timeout` and `cancelled`), and
      `vornik_chat_model_health_trips_total` gains a `reason` label.
    - **Failure classes:** `MERGE_FAILED` now comes only from the merge-back;
      new classes `PROMPT_TOKEN_BUDGET`, `OUTPUT_CAP` and `wall_clock_exceeded`.
    - **Migrations 219–230** are applied automatically; SQLite gains the GDPR
      subject tables on the next start.
    - **Rebuild the agent image** for the sandboxed `document_render` helper,
      byte-correct tool-audit and shell-output caps, and the piper bundle's
      licence texts and source offer.
    - **The agent image's piper bundle carries espeak-ng (GPL-3.0-or-later).**
      Each release attaches its corresponding source archive,
      `vornik-agent-third-party-source-piper-2023.11.14-2.tar` with its
      `.sha256`; keep it available if you redistribute the image.
      The same archive is the corresponding source for the agent images of
      releases 2026.9.7 to 2026.10.5 and for images built from `main` since
      2026-09-26, which shipped the same piper bundle without licence texts
      or a source offer.
    - **Client cancels** (companion, Hermes, REST, Telegram `/cancel`) now
      cancel tasks waiting for children, input or an external event, and REST
      also cancels PAUSED tasks; a task awaiting approval is still refused.
    - **Bedrock clamps a requested `max_tokens` to the route cap**, like every
      other provider.
    - **SQLite:** deletes now remove child rows as Postgres does, and the
      retention sweeper now deletes there, so the first sweep can remove a
      backlog of expired rows. Rows orphaned before this release are not
      cleaned up.
    - **The skill distiller also checks where a task's goal was created;**
      tasks created before the upgrade are never distilled.
    - **Deleting a project now also deletes its OAuth tokens, memory audit
      rows, standing broker grants, tool grants, and workflow and integration
      approvals.** Export any of these you must keep first. A project
      re-created under a deleted project's ID no longer inherits its grants or
      approvals.
    - **SQLite: archived projects past their grace period are now wiped.**
      Before this release the wipe failed and deleted nothing, so the first
      sweep after the upgrade deletes every such project.
    - **Project delete-now waits for the outcome:** the API answers
      `deleted`, `deleted_with_errors` (with a warning and `residue_steps`
      naming what remains: artifact files, or a registry reload the next
      sweep completes), `DELETE_FAILED` (500) or `deletion_pending` (202),
      and `vornikctl project delete-now` exits 0, 3 (removed with residue)
      or 1 (not deleted).
    - **Companion tool calls that repeat an argument key are refused**
      (compared case-insensitively). Two argument names a 2026.10.5
      `vornikctl bench` sends are still accepted and counted in
      `vornik_companion_legacy_argument_total`; upgrade `vornikctl`.
    - **A `chat.timeout` of `0s` or less no longer leaves model calls
      unbounded;** the 300 s default applies.
    - **Metrics and outcomes:** `vornik_judge_evaluations_total` no longer
      counts a failed judge call as `ok`, and a timed-out autonomy evaluation
      is the new outcome `LLM_TIMEOUT` instead of `LLM_ERROR`.
    - **Companion bundles:** Claude Code 0.46.1, Codex 0.42.1, Hermes 0.21.6.
    - **The Hermes plugin reads its settings through Hermes,** so a Hermes
      gateway serving several profiles gives each profile its own Vornik URL
      and keys.
    - **The Hermes plugin no longer coaches a model to re-store a
      duplicate:** a note refused as already stored now says so and that it
      must not be stored again, so a forgotten fact is not re-stored
      reworded; and a note carrying leaked tool-call syntax (a garbled
      call meant for another tool) is refused before it reaches Vornik.
    - **Hermes's unattended sessions never reach the phone.** Cron jobs,
      `hermes chat -q` and webhook or `api_server` sessions with no client
      that can answer follow Hermes's own `approvals.*_mode` settings, and
      `hermes -z` runs in YOLO mode, so `hermes vornik approvals on` does not
      reach them. This is the limit for this release; lifting it needs a
      change in Hermes.
    - **With a small local model, "forget" can still be stored instead.**
      A model that sends Hermes's memory removal to Vornik as a new note,
      with garbled arguments, is refused for the shapes the plugin knows,
      but not for every shape. After asking Hermes to forget something,
      check `/vornik-memory` and forget any stray note there. Newer
      tool-calling models make this mistake far less often.

A security, compliance and "no silent hang" release.

- **Security.**
  - Task input staging is confined to the task's own project.
  - Step-output harvesting reads every file through one pinned directory.
  - Document renderers cannot read local files, fetch, or run script.
  - ffmpeg and ffprobe read only the uploaded file.
  - Live tool-call events carry the redacted audit row.
  - Broker artifact downloads are scanned byte for byte, and cached broker
    answers are tied to the account that produced them.
  - Gateway redirects stay on the same origin and are capped.
  - The skill distiller refuses goals that came from third-party surfaces.
  - A per-request `max_tokens` can no longer exceed the Bedrock route cap.
  - A project re-created under a deleted project's ID inherits none of its
    grants or approvals, and a deleted project's OAuth tokens are deleted.
  - Approver-device choice cards can be answered only with a choice.
  - A companion tool call that repeats an argument key is refused, so the
    audit row always shows the arguments that ran.
- **Compliance.**
  - Every outbound send of agent-authored content carries the AI Act Art 50
    notice; on Slack the notice and content go in one post.
  - GDPR Art 18 restriction (`vornikctl subject restrict`,
    `lift-restriction`) and Art 16 rectification run, and restriction also
    covers knowledge-graph reads.
  - A console page resolves a verified subject request, and the CLI applies the
    same gates.
  - The GDPR subject store and rights ledger work on SQLite, and the
    retention sweeper runs correctly there.
  - The agent image ships the licence texts and a source offer for its piper
    speech bundle.
- **Reliability.** Podman verbs, stdio MCP calls, system steps, repository
  commands and chat turns are bounded, and a bound that fires is recorded with
  its cause. A config-blocked task is re-queued, failed merge work is kept on a
  preserved ref, and approval pauses say what releases them. A CLI model
  provider call returns at its timeout even if a child process holds its
  output, a failed or timed-out judge is no longer counted as a success, and
  project deletion reports a partial or failed wipe instead of claiming
  success.
- **Hermes and companions.** Memory the user can see and forget, several
  accounts per provider, progress and result reuse, file reads from completed
  runs, and daemon-side GitHub issue triage. The paired approver device can
  install a read-only connector the operator has vetted, resolve an
  interrupted config apply, and shows requests the daemon withdrew; an
  assistant is told why its project is paused. The Claude Code bundle now
  names its tools as a plugin install exposes them, and the Claude Code and
  Codex bundles add an offline recall nudge (`VORNIK_NUDGE=off` disables it).
  A backlog deposit can record the level a bug was found at (`found_at`,
  `--found-at`).
- **Agent administration.** Refused agent-admin calls are recorded without
  their inputs, counted, and shown on the assistants page. A daemon-side
  failure to record a change is no longer counted as the assistant's refusal,
  and a failed refusal read degrades the page instead of breaking it.
- **Operator commands.** `vornikctl daemon drain`, `undrain` and `inflight`,
  and `vornikctl control-plane journal list` and `resolve`; `vornikctl
  retention` works on SQLite.
- **Console.** Form controls meet WCAG 1.4.11 contrast in both themes. The
  cache-savings figures name their cache and window: the spend page's
  provider prompt-cache savings cover the page window and every role/model
  pair, and the response cache served by Vornik covers all cached entries.
- **Correction.** Four items earlier listed under 2026.10.5 ship in this
  release; that section is marked. Five project keys carried a wrong
  "since" release: `broker` and `companion_push` shipped in 2026.10.1, and
  `retention.memory_require_approval` and `retention.memory_idle_days` in
  2026.10.5.

## 2026.10.5

!!! warning "Upgrade requirements"
    - **Pairing and approving need HTTPS.** `/ui/pair` and `/ui/approve/`
      refuse plain http to a non-loopback host. Serve TLS, use a TLS proxy, or
      browse to `http://localhost`.
    - **`X-Forwarded-Proto` counts only from a trusted proxy.** Enable
      `server.real_ip` and list the proxy host's own addresses in
      `server.real_ip.trusted_proxies` as single addresses (`/32`, `/128`,
      `127.0.0.1/32`), never a subnet that carries containers. The proxy must
      replace the header, not append to it. Behind a TLS proxy that is not
      listed, pairing and approving answer "HTTPS required". The daemon warns at
      startup when its public origin is https and `server.real_ip` is not
      configured.
    - **Idle memory retention can require phone approval (opt-in).** Set
      `retention.memory_require_approval: true` on a project and unused
      memory is no longer deleted automatically: after the idle window
      (`retention.memory_idle_days`, default 365) the daemon asks on the paired
      phone. Rejected or unanswered requests keep the data. Deploy this release
      before adding the key, then `vornikctl config reload`. Turning it off
      restores TTL and age-based deletion; back up first.
    - **Skill review can name the revision.** `skill_approve` and
      `skill_reject` accept `expected_version`; a superseded revision is refused.
    - **The updater refuses a downgrade** unless you pass `--allow-downgrade`,
      and `--ref main` uses the fetched `origin/main`.
    - **Rebuild the agent image** for the new `document_render` helper.
    - **Migrations 216–218** are additive and applied automatically.
    - **Hermes companion plugin 0.11.3** (from 0.11.1). *(Corrected 2026-10-13: an
      earlier edit of this page named 0.20.0, which ships in 2026.10.6.)*
    - **`vornikctl agent connect` exits 1 with one refusal line.** A script
      that matched "not connected" must match the new line or the exit code.

A brand, Hermes, approvals, memory and agent-admin release.

- **New brand.** The console, app icons, favicons and the docs site move to the
  new Vornik mark and colour scheme. The new console colours meet WCAG AA
  contrast in both themes, and the console and docs site serve their fonts
  themselves instead of calling Google Fonts. The docs site gains a brand page.

- **Hermes.**
  - Turning approvals on replaces a stale pin on a disconnected namespace.
  - Replacing a note with identical text no longer forgets it.
  - A note you forgot and add again is recallable again, when the forget came
    from Hermes's own forget path.
  - The admin skill reads the active definition of an owned workflow before
    editing it. Broker results accept only the declared output from an answer
    step in the latest execution. Older completed runs may need a fresh run;
    their files remain available through the artifact tools. *(Ships in
    2026.10.6, not 2026.10.5; corrected 2026-10-13.)*
- **Agent admin.**
  - `list_recipes` files the cover request every read owes.
  - `agent connect` states its refusal once.
  - Verbs accept a project's full id.
  - A credential already requested for a namespace serves the next project.
  - `update_project` changes a project's description or display name.
  - A role granted the `document_render` helper can convert staged Markdown to
    a PDF or HTML file.
  - Google document links are no longer redacted as high-entropy strings.
  - Adding an MCP server with an existing API name is refused. *(Ships
    in 2026.10.6; corrected 2026-10-13.)*
- **Approvals and devices.**
  - A lost pairing-poll response no longer unpairs the browser.
  - Paired devices get distinct default names, and the devices page shows the
    id, the last use and "never used".
  - `vornikctl pair-device` prints an https address and warns on plain http.
- **Standing grants.** A live grant is never hidden behind dead ones, and dead
  grants no longer starve live grants' digests.
- **Fixes.**
  - The updater prefers the fetched remote branch and refuses a downgrade.
  - Project removal is verified by the file's absence.
  - `vornikctl backup` explains a PostgreSQL client and server version mismatch.
  - The doctor checks agent models against your catalogue.
  - Guarded redirects stop after 10 hops.
  - Live task pages close dead websocket connections.
  - Skill reviews are bound to the revision they were shown.
  - Memory consolidation skips refuted and superseded notes. *(Ships in
    2026.10.6; corrected 2026-10-13.)*
- **Redirect discovery.** A new skill investigates an unexpected public
  redirect and reports only what independent evidence supports. See
  [Discover and validate redirects](../guides/redirect-discovery.md).
- **Runtime.** A Codex response cut off at the output cap reports
  `finish_reason: length`.

## 2026.10.4

!!! warning "Upgrade requirements"
    - **Rebuild the agent image.** It now contains the output-cap guard and
      the `glob` fix for a trailing `**`.
    - **Broker workflow schemas may no longer use property names containing
      `.`, `[` or `]`** in their input or proposal schemas. Rename such
      fields before you upgrade, or the workflow will not load.
    - **Project APIs no longer follow redirects.** Point `base_url` at the
      final endpoint.
    - **The updater now replaces config files you never edited** in canonical
      config directories, and lists each one it replaces. Files you edited are
      kept.
    - **Migrations 212–215** are additive and applied automatically.
    - Plugins: Hermes 0.11.1, Claude Code companion 0.32.0, Codex companion
      0.29.0.

A reliability and agent-admin release.

- **Paired phones stay paired.**
  - A double tap, two open tabs, or a slow decision could sign an approver
    phone out while other devices still listed it as active. Requests already
    in flight now share one renewed sign-in, so concurrency no longer signs a
    phone out.
  - A phone that does sign out, because its last answer never arrived, is told
    why. A `vornikctl pair-device` code restores the same device.
  - Per-approval renewal is kept, so a copied sign-in still dies at the
    phone's next approval. A browser riding along on the phone's approvals
    raises an alert.
- **Recipes, document input, per-role models.**
  - Agents can install tested recipe workflows: inbox digest, agenda and
    morning brief.
  - A workflow can take a text document as input, read-only.
  - An agent role may choose a model from the operator's catalogue. A remote
    destination needs one approval on the phone.
- **Setup clients see when a phone decision completes.** `list_my_setup`
  carries content-free notifications for setup approvals.
- **Credential entry refuses blank secrets.** Whitespace-only and
  invisible-only values are rejected; accepted values are stored exactly as
  entered.
- **Approvals.**
  - Plain-language summaries and risk levels.
  - Batch review of a workflow's proposed writes.
  - Bounded standing grants for repeated broker writes.
  - Hermes's own safety prompts can be answered on the paired phone.
  - An approval link opened in an unpaired browser leads back to the approval
    after pairing.
- **Agent-built workflows.**
  - Roles receive their instructions again.
  - A reply cut off at the output cap is never accepted as an answer.
  - A step that does not produce its handoff file fails instead of silently
    succeeding.
  - Failures keep their precise class for `task explain`.
- **Project APIs** support `auth.query_param`.
- **Older uid-agnostic agent launches are fixed.** With `keep-id` and no
  `run_as_user`, uid-agnostic agent images run as the daemon's UID and GID,
  and doctor reports the real shape.
- **Dependencies.** The telemetry server uses `undici 7.29.1`; the docs use
  `mkdocs-material 9.7.7`.

## 2026.10.3

A patch release.

- **`vornikctl` for macOS (arm64, amd64) is attached to the release.**
  2026.10.2 withheld it: the check that runs it on a Mac before attaching it
  could never pass. The check is fixed and now also runs on every push.
- **Hermes companion plugin 0.4.0.** `hermes vornik connect` connects Hermes to
  Vornik in one command (it runs `vornikctl agent connect hermes` and installs
  nothing itself); `hermes vornik status` shows what is configured, never a
  token's value. `VORNIK_URL` and the tokens are optional: an admin setup needs
  none of them. The plugin is ready for Hermes's plugin catalog.

## 2026.10.2

!!! warning "Upgrade requirements"
    - **Migrations 205–211** add the tables for agent credentials, approver
      devices and approval requests, and agent key columns. All additive.
    - **Back up `~/.config/vornik/secrets/store.key` once it exists.** Vornik
      creates it the first time an assistant's credential is stored, and the
      stored credentials cannot be opened without it.
    - **Deploy the new config assets once after this update.** This update
      runs the previous release's `vornik-update.sh`, which does not yet
      deploy them:
      `VORNIK_DEPLOY_REVISION=$(git -C ~/vornik rev-parse HEAD) ~/vornik/scripts/config-deploy.sh ~/.config/vornik`.
      From the next update on, the updater does it. Vornik picks them up
      without a restart.
    - No agent image rebuild is needed for this release.

**Vornik now lives at [github.com/EaseIT-cz/vornik](https://github.com/EaseIT-cz/vornik).**
The repository moved from `grinco/vornik`. Issues, releases and history came
with it, and the old address redirects, so an existing checkout keeps
updating.

- The agent image is now `ghcr.io/easeit-cz/vornik-agent`, with every
  earlier tag copied unchanged.
- If your configs still name `ghcr.io/grinco/vornik-agent`, they keep
  working: Vornik maps the old name. `vornikctl doctor` lists the files and
  the one-line command that updates them.
  *Correction (2026-10-02): in 2026.10.2 and 2026.10.3 that doctor check
  does not run in `vornikctl doctor` (it was wired into the wrong report);
  it does from the next release. Until then, find the files with
  `grep -rl ghcr.io/grinco/vornik-agent ~/.config/vornik/configs` and update
  them with `sed -i 's#ghcr.io/grinco/vornik-agent#ghcr.io/easeit-cz/vornik-agent#g'`.*

**Let your assistant set up Vornik, with Vornik as its safety layer.** Hermes,
Claude Code (including the Claude desktop app's Code-tab routines), Claude
Desktop and Codex connect with `vornikctl agent connect`. The assistant then
sets up its own projects, workflows (with schedules), REST APIs and MCP servers
through Vornik's MCP tools, and runs them. It never sees a credential:
credentials are entered on your paired phone. Every new connection, every
credential and every write the assistant wants to make is approved there, and
it receives only results shaped by the schema you approved. See
[Let your assistant set up Vornik](../guides/assistant-setup.md).

- `vornikctl pair-device` pairs your phone. Do it yourself, never through the
  assistant.
- `--url https://…` connects an assistant on another machine, for example a
  Mac, to your Vornik. `vornikctl` for macOS is now part of each release.
- The console's **Assistants** page shows what each assistant has set up.

**Fixes to `vornik-update.sh`:**

- After pulling the agent image, the update now tags it. Before, the image
  arrived untagged, so `ghcr.io/easeit-cz/vornik-agent:latest` named nothing, or
  the previous image, after an update that reported success. This fix applies
  on the update to this release.
- The rollback record (`STATE.txt`) now names the commit that was installed,
  not the checkout's, and prints no rollback commit when it cannot tell. An
  install whose checkout already sits at the target is updated without
  `--force`. A backup written by an earlier release can name the wrong commit
  here; use `<backup>/vornik.prev -version` instead.
- A missing `skopeo` is now named, rather than reported as "the registry could
  not be reached".
- An interrupted image build removes the build containers it left; older
  leftovers are reported with the command that removes them.
- Updates and re-run quickstarts now deploy config files a release adds,
  without changing any you have edited.

**Releases carry binaries.** Each Community release now attaches `vornik` and
`vornikctl` for Linux (amd64, arm64) and `vornikctl` for macOS (arm64, amd64),
with checksums, an SBOM and build provenance attestations. The macOS binary is
not signed: check it against `checksums.txt`, then run
`xattr -d com.apple.quarantine vornikctl`.

*Correction (2026-10-02):* 2026.10.2 itself shipped **without** the macOS
`vornikctl`. The check that runs it on a Mac before attaching it had a defect
and could never pass, so the release withheld both macOS binaries, as
designed when that check fails. The Linux binaries are unaffected. The macOS
`vornikctl` ships from 2026.10.3.

**Also fixed:** the task link in Slack and chat completion notices opened a
"project not found" page; it opens the task.

---

## 2026.10.1

!!! warning "Upgrade requirements"
    - **Rebuild or pull the agent image with this release.** The agent-side
      fixes below (the router, the prompt-token budget, the tool-result cap,
      request sizing and the memory-peak report) live in the image; with an
      older image none of them takes effect.
    - **SQLite: the first start rewrites stored timestamps** into one
      fixed-width form, once, one column at a time. Take a backup first.
      Postgres is not affected.
    - **A workflow whose `retry.on` names a deterministic error class no
      longer loads.** `retry.on` may name only `unclassified`,
      `llm_call_failed`, `container_start_failed`, `container_wait_failed`,
      `container_killed` and `context_timeout`; the error lists them. The
      shipped workflows already name only these.
    - **Fresh quickstart installs require an API key** (see Security). An
      existing install is not changed; re-running the quickstart over a
      config with `api.auth_enabled: false` prints a warning and leaves the
      file alone. If your install is reachable beyond your own machine with
      auth off, turn auth on.
    - Set `broker: true` on a project only after upgrading the daemon; an
      older daemon rejects a project file that carries it.
    - The `config_template_drift` doctor check can report findings it did not
      report before (a template value your deployment never took).
    - An MCP subscription by name only, with no matching server in
      `config.yaml`, is now withheld, and the doctor's
      `mcp_project_connections` row reports it as a warning.

**Security fixes from an external scan, and safer quickstart defaults.** An
external scan of a deployment found three real problems:

- `GET /api/v1/config` returned `admin.allowed_keys` and the S3
  `access_key_id` values in plaintext to an operator-scope caller. The dump
  redacts by key name and these names matched none of its rules. They are
  redacted now, and a test checks every credential-shaped config field.
  What it does not cover: a secret stored under a name that contains none of
  `key`, `pass`, `secret`, `token`, `cred` or `private`.
- The configuration assistant could pass a secret-named list (`api_keys:`,
  `allowed_keys:` written as a literal list in a project file) to the model.
  Such lists are now redacted whole, including lists of lists and lists of
  maps; a list of `${VAR}` references stays editable. A secret reached
  through a YAML alias (`api_key: *tok`, with the value defined under a
  harmless key) also passed; the assistant now refuses to read such a file
  until the value is inlined or moved to `${VAR}`. It also refuses a YAML
  file with more than one `---` document, whose later documents were never
  screened.
- `/ui/static/`, which is public so the login page can load, served a list of
  its files. Directory requests now return 404; the files themselves stay
  public.

The quickstart seed (also used by the Lima and macOS installers) listened on
all interfaces with auth off. A fresh install now generates an API key into
`~/.config/vornik/secrets/api.env` (readable only by you) and requires it;
log in to the UI with it, and source `~/.config/vornik/shell-env.sh` for
`vornikctl`. A fresh install also gets its own database password, but only
when no database exists yet, so a re-run never locks you out.

**Browser-login sessions can use the console again.** Since 2026.9.6 every
action that changed something (pausing a task, rechecking a channel) was
refused with `403` for a session logged in through the browser, because the
console never sent its CSRF token. It does now, and the `403` names the real
cause instead of blaming Basic Auth.

**Vornik as the broker for a front-end agent.** A chat agent such as Hermes
Agent can now hold no credentials at all: it delegates to workflows you write
in a project marked `broker: true`, passes typed inputs, and reads back only
one declared, schema-checked result document. Raw task content stays inside
Vornik. A broker workflow can also propose a write (a mail reply, say); you
approve it in `/inbox`, and Vornik executes exactly the arguments you
approved, once, with no model in between. Writes are off until you set
`broker.writes: on`. `result` can wait up to 25 seconds for a task to finish,
and a harness with a webhook can be pushed task and action states instead of
polling. `vornikctl companion grant --no-delegate` mints a memory-only key
that cannot start tasks. The Hermes plugin in `contrib/hermes-companion/` is
at 0.2.2; earlier READMEs named the memory provider `vornik`, which selects
nothing — it is `vornik-companion`. See the companion guide.

**Agents stop spending tokens on work that cannot change the result.**

- The adaptive router step gets no tools and a fixed answer format. It used
  to be offered tools, and a correct first answer was re-prompted into
  exploring the workspace.
- The retry ladder re-runs only transient failures. A schema violation used
  to be retried with identical inputs.
- The prompt-token budget leaves room for the final answer instead of
  stopping a step after its research and losing the work.
- A tool result enters the conversation capped at 32 KiB, with the full
  output kept for `tool_result_read`, which can now page through it.

**MCP servers recover on their own.** A project MCP server whose first
connection failed (for example, its container was restarting) was dropped
until the next restart, and every call to it failed with "not connected". It
is now retried in the background, you are alerted if it stays down for 10
minutes, and the doctor's new `mcp_project_connections` row lists such
servers. An unreachable server also no longer holds the API closed at
startup, which closes the 2026.9.8 known issue; a step whose server is still
starting waits up to 10 seconds for its tools.

**New.** `vornikctl package upgrade` upgrades an installed extension package
file by file and refuses, with every reason, if you edited or deleted
anything it contributed. Each step that runs in a fresh (non-warm) agent
container now records that container's memory peak.

**Fixes.**

- Opening a live task page no longer makes other open pages show finished
  steps as running again.
- A config edit made while another reload was running is applied instead of
  silently skipped.
- SQLite lease expiry and task update-time comparisons are exact; mixed
  timestamp formats made lease expiry wrong by up to a second and task update
  times compare wrongly by up to a day.
- Chat replies no longer start with invented markers such as "[from your
  notes: not applicable.]"; the model had been copying them from its own
  earlier replies.
- A fact you deliberately save to memory from chat or a companion needs three
  words, not 64 characters.
- Secret findings in artifacts, webhooks, backlog deposits and container logs
  now appear in the task's scan history.
- The spend page labels memory reranking instead of showing a raw value.

**Known issues.**

- Ingesting HTML or EPUB files through the companion's RAG-ingest workflow
  stores markup and archive bytes rather than the extracted text.
- Deleting or retiring memory does not yet remove the knowledge-graph
  entities and edges that only that memory supported.

---

## Earlier releases

One line per release. Upgrade requirements are kept in full.

### 2026.9.x

- **2026.9.8** — Claude Code no longer loses the Vornik companion when the daemon restarts; since Claude Code 2.1.282 its tools stayed gone until `/mcp`.
- **2026.9.7** — No request can make Vornik run a program on your host: only `vornikctl`, run by you, starts host processes, and document, media and voice extraction moved into the agent image.

!!! warning "Upgrade requirements"
    - **Rebuild or pull the agent image with this release.** Document, image,
      video and audio extraction and voice transcription and speech now run
      inside the agent image, never on your host. With an older image, PDF,
      OCR, video, audio and voice all report **"not available"** — there is
      no fallback to host programs. The image is about 1.8 GB; models are not
      included.
    - **Audio extraction changed engine.** It no longer runs the Python
      `whisper` command; it runs whisper.cpp with the model at
      `extractors.audio.model_path`, falling back to `voice.stt.model`. **With
      neither set, audio extraction is not available.**
    - `voice.stt.binary_path`, `voice.stt.ffmpeg_path`,
      `voice.tts.binary_path` and `voice.tts.ffmpeg_path` are now ignored. The
      daemon warns at startup when they are set; you can delete them.
    - **Host checks moved to `vornikctl doctor`.** The doctor in the UI and
      REST API now shows a single `host_checks` row telling you to run
      `vornikctl doctor` for the container and image checks.
    - **Stdio MCP servers can be added only by editing your config files on
      the host.** The admin UI, proposals and the project editors refuse them.
      HTTP MCP servers are unaffected.
    - Workflow changes applied **before** this release can no longer be rolled
      back from the UI; rollback refuses them and names the file. Changes
      applied from now on roll back as before.
    - If a project declares `dependencies:`, run
      `vornikctl deps install <project>` before its tasks run; until then its
      steps fail and name that command.
    - **Git:** a globally installed git-lfs (or any global filter driver) is
      no longer used by the daemon's git; run `git lfs install --local` in
      the project's workspace instead. The new `git_config_composition`
      doctor row lists anything dropped.
    - If a project's workspace cannot get an isolated worktree for a task,
      the task now fails with `WORKSPACE_UNAVAILABLE` instead of running
      unisolated. A git hook that breaks `git worktree add` is the usual
      cause.
    - Roles with `runtimePolicy: warm` no longer see the project
      workspace; use `ephemeral` for any role that needs it. Swarms
      scaffolded from the `basic`, `dev` or `research` presets had a warm
      lead; the daemon warns about them on load.
    - After upgrading, re-run the config asset install from the same release
      so the new `config_template_drift` doctor check has a current baseline.

- **2026.9.6** — Agent containers are bounded: a memory limit and CPU quota derived from your host, so one runaway step is a task-level event, not a machine-level one.
- **2026.9.5** — Memory knows what is current: retrieval ranks by freshness, and a recurring series supersedes its own older members.
- **2026.9.4** — Forge reads your CI and will not approve a red commit (`forge.ci.enabled`).
- **2026.9.3** — The updater no longer dies mid-run while reading a script it has just replaced.

!!! warning "Upgrade requirements"
    - **If `vornik-update.sh` once reported "Checkout already at target
      commit. Nothing to do." after a failed run**, your install was never
      updated. Compare `vornik --version` with
      `git -C ~/vornik describe --tags`; if they disagree, or
      `vornikctl doctor` reports `image_freshness` drift, run
      `./vornik-update.sh --force`.
    - The fix cannot repair the update that delivers it: expect the first
      update to 2026.9.3 to fail on an affected host, then run it again.

- **2026.9.2** — The agent's file and git tools moved from bash into a small Go helper in the agent image; their results are unchanged for valid UTF-8 content.
- **2026.9.1** — A workflow's system step (for example `forge.fetch_diff`) hands its output to the next agent step; before, the agent received none.

!!! warning "Upgrade requirements"
    - **If you use the forge reviewer, set your mention handle.**
      `mention_handle` defaults to Vornik's own App slug; set it to your own
      App's slug, or commands will not match. An empty value matches nothing.
    - **Review volume goes up on active repositories.**
      `forge.auto_review_on_push: false` restores first-review-only.

- **2026.9.0** — `vornikctl doctor` no longer reports OK for a check it never ran: thirty checks that meant "not evaluated" now report `SKIPPED`.

### 2026.8.x

- **2026.8.9** — Invalid step results are stored as readable diagnostics so executions continue past the cause, delegations and checkpoints survive a deleted ancestor task, and right-to-erasure now also removes derived knowledge-graph data.
- **2026.8.8** — Telemetry's reporting URL changed (update egress rules), credential masking no longer breaks the output-field check that failed correctly-completed steps, and failed steps now carry the failure message and end of the log.
- **2026.8.7** — A tester role must now list the cases it checked and a step with a verified output file no longer fails for an empty summary, both measured to eliminate most retries; a daemon with broken config now stops instead of serving.
- **2026.8.6** — Bedrock roles with a declared output schema had been failing outright and now work; failed steps report their actual cause instead of a generic container-exit label; and agents are now shown the output rules they are judged against.
- **2026.8.5** — Retried step-spend was silently overwriting prior attempts (unrecoverable historically; fixed going forward), cached prompt tokens are now counted on streamed calls, and a new adoption dashboard shows how much of the product each team has used.
- **2026.8.4** — Agentic work on self-hosted open-weight models was non-functional because a `response_format` directive blocked tool calls and is now withheld when tools are offered; new optional `speed_aware_timeouts` and `default_step_timeout` settings.
- **2026.8.3** — Bedrock embeddings never computed a query vector so semantic search was silently keyword-only; embedding spend now appears in rollups; and `vornikctl bench memory` is a new retrieval-quality benchmark.
- **2026.8.2** — Slack direct messages were silently dropped when `channel_allowlist` was empty (affects 2026.8.0 and 2026.8.1) and are now exempt; the App Home tab now reflects actual channel access.
- **2026.8.1** — Four read-only agent tools (`memory_search`, `skill_fetch`, `get_conversation_window`, `summarize_thread`) were usable by every role regardless of its tool allow-list; a finished task's result could be permanently lost from its chat of origin.
- **2026.8.0** — Vornik can self-authenticate to remote MCP servers via OAuth 2.1, chat allowlists now fail closed by default, and a knowledge-graph extractor that silently discarded most of its input is fixed (run `vornikctl memory regraph` to reclaim marked chunks).

!!! note "New configuration keys"
    `telegram.allow_unlisted_users`, Slack `allow_unlisted_senders`. Both default
    to the safe value. See the configuration reference.

### 2026.7.x

- **2026.7.7** — The assistant can now see sent images, hear transcribed audio, and read video keyframes; GDPR Article 17 erasure and Article 15/20 data-subject tooling landed; and AI-disclosure notice now covers pull-request comments and third-party API posts.
- **2026.7.6** — Slack replies to top-level messages now land in the channel rather than a thread, channel-level Slack conversations now share one memory, and quoted email trailers are trimmed so the bot stops reading its own words as someone else's.
- **2026.7.5** — A security release from two audits, whose critical fixes closed command execution in the macOS installer and a symlink escape in archive extraction; anonymous usage telemetry is now on by default; and per-task spend caps plus parallel workflow steps.
- **2026.7.4** — Non-swarm LLM paths now fail over and recover automatically via `chat.router.model_fallbacks`; tool-budget refinements including a `standard` tier downscale; and reminders can run a task on a cadence and deliver the outcome.
- **2026.7.3** — A security hardening pass (path confinement, cookie `Secure`, bounded allocations), autonomy workspace-state hygiene with an updated auto-commit message, and an agent LLM circuit breaker matching the chat router's.
- **2026.7.2** — Automation Composer turns a plain-language description into a validated project (disabled by default), narrated execution shows task progress, and Fix-It Doctor opens failed tasks into a guided repair chat.
- **2026.7.1** — Large tool outputs stay out of the context window via compact handles, end-to-end project creation with a readiness page, and clearer Community/Enterprise edition boundaries including Memory Firewall in Community.
- **2026.7.0** — The product was renamed `swarmd` → **vornik** and `swarmctl` → **vornikctl** across commands, paths, env vars, and dashboards; edition-aware Community/Enterprise builds; and public docs at docs.vornik.io.

!!! warning "This release renames the product"
    `swarmd` is now **vornik** and `swarmctl` is now **vornikctl**. Service
    names, command names, config paths, environment variables, and dashboards
    changed. Review your automation for the `swarmd` → `vornik` migration before
    upgrading, and always take a backup first.

!!! note "Restart required"
    Restart the daemon after upgrading to pick up the new behavior.

### 2026.6.x

- **2026.6.1** — Workflows can be edited as a graph, project workspaces can be cloned and pushed over HTTPS with a per-project key, and `vornikctl support-report` produces a redacted self-contained diagnostic archive.
- **2026.6.0** — Vornik can plan a labeled issue, make the change across subtasks, review its own diff, and open a draft pull request; self-improving workflows replay-test proposed repairs; and GitHub login for the web UI.

!!! note "Upgrade"
    Restart the daemon to pick up the new behavior. Add `TimeoutStopSec=90s` to
    the systemd unit so the bounded shutdown has room to drain. Log forwarding,
    the support report, real-IP resolution, and git-over-HTTPS workspace access
    are all opt-in — existing deployments are unaffected until you configure
    them.

### 2026.5.x

- **2026.5.9** — The conversational project-setup wizard now works end-to-end and can be pinned to its own model; new installs default to zero-egress agent network isolation; and prebuilt binaries plus RPM/DEB packages ship per release.
- **2026.5.8** — Counterfactual replay re-runs a past task with one variable changed for side-by-side comparison, and memory items now carry policy metadata with advisory enforcement logging every retrieval by default.
- **2026.5.7** — A new landing page with activity tiles, a project template gallery, per-project home pages, plain-language failure banners, and retry-from-the-failed-step in the UI.
- **2026.5.6** — Runaway-loop protection caps adaptive routing depth, and adaptive routing no longer silently falls back to the default workflow but fails loudly instead.
- **2026.5.5** — Recall improved via richer embedding context, reranking, diversification, and TTL enforcement; new `vornikctl memory` commands reclassify, reembed, and list prune candidates.
- **2026.5.4** — Native AWS Bedrock support for chat and agents, faster interrupted-task recovery, and dashboards surfacing which models produce malformed output.
- **2026.5.3** — Declarative output schemas for agent roles eliminate a class of wrong-shape failures, with `vornikctl doctor` flagging mismatches; security hardening across container isolation and secret detection.
- **2026.5.2** — Failed tasks include a plain-language post-mortem explainer; web UI subtree now requires authentication and a cross-project access path was closed.
- **2026.5.1** — Cancelled tasks now show their accumulated LLM cost, and autonomy's duplicate-suppression matches by topic similarity rather than exact text.
- **2026.5.0** — A hallucination-detection pipeline flags unsupported claims across agents, chat, and autonomy; multimodal image input through chat; and secret redaction at every persistence point.

### 2026.4.x

The 2026.4 series built vornik from its first stable release into a capable
multi-agent platform. Notable user-facing milestones:

- **2026.4.14** — A typed agent tool set (`file_edit`, `grep`, `glob`, and
  typed git inspection tools) with per-role allowlists; live task-log tailing
  in the CLI and UI; signed webhook ingress with audit history; a project
  onboarding wizard; and a browser-based project YAML editor with validation.
- **2026.4.13** — Direct-API access to subscription-billed model backends
  (no CLI subprocess), a multi-backend chat router, a headless-browser fetch
  capability for agents, and an expanded `vornikctl doctor` with new schema,
  security, cost, and hygiene checks.
- **2026.4.12** — Per-task cost drill-down, local-timezone budgets, tool-call
  rate limits, a per-project data-retention sweeper, and `vornikctl backup` /
  `restore`.
- **2026.4.11** — First-class **LLM spend tracking**: per-step token and cost
  metrics, a per-project spend panel (24h / 7d / 30d / month-to-date with a
  per-role breakdown), and soft/hard USD budgets enforced before work starts.
  Introduced "effective cost" (spend per successful step) so a cheap-but-flaky
  model stops looking cheap. See [Cost and caching](../guides/cost-and-caching.md).
- **2026.4.10** — Per-user channel project scoping enforced on every action,
  per-project tool servers reached through the daemon (no per-agent
  credentials), and a deterministic git-backed workspace so "task completed"
  reliably means "output was saved."
- **2026.4.9** — Per-task git worktree isolation, a swarm-agnostic adaptive
  workflow that works with any swarm, a runtime autopilot on/off toggle, and
  lenient registry loading so one broken project no longer takes down the rest.
- **2026.4.8** — Per-role model overrides applied correctly to warm containers,
  an expanded `vornikctl doctor`, and additional conversation session controls.
- **2026.4.7** — **First stable release.** The autonomous development pipeline,
  durable task queue and scheduler, the multi-step workflow engine, the
  server-rendered web dashboard, and the conversational bot interface.

---

For configuration details on anything mentioned here, see
[Configuration reference](../reference/configuration.md) and the
[Guides](../guides/index.md).
