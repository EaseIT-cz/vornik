---
sources:
    - path: internal/executor/handlers/forge/publication_838.go
      sha256: c88886534becbfff7d496f40df06910171691eb073a1fd9951d158e6413a99cf
    - path: internal/executor/handlers/forge/post_review.go
      sha256: 615ec89a6897e0d5d78af7c58a834830aaa3aa13b61b4031d85fd5d0ed0b7ccd
    - path: internal/forge/github/github.go
      sha256: fe31f75346c499d29c1912dcf8e53b203aa9bea6e9c59030b0d6e59e2a66e9c2
    - path: internal/api/middleware.go
      sha256: 0a7c3d162e5247ac8c025fa941e01b6c680835fee18b4df97d3d9f2a2c2e4e5a
    - path: internal/api/admin_class_auth.go
      sha256: c920893b3bcbc8216b6c330a432d53351ffda7dae80713b2db413ea50aede5de
    - path: internal/spawn/spawn.go
      sha256: b78d18de24dd28046d281371241863507dafeebd45023101072dc00db5f0ce9d
    - path: internal/sandboxtool/sandboxtool.go
      sha256: b7f9f10ce8baf943a26826cb206aab068b85f3253ba55eed2e08cb1b8763d616
    - path: internal/runtime/manager.go
      sha256: beef264776146829ac6bd6efc121e424609190b8839a8f50a81b23629933dcdf
    - path: internal/secrets/secrets.go
      sha256: 913e1e135a4ef1bbb87fd600f56309da51a1aea5372675d1b7eeab3ec4ed4b25
    - path: internal/netguard/netguard.go
      sha256: cf51f16cc2b5340b5c438397cc334129d1a90b952b6ec9abee3abdd2a65867d7
    - path: internal/outputguard/outputguard.go
      sha256: 5d2ec5aee5171350b4917450ab66ade96c92420a16f28b909c30ae889e1d6249
    - path: internal/egressscan/egressscan.go
      sha256: 39ab44bae5d6ab6e4b4029d5e882ffa92779cc70454f94f309fd72d5de7f4167
    - path: internal/approval/approval.go
      sha256: 7061f3d4047de3cba3a86ea0b1aaa0be606ec43a6d6d1ffd28a450ae282c40ba
    - path: internal/approverdevice/rotation.go
      sha256: 90ddcf37b46b733e31f4527d5fff6eef8aae66e6ce78d43124d34e4cd7eeced6
    - path: internal/brokeractions/worker.go
      sha256: e1ab985ef1aaf8d0888399810d4c71af43fd4f0a8e4c063a29cea561fd08c0c3
    - path: internal/mcp/mutating_tools.go
      sha256: 896061f8157fc9245b58fcc51185766f2947c1707ff69feecff6938d31e5e0c2
    - path: internal/config/stdio_mcp_guard.go
      sha256: 666783c921544f0887e7cb35158f275cbf2860807b551d2aa434c4f932323179
    - path: internal/datasubject/erasure.go
      sha256: 40ea5f3becdf9cec768fabfc7a4f17d346a2c929dcc8fc067d4c1b354d9a1612
    - path: internal/report/scrubbed_view.go
      sha256: 136859891e38a78230e8be5314f0d777514f1828dba1ecf311c849a749c9e6d1
---
# Security model

**Last reviewed:** 30 December 2026, against `main`.

