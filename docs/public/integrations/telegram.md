# Telegram

!!! note "Community Edition"

    The Integrations Hub is part of the free, open-source **Community Edition** (and therefore also every Enterprise install). See [Editions](../editions.md) for the full Community vs Enterprise matrix.

Connects a Telegram bot vornik can send and receive messages through. This
integration is **daemon-scope** and **admin-only** — it's an
installation-wide setting, not tied to a single project — so it only
appears in the [Integrations Hub](index.md) for an administrator.

## Guided-form fields

| Field | Required | Secret | Where to find it |
|---|:---:|:---:|---|
| Bot token | Yes | Yes | Message `@BotFather` on Telegram, run `/newbot`, and copy the token it gives you. |

The bot token is the only field. It's a secret: once saved, it's written to
vornik's secret store, and the form only shows that it's configured — the
token itself is never redisplayed.

## What "Test connection" checks

The test calls Telegram's `getMe` API with the token you entered. On
success, it shows the bot's username (for example, "Connected as
@my_vornik_bot"), confirming the token is valid and Telegram recognizes the
bot. On failure, it distinguishes:

- **Invalid** — Telegram rejected the token outright (wrong or revoked
  token).
- **Couldn't reach the provider** — a network issue or a transient error on
  Telegram's side; try again.

Saving re-runs this same check first — a token the test rejects cannot be
saved.

## Get a file

Send one of these to the bot in your private chat with it:

| You send | You see |
|---|---|
| `/files` | the files of the project you chose with `/project` |
| `/files <project>` | the files of that project's 30 newest tasks |
| `/files <task-id>` | the files of that task and of the tasks it started; `/tasks` lists the ids |

Each file is a button, at most 10. Tap one and the bot sends it. No AI model takes part.

- You need access to the project. The bot does not send files in a group, because
  everybody there would see them.
- You see results only, not a step's transcript. When the workflow
  [names its files](../guides/artifacts-and-delivery.md#choosing-which-files-are-sent), you
  see those, and for a finished task the number of the others.
- Telegram takes files up to 50 MB from a bot. For a bigger one the bot sends
  the link to the file in the console. The link needs `telegram.web_ui_base_url`.

## Ask how Vornik is

`/health` tells an administrator what works, what does not, and which parts
need a person. The answer comes within about half a minute.

- Your Telegram account must be [linked](../features/identity.md) to an
  administrator's account, and the chat must be private.
- The answer names parts, such as "AI models" or "Database", and how many findings each
  has. It contains no secret, path, address or error text. The console's home
  page names the problems, and `vornikctl doctor` on the server explains each one.
- When the database is down, the bot cannot confirm who you are and refuses.
  Then [ask the server](../troubleshooting/index.md#quick-checks).

## Change the project

Send `/project <id>`, or ask for it in words. Each project has its own conversation
in the chat. What was said in one is not carried into another:

- When you ask in words, the answer to that message still belongs to the project you
  were in. The bot then says which project the next message goes to.
- When a task ends, the bot reports it and stays in the project you are in now.

## In a group

The project you choose with `/project` in a group is the project of the whole group.

- A member who has no access to it gets one short answer in 10 minutes. Vornik does nothing
  else with their message, and the project stays for the others.
- That member can still use the commands for their own projects, such as `/tasks`. If they choose one
  of their projects with `/project <id>`, it becomes the project of the group.
- Vornik sees who wrote each message. It does what the person who writes now asks for. What
  the others wrote before is shown to it with their names, as background.
- Only an administrator can use `/pin` in a group, because a pinned instruction applies
  to everybody there. In a private chat everybody can use it.

## Good to know

- A person whom the bot does not know gets "You are not authorized to use this bot", at
  most once in 10 minutes. To let them in, find their Telegram id in Vornik's log: each
  message leaves a line "telegram message received" with `user_id`, also a refused one.
  Add the id to `telegram.allowed_users`, or let them [link their account](../features/identity.md).
- `/autopilot` says whether the project's autonomous work is on. Only an
  administrator may switch it with `/autopilot on` or `/autopilot off`: a person whose
  linked account is an administrator's or, without a linked account, whose entry in
  `telegram.allowed_users` is `true` or `*`.
- Only one Telegram bot can be connected at a time (daemon-scope means a
  single installation-wide setting).
- Once connected, who can talk to the bot and which project(s) they reach
  is controlled by `telegram.allowed_users` — see the
  [`telegram` configuration reference](../reference/configuration.md#telegram)
  for the full set of settings (rate limiting, session persistence, voice
  support, and more).
