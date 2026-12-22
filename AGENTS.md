# AGENTS.md — Vornik for AI agents

You are an AI agent (Claude Code, Codex, Gemini CLI, …). This file is
written for you, in two parts:

- **Part 1 — using Vornik** (Runbooks A, B, D): your user asked you to set up
  Vornik, connect it to an LLM, wire yourself in, or update an install. Every
  step is a command plus a check. Run the command, verify the check, and only
  then continue. If a check fails, stop and triage with the step's hints — do
  not push on past a failed check.
- **Part 2 — changing the code** (§1–§10): the operative rules for anyone,
  human or agent, changing this codebase. `CLAUDE.md` imports this file, so
  Claude Code loads the same rules.

## Trust & safety (read first)

- During install, Vornik doesn't send your data to us or any third party.
  Secrets are written to `~/.config/vornik/secrets/` and never transmitted.
- Setup talks to your local daemon at `http://localhost:8080`. The outbound
  calls are ones you trigger yourself: validating your chat/LLM key against
  the endpoint you entered, and — if you enable memory/RAG — validating your
  embedding key against that endpoint. Never any Vornik service.
- The installer is open source — review `deployments/podman/quickstart.sh` before running.

### Install (reviewable)

```bash
curl -fsSL https://get.vornik.io -o quickstart.sh
less quickstart.sh          # review — nothing leaves your machine
bash quickstart.sh
```

(One-liner `curl -fsSL https://get.vornik.io | bash` is the convenience option.)
Note: the two-step path depends on `get.vornik.io` serving the current script;
the in-repo `deployments/podman/quickstart.sh` is the reviewable source of truth.

### If a task fails after install

1. `vornikctl doctor` — checks agent-LLM topology, workspace uid, upstream key, and more.
2. `vornikctl report` — opens a pre-anonymized GitHub issue you review and submit.

### Upgrading from an install before this release

The installer seeds `~/.config/vornik/configs/` only on first install (when
it's empty) and preserves your existing configs on later runs — so an older
`~/.config/vornik/configs/projects/dev-project.yaml` keeps `autonomy.enabled: true`.
If you don't want unattended scheduling, set it to `false` (or toggle it off
in the UI). `vornikctl doctor` (autonomy_budget_guard) flags autonomy-enabled
projects.

**Ground rules**

1. **Ask before privileged commands.** Package installs (`sudo dnf/apt/…`)
   and `loginctl enable-linger` change the system — surface them to your
   user before running. Everything else below is user-scoped.
2. **Never echo or commit secrets.** LLM API keys and `sk-vornik-*` bearer
   tokens go only into the files named below, never into chat output, shell
   history you display, or git.
3. **Target platform is Linux with rootless Podman.** On macOS/Windows,
   stop and point your user at `docs/public/getting-started/index.md`.

---

## Runbook A — zero → hello world

### A0. Ask first, then check what is already here

Before anything else, ask your user:

> Do you already have a Vornik: one your company or a provider runs for you
> (a managed instance, for example `https://<name>.vornik.cloud`), or one on
> another machine?

| answer | you |
|---|---|
| yes | follow "Connect to an existing Vornik" at the end of this runbook with the address your user gives; do not install |
| no, or not sure | check this machine, below |

Do not read an absent local daemon as proof your user has no Vornik: theirs
may live on another machine. If the check below finds nothing and your user
was not sure, ask again before you install.

Then ask the local daemon whether Vornik is set up:

```bash
[ -r ~/.config/vornik/shell-env.sh ] && . ~/.config/vornik/shell-env.sh
curl -sS http://localhost:8080/api/v1/setup/status -H "X-API-Key: ${VORNIK_API_KEY:-}"
```

| answer | you |
|---|---|
| connection refused (no daemon) | continue with A1: nothing is installed |
| 200 with `"fresh_install":true` | skip to A2: installed, not yet set up |
| 200 with `"fresh_install":false` | stop: Vornik is already set up. Tell your user; to update it, follow Runbook D in `AGENTS.md` at github.com/EaseIT-cz/vornik |
| anything else (401, 5xx) | stop and show your user the response |

### A1. Install the stack

One command builds the daemon + CLI (in an ephemeral container — no Go
toolchain needed), starts PostgreSQL + pgvector in a container, and runs the
daemon as a rootless `systemctl --user` service. It may `sudo`-install
missing prerequisites — warn your user first (rule 1):