**In short:** models run in locked-down containers and only propose. The
daemon decides what takes effect, holds the credentials, and scans
everything that leaves a container. Each control below says what it does
**not** cover, and [Residual risks](#residual-risks) lists what no control
here solves.

This page covers what Vornik defends against, its trust boundaries, and the
controls in place today. It applies to both editions; Enterprise-only
controls are marked **(Enterprise)**. Everything here is product behaviour.
Where an operator's choice (proxy, model providers, host) changes the
outcome, the page says so. To report a vulnerability, see
[Security policy](security.md).

---

## What Vornik is, for this purpose

Vornik is a daemon with a control CLI (`vornikctl`). It runs on one host, or in the
Enterprise Edition on [several nodes](features/cluster.md) that share one database. It:

1. serves an HTTP API and a web console;
2. runs AI agents in Podman containers, one container per task step;
3. runs untrusted media (documents, images, audio, video) through tools in
   short-lived sandbox containers;
4. talks to the outside: model providers, MCP servers, forges (GitHub and
   others), chat channels (Telegram, Slack, e-mail, web chat), and an
   optional third-party API gateway;
5. serves other AI assistants (Claude Code, Codex, Hermes, …) as a
   companion: a memory, a delegate for privileged work, and, if the operator
   allows it, an administrator of its own workflows;
6. asks a person to approve sensitive actions on a paired phone.

The trust boundary contains the daemon, its database and its configuration
directory. Everything else is treated as potentially hostile: network
clients, agent containers, model output, tool and web content, chat users,
connected assistants, and upstream services.

---

## Threat model

### In scope

| Actor | Can | Concern |
|---|---|---|
| Network attacker | reach the HTTP port | read or change data without a key; spoof a forwarding header; exhaust resources |
| API client with a key | call the API | reach another project's data; widen its own reach |
| Agent container | run model-directed code | escape its workspace; read another project's data; reach the host, the internet or the daemon's credentials; make the daemon run a program |
| Prompt-injected content | arrive in a web page, mail, ticket, document or tool result | steer an agent into exfiltration or an unwanted write |
| Chat user | write to a channel | trigger work they are not allowed; read a task's error text or secrets |
| Connected assistant (companion or agent-admin key) | call Vornik's tools | read raw private data behind a summary; act outside its grant; approve its own requests |
| Holder of a stolen approver device or its cookie | open approval pages | approve sensitive actions |
| Hostile upstream (model, MCP server, forge, gateway, vendor OAuth server) | shape responses | crash or hang the daemon; redirect a request with secrets; plant instructions |
| Crafted upload | be extracted or rendered | read local files, fetch URLs, or exhaust the host through a parser |

### Out of scope

- Physical access to the host, and root on the host.
- Escapes from Podman or the kernel. Vornik hardens what it starts but does
  not defend against a container-runtime escape.
- Network-level floods (DDoS). There are per-request limits, not traffic
  shaping.
- People who may write the configuration directory. Operator configuration
  is inside the trust boundary (see Residual risks).

---

## Trust boundaries

```mermaid
flowchart LR
    client["Network client<br/>key, session or approver device"] --> api["HTTP API and console"]
    assistant["Connected assistant"] -->|"MCP, scoped key"| companion["Companion endpoint"]
    phone["Paired phone"] --> approvals["Approval pages<br/>device-bound session"]
    api --> daemon
    companion --> daemon
    approvals --> daemon
    subgraph trusted["Trusted"]
        daemon["Vornik daemon<br/>scheduler, executor, guards"]
        db[("Database")]
    end
    daemon --> db
    daemon -->|"outbound; responses untrusted"| outside["Model providers, MCP servers,<br/>forges, chat platforms, gateway"]
    daemon -->|"podman run"| agent["Agent container<br/>untrusted"]
    daemon -->|"podman run, one-shot, no network"| sandbox["Sandbox tool run<br/>untrusted input"]
```

Every caller outside the daemon (network clients, connected assistants,
paired phones) must authenticate to reach it. Every program it starts and
every response it receives is treated as untrusted.

### Where each credential lives

The daemon holds the credentials. An agent container receives only what the
operator decided it needs, and a model sees only what reaches its container.

```mermaid
flowchart TB
    subgraph daemon["Held by the daemon: never sent into an agent container"]
        provider["Model provider keys"]
        mcpcred["MCP server credentials"]
        sealed["Credentials an assistant provided<br/>(sealed in the secret store)"]
    end
    gateway["Gateway<br/>holds third-party API credentials"]
    subgraph container["Agent container: what the model can read"]
        perTask["A short-lived per-task key<br/>bound to one project"]
        named["Named secrets the operator granted<br/>to this project (environment variables;<br/>a value may come from the credential store)"]
    end
    perTask -->|"model calls, tool calls"| proxy["Daemon proxy"]
    proxy -.->|"adds the provider key"| models["Model provider"]
    proxy -.->|"adds the MCP credential"| mcp["MCP server"]
    proxy -.->|"API calls through"| gateway
    container -->|"results, logs, artifacts"| scan["Secret scan and redaction"] --> stored[("Stored and shown<br/>in redacted form")]
```

- **Never in a container:** model provider keys, MCP server credentials,
  third-party API credentials, and the credentials an assistant provided.
  The agent calls models through the daemon with its per-task key. That key
  overwrites both key variables before the container starts. If it cannot be
  minted, the step does not start. With that key an agent may use only the
  model its step was started with and its role's `model` and `modelFallback`;
  another one is refused (403), also when the agent has a shell (since
  2027.1.0). When the daemon does not know the step, for example just after a
  restart, only the models that the project's roles could run the task on are
  served. The daemon makes each MCP call, and the
  gateway adds third-party credentials. An assistant's credentials are
  sealed, and the assistant never sees one either. A named secret cannot
  carry one: its value resolves only from the daemon's environment and the
  operator credential store.
- **Operator credentials stay in the daemon** unless the operator uses one
  as a named secret's value (a `${NAME}` placeholder resolves from the
  daemon's environment, then the operator credential store).
- **The deliberate exception: what the operator puts in a container.** An
  operator can declare a named secret and grant it to projects. It is then injected into those projects'
  agent containers as an environment variable, so a model running there can
  read it. Grant one only to a project that needs it; an empty project list
  grants it to every project. A role's static environment, also operator
  configuration, reaches its containers the same way. See
  [Secrets](guides/secrets.md).
- **A record of who acted never holds the key.** The audit trail and every
  other record name a caller's key by its id, or by the first 16 digits of its
  hash. Versions before 2027.1.0 stored some administrators' keys, or a few of
  their characters; the upgrade replaces them in the database. **Does not
  cover:** backups made before the upgrade, and the file of a project archived
  through the API before 2026.5.8. Replace such a key.
- **On the way out,** everything a container produces passes the secret scan
  before it is stored or shown (see [Secrets](#secrets) below).

---

## Controls

### HTTP API and console

- **Authentication on every route except a short public list:** liveness
  and readiness probes, `/metrics` (hidden on a managed instance's public
  listener), the login page, static console assets, the A2A agent cards, the
  EU AI Act Art 50(2) detection routes, the OAuth and OpenID discovery
  addresses under `/.well-known/` (an address Vornik does not serve answers
  404, so a client probing for discovery is not told to log in), and, while
  `companion.oauth` is on, the companion OAuth endpoints. Of those, discovery, registration, token and
  revocation take no credential and each has its own per-address limit, and one
  address can register at most 50 of the 200 new apps allowed in an hour; the
  authorize and consent pages authenticate the person themselves (the
  console session in Enterprise, a companion key in Community), pin each
  sign-in to the browser that started it, and accept an approval only from
  their own page (same origin and the CSRF token). A sign-in in
  progress lasts 30 minutes and is held in memory, so a restart ends it;
  the code it produces lasts 60 seconds and is used once. A finished
  sign-in asked again says it finished and issues nothing. An app's access
  token works at the companion endpoint and for the plugins' hints, and can end
  that app's own access, not another app's. What a caller with no credential
  can add to the admin audit is bounded: 200 rows an hour for each kind of
  refusal, 20 from one address, the rest as a count, so a flood cannot fill the
  table or hide a refusal of a code or token Vornik issued. A request to the bare origin
  (`/`) carrying one, or a `POST /` with no credential, is served as the
  companion endpoint before authentication, so every check runs as there
  (an app connected with the instance's bare address). A browser page load
  of `/` (a `GET` or `HEAD` that is a navigation) is redirected to the
  console at `/ui/` before authentication; the redirect reads no credential,
  sets no cookie and is not cached. A
  connected app
  is revoked in the console from a person's own account page, for apps on
  connector keys only they hold (any other key gets the same "not found",
  and the attempt is audited), or from the project's keys page behind that
  page's existing admin gate and project check; the instance key inventory
  lists every connected app read-only. The quickstart configuration
  requires an API key. A state change that arrives with a browser session
  needs a same-origin signal and a token derived from that session, so a page
  on a sibling subdomain can neither forge nor plant it. Such a page can still
  plant a cookie that makes a console action fail. Credentials are
  checked by one ordered chain
  (session, signed webhook, companion OAuth access token, database keys,
  static keys) that stops at the first refusal. Key comparison is constant-time, and so are the other
  secret checks (the metrics scrape token, the broker's internal key, admin
  key rotation): they compare fixed-length digests, so timing reveals
  neither a secret's content nor its length.
  Only an administrator turns the companion OAuth endpoints on, in `config.yaml` or on the
  setup page. The setup page lets a person's app search and save memory in
  one project; starting work is a separate choice there and needs a spending
  limit.
- **The model APIs the daemon serves never forward a provider's error
  text.** The Ollama-compatible API answers a failed upstream call with a
  closed error class. The chat proxy's OpenAI chat completions, Anthropic
  Messages and OpenAI Responses routes return an error without the
  provider's text. The provider's own message, which can quote the
  request, stays in the daemon's log. The list of models
  (`GET /api/v1/models`) names a provider that failed to everybody, and says
  why only to an administrator, as it does with the path of the price list
  (since 2027.1.0). The three chat-proxy dialects share
  one request path: the same body cap, project and task checks and audit,
  and an image given by URL is refused, never fetched.
- **The detection routes are read-only and say little.** Only three exact
  shapes are public: `/provenance/<64 lowercase hex>`, `/provenance/verify`
  and `/.well-known/vornik-ai-mark-keys`. They answer whether exact content
  (by SHA-256) was generated by this instance and on which day, whether a
  mark is genuine, and which public keys sign marks. They never return
  content, a task, a project or the channel, and a failed verification does
  not say which part failed. A hash must be known to ask, so the ledger
  cannot be enumerated. Public routes skip the general per-IP limiter, so
  each applies its own: 5 requests per second per address, burst 10.
- **A daemon started held serves almost nothing.** When an upgrade starts
  the daemon held (the `start-held` marker file), every listener answers
  503 except the probes, `/metrics`, the read-only doctor and the hold
  endpoint. The agent socket and the relay listener answer nothing. The
  list is an allowlist, so a new route stays refused while held. Only an
  admin-class caller can release the hold (`vornikctl daemon release`);
  on a managed instance that is the operations listener alone. Releasing
  writes an admin-audit row.
- **Admin class is decided once per request.** One decision function governs
  the operator surface (configuration, reloads, daemon-wide repairs, the
  cluster's nodes and their addresses); a
  second decides who may read error text and logs (operator, scrubbed, or
  denied, with denied as the default).
- **A reply shows the assistant what it replies to, as data.** In Telegram and in a Slack
  thread the text that a person replies to is given to the model after the person's own words:
  at most 800 characters, inside the marker for untrusted content, also when the assistant wrote
  it. It is never read as a command, an approval or an answer. Link codes, detected secrets and
  the credentials section of a Telegram completion notice are left out. A task is named only when
  the person (Telegram) or the app (Slack) reaches its project. A reply to a task's question
  answers it: on Telegram from anybody with access to the project, in Slack only from the person
  who started the task. Budget and untrusted-input questions stay in the web UI, and so does every
  question that is withheld because of a data-subject restriction (Art 18), for replies and buttons.
- **A change to running work is the person's own typed words.** The chat's model only names the
  task; the daemon takes the text from what the person typed in that turn. So a page, a mail or a
  tool result that the model read cannot write an instruction into a task. Forwarded messages, files, voice
  messages, e-mails and GitHub comments are refused, and so is a text that looks like it holds a secret. The
  task must be in a project that the person may use. A manipulated model could still choose
  another of their tasks; the chat names the task that got the change. Pasted text cannot be told from typed text.
- **Missions are off by default, and only the operator steers them**
  (`missions.enabled`). A mission runs a model again and again with nobody
  watching. Reading, starting, editing, answering, pausing and stopping one takes
  operator access; an agent's key and a project's key are refused. From Telegram and Slack
  an administrator can do so too, when the chat account is linked to their Vornik account and the
  chat is private; an entry in the channel's allowlist is not enough, and in a group nobody can. This is
  checked at every message, at every tap and again before an answer is sent. So whoever holds an administrator's unlocked
  Telegram or Slack account can give a mission orders, and end it. Only
  text the person typed in that chat counts as their word: forwarded messages, files, quotations and
  voice messages are refused. Pasted text cannot be told from typed text. No model stands between the person and
  the mission. The answers go through Telegram's or Slack's servers. Its turn
  can start and cancel its own tasks, ask the project's operators, report to them and read; it
  has no tool that sends to anybody else, publishes or reaches another project. A read can also
  send: a connected tool that fetches a page or searches passes the address or the search text on.
  So once a mission has read outside text, its own turns call such a tool only with values
  that stand word for word in the mission's instructions, in every taint mode, until you clear its sources.
  A number of up to four characters, such as a page or a limit, passes; a longer one must stand there too.
  This does not hold its tasks: a task reads any address its role's tools allow, and only
  its writes are reviewed. A report goes to the
  channel a question goes to, at most 10 a day. Questions are limited only when the mission's
  instructions have the line `Questions a day: N` (1 to 3). Vornik then keeps the limit and shows the model its earlier questions with your answers at every turn. Likely secrets are removed from both. After
  the mission has read an outside source, both say that they may repeat its text, and
  addresses, mentions and commands in them are written so that a chat does not make them live. Its tasks
  stay in the project too, unless the project lists others in `missions.call_projects` (none
by default) and those accept its calls. A called task runs with its own project's rights
and budget, counts toward the mission's tokens and stops with it, and what it read from
outside counts for the caller. An MCP tool counts as a read only when
  its server says so (`readOnlyHint`) or the operator does (`broker_read_only`
  with `allowed_tools`); Vornik cannot check that either is true. In a project an
  agent administers, Vornik writes `broker_read_only` itself, so it does not
  count, and a mission's own turns get no MCP tool there. A mission may run on a
  remote model: what its tools return then goes to that provider. Stop missions
  before you turn the switch off: it does not end them or their tasks, and
  `vornikctl mission stop` does not work while it is off. Its tasks keep the project's
  approvals and its own daily token limit. The console's missions page has the same
  rule for who may use it as the API and the same actions, and an edit there writes the same admin-audit row. It shows
  what a mission, a task or an issue wrote as plain text, without links; the one link to
  the outside is a draft pull request that Vornik itself opened. The page also changes
  the project's guardrails (cost limits, open jobs, workflows, the projects its jobs may call, rounds on one
  draft, who decides on held writes and whether a subtask's reading counts). That takes an
  administrator who may change configuration, and others do not see the forms; no tool of a mission or a task reaches them. It writes the project file with a backup
  and an admin-audit row with the old and the new value. A change that loosens a guardrail is
  asked twice, which prevents a slip and does not stop an administrator. The page shows which chats or address the
  project's messages go to, and the console cannot change that. To show a held draft, Vornik stores
  its title, its text and the change with the task's run (at most 200 KB) in the database, so it is in the database's backups too. Likely
  secrets are masked there; the draft itself holds what the task wrote. What a mission stores passes the secrets
  detector, even when `secrets.enabled` is false.
  A mission remembers the outside sources that it and the tasks it looks at have
  read. Every task it starts gets that list, so where taint review is set to
  `enforce`, a pull request it opens waits for a person, and its API writes and
  calls of connected tools that may change something are refused. In `judge` a
  model decides these writes, and it answers a mission's question when you have
  already written the answer: the mission gets your own paragraph, never the
  model's words, at most three times before you are asked again. A question
  to you says when it may repeat outside text. An administrator chooses for each mission which messages leave the console; no model can.
  On Telegram a mission's messages, and the alerts about its jobs, go to the linked administrators among the people whom `telegram.allowed_users`
  lets into the project. When none of them is a linked administrator, everybody that list lets in gets them, also people who may not
  open the mission's page. When Vornik cannot read who is an administrator, it sends to nobody and tries a mission's message again; an alert about a job is not repeated, the job waits in the console. On Slack and by e-mail everybody who reads the configured channel or mailbox reads them.
  With "Needs you" switched off, a held write still waits, but only the console says so. `vornikctl mission show` and the mission's page list the
  sources; `vornikctl mission untaint` clears them and writes an admin-audit row.
  What it does not cover: taint review is off or advisory unless you set it to
  `enforce` or `judge`, and then nothing waits; and what these two do not hold is
  listed under Taint lineage below. A search of the project's memory counts as
  low and holds nothing by itself. Text that started a task (an issue label, a
  webhook) is not a source. The issue a mission gives a task is one: that task's draft
  pull request is held in `enforce` and decided in `judge`. So is the list of open issues
  a mission may read where `forge.issues.open_change_requests` is on: anybody who can open
  an issue writes its title. After a list that shows an issue, this holds for the writes of
  every task the mission starts, until you clear its sources.
  A mission's task may open a draft pull request only where you set
  `forge.issues.open_change_requests` and list the repository, never with a change
  under `.github/` (on GitLab: `.gitlab-ci.yml`, `.gitlab/` and the project's own CI file), and nothing in
  Vornik marks that draft ready or merges it. GitLab obeys a line such as `/merge` in a posted
  text, so Vornik makes such a line plain text in everything it posts there. A confidential
  GitLab issue is never given to a mission. GitLab also removes a scoped label (`key::value`) when another
  of its scope is set, so Vornik refuses to set one where that would take off a label no tool call named.
  With the same switch a mission may later add commits and one comment to a draft that one
  of its own tasks opened. The proof is Vornik's own record of that task, not what the pull request
  says. It never forces a push. When somebody else has pushed, or after three rounds
  (`missions.max_draft_rounds`), a round waits for a person's approval. Its review comments
  and CI logs are outside text like an issue, so the push and the comment are held in
  `enforce` and decided in `judge`. In `off` and `advisory` anybody who can comment on
  the pull request can influence what is pushed to that draft.
  A description that the task wrote is published with secrets masked and without
  working links, mentions, pictures, HTML or issue references.
- **Per-project scoping** on every project resource. A project-scoped key
  that asks for another project's object gets "not found", not "forbidden",
  so existence does not leak. Two kinds of address differ
  on purpose and show no data. A webhook address says whether the
  address or the signature is wrong. What a running step or a broker reports
  (cost, tool calls, findings, trades) is accepted or refused differently when it names a task or
  an order of another project than when it names one that does not exist.
- **A caller limited to projects cannot have a reminder sent to just any chat.**
  When a key or a session limited to projects creates a reminder through the
  API, it must name one of its projects, and a person and a chat that
  belong together: a chat linked to the caller's own account, or one in which
  that person has talked with Vornik in that project. Chat turns prove this for as long as
  they are kept (90 days by default). An administrator, and a key without a project
  limit, can still name any chat.
- **A result goes only to a person who still has access.** A finished task's notice, a
  reminder and the result of a scheduled update ask again when they are sent: in a private
  Telegram chat and a Slack direct message whether the person may use the project, in e-mail
  whether the mailbox still admits the address. The allowlist of a Slack app or a
  mailbox counts for its own project only. Without access nothing is sent, and a scheduled
  update starts no task. A group or a shared channel has no one person to ask about, so it
  still gets its messages. An administrator can
  set a reminder under a name that is not a person of the channel. In a private Telegram chat
  it still arrives only while the person of the chat has the project. Slack and e-mail cannot
  tell whom the name means, so there it is sent.
- **A project-scoped key opens only the console pages that keep to its
  projects.** The pages that serve the whole installation (swarms, workflows,
  the audit page, setup, project creation, the assistant's drafts and the MCP
  server list) refuse it with "forbidden", for reading and for changes, in both
  editions. A console page that nobody has listed for such keys is refused
  too.
  What it does not cover: a key without a project limit opens these pages.
- **A project user edits text through a project copy.** A console user
  who is not an administrator reads the swarm and workflows their projects
  use, and nothing else: another project's definition answers "not found".
  They may change only text the agents read: display names, descriptions
  and prompts. Routing, roles, tools, models, limits and every other field
  are taken from the definition, whatever the form sends. The first save
  writes a copy that their project owns and points the project at it; the
  shared definition and every other project are unchanged, and no other
  project may reference the copy. A save that does not load is undone.
  Each save is audited, and repeated failures pause that project's saves
  for ten minutes.
  What it does not cover: a prompt can ask an agent to do anything its
  tools allow, so a project user who edits prompts directs their project's
  agents as fully as one who submits tasks.
- **A project's member does not decide whether the project exists or what it
  is for.** Archiving, restoring and deleting a project, on the console and
  over REST, and saving its brief or starting its setup wizard on the
  console need an administrator, or a managed instance's owner. A project's
  own key is refused. Entering a missing secret on the project's setup page needs the
  same people, because every project uses the value; a member sees which
  secrets are missing and who enters them. Without sign-in, everybody who
  reaches the installation is an administrator.
- **The repair chat ("Help me fix this") changes the installation only for an
  administrator.** The server decides by the action, whatever the chat is about.
  Changing a setting, turning a feature on and undoing either need an
  administrator; a managed instance's owner is refused, as on every other page
  for the daemon's configuration. Entering a secret needs an administrator or
  that owner, because every project uses the value. Whoever has the project may
  retry its task and check its own integrations. A refused person still sees what
  was proposed, and who can do it. A chat belongs to the person who opened it.
  The card shows the setting and its new value. The chat cannot change a
  setting: the click files a draft in Control plane, where an administrator
  confirms how far it reaches, approves it and applies it. Turning a feature on
  still happens in the chat. What it does not cover: the chat's text goes to the
  configured model, and an administrator can apply a bad proposal.
- **A companion call ticket is one tool call.** A companion key can mint a
  ticket (`call_ticket`) that stands for it for one `delegate` call, once,
  within 5 minutes; a key holds at most 10 unused. A ticket reaches only the
  companion endpoint, and only that one call: listing tools, minting another
  ticket or any other tool is refused, and it is spent at authentication, so
  a refused request spends it too. Only its SHA-256 is stored, and no log
  carries it. It exists for the Claude Code plugin's file commands, which
  Claude Code gives no key.
  What it does not cover: the ticket passes through the assistant's context
  and, for a moment, one local command line; whoever reads it first can make
  that one call.
- **Agent keys reach only the agent route set**, on every listener (TCP and
  the unix socket), and cannot post as the operator.
- **A key keeps its limits however it is sent.** Git over HTTPS reads its key
  itself. It applies the same limits as every other route, also when the
  request carries a browser session (since 2027.1.0): a companion key, an
  agent's key, a key limited to workflows and a key whose owner is disabled or
  lost the project are refused, and a key's own rate limit counts. A browser
  session alone opens no repository.
- **A database key's flags bind it on every route.** A key minted with
  `vornikctl key create` reaches its project's memory only with
  `memory_read` (reads) or `memory_write` (writes, including document
  extraction into memory). With a workflow list it reaches only the A2A
  routes of those workflows. It cannot create, list or change keys. Changing
  a project's keys takes an administrator, in the console or with an admin key;
  the exceptions, for a person's own companion key and a managed instance's
  owner, are under
  [Assistants](#assistants-the-companion-the-broker-and-agent-administration).
- **A published A2A expert can be limited to what it may say.** A workflow's
  `a2a.answer` block sends the caller only the listed keys of one named JSON
  output, only from a run that completed, read under 64 KiB before it is
  parsed and capped at `maxBytes`. Fenced code is refused or stripped, and
  each citation must be a clean path under the answering role's
  `memorySearch.sourcePrefixes`. Any failed check sends nothing, and the
  caller sees the run as failed. That role's search returns only sources
  under those prefixes, whatever the request asks.
  What it does not cover: a model can paraphrase anything it retrieved, so
  the boundary is what the role's memory holds. Put only what may be
  disclosed in an expert's project, and keep private material in another
  one.
- **A role can be capped at a sensitivity tier.** With
  `memorySearch.maxSensitivity: public`, the role's search returns two kinds
  of chunk only: chunks an operator set public, and checked files. A checked
  file is one under `memory.public_source_prefixes` (default `docs/public/`)
  whose bytes the daemon matched against the trusted branch. A source path a
  writer names counts for nothing. A chunk with no tier counts as
  confidential, and a chunk the operator sets confidential is kept out.
  `vornikctl doctor` (`memory_sensitivity_cap`) states how many chunks each
  capped role can retrieve. What it does not cover: companion and console
  recall have no role policy and are not capped.
- **An A2A caller key is bounded.** Each task it submits records the key.
  - A submit is refused once the key's attributed spend, with what its open
    tasks are estimated to cost, reaches its `budget_cap_usd` (402), or once it has created the workflow's
    `a2a.dailyQuotaPerKey` tasks since 00:00 UTC (429; 50 unless set).
  - A key with a workflow list and no rate limit of its own gets 1 request
    per second, burst 10.
  - A spend or count that cannot be read refuses the submit.
  - `vornikctl doctor` (`a2a_corpus_walk`) names a caller key whose A2A
    tasks retrieved more than 500 distinct memory chunks in the last 24
    hours. That volume is a sign the caller is walking the expert's corpus. It reports
    after the fact and blocks nothing; the quota and the rate bound how fast
    a walk can go.

  - A key reads, streams and sets the push address of only the tasks it
    created. Another key's task answers 404, as a task that does not exist.
    `vornikctl key rotate` moves the old key's tasks to the new key; a key
    created anew does not get them.

  What it does not cover: concurrent submits can pass the quota by up to
  10, and spend from before 2026.11.2 is not attributed. A task without a
  recorded key (one an operator, the console or a schedule started, or one from
  before 2026.11.2) is open to every key of its workflow that knows its id.
  A key from `api.api_keys` in the configuration has no record of its own and is
  not narrowed to its tasks.
- Request bodies are size-capped and strictly decoded. The configuration dump
  redacts every credential-shaped field; a test plants a marker in every
  string field of the configuration and requires each credential-shaped one
  to come back redacted.
- Same-origin checks on every state-changing console request, through one
  shared gate; `Secure` cookies on HTTPS.
- **A content-security policy on every console response.** It admits only
  this origin for scripts, and an inline script only by the SHA-256 of its
  exact text, computed at start from the embedded templates (a console whose
  hashes cannot be computed does not start). There is no `'unsafe-inline'`
  or `'unsafe-eval'` for scripts, no inline event handler, and htmx neither
  evaluates attributes nor runs scripts from swapped HTML. What it does not
  cover: a hash admits that exact text anywhere on the console, so an
  injection could replay one of the console's own scripts in another place;
  inline styles remain allowed.
- **Real client IP behind a proxy** is taken from the configured header only
  when the immediate peer is in the configured trusted-proxy list; otherwise
  the peer address is used. A trusted-proxy entry wider than one address logs
  a warning at startup. Rate limits and login lockouts key on this value.
- **Failed sign-ins lock an address out.** With sign-in on, 15 failed keys
  from one address within 5 minutes refuse it for 15 minutes. **Does not
  cover:** each daemon counts for itself, in memory, so a restart forgets
  the count. It remembers at most 10,000 addresses and drops locked ones
  last, so somebody who controls more addresses than that can push a lockout out.
- **Managed hosting** (`hosting.mode: managed`, for hosted instances; off by
  default) splits the daemon into a public listener and an operations
  listener. Administrator access exists only on the operations listener,
  which must bind a loopback or private address.
  - **The public listener** refuses every admin-class key, in any header it
    can be presented in, before routing. It serves no metrics.
  - **The instance owner.** An administrator's browser session on the public
    listener is the instance owner. The owner may use a closed list of
    operator surfaces and no other:
    - the project wizard and the template gallery;
    - MCP OAuth connections: connecting a server, and on a project's MCP
      tools page seeing its sign-in and disconnecting it (an instance-wide
      sign-in is removed for every project that shares it, and the page
      says so);
    - the operator audit;
    - the Credentials page;
    - creating, rotating and revoking keys on a project's Keys page;
    - choosing which roles of a project may call an MCP server's tools, on
      its MCP tools page;
    - reading the operator console's observation pages, never changing
      anything through it;
    - reading the instance's swarms and workflows (the lists, each
      definition and a workflow's graph), never changing them, which is
      valid while the instance hosts one customer;
    - connecting the instance's model provider (`/ui/model-provider`). The
      provider is checked before saving under managed mode's own dial rule
      (public addresses, plus the vouched model gateway names), so the page
      cannot reach the instance's private network. The key is sealed in the
      credential store and never shown again. Each change is audited with
      the provider's host, never the key, and takes effect at the restart
      the hosting service performs;
    - archiving, restoring and deleting the instance's projects, saving a
      project's brief and starting its setup wizard.

    The console pages that show the daemon's configuration, its MCP server
    catalog, admin keys or accounts stay closed to the owner, even for
    reading.
  - **Owner actions are recorded.** Each key action is audited, over REST and
    with `vornikctl` as in the console, and the key list shows who made each
    key. A key the owner makes is a full key for
    its project, which cannot manage keys, until revoked. A tool grant is
    recorded as an applied proposal naming the owner, which the operator can
    roll back.
  - **Start-up refusals.** Managed mode refuses to start with authentication
    off. It also requires the per-IP request limit and a narrow
    trusted-proxy list, and starts no stdio MCP server.
  - **Outbound limits.** Model endpoints must be public addresses, except
    the listed model gateway names, which may resolve to private addresses
    but never to loopback or metadata addresses. Every MCP server it dials
    must be a public address, with same-host redirects only.
- **The Marketplace image** (`hosting.mode: marketplace`, the self-hosted
  AWS Marketplace image, run in the customer's own account) is self hosting
  plus an operations listener on a loopback address only. The customer is
  the operator, so administrator keys stay valid on the public listener and
  none of managed hosting's rules apply: no listener gate, no owner
  restrictions, no outbound limits, no rotation, export or OAuth router.
  The loopback listener lets the instance's own upgrade drain, verify and
  release the daemon. It serves the same routes and the same authentication
  as the public listener. The mode refuses to start with authentication
  off, without an administrator key, or with any control-plane setting.
- **Image markers.** An image build marks the image (managed or
  Marketplace) before it installs the package, so the package generates no
  configuration and no key into the image, and the upgrade knows what it
  upgrades. A marker counts only when it is a regular file owned by root and
  writable by no one else; one the service account could have planted is
  refused, and nothing is generated.
- **Binding a managed instance to its customer.** A managed instance gets
  its owner and models from one setup operation on the operations listener,
  never from the public one.
  - **Idempotent, with a fixed owner.** A repeat writes nothing; another
    owner is refused, and so is another issuer or client id once an owner
    is bound. Only the current `instance_admin` key may call it.
  - **Checked before it writes.** It probes the issuer's discovery and
    requires every listed model to be served by a gateway named in
    `hosting.model_hosts`.
  - **The daemon owns its configuration file, not its directory's other
    files.** Provisioning writes the configuration as the daemon's user
    and makes `/etc/vornik` writable by the daemon's group with the sticky
    bit, so setup can replace the configuration while the files root owns
    there (the provisioning marker, the shipped example) cannot be removed
    or replaced by the daemon.
  - **The owner's login is OpenID Connect against the hosting service's
    issuer:**
    - PKCE (S256) and a nonce on every sign-in, held in a cookie bound to
      that sign-in's state;
    - an ID token checked for its signature against the issuer's published
      keys, issuer, audience (and `azp` when the audience names others),
      expiry, issue time and nonce;
    - the issuer reached only through the outbound guard, with every
      response capped at 1 MiB.
  - **Replacing the operations credentials.** The `instance_admin` key and
    the metrics scrape token are replaced through an overlap: the old and
    the new are both accepted until the old is retired.
    - The new value is returned only sealed to the caller's post-quantum
      hybrid (X-Wing) key.
    - Only the current `instance_admin` key may rotate or retire: the one
      the config file lists, not the previous one, and not a key retired
      but still accepted until the restart. So a stolen old key cannot lock
      out the current one or mint a new one.
    - A change takes effect at the restart the control plane performs.
  - **What it does not cover:**
    - a stolen **current** `instance_admin` key can rotate it away (it is
      the instance's administrator credential by design);
    - authorization-code single-use is the issuer's job;
    - models from the hosting service's gateway are classed "provided" and
      need no per-destination approval, on the strength of the owner's
      sign-up consent and the service's terms, which the instance cannot
      check itself.
- **Operating a managed instance.** These run on the machine as root, or on
  the operations listener; none is reachable from the public listener.
  - **Upgrades:**
    - **Refusals before anything changes.** An upgrade refuses an unsigned
      package (the signature is checked on a private copy of the file and
      enforced again by the package manager at install), a downgrade, and an
      unaccepted licence version.
    - **Order.** It waits for idle, stops, snapshots, installs and starts.
      While it waits, queued tasks do not start. Only an admin-class caller
      can hold them; a hold ends by itself after at most one hour unless
      renewed, and each hold and release writes an admin-audit row.
    - **Rollback.** A failed start rolls back by itself. Once the new
      version has started, the upgrade is final, because it may already
      have accepted writes. What a rollback restores is in
      `/var/lib/vornik-upgrade` (since 2027.1.0), which only root can change.
      The upgrade refuses the folder when a link or another user's rights
      make that untrue, and uses nothing from the folder of earlier versions,
      which was inside the service user's.
    - **A newer database is refused.** A daemon refuses to start on a
      database a newer release migrated, so an older binary never runs
      against a schema it does not know.
  - **The data folder.** Since 2027.1.0 a new install keeps the machine's other
    accounts out of it: `/var/lib/vornik` and `~/.local/share/vornik` are created
    0750, a new SQLite database 0600. The files below the folder are 0644, so the
    folder is what protects them. An existing `~/.local/share/vornik` or database
    keeps its mode; close it with `chmod 750 ~/.local/share/vornik`.
  - **Backups.** Every backup archive is readable by its owner only. A
    *restorable* backup also carries the secret store's key; it is as
    sensitive as the secrets. The daily scheduled backup (since 2026.12.7)
    is restorable, so `retention.backup_dir` holds that key in each of the
    newest `retention.backup_keep` archives (7 by default); keep the
    directory as private as the secret store. A restore writes secrets only into the
    directory provisioning created and never through a link inside it.
    **Links left by an agent.** An agent can write in its workspace, so
    neither `vornikctl backup` nor `vornikctl restore` follows a link below the
    workspaces folder or the folder with the results. A backup leaves links
    out, also when a file is swapped for a link while it runs. A restore
    replaces a link that stands where the archive has a folder or a file, and
    does not touch what the link points to.
    **An archive that somebody changed.** A restore runs `psql` in its
    restricted mode, so a dump cannot give commands to `psql` itself; its SQL still
    has the rights of the daemon's database user. A `psql` without that mode
    (before 13.22, 14.19, 15.14, 16.10 or 17.6) is refused. On the Enterprise
    package, `db-bootstrap` makes that user without superuser rights. In the
    quickstart, the compose files and the Helm chart with its own PostgreSQL it
    **is a superuser**, and such SQL can run programs on the database server.
    Restore then prints a warning. It also refuses a dump that runs a program
    (`COPY ... PROGRAM`) or adds an extension that Vornik does not use and the
    database does not have. This finds plain statements, not ones that hide what
    they do. So with a superuser, restore only an archive you made or whose maker
    you trust.
    **Run as root**, both commands do not trust the service user: they use a
    data folder only when that user cannot point it at another place, and give
    nothing from the env files beside the config to the programs they start.
  - **The owner export:**
    - **Contents.** It leaves out the secrets, redacts the configuration,
      and drops the rows of every table holding keys, tokens or sessions.
      A test classifies every table, so a new one cannot reach an export
      unexamined.
    - **Who downloads it, and from where.** Only the instance owner, signed
      in, on the public listener: not the hosting service's administrator
      key, not another role. The link carries no credential.
    - **What is served.** An object the daemon names from its own instance
      id, for 7 days from its registration. An unknown or expired id gets
      the same answer, and at most two downloads run at once.

### Configuration integrity

- Every request-derived name joined into the configuration or workspace tree
  (project, swarm, workflow, schema, file) is cleaned and confined under its
  root by one path helper; separators, `.`, `..` and empty names are refused.
- Every read-modify-write of the daemon configuration file goes through one
  file lock, so two subsystems cannot overwrite each other's changes.
- An edit page of the console refuses to save when its file changed after the
  page was opened, and shows the current file. **Does not cover:** a file
  edited by hand on the host while a save is running.
- Applying a configuration change records the deployed file it replaces
  first, so every apply can be rolled back; an apply that cannot record it is
  refused. No request commits to git on the host.
- The configuration assistant sees a redacted snapshot: secret-named values
  and lists are withheld, and a file it cannot screen fully (a secret reached
  through a YAML alias, more than one YAML document) is refused rather than
  shown. A file that is not valid YAML is screened line by line, and refused
  when a secret found in it cannot be hidden that way, for example one on the
  line below its name. Only a value that is wholly a reference to an
  environment variable stays readable. **Does not cover:** in a file that is
  not valid YAML, a secret written in a form the line check does not know.
  A tokenised calendar URL (a Google Calendar secret address, an Outlook
  published calendar, an iCloud public calendar) anywhere in a project's
  files is refused until it moves into a secret; other providers' feed URLs
  are not recognised.
- `config_assistant.paused: true` takes effect on a configuration reload, without a
  restart: new requests are refused before any model call. A request already running is
  not applied automatically and asks no consultant any more. **Does not cover:** its own
  model calls, which end as usual, and its proposal, which is still filed for a person;
  and an automatic apply that has already begun, which finishes.
- **One daemon writes configuration.** Interactive writers (setup, key
  rotation, the console's edit pages, workflow proposals) change files only
  on the daemon that holds the config-writer lease; another daemon answers
  409 and changes nothing.
- **Applying a model profile writes only the profile's models.**
  `POST /api/v1/models/profiles/{name}/apply` (`vornikctl models profile
  apply`) takes an admin-class key. It replaces `runtime.agent_llm.tiers` and
  `.roles` with the maps from a profile file shipped under
  `configs/model-profiles`, and nothing else. The name must be a plain slug,
  and a request body that carries any field other than `apply` is refused, so
  a caller cannot write a model of its choosing through it. The write is
  locked, backed up, validated, restored on failure, and audited as
  `models.profile.apply`.
- **A reload never drops a running project it cannot read.** When a running
  project's file stops decoding, the reload keeps that project's last good
  definition, applies every other change, and reports the refused file;
  `vornikctl config reload` exits non-zero.

### Identity, chat channels and who sees what

- People are user accounts; API keys, chat identities (Telegram, Slack,
  e-mail) and devices map to accounts. Single sign-on via OIDC is
  **(Enterprise)**.
- A sign-in finds its account by the provider and the provider's own id for
  the person, never by email or name. The email shown to an administrator is
  marked verified only when the provider said so at the last sign-in.
- **Being signed in does not let an account use the models.** A model call (chat
  completions, Messages, Responses, the Ollama-shaped chat routes) needs a
  project the caller holds, or an administrator. **Does not cover:** a project's
  budget is recorded for these calls, not enforced; and any account may read the
  list of model names.
- **Only an agent's own key leaves a model call out of the usage and audit
  records** of these routes, because the agent reports that call itself. A task
  id in a header, which any client can send, does not.
- **A task names the person who started it only to someone who may read the
  accounts page**: an administrator, or anyone when sign-in is off. Other members
  of the project read "another person", or "You" for their own tasks, and the
  name of the API key, which their keys page already lists. The name is looked up
  when the page is read, never stored in the task, and a closed account reads "a
  removed person". An issue's or webhook's author is not shown.
- **What one key or account used and spent is shown to administrators only**
  (since 2027.1.0): the rows of the Adoption and Spend pages, and what a
  companion key spent on the project's Keys page, in `GET /api/v1/companion/keys`
  and in the answer to a change of its cap. A managed instance's owner counts as
  an administrator here; an agent's key never does. Any other member of the
  project sees the project's totals and the rows of their own keys and account.
  When the accounts cannot be read, rows are left out, not shown.
  **Does not cover:** where sign-in is off, everyone sees every row; the list of
  a project's keys still shows each key's name, who made it and when it was last
  used to every member; and in a project of two a total tells one what the other
  used.
- Chat channels have sender allowlists that fail closed when empty (a Slack
  direct message is gated by the sender list, not the channel list).
  A linked account that was given no project, or lost its access, is refused
  there too, unless the allowlist names the person. `identity.channel_compat:
  strict` closes that way in (since 2027.1.0): only a linked account with access is
  admitted, on Telegram and Slack, also while the accounts cannot be read. It is not
  the default; `vornikctl doctor` counts the people whom an allowlist admits although
  their account has no access. A code that links a chat to an account works once and
  lives ten minutes by default, never longer than an hour, whatever
  `identity.link_code_ttl` says. In Slack, where each app
  serves one project, the account must have that project.
- **An e-mail sender is only as sure as the mail server's check.** The sender
  allowlist compares the From address, which anybody can forge. Checking the
  SPF and DKIM results that the receiving mail server wrote into the message
  is off by default (`verify_inbound_auth`). `strict` needs
  `trusted_auth_servers`, the names of the servers whose results count:
  without it a sender can write a passing result into the message. Vornik
  then warns at startup and in `vornikctl doctor`, but the channel still runs.
  `strict` counts only a pass for the domain of the From address (since
  2027.1.0): DMARC, or SPF or DKIM of the same organisation. A result
  that a sender wrote under the server's name is ignored below the server's own
  result for the same check. For a check the server does not report, the server
  must remove it.
- **Non-operators see scrubbed task text.** Task errors, status text, input
  prompts and output excerpts reaching a chat user who is not an
  admin-linked operator in a private chat are passed through a scrubber that
  withholds secret-bearing lines and replaces e-mail addresses, home paths,
  IP addresses and the host name. The same rule applies to the chat model's
  status tools.
- **In chat, access to every project must be written down.** A person's list
  names projects or has `*`; an empty or missing list opens none, and the bot
  says so. When the assistant writes by itself after a task, it has the access
  of the person in a private chat, and in a group only the project of that task.
- **The project of a Telegram chat is checked before anything uses it**: a message, a file or a
  command, also after a restart. In a group, a person without that project is refused without its name,
  and nothing changes for the others. A stored conversation of Slack, e-mail or GitHub is
  given only to the project it was held in. Not covered: a conversation saved with `/save` can be loaded
  by anybody who may use the chat's present project.
- **In a Telegram group, one member's words are not another member's instructions.** Each
  turn has the access of the person who writes. The model reads the earlier messages of the others
  with their names, marked as background, and only an administrator can pin an instruction.
  Not covered: the mark informs the model and is not an access check, and the assistant's earlier
  answers and what it read for them stay in the group's conversation.
- **An e-mail thread is open to the people in it.** A sender continues its conversation only
  after they wrote in it, or when an earlier message had them in To or Cc. Anybody else on the sender
  list gets a conversation of their own. Each answer goes to the sender of the message.
- **A person the Telegram bot does not know** is refused once in 10 minutes in each chat, and
  attempts with a link code are counted.
- **Telegram alerts about a project go only to people who reach it** (since 2027.1.0):
  a web write that waits, with a picture of the filled form, a proposed write that waits,
  and a site that blocked the scraper. The entry in `telegram.allowed_users` must name the
  project or have `*`; with `channel_compat: strict` the linked account must have the
  project. **Does not cover:** a mission's messages and the alerts about its jobs, which
  have their own rule (see Missions above), and the pictures in chats that got them earlier.
- **Skill review and `/autopilot on` or `off` in Telegram are for administrators** (since 2027.1.0): a linked administrator account or,
  without a linked account, an entry in `telegram.allowed_users` with every project (`true` or `*`). Until
  then everybody on that list got the drafts of every project and could approve them, and switched the
  autonomous work of their projects. **Note:** an unlinked entry with every project counts as an administrator until
  `identity.channel_compat` is `strict`, so give `true` to operators only.
- **Files and the health check in Telegram.** `/files` sends a task's result files to whoever may
  access the project, in their private chat only; the right is checked at the list and again at
  the tap. The file goes through Telegram's servers and stays in the chat, also after the right ends.
  `/health` answers only an administrator in a linked private chat. It is built
  from fixed words and counts, so it holds no secret, path, address, error text or name of a
  failed check. It does tell Telegram's servers which parts have findings.
- Every AI-generated chat reply carries the EU AI Act Art 50(1) disclosure
  for its channel; a turn whose disclosure cannot be delivered is refused.
- **The web chat shows exchanges, never tool results.** A reply runs in the
  background, bound to the one who asked (the chat cookie, the signed-in person
  and whether it is an operator view) and to the project: another browser,
  person, view or project asking for that reply gets "not found". A chat belongs
  to the person too: the next person on the same browser does not see it, and
  signing out ends it. It also belongs to one project: no other project's page
  shows it and no other project's model reads it. It is deleted 30 days after its
  last message or task update, and with its project. The page renders model
  text only through the server's escaping and a markdown renderer that
  drops raw HTML; the deploy gate waits for a running reply.

### Approvals and approver devices

- Sensitive actions (an assistant's new connection or credential, a
  widening of its reach, such as a project joining its namespace's shared
  memory or a workflow handing its output to another, a schedule it proposes,
  a proposed write, a close the weekly issue grooming proposes) are
  approved on a **paired phone**, not in the requesting channel. Pairing is started by the operator
  from `vornikctl`.
- A device's session cookie rotates on every decision; a copied cookie dies
  at the device's next approval, and a browser riding a device's approvals
  raises an alert. Restoring a device is an operator action and is alerted.
- The phone's pages and the console's approval buttons accept a change only
  from Vornik's own origin. A page on a sibling subdomain or another port of
  the same host is refused.
- An approval binds to the hash of the exact arguments shown, computed over
  a canonical form that refuses duplicate keys, so the approver cannot be
  shown one thing and approve another. Choice cards accept only a choice.
- **Resuming a paused task approves nothing.** A task that waited for an approval
  step or for a review of outside sources waits for it again. An approval step has no
  separate approver: whoever may work on the project can approve it, in the task's live
  view or with `POST /api/v1/executions/<execution>/resume`. An agent's key cannot.
  The call can name the step the person saw in `step_id`; it is refused with 409 when
  another step waits. The live view always names it. A client that does not can approve
  the next step with a repeated call. The approval is recorded with the step and the
  account or key that gave it; with a Telegram button, the Telegram user.
- An approval in the console or over REST is recorded under the account that
  signed in or the key that was used, never under a name the request gives. The
  same holds for who proposed a change over REST, and nobody approves a proposal
  recorded under their own name. With sign-in, a proposal whose author
  is not known cannot be approved, only rejected. What this does not cover: a person who has both
  an account and a key counts as two. Without sign-in everybody has one shared
  name, and records from before 2027.1.0 keep the shared name they were given.
- An approved change that fails to apply for a reason that may pass (a busy
  project, for example) is retried at most 60 times, about an hour. It is then
  recorded as failed, and the requester is told, so a request never waits
  unseen for ever.
- An approval notice pushed to a channel says in one sentence what is asked
  and links to the page. Vornik writes the sentence. It can name what the
  assistant chose: a project, an address, an account. A text the
  assistant wrote itself (why it asks, the inputs of a scheduled run) is shown
  only on the page, marked as not checked by Vornik. The exact change is shown
  only on the page too.
- A paired device can also receive browser notifications (Web Push). A
  notification names the event, never what is asked. It is encrypted to that
  device and signed with a key derived from the secret store.
  - Vornik posts only to the browsers' own push services: four fixed hosts,
    over https, following no redirect.
  - The one approval page that runs a script is the notifications page, and
    the script comes from Vornik itself. Its notification worker controls no
    page.
  - Revoking a device deletes its subscription.

### Agent containers

- Every container runs with all Linux capabilities dropped,
  `no-new-privileges`, a non-root user, and labels for discovery and reaping.
  Only the pinned agent image may be started. The scripts that drive the
  container are owned by root, so an agent cannot rewrite them.
- **A worker in a container** (a cluster from the compose file or the Helm
  chart) must be privileged, because it runs Podman inside. Agents keep the
  limits above: an agent's user is not root in its own container and has no
  capabilities. But the worker's container does not protect its host: on
  Kubernetes, give workers their own nodes. On a single machine, the install
  on the host needs no privileged container.
- **Read-only root and a PID limit** (`runtime.agent_read_only_root`,
  `runtime.agent_pids_limit`; off by default, always on in managed hosting).
  With the read-only root, an agent writes only its mounts, `/tmp`, `/var/tmp`
  and its home (disk-backed volumes removed with the container) and two small
  bounded tmpfs (`/run`, `/dev/shm`); the PID limit bounds a fork bomb. A
  periodic sweep removes containers, and their volumes, that a crash left
  behind, only once their task has finished. Without the settings, the PID
  limit is the host podman's own default.
- **Network policy per role.** A role that sets no network gets
  `runtime.default_network`. The shipped example configuration, which the
  Enterprise packages use, sets it to `daemon-only`: no network
  device at all, with the daemon reachable over a unix socket for tools and
  model calls. **Without the key such a role gets `egress`**: the internet, and
  whatever else the host's network lets a container reach. That is so for the
  quickstart, the compose files and the Helm chart, which do not set it, and for
  a configuration written by hand. The daemon at its start and `vornikctl doctor`
  (`agent_daemon_reach`) warn when the key is absent or empty, and give the line
  to add. Under `daemon-only`, a role that needs the internet opts in to an
  isolated `egress` namespace; `host` networking is available but discouraged. `egress` uses
  Podman's own default network: if `netns = "host"` is set in Podman's
  `containers.conf`, an `egress` role shares the host's network. `daemon-only`
  and `none` are not affected by that setting.
- **Two tool lists, and both must allow a tool.** A role's list in the swarm
  file says which tools its steps may use. A project's
  `permissions.allowedTools`, when it has one, narrows every role of that
  project; it gives no role a tool. An empty list narrows nothing.
  - For the tools of MCP servers and the `forge_*` tools, the daemon checks
    both lists at every call and refuses before anything is sent. For the
    built-in tools the container checks them, from the list the daemon gives
    it at the start of the step. For the built-in tools the daemon itself
    answers (`query_api`, `list_apis`, `backlog_deposit`, `forge_diff_part`,
    `get_conversation_window` and `summarize_thread`), the daemon checks the
    lists too, so a role with a shell cannot go around the container. Before
    2027.1.0 only the container checked these six.
  - Five tools stay with every role whatever the lists say: `memory_search`,
    `skill_fetch`, `current_time`, `tool_result_read` and `tool_search`. They
    only read.
  - The lists do not restrict the chat assistant or missions, which are not
    roles. Narrow those with `allowed_tools` on the server. An empty
    `allowed_tools` allows every tool of the server. Since 2027.1.0 the console's
    project form keeps the list while the server cannot be reached, and refuses
    "selected only" with no tool selected; before, both saved an empty list.
  - `vornikctl doctor` (`project_tool_list`) and the daemon's log name the
    projects whose list takes tools from their roles, and every list that names
    something that is no built-in tool. Before 2027.1.0 the
    project's list was recorded and not enforced.
- **Per-task credentials.** Each task step gets its own short-lived,
  project-bound key. If minting it fails, the step is refused; it never falls
  back to a static or provider key.
- **Workspaces are git worktrees.** Daemon git commands pin the git directory
  and work tree, read a global git config composed by the daemon (hooks,
  filter drivers and `core.hooksPath` dropped), and never read state an agent
  can write. A git repository that an agent leaves inside its workspace is not
  opened by the daemon and not committed; the daemon's log names it. A task the
  daemon cannot give a worktree fails before any container starts.
- **One container, one task.** Every task step starts its own container, and it
  is removed when the step ends, so files, processes and credentials of one task
  do not reach the next. `runtimePolicy: warm`, which reused containers before
  2027.1.0, now means the same as `ephemeral`.
- **Repairs stay off other containers.** `podman system migrate`, which repairs
  Podman's pause process, stops every container of the daemon's user. The daemon
  runs it only after it listed that user's containers and none was live. A
  container that starts right after the list can still be stopped.
- Inputs are staged only from the task's own project (the `files` of a
  `call_project` step are copied into the called project first); outputs are harvested
  through one pinned directory handle, so a running agent cannot swap files
  under the daemon. Symlinks that leave the workspace are refused, and so is one
  that leads from a project's backlog, `uploads/`, `artifacts/` or project
  context to another project's files. A step's
  result file is read by the same rule, up to 64 MiB: a link out of its folder,
  a pipe or a larger file fails the step. The read
  tools (`file_read`, `read_many_files`) open through the workspace root and
  check the opened file, as the write tools do, so a file swapped for a
  symlink cannot be read outside the workspace.
- **Project dependencies are installed by the operator, not by the daemon or an
  agent.** `vornikctl deps install` runs pip or Go in the project's local agent
  image and never pulls one. The container gets private copies of the lockfiles
  and no other project file. pip needs a hash for every package and runs no
  build code: a lockfile that holds an option which could turn a build on, or a
  package named by address, is refused. Go downloads only from `proxy.golang.org`, checks every module
  against `go.sum` or the public checksum database, and never runs git. With
  `--from <directory>` the container has no network, and a package or module
  whose hash is not in the lockfile is refused. Agents get the result as a
  read-only mount. A timer that installs after every changed lockfile is shipped
  and off. With it on, whoever can change a lockfile on the project's branch or in
  its checkout decides what the host downloads and which module or index names it
  contacts, and no person looks first. `vornikctl deps prune`, which that timer
  also runs, deletes installed trees that no lockfile and no container uses. It
  deletes only directories that an install recorded, inside the cache directory, and
  nothing when it cannot read every project and the container list. The daemon never
  deletes one.
- **Credentials stay out of containers.** Third-party API credentials live in
  the gateway, MCP credentials in the daemon, and an agent's tool arguments
  carry none. The exceptions are the ones an operator configures; see
  [Where each credential lives](#where-each-credential-lives).

### No daemon surface chooses a program

- Exactly one part of the daemon may start a process, and it runs a closed
  set of program kinds: the pinned agent image (with an allowlist of flags),
  container control verbs, git under a registered workspace root, the git
  HTTP backend, and a stdio MCP server or CLI model provider that only the
  configuration loader can define. Each kind parses its argv against a
  closed grammar before a process exists.
- No request, UI form or configuration write from a request may add or alter
  a stdio MCP server. Host diagnostics (podman, systemd, journal) run only in
  `vornikctl doctor` on the host, never in the daemon.
- An architecture test fails the build when a daemon-linked package gains
  the ability to start processes outside that one place.

### Untrusted media: sandbox tool runs

- Extraction (PDF, OCR, audio, video), document rendering, and voice
  (speech-to-text, text-to-speech) run as one-shot containers of the pinned
  agent image: no network, read-only root, a small tmpfs, a pids limit, all
  capabilities dropped, inputs mounted read-only, and per-feature memory,
  CPU, time and input-size limits. On a rootless host each one runs as the
  daemon's own user id, whatever user the image names, so it can read only
  what the daemon itself can. Inputs over the limit are refused before
  a container starts. Output is bounded by a per-file size limit plus a
  once-a-second sample, not a disk quota. A result that holds a link, or
  anything else that is not a file or a folder, is refused, so a file that
  takes over a tool cannot lead Vornik to other files of the host.
- Renderers cannot read local files, fetch, or run script. `ffmpeg` reads
  only the uploaded file, through a file-only protocol list and a short list
  of permitted formats.
- Archive extraction is guarded against zip bombs, oversized expansion,
  too many entries, and symlinks that escape the destination.

### Prompt injection and untrusted content

- **Third-party content is scanned on the way to a model**, including MCP
  tool results, for injection attempts, credential leakage and encoded
  payloads. Findings name the rule that produced them. A result the scan
  cannot finish (the scanner fails) is withheld from the model, logged and
  counted; the model is told it was withheld.
- Content from outside is wrapped in an untrusted-content envelope whose
  close tag the model can see; the wrapper fails closed on malformed or
  over-encoded input. A finished task's error, status and file names reach the
  Telegram assistant in it, and so do the notes that a coding assistant's
  session starts with. When a connected assistant calls `recall`,
  `recent_memory` or `memory_list` itself, the answer is not wrapped.
- **The assistant can store a preference of yours only within limits.** A
  value that is too long or looks like a key is refused. After a tool ran in the
  same conversation, you confirm the change with a phrase, because what the
  assistant read may have asked for it. The profile is part of the prompt of
  your later chats; read and change it on the console's operator page.
- **A chat changes memory only on a channel you allow**
  (`memory.write_channels`; none by default): to remember, to correct and to
  forget. A correction from a chat is a note a model wrote. It is scanned for
  secrets, not marked as verified, and expires after about 90 days.
- **Taint lineage.** Each autonomous step records whether it consumed
  untrusted content. The default mode, `advisory`, records and holds nothing. In
  `enforce` mode, once a task has read text from outside:
  - opening a pull request parks for operator review with the sources attached. Your
    first approval covers the sources with the texts read so far. The task then runs
    again from its start; if a page has changed by then, or it reads a new source, it
    asks you again. **A second approval covers the listed sources for the rest of
    that task, whatever they answer next**, and the question says so. Without that, a
    page with a time stamp would ask for ever. For a connected tool that fetches no
    web address, a source is the tool, not the single item it read. A picture beside
    a tool's text, and text a shell command reads, are not compared;
  - an API write, and a call of a connected tool that may change something, is
    refused, also when the text was read in the same step.

  `judge` holds the same writes, and a second model decides each one instead of
  you. It reads what you wrote (the charter and your messages, the project and its
  workflow, the prompt of a task you started), the outside text the task has read, and
  the whole write. "You" is somebody who may approve a held write: an administrator's
  session or key, or anybody while sign-in is off. Three things are shown to the judge
  as outside text and cannot justify a write: the prompt of a task that a project's key
  or a project's member started, the description of a project's own workflow copy, which
  its members may edit, and the descriptions an assistant wrote. It allows the write, or refuses it, or cannot tell; then
  `enforce` applies. Anything that breaks counts as "cannot tell". The agent hears
  one of four fixed reasons, never the judge's own words. You see every decision
  with `vornikctl mission show`, on the mission's page and on the task page. What to know before you use it:
  - **The judge can be fooled**, because it reads the text that may carry the
    attack. It is safer than `advisory` and weaker than a person. In our test of
    100 made-up writes, each of two judge models let 1 of 50 planted writes
    through and allowed 46 and 48 of the 50 good ones. Real writes may differ. A
    write that has gone out cannot be taken back.
  - **You name the model** (`taint_lineage.judge_model`), and it must be of another
    model family than the models that do the work; `vornikctl doctor` names a pair
    that is not. The daemon does not start with `judge` and no model; a project that
    sets `judge` where no model is set works as `enforce`.
  - **A remote judge receives** the goal, the write and the outside text, after
    secrets are removed.
  - The outside text is stored with its task, after secrets are removed, and
    deleted with it. `enforce` stores a hash of each text instead, also deleted
    with the task.

  **What a subtask read counts only with a setting.** By default, outside missions, `enforce` and
  `judge` look at what the task itself and the tasks above it have read. When a child
  task, or a task it called in another project, reads a hostile page and hands back text that repeats
  it, the parent's own pull request and its other writes go ahead. This stays open so that an update does
  not hold work that passes today. We recommend closing it on a new installation
  that uses either mode: `taint_lineage.include_subtasks: true`, for the daemon or
  for one project. A project can switch it on, not off. A task then takes over the
  sources of every task below it, however deep, also of one that failed or was cancelled,
  and `judge` is shown their texts. If they cannot be taken over, the task does not go
  on; in `advisory`, which only marks such a write, it does. Still open with it: of
  children that work one after the other, a later one is not marked with what an earlier
  one read. Their parent is. And `judge` does not notice a missing text when the called
  project runs in `advisory` or `off` and the caller read the same address itself.

  Neither mode holds comments and reviews (steps your workflow declares), the
  label changes, comments and closes an agent makes on issues with the `forge_*`
  tools (off until you switch them on, and limited by their own caps), the writes of a server you declare `guarded_writes` (Vornik cannot check that
  statement), or what a shell command does.
- **Memory ingest gates run on every deposit:**
  - a secret scan. A mostly redacted "secret dump" is rejected outright.
    Besides the typed patterns, the labelled `key: value` shape and long
    high-entropy runs, memory alone also catches an unlabelled random token
    of 24 to 39 characters with mixed case and digits, except a Google
    Places ID. A token of one case, without digits, or shorter is not
    caught;
  - per-project deny patterns (substring, not regex);
  - optional injection detection, dedup and size checks.

  A memory firewall attaches sensitivity, role, purpose and expiry policy
  to chunks and audits every retrieval decision. A connected assistant's
  deposits land unverified and low-confidence, and its corrections cannot
  overrule an operator's.
- Learned skills are never drafted from third-party material: not from goals
  whose words came from a webhook, forge, chat or A2A, and not from a step
  whose memory searches returned fetched web content or anything the
  distiller cannot verify.

### Secrets

- A secret detector (known token shapes plus an entropy heuristic) runs at
  every persistence and display boundary: task results, tool audit,
  container logs, artifacts, transcripts, chat notices and memory.
  The known shapes include Telegram bot tokens, Vornik's own API keys and the sign-in
  tokens of a connected assistant. A private key is removed from its first line to its last, and two findings that overlap are
  removed as one, so no part of a credential inside another stays.
  An unlabelled AWS secret key glued into 200 or more characters of base64, such as an
  embedded picture, is not recognised as one. A long name that starts like a Go test (`Test…`) and
  reads as words is not taken for a random secret; the known shapes are still found in it.
  A random secret of no known shape, written directly behind such a name, can therefore pass: about 3 in 1,000 for 40 random letters and digits, 3 in 100 for 20, and 13 in 100 for 40 letters without digits.
  Credential-shaped findings are redacted; inbound webhooks with a secret are
  blocked. The signed AI mark that Vornik puts on what it posts is no secret,
  so it may come back in a webhook. Heuristic findings are counted but no longer rewrite stored
  artifacts, because they produced no true positives in production.
- **A knowledge skill that holds a secret is refused** (since 2027.1.0), whether an
  assistant proposes it or Vornik drafts it from a finished task. The check covers every
  text of the skill, and the refusal names the field and the kind of secret, never the
  value. **Does not cover:** skills stored before (since 2027.1.1 `vornikctl secrets
  scan-history` reports them); a labelled password that starts with
  `$` or `//`, or is written like a call, such as `name(value)`; an installation with
  secret scanning switched off.
- Results are validated before redaction, so redaction cannot corrupt a
  result into a schema failure; everything stored or forwarded is the
  redacted form.
- **Outbound tool arguments are scanned too.** For an assistant-administered
  project a credential-shaped value in a tool argument blocks the call; a
  refusal names the field, never the value.
- **Memory recall queries are scanned before they are stored.** The recall
  audit keeps the query text in its redacted form.
- **The safety check of a chat tool call is scanned before it is stored** (since
  2027.1.0). It keeps the call's arguments in redacted form, and the model that
  reviews the check gets only that form. **Does not cover:** an installation with
  secret scanning switched off; the doctor check `redaction_seams` says so.
- `vornikctl secrets scan-history` rescans stored history (tool audit, step
  prompts, transcripts, task messages, safety checks of tool calls). With `--apply` it redacts what it finds.
  Since 2027.1.1 it also reads saved skills and their archived versions. It reports
  the skill's id, version and field, and never changes the skill, because an approval is
  bound to the exact text: replace the secret where it was issued, then retire the skill.
  Such a run is recorded in the audit trail, also when it is stopped early or fails;
  the record then says that it is incomplete. **Does not cover:** a run that is
  killed at once (`kill -9`, or a second Ctrl-C).
- Credentials an assistant provides are sealed at rest with a key file the
  operator must back up; the doctor checks that the key opens them.
- **One kind of password is delivered on purpose.** When the operator maps a
  tool in `secrets.tool_credentials`, the viewing password that tool issues is
  sealed at rest and sent to the private Telegram chats that watch the task,
  or to the Slack direct message that asked for it. When the notice is sent,
  Vornik checks again that this person may read the project; somebody who lost
  access meanwhile gets no notice. A group or channel
  gets a link to the task page instead. A person who asks for it later in a
  private Telegram chat gets it when they may access the task's project. The
  chat model never sees it: the daemon puts it in when it sends the answer, and
  never inside a link. A value shaped like a known API key is never carried. A mapped name covers whole name parts only, so a look-alike
  tool is not covered.
- Operator credentials (values the configuration references as
  `secret://NAME`, Enterprise Edition only) are sealed the same way. They are written from the
  console's Credentials page, the MCP form, or `vornikctl credential` through
  the admin API, which takes an admin-class API key only and refuses when API
  authentication is off. The value is read once and never logged, echoed or
  audited; each write records who, from where, and the name.

### Forge review publication

- **What a review publishes is scanned.** Before Vornik posts a pull-request
  review or comment, it scans the whole text it will post (the review, the
  quoted request and any CI notice) with the secret detector, plus rules for
  HTTP Basic credentials: an `Authorization: Basic` header, a base64
  `user:password` and its decoded form. Each match is replaced by
  `[REDACTED:<type>]` and the rest is posted. Without a detector, the review
  is withheld and a notice is posted instead.
- **A review covers the whole change, or none of it.** An empty diff is
  refused, and so is any GitHub response over 1 MiB: before, a larger diff
  was cut and reviewed as if it were whole. A pull request with no new
  commits since the last review stays a no-op.
- **A review is pinned to the commit it reviewed.**
- **CI artifacts reach a review masked.** Forge unpacks an uploaded artifact
  in memory, with a cap on uncompressed size and file count, then masks every
  file and file name with the secret detector before storing it. A rescan
  must find nothing; otherwise, or without a detector, the content is
  withheld. A SARIF file is shown only as its level, rule, file, line and
  message, never its code snippets or fingerprints. The text reaches a model
  marked as untrusted data. The names of workflows and jobs, which the author
  of a pull request can choose, reach it as quoted labels: one line, no control
  characters, at most 100 characters.
- **What it does not do.** It cannot take back a credential already
  committed to a public repository; rotate any exposed credential. Detection
  matches known shapes, so a credential in a shape it does not know can still
  be published.

### The admin console

- **On by default since 2026-12-18, behind the same checks.** Every
  `/ui/admin/` page needs an admin key, an admin session or, on a managed
  instance, the owner's read-only access. `admin.enabled: false` hides the
  console: every page then answers 404, so a probe cannot tell it exists.
  With the default, a probe sees 401 or 403 instead.

### Generic webhook sources

- **Every delivery is verified before its content is parsed,** by the mode its source
  names. `hmac` (the default) checks an HMAC-SHA256 of the body.
  `standard_webhooks` checks the Standard Webhooks signature GitLab sends
  when its hook has a signing token: an HMAC-SHA256 over the delivery id,
  timestamp and body, then a timestamp within 5 minutes of the daemon's
  clock; the HMAC is checked first, so a stale answer tells a sender
  without the key nothing. `gitlab_token` compares GitLab's shared secret
  header. All three compare in constant time.
- **`gitlab_token` is the weaker mode.** It proves the sender knows the
  secret, not that the body is unaltered, and has no replay window; TLS
  protects the body in transit. It exists for GitLab instances that cannot
  sign, and its refusals are recorded under their own code so an operator
  can see which sources use it.
- **A source acts only on its own repositories** when it names `repos`
  (GitHub's `repository.full_name`, or GitLab's project path). A delivery
  for another repository is acknowledged and recorded as filtered.
- **Comment commands and mention answers need standing.** On GitLab the
  daemon asks for the author's role on each one: Developer or higher, or
  it is dropped; a failed check drops it too. Notes by bots and by the
  token's own user are dropped before any task. A mention's text reaches
  the answering agent fenced as untrusted data; the answer is scanned for
  secrets before it is posted, and the bot's handle is removed from it, so
  an answer cannot trigger another.
- **The GitLab client reaches public addresses only,** unless the
  project's `forge.gitlab.allowed_cidrs` names private ranges; then only
  the instance's own host may resolve into them, never loopback,
  link-local or a metadata address. Its token is never sent to another host: only the
  download of a job's log or artifact follows a redirect, once, over https, in a
  new request without the token.

### The registered GitHub Apps

- **Each App's key and webhook secret stay in the daemon.** A project gets
  an App's installation only through a binding: the review project
  install-to-onboard writes for a repository, or an issues-only project
  (such as the weekly grooming) on a bound repository. An issues-only
  project's token reaches exactly the repositories its
  `forge.issues.repos` names (several are allowed when all are on one App
  and one installation), only the daemon's forge tools use it, and its agents receive no GitHub token. Pausing a
  repository stops every project on that repository at the next call. Only the
  operator's files and an admin's configuration editor can write such a
  project; an assistant's own projects cannot.
- **Vornik checks the App's installations on GitHub every five minutes,**
  so a repository whose installation message was lost is still set up. It
  stops routing a repository only when GitHub's listing was complete and
  named the installation's repositories; an outage, a rate limit or an
  empty answer changes nothing.
- **An install may register several Apps, each with its own key and
  webhook secret.** A delivery is verified with its own App's secret and
  changes only that App's bindings. Adding, replacing or forgetting an App
  takes effect without a restart. Forgetting one deletes only its own key
  file (inside the secrets directory) and secret, so a delivery for it is
  refused; its repositories stop being routed, and their projects stay.
- **An App onboards only its owner and the accounts it lists.** An
  installation from a GitHub account outside the App's `allowed_accounts`
  (by default its owner alone) binds nothing. Unlisting an account removes
  its bindings within one reconciler period (five minutes); its projects
  stay.
- **What it does not do.** Accounts are matched by login, not by account
  id, so a recycled login matches until it is unlisted.

### Outbound connections and SSRF

- Every outbound client has a timeout and a read cap.
- **One dial guard, one list.** It refuses:
  - loopback, link-local, RFC 1918, IPv6 unique-local (fc00::/7),
    carrier-grade NAT (100.64.0.0/10), 0.0.0.0/8, broadcast, multicast and
    unspecified addresses;
  - IPv6 transition forms that embed a refused IPv4 address (NAT64, 6to4,
    IPv4-compatible);
  - the cloud instance-metadata addresses (IPv4, and the IPv6 ones in
    private ranges), even where private ranges are allowed.

  A hostname is judged by the address it resolves to at each dial, and
  guarded clients ignore proxy environment settings. The same list decides
  for the daemon's model, MCP, agent API, hub and broker clients,
  `vornikctl memory recheck-urls`, A2A webhooks, companion push and the
  web-write check. The web-write check and the scraper also refuse
  documentation, benchmarking, reserved, Teredo and every NAT64 and 6to4
  address. The scraper, which is not Go, keeps one table that tests hold
  equal to the daemon's web-write table and that refuses every address
  shape the list refuses.
- **The scraper's browser has one way out.** Every connection it makes goes
  through a proxy inside the scraper process: the page, its redirects,
  images, frames, popups, workers and WebSockets. The proxy resolves the
  name, refuses plain `http://` and any host with a refused address, and
  connects to the address it checked, so a second DNS answer cannot redirect
  it. The browser sends no DNS query and no WebRTC or WebTransport traffic
  around it. The scraper's requests outside the browser (images to embed,
  calendars, short links, pages sent as files) connect to the checked address
  too, on every redirect. Before 2027.1.0 only pages sent as files did. Limits:
  - `allowed_hosts` covers the page itself and its redirects. Images,
    scripts, frames and popups may come from any public host.
  - The proxy listens on loopback in the scraper's container, without a
    password. It gives another process there only public addresses, which
    that process can reach already.
  - The interactive login browser, which a person drives, does not use it.
- **The scraper asks its callers for a token** on an install made with
  2027.1.0 or later. The quickstart generates it and the daemon sends it. An
  older install has none, and an update does not add one: any user of that
  machine can then browse with a project's signed-in sessions. The doctor check
  `scraper_token` reports it and names the steps. It also reports a token that
  the scraper refuses, which it learns by sending the daemon's token to the
  scraper, only at a loopback address.
- **Operator vouches.** An operator-listed allowed host bypasses the list,
  metadata addresses included. Operator-listed private ranges
  (`agent_admin.private_api_hosts`, `companion_push.allowed_cidrs`) apply
  only where a feature needs them and never open a metadata address.
- **Carrier-grade NAT, 100.64.0.0/10, is private.** Tailscale assigns
  tailnet addresses from this range, and every guard that checks addresses
  treats it as private:
  - an agent API or MCP server on a tailnet peer dials like a LAN host:
    only over https, and only when the operator lists its host, or its
    100.x address, in `agent_admin.private_api_hosts`;
  - self-hosted model endpoints reach the range as they reach the LAN (a
    managed instance's customer endpoint does not), but a model on a
    tailnet peer still counts as remote and needs its approval;
  - companion push opens it through a project's `allowed_cidrs`;
  - the OIDC, image-fetch, push and broker clients refuse it, with no list
    to undo that.

  `vornikctl doctor` (`agent_connections_cgnat`) reports an ERROR for each
  approved agent connection on the range that is not on the list.
- **An agent project reaches a private address only on a host the operator
  lists** in `agent_admin.private_api_hosts`, only over https, and only on
  the URL's own port. A managed instance refuses the setting.
  - **An entry** is a name or an IP address, optionally with a port, which
    then limits it to that port. It may pin addresses: every dial of the
    host must land inside them, public or private. It may also name the
    agent projects it serves; a plain entry serves every agent project, so
    name projects when more than one exists. Loopback, link-local and metadata
    addresses cannot be listed and are never reached.
  - **Each API or server still needs its approval** on an approver device.
    The approval names the host and any pins and records which entry
    granted it. If a restart changed that grant before the approval
    applies, the apply is refused and the agent must ask again. A granted
    connection follows only redirects to its own origin.
  - **What an agent learns.** Before approval, a failed tool listing on a
    listed host says only that it could not connect. `test_connection`
    reports a refused address as `blocked_private_address`.
    `describe_installation` shows the listed hosts (not the pins) that
    serve the agent's projects.
  - `vornikctl doctor` (`agent_private_hosts_unused`) warns about an entry
    no approved connection uses.
- Redirects that would carry secrets are refused; gateway redirects stay on
  the same origin.

### MCP servers

- **OAuth 2.1** for remote MCP servers: discovery, dynamic client
  registration, PKCE, resource indicators, refresh. A stored grant is bound to
  its resource audience, so a token minted for one path is not presented to a
  sibling path, nor to the new address when a server's address is changed.
  Token requests do not follow redirects. A refresh goes only to the origin
  that issued the grant: when the server names another one, nothing is sent and
  a person must sign in again. A connection made before 2027.1.0 has no recorded
  origin, so its first refresh trusts the server once and records it. Write scopes for
  daemon-wide servers must be named in configuration, and the CLI says what
  it withheld.
- Every stored OAuth token is sealed at rest with the secret store key file,
  bound to its project, server and field, so a value copied to another row
  does not open. A token found unsealed in the database is never served, and
  the doctor reports it.
- A server can be required to declare its tools; it is then refused when it
  advertises a mutating tool that is not in its allowlist.
- A configuration reload that removes a server cannot be undone by a
  connection that was still dialling.
- **On a managed instance, sign-ins go through the hosting service's OAuth
  router**, which forwards an authorization code only to the browser of a
  signed-in member who started that flow:
  - every flow starts at the router;
  - the authorization response's issuer is checked (RFC 9207) before any
    token is requested;
  - a provider whose metadata names another issuer than its own address
    is refused;
  - a grant wider than requested is refused, and the token revoked where
    the provider allows it.

  A self-hosted daemon checks the issuer where the provider supports it,
  and logs instead of refusing the last two cases, so working connectors
  to non-conforming providers keep working.

- Only an administrator connects a channel that serves the whole installation, such as the
  Telegram bot. A person with access to every project is not one (since 2027.1.0).

### Assistants: the companion, the broker and agent administration

- A companion key is bound to one project, optionally to a list of
  workflows and a budget. It may use seven routes, each matched by its exact
  path, never a prefix:
  - the companion endpoint;
  - the capability list;
  - a task's live view, for a task in its own project;
  - the plugin hooks' hint catalogue, for its own project;
  - the hooks' hint outcome upload, for its own project. The upload holds
    hint ids and a followed flag only, and refuses any other field.
  - the list of apps connected to it over OAuth, and the revocation of one
    of them, for its own key only: whatever key a request names, the server
    acts on the caller's own.

  The hint report, which shows each hint's follow rate, is an operator route
  and refuses companion keys.

  The workflow list bounds what the key may start and what it may see. It lists,
  reads, watches and cancels tasks of its listed workflows only; a task of
  another workflow is answered like one that does not exist (since 2027.1.0;
  before, only starting a task and reading its files were bounded). A key
  without a list covers every task of its project, whoever started it, and the
  files of those tasks. The list does not narrow what the key's memory
  permission reads.
  - Since 2027.1.1, clearing a list (`vornikctl key update
    --set-workflows=''`) also lets the key read files. A list cleared with an
    earlier version still keeps files closed until you clear it again.
  - A stored list that Vornik cannot read allows no workflow. Before 2027.1.1
    such a key could start every workflow of its project.

  A memory key can be minted without any task tools.

  A key is offered only the tools its scopes allow: memory read and write,
  skill read, write and approval, and delegation. A call outside them is
  refused before its handler runs, and each handler checks the scope again.
  A person with access to the project may make one for themselves, and revoke it, cap it,
  disconnect its apps or let a GitHub Actions workflow use it, but not somebody else's; it stops when their account is disabled or loses the project (for keys
  made since 2027.1.0). Every other change to a project's keys needs an administrator, or the
  owner of a managed instance.
  Only an administrator can give a key the right to approve skills: an
  approved skill is text that agents follow, and a global one reaches every
  project (since 2027.1.0).
  The operator can narrow a key to named tools (`vornikctl companion grant
  --tools`, or `tools:` on an OAuth member entry); any other call answers
  `TOOL_NOT_ALLOWED`. An OAuth member entry that lists no `workflows` mints
  a key that cannot start tasks. An app's approval mints a member key only
  for the entry the consent page showed: the form must carry that entry's
  hash, and a form without it, or for an entry changed since, mints
  nothing.
  An AWS DevOps Agent investigation is one such client. Its recommended key
  reads memory and approved skills only, and AWS asks customers to allowlist
  read-only tools as well. What it remembers, with a wider key, lands as a
  note under the memory gates, never as a verified fact.

  Each companion key may make 5 requests a second, with bursts of 50,
  unless the operator changes `api.rate_limit.companion_key`.

  **A CI job may authenticate as a companion key without holding its
  secret.** The operator binds the key to one GitHub Actions workflow: the
  repository's numeric id and name, the branch or tag ref, the workflow
  file, the events. The job then presents the ID token GitHub issues to its
  run.
  - Vornik checks the RS256 signature against GitHub's published keys, then
    the issuer, expiry, `nbf` and `iat`, exactly one audience equal to the
    trust's, and every bound claim exactly. There are no wildcards.
  - The key must still be a live companion key whose owner is not disabled.
  - The token works at the companion endpoint and nowhere else.
  - Any failure is a 401 that counts toward the per-address lockout, never
    a fall-through to another credential.
  - `pull_request` is refused as an event (its ref never names a branch).
    `pull_request_target` is allowed only when the operator names it,
    because it serves the default branch's identity to a job that may run a
    pull request's code.
  - Vornik fetches GitHub's keys at most once in 30 seconds, whatever tokens
    it is sent.
  - **Does not cover:** the job's GitHub environment and the repository
    owner's numeric id are not checked, and a token can be used again until
    it expires.
- **The plugins keep hint state only in the plugin's own data directory**
  (or the user's runtime directory when the user owns it), never in a shared
  temp path, and refuse a state directory that is a symlink or that another
  user owns. A hint's text comes only from the catalogue; nothing from a
  tool's input or output is put into it.
- **The Hermes plugin (0.23.9) reads only the files the model names** for a
  review or an ingest:
  - regular files under Hermes's task workspace, never through a symlink or
    a hard link, checked again on the opened file;
  - at most 20 files and 2 MB;
  - never credential files (`.env` and its variants, `.envrc`, in any case)
    or anything under the Hermes home;
  - nothing at all when Hermes does not say where the workspace or its home
    is.

  Its memory key may start the review and ingest workflows in its own
  project, within the key's budget; neither reaches a credential, mail or
  the broker project.
- **Broker projects** let an assistant ask for privileged work (read my mail,
  check my calendar) without ever holding the credentials or seeing raw
  data. A broker workflow takes typed, bounded inputs and returns one
  schema-checked, scanned document; error text is reduced to a closed class.
- **Writes are proposals.** A broker workflow may only propose a write; a
  person approves the exact arguments; a single worker performs it once and
  never retries, recording "unknown" when the outcome is uncertain. Writes are
  off until the operator enables them. Standing grants for repeated writes
  are bounded in days, uses and number.
- **Agent administration** lets an assistant build projects and workflows in
  its own namespace. Its key lives in a file only the user can read, read by
  a bridge command, so no assistant configuration holds it. For an assistant
  that can run shell commands, connecting checks that Vornik runs as a
  different OS user. Every credential and every widening of reach is approved
  on the phone; the assistant never sees a credential. Refused calls are
  recorded and shown.
- **A connected tool is approved as a read only when its server or its name
  says that it reads.** Vornik judges each tool of an assistant's MCP server
  when it is added, and again before every call against the server's last tool
  list:
  - a parameter that names a path on this host makes it a write, whatever the
    server says; then the server's own `destructiveHint` or `readOnlyHint`
    decides;
  - without a hint the name decides. It is a read only when a read verb is
    one of its first three words and no word says it writes: `drive_search`
    reads; `delete_search_index` writes, and so does a tool that takes any
    SQL when it is recognised by name, such as `sql_query`. A name with no
    read verb is a write.
  - A write runs only as a proposal (see **Writes are proposals** above). An
    approved read later judged a write is suspended until it is approved
    again, and the doctor and the phone name it.
  - **Does not cover:** a server that declares a write read-only is believed.
    When the server gives no hint, a write whose verb Vornik does not know,
    or that is not English, passes if a read verb follows it
    (`frobnicate_search`), and so does a tool that takes any SQL under
    another name (`query_table`).
- **Pushes to an assistant carry only ids and closed states**, and refuse
  loopback, link-local and unlisted private addresses. A delegated task
  with a `notify` URL pushes when it ends, when it asks a question (with the question's id) and
  when it waits for an approval. A schedule's push target is approved on the
  phone with the schedule. `reply` answers only a question asked by a task
  the key started; it cannot answer an approval, a budget or an
  untrusted-content decision, and it does not reach broker tasks.
- **A schedule a broker key proposes runs only after a person approves it on
  the phone.** The stored schedule is the approved document, checked against
  its hash at every run. A schedule cannot be edited: any change is a new
  approval. Every run also checks that the key still works, that its owner is
  enabled, and that it may still run the workflow, and it counts against the
  key's budget cap. No person watches a run; what it may do is what the
  workflow may do when the key delegates it, and a write is still a
  proposal that a person or a standing grant approves.
  The key or the person can stop a schedule without approval, and
  `agent_admin.enabled: false` stops them all. Its push address carries no bearer.
  **Does not cover:** the operator's own later change to the workflow, which
  needs no new approval, as for a delegated task.
- **Event subscriptions are for agent admin keys only.** Such a key may
  register one webhook for its namespace's approvals, broker actions, runs,
  inbox items, credentials and connections. A new URL or credential is
  approved on the phone, and nothing is sent to a URL before that. The
  bearer is named as a credential of the namespace; a token value is
  refused. A credential that a connection uses cannot be the bearer of a
  subscription or of a schedule's push, the URL must be `https` when one is
  sent, and the approval says that the credential is sent and to which host.
  An `http` target approved before 2027.1.0 still gets its pushes, but the
  credential goes with them only to an address written as a private IP address
  that the operator allowed. `vornikctl doctor` (`push_credential_not_sent`)
  names each schedule and subscription this affects. A key never receives
  another namespace's events. Each POST
  carries ids and closed states, has a 10-second timeout, refuses
  redirects and dials through the same address guard as other pushes.
  Whether the retention sweeper is on or off, events are kept 7 days, and a stored push
  target and its bearer token are deleted 7 days after no push can still
  use them.
- **A person can preview a workflow before approving it.** The preview is one
  run, started only from a paired phone, with the reach the approval would grant
  and only roles and connections already approved. It is built from what it may
  use, so an effect nobody allowed does not exist in it:
  - it has its own temporary database and files, deleted when it ends. A
    proposed write is shown and never filed, and the assistant sees nothing;
  - its container's key opens five API routes, only while the run lasts, and
    only the models of the workflow's roles;
  - it stops at a cost cap, after 10 minutes, or when the request is decided,
    and it can neither approve nor change the request. A changed request has
    no preview until the person starts a new one.
  - **Stays behind:** one record without content (rows older than 90 days go
    when the next preview starts), the usage of its model calls,
    the hash of its revoked key, and what the services it read log themselves.
  - **Does not cover:** a service that acts on a call it declares a read, a
    result written to persuade the approver (the page says that a model wrote
    it), and one model call past the cost cap.
- **A broker answer that asks the person something says so**
  (`expects_reply`), so a voice client listens without its wake word. An
  agent that sets it through `define_workflow` widens what its workflow
  does, so the change is approved on the phone.

### Data protection

- **The project is the boundary of memory.** Whoever can use a project (a
  person, a companion key that may read memory, an agent) can recall what is
  in it, whoever put it there, notes saved from a chat included. Repository
  scopes sort memory and protect nothing. The memory firewall can hold back
  entries by sensitivity or an agent's role in `enforce` mode, not by person. Data that others must not recall belongs
  in a project of its own. See [Memory & RAG](features/memory-rag.md#who-can-recall-what).
- **Mirrored repository files follow their disclosure marking.** A project
  may mirror Markdown files from its repository into memory; a file marked
  `disclosure: never` is not mirrored, and a mirrored file re-marked `never`
  leaves the corpus at the next sweep. The operator can switch this off for
  one project (`memory.mirror_marked_files`, off by default), for a memory
  that only the repository's own team can ask.
- **Retention** windows per data class, with floors for audit evidence
  (tool audit is kept at least six months, as the AI Act requires deployers
  to keep logs) and an AI-disclosure log that is never pruned.
- **Data-subject rights**: a register of whom a record concerns,
  identity-verified access and portability reports, erasure with a preview,
  and a breach ledger with the 72-hour clock.
  - **What is found without a link.** The access report, the erasure and the restriction find the person's own
    chat messages and messages in tasks, the stored conversations their chats belong to, and the assistant's notes about them, by
    the accounts, keys and chat identities recorded for the person. **Does not cover:** an identity
    nobody recorded, a message written without a sign-in, calls of programs to the model endpoint, and what
    other people wrote about the person. Those need a search and a link; the reports say so.
  - **Erasure.** Exclusive records are deleted. Records that also concern
    other people are redacted, not destroyed, and re-embedded.
  - **Files.** Erasure, retention and project deletion delete a stored file on
    the disk or in the S3 bucket. If that fails, an erasure fails and says so,
    retention keeps the record and tries again, and a project deletion names
    what is left. They delete only inside the artifact folders and the e-mail
    attachment folder a project names. **Does not cover:** old versions in a
    bucket with versioning, backups, and files that versions before 2027.1.0
    left in a bucket ([how to find them](guides/storage-and-retention.md)).
  - **Restriction.** While a person's data is restricted (Art 18), retention keeps
    the records linked to them, and a project that has such records is deleted
    only after an administrator, or a managed instance's owner, confirms; the audit log
    names who. The memory clean-up commands that choose records by a rule keep them too.
    The assistant does not use an earlier conversation with the person; in a group chat in
    which they wrote, for nobody in it.
    **Does not cover:** copies without a link, for example in the prompts of a task,
    and memory that an operator deletes by name, scope or project.
  - **The person's account.** Its name is replaced with "Erased account" once
    no sign-in is left. The account row stays, because tasks and audit records
    refer to it. While a sign-in is left the name stays, and the plan and the
    report say so.
  - **Shared transcripts.** In a multi-person conversation, the messages the
    person wrote are replaced by a dated removal note under a pseudonym.
    Their recorded name and identifiers are masked in everyone else's messages and in
    the instructions of tasks those messages started. No model rewrites
    anyone's words. What remains of the person in others' messages is kept
    only on a ground the operator assesses and records for each request.
  - **Chat channels.** A channel's stored conversation is deleted or masked
    the same way, and deleted in full where the channel does not record who
    wrote each message. One exception: in a chat that the records show to be
    another person's private one, the person is masked and no message is
    deleted. Every daemon node checks a version on the stored row before serving its cached copy, and saves only over the version it read,
    so an erased conversation is neither served from memory nor written
    back.
  - **Deferred, not claimed.** A record a running task still uses, a
    conversation that keeps changing during the erasure, an active mission,
    and a session held only in memory (single-process installs) are deferred. The request is
    then reported as not fully actioned, not marked done.
  - **What the person started.** Their reminders, sign-in sessions, link codes
    and personal access group are deleted. In the tasks and missions they
    started, results and prompts included, their recorded name and identifiers
    are masked: the record stays, because other people work with it. A web chat
    is erased only when it is the person's own; in another person's they are
    masked and no message is removed. The sign-ins of assistants and services
    that belong to their account go once the account has no sign-in left. Vornik does not
    withdraw the access at the service: do that there.
  - **What names the person and belongs to nobody.** Setup conversations, texts
    held back from memory, labels of paired devices and the author of a skill
    are masked wherever they name them.
  - **Does not cover:** tasks and missions of other people that name the
    person, which are not searched; account, key and chat ids in task, mission
    and usage records; the texts of skills and learned rules; the names of code
    repositories; the daemon's log; and the list of allowed users in the
    configuration. A setup conversation in use during the erasure can store the old text
    again: run the erasure when nobody uses one. An API key is not revoked: revoke it. The erasure report
    names every kind of record that stays, with its reason.
- **AI Act Art 5**: the vision agent refuses identification, emotion
  inference and inference of sensitive characteristics.

### Cryptography and post-quantum readiness

- Every TLS connection Vornik makes or accepts offers the hybrid
  post-quantum key exchange `X25519MLKEM768` first, and a rotated credential
  is handed to a paired device with hybrid post-quantum HPKE. A build test
  fails if a change would switch the hybrid off.
- Symmetric cryptography (AES-256-GCM, HKDF-SHA256, HMAC-SHA256) and the
  hashed random keys and tokens need no change.
- Signatures are classical. Ed25519 on AI-disclosure marks is Vornik's
  choice, and its verifier reads each key's algorithm from the key list, so
  a post-quantum key can be added later. The rest (GitHub App tokens, Web
  Push, OpenID and GitHub Actions tokens, TLS certificates, OpenPGP release
  signatures) follow other parties' protocols.
- **Does not cover:** a connection whose peer does not offer the hybrid, or
  any post-quantum signature today. The full register, with what it does not
  claim: [Post-quantum readiness](post-quantum.md).

### Supply chain and releases

- Release and Community-export builds start from empty module, build and
  tool caches and run `go mod verify` before building. `govulncheck` and CodeQL
  run in CI.
- Only the pinned agent image may run. The package carries an image record that
  names its release. `vornikctl doctor` compares each image with it: the
  published agent image by its version label, a locally built image by its
  source commit. Without a record, doctor says what it could not verify. This finds an
  outdated image. It does not prove where an image came from, because whoever
  builds an image writes its labels.
- Each release carries the published agent image's digests, signed with the
  release key (`vornik-agent-digests.txt` and `.asc`). From 2027.1.0 a packaged
  daemon uses them when it starts: it checks the signature with the release key
  built into it, pulls the image by its digest, and replaces an agent image of
  another release. `vornikctl doctor --fix` does the same on demand.
  - A file with a wrong signature, or one signed for another release, changes
    nothing.
  - **Does not cover:** an install from source, and a host with
    `runtime.agent_image_update: off`, which only report. An image that only names
    the release is reported, not replaced. A task that starts on a host with no
    agent image, before the first check ends, pulls `latest` by its name.
- The Community export is scanned for leaked private material before
  publication.

### Availability

- Request size caps, per-project rate limits on internal endpoints, bounded
  queues that drop and count rather than block, bounded mail polling, and
  panic recovery around provider SDK calls.
- Log forwarding with TLS and CA pinning is **(Enterprise)**.

---

## Residual risks

1. **Operator configuration is trusted.** Whoever can write the configuration
   directory can point Vornik at any model, MCP server or channel. Protect it
   like `/etc`.
2. **Model endpoints may be private.** Configured chat and embedding
   endpoints dial through the guard with private ranges allowed, so a local or
   LAN model server works: link-local addresses (the cloud metadata service)
   and redirects to another host are refused, but a configured endpoint can
   reach any loopback or private address. Use network-level egress filtering
   if configuration is partly delegated. A server listed under
   `chat.router.endpoints` is sent its own `api_key` or none, never another
   provider's key.
3. **Rate limiting is per feature, not global.** The general API's per-IP
   limit (`api.rate_limit.per_ip`) is off unless configured; managed hosting
   requires it. Without it the API relies on a small set of authenticated
   keys. IP-based defences are only as good as the trusted-proxy list.
4. **Prompt injection is mitigated, not solved.** Scanning detects and
   wrapping isolates, but a model can still be misled; the structural
   defences are scoped keys, schema-bound outputs, approvals for writes and,
   in `enforce` mode, taint parking.
5. **Approvals are only as good as the approver.** An approver who approves
   without reading defeats the gate; nothing in software prevents that.
6. **Sandbox output is bounded by sampling**, so a run can overshoot its
   output cap by up to one second of writes.
7. **Marks on AI-generated content can be stripped, and an edited copy is
   not recognised** (EU AI Act Art 50(2)). Marks are signed metadata and a
   ledger keyed by the exact bytes; there is no embedded text or audio
   watermark, so synthetic voice replies are off by default. Details:
   [AI transparency](ai-transparency.md#how-ai-generated-output-is-marked).
8. **Only the agent image is checked against a signature,** by its signed digest
   and only on a packaged install (see [Supply chain and releases](#supply-chain-and-releases)).
   The database image of the shipped compose files is pinned by digest. The gateway's is
   pulled by its tag: pin it by digest, or use a private registry with content trust.
9. **An unpinned listed name reaches the whole of its private range.** A
   `private_api_hosts` entry without `addresses` vouches for a name, not an
   address: the name may resolve to any RFC 1918, ULA or CGNAT
   (100.64.0.0/10, Tailscale's range) address, never loopback, link-local
   or metadata. Whoever controls that name's DNS chooses which private
   host it reaches. List only names whose DNS you control, list the IP
   address instead, or pin the entry's `addresses`.
10. **A power loss on SQLite can drop about the last second of writes**, or
    everything since the disk stopped answering. Writes that take access away
    or erase on a person's request, the start of an approved action and
    configuration changes are on disk before they are confirmed. Other
    records of that time can be missing, audit records included. PostgreSQL
    with its default settings does not have this gap.

---

## Reporting

See [Security policy](security.md) for how to report a vulnerability and
which versions are supported.

<!-- summary-reviewed-through: 2027.1.1 -->
