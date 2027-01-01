# User accounts and channel/key→account mapping

!!! note "Community Edition — OIDC / SSO is Enterprise"

    User accounts, channel linking and key ownership ship in the **Community
    Edition**. Federated login (OIDC / SSO providers) is part of the
    **Enterprise Edition**. See [Editions](../editions.md).

vornik reaches people through many doors: the web console, the `vornikctl`
CLI and REST API, Telegram, Slack, email, other agents over A2A. Each of those
used to authorise on its own terms — a Telegram sender on the bot's allowlist,
an API key on its project, a browser session on its login. Granting someone web
access did nothing for Slack, and revoking it left their Telegram binding live.

The identity core replaces that with **one account resolver** for the browser,
the CLI and API, Telegram and Slack. E-mail and GitHub still use only their own
sender lists.
A user account has zero or more **channel bindings** (a Telegram sender id, a
Slack user in a workspace, a GitHub login for Enterprise SSO) and may **own**
API keys. Each of these doors resolves the caller to the same account and the same
effective permissions, so:

- revoking an account closes all of them, immediately. One exception by default: a
  person whom a Telegram or Slack allowlist still names keeps chat (see
  [below](#migrating-from-allowlists)). To stop the person's e-mail or GitHub
  comments too, take them off those `sender_allowlist`s;
- a rating, a chat message and an API call made by the same person are
  attributed to the same person — which is what makes vornik's adaptation
  data (ratings, instincts, memory) say *who* thought something, not just
  *that* someone did.

## It is always on

There is nothing to enable. `vornikctl doctor feature enable identity` writes no
setting; it checks that the account tables are there. The key `identity.enabled`
is accepted and has no effect.

Nothing changes for existing callers until you link them: an API key without an
owner behaves as it always has, and a chat sender without an account is admitted
only when the channel's allowlist names them (see
[below](#migrating-from-allowlists)).

## Linking a chat identity to an account

Linking is a two-sided act so that nobody can bind a channel to an account
they do not hold:

1. A signed-in account holder asks for a **link code** — from the console
   (*Account → Link a channel*) or `vornikctl account link-code`. Codes are
   high-entropy, single-use, stored only as a hash, and expire after
   `identity.link_code_ttl` (default ten minutes, from one minute to one hour).
2. In the chat channel, the sender redeems it: `/link <code>` on Telegram,
   `/vornik link <code>` on Slack (or your deployment's own Slack command).

The binding is the channel **plus the installation** (the Slack workspace, the
Telegram bot) **plus the immutable sender id** — never a display name, email
or chat id, all of which can be reused by someone else. The person sees their
bindings, and removes one, under *My account* in the console; an administrator
does it on the accounts page or with `vornikctl account unlink`. Removing a
binding ends access through that channel.

On Telegram, `/link` also accepts the older code that joins a person's
*profile* across channels for personalisation. That code grants nothing and
never becomes an account binding.

## Telling who a waiting account belongs to

Someone who signs in for the first time through an identity provider
(Enterprise) gets an account with no access. Until an administrator gives it a
project it cannot use the models either. The accounts page
(`/ui/operator/accounts`) lists it first, marked *awaiting access*. `vornikctl
account list` and `vornikctl account show <id>` print the same details.

Beside the name you see the email address the provider sent:

| shown | meaning |
|---|---|
| `ada@acme.example` verified | the provider says it checked that this person controls the address |
| `ada@acme.example` not verified | the provider sent the address but did not vouch for it; treat it as a claim |
| no email on record | the provider sent none. GitHub sign-in and chat channels record none |

Decide on the domain of a **verified** address. A name proves nothing: people
choose their own.

Vornik records the name and address again at every successful sign-in, so an
account created before the provider sent them shows them after the person's
next sign-in. A name an administrator typed is not replaced. Vornik never uses
a name or address to find or join accounts, and recording them changes no
access.

## Owning an API key

An operator can assign an API key to an account (`vornikctl account grant-key`,
or the key's row in the console). Ownership **narrows**, never widens: a key's
effective permission is the intersection of what the key was minted with and
what its owner currently holds. Disabling or deleting the owner denies the
key outright. A key with no owner keeps its original authority — the
per-task keys vornik mints for its own agents are deliberately unowned.

## Seeing who started a task

The task page, the task list, `vornikctl task get` and the API's `startedBy`
say who started a task, so you can go to the person whose work is struggling.
They show the person, else the key, else the source, such as a schedule, a
webhook or a mission.

- **Names are for administrators.** Other members of the project read "another
  person", or "You" for their own tasks. The key's name shows to everyone who may
  open the task and the project the key belongs to.
- **Assign keys and link chat identities** to see a person instead of a key or a
  chat. It works for past tasks too, while the key and the chat record exist.
- **A disabled or erased account** reads "a removed person". Erasing a person
  also replaces the name on their account, once no sign-in is left.
- **Older tasks** show what was recorded, and "Not recorded" when nothing was.

## Migrating from allowlists

`identity.channel_compat` says what the old allowlists of Telegram
(`telegram.allowed_users`) and Slack (`slack.sender_allowlist`) are still worth.

| | `legacy`, the default when the key is not set | `strict` |
|---|---|---|
| on the allowlist, no linked account | admitted | refused |
| on the allowlist, the linked account is disabled or has no access | **admitted** | refused |
| on the allowlist, and the accounts cannot be read | admitted | refused |
| a linked account with access | admitted | admitted |
| `allow_unlisted_users` or `allow_unlisted_senders` is on | everybody is admitted | does not count |

With `legacy`, taking the access of an account away does not end that person's chat
while the allowlist still names them. `vornikctl doctor` counts such people
(`chat_senders_without_access`). The allowlist gives ordinary chat only: it never
opens the configuration assistant.

With `strict`, a refused person can still redeem a link code. Telegram notices that
go to the people of `telegram.allowed_users` follow the same rule. In Slack, an app's
channel allowlist still applies. E-mail and GitHub have their own sender lists, which
this key does not change.

**To change to `strict`:** link everybody, wait until the metric
`vornik_auth_legacy_allowlist_grants_total` no longer grows, check that your own
account is linked, set the key, and run `vornikctl config reload`.

Until 2027.1.0 this page named `strict` as the default, and the key had no effect.
The default is `legacy` because a `strict` default would, with the update alone, have
locked out every chat user who had not linked an account.

## Configuration

| key | default | meaning |
|---|---|---|
| `identity.enabled` | `false` | no effect: accounts always work |
| `identity.channel_compat` | not set, which means `legacy` | `strict` or `legacy` (see above) |
| `identity.link_code_ttl` | `10m` | link-code lifetime, `1m` to `1h`. A value outside is not refused: the nearest of the two is used, and the log and `vornikctl doctor` say so. A value that is not a duration stops the start or the reload |
| `identity.link_code_rate_per_hour` | `10` | no effect. Redeeming is limited to 10 attempts in 10 minutes for each sender |

A reload applies `channel_compat` to the next message and `link_code_ttl` to the
next code.