```bash
# Recommended for agents — verify the installer's checksum before running it:
REF=<release>  # a tag from github.com/EaseIT-cz/vornik/releases that ships quickstart.sh.sha256
base="https://raw.githubusercontent.com/EaseIT-cz/vornik/$REF/deployments/podman"
curl -fsSLO "$base/quickstart.sh" && curl -fsSLO "$base/quickstart.sh.sha256"
sha256sum -c quickstart.sh.sha256 && VORNIK_REF="$REF" bash quickstart.sh

# Or the convenience one-liner (pins the release tag baked into the script;
# set VORNIK_REF=main for bleeding-edge):
curl -fsSL https://get.vornik.io | bash
# Already inside a Vornik checkout? Use it as the build context instead:
VORNIK_SKIP_FETCH=1 VORNIK_DIR="$PWD" bash deployments/podman/quickstart.sh
```

**Check:** the script ends with `Vornik is up and ready.`, and:

```bash
curl -fsS http://localhost:8080/readyz
# → {"status":"ready","checks":[{"name":"database","status":"ok"}]}
```

**If not:** `journalctl --user -u vornik -e` — the loader names any config
placeholder that is empty. Triage table: `deployments/podman/README.md`.

Binaries land in `~/.local/bin` (`vornik`, `vornikctl`). If `vornikctl` is
not found, prefix commands with `~/.local/bin/` or fix `PATH`.

**Serving it over HTTPS (optional).** On a host with a public DNS name and
Caddy installed, add `VORNIK_PUBLIC_HOSTNAME=<name>` to the quickstart
command. Caddy terminates TLS and adds no credential; people still sign in
with their own key. It writes `/etc/caddy/vornik.caddy` with `sudo`, so ask
your user first (ground rule 1). Steps and checks:
`deployments/podman/README.md`, "HTTPS with the quickstart".

**From here on, start every command block with
`. ~/.config/vornik/shell-env.sh`.** The installer wrote it. It points
`vornikctl` at the same config as the daemon and exports `VORNIK_API_KEY`,
this install's operator key, which every API call below sends. Never print
that variable (ground rule 2). Your shell may not keep variables between
commands, so source it again in each block.

### A2. Connect an LLM (the setup API)

The first-run web guide at `http://localhost:8080/ui/setup` and this API
are the same flow; as an agent, drive the API. Ask your user for their
OpenAI-compatible endpoint, model ID, and API key (rule 2), then:

```bash
. ~/.config/vornik/shell-env.sh   # the install's config and operator key
SID=$(curl -fsS -H "X-API-Key: $VORNIK_API_KEY" -X POST http://localhost:8080/api/v1/setup/session \
  -H 'Content-Type: application/json' -d '{}' | sed -n 's/.*"id":"\([^"]*\)".*/\1/p')

# Validate first — this makes a live call to the provider:
curl -fsS -H "X-API-Key: $VORNIK_API_KEY" -X POST "http://localhost:8080/api/v1/setup/session/$SID/validate" \
  -H 'Content-Type: application/json' \
  -d '{"endpoint":"<ENDPOINT>","api_key":"<KEY>","model":"<MODEL>"}'
```

**Check:** the response reports the endpoint and model reachable. Fix
endpoint/key/model until it does — committing a broken config wastes a
restart.

```bash
. ~/.config/vornik/shell-env.sh   # the install's config and operator key
# Commit chat, then turn memory on with keyword search: it needs no
# embedding endpoint, and your agent's remember/recall (Runbook B) work at
# once. Add an embedding endpoint later from /ui/setup for semantic recall.
# SID is the session id from the block above; set it again if your shell
# did not keep it.
curl -fsS -H "X-API-Key: $VORNIK_API_KEY" -X POST "http://localhost:8080/api/v1/setup/session/$SID/commit" \
  -H 'Content-Type: application/json' \
  -d '{"endpoint":"<ENDPOINT>","api_key":"<KEY>","model":"<MODEL>"}'
curl -fsS -H "X-API-Key: $VORNIK_API_KEY" -X POST "http://localhost:8080/api/v1/setup/session/$SID/memory/commit" \
  -H 'Content-Type: application/json' -d '{"enabled":true,"keyword_only":true}'
```

This writes the key to `~/.config/vornik/secrets/chat.env` (the daemon
sources that directory itself on start) and patches
`~/.config/vornik/config.yaml`. Manual fallback: set `VORNIK_CHAT_API_KEY`,
`CHAT_ENDPOINT`, `CHAT_MODEL` in `~/.config/vornik/vornik.env`.

### A3. First project + dispatcher

The installer ships a personal assistant, `assistant-project`. Create it
only if `vornikctl project list` does not show it:

