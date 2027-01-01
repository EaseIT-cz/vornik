---
sources:
    - path: https://docs.vornik.io
      sha256: a8e195afa18dcebe5b1e1cc6d1e5a2aaa2f05bf454f88ba415b50c1dec37cd42
---
# Troubleshooting

Start with the four quick checks below; they locate most problems. The
sections after them go by symptom. For a setting, see the
[Configuration reference](../reference/configuration.md); for a command, the
[vornikctl reference](../reference/vornikctl.md).

## Quick checks

Run these in order whenever something looks wrong:

```bash
# Is the daemon alive?
curl -s http://localhost:8080/healthz

# Is it ready to work? (database, scheduler, chat, and more; see below)
curl -s http://localhost:8080/readyz

# Does the container runtime work?
podman info

# What do the built-in diagnostics say?
vornikctl doctor
```

### What `/readyz` checks

`/readyz` answers 200 `ready` when every check passes, and 503 `not-ready`
when one fails. The response lists each check by name; the reason is in the
daemon's log, never in the response. The checks:

- **`database`**: the daemon can reach its database.
- **`scheduler_heartbeat`**: the scheduler ticked recently.
- **`chat_provider`**, present when chat is turned on (`chat.enabled`):
  fails when the chat key is wrong, the provider does not answer, or chat
  could not start at all, for example because the key is empty. Its reach
  test spends no tokens. When chat could not start, the startup log names the
  missing setting and its file (`vornik.env` or `secrets/chat.env`): set it
  and restart.
- **`retention_sweeper`** and **`relay_upstream`**: present only when those
  features run.

A load balancer or a Kubernetes probe should ask `/readyz?for=traffic`. It leaves
`chat_provider` out, because the console, approvals and the API work without the
model. The Helm chart asks this.

A daemon that has not turned chat on has no `chat_provider` check, so a fresh
install reads `ready` before you set up chat.

### What `vornikctl doctor` checks

`vornikctl doctor` checks configuration, database schema, the container
runtime, agent images and stuck tasks, and tells you what to do about each
finding. It is the fastest way to locate a problem.

Most checks run in the daemon. Four host checks (`podman_config`,
`agent_images`, `agent_image_uid`, `image_freshness`) need podman, skopeo or
systemctl, so `vornikctl doctor` runs them itself, on the machine where you
run it, and merges them into the report. The daemon never runs a program on a
request, so its own `/api/v1/doctor` answer lists them as one `host_checks`
entry pointing here. Run `vornikctl doctor` on the machine that runs the
daemon, or the host checks mean nothing.

Four checks worth knowing by name:

- **`model_health`** looks at the last 24 hours. It flags a model that fails
  too often or returns near-empty output, and recommends the role's
  configured fallback model. Failures that were not the model's (the agent's
  container could not start or could not read its files) are counted
  separately; when they are most of what went wrong, the check points you at
  the host (`agent_image_uid`, `image_freshness`), not the model. When the
  provider refuses your account for a usage or rate limit
  (`UPSTREAM_RATE_LIMITED`), it reports how many failures that caused: raise
  your quota or wait for the reset. It never switches models for you; you
  swap a model under a live swarm yourself.
