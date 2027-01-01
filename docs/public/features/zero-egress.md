---
sources:
    - path: internal/runtime/container.go
      sha256: e71eee0f424ec2f2b8ed3a8ffcf35830ce8d287c9dc6d6887e506e17b41d3917
    - path: internal/runtime/manager.go
      sha256: beef264776146829ac6bd6efc121e424609190b8839a8f50a81b23629933dcdf
---
# Zero-egress / local-first execution

!!! note "Community Edition"

    Included in the free, open-source **Community Edition**. See [Editions](../editions.md).


vornik is built to run agents that have **no direct path to the internet**. Each
agent runs in its own rootless Podman container; in the zero-egress posture that
container has no network device at all. Anything that genuinely needs to leave
the host — an LLM completion, an MCP tool call, a broker request — is made by the
**daemon**, not the agent. The agent asks the daemon over a local socket; the
daemon is the only process with outbound access.

This makes vornik a natural fit for air-gapped and data-sensitive environments,
especially when paired with self-hosted, open-weight models.

## Container hardening

Every agent container is launched with the same baseline regardless of network
mode:

- `--cap-drop ALL` — no Linux capabilities,
- `--security-opt no-new-privileges` — no privilege escalation,
- a user-namespace mapping, and an optional non-root `--user`,
- a small set of scoped bind mounts (the step's input, output, and workspace);
  the project's `.git` is mounted read-only,
- a memory limit without swap, derived from the host's memory unless you set
  `runtime.agent_memory_limit`.

Two more are off by default: a read-only root filesystem
(`runtime.agent_read_only_root`) and a limit on processes
(`runtime.agent_pids_limit`).

## Network modes

A role's network access is one of five modes:

| Mode | What the container gets |
|------|-------------------------|
| `none` | no network device — fully isolated |
| `daemon-only` | no network device, **plus** a bind-mounted socket to the local daemon |
| `egress` | its own network namespace with outbound internet |
| `host` | shares the host network (denied unless explicitly allowed) |
| *(unset)* | inherits the daemon-wide default |

**`daemon-only` is the zero-egress workhorse.** On rootless Podman there is no
network setting that reaches the host daemon while blocking the internet, so
vornik removes the network device entirely and gives the agent a Unix socket to
the daemon instead. The daemon rewrites the agent's API, LLM, and memory
endpoints to that socket, then performs the real outbound calls itself. If no
daemon socket is configured the mount is simply omitted and the container stays
fully isolated — it **fails closed**, never open.

### Choosing modes per role

Set the mode on a swarm role, and the daemon-wide default for everything that
doesn't override it:

```yaml
# daemon config
runtime:
  default_network: daemon-only      # zero-egress by default
```

```yaml
# a swarm role that genuinely needs to fetch packages
roles:
  - name: builder
    runtime:
      network: egress
```

A typical setup runs reasoning/review roles on `daemon-only` and grants `egress`
only to the few roles that must install dependencies. An invalid
`default_network` value **fails closed to `daemon-only`**, so a typo can't
silently restore egress.

**Better than granting `egress`: declare the project's dependencies.** You
install them once with `vornikctl deps install <project>`, on the host that runs
the agents and as the user that runs the daemon. Every agent container of the
project then gets them read-only, and the roles stay on `daemon-only`:

```yaml
# in the project's config; one entry per ecosystem
dependencies:
  - ecosystem: pip
    lockfile: requirements.lock     # hash-pinned
  - ecosystem: go
    lockfile: go.sum                # go.mod is read from the same directory
```

The install runs inside the project's agent image, which must already be on the
host. The daemon itself never downloads or installs anything.

An install runs no package's build code. A pip lockfile may therefore hold only
pinned requirements with hashes and the options `--index-url`,
`--extra-index-url`, `--find-links`, `--trusted-host`, `--no-index`,
`--prefer-binary`, `--pre`, `--require-hashes` and `--only-binary :all:`, each on
its own line. Any other option, such as `--no-binary`, is refused with its line
number.

| | pip | go |
|---|---|---|
| downloads from | the package index | `proxy.golang.org`, checked against `go.sum` |
| host without a network | `--from <directory>` of wheels | `--from <directory>` of modules, all of them listed in `go.sum` |
| refused | packages without a hash, source distributions | private modules, `replace` with a local path |
| in the container | packages import, their scripts are on `PATH` | `go test`, `go vet` and `go build` work offline |

For Go, one module per project is installed, and the install sends the module
names in `go.mod` to `proxy.golang.org`. That service may ask the host in a
module name, so **read the changes to `go.mod` before you install**: an agent
that edits the file could hide data in a name. The build cache is not kept between
steps. A role can set its own `GOFLAGS`, `GOPROXY` or `GOTOOLCHAIN` in
`runtime.envVars`.

**Run the install again after every change of a lockfile, `go.mod` or
`go.sum`.** A step whose files differ from the installed ones refuses to start
and names the command. A task that adds a dependency therefore stops at its next
step: add the dependency to the project's main checkout and install it first.

### Install by itself after every change

`vornikctl deps install --all` installs what is missing for every active project
that declares dependencies. It prints one line when nothing is missing. A project
that fails does not stop the others; the command then ends with an error that
names it. With `--prune` it then removes old copies
([Remove old copies](#remove-old-copies)).

A systemd timer that runs it with `--prune` every 10 minutes is installed with
Vornik and is **off**. Turn it on:

| installed with | command |
|---|---|
| quickstart | `systemctl --user enable --now vornik-deps.timer` |
| Enterprise package (RPM, DEB) | `sudo systemctl enable --now vornik-enterprise-deps.timer` |

Without systemd, run the command from cron as the user that runs the daemon.
What it did is in the journal: `journalctl --user -u vornik-deps` or
`journalctl -u vornik-enterprise-deps`.

**Read this first.** The timer downloads as soon as a lock file changes on the
project's branch or in its checkout. Nobody reads the change before. Hashes, the
agents' memory limit and "no build code" hold as in an install by hand, but
whoever can change a lock file decides what this host downloads and which names it
sends to `proxy.golang.org`, or to another package index that a pip lock file
names. Turn the timer on only where a person reviews changes to lock files before
they are merged. On a host without a network, add `--from <directory>` to the
command with `systemctl edit` (with `--user` for the quickstart), so that an update does
not replace your change.

**A task waits for its dependencies.** A task that finds them missing before it did
any work goes back to the queue, looks again every 5 minutes for half an hour, and
spends no attempt. Its page says so. With the timer on it then starts by itself. A
mission does the same; when a task gave up, the mission tells you the command and
starts the work again later. A step that finds other lock files after the task's
own work fails as before.

### Remove old copies

Each change of a lock file adds a complete copy, for a large Go project several
hundred megabytes. `vornikctl deps prune` lists the copies that nothing needs any
more, with their size, and deletes nothing. Add `--apply` to delete them. Run it as
the user that runs the daemon. The timer does both after each install, with the
default grace time.

A copy is removed when all of this holds:

- No lock file names it. Vornik reads the checkout of every active project, the
  branch its tasks start from, and the checkout of every task that still has one.
- No install and no starting step used it in the last 7 days. `--grace` changes
  that; the shortest is `1h`.
- No container on the host mounts it, running or stopped.

**"Nothing removed" is not "nothing to remove".** When a project, a lock file or
podman's list of containers cannot be read, the command deletes nothing, names what it
could not read, and ends with an error. Directories in the cache that no install
recorded are never deleted; the output calls them "not examined". That includes what
an interrupted install left (`.staging-...`): delete it by hand when no install runs.

An archived project does not keep its copies. After you restore it, run `vornikctl
deps install` for it again. After an upgrade from a version without this command,
restart the daemon before the first removal: only then does it record which copy a
starting step uses. Do not share one cache directory between hosts: the command sees
only the containers of its own host.

**After a change of the agent image**, add `--reinstall`: the installed packages
are then replaced by ones for the image that the project's roles use now. When an
image was rebuilt under the same name, `vornikctl deps status` says so; reinstall
if its Python changed. The previous copy is kept, because running steps may use
it. The output says where it is; `vornikctl deps prune` removes it later. Projects with the same lock files
share one copy, so keep them on the same image.

Every role with a workspace gets the packages; it is not a grant. A reviewer can
therefore run the tests of the change it reviews. `vornikctl doctor` reports for
each project whether its declared dependencies are installed.

Two guardrails to know:

- **`daemon-only` requires `server.unix_socket`** to be set (that's the socket
  the container connects to). A `daemon-only` role always calls its model through
  the daemon. A role that must call a model server directly needs `egress`.
- **A role's own `host` is denied by default.** Host networking defeats the
  sandbox, so a role that asks for it starts only when the operator sets
  `VORNIK_ALLOW_NETWORK_HOST=1` on the daemon.
- **Do not set `runtime.default_network: host`.** It gives the host's network to
  every role that sets no network of its own, and the check above does not cover
  it. The daemon starts all the same: it warns at the start, and
  `vornikctl doctor` shows a warning (`agent_daemon_reach`). Use `egress` or
  `daemon-only` instead.

> **Zero egress is a setting, not a given.** The shipped example configuration
> (`configs/vornik.yaml.example`, used by the Enterprise packages) sets
> `runtime.default_network: daemon-only`. The quickstart, the compose files and
> the Helm chart do not set the key. Without it, a role that sets no network of
> its own gets `egress`, so it can reach the internet. The daemon then warns at
> its start, and `vornikctl doctor` shows a warning (`agent_daemon_reach`) with
> the line to add.

## Local-first / open-weight models

In a `daemon-only` deployment the daemon makes the model calls, so you point the
daemon at the self-hosted model. Ollama on a LAN host, vLLM or any other
OpenAI-compatible server works, and only the daemon's host has to reach it:

```yaml
chat:
  enabled: true
  provider: "http"
  endpoint: "http://192.168.1.20:11434/v1"   # e.g. Ollama on the LAN
  model: "qwen3.6:35b"
  context_size: 262144
```

Agents use the same model unless `runtime.agent_llm.model` or a role's `model:`
names another. `runtime.agent_llm.endpoint` is the address that agents **with** a
network call; for a `daemon-only` role the daemon's socket replaces it.

## What crosses which boundary

In the zero-egress posture:

- **Out of the container:** nothing over the network (there is no network
  device). The only channel is the local socket to the daemon, and filesystem
  access is limited to the step's scoped mounts.
- **Out of the daemon:** all real egress — LLM completions, MCP tool calls,
  broker/external API requests — performed by the daemon on the host.

The orchestrator holds the credentials and the network reach; the agent runtime
does not.
