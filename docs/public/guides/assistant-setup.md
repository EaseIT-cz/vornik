---
sources:
    - path: internal/cli/agent_connect.go
      sha256: 82cc1f6af6734b6f1eadb94e2532b8016976c2a2af8b29f8fa7756ff126668fe
    - path: internal/harnessconfig/harnessconfig.go
      sha256: 1885a2f2ef8d04dbb0ac01de58885583c79d5be3cca44e85d5f9ce89c9319a2d
    - path: internal/agentadmin/harness.go
      sha256: 769bbb380005cce2f52c94afeeedb369483a8ba2575c1d38298f4150c3f2fdc5
    - path: internal/agentadmin/admin_guidance.md
      sha256: 38c224d51edbcb552a4220e44cc46d22ed218fac9179faa820398659b98d2cf2
---
# Let your assistant set up Vornik

You can let an AI assistant (Hermes, Claude Desktop, Claude Code or Codex) build your automations for you through Vornik. For Hermes, start with [Set up Hermes with Vornik](hermes-setup.md): its default is the narrower broker setup, and this page is the opt-in. It can create projects and workflows, and connect your mail, bank, calendar or any other service that has an MCP server or a REST API. It then runs that work for you.

Vornik is the safety harness around it:

- **The assistant never sees a credential.** When a service needs a password, token or sign-in, the assistant asks Vornik for it. You enter the value, or sign in, **on your own phone**, and Vornik stores it where the assistant cannot read it.
- **A REST API whose sign-in expires works too.** Services such as Withings and Google's health APIs issue OAuth 2.0 tokens that expire within hours. You register an app with the provider and give the assistant its client id. The approval names every host involved: the API, the page where you sign in, and the host the app's client secret is sent to. You enter the client secret and then sign in, both on your phone. Vornik stores the token and renews it before it expires; the assistant never sees either.
- **A stored credential is checked, not assumed.** After you enter one, the assistant can ask Vornik to test that connection. Vornik makes one read-only request with the credential and tells the assistant only whether the service answered and accepted it, never what the service sent back.
- **At most 20 setup requests wait at a time.** If 20 approvals are already waiting on your phone, the assistant's next setup request is refused with a note saying how many wait and that you must answer them first. Answering (or letting them expire) frees room again.
- **Nothing that widens its reach happens without you.** Each of these is an approval request on your phone, worded plainly:
  - connecting a service;
  - every credential;
  - each new workflow, and each change to what a workflow returns or can reach;
  - a team member on a remote model, once per destination (the provider and its host): what that member works on is sent there;
  - a higher budget.
- **Models come from your operator's list.** A team member may use a model your operator listed for assistants (`agent_admin.models`); the assistant cannot pick any other. A model on this machine or your local network applies at once. Nothing else changes for a member given no model: it runs on the installation's default, which may itself be a remote provider. A local proxy that forwards to a remote provider counts as local, because Vornik sees only the proxy's address: whoever sets one up is responsible for what it forwards.
- **You can try a workflow before you approve it.** The approval page of a new or changed workflow offers **Preview once**. Vornik then runs the workflow one time on your data, and the page shows, above the Approve and Reject buttons, what it read, its steps, the answer your assistant would have received and the writes it would have asked you for.
  - Only you can start a preview, on your paired phone. Your assistant can suggest example inputs; it cannot start one and does not see its result.
  - Nothing is sent, filed or remembered. Vornik keeps one line that a preview ran, when and at what cost, and counts its model calls in the project's usage. The services it reads may log the requests.
  - A preview costs money: it stops at about USD 0.50 or after 10 minutes, and an assistant's namespace has at most 5 in any 24 hours. Your operator can change the amount and the number, or turn previews off (`agent_admin.previews_enabled`).
  - It uses only team members and connections you already approved. If something is missing, or the workflow takes a document, the page says why there is no preview.
  - A request has one preview. The result disappears when you decide, after 24 hours, or when Vornik restarts. A changed workflow is a new request with its own preview.
  - It is one sample, on inputs your assistant chose, and its text may be written to persuade you. Read the request itself before you approve.
- **Automations run on a schedule only if you approve it.** When the assistant gives a workflow a schedule (for example 08:00 on the 1st of every month), your phone shows the schedule in words, its timezone and the fixed inputs each run gets. Any change to them is a new approval. A schedule runs at most hourly. A run whose time passed while Vornik was down is skipped, not made up later.
- **Jobs can share a memory, and one job can start the next.** When the assistant asks for a project to share memory, your phone says so: projects that share memory read what the others stored. A project that reads private data (mail, calendar, files) should stay sealed. When the assistant gives a workflow a hand-over, your phone shows which workflow it starts and which files it passes on. The assistant's own memory stays separate from its projects.
- **Writes are proposals.** A workflow that would send, pay, book or change something proposes it, and you approve each one before it happens. If the workflow declares it (and you approved that declaration with the workflow), the approval page also offers to approve future writes to the same recipient for up to 7 days, at most 20 times (your operator can lower both). Those later writes are sent without being shown to you first. Your phone's Standing approvals page lists each one with every write it sent, and pauses or revokes it with one tap; once a day you get a count of what was sent.
- **It stays in its own namespace.** Everything it creates is prefixed with its namespace (for example `hermes--finance`), and it cannot touch anything else: not another assistant's setup, not your own projects, not Vornik's settings.
- **Keys and tokens do not leak out through it.** Arguments, API requests, proposed writes and returned results are scanned for credential-shaped values. A finding refuses the call.

