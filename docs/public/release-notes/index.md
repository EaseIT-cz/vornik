---
sources:
    - path: docs/release-notes
      sha256: d77cb6024d87b91faa04432cc660ea55af376183a3e46ca097a4f0c9d0971b87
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

## 2027.1.1 — Coanda

The first weekly fix release. It has fixes only: no new settings, no database migration.

### Upgrade requirements

None. If a project has a spending limit, check that it leaves room for the newly counted calls (below).

If your database is on another machine and `database.sslmode` is `verify-ca` or `verify-full`, run `vornikctl backup` once after the upgrade: it now checks the certificate too.

### Fixes

- **Backup and restore use the encryption you set for the database.** `vornikctl backup` and `restore` ignored `database.sslmode`: they checked no certificate and went on unencrypted when the server offered no encryption. This matters only when the database is on another machine. Until you upgrade, set `PGSSLMODE` to the same value before you run them. For `verify-ca` and `verify-full`, also set `PGSSLROOTCERT` to the file with the certificates you trust.
- **Setup waits for a local model to load.** "Test connection" and the first hello now give a model 3 minutes to answer, up from 10 seconds, and say that it may still be loading. A large model on your own computer is no longer reported as silent.
- **Five more kinds of model call are in the cost records:** autonomy's decisions, learning from finished tasks, second opinions on chat actions, diagnoses, and reminders written as text. They count towards a project's spending limit, so a project can reach it sooner. Only autonomy's decisions stop at a hard limit; the other four go on.
- **Model calls whose answer Vornik could not use are in the cost records too:** generating a swarm or workflow, AI Assist, the project setup wizard, the fix-it doctor and the explanation of a failed task. Where the call belongs to a project, it counts towards that project's limit.
- **A fix-it chat counts towards the spending limit of the project it is about.** Before, it stopped at that limit but never added to it. A chat about the whole installation counts towards none.
- **Also recorded now:** checks that a model answers, help for a connection of the whole installation, and the rewrite of a shared record in an erasure. They count towards no project's limit. An administrator sees them on the spend page.
- **The updater names roles that can no longer create tasks.** When the new version stops a role from creating tasks, the updater says so before it changes anything, and goes on. This works for updates that start from 2027.1.1 or later. After an update from an older version, run `vornikctl doctor`.
- **Assistants that administer Vornik are no longer told to read skills they may not open.**
- **An assistant that runs in a loop cannot flood your phone.** At most 20 of its setup requests wait for you at a time. The next one is refused, with a note to answer the waiting ones first.
- **You can change running work from the chat.** Say what should be different, and your message goes to the task; its next step follows it. The chat no longer cancels the task or starts a second one for that. If the last step is already running, it says so and asks whether to run the task again afterwards. Type the change: voice messages, forwarded messages and e-mails are not passed on.
- **Feedback about Vornik from the chat.** Ask the bot to report a bug, to ask for a feature, or how to send a fix. It gives you links to the public repository, with your words anonymised and a search for similar reports. Nothing is sent until you press submit on GitHub. The report names the version that runs.
- **A password or sign-in from your phone is no longer lost when Vornik is busy.** If the change you approved just before was still being applied, Vornik answered "Not stored" and you had to start again. It now waits up to 10 seconds for that change.
- **A mission no longer stops because its summary was too long.** It asks the model once more with the reason, and only then counts a failure.
- **An answer that breaks off is no longer taken for a whole one.** When the connection to Claude, Amazon Bedrock or a server with the Responses API closes in the middle of an answer, Vornik asks again, and the tool calls of the broken answer do not run. An answer that the provider stops for its content does not run tools either.
- **A database record is no longer stored twice.** When PostgreSQL saved a record and closed the connection before it confirmed, for example during a restart, Vornik sent it again.
- **Restore no longer waits for ever for a database that does not answer.** After 15 seconds `vornikctl restore` stops, names the address and says that nothing was changed.
- **Your phone shows hidden characters on the whole approval page.** Invisible characters and characters that turn text around are now written out in every text there, also in the reasons, the error of a failed change and the preview. Before, only some of the texts did that.
- **A pending task can be retried through the API**, as in the console. It answered "invalid state".
- **Finished tasks are closed after their 14 days also behind 500 others that must still wait.**
- **Long error messages in the console no longer make an address that the browser refuses.** They are cut at 200 bytes, never in the middle of a character.
- **Fewer false warnings in the log:** on SQLite about features that need PostgreSQL, and about a missing price for a built-in step such as `text.readability`, which costs nothing.
- **A key whose workflow list you clear can read the files of its work.** Before, it could start every workflow and read no file. If you cleared a list before this version, clear it once more.
- **A replaced key keeps the spend of its oldest tasks**, so its spending limit does not start lower.
- **The scan of old records for secrets looks at saved skills too.** `vornikctl secrets scan-history` names the skill and its version. It changes nothing there.
- **Fewer false issues from `vornikctl doctor`.** On a new install it no longer counts Vornik's own prices, or the permissions of the settings file that the installer wrote, as issues. Two points for you to decide are still listed: the network of the agents, and how long records are kept. Its warning about a spending limit now counts the day and the month in the project's own time zone, as the limit does.

### The name

Henri Coandă (1886–1972), an engineer from Bucharest, described in the 1930s how a jet of air or water clings to a curved surface beside it: the Coandă effect. He also said that his ducted-fan aircraft of 1910 flew. Historians doubt it. Some aircraft use the effect for more lift on a short runway. Bucharest's international airport has carried his name since 2004.

---

## 2027.1.0 — Coanda

!!! warning "Upgrade requirements"
    - **Only if you set `taint_lineage` to `enforce`:** an agent's call of a connected tool that may change something is now refused once its task has read text from outside. If the server approves or limits each write itself, set `guarded_writes: true` on it, in a project file only after the upgrade: an older version refuses that key there. The default, `advisory`, refuses nothing.
    - **Only if a packaged install must not download by itself, or runs its own image under the name `vornik-agent:latest`:** set `runtime.agent_image_update: off` before the upgrade.
    - **Only if you set `require_declared_tools: true` on a connected server:** the setting now works. A project that uses the server without `allowed_tools` loses it when the server offers a tool that may change something. List the tools in the project's entry before the upgrade.
    - **Only if a project file has `permissions.allowedTools`:** the list is now enforced. Add the tools the project's roles need, or remove the list; otherwise its roles lose tools they use today.
    - **Only if `chat.router.routes` is set:** check the spelling of each route kind before the upgrade. A misspelt one now stops the start; before, its models went to the default provider.
    - **Only if `runtime.agent_llm.model_limits` sets a reasoning level:** `xhigh`, `max` and `none` were ignored there and now take effect. Expect more output tokens with the first two.
    - **Only if a repository's clone address holds a password or token** (`https://user:token@host/owner/repo`): replace that password or token. The companion plugins sent it to Vornik as a part of the memory scope's name, and it may be stored there. The scope is now `host/owner/repo`. Notes under the old name are found again after an operator moves them with `vornikctl memory scope retag`. Update the plugins too: Claude Code 0.56.2, Codex 0.48.2, Cursor 0.5.2, opencode 0.4.2.
    - **If you use a Telegram bot:** check whether its token was written to the log. Since 2026.4.1, a failed connection to Telegram could put the token into the log, into a failed reminder's error text and, when a file could not be sent, into the model's context. Count the log lines: `journalctl -u vornik | grep -cE 'api\.telegram\.org/(file/)?bot[0-9]'` (add `--user` for an install under your own account). If the count is above 0, your logs go to another system or older logs are gone, replace the token with @BotFather (`/revoke`) and store the new one. Addresses of servers and webhooks that hold a token could appear too.
    - **Only if you restore backups with an older PostgreSQL client:** `vornikctl restore` now needs `psql` 13.22, 14.19, 15.14, 16.10, 17.6 or later. An older one would run shell commands that somebody put into a backup, so it is refused and nothing changes. Check with `psql --version` and update the client. Archives of earlier releases still restore.
    - **Only if a package install keeps its artifacts or workspaces behind a link:** as root, backup and restore no longer follow a link that the service user made. Name the real folder in the config.
    - **Only if a swarm file has `delegationAllowed: false`:** it is now enforced, and that role can no longer create tasks. The swarm editor may have written it into roles where nobody chose it. `vornikctl doctor` names the roles that are asked to delegate and may not. For those, set it to `true`, remove the line, or name `delegated_workflow` on the step.
    - **Only if you decided a workflow proposal or set a healing limit through the API:** replace the key you used. Earlier versions stored it readably. The upgrade removes it from the database, but backups and owner exports made before the upgrade can still hold it. If you archived a project through the API with a version before 2026.5.8, its project file can hold the key in `lifecycle.archivedBy`: remove that line yourself.
    - **Only if `telegram.allowed_users` has an entry with an empty list (`"<id>": []`):** this person can chat but reaches no project, now in the assistant too, as the documentation always said. If they should reach projects, write `["*"]` for all, or the names of the projects.
    - **Only if people use the Slack app of a project they have no access to:** a linked account now needs that project. Give the person access, or add them to the `sender_allowlist` of the app.
    - **Only if a script archives, restores or deletes a project with that project's own key:** give it an administrator's key.
    - **Only if project members apply setting changes or enter secrets in the repair chat ("Help me fix this"):** an administrator does that now. The owner of a managed instance may enter secrets.
    - **Only if you erased a person's data before this version, or documents were read more than once:** remove the folders and memory entries that were left. The storage and retention guide has the steps under "Text extracted from documents".
    - **Only if you changed `storage.artifacts_path`:** set the old folder back or move the files. Vornik no longer drops the record of a file that it cannot delete.
    - **Only if you use S3 storage:** look once for files that no record names. The storage and retention guide has the steps.
    - **Only if project members enter secrets on a project's setup page:** an administrator, or the owner of a managed instance, does that now.
    - **Only if you wrote a workflow with `stage_child_artifacts`, or changed a copy of `deep-research` or `parallel-research`:** add `unread` next to `missing` and `empty` in its prompt.
    - **Only if you propose and approve changes over the API or `vornikctl` with one API key:** approve in the console, or with another key. The approver is now the key or account that was used, not the name given with `--author`.
    - **Only if a script resumes paused tasks:** `vornikctl task resume` and `POST /api/v1/tasks/{id}/resume` no longer start a task over. To do that, amend its brief, or cancel and retry it. `status` in the answer is now the task's real new status (it was always `QUEUED`), and the call answers 409 while a pause is still stopping the run.
    - **Only if `retention.enabled` is on:** the first retention run after the upgrade removes the stored inputs, prompts, results and event logs of runs that retention had already removed, and the safety checks of tool calls that are older than the period of the tool-call audit (180 days by default). Make a backup first if you want to keep them.
    - **Web chats start again for people with access to only some projects.** Vornik cannot tell which project their old chat belongs to. Every web chat is deleted 30 days after its last message, also with `retention.enabled` off.
    - **Before you update, look for two settings in `config.yaml`.** `identity.channel_compat: strict` takes effect with this version: first link an account with access for everybody who uses Telegram or Slack, yourself included, or remove the setting. `blackbox.replay_safe_tools` now replaces the built-in list: check that every tool on it may run for real.
    - **Only if people correct or remove notes of the project memory from a chat:** the chat's channel now has to be listed in the project's `memory.write_channels`, as for new notes. By default none is. On SQLite, a chat can no longer correct notes.
    - **If you use the Claude Code plugin:** update it to 0.56.9. In older versions, text in the arguments of four commands could run as a shell command on your computer.
    - **Only if a script creates or changes a project's keys with a key from `api.api_keys`:** list that key in `admin.allowed_keys`. Only an administrator may do this now.
    - **Only if people who are not administrators review skills or switch autopilot in Telegram:** only an administrator may now. Link your administrator account with `/link`, or set your entry in `telegram.allowed_users` to `true`.
    - **After the upgrade, look at the keys that may approve skills** on `/ui/admin/keys`. Until now a person with access to one project could give their own key that right. Keys that have it keep it.
    - **Only if an account or key with several projects calls the models through Vornik's API:** name the project that pays in the `X-Vornik-Project-ID` header. An account without a project can no longer call them.
    - **Only if a project installs Python packages from a lock file with extra options:** a file with an option that could run a package's own code, such as `--no-binary`, or with a package given by address, is refused. Steps of such a project do not start until the file is changed.
    - **Only if a schedule or event subscription sends a stored credential to an `http://` address:** the credential is sent only over https, to this machine, or to a private IP address. Notices still arrive, without the credential. `vornikctl doctor` names them (`push_credential_not_sent`); set them up again with an https address.
    - **Only if an e-mail channel has `auth_policy: strict`:** a pass now counts only for the sender's own domain. A result that the sender wrote under your mail server's name does not count when the server reports that check itself. Mail from a mailing list that keeps the author's address and changes the text is refused.
    - **Only if a page of your own on another subdomain or port changes things in Vornik with a key sent as a password (HTTP Basic):** send the key as `Authorization: Bearer`. Basic is accepted only from the console's own address now.
    - **If a key has a spending limit:** each open task now counts as 1 dollar (`budget.reservation_estimate_usd`), so a start can be refused sooner.
    - **If a script uses an app's token or a GitHub Actions token outside the MCP address:** it gets a 403. Use the companion key there.
    - **If a companion key is limited to some workflows and follows others' tasks:** add those with `vornikctl key update --add-workflow`.
    - **If partners use A2A keys:** give each partner one key, and replace it with `vornikctl key rotate`. With a new key instead, the partner loses its running tasks.
    - **If you use the bot in a Telegram group:** only an administrator can `/pin` there now.
    - **The web tool no longer reads TIFF pictures.**
    - **Enterprise, only if you use the web reader (scraper):** rebuild its image with the upgrade, and turn on its token. A new install has one; on an existing one `vornikctl doctor` shows `scraper_token` and names the steps, also when the web reader refuses Vornik's token after a restore on another machine. Without a token, other users of the machine can browse with a project's signed-in sessions.
    - **To go back to an older version, restore the backup you took before the upgrade.** This release changes the database. An older version refuses a PostgreSQL database that was changed. On SQLite it may start, but we do not support that. Project files that use this release's new keys are refused by an older version too.