```bash
. ~/.config/vornik/shell-env.sh   # the install's config and operator key
vornikctl project list | grep -qw assistant-project || {
  vornikctl init project --template personal-assistant assistant-project \
    --config-dir "$HOME/.config/vornik/configs" &&
  vornikctl config reload    # loads the new project into the running registry
}
curl -fsS -H "X-API-Key: $VORNIK_API_KEY" -X POST http://localhost:8080/api/v1/setup/dispatcher \
  -H 'Content-Type: application/json' -d '{"project_id":"assistant-project"}'
```

If `init project` refuses with "file already exists", a project made
earlier from the same template holds its files: stop and show your user;
do not pass `--force`.

**Check:** `vornikctl project list` shows `assistant-project`, and the
dispatcher commit returns `"committed":true`.

### A4. One restart, then verify

Config from A2/A3 activates at process start. Ask the daemon to restart
itself (call it on `localhost` only):

```bash
. ~/.config/vornik/shell-env.sh   # the install's config and operator key
curl -sS -H "X-API-Key: $VORNIK_API_KEY" -X POST http://localhost:8080/api/v1/setup/apply
# → 202 {"applying":true}: the daemon restarts in about 30 s
```

On 202, poll `curl -fsS http://localhost:8080/readyz` every 5 s until it
answers ready. A refused connection is expected while the daemon restarts.
Allow 120 s; if it is not ready by then, stop and show your user
`journalctl --user -u vornik -e`.

If the call is refused, its JSON `code` says what to do:

| code (HTTP status) | you |
|---|---|
| `NO_SUPERVISOR` (409), `RESTART_NOT_WIRED` (503) | run `systemctl --user restart vornik`, then poll `/readyz` the same way |
| `JOB_RUNNING` (409) | a job is running: wait 30 s and call again, at most 10 times, then tell your user |
| `ALREADY_APPLYING` (409) | another apply will restart it: poll `/readyz` the same way and accept ready |
| `NOT_CONFIG_WRITER` (409), `CONFIG_LOCK` (503), `TASKS_UNREADABLE` (500) | stop and show your user the response; none should occur on a first install, so report it as a bug |

Then verify:

```bash
. ~/.config/vornik/shell-env.sh   # the install's config and operator key
vornikctl doctor                              # feature readiness incl. chat
curl -fsS -H "X-API-Key: $VORNIK_API_KEY" http://localhost:8080/api/v1/setup/status
# → "fresh_install":false — onboarding is complete
```

### A5. First task

The assistant's workflows research and write, so give it a small question.
A bare greeting is refused with `ROUTE_NO_FIT` ("no workflow fits this
task"); greetings belong in the chat below.

```bash
. ~/.config/vornik/shell-env.sh   # the install's config and operator key
vornikctl task submit -p assistant-project \
  --prompt "In three sentences, explain what a local-first AI agent orchestrator is."
# Poll the returned task ID (first run pulls/warms the agent container — allow a few minutes):
vornikctl task get <taskId> -p assistant-project     # Status: COMPLETED
vornikctl task tail <taskId> -p assistant-project    # the answer, after "--- persisted ---"
```

**Check:** `task get` shows `Status: COMPLETED`, and `task tail` prints the
answer after `--- persisted ---` (`task get` does not show it). Show your
user the answer and the chat UI:
`http://localhost:8080/ui/projects/assistant-project/chat`.

### Connect to an existing Vornik (managed or on another machine)

Use this instead of A1 to A5 when your user already has a Vornik. Its
operator runs it: never run the installer, `setup/*` calls or restarts
against it. Set its address, then check it answers:

```bash
VORNIK_URL="https://<the address your user gave>"
curl -fsS "$VORNIK_URL/readyz"
# → {"status":"ready",...}
```

**If not:** stop and show your user the response; a managed instance's
operator fixes it.

1. **A key** (not needed for claude.ai or chatgpt.com, which sign in). Ask
   your user which applies:
   - **They can sign in to that Vornik's console** (self-hosted or
     managed): they open `$VORNIK_URL/ui/companion` (Manage → Connect an
     assistant), choose the project, and choose **Create a companion key**.
     The page offers only projects they may use.
   - **They cannot sign in, or have no project there:** the person who runs
     that Vornik creates the key on the server with
     `vornikctl companion grant` (Runbook B2), or gives them access to a
     project, and hands the key over privately.

   The key is shown once. Your user gives it to the plugin or their shell
   profile themselves, never in chat (ground rule 2, above).