- **Ready-made workflows come first.** Vornik ships tested recipes: an inbox digest, an agenda and a morning brief (mail and calendar together). The assistant installs one into a project as a single change, which you approve once; your phone then asks for each credential it needs. Until a credential is entered the workflow is installed but does not run. A recipe's answer names its source for each item, says when the data was read, and tells "nothing arrived" apart from "could not read".
- **A connector you install yourself.** A recipe your operator has vetted as a read-only connector, with its server fixed, appears on the **Connectors** page of your paired phone. You pick the assistant and project, name the account and enter its key; one approval installs it, stores the key, allows exactly the tools the page lists, and then checks the connection. Your assistant sees it in its setup and can run it. Vornik ships no vetted connector: your operator vets a recipe by copying the `connector.yaml.example` beside it in the deployed recipe catalogue to `connector.yaml` and naming the server they reviewed. A connector that signs in with a provider (OAuth) takes two approvals: the first installs it and sends you to the provider to sign in; back on the page you see which account you signed in to and approve its tools.

What it does receive is what you asked for. If you ask "summarise my spending", the summary of your spending reaches the assistant: that output was approved, by you, when the workflow was.

## Two accounts at one provider

Tell the assistant which account you want to use, for example work or personal.
Each account needs its own connection name, account label and credential name:
`mail-work` with the label `work` and `MAIL_TOKEN_WORK`, and `mail-personal`
with the label `personal` and `MAIL_TOKEN_PERSONAL`. Enter each credential only
on your phone. An assistant should ask which account you mean whenever that
is unclear.

The account is selected when the workflow is set up. Check the account named
on your phone before approving a connection, workflow or write. A standing
approval to send from your work account does not approve writes from your
personal account. Where the provider supplies an identity, the phone shows
that bounded identity; a label supplied by the assistant is explicitly
unverified and does not establish who owns a credential.

After changing a connection or credential, ask for a fresh read. The assistant
must omit `max_age_seconds` on that first call. Distinct configured account
labels keep their recent results separate, but replacing a credential under
the same label does not automatically invalidate an earlier result accepted
for reuse.

## Before you start

1. **Pair your phone** once, from the machine that runs Vornik:

   ```
   vornikctl pair-device
   ```

   Open the printed address on your phone and enter the code. Pairing needs HTTPS: the approval pages refuse plain http to any address except this machine's own (`localhost`), so serve Vornik over HTTPS (or behind a TLS proxy listed in `server.real_ip.trusted_proxies`), or pair on this machine through `localhost`. The phone is now what approves everything the assistant asks for. Without a paired phone, no assistant can be connected.

   **Do this yourself, never through the assistant.** The first phone is paired by the code alone, so an assistant that runs this command, or sees its output, could pair itself as the approver of its own requests.

   **If the phone later shows the pairing page instead of your approvals,** the page says why:

   - **The answer to its last approval did not reach it.** For example, you switched apps or lost the connection mid-tap. Run `vornikctl pair-device` again and enter the new code on that phone. It restores the same device; nothing needs revoking.
   - **Another browser used its sign-in.** A code alone does not restore it: a device you already use must approve it again. If you did not expect this, revoke the device first (`vornikctl devices revoke`).

   Vornik renews the phone's sign-in on every approval, so a copied sign-in stops working at your next approval. Every restore, and a browser that keeps using the phone's sign-in, raises an alert on your notification channel.

   **To hear of requests on the phone itself,** open **Notifications** (`/ui/approve/push`) on it and choose **Turn on**. Every alert that goes to your notification channel then also reaches the phone as a browser notification. It says what happened, not what is asked. It needs Vornik served over HTTPS. On iPhone and iPad, notifications work only from the Home Screen (iOS 16.4 or later):

   1. Add the approvals page to the Home Screen.
   2. Open it from there.
   3. Pair it as a new device: run `vornikctl pair-device`, then approve it from the phone you already paired.
   4. Turn notifications on inside that app.

2. Make sure your `vornikctl` can reach Vornik with the operator's admin key, as for any other admin command (`VORNIK_API_KEY`, or `vornikctl auth login`).

