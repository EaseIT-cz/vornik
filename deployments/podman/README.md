# vornik Demo Fleet — host daemon + podman deps

One-command bringup on a single Linux host for demos and local testing. The
**daemon runs on the host** as a rootless `systemctl --user` service; only
the stateful/auxiliary services run in containers:

| Where | What | Purpose |
|---|---|---|
| host user service | `vornik` (`~/.local/bin/vornik`) | Daemon + UI + API |
| container `vornik-postgres` | `pgvector/pgvector`, pinned by digest in `deps.compose.yaml` | Database (with vector extension); only `vornik-update.sh` moves it to a new image |
| container `vornik-scraper` *(Enterprise)* | `localhost/vornik-scraper:latest` | Headless-browser MCP server |

Agent containers are spawned on-demand by the daemon via your rootless
podman — they are siblings of the deps containers and share the host
filesystem with the daemon (see [Runtime model](#runtime-model)).

> **Why host, not container?** A daemon-in-a-container that drives the host
> podman hits the Docker-out-of-Docker bind-mount trap: it asks the host
> podman to `podman run -v <path>:…`, but `<path>` (its exec scratch /
> workspaces) exists only inside the daemon container, so the host can't
> `statfs` it. Running the daemon on the host removes the boundary. Full
> rationale: `https://docs.vornik.io`.

Production deployment goes via Helm/RKE2; see `deployments/RKE2.md`.

## Quick start

```bash
curl -fsSL https://get.vornik.io | bash      # clone + build + install + start
```

The one-liner pins the **release tag baked into the script** (not a moving
branch); set `VORNIK_REF=main` for bleeding-edge. To verify the script against
its published checksum before piping it to a shell (catches transit/redirect
tampering — not a signature), fetch both first:

```bash
REF=<release>  # a tag from github.com/EaseIT-cz/vornik/releases that ships quickstart.sh.sha256
base="https://raw.githubusercontent.com/EaseIT-cz/vornik/$REF/deployments/podman"
curl -fsSLO "$base/quickstart.sh" && curl -fsSLO "$base/quickstart.sh.sha256"
sha256sum -c quickstart.sh.sha256 && VORNIK_REF="$REF" bash quickstart.sh
```

That one-liner (this directory's `quickstart.sh`) installs prerequisites,
builds `vornik` + `vornikctl` in an ephemeral golang container, builds the
agent image, seeds `~/.config/vornik`, brings up the deps, and starts the
`vornik` user service. The API and UI require a key: the script generates
one into `~/.config/vornik/secrets/api.env` (0600) and the seeded config
reads it as `VORNIK_API_KEY`. Log in to the UI with it; `vornikctl` picks it
up once you source `~/.config/vornik/shell-env.sh`. Then connect an LLM: open
<http://localhost:8080/ui> and the first-run **setup guide** (`/ui/setup`)
tests your endpoint + key and creates a first project. Or from the terminal:

```bash
$EDITOR ~/.config/vornik/vornik.env      # set VORNIK_CHAT_API_KEY (+ CHAT_ENDPOINT/CHAT_MODEL)
$EDITOR ~/.config/vornik/config.yaml     # under chat: set enabled: true
systemctl --user restart vornik
curl -s http://localhost:8080/readyz
xdg-open http://localhost:8080/ui
```

### Manual (equivalent steps)

```bash
cd deployments/podman
cp .env.example .env                                    # postgres creds/ports for compose
podman compose -f deps.compose.yaml up -d               # postgres (+ scraper.compose.yaml on EE)
make build-agent                                        # ghcr.io/easeit-cz/vornik-agent:latest
go build -o ~/.local/bin/vornik    ./cmd/vornik         # or use the ephemeral-build one-liner
go build -o ~/.local/bin/vornikctl ./cmd/vornikctl
cp config/vornik.host.yaml ~/.config/vornik/config.yaml
cp vornik.env.example      ~/.config/vornik/vornik.env  # edit: LLM key, run-as user
install -m644 systemd/vornik.service ~/.config/systemd/user/vornik.service
systemctl --user daemon-reload && systemctl --user enable --now vornik
```

First boot runs the full migration set (≈10 s); the ephemeral build adds
≈2–3 min the first time (cached afterward).

## Runtime model

```
   HOST (your user, rootless podman)
   ┌──────────────────────────────────────────────────────────┐
   │  vornik.service (systemctl --user) → ~/.local/bin/vornik   │
   │    - reads ~/.config/vornik/{config.yaml,configs,vornik.env}│
   │    - data under ~/.local/share/vornik                      │
   │    - DB → 127.0.0.1:5432 ; scraper → 127.0.0.1:8787 (EE)    │
   │    - spawns agents via `podman run` (sibling containers)   │
   │         │                                                  │
   │         ├── vornik-postgres (pgvector)   :127.0.0.1:5432   │
   │         ├── vornik-scraper  (EE)         :127.0.0.1:8787   │
   │         └── agent container 1..N                           │
   │               VORNIK_API_URL = host.containers.internal:8080│
   └──────────────────────────────────────────────────────────┘
```

Key details:

- The daemon and the agents it spawns share **one filesystem view**, so the
  exec-scratch and workspace bind mounts that broke under the old
  daemon-in-a-container topology now resolve.
- The daemon binds `0.0.0.0:8080`; agents (sibling containers) reach it via
  `host.containers.internal:8080`, which vornik injects as `VORNIK_API_URL`
  (`internal/service/container.go:agentCallbackURL`). Firewall the host if
  the LAN is untrusted.
- Postgres (and the EE scraper) publish on loopback; the daemon reaches them
  at `127.0.0.1`. The daemon does **not** need `podman.socket` — it shells
  out to the `podman` CLI directly (`internal/runtime/manager.go`).

## Configuration

Everything lives under `~/.config/vornik/` (XDG), seeded on first run and
never clobbered by a re-run:

### `vornik.env` (secrets + env)

Loaded by the systemd unit; expanded into `config.yaml` via `${VAR}`
placeholders. See `vornik.env.example`. Minimum for a working demo:

```bash
VORNIK_CHAT_API_KEY=sk-ant-...
CHAT_ENDPOINT=https://api.anthropic.com
CHAT_MODEL=claude-opus-4-7
```

Also set `enabled: true` under `chat:` in `config.yaml`; without it no model is
connected. After editing: `systemctl --user restart vornik`.

### `config.yaml`

The daemon's YAML config (seeded from `config/vornik.host.yaml`). `${VAR}`
placeholders expand from `vornik.env` at load. Edit in place for structural
changes; keep secrets in `vornik.env`.

### The scraper's token

*(Enterprise.)* The scraper browses with a project's signed-in sessions. With a
token it serves only callers that send it; without one it serves every user of
this machine. The quickstart sets the token on a new install. An older install has
none until you add it, and `vornikctl doctor` reports that as `scraper_token`.

To turn it on, with the scraper run by `scraper.compose.yaml`:

```bash
cd deployments/podman
mkdir -p ~/.config/vornik/secrets
( umask 077; printf 'SCRAPER_AUTH_TOKEN=%s\n' "$(head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n')" \
    > ~/.config/vornik/secrets/scraper.env )
touch .env && chmod 600 .env     # it holds secrets
cat ~/.config/vornik/secrets/scraper.env >> .env     # the same value for the container
```

Add the `auth` block to the `scraper` entry in `~/.config/vornik/config.yaml`:

```yaml
mcp:
  servers:
    - name: scraper
      transport: sse
      url: http://127.0.0.1:8787/sse
      timeout_seconds: 90
      auth:
        mode: static
        value_from: secret://SCRAPER_AUTH_TOKEN
        value_prefix: "Bearer "
```

Then restart both, while no task runs:

```bash
podman compose -f scraper.compose.yaml up -d
systemctl --user restart vornik
vornikctl doctor      # scraper_token must be OK
```

- After `vornikctl restore` on another machine, `secrets/scraper.env` can hold the
  old machine's token while `.env` holds the new one's. The scraper then refuses
  every call, and `scraper_token` warns. Replace the `SCRAPER_AUTH_TOKEN` line in
  `.env` with the one from `secrets/scraper.env` and restart both as above.
- A project with its own scraper URL does not get the token. Change its entry to
  the name only (`- name: scraper`), keeping its `allowed_tools`.
- With `contrib/systemd/vornik-scraper.service`, skip the `.env` line: the unit
  reads `secrets/scraper.env`. Install the new unit, run `systemctl --user
  daemon-reload`, and restart it.

### `configs/` — registry (projects / swarms / workflows)

Seeded from the repo `configs/` tree on first run and owned by you; the UI
writes project/swarm/workflow edits back here. Edit, then
`systemctl --user restart vornik` to pick up changes.

## Operations

```bash
# Daemon
journalctl --user -u vornik -f                 # logs
systemctl --user restart vornik                # pick up config changes
vornikctl doctor                               # same checks as /api/v1/doctor
vornikctl project list

# Deps
cd deployments/podman
podman compose -f deps.compose.yaml logs -f postgres
podman exec -it vornik-postgres psql -U vornik -d vornik
podman exec vornik-postgres psql -U vornik -d vornik -c '\dx vector'

# Containers vornik manages (deps + spawned agents)
podman ps --filter "label=vornik.managed=true"

# Stop deps, keep state
podman compose -f deps.compose.yaml down
# Stop and wipe DB state
podman compose -f deps.compose.yaml down
podman volume rm vornik-postgres-data
```

**Do not use `down -v` in this folder.** podman-compose names a project after its
folder, so the database, scraper, gateway and trading stacks are one project. `down -v`
on any of them deletes every volume of the project that no container uses. After a
`down` of the database stack that includes `vornik-postgres-data`. The cluster
(`cluster.compose.yaml`) is a project of its own and is not affected.

## Upgrading

Re-run the one-liner (it `git pull`s, rebuilds the binaries, and restarts),
or by hand:

```bash
git -C ~/vornik pull --ff-only
go build -o ~/.local/bin/vornik    ./cmd/vornik     # from ~/vornik
go build -o ~/.local/bin/vornikctl ./cmd/vornikctl
systemctl --user restart vornik
```

Migrations run automatically on startup; already-applied versions are skipped.

## Exposing beyond the host

The daemon binds `0.0.0.0:8080` (required for the agent callback) — fine for
a private host, not for a shared network. Tighten by:

1. Setting `api.auth_enabled: true` in `~/.config/vornik/config.yaml` and
   adding keys to `api_keys`.
2. Putting a real reverse proxy (Caddy, nginx) with TLS in front of `:8080`
   and firewalling the raw port.
3. Keeping the Postgres (and scraper) port on `127.0.0.1` (the default).

### HTTPS with the quickstart (optional)

For a host with a public DNS name, the quickstart can put Caddy in front of
the daemon. Caddy terminates TLS and adds no credential: each person still
signs in with Vornik's own login (their own API key, or OIDC) and gets their
own session.

1. Install Caddy from your distribution (`sudo dnf install caddy` or
   `sudo apt install caddy`), point the DNS name at this host, and open port
   443. Port 80 can stay closed: certificates come over 443 (TLS-ALPN).
2. Run the quickstart with the name:
   `VORNIK_PUBLIC_HOSTNAME=vornik.example.org bash quickstart.sh`.
   It writes `/etc/caddy/vornik.caddy` (with sudo), creates
   `/etc/caddy/Caddyfile` holding `import /etc/caddy/vornik.caddy` when there
   is none, and reloads Caddy. When a Caddyfile already exists without that
   line, it prints the line to add and says HTTPS is not active yet.
3. On a first install, `config.yaml` is seeded to trust the local proxy
   (`server.real_ip`, header `X-Real-IP`) and to name the public origin
   (`server.public_base_url`). On an existing install it is not changed: the
   quickstart prints the block to add under `server:`.
4. Firewall port 8080 from everything but this host.
5. Limit each source address before any key is checked: add
   `api.rate_limit.per_ip` with `rps: 20` and `burst: 40` to `config.yaml`
   (managed instances run with these values). It is not turned on for you,
   because agents call the daemon from one address and their rate on a busy
   host has not been measured. Each companion key is limited on its own
   regardless: 5 requests a second, bursts of 50
   (`api.rate_limit.companion_key`).

Anything more serious should go through the Helm chart in
`deployments/helm/vornik` onto a real cluster.

## Troubleshooting

| Symptom | Likely cause | Fix |
|---|---|---|
| Build fails | Go 1.26.12 image pull blocked | Pre-pull: `podman pull docker.io/library/golang:1.26.12` |
| Immutable OS (Bazzite/Silverblue): "could not install" | no `dnf`; podman ships in the image | The installer auto-detects this: it skips already-present tools and installs the compose provider via `pip --user` (no root/reboot). If a core tool is genuinely missing: `sudo rpm-ostree install <pkg> && systemctl reboot`, or install Homebrew. |
| `vornik.service` won't start | missing config / secrets | `journalctl --user -u vornik -e` — the loader prints which placeholders are empty |
| `connection refused` to postgres | DB still starting | Wait 30 s; healthcheck has a 30 s `start_period` |
| Agents never start | agent image missing on host podman | `make build-agent`, or set `AGENT_IMAGE` to a reachable fully-qualified ref |
| Daemon stops after logout | lingering not enabled | `loginctl enable-linger "$USER"` |
| UI shows empty project list | registry not seeded | check `~/.config/vornik/configs/projects/` exists |
| `CREATE EXTENSION vector` errors on first boot | switched from plain postgres mid-flight | wipe the volume: `podman compose -f deps.compose.yaml down`, then `podman volume rm vornik-postgres-data`, then restart |

## Role-specialized cluster (clustering)

`cluster.compose.yaml` brings up a single-host reference cluster that demonstrates the 6-node topology from `https://docs.vornik.io`, scaled to one replica per role. Use it for integration testing the DMZ/relay path and for validating per-role config before a real multi-host deploy.

### Topology

```
  HOST VM (single host — two bridge networks simulate the VLAN boundary)

  ┌──── dmz network ────────────────────────────────────────────────────┐
  │                                                                      │
  │  vornik-webhook (thin image, profile: webhook)                       │
  │  - receives public webhook callbacks on :8083 (host port)           │
  │  - verifies provider HMAC locally (no DB needed)                    │
  │  - relays verified events over mTLS → vornik-worker:8443            │
  │  - NO trusted network access → provably cannot reach postgres       │
  │                                                                      │
  └──────────────────────────────────────┬──────────────────────────────┘
                                         │ mTLS  :8443  ← the ONE cross-boundary path
  ┌──── trusted network ─────────────────▼──────────────────────────────┐
  │                                                                      │
  │  vornik-worker (full image, profile: worker)          ← dmz + trusted
  │  - scheduler + executor (Podman) + all singleton leases             │
  │  - mTLS relay-ingress on :8443 (webhook events from DMZ)            │
  │  - data-plane API and console on :8082 (host port)                  │
  │                                                                      │
  │  vornik-ui (thin image, profile: ui)                                 │
  │  - serves /ui on :8081 (host port); no API                          │
  │  - full DB access; no scheduler/executor/leases                     │
  │                                                                      │
  │  postgres (pgvector:pg16)                                            │
  │  - trusted network only; never reachable from dmz                   │
  │                                                                      │
  └──────────────────────────────────────────────────────────────────────┘
```

### Thin vs. full image targets

| Service | Build target | Base image | Podman |
|---|---|---|---|
| `vornik-ui` | `thin` | Debian 12-slim | no |
| `vornik-worker` | `full` | Ubuntu 24.04 | yes |
| `vornik-webhook` | `thin` | Debian 12-slim | no |

### Network segmentation — single-host compose vs. production VLANs

In this compose the two bridge networks (`vornik-cluster-trusted`, `vornik-cluster-dmz`) provide network-namespace isolation that mirrors production VLAN segmentation: containers on different bridges cannot route to each other without an explicit multi-network attachment. The `vornik-webhook` container is on `dmz` only and cannot reach `postgres` at all.

In production, replace the bridge networks with physically (or logically) isolated VLANs. The firewall rule translates to:

```
DMZ webhook subnet → job-tier hosts : 8443/tcp  (one rule, outbound from DMZ)
```

No Postgres port is ever exposed to the DMZ — the webhook tier is fully stateless with respect to the database.

### Prerequisites

1. **Generate mTLS certs** (one-time, or after rotation):

   ```bash
   bash deployments/podman/gen-cluster-certs.sh
   ```

   This creates `deployments/podman/certs/` (gitignored) with:
   - `ca.crt` — internal CA cert mounted into both worker and webhook
   - `worker-server.crt/key` — server identity for the `:8443` relay-ingress
   - `webhook-client.crt/key` — client identity for the webhook relay outbound

2. **Copy and edit `.env`** (same file as the single-node compose):

   ```bash
   cp deployments/podman/.env.example deployments/podman/.env
   chmod 600 deployments/podman/.env
   # edit .env: set POSTGRES_PASSWORD, CLUSTER_API_KEY, VORNIK_EULA_ACCEPTED_HASH,
   # VORNIK_CHAT_API_KEY and CHAT_MODEL
   ```

   Clustering is part of the Enterprise Edition. Build both images with `make docker-build`; the
   daemon in them starts only with the licence accepted, and `.env` says how.

   The cluster does not start without `POSTGRES_PASSWORD` and `CLUSTER_API_KEY`; the
   file says how to make them. `CLUSTER_API_KEY` is the admin key of the console and
   the API. Sign in to the console with it: port 8082 has all pages. Port 8081, the
   `ui` node, has no API and runs no task, so live pages, set-up and pausing a task
   need a [reverse proxy with these routes](../../docs/public/guides/clustering.md#one-address-for-the-console).

### Bring up

```bash
cd deployments/podman
podman-compose -f cluster.compose.yaml up -d

# Remove it; -v deletes the cluster's data, and only the cluster's
podman-compose -f cluster.compose.yaml down -v
```

### Verify network segmentation

```bash
# Confirm webhook is on dmz only — should NOT show trusted network
podman inspect vornik-cluster-webhook | grep -A5 '"Networks"'

# Confirm postgres is on trusted only — should NOT show dmz network
podman inspect vornik-cluster-postgres | grep -A5 '"Networks"'

# Confirm worker straddles both networks
podman inspect vornik-cluster-worker | grep -A5 '"Networks"'

# Webhook cannot reach postgres (firewall assertion — should time out / refuse)
podman exec vornik-cluster-webhook \
    bash -c 'timeout 3 bash -c "echo > /dev/tcp/postgres/5432" 2>&1 && echo REACHABLE || echo NOT-REACHABLE (expected)'
```

### Cluster status

```bash
# Fleet view (all nodes + lease ownership map)
podman exec vornik-cluster-worker vornikctl cluster status

# Per-node self-check
podman exec vornik-cluster-worker  vornikctl doctor
```

Only the worker serves the API that `vornikctl` calls. The console and webhook nodes appear in
`cluster status`; their own health is `/readyz`:

```bash
curl -s localhost:8081/readyz; curl -s localhost:8083/readyz
```

### Host ports (cluster compose)

| Service | Default host port | Purpose |
|---|---|---|
| `postgres` | 5433 | DB debugging (psql/pgAdmin) — change via `CLUSTER_POSTGRES_PORT` |
| `vornik-ui` | 8081 | Console without the API — change via `CLUSTER_UI_PORT` |
| `vornik-worker` | 8082, this host only | API and the whole console — change via `CLUSTER_WORKER_API_PORT` |
| `vornik-worker` | 8443, this host only | mTLS relay-ingress — change via `CLUSTER_WORKER_RELAY_PORT` |
| `vornik-webhook` | 8083 | Public webhook ingress — change via `CLUSTER_WEBHOOK_PORT` |

`CLUSTER_WORKER_BIND=0.0.0.0` opens the worker's two ports to the network.

These default to different ports than the single-node compose (8080/5432) so both can run on the same host simultaneously.

### Webhook nodes have no DB

The `vornik-webhook` service is intentionally missing any `database:` config block and receives no `VORNIK_DATABASE_PASSWORD` env var. Its `node.profile: webhook` config would trigger a loud startup warning if DB credentials were accidentally supplied. The mTLS relay path is the only channel by which webhook events reach the database (via the worker's `enqueueVerifiedWebhook` handler).

## Files in this directory

```
deployments/podman/
├── quickstart.sh          ← the get.vornik.io one-liner (host daemon + deps)
├── deps.compose.yaml      ← single-node deps: postgres (CE + EE)
├── scraper.compose.yaml   ← scraper overlay (Enterprise-only; absent in CE)
├── vornik.env.example     ← copy to ~/.config/vornik/vornik.env (daemon secrets/env)
├── systemd/
│   └── vornik.service     ← the `systemctl --user` unit the quickstart installs
├── cluster.compose.yaml   ← role-specialized cluster (ui + worker + webhook)
├── gen-cluster-certs.sh   ← generates mTLS certs for the cluster compose
├── .env.example           ← copy to .env (postgres creds/ports for the deps compose)
├── .gitignore             ← excludes .env, certs/, *.key, *.crt
├── config/
│   ├── vornik.host.yaml   ← host daemon config (seeds ~/.config/vornik/config.yaml)
│   ├── ui.yaml            ← cluster: profile: ui config
│   ├── worker.yaml        ← cluster: profile: worker config (+ relay_ingress)
│   └── webhook.yaml       ← cluster: profile: webhook config (+ relay)
├── README.md              ← this file
└── SETUP_NOTES.md         ← historical notes from the postgres-only era
```

The postgres init SQL lives at `../postgres/init/00-init.sql` (shared with the chart).