2. **Connect your client:**
   - **Claude Code:** `claude plugin marketplace add EaseIT-cz/vornik`, then
     `claude plugin install vornik-companion@vornik`. When the plugin asks,
     your user enters the address and the key.
   - **Codex:** your user puts `export VORNIK_URL=...` and
     `export VORNIK_COMPANION_TOKEN=...` in their shell profile and opens a
     new shell (or sources the profile), then:

     ```bash
     codex mcp add vornik --url "$VORNIK_URL/api/v1/mcp/companion" \
       --bearer-token-env-var VORNIK_COMPANION_TOKEN
     ```

     Before the first session, add to `~/.codex/config.toml` (Codex asks
     before every MCP call otherwise, and `codex exec` refuses them;
     measured with Codex 0.162.0):

     ```toml
     [mcp_servers.vornik]
     default_tools_approval_mode = "approve"
     ```
   - **claude.ai or chatgpt.com:** no key. Add a custom connector with the
     URL `$VORNIK_URL/api/v1/mcp/companion` and sign in to Vornik when asked.
3. **Check:** in a new session, ask the assistant to call Vornik's `whoami`.
   It names your user's project. If it answers 401 or 403, the key is wrong
   or revoked: your user gets a new one the way they got the first (step 1);
   do not retry the same key.

---

## Runbook B — wire yourself in (companion + RAG)

Vornik can serve **you**: an MCP endpoint for delegating async work to
swarm agents and a per-project RAG memory you can `remember`/`recall`
across sessions. Set it up for yourself after Runbook A.

### B1. Capability check

```bash
curl -fsS http://localhost:8080/api/v1/capabilities
```

**Check:** `features.companion-v1` and `features.companion-mcp` are `true`.

### B2. Companion project + scoped key

```bash
vornikctl init project --template companion "companion-$USER" \
  --config-dir "$HOME/.config/vornik/configs"
vornikctl config reload

# Mint a key scoped to YOUR CLI. Native companion plugins exist for Claude Code
# and Codex only, so set --client to match: claude-code OR codex. If you are
# Codex, also pass --repo-scope=<canonical git remote, e.g. github.com/ORG/REPO>:
# Codex has no SessionStart scope injector, so the key default backstops any
# memory call that omits repo_scope (keeps chunks from landing NULL-scoped).
vornikctl companion grant \
  --project="companion-$USER" \
  --client=claude-code \
  --label="$(hostname)/$USER" \
  --workflows=companion-architectural-review,companion-doc-review,companion-contract-review,companion-research-gather,companion-report-summarize,companion-rag-ingest \
  --budget-usd=25 \
  --memory-all \
  --skill-all
```

`--memory-all` grants RAG `remember`/`recall`; `--skill-all` grants the
knowledge-skill store (`skill_read`/`write`/`admin`) — both are the
recommended default for a companion project so you can capture reusable
procedures as **knowledge skills** and approve them without a second grant.
Drop `--skill-admin` (use `--skill-read --skill-write`) if you want proposals
to require a separate operator approval; drop `--skill-all` entirely for a
delegate-only key.

**Check:** the grant prints a `sk-vornik-…` secret — it is shown once.
Store it per rule 2 (next step), never in your transcript.

### B3. Install the plugin (Claude Code / Codex only)

Native companion plugins are packaged for **Claude Code** and **Codex** only.
First export the connection env in your shell profile (both clients):

```bash
export VORNIK_URL="http://localhost:8080"
export VORNIK_COMPANION_TOKEN="<the sk-vornik-… secret>"
```

**Claude Code** — the plugin ships in this repo (`contrib/claude-code-companion`).
Inside the CLI:

```
/plugin marketplace add <path-to-this-checkout>
/plugin install vornik-companion@vornik
```

Full options and MCP wiring: `contrib/claude-code-companion/README.md`.

**Codex** — the adapter ships in `contrib/codex-companion`. Register the
companion MCP endpoint:

```bash
codex mcp add vornik \
  --url http://localhost:8080/api/v1/mcp/companion \
  --bearer-token-env-var VORNIK_COMPANION_TOKEN
```

Codex asks before every MCP tool call (measured with Codex 0.162.0). To let
Vornik's tools run without a prompt each time, add to `~/.codex/config.toml`:

```toml
[mcp_servers.vornik]
default_tools_approval_mode = "approve"
```

Codex has no slash-command / SessionStart layer, so there is no `/plugin`
step and no auto session digest — call the `mcp__vornik__*` tools directly
(`catalog`, `recall`, `delegate`, `remember`, …). Full options:
`contrib/codex-companion/README.md`.

**Claude Desktop / Cowork** — no plugin; one command stores the key in a file
only the user can read and adds a stdio entry to Claude Desktop's config
(no Node, no token in that file):

```bash
printf '%s\n' "$VORNIK_COMPANION_TOKEN" | \
  vornikctl companion connect claude-desktop --key-stdin --url "$VORNIK_URL"
vornikctl companion doctor --client claude-desktop   # each failure names its fix
```