Agent administration is on by default (`agent_admin.enabled`). On its own that opens nothing: an assistant can use it only with an agent key, which only you can mint, and only once a phone is paired.

It also needs the agent templates that `make install-config-assets` installs. If connect says Vornik does not offer agent administration, check `agent_admin.enabled` and run `make install-config-assets`; Vornik picks the templates up without a restart.

## Connect the assistant

Run this as the OS user the assistant runs as:

```
vornikctl agent connect hermes          # or: claude-desktop, claude-code, codex
```

Connect does five things:

1. It checks that Vornik offers agent administration and that a phone is paired.
2. It mints a key for the assistant's namespace. The default namespace is the assistant's name without dashes (`hermes`, `claudedesktop`, `claudecode`, `codex`); choose another with `--namespace`.
3. It stores the key in `~/.config/vornik/agents/<namespace>.key`. The file is readable by you only, and **no assistant config file ever contains the key**.
4. It adds one MCP server entry, `vornik-<namespace>`, to the assistant's own config. The entry runs `vornikctl agent mcp-bridge` with Vornik's address, which relays the assistant's requests to Vornik using the key file. Connect keeps everything else in that file, comments included.
5. It prints what it did and what to do next.

For an assistant not in that list, use `vornikctl agent connect generic --print` (optionally `--client <name>` to record which assistant it is). It mints and stores the key the same way but edits no file: it prints the MCP entry as JSON for you to paste into your assistant's MCP configuration (the `vornik-<namespace>` entry that runs the bridge, and a streamable-HTTP form for an assistant that cannot run a command). The key is never printed. Vornik treats an assistant it has no adapter for as one that can run shell commands, so the shared-user check below applies.

| Assistant | Config file connect edits |
|---|---|
| Hermes | `$HERMES_HOME/config.yaml` (default `~/.hermes/config.yaml`) |
| Claude Desktop | `~/.config/Claude/claude_desktop_config.json` (Linux), `~/Library/Application Support/Claude/claude_desktop_config.json` (macOS) |
| Claude Code | `~/.claude.json` |
| Codex | `$CODEX_HOME/config.toml` (default `~/.codex/config.toml`) |

Then **restart the assistant** and ask it what it can do with Vornik. It starts by reading `describe_installation`, which tells it the rules above and what you have already set up. For Claude Code and Codex, update the `vornik-companion` plugin first. Its `vornik-admin` skill carries the same guidance, and Vornik also sends that guidance over the connection itself.

An assistant reads Vornik's list of tools when its session starts. After you upgrade Vornik, or change the models offered to assistants, a session that was already open can still hold the old list and refuse an option Vornik now accepts. The connection tells the assistant when the list changes, and an assistant that supports this reads it again by itself. If yours does not, it asks you to reconnect: restart the assistant, or reconnect Vornik in its MCP settings.

`--dry-run` checks everything and prints what would be done, without changing anything.

If connect refuses because it cannot handle a config file (malformed JSON, or a Codex entry written in an unusual form), it says which file and changes nothing. Fix the file, or remove the old entry by hand, and run it again.

## Assistants that can run shell commands

