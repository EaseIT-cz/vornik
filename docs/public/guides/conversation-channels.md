---
sources:
    - path: docs/operator/conversation-channels.md
      sha256: 9a802c09dc20db1279512ce7f3373b45c6512373f45a9ec0fede4eeafb78fa61
---
# Conversation Channels

Conversation channels let people reach vornik from the tools they already use.
Connect a channel and inbound messages turn into tasks or chat turns, while
vornik's replies flow back out the same way they came in. vornik ships three
per-project channels: **GitHub**, **Slack** and **email**. Two things are set once
for the whole installation: the **Telegram** bot, which you connect from the
Integrations Hub (see [Telegram](../integrations/telegram.md)), and **voice
messages** (experimental), which work on Telegram and Slack.

You configure GitHub, Slack and email per project, in that project's YAML file. Which
changes a `config reload` picks up depends on the setting:

- **Slack inbound allowlists apply live.** Editing `channel_allowlist`,
  `sender_allowlist` or `allow_unlisted_senders` and reloading takes effect on
  the running bot — including removing a sender, which is refused from the next
  message. Removing a project's Slack block, removing the project or changing
  its `team_id` stops the running bot answering anyone at once; the change
  itself takes effect at the next restart.
- **Everything else about a channel needs a restart.** Adding a new channel,
  changing its workspace (`team_id`) or its secrets, and all email / GitHub App
  settings are read once when vornik starts. When a reload sees such a change,
  it says so in its result — the setting is named as requiring a restart —
  instead of reporting plain success.

## Things every channel has in common

- **A channel with a fault is off; everything else runs.** When a secret is missing or
  a value is wrong, vornik starts without that project's channel. `vornikctl doctor`
  names the project and the setting (check `project_channels`). Correct it and restart.
- **Secrets never live in YAML.** Tokens, passwords, and signing secrets are
  supplied through environment variables. The YAML only names the environment
  variable to read (for example `bot_token_env`), so your config files stay
  safe to commit.
- **Allowlists are your front door — and an empty one does not mean what you
  think.** The default differs per channel: **Slack** denies everything when an
  allowlist is empty (set `allow_unlisted_senders: true` to opt into open
  behaviour deliberately); **GitHub** denies every repository until
  `repo_allowlist` names one; **email** accepts every sender until its
  `sender_allowlist` is filled in. Check the channel's section below before you
  rely on either default.
- **Routing is automatic.** A single channel connection can serve several
  projects when the upstream service gives a stable identifier (a GitHub
  installation, a Slack workspace, an email login). vornik routes each inbound
  message to the right project for you.

!!! tip
    Start every channel with an allowlist locked down to just the people and
    places you expect. Loosen it once you have confirmed the flow works.

---

## GitHub

The GitHub channel lets vornik respond to issues and pull requests in the
repositories you choose. It can:

- Open a task when an issue gets a label you have nominated.
- Open a review task when a pull request is opened, reopened, marked ready for
  review, or pushed to.
- Reply when someone mentions `@vornik` on an issue or pull request.

### Setup

1. Create a GitHub App in your organization's settings.
2. Point the App's webhook URL at your vornik host's GitHub webhook endpoint
   (`/api/v1/github-app/webhook`).
3. Generate a webhook secret, download the App's private key, and note the App
   ID and installation ID.
4. Subscribe the App to issue, issue-comment, pull-request, and
   pull-request-review-comment events.
5. Grant the installation read and write access to issues and pull requests on
   every repository you want vornik to handle.

### Configuration

```yaml
github_app:
  app_id: 1234567
  private_key_path: /path/to/github-app.pem
  installation_id: 89012345
  webhook_secret_env: VORNIK_GITHUB_APP_WEBHOOK_SECRET
  repo_allowlist:
    - "your-org/your-repo"
  task_labels:        # labels that create a task (the label name becomes the task type)
    - "vornik"
    - "research"
  pr_review_labels:   # leave empty to review every opened PR
    - "needs-review"
  sender_allowlist:   # GitHub login names allowed to trigger vornik
    - "your-github-login"
```

Supply the webhook secret in the environment before starting vornik:

```bash
export VORNIK_GITHUB_APP_WEBHOOK_SECRET="your-webhook-secret"
```

A webhook secret and a non-empty `repo_allowlist` are the minimum for vornik to
*receive* events. To let it *reply*, also set `app_id`, `private_key_path`, and
`installation_id`.

### Good to know