**Check:** connect prints the key's project; after a Claude Desktop restart a
`recall` works. Full page: `docs/public/guides/claude-desktop.md`.

**Any other CLI** (Gemini CLI, opencode, …): there is no native plugin, but
any CLI that speaks MCP works. Mint the key with `--repo-scope` (this CLI
has no hook to stamp one), then:

```bash
printf '%s\n' "$VORNIK_COMPANION_TOKEN" | \
  vornikctl companion connect generic --print --key-stdin --url "$VORNIK_URL"
vornikctl companion instructions --write AGENTS.md --url "$VORNIK_URL"
vornikctl companion doctor --client generic --url "$VORNIK_URL"
```

Paste the printed MCP entry into your CLI's settings. Your CLI prefixes
Vornik's tool names (`vornik_recall`, `mcp_vornik_recall`). There is no
session digest: call `recent_memory` when a session starts.

**Check:** the doctor passes, and your CLI lists Vornik as connected. Full
page, with the Gemini CLI and opencode entries as measured:
`docs/public/guides/any-agent.md`. B4 below still works over plain HTTP.

### B4. RAG round-trip smoke test

You can verify the memory path over plain HTTP before a session reload —
the plugin's MCP endpoint is stateless JSON-RPC:

```bash
MCP="$VORNIK_URL/api/v1/mcp/companion"
AUTH="Authorization: Bearer $VORNIK_COMPANION_TOKEN"

# remember a canary…
curl -fsS -X POST "$MCP" -H "$AUTH" -H 'Content-Type: application/json' -d '{
  "jsonrpc":"2.0","id":1,"method":"tools/call",
  "params":{"name":"remember","arguments":{
    "content":"AGENTS.md smoke canary: companion RAG round-trip works on this install.",
    "tags":["agents-md-smoke"]}}}'

# …recall it (embedding is async — if the first recall misses, wait ~5s and retry once)
curl -fsS -X POST "$MCP" -H "$AUTH" -H 'Content-Type: application/json' -d '{
  "jsonrpc":"2.0","id":2,"method":"tools/call",
  "params":{"name":"recall","arguments":{"query":"AGENTS.md smoke canary"}}}'
```

**Check:** remember returns `"decision":"ALLOW"`; recall's hits include the
canary. Clean up after yourself so the canary never pollutes real recalls:

```bash
curl -fsS -X POST "$MCP" -H "$AUTH" -H 'Content-Type: application/json' -d '{
  "jsonrpc":"2.0","id":3,"method":"tools/call",
  "params":{"name":"memory_correct","arguments":{
    "wrong_claim":"AGENTS.md smoke canary: companion RAG round-trip works on this install.",
    "max_refutes":1}}}'
```

Once wired in, start a fresh session. On **Claude Code** the plugin's
SessionStart digest lists finished delegations and recent project memory, and
`recall`/`remember`/`delegate` are available as native tools. On **Codex** the
`mcp__vornik__*` tools are available natively (no session digest — call
`recent_memory` yourself to catch up). On any **other CLI**, keep using the
HTTP calls above.

### B5. Capture a knowledge skill (with `--skill-all`)

RAG memory is for **facts**; a **knowledge skill** is a reusable **procedure**
the agent should apply — a troubleshooting flow, a deploy sequence, a
non-obvious fix. Once an operator approves it, vornik injects it into swarm
roles AND serves it to every companion client, so you write it once and it's
available everywhere.

On **Claude Code**: `/skill-propose`, `/skill-search`, `/skill-approve`,
`/skill-set-global`. On **Codex**: the `skill_propose` / `skill_search` /
`skill_get` / `skill_set_global` MCP tools (see the `knowledge` skill). A
proposal lands as a `draft` and does not fire until approved (`skill_admin`).

**Cross-project (global) skills.** By default a skill only injects into its
home project. Mark it **global** — `skill_propose global:true`, or
`/skill-set-global <id>` / `vornikctl knowledge set-global <id>` — and it
injects into **every** project's roles, so a procedure captured in your
`companion-$USER` project reaches the autonomy roles (e.g. `family`,
`assistant`) too. Global drafts are labelled "affects ALL projects" wherever
they're reviewed.

---

## Runbook D — updating an existing install

For a host installed via Runbook A, **upgrade in place** with the update
script — do NOT re-run the install one-liner to update. It rebuilds the
binaries in the same ephemeral golang container the quickstart uses (no host
Go), takes a DB dump + binary/config backup first, and prints exact rollback
commands.

### D1. Read the upgrade requirements first

