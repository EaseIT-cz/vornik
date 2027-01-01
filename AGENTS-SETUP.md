# AGENTS-SETUP.md — set up and update Vornik (for AI agents)

You are an AI agent (Claude Code, Codex, Gemini CLI, …) and your user asked you
to set up Vornik, connect it to an LLM, wire yourself in, or update an install.
Every step is a command plus a check. Run the command, verify the check, and
only then continue. If a check fails, stop and triage with the step's hints; do
not push on past a failed check.

The rules for changing Vornik's code are in `AGENTS.md`.

## Trust & safety (read first)

- Install and setup send none of your data to us. Secrets are written to
  `~/.config/vornik/secrets/` and never sent to a Vornik service.
- Anonymous telemetry is on by default: one report to `telemetry.vornik.io`
  per successful install or created project (Vornik version, OS, architecture,
  template). Tell your user before you install. To turn it off, put
  `VORNIK_TELEMETRY=off` in front of the installer's `bash`. Details:
  https://docs.vornik.io/reference/telemetry-and-privacy/
- Setup talks to your local daemon at `http://localhost:8080`. Its other outbound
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
| 200 with `"fresh_install":false` | stop: Vornik is already set up. Tell your user; to update it, follow Runbook D in `AGENTS-SETUP.md` at github.com/EaseIT-cz/vornik |
| anything else (401, 5xx) | stop and show your user the response |

### A1. Install the stack

One command builds the daemon + CLI (in an ephemeral container — no Go
toolchain needed), starts PostgreSQL + pgvector in a container, and runs the
daemon as a rootless `systemctl --user` service. It takes 5 to 15 minutes.
If your shell stops long commands, run it in the background and check it once
a minute, not more often.

**First, the system packages.** The installer needs `podman`, a compose
provider, `git` and `curl`, and installs what is missing with `sudo`. When
sudo needs a password (`sudo -n true` fails), you cannot type it. So check
first:

```bash
command -v podman git curl; podman compose version; sudo -n true
```

If something is missing and `sudo -n true` fails, ask your user to run one
command in their own terminal, and wait until they say it is done:

```bash
sudo apt-get update && sudo apt-get install -y podman podman-compose git curl   # Ubuntu, Debian
sudo dnf install -y podman podman-compose git curl                              # Fedora
```

Otherwise ask your user before you let the installer use sudo (rule 1). Then:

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
OpenAI-compatible endpoint and model ID. The API key must not pass through
your chat (rule 2), so ask your user to run this in their own terminal and
paste the key there. It stores the key where `shell-env.sh` reads it. Skip it
when the endpoint needs no key.

```bash
bash -c 'read -rsp "LLM API key: " K; umask 077; printf "VORNIK_CHAT_API_KEY=%s\n" "$K" > ~/.config/vornik/secrets/chat.env'
```

When they say it is done:

```bash
. ~/.config/vornik/shell-env.sh   # the install's config, operator key and the LLM key
SID=$(curl -fsS -H "X-API-Key: $VORNIK_API_KEY" -X POST http://localhost:8080/api/v1/setup/session \
  -H 'Content-Type: application/json' -d '{}' | sed -n 's/.*"id":"\([^"]*\)".*/\1/p')

# Validate first — this makes a live call to the provider:
printf '{"endpoint":"%s","api_key":"%s","model":"%s"}' "<ENDPOINT>" "${VORNIK_CHAT_API_KEY:-}" "<MODEL>" |
curl -fsS -H "X-API-Key: $VORNIK_API_KEY" -X POST "http://localhost:8080/api/v1/setup/session/$SID/validate" \
  -H 'Content-Type: application/json' --data @-
```

**Check:** the response has `"ping_ok":true`: a live call to the model worked.
`"model_known":false` alone is not a failure: some endpoints do not list every
model they serve. Fix endpoint/key/model until `ping_ok` is true — committing
a broken config wastes a restart.

```bash
. ~/.config/vornik/shell-env.sh   # the install's config and operator key
# Commit chat, then turn memory on with keyword search: it needs no
# embedding endpoint, and your agent's remember/recall (Runbook B) work at
# once. Add an embedding endpoint later from /ui/setup for semantic recall.
# SID is the session id from the block above; set it again if your shell
# did not keep it.
printf '{"endpoint":"%s","api_key":"%s","model":"%s"}' "<ENDPOINT>" "${VORNIK_CHAT_API_KEY:-}" "<MODEL>" |
curl -fsS -H "X-API-Key: $VORNIK_API_KEY" -X POST "http://localhost:8080/api/v1/setup/session/$SID/commit" \
  -H 'Content-Type: application/json' --data @-
curl -fsS -H "X-API-Key: $VORNIK_API_KEY" -X POST "http://localhost:8080/api/v1/setup/session/$SID/memory/commit" \
  -H 'Content-Type: application/json' -d '{"enabled":true,"keyword_only":true}'
```

This writes the key to `~/.config/vornik/secrets/chat.env` (the daemon
sources that directory itself on start) and patches
`~/.config/vornik/config.yaml`. Manual fallback: set `VORNIK_CHAT_API_KEY`,
`CHAT_ENDPOINT`, `CHAT_MODEL` in `~/.config/vornik/vornik.env`, and
`enabled: true` under `chat:` in `config.yaml`.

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
answer after `--- persisted ---` (`task get` does not show it). The install is
finished only now. Show your user the answer and the chat UI:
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

# Mint a key scoped to YOUR CLI: --client=claude-code, codex, cursor, opencode
# or your CLI's own name. For every client but Claude Code, also pass
# --repo-scope=<canonical git remote, e.g. github.com/ORG/REPO>: the key's
# default is then the scope of any memory call that names none (without it the
# note is stored unscoped).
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

### B3. Connect your client

First export the connection env in your shell profile:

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

**Cursor and opencode**: one command stores the key in a file only the user can
read and installs Vornik's plugin. Both refuse a key without a repo scope.

```bash
printf '%s\n' "$VORNIK_COMPANION_TOKEN" | \
  vornikctl companion connect cursor --key-stdin --url "$VORNIK_URL"   # or: connect opencode
vornikctl companion doctor --client cursor                             # or: --client opencode
```

**Check:** the doctor passes; reload the Cursor window. Full pages:
`docs/public/guides/cursor.md`, `docs/public/guides/opencode.md`.

**Any other CLI** (Gemini CLI, …): there is no native plugin, but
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
`recent_memory` yourself to catch up). On any **other CLI** connected in B3 the
tools are native too, under your CLI's prefix; without MCP, use the HTTP calls above.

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

<!-- summary-reviewed-through: 2027.1.0 -->