- Label matching is **case-sensitive** — GitHub keeps your label's exact
  casing, so `Vornik` and `vornik` are different.
- An empty `pr_review_labels` means *every* pull request creates a review
  task. List specific labels to require at least one of them.
- An empty `sender_allowlist` lets **every** GitHub login that can comment on the
  repository talk to vornik. Fill it in for a public repository.
- `sender_allowlist` matches GitHub usernames, including bots. If you want a bot
  to be able to trigger vornik, add it explicitly.
- If you are testing by re-sending a webhook, change the delivery so it looks
  new — vornik deduplicates redelivered events so it never double-comments.

---

## Slack

The Slack channel lets vornik answer in direct messages, when it is
`@`-mentioned in a channel, or when it is mentioned in a public channel it has
been allowed into.

### Setup

1. Create a Slack App at <https://api.slack.com/apps>.
2. Enable the **Events API** and set the request URL to your vornik host's Slack
   webhook endpoint (`/api/v1/slack/webhook`). vornik answers Slack's
   verification challenge automatically the first time.
3. Subscribe the bot to the `app_mention`, `message.im`, `message.channels` and
   `file_shared` events. Without `file_shared`, photos and voice messages never
   reach vornik. For private channels add `message.groups`, with the
   `groups:history` scope.
4. Under **OAuth & Permissions**, add the `app_mentions:read`, `chat:write`,
   `im:history`, `im:read`, `channels:history`, `files:read`, `files:write`,
   and `commands` scopes. `files:read` lets vornik consume inbound attachments;
   `files:write` lets it return reports and other task artifacts to Slack.
5. Under **Slash Commands**, create `/vornik` and set its request URL to the
   same `/api/v1/slack/webhook` endpoint. Use `/vornik <prompt>` to start or
   continue the per-user channel session.
6. Install (or reinstall) the App to your workspace and capture the signing secret and the bot
   token (it starts with `xoxb-`).

### Configuration

```yaml
slack:
  team_id: "T01234567"
  signing_secret_env: VORNIK_SLACK_SIGNING_SECRET
  bot_token_env: VORNIK_SLACK_BOT_TOKEN
  channel_allowlist:
    - "C0ABCDEF12"
  sender_allowlist:
    - "U0AAAAAAA"
  # Optional. The command this deployment answers; defaults to /vornik. Set it
  # when the bot is branded differently, and match the app's own manifest.
  slash_command: "/vornik"
  # Optional. A turn can take a minute, and Slack gives bots no typing
  # indicator, so vornik posts a short "working on it" placeholder and replaces
  # it with the answer. Set false to keep the channel silent until the reply.
  progress_signal: true
  # Optional. How long a turn may run before that placeholder appears.
  progress_signal_gap: "2s"
```

Supply the secrets in the environment before starting vornik:

```bash
export VORNIK_SLACK_SIGNING_SECRET="your-signing-secret"
export VORNIK_SLACK_BOT_TOKEN="xoxb-..."
```

A signing secret and `team_id` are the minimum to receive events; the bot token
is what lets vornik reply.

### Good to know

- An empty `channel_allowlist` or `sender_allowlist` **denies** everything
  (direct messages excepted from `channel_allowlist` — see below). A
  Slack bot is addressable by every member of the workspace it is installed in,
  so an unconfigured allowlist would otherwise mean the whole workspace could
  drive the project — spending its budget and reaching its tools — with nothing
  in the config saying so. List the channels and senders you intend, or set
  `allow_unlisted_senders: true` to opt into the open behaviour deliberately
  (dev only).