A release can need action **before** you upgrade: a key file to back up, a
setting that changes default, a config key that is now refused. Each such
release lists them in a **"Upgrade requirements"** box at the top of its
release notes. 2026.11.1, for example, requires backing up the secret store
key and turns spoken replies off unless re-enabled.

```bash
cd ~/vornik/deployments/podman
./vornik-update.sh --check     # your version and the newest tag (changes nothing)
git -C ~/vornik fetch --tags origin
git -C ~/vornik show <newest-tag>:docs/public/release-notes/index.md | less
```

Read the section of **every** release after the one you run, up to the
target (also at https://docs.vornik.io/release-notes/). From the updater
shipped in 2026.11.2, `--check` prints those boxes for you, read from the
target's notes; the first upgrade to 2026.11.2 still runs the older updater,
so read them yourself for that one. The first upgrade off 2026.12.0 or
2026.12.1 shows every box, because the updater of those releases did not
match the installed version; none of those boxes applies to an upgrade from
them.

**Check:** for each "Upgrade requirements" item, either it does not apply to
this install, or you have done it. Show your user the list and what you did
about each item, and get their go-ahead, before running the upgrade (ground
rule 1).

### D2. Upgrade

```bash
cd ~/vornik/deployments/podman
./vornik-update.sh --check                  # is a newer tag available? (changes nothing)
./vornik-update.sh                          # upgrade to the newest tag (asks to confirm)
./vornik-update.sh --ref origin/main        # or track the tip of main
./vornik-update.sh --yes --ack-upgrade-requirements=<target>
                                            # automation: --yes alone does not pass
                                            # the upgrade-requirements gate
```

When the target has upgrade requirements, the updater prints them and stops
until they are acknowledged: interactively by typing the target's name, with
`--yes` by `--ack-upgrade-requirements=<target>`. Pass the flag only after the
D1 check, with your user's go-ahead.

**Check:** the run ends with `Upgrade complete.` and prints `/readyz : ready`
plus the `DB migr : vN -> vM` bump.

```bash
curl -fsS http://localhost:8080/readyz      # ready again (poll ~30s)
vornikctl doctor
```

**If not:** the script prints ROLLBACK commands (restore the `*.prev` binaries
from `~/vornik-upgrade-backup-<UTC>/` and `git checkout` the prior commit) and
tails the journal. Full step-by-step + the optional daily "update available"
timer: `deployments/podman/UPDATING.md`.

**Ground rule 1 still applies:** the cutover restarts the service (interrupting
any running task); the script warns first unless you pass `--yes`.

---

# Part 2 — Changing the code

Operative rules for anyone — human or agent — changing this codebase. They are
stated here, in full, rather than linked, because every one of them has been
carried as a pointer that was re-injected into context, read, and not followed.
A rule behind a link is a rule the reader chooses; that choice is what this file
removes.

**Build, test, lint** (the commands; §2 says which runs are required before
claiming anything works):

```bash
make build             # go build (daemon + CLI)
make test              # unit + agent shell + script tests
make test-integration  # needs PostgreSQL with pgvector; the Postgres lane
make lint              # golangci-lint + the LLD contract checks + shellcheck
```

Start with `https://docs.vornik.io` and `https://docs.vornik.io` for how the
pieces fit; user-facing docs live in `docs/public/`.

## 1. Design before code

**Recall the subsystem's design before reading or editing its code, and again
when the subsystem changes.** The designs in `https://docs.vornik.io` are the
authoritative record; code confirms what a named file, flag or function still
is, because a design freezes facts at write time.

Then one of three things is true, and each has an obligation:

| the design | you |
|---|---|
| is silent on what you are about to do | add it |
| contradicts what shipped | correct it, dated, and mark the stale sections inline |
| does not exist for this surface | write one |

**An undesigned surface is designed before it is changed, in this order:**

1. **As-built first.** Write the low-level design of what the surface does
   TODAY, reverse-engineered from the code, its configuration and its
   observed behaviour (measured where it can be: run times, sizes, counts),
   not from memory or intent. Say what was measured and what was inferred.
2. **Review the as-built record** until GREEN. A wrong picture of the
   present makes every proposal built on it wrong.
3. **Then the change**, as a dated section of the same design: what moves,
   why, what it costs, and what it gives up. Review it until GREEN.
4. **Then TDD**: the failing test, the change, the test passing, the
   design amended with what actually shipped.

Never fold the as-built record and the proposal into one unreviewed draft,
and never let "it is only configuration" (a workflow, a Makefile, a script)
excuse a surface from this: those are where undesigned behaviour lives
longest.

**Touch a surface a design covers → amend that design in the same change.**
Never a second document about one surface: retrieval serves whichever chunk
ranks highest, and neither document says it is the incomplete one.

The failure this prevents is not hypothetical and not rare. It is skipped most
often on changes that look contained — "one line", "obviously right" — and those
are the ones where the design turns out to disagree.

*(In the public Community repository `https://docs.vornik.io` is not present;
the rule still holds for whatever design record that fork keeps.)*

## 2. Verify at CI scope, not at "it compiles"

Before claiming anything works:

```
go test ./...                 # the sqlite lane
make lint                     # golangci-lint + the LLD contract checks + shellcheck
make test                     # unit + agent shell + script tests
```

and, **for any change under `internal/persistence` or that touches SQL**, the
Postgres lane as well:

```
make test-integration         # -tags=integration; the pgvector lane
```

`go test ./...` is SQLite. A repository can diverge between the two drivers and
pass — that is how a JSONB byte-exactness difference reached CI, and how a
`LIKE` pattern silently matched nothing on one driver for weeks.

**Read the exit code directly.** Never through a pipe: `go test ./... | tail`
reports the exit status of `tail`.

## 3. A bug fix without a failing test is a guess

Write the test that fails before the fix and passes after it, and name the
incident in a comment. A fix whose test cannot distinguish the broken code from
the fixed code has not been demonstrated.

The same applies to a rare bug: make the interleaving deterministic (a seam, a
hook) rather than relying on a 1-in-600 stochastic reproduction as the gate.

**The test sits at the level where the bug was FOUND, or higher, never only
below it** (operator, 2026-10-14), because every level below already passed.
The levels, lowest first: `unit`; `integration` (real DB, git or HTTP
handler); `executor-e2e` (the real daemon loop); `e2e-lane` (a real
container); `production` (operator observation), which a test cannot reach,
so it is compared as `e2e-lane`. A `review` or audit find also names the
level where a user would observe it, and counts there. The fix's commit
message says `Found at: <level>` and `Regression test at: <level> <test>`,
plus `Lower because: <reason>` when the test sits lower; the local commit-msg
hook (after `make install-hooks`) refuses a `fix:` commit without them.
Canonical text: `https://docs.vornik.io` §4.7 to §4.9.

## 4. Say what is true

- A number with no scope reads as a guarantee — publish what it does NOT cover.
- A control that cannot distinguish "examined and clean" from "never examined"
  reports the first and means the second. **A denylist is that failure by
  construction** — it reports clean about every shape not on the list, so
  publish the DENOMINATOR: how many things were examined, not only how many
  were found. A back-merge guard matching one wording missed twenty-four
  back-merges of another while printing "none new" (2026-09-23).
- A documented behaviour nothing implements is worse than an absent one: it
  stops the next person looking.
- Report failures with their output. "Tests pass" after a partial run is a
  claim about a run that did not happen.

## 5. Before improvising, check what exists

This codebase is large and most surfaces have been solved once. Search for the
prior art before building the second one — a safety check with two
implementations has one that is wrong, and the wrong one is usually the newer.

The same holds for the operator-facing tooling: prefer the shipped skills and
`vornikctl` verbs over hand-rolled commands.

## 6. Work as a team lead, and finish what is in hand

- **Delegate first, never idle-wait.** Reviews, edge-case brainstorms,
  critiques, summaries and research go to Vornik (the companion workflows or
  your agent namespace's team) before you start your own part; keep one in
  flight and read results between steps. Verify what comes back.
- **Teams, not individuals.** A project is a domain, a workflow a capability,
  the swarm a team of roles with distinct jobs, tools and models.
- **Park side tasks.** An off-goal bug or task is filed, with evidence, as a
  GitHub issue (or with the backlog_deposit tool, which lands in the inbox
  that is swept into issues) or handed to a parallel agent or Vornik task;
  only production breakage or a blocker interrupts the goal. Keep an ordered
  in-flight list.
- **Write every operator idea down at once** (a GitHub issue, the
  backlog_deposit tool, or the design), so a compaction cannot lose it.
- **Assign the issue you work on; leave the ones assigned to someone else**
  (operator, 2026-11-27). Before starting, assign the issue to the account
  you work under (an agent working for the operator assigns the operator).
  An issue assigned to another person is theirs: do not pick it up or fold
  it into your change; comment or ask instead. Unassigned issues, and those
  assigned to your own account, are open to you, except an `operator-only`
  issue, which only the operator works. Canonical text:
  `https://docs.vornik.io` §9.7.
- **Clock the issue you work on** (operator, 2026-12-19):
  `tools/kit/scripts/issue-clock.sh start N` when you begin, `switch N` when
  you move, `stop` when idle; at close,
  `tools/kit/scripts/issue-datapoints.sh N --post`, which writes the numbers
  into the issue body. `tools/kit` is the Enterprise repository's shared
  engineering kit (a submodule; on a fresh clone run
  `git submodule update --init tools/kit` first); the Community repository
  does not have it. Canonical text:
  `https://docs.vornik.io` §12.
- **Every issue opens with what the customer gets** (operator,
  2026-12-19): `**For the customer:** <one plain sentence>`, the outcome, not
  the mechanism, with no code names, paths or jargon. Write it when you file
  an issue; add it when you touch one without it. Canonical text:
  `https://docs.vornik.io` §9.8.
- **Recall the design every time you touch one**, at minimum, not once per
  session.

## 7. Commit discipline

- `make lint` before every commit.
- Stage the exact paths you changed. Never `git add -A` or `git add .` — other
  work happens in this tree concurrently.
- Commit locally; do not push unless asked.
- The commit message explains WHY, and states what was verified.

## 8. Security-relevant code

If a change touches any of these, state the security impact in the commit
message, make sure a test covers the invariant you relied on, and re-review
the public security model (`docs/public/security-model.md`; it is anchored to
the main files below, so `make lint` asks for it):

- Authentication, admin class and project scoping:
  `internal/api/middleware.go`, `internal/api/admin_class_auth.go`
  (`OperatorSurfaceAccessFor`, `ErrorTextAccessFor`), `internal/api/routes.go`,
  `internal/httpx/realip/`
- Process starts: `internal/spawn/` (the only daemon-linked package that may
  start a process) and `internal/architecture/spawn_law_test.go`
- Sandbox one-shots: `internal/sandboxtool/` (hardening flags, limits,
  `ffmpeg_guard.go`)
- Agent containers and workspaces: `internal/runtime/manager.go`,
  `internal/runtime/pool.go`, `internal/executor/artifacts.go`,
  `internal/safepath/`
- Secrets and redaction: `internal/secrets/secrets.go`,
  `internal/egressscan/`, `internal/report/scrubbed_view.go` (`ScrubLines`),
  `internal/chatview/`
- Untrusted content: `internal/outputguard/`, `internal/untrusted/`,
  `internal/taintlineage/`, `internal/memory/gates.go`, `internal/memoryfirewall/`
- Outbound: `internal/netguard/`, `internal/mcp/client.go`,
  `internal/mcp/mutating_tools.go`, `internal/config/stdio_mcp_guard.go`
- Approvals: `internal/approval/` (`CanonicalSHA256`), `internal/approverdevice/`,
  `internal/brokeractions/worker.go`, `internal/agentadmin/`
- Data protection: `internal/datasubject/`, `internal/aidisclosure/`,
  `internal/retention/`

Rules every such change keeps:

- A new outbound HTTP client has an explicit timeout, reads through a size
  cap, and dials through `netguard` unless it is loopback by construction.
- A new process start goes through `internal/spawn`; the import law refuses
  anything else.
- A new podman invocation goes through `internal/sandboxtool` (one-shot) or
  the runtime manager (agent), never a hand-built argv.
- A new place that stores or forwards model or tool text passes a secrets
  checkpoint.
- `go test -race -short ./...` and `make vulncheck` (`govulncheck`, a
  required CI job) stay green.

## 9. Keep it simple

Prefer simple, straightforward code (KISS). A reader should be able to follow
it top to bottom without a map.

- **Abstract to remove repetition, not in anticipation of it.** When the same
  logic appears a second or third time, extract one plain helper (§5: one
  implementation of a check, not two). Do not build a framework, interface or
  option set for a caller that does not exist yet.
- **Choose the obvious construct.** A function over a type hierarchy, a loop
  over a generic pipeline, an explicit branch over a clever table, unless the
  simpler form is clearly worse.
- **Overengineering is a defect, the same as duplication.** A review that
  finds either says so.

## 10. Write for the reader

Write documents as fact- and data-focused narratives (the Amazon style):
lead with the answer, give numbers with their source and scope instead of
adjectives, say each thing once, and cut anything that does not change the
reader's understanding or action. Short sentences, plain words, active
voice. A shorter document that says something beats a long one nobody
finishes.

**A document you touch is rewritten to this style in the same change,
re-reviewed and re-ingested.** The whole document when it is a public page
or under about 300 lines; otherwise the sections you touched, plus an issue
(label `docs-style`) for the rest. The review checks that the rewrite kept
every fact. Canonical text: `https://docs.vornik.io` §11.

<!-- summary-reviewed-through: 2026.12.7 -->