- **`config_crlf`** finds config files saved with Windows (CRLF) line
  endings, a common cause of phantom drift (see
  [Configuration drift after editing in the UI](#configuration-drift-after-editing-in-the-ui)).
  `vornikctl doctor --fix` converts them to LF in place.
- **`model_route_coverage`** confirms that the running chat router routes
  every model a role uses (including the default routes an enabled provider
  adds) and that each has a pricing entry. Otherwise a model goes to an
  unintended catch-all, or its cost is estimated silently.
- **`chat_model_fallback`** warns when `chat.model` has no twin in
  `chat.router.model_fallbacks`, or its twin is on the same provider. Without
  a twin on another provider, a quota or rate limit (429) on the chat model
  fails every chat turn until it recovers. With one, the reply says which
  model answered.

### Collect evidence before asking for help

Run `vornikctl support-report` first. It writes one `tar.gz` with the logs,
audit, config and a doctor diagnosis, redacted by default:

```bash
# Everything tied to one task
vornikctl support-report --task <task-id>

# Or a time window (a timestamp, or a duration like 2h / 90m)
vornikctl support-report --since 2h

# Preview what would be collected; writes nothing
vornikctl support-report --task <task-id> --dry-run
```

Give exactly one of `--task` or `--since`. Everything passes Vornik's secret
detector before it is written, so the redacted bundle is safe to send to
support@vornik.io.

## The daemon will not start

A daemon that exits at once names the reason in its first log lines:

| What you see | Cause | Fix |
|---|---|---|
| `failed to load configuration` | The config file is missing or is not valid YAML | Check which path Vornik reads and validate the YAML. See [Configuration reference](../reference/configuration.md). |
| `failed to connect to PostgreSQL` | The database is not reachable | See [Database problems](#database-problems). |
| `failed to initialize runtime manager` | The container runtime is missing or not found | See [Containers will not run](#containers-will-not-run). |
| `scheduler already started` | A second Vornik process is running | Stop the duplicate, then start Vornik once. |

A daemon that starts and then keeps restarting usually started before its
database was ready. Start the database first.

### The daemon stops when you log out

!!! note "Symptom"
    Vornik becomes unreachable after you close your SSH session, and works
    again the next time you log in.

A per-user service stops with your login session unless lingering is on.
Turn it on once:

```bash
sudo loginctl enable-linger <your-username>
```

### The daemon will not stop, or is killed on restart

!!! note "Symptom"
    `systemctl --user restart vornik` hangs for the whole stop timeout, and
    the journal shows Vornik force-killed (SIGABRT) during shutdown.

Shutdown waits for in-flight requests, and a chat completion held open for
an agent's whole tool loop can outlast systemd's stop timeout; systemd then
kills the process. Vornik bounds this: graceful shutdown gets a fixed budget,
then open connections are closed so the process exits in time. Give it room
with `TimeoutStopSec=90s` on the unit (a user drop-in works).

Even so, pick the moment:

- Do not restart while tasks are `RUNNING` or `LEASED`, or during a chat
  conversation: in-flight work is dropped when the budget runs out.
- Check for live agent containers first, and wait until there are none:
  ```bash
  podman ps --filter label=vornik.managed=true
  ```

## Tasks are not running

### Tasks stay QUEUED

Nothing can run them. Check, in order:

1. **The container runtime.** If `podman info` errors, fix the runtime first
   (see [Containers will not run](#containers-will-not-run)).
2. **The concurrency limit.** Vornik runs a bounded number of tasks at once;
   when that many are `RUNNING`, new ones wait. This is expected: let them
   finish, or raise the limit in your config.
3. **The agent image.** A task cannot start without its image.
   `vornikctl doctor --fix` installs the one of your release.

### Tasks show RUNNING or LEASED, but nothing happens

The task was usually interrupted, for example by a restart, and not picked up
cleanly. Vornik recovers these on its own; to clear a stuck one now:

```bash
vornikctl task cancel <task-id> --project <project>
vornikctl task retry  <task-id> --project <project>
```

### A task failed instantly

A task that goes straight to `FAILED` failed before the agent did any work.
The execution shows the error:

```bash
vornikctl execution list --project <project> --status FAILED
vornikctl execution inspect <execution-id>
```

The usual causes: a missing container image, a mount path that does not
exist, or a permission problem in the container runtime.

### A step went around in circles, or used all its tool calls

A model can read the same files again and again. When reading and searching keeps
returning what the step has already seen at least twice, with nothing changed in
between, Vornik says so in the result from the 5th such call. At the 20th it takes the
tools away and asks for the answer. The step's outcome is then `degenerate_loop`. A step
that uses its whole tool-call budget is also asked for its answer; its outcome is
`iteration_exhausted`.

In both cases a step that must write a file (`require_output_glob`) and has not gets up
to two more turns in which it can only write that file.

If one role ends this way often, give it a smaller question, name the files it needs in
the prompt, or give the role a stronger model. Raise its tool-call budget only for
`iteration_exhausted`; it does not help a step that circles.

### Resume a failed task part-way

On the task's page in the web UI, **Retry** re-runs a failed execution. A
multi-step workflow can resume from the step that failed.

### "file does not exist" in a multi-step workflow

!!! note "Resolved"
    A later step (for example a writer after a researcher) once failed with
    `file does not exist` for a file the earlier step had produced. This is
    fixed; no action is needed.

It was a handoff bug, not storage or a broken mount. A step's outputs are now
saved to the artifact store and copied into the next step's workspace. A
current release does not hit it.

## Containers will not run

Every agent runs in a container. Without a working runtime, tasks queue and
never start.

```bash
# Installed and on your PATH?
which podman

# Does it run?
podman info

# A rootless setup also needs its socket
systemctl --user status podman.socket
systemctl --user start  podman.socket
```

### Image pull failures

Pull the image by hand to see the real error: a typo in the name, a registry
you are not logged in to, or no network.

```bash
podman pull <image-name>
podman images          # what you already have locally
```

### Permission or user-mapping errors

Rootless errors that mention `newuidmap`, `newgidmap` or a "pause process"
usually mean the user-namespace mapping needs a refresh. The command for it
**stops every container of your user**, other programs' containers too. Look at
what is running first:

```bash
podman ps --all          # paused containers show only with --all
podman system migrate    # stops all of them
```

Vornik runs this command by itself only when a container start fails with a
"pause process" error and no container of your user is live. Otherwise the
step fails, and its error says that the command was not run and why. When
`podman ps` fails too, Vornik does not run it: run it yourself.

If that does not help, check that your user has subordinate UID and GID
ranges. As a last resort, the runtime settings can run agents in the host
user namespace; see [Configuration reference](../reference/configuration.md).

### Leftover containers

Vornik labels its containers, so you can clean them up without touching
anything else:

```bash
# List Vornik's containers
podman ps -a --filter label=vornik.managed=true

# Remove the ones that have exited
podman rm $(podman ps -a --filter label=vornik.managed=true --filter status=exited -q)
```

## Chat is off, or replies never arrive

If inbound mail or a chat channel gets no answer, check `/readyz` first. A
failing `chat_provider` check means chat is not working: the daemon's log
says why (a wrong key, a provider that does not answer, or an empty chat
setting with the file it belongs in). Fix the setting and restart; a config
reload does not restart chat.

## Database problems

### The database is unreachable

A failing `database` check in `/readyz` means Vornik cannot reach its
database. Make sure it is running and accepting connections. Vornik
reconnects on its own once it recovers; check `/readyz` again to confirm.

### "sorry, too many clients already"

The PostgreSQL server has run out of connections. Each Vornik daemon may
open up to `database.max_open_conns` connections (default 25, and 0 means
that default, not unlimited), so several daemons on one server can ask for
more than its `max_connections`. Give each daemon a share that fits
together, keeping the server's reserved connections free, and restart them.
`vornikctl doctor` (`db_pool_headroom`) compares this daemon's pool with the
server's limit and the connections other clients hold now; it needs a role
that can see other roles' sessions (`pg_read_all_stats`), and says so when it
cannot. The `vornik_db_open_connections` metric shows the pool in use.

### Upgrade or migration errors

A migration error after an upgrade usually means a newer Vornik wrote the
database than the one now running (a downgrade). Run a matching or newer
build, or restore from a backup. Take a backup before every upgrade; the
[vornikctl reference](../reference/vornikctl.md) has the backup and restore
commands.

### The first start after an upgrade takes long

The first start of a new version upgrades the database. That usually takes a
second. A large database can take minutes: 100,000 tasks and 500,000 live events
took 24 seconds on PostgreSQL. From 2027.1.0 the log shows `database upgrade
started`, `still running` every 15 seconds with the step, and `finished`. The
daemon asks systemd for more time while it upgrades, so `TimeoutStartSec` does
not cut it off. A unit without `Type=notify` has no such limit.

**Wait for it. If it was cut off anyway, start the same version again.** On
PostgreSQL a migration that was cut off leaves nothing behind, and the next
start goes on with it. On SQLite each step is either undone or repeated. Go back
to the old version only with the backup from before the upgrade: PostgreSQL
refuses an older version once the first migration is in.

On SQLite a `vornikctl` command that opens the database upgrades it when it runs
before the new daemon. It then says so. When the upgrade took longer than the
command may run, the command asks you to run it again. Start the daemon first to
avoid that. Two programs cannot upgrade one SQLite file at once: the second waits
5 seconds for each step and then reports `database is locked`; run it again.

## Configuration drift after editing in the UI

!!! note "Symptom"
    A swarm, project or workflow you edited in the dashboard keeps showing as
    drifted between source and deployed config, though the content looks the
    same, and the drift returns after you reconcile it.

The cause is invisible Windows (CRLF, `\r\n`) line endings. Vornik reads them
fine, but `git` and diff tools see the deployed copy as changed against an LF
source tree. Saving through the UI now writes LF; to clean up files that
already drifted:

```bash
# Which files carry CRLF (the config_crlf check)
vornikctl doctor

# Convert them to LF in place
vornikctl doctor --fix
```

## Memory and semantic search

[Project memory](../features/memory-rag.md) searches by meaning as well as
by keyword.

### Search returns only keyword matches

!!! note "Symptom"
    Memory search works but never returns results by meaning, only literal
    keyword hits.

Search by meaning needs the `pgvector` extension in PostgreSQL. Without it,
Vornik falls back to keyword search without saying so. Install `pgvector`
(simplest: a PostgreSQL image that ships it), enable the extension in your
database, and restart Vornik. New content is embedded automatically once the
extension is there.

### Search errors mention a "dimensions" mismatch

The configured embedding model produces vectors of a different size from the
one the memory store started with. Keep one embedding model. To switch,
re-embed the existing memory with the new one; see
[Memory and RAG](../features/memory-rag.md) and the
[Configuration reference](../reference/configuration.md).

## Conversation channels

If a chat channel (a messaging bot, for example) stops answering or replies
look wrong, see [Conversation channels](../guides/conversation-channels.md)
for each channel's setup. Two things to check first:

- **Replies time out on long requests.** Some operations (large analyses,
  bulk memory reclassification) take longer than the default client timeout.
  Raise the request timeout for them; see
  [Workflows and LLM controls](../guides/workflows-and-llm-controls.md).
- **A channel replies twice.** With more than one Vornik instance, only one
  may own each polling channel. Webhook channels work behind a load balancer
  as they are.

## Costs look wrong or higher than expected

Vornik tracks LLM spend per project and enforces optional budgets. If spend
climbs unexpectedly:

- The spend panel on the project page breaks it down by role.
- A model that often produces malformed output costs more than its list
  price, because it is retried. Compare models by effective cost (spend per
  successful step).
- Set soft and hard budget limits, so a runaway loop is stopped.

See [Cost and caching](../guides/cost-and-caching.md).

## Still stuck?

- Run `vornikctl doctor` again and read every warning, not only the failures.
- Reproduce the problem in the web UI; it often shows an error the command
  line hides.
- Check the [Release notes](../release-notes/index.md) in case the behaviour
  changed recently.
- Confirm the setting in the
  [Configuration reference](../reference/configuration.md) is what you
  expect.