**First setup**

- A long database upgrade shows in the log when it starts, every 15 seconds while it runs, and when it ends; the service's start limit no longer cuts it off. `vornikctl` says that it upgrades a large SQLite database instead of giving up after 30 seconds. An SQLite upgrade that was interrupted could leave older records incomplete; the next start now completes it.
- **On Debian and Ubuntu, a first install shows the first steps**, and no longer asks you to accept a licence it does not show. As with the rpm, one command prints the full text and accepts it: `sudo vornik-enterprise --accept-eula`.
- **`vornikctl doctor` is quiet on a fresh install** about a folder that Vornik creates later and about the size of a workflow that Vornik ships.
- **Other users of the machine can no longer read your results.** The Enterprise package closes its data folder, `/var/lib/vornik`, to them, also on an upgrade. If a monitoring program reads it, give that program access.
- **Installing the Enterprise package by its printed steps gives a running daemon.** The steps now name Podman, the user ids for containers and PostgreSQL's setup on Fedora and RHEL; a slow first start is no longer stopped after 45 seconds; and an upgrade says to make a backup and restart.
- **Removing the Enterprise package stops the daemon.** It ran on before, and took tasks. The configuration, the data and the database stay.
- **`vornikctl backup` says when the project workspaces are not in the archive.** Enterprise packages first installed before 2026.12.7 name no folder for them in the configuration; the backup left them out without a word.
- **`vornikctl doctor` is right on a package install.** It no longer calls the package's own templates outdated, and as root it names the command to run instead of judging root's Podman.
- **Vornik on SQLite starts on a slow or busy disk.** It now waits up to 60 seconds for its database file, as it does for PostgreSQL. Until now it gave up after 5.
- **Vornik starts when podman answers slowly,** for example on a busy machine after a reboot. It now waits up to 60 seconds; until now it exited after 5.
- **Memory asks for the model key only once.** Leave the embedding key blank and Vornik uses the key you gave for the model, when both are at the same address. Another service still needs its own key.
- **Some larger embedding models can be used for memory.** Vornik stores 1024 numbers for each note. Setup now asks models that can shorten their vectors, such as Qwen3-Embedding and OpenAI's `text-embedding-3`, for that length. Search is then somewhat less exact ([measurements](../features/memory-rag.md)). Setup refuses other models of another length. With one set by hand, Vornik uses keyword search, logs the reason and keeps new notes waiting. After switching to a model that fits, run `vornikctl memory dlq list --project <id>` and `vornikctl memory dlq replay <note id>` for notes that failed earlier.
- **Turning memory on takes effect from the page.** Saving it restarts Vornik, as choosing a use case does; no terminal is needed.
- **"Say hello" comes last and opens only when everything works.** The page checks the model, memory and the chosen assistant, and says what is wrong when one of them fails.
- **Setup offers to connect Claude, ChatGPT and other AI apps.** Enter the public address, choose what an app may do, and Vornik turns on app sign-in and shows the address to paste into the app. An app that tries to connect while sign-in is off is now told so. Claude and ChatGPT were tried with this release.
- **Model keys typed during setup are no longer kept in the database.** Earlier versions stored them there in plain text, beside the secrets file. The upgrade removes them. Database backups made before the upgrade still contain them: delete those backups when you no longer need them, or replace the keys.
- **A local model without a key needs no made-up one.** Leave the key blank in setup, or send an empty one through the setup API. A service that does need a key says so.
- **An interrupted setup goes on where it stopped.** Reload the page and the address and model you tested last are filled in; only the key is asked again. A model you already saved stays saved, and the next step is open.
- **Status texts on the setup, repair and adoption pages are readable in the light theme.** They were pale on a pale ground.

**Keys and assistants**

- A key's own spending cap also holds for tasks made with `POST /projects/{project}/tasks`: at the cap the answer is 402 `BUDGET_EXCEEDED`. Before, that route counted towards the cap and ignored it. Check the caps of keys that create tasks this way.
- With sign-in on, a proposal from before 2027.1.0 that does not say who filed it cannot be approved: reject it and file it again. The phone pairing link follows the trusted-proxy setting: when Vornik runs behind an HTTPS proxy, list the proxy under `server.real_ip.trusted_proxies`.
- A change that was refused because the file had changed in the meantime no longer blocks the assistant's later connections and credentials.
- After a restart, the phone can again approve what an assistant asked for before it. Until something else used the assistant service, the page said that this version of Vornik cannot approve it.
- When you enter a key for your assistant, the page says that this pauses all its standing approvals, and then how many.
- **`identity.channel_compat: strict` now works.** On Telegram and Slack, only people with a linked account that has access can then talk to Vornik. Without the setting nothing changes, and the documented default is now `legacy`. `vornikctl doctor` tells you how many people your chat allowlists still admit although their account has no access.
- **You choose how long an account-link code lives**, from one minute to one hour (`identity.link_code_ttl`; ten minutes if unset). A value outside uses the nearest of the two, and the log and the doctor say so.
- **A search of the audit record for one person finds everything they did while signed in,** also in records from before this version.
- **An assistant cannot remove your restrictions.** Those you set on a project, workflow, role or step survive its edits: switches, budgets, tool lists, retention, rate, time and memory limits, and a role's closed network. It cannot drop or rename a role or step, or remove a project, workflow or connected server, that carries one.
- **Vornik recognises its own API keys as secrets.** It replaces a key with `[REDACTED:vornik_api_key]` in what a model reads and in stored text, also old `sk-swarmd-` keys and connected assistants' tokens. It refuses a webhook delivery, a backlog deposit or an agent project's tool call that holds one; `allow_secrets: true` on a webhook source lets a delivery through. Run `vornikctl secrets scan-history --apply` once to clean older rows. The installer's failure report no longer leaves part of a key in its text.
- **An API key is no longer stored as the name of who acted.** Deciding a workflow proposal or setting a healing limit through the API stored the caller's key in the database, where other administrators could read it. The upgrade replaces stored keys by a fingerprint.
- **"Not found" for what belongs to another project.** For an execution or a reminder of a project that a key or account does not have, Vornik now answers 404, as for one that does not exist. It was 403. A script that checks for 403 there must check for 404.
- **Security: a revoked account no longer reaches projects over chat.** Since 2026.9.5, a linked Telegram account without any project, or one whose access was taken away with `vornikctl account revoke`, could read and start work in every project. In Slack it could still use the app's own project. Until you update, disable such an account instead of revoking its access.
- **Security: results go only to people who still have access.** Before a task's result, and any password in it, is sent to a private chat in Telegram or Slack, Vornik checks again that the person may read the project.
- **Security: reminders go only to chats the caller belongs to.** An API key or a person limited to a project could have a reminder sent to somebody else's chat. Now the project must be named, and the person must have chatted with Vornik there. `vornikctl reminders schedule` with such a key needs `--project`. An administrator's key is not limited.
- **Metrics in Community.** The operator's admin key now opens the protected `/metrics` page, as the settings reference says. Before, only a scrape token did.
- **The accounts page shows whose account is waiting.** Each account shows the name and email its sign-in provider sent, and whether the provider verified the email. An account created without them gets them at its next sign-in. A name you typed stays.
- **Rotating a key keeps everything it had.** The new key keeps its owner, its spending so far, its running tasks, its GitHub Actions trusts and its connected apps. Before, it lost them, and its budget started again from zero.
- **A connected tool that changes something is no longer taken for a read because of one word.** A tool whose name says that it deletes or sends something counted as a read when the name also held "search". In projects an assistant manages, it now needs your approval. Some reads with unusual names may need a new approval; `vornikctl doctor` and your phone name them. A server with `require_declared_tools` and no `allowed_tools` may be refused at the first start: the error names the tools to list.
- **An assistant can store the sign-in key its event notices need.** `request_credential` refused a name that only an event subscription uses.
- **An assistant can send back a workflow as it read it.** `define_workflow` accepts the result format `show_workflow` returns, and a refusal says what to send instead.

**Reviews and forges**

- **Two pushes in quick succession are reviewed at the newest commit.** Their notices could arrive in the wrong order, and the review then read the older one. GitHub and GitLab.
- **GitLab reviews cover the whole change behind any proxy**, and an approval GitLab refused is reported as not recorded instead of passing for one.
- **A fix for another branch opens its own pull or merge request** instead of returning the open one from the same source branch.
- **A weak GitLab setup is named at start:** an `http` address, which sends the access token unencrypted, or a signing token that cannot verify any delivery.
- **A companion review whose readability check failed is recorded as such**, no longer like a complete one. Existing installs keep their workflow files: `vornikctl doctor` names `companion-architectural-review` and `companion-doc-review` until you apply the new versions.
- **A complete companion review is no longer thrown away for a long to-do list.** Vornik asks once for a shorter list and then keeps the review. The second try is now told what was wrong; before, it was asked for JSON.

**Models**