- **A person with a linked Vornik account needs no entry in `sender_allowlist`**
  when the account has access to the app's project. An account with access to other projects
  only is refused, with a sentence that says so in a direct message and for a
  slash command. An entry in the list admits them as well, unless
  `identity.channel_compat` is `strict` (see [accounts](../features/identity.md#migrating-from-allowlists)).
- Slack rejects requests whose timestamps are more than five minutes off, a
  standard replay defense. If valid messages get rejected, check that your
  server's clock is in sync.
- Slack limits how fast a bot can post (roughly one message per second per
  channel). vornik respects this automatically and waits when Slack asks it to.
- Slack sends an event again when vornik did not take it: at once, after one
  minute and after five. So a message sent while vornik restarts is answered a
  little later. When Slack only waited too long for the answer, vornik drops the
  repeat, because it may be working on the message already. For outages of more
  than about six minutes, turn on **Delayed Events** in the Slack app's event
  subscriptions: Slack then goes on for 24 hours.
- `/vornik` is the Slack command entry point. Telegram-specific commands such
  as `/tasks` are not separately registered in Slack; ask for those operations
  through `/vornik`, for example `/vornik show my running tasks`.
- Slash commands use a per-user, per-channel session separate from ordinary
  message threads. Their delayed answers post at channel level because a slash
  invocation has no Slack message timestamp to reply under.
- **Direct messages are never gated by `channel_allowlist`**, whether it lists
  channels or is left empty. A DM's channel id is created by Slack the first time
  each person writes to the bot, so it cannot be listed in advance.
  `sender_allowlist` is the control for DMs — so a DM-only bot lists its senders
  and leaves `channel_allowlist` empty, which denies every real channel while
  direct messages keep working. This covers one-to-one DMs only: a **group DM**
  is not a DM for this purpose, and vornik does not support group DMs at all —
  the bot is not subscribed to group-DM history, and a group-DM message is
  dropped as an unhandled conversation type. Adding the bot to a group DM
  produces silence, not an answer.
- **In a thread, you only tag the bot once.** Replies inside a thread vornik is
  already part of continue the conversation without a mention. A new top-level
  message in a channel still needs an @-mention, which is what keeps the bot out
  of conversations between colleagues.
- **A thread is a reply to its first message.** Under a task's question, what the
  person who started the task types is the answer; quote nothing in it. Under
  any other message about a task, vornik knows which task you mean. Under
  anybody else's message, vornik reads that message when you first bring it into
  the thread. When a task asks its question *inside* a running thread, use the
  buttons or type exactly one of the options; other words are part of the talk.
- Images posted to Slack are read: they go to the model directly when it can see
  images, and to the vision role when it cannot. Voice memos are transcribed when
  voice is configured. In a channel, a voice memo is fetched and transcribed only
  when its message mentions vornik, or when it is in a thread vornik is part of
  (since 2027.1.0).
- Reports and other operator-facing task outputs can be uploaded back into the
  originating Slack thread. This requires the `files:write` OAuth scope; after
  adding it to an existing app, reinstall the app to the workspace.
- Opening the app's **Home** tab shows what this deployment serves and how to
  reach it. Subscribe to the `app_home_opened` bot event to enable it; no extra
  OAuth scope is needed.
- **You can see what a turn is doing.** While vornik works, the "working on it"
  message is rewritten in place to name the current step — searching memory,
  scheduling the job, calling an external service. It is replaced by the answer
  when the turn finishes, and it never becomes part of the conversation.
- **A job scheduled from chat reports back.** When a task vornik created for you
  finishes, it posts the outcome and a link into the same conversation, whether
  or not it succeeded. That works across a daemon restart: the link between the
  task and your conversation is stored in the database, not in memory.

### Reporting a problem with vornik

Ask the bot to report a bug ("something is broken, please file a report") on any
channel and it prepares an anonymised report: hostnames, internal URLs, file
paths, IP addresses, email addresses and anything resembling a credential are
replaced automatically.

It gives you back a **link**, and does not submit anything itself. The report
would go to a public repository, and automatic redaction cannot know whether
your own description mentions a customer or a system you would rather not name —
so you read it on GitHub and press submit yourself. The same rule applies to
`vornikctl report` on the host.

The report names the version and build that run. Beside it you get a link that
searches for similar public reports; its words come from your description.

Ask for a feature in the same way ("I wish vornik could …"). To send a fix, ask how:
the bot gives you the contribution guide and the page that opens a pull request.
The bot may offer a report by itself when a failure looks like vornik's own
fault. All links go to the public repository, on every edition.

---

## Email

The email channel reads inbound mail over IMAP and replies over SMTP, so anyone
can interact with vornik just by sending it a message. It handles multipart and
HTML mail, decodes international character sets, and saves attachments as task
artifacts.

### Setup

Bring your own IMAP and SMTP service. The channel works with common providers.
For Gmail, for example:

1. Turn on two-factor authentication for the account.
2. Create an App Password and use it for both IMAP and SMTP.
3. Use `imap.gmail.com:993` (TLS) and `smtp.gmail.com:587` (STARTTLS).
4. If you want vornik to read from a folder other than `INBOX`, create it first
   and set `imap_mailbox`.

### Configuration

```yaml
email:
  imap_host: imap.gmail.com
  imap_port: 993
  imap_username: assistant@example.com
  imap_password_env: VORNIK_ASSISTANT_IMAP_PASSWORD
  imap_mailbox: "INBOX"
  smtp_host: smtp.gmail.com
  smtp_port: 587
  smtp_username: assistant@example.com
  smtp_password_env: VORNIK_ASSISTANT_SMTP_PASSWORD
  from_address: "Assistant <assistant@example.com>"
  sender_allowlist:
    - "you@example.com"
    - "example.com"            # bare domains are allowed too
  poll_interval: "60s"
  attachment_size_cap_bytes: 26214400   # 25 MiB
  attachment_store_dir: /path/to/email-attachments
```

Supply the credentials in the environment before starting vornik:

```bash
export VORNIK_ASSISTANT_IMAP_PASSWORD="your-imap-password"
export VORNIK_ASSISTANT_SMTP_PASSWORD="your-smtp-password"
```

The IMAP host, username, and password are the minimum to receive mail. Add the
SMTP block and `from_address` to let vornik reply; an inbound-only setup is
valid if you only want it to act on incoming mail.

### Good to know

- `sender_allowlist` accepts full addresses (`alice@example.com`) and bare
  domains (`example.com`). An empty allowlist accepts everyone — tighten it in
  production.
- In a thread with several people, each answer goes to the person who wrote the message.
  Somebody new joins the thread's conversation when an earlier message in it had them in
  To or Cc. Anybody else who answers in the thread gets an answer too, in a
  conversation of their own that does not contain what the others wrote. After a restart
  Vornik knows the people who wrote in the thread, not those who were only in Cc.
- Set `attachment_size_cap_bytes` to a sensible limit. Leaving it unset means
  *unlimited*, so a single huge attachment could land in your artifact store.
  Matching your mail provider's per-message cap (Gmail's is 25 MiB) is a good
  default.
- Attachments are stored under `attachment_store_dir`. When it is empty, they go
  to a folder for the project under vornik's own artifact storage.
- The channel polls on `poll_interval` (60 seconds by default). Very short
  intervals are accepted but discouraged.
- When the mail server cannot be reached, the channel tries again at each poll.
  If the server refuses the password at the start, the channel stays off:
  correct the password and restart vornik.
- Optional inbound authentication checking (`verify_inbound_auth`) relies on
  your mail server stamping SPF/DKIM results. If you turn it on, start with the
  `relaxed` policy and confirm legitimate mail passes before moving to
  `strict`. `strict` needs `trusted_auth_servers` naming the terminating relay
  (its authserv-id): without it, every `Authentication-Results` header counts,
  including one the sender added, so a forged `dkim=pass` satisfies `strict`.
  Vornik warns at start and in `vornikctl doctor` when `strict` has no
  `trusted_auth_servers`; it still runs.
  `strict` admits a message only with a pass for the domain of its From address:
  a DMARC pass, or an SPF or DKIM pass for the same organisation
  (`mail.example.com` counts for `example.com`). Mail from a mailing list that
  keeps the author's address but changes the text is refused. A result
  that a sender wrote under your relay's name does not count below the relay's
  own result for the same check. Your relay should still remove such results
  from incoming mail: for a check it does not report itself, Vornik cannot tell
  them apart. If several relays of yours check the mail, name only the one
  that receives it from outside.

---

## Voice messages

!!! warning "Experimental"
    Voice messages are an **experimental** feature. The transcription/synthesis
    pipeline and its configuration may change between releases, and quality
    depends on your chosen STT/TTS models. Use it for evaluation rather than
    production-critical conversations for now.

The voice channel adds spoken conversation to Telegram and Slack. When someone
sends a voice message, vornik transcribes it, treats the transcript as a normal
message, and — if the conversation started in voice — speaks its reply back.

A conversation's "voice mode" is sticky: once someone speaks, vornik keeps
replying with audio until the next message comes in as text.

The current release uses local, open-weight speech engines:

- **Speech-to-text:** [whisper.cpp](https://github.com/ggerganov/whisper.cpp)
  (`whisper-cli`) with a Whisper ggml model file.
- **Text-to-speech:** [Piper](https://github.com/rhasspy/piper) with a Piper
  voice.
- **Audio conversion:** `ffmpeg`, with Opus for Telegram and AAC for Slack.

Since 2026.9.7 the programs ship **in the agent image** and every voice note is
processed there, in a one-shot container with no network and a memory, CPU and
time limit (`sandbox_tools.limits.voice_stt` / `voice_tts`, see
[Artifacts and delivery](artifacts-and-delivery.md)). Nothing is installed on,
or run on, the daemon host. You download only the **model files**; vornik
mounts each model's directory read-only into the container.

### Configuration

Put this block in the daemon's `config.yaml`. In a project file it has no effect
today.

```yaml
voice:
  stt:
    provider: "whisper-local"
    model: "/path/to/ggml-base.en.bin"
    language_hint: "en"        # leave empty for English
  tts:
    provider: "piper"
    voice: "/path/to/en_US-amy-medium.onnx"
    speed: 1.0
    max_text_runes: 1500
```

You can configure `stt` alone: vornik transcribes incoming audio and replies with
text. `tts` alone does nothing: vornik speaks only in answer to a voice message
that it could transcribe.

### Voice replies are off by default (AI Act Art 50(2))

Since 2026.11.1 vornik answers a voice message **in text** unless you opt in,
even when `tts` is configured. The EU AI Act asks that synthetic audio be
marked as AI-generated in a machine-readable way. Today vornik's voice replies
carry metadata and a server-side record only, without an audio watermark. So
sending them is a choice you make knowingly:

```yaml
voice:
  synthetic_replies: true          # answer voice messages with speech
  synthetic_replies_ack: true      # I accept: metadata and ledger only, no audio watermark yet
  synthetic_replies_ack_basis: "Who accepted this and why, e.g. internal team use only"
```

All three are needed. If `synthetic_replies` is set without the other two, it
is ignored (replies stay text) and the daemon logs what is missing. When it is
on, the acceptance is recorded in the admin audit at startup, and
`vornikctl doctor` shows it on every run (`synthetic_voice_replies`).
Transcription of incoming voice messages is not affected.

### Good to know

- `max_text_runes` caps how much text gets spoken (1500 is about 90 seconds). A
  longer reply, or one whose audio passes the channel's limit (60 seconds on
  Telegram, 5 minutes on Slack), is sent as text instead.
- Speech is recognised in one language, the one in `language_hint`; empty means
  English. There is no automatic detection for voice messages.
- `binary_path` and `ffmpeg_path` are **ignored since 2026.9.7**: the programs
  come from the agent image. The daemon logs a warning while they are still set;
  remove them. An agent image older than the release lacks the tools, and voice
  then reports "not available in the agent image" — there is no fallback to a
  program on the host.
- Run `vornikctl doctor`: its `sandbox_tools` check transcribes a one-second
  clip with your Whisper model, synthesises a phrase with your Piper voice, and
  round-trips Opus and AAC through `ffmpeg`, all in the sandbox, so a wrong or
  missing model shows up there rather than at the first voice note.
- Use the smallest Whisper model that is accurate enough for you. On a machine
  without a GPU, larger models can take many seconds to transcribe a clip.
- For Piper, point `voice` at the `.onnx` file; its matching `.onnx.json`
  must sit beside it (the whole directory is mounted).
- `voice.stt.model` also serves **audio document extraction** unless
  `extractors.audio.model_path` names a different model.

---

## A note on history and replies

Conversation history belongs to the conversation, not to the channel, so vornik
remembers context across messages even if a channel reconnects. vornik sends one
complete reply per turn rather than streaming it word by word (live typing
indicators are specific to the Telegram and web chat experiences).

When you reply to a message in Telegram, vornik sees the message you replied to,
or the part of it you marked. A reply to a task's question answers it. Reply to
the notice that a task finished or failed to talk about the result: vornik knows
which task you mean, and nothing runs again by itself. To run it again, use
`/retry` with the task's id, or ask vornik, which asks you to confirm.

### Changing work that is already running

Say what should be different ("also check Vienna", "only direct flights"). vornik
passes your message to the task word for word, and the next step that uses a model follows
it. A step that is already running does not see it, and vornik tells you which
step will. When the last step is already running, vornik asks whether to let it
finish and then run the task again with your change. It starts no second run by
itself, and it cancels a task only when you ask for that.

- Only what you type in the chat counts: in Telegram, Slack or the web chat. A
  forwarded message, a voice message, a caption, an e-mail or a GitHub comment is
  not passed on.
- Your whole message goes to the task, so send the change as a message of its own.
- A message that looks like it holds a password or key is refused, and so is one
  over 4,096 bytes.
- One step reads the change, not every step after it.

For tuning the model behavior and safety controls that sit behind every reply,
see [Workflows and LLM controls](workflows-and-llm-controls.md).