Claude Code and Codex can run commands as your OS user. If Vornik also runs as **your** user, the assistant's shell could read Vornik's files directly (its secrets, its database and the assistant's own key), and no Vornik control can stop that.

So for these two assistants, connect tries to open Vornik's secret-store key as you:

- **Not readable:** Vornik runs as another OS user, and connect proceeds. This checks one file. It is good evidence of a separate user, but not a test of every file.
- **Readable** (including a fresh install where Vornik runs as your own OS user and has not yet created its store key): connect refuses. Run Vornik as a separate OS user (recommended), or pass `--accept-shared-user` to accept the risk knowingly.
- **Cannot be checked** (Vornik is on another machine, in a container, or the key you use is not an admin key; or Vornik runs as a separate user on a fresh install that has not stored a credential yet, so its store key does not exist): connect refuses unless you pass `--accept-shared-user`. In the fresh-install case, store any credential first and run connect again, or pass the flag knowingly.

Connect prints which guarantees hold in your case. With a shared OS user, the very first phone pairing is also not protected. Every pairing raises an alert, so a pairing you did not make is detectable, but not prevented.

Hermes and Claude Desktop reach Vornik only through the MCP connection, so this check does not apply to them.

## Vornik on another machine

The assistant can run on your laptop while Vornik runs on a server.

- Connect **on the laptop**, as the user the assistant runs as.
- Pass Vornik's HTTPS address with `--url`. Connect refuses plain HTTP to another machine. A tunnel or a reverse proxy with a certificate both work.
- `connect` needs the operator's admin key for this one command. Put it in that command's environment only, from a terminal the assistant does not control, and read it so it is not on a command line or in your shell history:

  ```
  read -rs VORNIK_API_KEY && export VORNIK_API_KEY     # paste the admin key
  vornikctl agent connect claude-code --url https://vornik.example --dry-run
  vornikctl agent connect claude-code --url https://vornik.example
  unset VORNIK_API_KEY
  ```

  Or keep it out of the environment too: `read -rs K`, then
  `printf '%s\n' "$K" | vornikctl agent connect claude-code --url https://vornik.example --api-key-stdin`
  (a terminal on standard input is refused, since a typed key would be shown).

- **Which name to use for Claude.**
  - `claude-code` for Claude Code, including routines created in the Claude desktop app's **Code** tab.
  - `claude-desktop` for Claude Desktop chats, and Cowork tasks that run on your computer.
- **On a Mac,** download `vornikctl` for your Mac (`darwin-arm64` on Apple silicon, `darwin-amd64` on Intel) from the release, and check it against `checksums.txt`. It is not signed, so clear macOS's download quarantine before running it: `xattr -d com.apple.quarantine vornikctl`.
- **The shell check.** For Claude Code and Codex, connect cannot see from the laptop whether the assistant can read Vornik's files, so it refuses until you pass `--accept-shared-user`. Pass it only when the assistant has **no shell or SSH access to the Vornik server** as the user Vornik runs as. With that access, the assistant could read Vornik's secrets and database directly, and nothing Vornik does can prevent that. Remove that access, or limit it to an OS user with no access to Vornik's files, first.

## Assistants that run as a service

If the assistant runs as its own service user (for example a Hermes gateway under systemd), run `vornikctl agent connect` **as that user**, so the key file and the config entry belong to it. The bridge refuses a key file owned by anyone else and says so.

That user needs a `vornikctl` it can execute at a path that stays put, because connect records the path into the assistant's config, and the admin key for the one connect command, since your own sign-in lives in your home. [Set up Hermes with Vornik](hermes-setup.md#admin-setup-opt-in) shows both for Hermes; the same steps apply to any assistant under its own user.

## Answer Hermes's own approvals on your phone

Hermes has its own safety rules: when it wants to run a command they flag (a recursive delete, a force-push, a write outside its workspace), it asks you in its terminal or chat, and an unattended Hermes waits and then refuses. With Hermes connected and the plugin installed (version 0.7.0 or later), the phone you paired for Vornik can answer those questions too:

```
hermes vornik approvals on
```

This sets `security.approval.transport: vornik` in Hermes's config. From then on, each flagged command appears on your phone with Hermes's own description and the command (secrets masked), and you choose **Allow once**, **Allow for this session** (when Hermes offers it) or **Deny**. "Always allow" stays in Hermes's terminal: a permanent change to Hermes's safety rules is not something to approve in a few seconds on a phone. `hermes vornik approvals off` returns the questions to Hermes's own prompt; `hermes vornik status` shows whether the transport is on and which namespace answers.

What this does and does not promise:

- Hermes still decides and enforces. Vornik shows Hermes's text, records which phone answered and when, and hands the answer back. A modified Hermes, or one with the transport switched off, ignores the phone.
- Only a paired phone can answer. The assistant's own key cannot, and neither can an operator key or a console session.
- While it is on, an answer needs Vornik. If Vornik is down or unreachable, Hermes refuses every flagged command, unless you also set `security.approval.transport_fallback: builtin` in Hermes's config, in which case Hermes asks in its own prompt instead.
- The phone answers questions Hermes asks while you, or a chat gateway, are present: an interactive terminal session, a gateway chat, or an API session whose client can answer. Unattended runs never reach the phone. Cron jobs, single-query runs (`hermes chat -q`) and sessions on unattended platforms (webhook, or `api_server` with no client that can answer) never ask anyone: they follow Hermes's own `approvals.cron_mode`, `approvals.single_query_mode` and `approvals.unattended_mode` settings, each `deny` by default. `hermes -z` asks nobody either: it runs in Hermes's YOLO mode. This is the limit as of Vornik 2026.10.6, checked against Hermes's source on 2026-10-13; lifting it needs a change in Hermes itself.
- At most 3 questions wait at once per assistant, and 30 an hour; beyond that Hermes is told no.

## See what an assistant has set up

The console's **Assistants** page (`/ui/admin/agents`) lists each connected assistant: its namespace, its key and when it was last used, its projects, and the requests waiting on your phone. Open one to see its projects, workflows (with their schedules and next run) and connections with their approval status, and its credentials by name and status. Credential values are never shown.

## Disconnect

```
vornikctl agent disconnect <namespace>
```

This revokes the assistant's key, removes the `vornik-<namespace>` entry from its config, and deletes the key file. Its projects, workflows and approvals stay, so connecting again picks up where it left off. After a disconnect, the assistant's next call to Vornik fails, and the message tells it to connect again.