- A Claude subscription route whose `thinking_budget` is not below its `max_tokens` sends half of `max_tokens` as the budget, or no thinking when that is under 1024, instead of a request that Anthropic can refuse.
- A thinking budget on the Claude subscription route no longer makes calls to Claude 4.7 and later fail.
- **Long notes reach the knowledge graph again.** When a model refused one reasoning level, Vornik sent it none until the next restart, so models thought too long and many extractions were cut off. A refusal now counts only for its level. Notes that failed are not tried again by themselves: `vornikctl memory regraph --quarantined --error-contains "truncated at the token ceiling"` does that, and `--dry-run` first shows how many. Each one is a paid model call.
- **An Anthropic API key now gets prompt caching.** Give it to the new `chat.router.anthropic` provider, which uses Anthropic's own API. A key on the OpenAI-compatible provider still works, without caching. If a Claude subscription is enabled too, it keeps serving Claude models until you route them to the key. See [Cost and caching](../guides/cost-and-caching.md#using-an-anthropic-api-key).
- **Prompt-cache figures count every token once.** The hit ratio is now the share of all input, so it can look lower than before, and "saved" on the spend page is after the extra price of cache writes. `chat.prompt_cache_mode: prefix` did nothing; it now means `auto`, so a daemon set to it starts to pay for cache writes and to save on the reads. Set `off` to keep caching off ([guide](../guides/cost-and-caching.md)).
- **Ask Claude or Codex to check your models.** The `configure-vornik` skill shows which model each assistant role and memory step uses, suggests a suitable one with the reason, asks before anything goes to a remote provider, and tests a model before switching.
- **Replace two Ollama Cloud models before 7 January 2027.** Ollama Cloud retires `kimi-k2.6` and `deepseek-v4-pro:0813` on that date. The ready-made `ollama-cloud` profile now uses `kimi-k2.7-code`. Settings you already have are not changed: see [Model tiers](../guides/model-tiers.md) for how to find both names.
- **Use several of your own model servers at once.** List OpenAI-compatible servers under `chat.router.endpoints` and send models to one with the route kind `http:<name>`. Each server has its own key, limits and queue. A call moves to another provider only when a fallback you configured says so.
- **Models can think harder, and you can cap it.** A role or a model takes the reasoning levels `xhigh` and `max`, and a cap on thinking in tokens: `reasoningBudgetTokens` on a role, `reasoning_budget_tokens` on a model (`http` servers, named endpoints and Claude subscription models with a thinking budget). A refused level or cap no longer fails the call. With `chat.provider: http` a model's level now also applies to Vornik's own calls. With a level set, Claude Opus 4.7 and 4.8 (with an API key also Opus 4.6 and Sonnet 4.6) now really think: expect more output tokens. See [Workflows and model controls](../guides/workflows-and-llm-controls.md#reasoning-level-and-thinking-cap).
- **Roles that must answer in a fixed format work on the newest Claude models**, with a Claude subscription and through Amazon Bedrock, also with a thinking budget. These models refuse a forced answer, and every such call failed. A client that sends its own tools together with an answer schema can now use those tools on Claude models; the answer then arrives whole at the end.
- **A step whose model spends its whole output limit thinking recovers more often.** Vornik retries once with less thinking and fails the step at the second cut-off in a row or the third in the step. `vornikctl doctor` warns when a limit is under 32768. New installs start with `chat.max_tokens: 16384` and `chat.max_history_tokens: 11000`; existing ones keep their values.
- **A program that talks to Vornik in Claude's or OpenAI's Responses format is told when a tool call was cut off**, instead of being asked to run it with empty or incomplete input.
- **When a task finishes but part of it is missing, it now says so**, for example a review without its readability report. You see it on the task page, in the API, in `vornikctl task get` and in your assistant's result. When the workflow took a recovery path, the completion notice opens with it. Results of broker tasks leave it out.
- **The price check examines every model setting.** `vornikctl doctor` left out about 20, among them the memory models and the fallbacks, so it may now report a model without a price that was there before. A reload also says when a changed `chat.router` setting or `memory.embedding_dimension` needs a restart.
- **Scheduled updates by e-mail send every file they can.** One file over the size limit no longer holds back the others; the message names the missing one.
- **The issue tools show who has an issue.** `forge_list_issues` and `forge_get_issue` name the assignees, and `unassigned: true` lists only issues nobody has (GitHub), so a task can leave taken work alone.
- **The weekly grooming proposes only free work.** Vornik itself takes an issue out of the proposed list when somebody has it or it is done, and a grooming comment no longer claims that nothing shipped. Update Vornik before you install `issue-triage` 2.9.1.
- **A project can limit its missions.** `missions.workflows` lists the workflows they may start, and `missions.max_open_tasks` holds a mission to fewer than five open tasks.
- **Calls to another project work (`call_project`).** They were broken: the called agent did not get its request, no answer was recorded, and a caller whose call had ended started over and called again. If you turned them on (`VORNIK_INTER_PROJECT_ENABLED`), look for repeated tasks in the called project. A call can now also send files, and `expect.schema` is optional: without it, an agent's ordinary answer counts. Guide: [Cross-project](../guides/cross-project.md).
- **Closing a waiting task sends an event notice.** An app that gave a `notify` address hears `CLOSED` when the task it waits for is closed. A finished task that is closed later sends nothing more.
- **E-mail: a cancelled or closed task gets one short reply** in its thread, and the assistant no longer starts planning again. A single file sent by e-mail now has the project's attachment limit, as a reply's files do.
- **`task_explain` names two more reasons**: a model that was switched off after repeated failures, and a reply cut at its length limit. A step's `retry.on` accepts both.
- **Hermes gets Vornik's rules without a cut-off list of skills** that named a tool it does not have. Update the plugin to 0.23.8: `hermes plugins update vornik-companion`.
- **Asking for a task's file in a chat sends the result**, never an internal log of how an agent worked.
- **On a managed instance, the regular health check runs every check.** The gauges `vornik_doctor_errors` and `vornik_doctor_checks` left out 31 checks. They now cover all that `vornikctl doctor` runs, so an alert can appear for a problem that was there before. `vornik_doctor_last_report_timestamp_seconds` shows when the last report finished. The support report stays shorter, because it can be attached to a public issue, and lists the checks it leaves out.
- **The tool list on a project is now enforced. Every installation must audit its projects' tool lists and update them.** Until now `permissions.allowedTools` in a project file had no effect. Now a role can use a tool only when its own list and the project's both allow it. After the update, `vornikctl doctor` (`project_tool_list`) and the daemon's log name each project, role and lost tool. A project without the list, or with an empty one, is unchanged. The chat assistant and missions are not restricted by it.
- **A backlog item is not done twice after a crash.** It is marked as started before its task exists. An item that cannot be marked, for example on a full disk, is not started.
- **A project that works through a backlog file moves on to the next item.** When the project's workspace has a git origin, an item handed to an agent lost its "in progress" mark at the next round: its result was never recorded, the queue waited for up to a day, and then the same item ran again.
- **A research report made by several agents names the parts that are missing.** The agent that merges them was looking under the wrong name.
- **One mail, Slack or GitHub server that stops answering no longer holds up every reminder and message.**
- **A misspelt route kind stops the start and suggests the right one.** Before, Vornik dropped the route and sent its models to the default provider. Check `chat.router.routes` before you upgrade.
- **The spend ledger and the data-subject report name the server that received each prompt**, also when it answers with another model name.
- **A reload says when a memory model needs a restart.** Before, it reported success and the old model kept running.
- **Vornik waits when a provider's usage limit is reached.** It uses the backup model until the reset time the provider gives (at most one hour), or for 5 minutes when it gives none, instead of trying again every 30 seconds. `vornikctl doctor` shows when the next try is. A model also no longer stays blocked until a restart when a recovery check never reached it.
- **Models on llama.cpp can fill in a tool's optional values.** They were offered in the wrong order, so a model could not ask for page 2 of a list.
- **Streamed OpenRouter calls carry the extra headers you configured**, as other calls already did.

**Cost and speed**

- A task that is resumed while Vornik is stopping is no longer started and cut off.
- **Knowledge graph: two different dates, prices or versions stay two entries.** Before, a name up to three characters away from a known one could be filed under it without a check. Entries merged earlier are not changed. The model now checks more names, so graph extraction can cost somewhat more, and `remember` can ask more often who a person in a shared note is.
- **The spend page includes what failed knowledge graph runs cost.** Runs that failed or found nothing were paid for but not shown. They now count towards a project's daily and monthly limits, so the spend you see can go up. Earlier spend is not added.
- **The cost of a model call survives a short database outage.** The record waits up to 60 seconds for the database; before, it was lost and the cost was missing from your budget.
- **Codex is told when an answer was cut off.** When a reply hit the output limit, `/v1/responses` ended the stream as if it were complete. It now ends with `response.incomplete`, which Codex shows as an error.
- **Codex works through Vornik with the models it knows.** For the model names in its own catalogue Codex sends its tools in a different form, and Vornik refused the request. Its shell, file edits and sub-agents now work. Vornik still does not serve web search ([guide](../guides/model-endpoint.md)).
- **Codex can use answer schemas, pictures and tool search through Vornik.** With `codex exec --output-schema` the final answer is checked against your schema; if the model misses it twice, Codex reports an error instead of handing your script free text. Pictures Codex opens reach a model that can read images, and the model can search for the tools of your MCP servers ([guide](../guides/model-endpoint.md#codex)).
- **`vornikctl doctor` on a new install lists only what you can act on.** A price in dispute warns only for a model you use, a missing backup only once the first one is overdue, and the repair judge only when a repair is waiting. Three OpenAI prices (`gpt-5`, `o3-deep-research`, `o4-mini-deep-research`) were half the real ones and are corrected in the shipped table; copy the rows if you keep your own.
- **A client's temperature reaches the model.** Vornik's model endpoints read `temperature` from a client's request and dropped it, so the model ran on its own setting. It is now sent to OpenAI-compatible providers, ahead of the sampling you configured for the model; on `/v1/chat/completions` so are `top_p`, `top_k`, `min_p` and the penalties. A provider that refuses the value answers with an error.
- **A search for one class of note fills its limit.** `recall` with `class` looked only at the first hits of the whole search, so asking for five designs often returned two or three.
- **Your team's memory can keep the documents you never show customers.** When a project mirrors its repository, files marked `disclosure: never` or with excluded sections stay out of its memory, and earlier versions are removed, also those you ingested by hand. For a project only your team can ask, set `memory.mirror_marked_files: true`. The default is unchanged. `vornikctl doctor` now says how many files the marks keep out.
- **An agent remembers what it read during a step.** It dropped earlier results every eight rounds and read the same files again. Now nothing is dropped below 160,000 bytes (about 53,000 tokens; less for a model with a small context window), and what is dropped later is listed. A model server that does not reuse the start of a request may process more input per round. To trim sooner, set `VORNIK_TOOL_TRIM_START_BYTES` in the role's `runtime.envVars`; `0` is the earlier behaviour.
- **Cached input is no longer charged twice.** With providers that count cached tokens inside the prompt (GLM, DeepSeek, Ollama Cloud, ChatGPT and others), Vornik recorded them at the full price and again at the cache price, and budgets stopped work early. Records made before the upgrade keep their old figures, so a chart across the upgrade shows a drop that is not a saving.
- **Step token budgets count cached input on AWS Bedrock too**, as they do for other providers. A long step with a budget can now stop at it where it did not before.
- **Claude reuses the conversation, not only its instructions.** On AWS Bedrock, a Claude subscription, an Anthropic API key and OpenRouter, each turn of a task reads earlier turns from the provider's cache.
- **Spend uses the cost OpenRouter reports for each call.** The spend page shows how much was charged by the provider, calculated from prices, or self-hosted, and compares charged with calculated cost per model.
- **ChatGPT plans get a cache key**, which sends requests with the same start to the same cache.
- **Costs of Glimmer 1.5.** The price list now holds Glimmer 1.5 at OpenRouter's price of 24 December 2026, under the name `meta/muse-glimmer-1.5`. If your own server offers it under another name, add that name to `pricing.yaml`; until then its use is counted at the price for unknown models.
- **The cache figures are right.** Tokens written to and read from a provider's cache were counted again after every round of an agent's step, so the metrics for cached tokens and dollars saved were too high, and the hit ratio was wrong. Spend was right. A chat request with `cache_strategy` mode `off` now switches caching off for itself.
- **Spend on checking names in shared notes** now counts cached input.

**Console and chat**

- **A rejected repair no longer stays on the list of things to decide.** A healing candidate rejected before 2026.12.0 could leave a pending proposal that no page could close and that blocked new ones. You can close it from the list or from the candidate's page, which also says that the candidate was rejected.
- **The proposals list opens on what waits for you.** The control plane's overview said 2 and led to a list of 300, because the list counted every applied change as open. Both now show the pending ones; the full list is the tab "All current".
- **Telegram hears that a task ended even when Vornik stopped at that moment.** The chat got no message if Vornik was stopped or crashed between the end of the task and the send. It now gets it after the start, for a task that ended in the last 24 hours.
- **Slack, e-mail, the web chat and webhooks hear of every task that ended.** When Vornik itself gave up on a task (it hung, its lease ran out, its workflow had changed), or stopped before the message was sent, nobody was told. The message now follows within about ten minutes, for a task that ended in the last 24 hours.
- On a phone held sideways the console's menu and buttons stay clear of the notch and Sign out can be reached; long names no longer widen the page. On a busy disk an account change is answered correctly and is always recorded in the audit.
- The MCP pages say when a stored sign-in cannot be read, and why, instead of "not connected".
- **A change that made results worse says what Vornik did about it, and you can dismiss it.** On the control plane's Proposals tab it shows when it was rolled back and why. Every proposal now has a link to its own page. Rolling back a workflow proposal is refused when the workflow was changed after it was applied; before, the later change was overwritten.
- **Every proposal can be found under its status.** The control plane's Proposals tab read the newest 500 proposals, so older ones were missing from the list, the filters and the counts. The page of a workflow proposal no longer says that Apply commits to git, and the control plane names the two settings that apply changes without you.
- Telegram alerts about a held web write, a held broker write or a blocked page go only to the people who have access to that project.
- On a phone, the buttons of an MCP server that needs a sign-in no longer lie on its name and status.
- **On an iPhone, nothing in the console ends up under the clock, under the bottom bar or on top of something else.** Task pages, the compose sheet, the task list, a mission's questions, a run's files, the project brief and the project settings were affected. Every page is now checked for this.
- **In Telegram, each project keeps its own conversation, also when you ask the assistant to change the project.** In a group, a person of one project could be answered with another project's conversation in view. The bot says which project your next message goes to. A conversation that an older version stored may hold another project's part: that part is left out once, so the assistant can forget some earlier messages.
- **A slow disk no longer makes pages and searches fail.** Background workers that renew their leases leave database connections for everything else. The quality figures and a mission's spend load faster, and the audit record of a call is kept when its client disconnects.
- **Security: in a Slack channel, Vornik fetches and transcribes a recording only when it is meant for Vornik:** the message mentions it, or is in a thread it takes part in. Until now it transcribed every recording of a person with access.
- **Security: a chat stays in its project.** A person who lost access to a project could still read its web chat on another project's page, and after a restart Telegram went on with it. Now neither the person nor the assistant gets a chat of a project the person may not use. A web chat is deleted 30 days after its last message.
- **Security: Telegram checks access to the chat's project before every message, file and command.** Until now a person without access could switch the project's autonomous work, read its summary, put files in its folder and have a voice message transcribed. In a group, such a person gets one short answer in ten minutes; the project stays for the others, and the group is not told who has access to what. A reminder in a private chat stops when that person loses the project.
- **The number of things that need you is on every page of the console,** not only on Home and in the inbox. It counts only the projects you may see.
- On a phone, the number at Needs sits on its icon, and the three actions of a failed job stand in one row.
- **Results stop when access stops.** A person who lost access to a project gets no more results from its reminders and tasks. The allowlist of a Slack app or a mailbox opens only the results of its own project. An e-mail reminder and its files go only to the person who set it.
- **A web chat belongs to the person who is signed in,** and signing out ends it on that browser. A chat from before the upgrade moves to its person when Vornik can tell whose it is; otherwise an empty chat starts.
- **A Slack app serves the people of its project.** A person with a linked account needs access to the project of the app. Entries in `sender_allowlist` work as before.
- **A chat reaches only the projects of the person in it.** In Telegram, the message the assistant writes by itself after a task could reach every project; it now has the projects of that person, or in a group only the project of the task.
- **"Abort" on a failed job's question ends the job.** It works from the console, the API, `vornikctl`, Telegram, Slack and a connected assistant. Before, the job was started again.
- **One answer in Telegram, not two.** When the connection to Telegram drops for a moment while an answer is being written, the answer now appears once.
- **Answers you can read on a phone.** The answers a job offers now stand one below the other on the home page and in Needs you, instead of squeezed side by side. In a mission's settings, **Close** no longer hides under an iPhone's clock, and stays in reach while you scroll.
- **Chat uses the console's words for a task's status.** Telegram, Slack, GitHub, e-mail and web chat now say "Starting" or "Waiting on subtasks" where they printed internal codes such as `LEASED`.
- **Vornik says who can read a note saved from a chat.** When you ask it in a chat to remember something, the note is kept in the project's memory, and others in that project can recall it. The assistant was told that only you could; now it says who can. Nothing about the notes themselves has changed. For notes of your own, use a project that only you can use.
- **An old question's button no longer answers the new question.** In Telegram and Slack, a tap or reply on an older question records nothing and says so.
- **A Telegram reply that breaks off is followed by the whole reply.** Before, it stayed cut off without a word.
- **The result of a task you started by e-mail reaches you after a restart too.** It comes in the same mail thread. Before, Vornik no longer knew the thread after it had restarted, and the result was lost. With a mailbox for each project, results and reminders now go out from the mailbox you wrote to.
- **A reminder is not sent twice when Vornik stops in the middle of sending it.** A one-time reminder that may or may not have arrived is marked expired, and `vornikctl doctor` lists it.
- **Reminders made with `vornikctl` or the API have the limits chat has:** 50 waiting reminders for each person, a year ahead for a one-time reminder, and 2000 characters. Reminders you already have are not affected.
- **Easier to read.** Section titles are in sentence case, and no text is smaller than 13 px.
- **The icon rail no longer covers the left edge of the page** on tablets and desktops.
- **The project page and the memory firewall page fit a phone screen** with long content too.
- **A mission can work on the review of its own draft.** Tell it to work on the comments and failed checks of a draft pull request it opened: it adds commits to the same branch, never forced, and leaves one comment. After three rounds (`missions.max_draft_rounds`), or when somebody else has pushed, it waits for your approval. It uses the switch you already set for drafts, and the GitHub App then also needs read access to checks and Actions.
- **A task that waits for other work goes on at once.** Sometimes the end of a subtask or of a call to another project was missed, and the waiting task went on only up to a minute later.
- **You can see who started a task.** The task page and the task list show the person, the key, or the source, such as a schedule or a mission. Only administrators see other people's names; everyone else reads "You" or "Another person". Tell your staff before you rely on it: their work becomes attributable.
- **Erasing a person also removes the name on their account**, once no sign-in is left. The access report includes that name, and the erasure report says what happened to it. For somebody you erased before this release, see the processing record, section 9.

**Missions (new, off by default)**

- **The doctor finishes its check for damaged memory text** on a large memory too.
- **Several Vornik nodes on a PostgreSQL without a password hear each other.** When the database was not named after its user, live updates and configuration changes from another node did not arrive at once.
- **A task you closed counts as ended everywhere.** The chat and `vornikctl eval run --wait` waited for it until their time limit, a Telegram follow-up could go to it, and its paused run held back a change of the configuration.
- **Executions, reminders, instincts, the audit pages and the project calls have older pages.** They showed only the newest rows, 100 or 200 at most.
- **What you write in Talk shows at once.** A clock: it waits. A check mark: the mission has read it. A question you answered no longer stays at the end.
- A mission started with a project's API key is part of the access report and the erasure of that key's owner; missions started earlier are not.
- Pressing Enter twice in a mission's Talk view sends the message once.
- On a phone, one press on Send sends your message, in Talk and on the Ask page. The first press did nothing before.
- **Talking to a mission looks and works like Ask.** The same bubbles and message box, also on a phone: the box stays above the bottom bar, the page opens at the newest words, and the question stands at the end of the conversation. With a keyboard, Enter sends and Shift+Enter starts a new line.
- **A mission that is held up says so.** When its model does not answer or its last step failed, the console, the chats and `vornikctl` say it and name the next try. A message from you makes it try at once. A failed job says what the mission does about it. When a job needs the project's dependencies installed, you are told once, with the command.
- **A mission's Telegram messages go to the administrators.** They go to the project's administrators who linked their account. If none did, everybody allowed on the project gets them.
- **Give Vornik a goal that takes days.** A mission works in many turns: it starts tasks, sleeps while they run, wakes when one ends, and asks you when it needs a decision. You set how many tokens it and its tasks may use in a day. Turn it on with `missions.enabled` and start one with `vornikctl mission start`. It is not tied to code: it can do what your project's workflows can do. Guide: [Missions](../guides/missions.md).
- **Start a mission in a minute.** Pick one of five ready-made ones (watch a topic, prepare a decision, keep a page up to date, follow a goal, build a list), answer two or three questions, and read and edit its instructions before it starts. None needs code. Vornik says first what the project lacks, such as a web tool, and how to fix it.
- **A mission can build a list for you.** Say what you look for (companies, suppliers, events, grants), where to look and when an entry is no longer of use. It fills a table from public pages, each entry with a sentence quoted from its page, and keeps what it left out with the reason. It is told to contact nobody and to store no personal data. It can miss something, so read what it left out too. Vornik checks that none of your entries is lost and that each new quote stands on its page. Your own workflows can use these checks with `require_csv`.
- **You choose what a mission sends you.** A mission messages you only when it needs you, and its questions are short. Reports, job results and status notices are off until you switch them on, for each mission, on its page or with `vornikctl mission edit`. Everything stands on the mission's page either way.
- **Passwords, codes and keys copy with one tap** in Telegram and Slack. A password that a configured tool issues for a task now arrives with the notice that the task is done, in your private chat only; in Telegram you can ask for it again later. Before, it was often not sent: a tool name in `secrets.tool_credentials` that ended in `_` matched nothing, and the short notice, the default, left it out. `vornikctl doctor` warns when a configured name matches no tool.
- **A short password no longer stays readable in a task's record.** When a configured tool issued a password shorter than 12 characters and the agent repeated it, it stayed readable in the task's conversation. It is masked there now. Records from before the upgrade are not changed.
- **A task that waits for an approval, or that a restart interrupts, keeps the project files its earlier steps changed.** Before, they were lost without a message, and the task could still end as completed.
- **Vornik reviews its own draft pull requests when they arrive through a webhook source.** Before, the event was refused as containing a secret, because of the AI mark in the draft's text.
- **A task waits when GitHub or GitLab asks Vornik to slow down.** Before, it used up its attempts within seconds and could fail after its work was already pushed.
- **An answer given at once no longer fails the task.** When you answered a question while it was still going out to your other chats, the task lost an attempt and could end as failed.
- **On Kubernetes the console stays open while the model provider is down.** The Helm chart's readiness probes asked `/readyz`, which fails with the provider, so an outage closed the console, approvals and the API. They now ask `/readyz?for=traffic`, which leaves the provider out; use it for your own load balancer too.
- **A slow or failing service costs you less.** When Telegram limits how fast Vornik may send, the message goes out after the wait instead of being lost. An answer that the model breaks off is no longer shown as complete. An agent that repeats a step after an outage is told what was already done.
- **Backups restore on a new machine with other folders.** Old files open and waiting tasks go on. Backups of more than 10 GiB unpacked or 100,000 files, which `vornikctl restore` refused before, can be restored. A full disk no longer leaves a broken archive, and restore refuses a damaged or newer archive before it changes anything. On SQLite, `vornikctl backup` and `restore` now say that they need PostgreSQL.
- **Your files and Vornik's health in Telegram.** `/files` lists the files of a task or a project and sends the one you tap, up to 50 MB. `/health` tells an administrator in plain words what works and what needs a person. Both answer only in a private chat.
- **Home shows what happened.** It lists the last seven days: jobs that finished, failed or wait for you, what your missions reported and asked, and what was approved or refused. A burst of jobs is one line. It replaces "Recently done".
- **A ready-made mission that spots what matters to your goals.** Name your goals and the places to look. When something new there fits one of them, Vornik asks you, one to three times a day as you allow, and does nothing before you say yes ([guide](../guides/missions.md#spot-what-matters-to-your-goals)).
- **The console refreshes and signs in as it should.** Home, the inbox, the list of runs and a task's status change when something happens, not only every 30 seconds. In Community, every page accepts a person's sign-in, Sign out works, and the menu shows no page that would refuse the user. Signing in with a right API key no longer asks for it again. The forms for a new project, swarm or workflow say at once when a name is not allowed.
- **A message sent on Slack while Vornik restarts is answered.** Slack sends it again, and Vornik threw every repeat away. A slash command sent in that moment now says that Vornik is starting.
- **A mention on GitHub while Vornik starts is answered.** Vornik threw it away; now it asks GitHub to send it again.
- **Replies in Telegram and Slack are understood.** A reply to a task's question answers it, also after a restart. A reply to another message about a task tells the assistant which task you mean. For any other reply, the assistant sees the message you replied to. Replying to the message that a task finished no longer runs the task again: ask for it, or use `/retry`. An answer such as "I am not sure" is no longer noted as the option "no".
- **Security: a restricted question cannot be answered from a chat.** A question withheld because of a data-subject restriction (GDPR Art 18) could still be answered from Telegram or Slack. Now it can be answered only in the web UI.
- **Reminders work from the command line in both editions.** `vornikctl reminders schedule` was refused by the daemon. In Community, `vornikctl reminders list` showed an administrator nothing while reminders were waiting.
- **`vornikctl doctor` no longer reports missing tables on SQLite.** It said that 26 tables and indexes were missing on every SQLite installation, although nothing was.
- **Talk to a mission from Telegram or Slack.** Switch to its project, choose the mission, and what you type goes to it word for word. Its answers come back to the chat. You answer its questions with a tap or a reply, and you can pause, resume or end it there. It is for administrators with a linked account, in a private chat ([guide](../guides/missions.md#talk-to-it-from-telegram-or-slack)).
- **Every setting of a mission is on its page,** also the projects it may hand work to and the rounds on one draft. You choose its model from a list with prices. In the list of missions you pause, resume and mute one, and start a new one from an ended one.
- **A mission tells you news and goes on working.** Before, it could reach you only with a question. For each mission you choose: none on a channel (the default), every report at once, or one summary a day; all stand on its page. At most 10 a day, never the same text twice. "Watch a topic" and "Keep a page" now report instead of asking ([guide](../guides/missions.md#reports-and-questions)).
- **An assistant can set up recurring work, and you approve it on your phone.** An assistant with a broker key proposes to run one of its workflows on a schedule. Your phone shows the workflow, the times, the next three runs, the inputs and the end; nothing runs before you approve. Any change needs a new approval. The page **Scheduled runs** on the phone lists the schedules and stops them. Runs count against the same budgets and end when you revoke the key. The Hermes plugin and the Home Assistant integration do not offer it yet.
- **A mission finds its kind of work at once.** Told to fix bugs, it can now list only issues with a label, or leave labels out, instead of reading the whole backlog. When none is left it says so and looks again later, instead of asking you for a number.
- **Missions work on GitLab.** With `forge.issues.open_change_requests` on, a mission takes an open, unassigned issue of a GitLab project, opens a draft merge request for it, and works on that draft's comments and failed jobs. Projects in sub-groups and self-managed servers work too. Confidential issues are never taken.
- **The weekly issue grooming works on GitLab.** It moves release labels, also scoped ones such as `release::next`, checks the commit behind a label, comments on stale issues and proposes closes that you approve on your phone. GitLab takes a label off by itself when another of its scope is set, so Vornik refuses a write that would remove a label nobody named.
- **Agents can work with GitLab issues.** When you switch it on, they read, comment on and label issues and close duplicates, under the same rules as on GitHub. `forge.gitlab.labels_on_open` also starts work for an issue that is opened with a label, if its author has the Developer role or higher.
- **What Vornik posts on GitLab cannot give commands.** A line such as `/merge` in a review, an answer or a description is now shown as text. Before, GitLab would have carried it out with the rights of Vornik's token.
- **See what each forge can do, and what a project asks for in vain.** The Forge page has one table for GitHub and GitLab ([Forge](../features/forge.md#what-each-forge-can-do)). `vornikctl doctor` has a new check, `forge_features`: it names each setting that asks for something the project's forge does not have, such as a reply workflow on GitHub.
- **A setup guide for GitLab,** with the token's scopes, the webhook's triggers and what was tested on a real server. GitHub has a page of its own too, and the Forge page now speaks about both. ([GitLab](../features/gitlab.md), [GitHub](../features/github.md))
- **A GitLab token that may not push stops the task at once,** with the change as a patch and advice on the token. Before, the push was retried like a lost connection.
- **Try an assistant's workflow before you approve it.** The approval page on your phone offers **Preview once**: Vornik runs the workflow one time on your data and shows what it read, the answer and the writes it would have asked for. Nothing is sent or filed, and your assistant does not see the result. Only you can start one. It stops at about USD 0.50 or after 10 minutes, with at most 5 a day for each assistant. On by default; it needs API authentication. Guide: [Let your assistant set up Vornik](../guides/assistant-setup.md).
- **A mission can open draft pull requests for GitHub issues.** A task takes an open, unassigned issue, and its change becomes a draft on its own branch. Vornik never marks it ready or merges it; a change under `.github/` waits for you. The task can write the draft's title and text itself (`description_from`). The draft names the models that did and checked the work, also in a public repository. Off by default (`forge.issues.open_change_requests`). Guide: [Forge](../features/forge.md#issues-a-mission-works-on).
- **A mission that works on GitHub issues finds its next issue itself.** It lists the open issues that nobody is assigned to and that no earlier task worked on, the oldest first, and tells you once when nothing is left. Issue titles count as text from outside, so with taint review on `enforce` or `judge` the writes of its later tasks are held or judged.
- **A mission can have work done in another project.** A step can send the change and a request to a project with other roles and models, wait, and go on with the answer. You list the projects in `missions.call_projects`, and they must accept the calls. Guide: [Cross-project](../guides/cross-project.md#calls-from-a-mission).
- **A mission has a page to follow and steer it.** Its jobs and the conversation stand side by side: what waits for you, held drafts with their changes, what runs, and finished jobs with a filter. The limits are under Settings. It works on a phone too.
- **The missions in progress are on the first page of the console**, with those that wait for you first.
- **See when a model checks the work of its own kind.** `independent_of` on a workflow step names the steps it checks, and `vornikctl doctor` warns when both run models of one family.

**Writes after outside text**

- **Security: a link in a project's folder leads to no other file.** An agent could leave a symbolic link as its project's backlog, context file, `uploads/` or `artifacts/`. Vornik followed it to files of another project, and for the context file and downloads to any file its user can read. It now refuses such a link. If two of your projects share one of these folders through a link, copy the files instead.
- A step's result file is read only when it is a regular file of the step's own folder, up to 64 MiB. Before, a manipulated agent could leave a link there, and the text of a file on the server, one that Vornik's user can read, could appear in the step's error; a pipe in its place held the step for ever.
- **Security: the memory firewall on `enforce` holds when the database is slow.** When it could not read the rules of the notes, it returned them all; now it returns none. The other modes are unchanged.
- In mode `judge`, only text that the operator wrote can justify a write. A description that a project member or an assistant can edit no longer counts.
- **What a website answers after a form is sent counts as outside text.** Vornik marks and screens it like a page it has read.
- **Only an administrator's words count as the operator's.** In mode `judge`, a task started with a project's key or by a member may wait for approval more often.
- **`judge`, a third way to treat them.** `advisory` records and holds nothing, `enforce` waits for you or refuses, and with `judge` a second model of your choice decides, while you watch the decisions. It also answers a mission's question when you have already written the answer. A judge can be fooled: read [its limits](../security-model.md) before you use it. Before a downgrade, set the mode back to `enforce` and remove `judge_model`, in the daemon's configuration and in project files.
- **`enforce` holds what it promised.** With `taint_lineage` set to `enforce`, a write through a connected tool was not checked, and an API write passed when the outside text was read in the same step. Both are now refused. Comments and reviews work as before; for pull requests, see the next item.
- **Approving a held change request covers the texts the task has read.** The approval covered only the addresses, so a page that changed before the task's second run went through without a question. Such a task now asks once more. The second approval covers the listed sources for the rest of the task, also when they change, and the question says so. In `enforce` this can cost a third run. A mission's held draft is opened without running the task again.
- **Changing the daemon's mode or judge model needs a restart**, and a reload now says so. A project's own values take effect with the reload.

**Agents, settings and retention**

- **One project's faulty Slack, e-mail or GitHub App settings no longer stop Vornik from starting.** That channel is off, the rest runs, and the doctor check `project_channels` names the setting. Look at the doctor after the update.
- **Vornik starts after `credential import-env --apply`.** With a Slack bot token or a log collector token only in the store, the next start failed. On 2026.12.7 keep those two in the env file.
- **Smaller faults in tasks:** an agent is no longer told about an input file that it did not get; a chat answer that cannot be carried out leaves the question open; a retry from chat says when old subtasks were left; and an open pull request is found when its branch name has `&` or `#`. An agent's report of negative tokens or a negative cost no longer lowers the spend a budget counts.
- **An update says so when a helper container was not replaced.** Before, it could report success while the scraper went on with its old image.
- **The knowledge graph reads current text only.** It also read replaced versions of a document, which no search returns: that cost money and held up new text. The progress counts current text too.
- **The memory page can be read, and its map appears for a large project.** The names of the pipeline's stages lay over each other. The map of a project with tens of thousands of notes ran out of time, and the page said there was nothing to show.
- An API key that has reached its own spending cap is refused a retry of its old
  tasks and a fork of a run. It was refused only new tasks, and could go on
  spending with retries.
- `vornikctl doctor` removes the stopped containers that an earlier, interrupted
  doctor left in Podman's storage.
- In the Helm chart and the compose cluster, an agent role without a network (`daemon-only`) reaches its model and tools. The Unix socket it needs was not configured there. The clustering guide explains how agents reach the daemon on Kubernetes.
- The first task no longer fails when the agent image has to be downloaded first, or when Podman prints a warning at the start of an agent.
- The Helm chart starts. On a real Kubernetes no pod of it did: swarms and workflows got a file name that the daemon does not read, webhook nodes got no swarms, and an install without project files was accepted and then failed. The chart now asks for the project files, and the install guide gives the whole command, the right name for the relay's certificate and checks that can fail.
- The Helm chart's ingress works for a cluster: it pointed at a service that does not exist there. It sends the API and the task, file, project and admin pages to the workers, which now serve the console too, and everything else to the console nodes. The clustering guide lists these routes for other load balancers.
- In a cluster, Pause and Resume on a console node no longer change a task that runs on a worker. Until now the task showed as paused while its agent went on, and a resume could start it a second time or at its first step again. The page now says that a worker has to do it.
- Removing the compose cluster with `down -v` deletes only the cluster's data. Until now it could also delete volumes of the single-node stacks in the same folder, the database included, when their containers had been removed. The guide and the installer no longer recommend `down -v` for those stacks, because they still share one project.
- A task that was resumed or approved at the very moment its paused run ended could be recorded as failed, or be queued a second time while it ran. It goes on now.
- A daemon image that you build from the public repository says its version again. It said `dev`, whatever you built.
- A cluster shows each node's version, and says when the nodes run different ones. The versions were empty until now, so a half-finished update of a cluster looked complete.
- **A webhook node no longer accepts events that it cannot pass on.** A Community build set up as a `webhook` node answered 202 and kept the task in its own database, where no worker saw it. It does not start now and says why. GitHub App and Slack events have no relay, so a `webhook` node answers 404 to them, in both editions; point them at a node that runs workers.
- **The Helm chart starts with its login on.** The keys in `secrets.apiKeys` never reached the daemon, so no pod of the chart started unless you set `api.authEnabled: false`. They reach the console and worker pods now, as administrator keys, and the chart does not render without them. Webhook nodes, from the chart or from the cluster compose file, use a small local database; before, they looked for a Postgres that is not there.
- **The containers of a cluster run tasks.** From the shipped files, no worker could: the images held the Community daemon and no `git`, and agents could not read their files. Build with `make docker-build` and accept the licence with `VORNIK_EULA_ACCEPTED_HASH` (chart: `eula.acceptedHash`). The worker's container is privileged and runs Podman inside. The chart's `runtimeMode: host-socket` never started an agent and is refused now. We ran the compose cluster end to end; the chart was rendered and checked, not run on a Kubernetes.
- `runtime.userns_mode: keep-id:uid=N,gid=M` works. The setting was accepted, and then every agent was refused at its start.
- `vornikctl cluster status` exists. The guides named it, and no program had it.
- **The cluster compose file requires a key.** `cluster.compose.yaml` started its console and worker without a login, on ports open to the network. Set `CLUSTER_API_KEY` in `deployments/podman/.env` before you update; the cluster does not start without it. The worker's two ports answer on the host only, unless you set `CLUSTER_WORKER_BIND`.
- A new per-user install closes its data folder (`~/.local/share/vornik`) to the machine's other accounts, and a new SQLite database can be read by its owner only. An existing folder keeps its mode. When other people have accounts on the machine, run `chmod 750 ~/.local/share/vornik`.
- When a task stops to ask you something and the files it changed could not be merged into the project, its conversation says so and names the git ref that keeps them. Before, the task went on without them and said nothing.
- A task that was cancelled at the moment its run stopped to wait for subtasks or an approval stays cancelled, and so do its subtasks. Until now it could come back and go on. On a cluster this could happen for some minutes after the cancel.
- A task that was resumed or approved right after its run had paused could show as pending until the resumed run ended. It shows as running now. The run itself was not affected.
- **Costs are recorded after a longer database outage too.** When PostgreSQL was away for more than a minute, the cost of some model calls was missing, so spending limits counted too little. It is now written when the database returns within an hour.
- **With S3 storage, deleting a project keeps the files of other projects.** Until now it also deleted the files of every project whose name begins with the same letters: deleting `alpha` removed those of `alpha-2`. This affects 2026.12.7 and older versions too: do not delete a project there while another one's name begins with its name. Local storage was never affected. The check of the bucket at the start now works with a key that may only read under `storage.s3.prefix`.
- **Self-healing can improve every shipped workflow.** Its suggestions for `best-of-n-fix` and `issue-triage` were never usable, and an exported bundle of either could not be imported, because Vornik wrote values into the file that it then refused to read.
- **A link cannot put its own words into the console.** The pages for accounts, sessions and approver phones showed any sentence that a link carried; they now show only what Vornik itself wrote. Listing the keys or missions of a project that does not exist says so instead of showing none, a task's conversation says "closed" only when it is, and taking access from an account that does not exist leaves no audit row.
- An audit record that could not be stored is reported in the log.
- A full disk or a failed save no longer destroys the earlier version of an artifact, the backlog, the secrets file or a GitHub App key. Two backups in the same second are both kept.
- The console refuses to save a page when the settings behind it have changed since you opened it, instead of undoing that change.
- Privacy: the log holds no task text and no addresses of e-mail senders any more, and the metrics hold no Telegram user ids. A dashboard that groups by `user_id` loses that split.
- Security: the key of one project no longer sees the skill ratings of other projects or the nodes of the cluster. `vornikctl cluster status` needs a key from `admin.allowed_keys`.
- Security: a connector sign-in that was used twice, which is a sign of a leak, is now always ended, also when the caller hangs up or a write fails. `/oauth/revoke` no longer answers with success when it failed.
- Retrying a task right after cancelling it works: the end of the cancelled run no longer cancels the retry.
- On SQLite, a poll that finds no work no longer locks the database, and the end of a run is recorded after a short lock.
- A task no longer waits for ever for its sub-tasks: those behind a failed one are ended, and one that a person closed counts as done.
- A reminder that starts a task starts it also when Vornik was stopped at that moment.
- A schedule at a time that the spring clock change skips, such as 02:30, runs at the moment of the change instead of not at all that day.
- A project that works by itself starts again after an outage. Too many failed tasks stop new ones as before; after 6 hours, or two of the project's intervals when that is longer, one trial task may start, and a trial that completes ends the stop. The project page says when. Missions follow the same rule.
- On PostgreSQL, an Enterprise daemon that was killed goes on with its own runs up to 50 seconds later than before. After a normal stop nothing changes.
- The Helm chart starts one worker instead of two, because each worker keeps its own copy of the project folders. `vornikctl doctor` warns when several workers run and nobody has said that they share the folders (`runtime.project_workspace_shared`). An upgrade with the chart's defaults goes from two workers to one.
- A Telegram chat hears that its task ended also when the node that ran it died.
- In a cluster, cancelling a task on one node stops its agent on another within about 10 seconds, one configuration reload is one reload on each node, and progress lines, companion events and cost proposals come from one node.
- In a cluster, a node that starts or wakes up no longer runs, ends or cancels a task that another node works on. When a node dies or is stopped for good, another worker goes on with its tasks.
- `vornikctl` ends with an error when you answer no, keeps `--json` output clean and prints whole ids. `key revoke`, `project delete-now` and `credential remove` ask first at a terminal; scripts are not asked.
- The console says what each action did, shows the time zone with every time, and its error boxes are readable in the light theme.
- A paused one-time reminder can be resumed.
- API keys that are made, rotated or changed over the API or with `vornikctl` are in the admin audit log, as those from the console were. An expired key can no longer be rotated.
- Forgetting an operator in the console also deletes the chat identities that were linked to them, and a deletion that fails is reported as failed.
- Cancelling several executions at once no longer cancels the newer run of a task whose old run was selected.
- Retrying a task does the same from the console, chat, Telegram and the API: the sub-tasks of the last attempt are ended first. A failed task can be closed from the command line and the API too.
- An archived project is deleted on its date also when its swarm or workflow no longer exists. Before, such a project was left out when the settings were read, and its data stayed.
- A mistake in one project's settings no longer stops `vornikctl retention`, saves on the console's project pages or the doctor's model and price checks for the other projects. A save is refused only for a fault that it adds itself.
- Suggestions to shorten a step's time limit look at the last 30 days of every project that uses the workflow. Before, a few hours of one project were enough, and longer runs elsewhere would have been cut off.
- A proposed workflow change is applied only to the version it was written for, and only when every project that runs the workflow has the roles it needs. An old proposal could undo months of later changes. Proposals that do not record their version cannot be applied: reject them. An approved proposal can now be rejected, and rejecting a healing candidate closes its proposal.
- **Disconnecting opencode leaves your own files.** A file you put into one of the companion's skill folders stays, and the command names the folder. `vornikctl doctor --fix` reports a watcher it could not remove instead of saying OK.
- **Removing or updating an installed skill keeps your changes.** `vornikctl skill remove` refuses while a project or another workflow uses the skill's files, and `remove` and `update` refuse when you edited one. For a skill installed by an earlier version, `remove` asks for `--force`, because the installed text was not recorded.
- **Saving one project never changes another.** When a project's file is not named after its id, the console refuses to edit it and names the file to rename, and `vornikctl doctor` lists such files. Before, a save could go into the file of the other project.
- **Requests without a sign-in can no longer fill the metrics.** Made-up addresses each left a permanent entry in `/metrics`. The `path` label now names the registered route, so a dashboard that filters on it may need an update.
- **Nothing is lost behind the first page.** After a restart every interrupted task is found, however many there are, and the reminders page shows what is still to come before what is past.
- **Saving a form changes only what you changed.** The project form no longer opens a connected server's whole tool list when that server is down, and no longer drops a retention limit it has no field for. The "All parameters" page saves every shipped team again, and renaming a role or a step keeps its other settings.
- **An erasure that was cut off is finished by the next run.** When the command was killed or lost its database, running it again could miss tasks and texts that only deleted chat messages tied to the person, and still say it was complete. Every erasure now records what it is about to do before it deletes anything.
- **A stored tool call stays readable after a secret in it was removed.** A long picture or file text is no longer taken for an AWS key by chance.
- **A second run of an erasure finishes the stored prompts the first could not change.** Moving memory to another project keeps its links to people, so a later erasure still finds it, and the access report names Telegram chats that were saved with `/save`.
- **Deleting or archiving a project never touches the files of another one.** A project whose file is not named after its id is refused, with the file to rename; a project called `email-inbound` no longer takes every project's e-mail attachments with it; and what a chat answer stores while its project is being deleted is deleted too.
- **`vornikctl skill import --project` finds the project.** It always answered that the project does not exist.
- **Moving a project's memory asks for a project that exists and is on record.** `vornikctl memory reassign` accepted a mistyped project and moved everything out of reach; `--allow-unknown` is there for a project whose file comes later. A move and a `memory scope retag` now each write one entry to the admin audit log.
- **An administrative change is in the audit log also when its page was closed at that moment.** The entry was written with the time limit of the browser's request and could be lost.
- **`vornikctl reset` says that it is not available.** It printed "Reset complete" and had removed nothing.
- **The AI notice on published text is required however the address is written.** With dots or a semicolon in the path, an agent's publishing call could pass without it.
- **A new version of a file no longer hides the memory of a similarly named file of the same task,** such as `notes-security-plan.md` beside `notes.md`.
- **Archiving or deleting a project never touches another project's file.** When a project's file is named after another project, the command now refuses and says which file to rename.
- **`vornikctl doctor --fix` removes only the work folders of tasks that it knows as finished.** It also deleted those of tasks unknown to its database, which can belong to another daemon, and, through a link, folders of another project.
- **A lost installation key is reported, and its sign-ins can be made again.** When the key file (`store.key`) was lost, `vornikctl doctor` said OK if only MCP sign-ins depended on it, and such a sign-in could neither be removed nor renewed. The doctor now counts the sign-ins that do not open, and **Disconnect** removes them.
- When a task reaches its own budget, the Telegram message says so, with the right amount, for every such task. Before, only the first task of a project was told, as if the project's limit were reached. A project budget message that reached nobody is tried again at the next breach.
- `vornikctl memory wipe` now leaves an audit record: who ran it, how many records went, and whether restricted ones were confirmed.
- Erasing a person leaves texts about others alone when the name is short or is part of another word. Vornik no longer searches texts by an identifier that stands in everybody's texts, such as one letter or a number under five digits; `vornikctl subject identify` refuses such a name and asks for the full one. Enter full names: a person recorded only as "Will" is also removed where a sentence begins with that word.
- Deleting memory by hand (`vornikctl memory evict`, `memory wipe`, the console) now stops when records are under a restriction (GDPR Art 18) and says how many. `--confirm-restricted`, or the box in the console, deletes them too; for an eviction the audit record says so. A restriction set while a project is being deleted now stops the deletion of its database records, or waits until it has ended.
- A person's access report, erasure and restriction now include their own chat messages, those chats' conversations and the assistant's notes about them, without an administrator linking each one. Record the person's accounts and chat identities first (`vornikctl subject identify`); the access and erasure reports say what could not be matched. Erasing somebody who wrote in a Slack, GitHub or Telegram group makes the assistant forget that group's conversation; a restriction pauses its use for the whole group. Earlier reports and erasures may have missed chats that nobody had linked: consider repeating them.
- Fix-It no longer offers to turn on the configuration assistant or the architect consultation, which always failed; it names the command to run.
- Memory clean-up commands and the purge of parked graph data keep what a restriction of processing covers, relations included. A confirmed project deletion no longer covers a restriction that is set right after the confirmation.
- On PostgreSQL, a project's list of held-back memory texts opens again after the file of one of them was deleted.
- Removed the metric `vornik_blackbox_export_bundles_total`, which was always 0.
- Turning the consultation of the remote architect on or off, or changing its peer, is recorded in the audit log.
- Settings of the configuration assistant, its pause included, apply on a configuration reload. Before, they needed a restart, although the doctor said that they were on.
- With `retention.task_messages_days` set, old messages are deleted also when a question is older than the limit and its answer is not.
- **Erasing one person's words changes only the records that hold them.** Before, it could overwrite the same person's other ratings and mission messages with the same text. Texts that an earlier erasure overwrote cannot be restored.
- **Deleting a project removes more at once:** its ratings, the stored texts of its steps and the system prompts of its chats, also when retention is off. A text that another project uses too stays.
- **The retention sweep no longer deletes a prompt that a running step or a chat turn has just saved.**
- **Settings that have no effect now say so** in the reference and the examples, and `vornikctl doctor feature enable` no longer switches them on. `blackbox.replay_safe_tools` (Enterprise) decides again which tools a replay may run for real; an empty list means none.
- **The clean-up keeps the records of a person whose data is restricted (GDPR Art 18).** It says how many it kept, and deletes them after the restriction is lifted. Deleting a project that has such records stops, says how many records of how many people they are, and goes on only when an administrator, or a managed instance's owner, confirms: `confirm_restricted` over REST, `--confirm-restricted` in `vornikctl`, a tick box in the console. The audit log records who.
- **Restricting a person's data now covers the messages they wrote in tasks.** Agents and models no longer use them, including those written while the restriction holds. A task that waits for that person's answer does not see it. Lifting the restriction ends this.
- **Vornik warns when every agent shares the host's network.** If `runtime.default_network` is `host`, each role that sets no network of its own can reach everything the host can. The start log and `vornikctl doctor` now say so and name what to set instead: `egress` or `daemon-only`. Nothing is refused, so an installation that chose it keeps working.
- **Containers of finished tasks that never started, or were paused, are removed** with their volumes, ten minutes after the task ended. They used to stay for ever.
- **A role's `cpu` and `memory` are recorded but not applied, and the documentation now says so.** `runtime.agent_memory_limit` sets the memory limit of every agent container. For roles that need the internet, the settings reference names the network mode `egress`.
- **A person's copy of their data, and its deletion, include every message they wrote in a task,** also in other people's tasks. Both reports say how many messages have no known author.
- **`vornikctl secrets scan-history` no longer stops after ten minutes.** It shows its progress, and a run that you stop is recorded in the audit trail as incomplete. With `--apply` it now also cleans stored step prompts, where it used to fail, and the safety checks of chat tool calls: run it once after the upgrade. The same time limit is gone from `memory prune-orphaned-entities` and `memory backfill-entity-mentions`.
- **Looking for secrets in text is about 8 to 10 times faster** (measured on made-up text).
- **With retention on, everything stored about a run goes when the run goes:** its event log, hints, stored inputs, prompts and results, and error texts. Until now these stayed, also after you deleted the project. Figures for quality trends stay. An erasure says when such leftovers are still stored, and stays open until a retention run has removed them.
- **The repair chat files a setting change as a proposal, with a button that opens it.** You see the change in Control plane and approve and apply it there. It can also propose a role's output limit or model. A change that cannot be made is refused with the reason, and an answer that proposes nothing says so. Until now the chat could say that it had proposed a change when it had not.
- **Security: a record of an approval names the person who gave it.** Until now everybody who signed in in a browser was recorded under one shared name, and over the API the approver was whatever name the request gave, so a proposer could approve their own change under a second name. Records now carry the account or key that was used. Old records stay as they are, and older drafts and ratings remain available.
- A report put together from several subtasks now says when the findings of one could not be read. Until now that part was missing without a word.
- An open question whether to save a chat note for everyone is deleted 1 day after it expired. The record of who allowed such a note is deleted after 97 days when the retention sweeper is on.
- **With retention on, the safety checks of tool calls are deleted at the age set for the tool-call audit** (`retention.tool_audit_days`, 180 days by default). They hold the arguments of each checked call, which can name a person. Until now only deleting the project removed them. Passwords and keys in the arguments are now replaced before they are stored or sent to the model that reviews the check.
- **An erasure decides about every kind of record.** It now also removes or masks the person in setup conversations, texts held back from memory, device labels, skill authors, requests between projects, and the sign-ins of connected assistants and services. The report names every kind of record that stays, and why.
- With several daemons on one configuration, only the one that writes it saves the autonomy switch, a tool subscription and the doctor's repairs. The others say that nothing was saved.
- With S3 storage, files reach every place that uses them: subtasks, chat, e-mail and document reading. When a file cannot be read, the message or the task says so.
- **Erasing a person's data removes the text and video frames taken from their documents,** and what memory made of them. Until now only the record went, and the report said deleted. A document that also concerns other people is not erased by itself; the report names it.
- **Deleting data deletes its files.** Retention, the erasure of a person's data and the deletion of a project now remove the files too, also on S3. Until now some files stayed after their record was gone.
- **A setting you switch off stays off.** Importing a skill or composing a project could drop a `false` or `0` from a swarm or workflow file, which turned the setting on again. Saving a project's settings form could also switch its configuration assistant off. If the assistant is off in a project where you did not choose that, set it to "unset" in the form.
- **A task that fails after an approval or a pause is tried again.** Before, it could stay open for ever and nobody was told. Vornik also releases the tasks that an earlier version left this way, when it starts.
- **A task that waits keeps waiting after a restart.** After a restart, a task that waited for an approval, for its subtasks or for you could run again from its first step, or fail on its last attempt. No approval was skipped.
- **A role that may not delegate can no longer create tasks.** The setting `delegationAllowed: false` was shown to the model but not enforced. The step now says why it was refused, and the audit log records it. The swarm editor and the project wizard keep the setting as you chose it. A role that leaves the setting out may still delegate; from 2027.2 it may not, and `vornikctl doctor` names such roles.
- **A private key is removed whole.** From what a model reads and from stored text, Vornik now takes out the whole key; before, only its first line was reliably removed, and PGP and encrypted private keys were not recognised. An entry of your secrets allowlist that holds a key's first line no longer lets a real key through. Text stored earlier can still hold the rest of a key: on PostgreSQL, run `vornikctl secrets scan-history` once after the upgrade to see what it finds, then again with `--apply` to clean it.
- **A credential inside another one is removed whole.** A tool answer that held one inside the other could leave part of it for the model to read.
- **Learned hints are judged only on results that could be read.** After a database fault Vornik could count a hint as helpful, or as useless, without knowing.
- **An erasure reaches more of a person's data.** It now also covers sessions, reminders, tasks and missions, and it no longer deletes another person's private chat that only mentions them. Both reports name what stays and why. A running task and an active mission wait: run the erasure again when they have ended.
- **Telegram bot tokens are recognised as secrets.** Vornik replaces one with `[REDACTED:telegram_bot_token]`, also inside a Telegram address. A webhook delivery or a backlog deposit that contains one is refused. Installations with their own patterns get this too; `secrets.patterns.disable` turns it off. Text stored earlier changes only when you run `vornikctl secrets scan-history --apply`. When two secrets overlap, the end of the second one no longer stays readable.
- **Security: an upgrade no longer trusts files the service user can change.** On package installs, a managed upgrade keeps its state and snapshot in `/var/lib/vornik-upgrade`, which only root can change. Before, a taken-over Vornik service could have made a rollback run commands as root. The upgrade to this release still runs the installed, older script.
- **A short database restart no longer costs a finished step.** When PostgreSQL is away for up to a minute, a running job goes on as soon as the database is back, and a step that had finished is not run again.
- **Clearer answer to a person who asks for their data.** The report uses plain words, names more kinds of recipients and purposes, and says that the operator decides about records that also concern other people.
- **Use and cost of a key are shown to administrators only.** A project's members see the project's totals and their own rows, in the console, the API and `vornikctl`.
- **Backup and restore stay inside the workspaces.** A backup no longer follows a link that an agent swaps into a workspace while it runs, and a restore no longer writes through a link left there.
- **`require_declared_tools` works.** The setting was read and never used, so a server with undeclared write tools was connected with only a warning. A project's own entry can carry it too. A project that subscribes to a server by name now also takes its `timeout_seconds`.
- **Saving a project's tools on the configuration page keeps every setting.** A save dropped a server's safety settings, its timeout, and the command of a local server.
- **Agents follow the release.** An install from the rpm or deb package kept the first agent image it ever got. The daemon now checks the image when it starts and replaces one of another release, by the digest that the release signed. The old one is kept as `vornik-agent:previous`. `vornikctl doctor --fix` does it on demand.
- **A briefly locked SQLite database no longer fails your task.** When a slow disk holds the database for more than 5 seconds, Vornik repeats the write instead of the finished step. A run it still has to stop keeps its attempt, twice in a row at most. A task that allows only one attempt can still fail once a step has run. PostgreSQL installations are not affected.
- **On SQLite, parallel tasks no longer lose work to a locked database.** Changes are now put on disk about once a second. The price: a power cut or a crash of the operating system can lose about the last second of work, or more when the disk had stopped answering. A restart of Vornik loses nothing. Removed access, used one-time codes and requested erasures are on disk before Vornik confirms them. PostgreSQL is not affected.
- **Log forwarding (Enterprise) says when it drops events.** The log names the cause, a full queue or a collector that does not take them, and the number dropped: at most one line a minute for each cause.
- **More doctor checks:** `write_judge` (the judge is of another model family), `agent_image_release` (agents run this release's image) and `role_thinking_cap` (a role's cap on thinking is below its output limit).
- **The legal pack is updated**, in force from 1 January 2027: privacy notice 1.5, terms 1.2, data processing agreement 1.1 and sub-processors 1.2. Privacy notice 1.6 follows on 15 January 2027. The template for your own data processing agreement is at version 1.3.
- **A person's data report names every log that is kept.** The access report named 3 of the kept logs; it now names all of them, each with its legal ground, as the erasure report did. The Article 30 record template now says that the memory policy log holds the API key or device that asked.
- **Security update:** the cryptography library `circl` is at 1.6.3 (GO-2026-4550).
- **Retention deletes closed tasks.** A task that a person closed was never deleted, whatever its age. It is now deleted after `retention.tasks_days` (60 by default) like every other finished task, with its executions. The first sweep after the upgrade removes the old ones, on installations where retention is on. A closed task also releases its budget reservation at the next check, not after 6 hours.

**Security review**

- **A git repository that an agent leaves in its workspace runs nothing on the host.** Vornik's own git commands looked into such a repository and ran the programs its settings named. Its files are not committed; the log names it.
- **Only an administrator does an administrator's work.** A person with access to a project could give their own key the right to approve skills, change the project's other keys, and in Telegram approve skills or switch autopilot. A person with every project could replace the installation's Telegram bot. You can still make, limit and revoke your own companion key; it stops when your account does.
- **An account that has no project yet cannot use the models,** and a call can no longer be kept out of the usage and audit records by a header it sends.
- **A page on a neighbouring subdomain cannot act in your console or on your phone's approval pages.** This holds also for a browser that signs in with a key as its password. A console page left open during the upgrade may refuse one click; try again. A visitor who is not signed in no longer sees how many requests wait.
- **A task's built-in tools are checked by Vornik itself.** A role needs `query_api`, `list_apis`, `backlog_deposit`, `forge_diff_part`, `get_conversation_window` or `summarize_thread` in its list to use them, also from a script.
- **What a page says cannot settle in the assistant.** A correction from a chat is stored as an ordinary note, checked for secrets and kept for 90 days, no longer as a verified fact. When the chat holds text from outside, you confirm a change of your profile. A finished task's words and the notes a coding assistant gets at its start are marked as data.
- **A mission that has read outside text sends nothing out through a read.** It calls a connected tool only with addresses, search words and longer numbers that stand in its instructions; other reads it gives to a task.
- **A connected service cannot redirect your sign-in.** If it names another sign-in service, Vornik sends nothing there and asks you to sign in again.
- **The web reader connects only to the address it checked,** also for images, calendars and short links.
- **Backups, support bundles and the updater's database dump are readable only by the user who made them.** `vornikctl` run as root takes no settings from files that the service user can write.
- **A public problem report names nothing of yours.** The names of your projects, hosts, users and paths are replaced with placeholders such as `<project-1>`. Read the text before you send it: a name in free text can still be there.
- **Messages on Vornik's pages are Vornik's own.** A link could put its own sentence into the notices of eight pages.
- **You see every character you approve.** Invisible characters and those that turn the direction of a text are written out, such as `\u202e`. A notification no longer holds text your assistant wrote; the approval page shows it, marked as not checked.
- **An agent uses only the models of its own role.** It could send its work to any model you have configured.
- **A key's spending limit counts the tasks that are still open,** and the integrations page limits help questions, which count in the project's budget, and connection tests.
- **A skill that holds a password, key or token is refused** before it is stored. The answer names the kind of secret, not its value.
- **An app's access token, a call ticket and a GitHub Actions token work only where they are meant to,** and one app cannot disconnect another. One address can sign up at most 50 new apps an hour.
- **A key with narrow rights keeps them.** A companion key limited to some workflows sees and cancels only their tasks, and a limited key no longer reads a project over git when a browser session comes with it.
- **Why a model provider failed is for an administrator only** in the list of models, and the installation's health on the home page only for an administrator or the instance's owner.
- **A partner's A2A key reads, follows and redirects only the tasks it started.**
- **An e-mail answer goes to the person who wrote,** and knowing a message id no longer opens somebody else's conversation.
- **In a Telegram group Vornik knows who wrote what,** does not take one member's words for another's instructions, and keeps what a tool read to the turn that asked. The bot refuses a stranger once in ten minutes, task lists hide mail addresses and paths, and two photos no longer replace each other.
- **Vornik warns when agents reach the internet because nobody chose a network,** at its start and in `vornikctl doctor`.
- **`vornikctl restore` refuses a backup that runs a program on the database server** or adds an unknown extension. It cannot find every such trick: restore only backups you trust.
- **A small picture that unpacks to a huge one no longer stops the web tool.** Accepting the licence as root cannot change another file's permissions.

**Projects**

- **A step that changes project files and hands out sub-tasks no longer loses those files.** In the adaptive workflow, and in a workflow with `resume_after_children`, they were deleted when the task went on after its sub-tasks, and the task still ended as completed. If they cannot be merged into the project, the task's conversation says where they are kept.
- **A finished job always delivers its result.** When Vornik removed something that looked like a password or a key, the whole result could be lost and a mission was told "Error".
- **A resumed task goes on where it stopped,** from the web page, the API and `vornikctl` alike. The API and `vornikctl` started it over and paid for its finished steps again.
- **Security: Resume does not approve anything.** When a task was paused while it waited for an approval, Resume on the task page approved the step without saying so. Now the task waits for the approval again; give it in the live view.
- **Security: an approval releases only the step you decided on.** A repeated call to resume a run could approve the next approval step too, which nobody had seen. The call can now name the step in `step_id` and is refused with 409 when another step waits. The live view always names it. When a workflow comes back to the same approval step, `waiting_since` tells the two waits apart. A client that sends no `step_id` works as before.
- **Security: every approval is on record with the person who gave it.** The approval of a workflow step, and an approval or rejection with a Telegram button, left no record in the task's conversation. The record of a task approval named nobody, and a click that was refused could leave a false one.
- **No step starts at the project's daily or monthly cap.** A retried or approved task made one or two more model calls over the cap. It now waits and asks you whether to resume or to cancel. It does not go on by itself the next day.
- **A step that ran out of money no longer counts as done.** The task ended as completed with part of its work missing. The step now fails, and an answer that was already complete is kept. This needs the agent image of this release.
- **"Increase budget" asks for the amount.** The form had no field for it. `vornikctl` takes it as `--budget-usd`. Raising a task's budget is an administrator's decision.
- **Refused tasks hold no money back.** Several identical requests at once could reserve budget for up to six hours for tasks that were never created.
- **A mission wakes when you raise the cap.** It slept until midnight UTC.
- **A task that you paused after a daemon restart stays paused at the next restart.** Until now the next start could resume it.
- **Connecting a service for one project no longer replaces the password of a project with almost the same name,** such as `a-b` and `a_b`. The save is refused and says what to do.
- **"Help me fix this" works for project members,** and the repair chat keeps the conversation from one message to the next. Until now each message after the first opened a new chat.
- **"Help me fix this" names the first cause.** It read a failed job's steps in the wrong order and could propose a change that treats only the last error.
- **The repair chat and the new-project chat look and work like Ask:** the same box, round send button and bubbles, and Enter sends. A message that fails goes back into the box.
- **Only an administrator can change the installation's settings from the repair chat.** Until now a member of one project could, for any setting. A member still sees what the chat proposes, with the exact setting and value. A repair chat belongs to the person who opened it; chats opened before the upgrade do not open again.
- **Only an administrator can archive, restore or delete a project,** or change its brief and start its setup wizard; on a managed instance the owner can too. Until now every person and key with access to the project could.
- **Forms no longer name other projects' own workflows and teams.** This is for people and keys limited to a project, in the project settings and new-task forms.
- **Security: an API key limited to a project no longer opens console pages that serve the whole installation.** Such a key could read the audit page and change or delete a swarm or workflow of another project. If somebody you would not trust with your other projects has such a key, check your swarms and workflows after the update. A script that reads or saves them through the console with a project's key now gets 403: give it an administrator's key.
- **Deleting a project removes the swarm and workflows that belong to it alone:** an assistant's own, and a project's copies. Shared ones stay, and Vornik names those no project uses any more.
- **A workflow in use cannot be deleted by mistake.** The console now counts every setting and step that names it, not only a project's default workflow, and says where it is used.
- **Safer moves from Community, and restarts you can trust.** `migrate-ce` refuses a service user that does not exist, even with `--accept-gaps`, and stops when it cannot read a secrets file. **Restart now** and the setup page recognise the restarted Vornik, however fast it was. A memory listing filtered by author says how many results the filter held back.
- **The weekly issue grooming finishes when a step skips a page.** Vornik now picks each page and repeats one whose file is missing. It reads up to 450 open issues (was 300), says whether it reached the end, and writes nothing unless every flagged issue was checked. Upgrade Vornik before you update the `issue-triage` workflow to 2.8.0: an older Vornik refuses it.
- **A step that works through many issues is no longer stopped as a loop.** An agent that put the same label on a dozen different issues was taken for one repeating itself, because the check leaves numbers out.
- **An agent that reads the same files in circles is brought to an answer.** Checks for loops compared a call only with the one before it, so an agent could go around three files until its step limit, and the job started over. Now it is told when its reading brings nothing new, and after 20 such calls its tools are taken away and it is asked for its answer. A change to a file, a command or a live lookup starts the count again.
- **A step that uses up its tool calls can still write its file.** When a step must write a file (`require_output_glob`) and has not, the agent gets up to two more turns that can only write it. Before, its last turn had no tools, so the step failed. Both changes need the agent image of this release.
- **You are told when a service your autonomous project needs is down.** When the check before a run (`autonomy.preCheck`) finds it unreachable on 2 ticks in a row, the project's operators get one alert, and one message when it answers again. `autonomy.preCheckAlertAfter` changes the number. Needs `steering_operator_alert`. These ticks are recorded as `DEPENDENCY_DOWN`, no longer as `PRECHECK_SKIPPED`.
- **GitHub Actions sign-in is harder to abuse.** Vornik fetches GitHub's signing keys at most once in 30 seconds, so a stranger who sends made-up tokens cannot make it send requests. The guide now has a complete example workflow.
- **A managed instance can be upgraded before anyone has set up a model.** The upgrade used to roll back. It now compares the new version with how the instance answered just before, and rolls back only for something that got worse.
- **Turning autonomy on or off no longer undoes a console edit** made at the same moment.
- **One slow model provider no longer delays calls to the others** while Vornik refreshes its model list.
- **A waiting task no longer says that it needs you.** When a task only waits for an outside event, Vornik sends no "needs your input" and no "finished" message.
- **A task that asks you a question is no longer reported as finished.** The chat, the web chat and the Telegram topic show the question. If the task is then cancelled or closed, everyone who was waiting is told, an app connected over A2A included, and a recurring scheduled update runs again at its next time.
- **A repeating scheduled update no longer stops for good** when one of its runs is ended by the watchdog or by a restart. Updates that had already stopped start again by themselves after the upgrade, with one late message each.
- **A task that waits for work in another project always continues when that work is done.** When the result arrived at the same moment as the waiting task looked for it, the task waited for ever.
- **A task that waits for a date continues when the date comes**, however many others are waiting. Proposals to close a task are closed after 14 days, as documented. Old ones that were missed are closed after the upgrade.
- **You can upgrade while Vornik works.** `vornik-update.sh` holds new tasks and gives running ones up to 10 minutes to finish (`--drain-minutes`). A step still running then starts again after the restart, at no cost to the task. The update TO 2027.1.0 still interrupts tasks the old way: look for paused tasks after it. `scripts/deploy-idle-gate.sh --drain` holds new tasks too, for up to 20 minutes.
- **`vornikctl doctor` works right after a package install.** The generated key is now an admin key, and the installer shows how to read it instead of printing it into the package manager's log. On an existing install, add your key to `admin.allowed_keys`.
- **Installing through a coding agent is clearer.** The page says when the install is finished, you type your model key in your own terminal, and the installer asks for missing packages with one command when it cannot ask for your password.
- **Writes that follow outside text can also be held when only a subtask read it.** Set `taint_lineage.include_subtasks`. It is off by default, so nothing changes; we recommend it for new installations that use `enforce` or `judge`.
- **Messages bring only the files meant for you.** A workflow can name its result files in `deliverables`; reminders and chat messages then send only those and say how many others stay with the task. The weekly grooming and the two larger research workflows do so; all others send every file, as before. An agent's transcript is no longer sent as if it were a result.
- **A busy project takes more changes at once.** You can add a project, or change a project's display name, its limit on tasks at once or its Slack allowlists, while its tasks run. A change that a running task reads, such as permissions or a budget, still waits and holds back the rest; the message names what waits and why.
- **The web reader's browser cannot be sent into your private network.** It checks every connection, also of a redirect, a popup or a worker, and uses only the address that passed. A redirect outside the allowed hosts is stopped before it is sent, and an approved web form is not forwarded to a host outside the write allowlist. Redirects through plain `http://` pages are refused, and the browser ignores proxy environment variables. Needs the new scraper image.
- **The web reader opens pages that a site sends as a file.** `web_fetch` reads HTML, plain text, XML, JSON and CSV that a website offers as a download, for example the text of a public tender, up to 8 MiB. For any other file type the error names the type. Needs the new scraper image.
- **Every agent step runs in its own container.** With `runtime.warm_pool.enabled` on (off by default), a role with `runtimePolicy: warm` kept its container, and a program left there could forge the next task's result. `warm` still loads and means `ephemeral`; `runtime.warm_pool` has no effect, and Vornik warns when it is on. Such a step now keeps its full record, survives a restart and follows `tool_budget`; it starts about 0.3 seconds later. `vornik_warm_pool_*` metrics are gone.
- **Vornik no longer stops your other containers to repair Podman.** When a container could not start because of Podman's "pause process", Vornik ran `podman system migrate`, which stops every container of the user. It now does so only when that user has no live container. Otherwise the step fails, and its error names the command and what it stops.
- **A corrected answer is checked like the first one.** When a brokered workflow's answer broke its schema, Vornik asked the agent to correct it, but did not check the correction. The run could end as completed without a usable answer. Now such a run ends as failed. `result` always refused such an answer, so none reached a client.
- **The Codex plugin reports its own version.** Your logs always showed 0.45.8. Plugin versions: Claude Code 0.56.9, Codex 0.48.9.
- **The key you get when moving from Community is an admin key.** `migrate-ce` printed one that `vornikctl doctor` and the other operator commands refused.
- **`vornikctl doctor --fix` always says what it did with the agent image**, or why it did nothing. The command it prints for the daemon's user works from any directory.
- **Memory search is faster, most of all for a small project beside large ones.** An agent also waits longer for a slow search instead of getting an error.
- **A recall can look deeper.** The new setting `memory.search_candidates_per_arm` (20 by default, up to 200) lets a limit of 50 return 50 notes. Search rounds that find nothing new no longer cost a model call. The new setting `memory.recall_hint_without_reranker` (off by default) lets a delegation show a memory hint without the reranker; in our test it was wrong for 3 of 16 unrelated prompts. What a recall returns by default does not change.
- **The memory benchmark was run on this release: recall 0.9803, 0.0048 lower than in 2026.11.7.** The 2026.11.7 code gives the same lower figure today, so the likely cause is the embedding server. More candidates showed no gain. See [Results by release](../benchmarks/results.md#longmemeval-retrieval-all-six-abilities-tier-2-cold-corpus).
- **The health check knows the release's own agent image.** It called the signed image outdated and a development build current. The package's `images.json` now names its release instead of image digests. Read the digests from the signed `vornik-agent-digests.txt`.
- **Go projects can run their tests without a network.** Declare `ecosystem: go` with `lockfile: go.sum` in the project's `dependencies:` and run `vornikctl deps install <project>`. Agents then get the modules read-only, and `go test`, `go vet` and `go build` work offline. Read the changes to `go.mod` and run the install again whenever `go.mod` or `go.sum` changes; until then the project's steps do not start. Private modules are not supported.
- **Dependencies on hosts without internet, and after an image change.** `vornikctl deps install <project> --from <directory>` installs Go modules as well as Python wheels with no network; a failed online install prints the command that fills the directory. `--reinstall` replaces packages that were installed for another agent image and keeps the previous copy until you remove it.
- **A mission's job that ends without a draft says what it left behind.** Vornik counts the commits the job kept and did not publish, and tells the mission and you, on the job's page, how many there are and where. If your workflow first asks whether a bug is still there, let it compare with the default branch ([wording](../guides/missions.md#let-it-work-on-github-or-gitlab-issues)).
- **A mission links the draft its job opened.**
- **The ready-made missions were run on a small local model and corrected.** They report only what you asked for, keep a page's facts when a source cannot be read, get weekdays right, and tell you where to end them. `vornikctl mission show` says when no channel brings you the reports.
- **Missions keep going when a project's dependencies change.** A new lock file on the default branch stopped every task until somebody ran `vornikctl deps install`. `vornikctl deps install --all` now installs what is missing for every project, and a timer can run it every 10 minutes. It is off: read in the zero-egress guide who can then decide what your host downloads, then turn it on with `systemctl --user enable --now vornik-deps.timer` (Enterprise packages: `sudo systemctl enable --now vornik-enterprise-deps.timer`). A task that finds its dependencies missing waits half an hour for them without losing an attempt, and a mission can take the same issue again.
- **Old copies of a project's packages no longer fill the disk.** `vornikctl deps prune` lists the installed copies that nothing needs and that were not used for 7 days, with their size; `--apply` deletes them. The dependency timer does it after each install. When a project or the list of containers cannot be read, nothing is deleted. Restart Vornik before the first removal: an older version does not record which copy it uses.
- **A mission's messages link to its files.** Where a message names a file that one of the mission's own jobs made, the mission page now shows the file's name as a link instead of a long id.
- **`vornikctl deps install` installs what the tasks need.** Tasks of a mission, a forge or a refreshed project start from origin's branch; the command read only the project's checkout, and could answer "already installed" while every task failed. It now reads both and names the commit.
- **The second model that approves writes keeps deciding after many memory searches.** One job with more than 16 different searches made every later draft of its mission wait for you. A job that read more than 16 pages or issues still does. If that model was not asked, the task page says why.
- **Agents of a project with installed Python packages start.** Such an agent stopped at once unless its role set `PATH` itself. Nothing needs to be installed again.
- **"Nothing was sent" is true when Vornik says it.** After submitting a web form,
  the assistant said so also when the form had been sent and the site answered with
  an error, so you could send it twice. Such a submission is now `unknown` until you check. A form the page held back no longer counts as
  submitted, and a refused submit keeps your approval.
- **Reply to a question in Telegram.** A reply to a question notice now reaches the
  task; it used to go to the general chat. A spending or untrusted-input decision is
  no longer taken from a typed reply: Vornik says to use the web UI. A second question within 30 seconds is announced, and in Slack you can answer
  a question from a task that your own task started.
- **"Re-extract" no longer loses a document** when its original file is gone or cannot be read.
- **An agent's search inside one file finds what is there.** It answered "no matches" for every file. A path that does not exist is now an error.

### Known issues

- **Some tools pass on text by others without marking it as outside text**: memory recall that your assistant calls itself and, in chat, a task's end message and an API's answer. The chat tools are still scanned for hidden instructions.
- **A task that read a hostile page can still pass data on in the address of a page it opens or a search it makes.** A mission's own turns are held back from this. Give roles that handle private data no internet access, or an allowlist.

### The name

Henri Coandă (1886–1972), an engineer from Bucharest, described in the 1930s how a jet of air or water clings to a curved surface beside it: the Coandă effect. He also said that his ducted-fan aircraft of 1910 flew. Historians doubt it. Some aircraft use the effect for more lift on a short runway. Bucharest's international airport has carried his name since 2004.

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

## Earlier releases

One line per release. Upgrade requirements are kept in full.

### 2026.10.x

- **2026.10.7** — A security release: the operator's surface needs an admin-class key, and each install has a database password of its own; memory no longer mixes repositories.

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

- **2026.10.6** — A security, compliance and "no silent hang" release: starts, calls and checks that could wait for ever now have a time limit.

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

- **2026.10.5** — The new brand, pairing and approving over HTTPS only, and standing grants you can see and end.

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

- **2026.10.4** — Paired phones stay paired; recipes, document input and a model per role.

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

- **2026.10.3** — `vornikctl` for macOS is attached to the release; `hermes vornik connect` connects Hermes in one command.
- **2026.10.2** — Your assistant can set up Vornik, with your approval on a paired phone; the project moved to github.com/EaseIT-cz/vornik, and releases carry binaries.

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

- **2026.10.1** — Security fixes from an external scan and safer quickstart defaults; Vornik as the broker for a front-end agent.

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
