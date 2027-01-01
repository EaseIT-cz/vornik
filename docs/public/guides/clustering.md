---
sources:
    - path: docs/operator/clustering.md
      sha256: d6fdb6f1a22f13bb0c0684c690d58270508ea4f684346d9c15e4c1517999809d
---
# Clustering and the DMZ Webhook Relay

!!! abstract "Enterprise Edition"

    Clustering is part of the **Enterprise Edition** — a proprietary overlay on the open-source core. `vornikctl cluster status` answers only against an Enterprise daemon. See [Editions](../editions.md) for the full Community vs Enterprise matrix.

vornik runs as a single all-in-one daemon by default, and that is the right
shape for almost every deployment. When you need to scale execution
independently or isolate public webhook ingress in a DMZ, you can split vornik
into specialised **node roles** behind a shared database and object store.

This guide walks through the role model and a complete setup of the most common
multi-node pattern: a DMZ webhook node that forwards events over mutual-TLS to a
job tier. For the high-level concept, see
[Cluster topology and node roles](../features/cluster.md); for every config key,
see the [Configuration reference](../reference/configuration.md).

---

## When to cluster

Split into roles for one of two reasons:

- **Scale the worker tier.** Run several `worker` nodes behind a shared
  PostgreSQL and object store so heavy task execution doesn't compete with
  UI/API traffic. Read [what the nodes must share](#what-the-nodes-must-share)
  first: more than one worker needs more than the database. Jobs that must run
  once, such as reminders and clean-up, are done by one node at a time.
- **Isolate webhook ingress.** Put a `webhook` node in an untrusted network
  segment. The box exposed to the public internet holds no database handle and
  no model or broker credentials — it verifies each webhook signature and
  forwards the verified event inward over mutual-TLS.

Everything behind the public edge still shares **one** database, **one**
object store and **one** set of project folders. Clustering scales compute and shrinks the blast radius; it is not
a multi-region or sharding feature.

---

## Node profiles

A node's role is set with `node.profile`. Each profile is a preset over four
capabilities; you can override any one capability with `node.serve_ui`,
`node.serve_api`, `node.serve_webhooks`, or `node.run_workers`.

| `node.profile`  | Serves UI | Serves API | Serves webhooks | Runs workers | Typical use |
|-----------------|-----------|------------|-----------------|--------------|-------------|
| `all` (default) | yes       | yes        | yes             | yes          | single-node deployment |
| `ui`            | yes       | no         | no              | no           | front-end tier |
| `worker`        | no        | yes        | no              | yes          | job tier (scheduler + executor) |
| `webhook`       | no        | no         | yes             | no           | DMZ-isolated webhook relay |

A node that serves webhooks but does not run workers is a **relay node** — that
is what enables (and requires) the `node.relay` block in the walkthrough below.

---

## Reference topology

A three-tier cluster with a DMZ relay. The DMZ tier has no path to the database;
its only route inward is the mutual-TLS relay.

```mermaid
flowchart LR
    prov[Webhook providers<br/>GitHub / Slack / …]

    subgraph dmz["DMZ network"]
        wh["webhook node<br/>profile: webhook"]
    end

    subgraph trusted["Trusted network"]
        ui["ui node(s)<br/>profile: ui"]
        wk["worker node(s)<br/>profile: worker, serve_ui: true<br/>relay ingress listener"]
        pg[(Database<br/>+ object store)]
    end

    users[Operators / browsers] --> lb[Load balancer]
    lb -->|"/"| ui
    lb -->|"/api, task, project and admin pages"| wk
    prov -->|"POST /api/v1/webhooks/…"| wh
    wh -->|"verified event over mTLS"| wk
    wh -.->|"by-proxy heartbeat over mTLS"| wk
    ui --> pg
    wk --> pg
```

The webhook node verifies the provider signature at the public edge, then
forwards the verified payload over mutual-TLS to the job tier, which re-creates
the task. Because the DMZ node holds no database, it reports its liveness
**by proxy** over the same secured channel.

### One address for the console

A `ui` node has no API and runs no task. The live pages, set-up, the project
wizard and assistant keys call `/api/`, and only a worker can pause, resume or
retry a task. A task's files and a project's folder are on the worker's disk, and the MCP and
administration pages show the connections and checks of the node that serves them. So give the browser
one address and route by path:

| Path | Node |
|---|---|
| `/api`, `/v1`, `/a2a`, `/.well-known/agent.json` | worker |
| `/ui/tasks`, `/ui/executions`, `/ui/artifacts`, `/ui/projects`, `/ui/mcp`, `/ui/admin` | worker, with `node.serve_ui: true` |
| everything else (`/ui`, `/auth`) | ui |

A sign-in is valid on every node, because sessions are in the database. The
ingress of the Helm chart has these routes. With the compose file, put a reverse
proxy in front, or open the console of the worker.

---

## How an agent reaches the model and its tools

Agents run in containers that the worker starts with its own Podman. On Kubernetes too: they live inside the worker's
pod, which is privileged for that reason, and are not pods of their own.

An agent talks only to the daemon of its worker, with a key made for its task. The daemon passes model calls, MCP
tool calls and calls to your APIs on and adds the real credentials, which the agent never gets.

| `network` of the role | The way to the daemon | Internet |
|---|---|---|
| `daemon-only` | A Unix socket (`server.unix_socket`), mounted into the agent's container | None |
| `egress` | TCP, `host.containers.internal:8080`, which is the worker | Yes |

The Helm chart and the compose file set both up. A Kubernetes network policy sees the worker's pod, not a single
agent: a rule on it applies to the daemon and all its agents.

---

## What the nodes must share

Two nodes with `run_workers` are one installation only when they see the same things. Vornik does not
copy files between nodes.

| What | How | Without it |
|---|---|---|
| Database | One PostgreSQL. Connect to it directly, or through a pooler in session mode: a pooler in transaction mode breaks the messages between nodes | The nodes do not know of each other |
| Task files (artifacts) | `storage.backend: s3` on every node, or one shared directory as `storage.artifacts_path` | A file that one node stored is missing on the other |
| Configuration: projects, swarms, workflows and the files with secrets | The same directory on every node, or the same files installed on each | A node runs a project as its own files say, or does not know it |
| Project folders (`runtime.project_workspace_path`) | A shared directory, at the same path on every worker | Each worker keeps its own copy of a project's folder. A task does not see what an earlier task wrote on the other node |
| Rate limits | `api.rate_limit.backend: postgres` | Each node counts for itself, so the limit is multiplied by the number of nodes |

**Project folders are the hard one.** Two workers on one shared project folder are not tested yet. Until they are,
run one worker, or use several only for projects that keep nothing in their folder. Several `ui` and
`webhook` nodes need no project folder. `vornikctl doctor` warns when more than one node runs tasks
(`project_folders_shared`). When all workers mount the same folder, set
`runtime.project_workspace_shared: true` to say so. The Helm chart starts one worker.

`scheduler.max_concurrent_tasks` counts per node: two workers with 4 run up to 8 tasks. The limit of
a project counts over all nodes.

---

## When a node fails

Each running task belongs to one node for a limited time, its lease (`scheduler.lease_timeout`, 5
minutes by default), which the node renews while it works.

| What happens | What the cluster does | How long |
|---|---|---|
| A node dies, hangs or loses the database | Another worker starts its tasks again. This uses one of a task's attempts | The rest of the lease, then up to 2.5 minutes. Measured with a lease of 30 seconds: 2.5 to 3 minutes. With the default lease, count on up to 7.5 minutes |
| The node comes back or wakes up | It sees that its tasks have a new owner, stops its agents and writes nothing | At its next renewal, or before its next step |
| A node is stopped and started again | It goes on with its tasks where they stopped | At its start |
| A node is stopped and does not come back | Another worker goes on with its tasks | One lease after the stop, at least 2 minutes |
| The node that does the single jobs dies: Telegram, e-mail, reminders, missions, schedules, clean-up | Another worker takes each job over | About a minute |
| Someone cancels a task that another node runs | That node stops the agent | Up to 10 seconds |

A step that was interrupted runs again. What it had already done outside Vornik, such as a message
sent or a record created, can then happen twice, as after a crash of a single node.

---

## What a cluster does not do

- **No second copy of the database.** When PostgreSQL is away, every node waits. Its availability is
  yours to provide.
- **Approving a step, pausing, resuming and retrying need a worker.** A `ui` node runs no tasks and refuses to
  pause or resume one that a worker started. See [One address for the console](#one-address-for-the-console).
- **Change the configuration on one node.** Only the node that holds the `config_writer` lease saves
  changes; the others refuse and say so. `vornikctl cluster status` names it.
- **A `webhook` node relays project webhooks only** (`/api/v1/webhooks/…`). It answers 404 to GitHub App and
  Slack events. Point those at a node that runs workers. A Community build does not start as a `webhook` node.
- **Slack and GitHub can get two answers.** They send an event again when the first answer is slow. Each node remembers only
  the events that it saw, so send each provider's webhooks to one node.

---

## Walkthrough: set up a DMZ webhook relay

You configure two sides — the **job tier** (server side of the mTLS seam) and
the **DMZ webhook node** (client side) — and they must trust the same CA.

### 1. Generate the mutual-TLS material

The relay is mutual-TLS: the job tier presents a server certificate, the webhook
node presents a client certificate, and each verifies the other against a shared
certificate authority. A small self-signed CA is sufficient — this trust chain
is internal to your cluster and is never seen by webhook providers. Run these in
**bash** (step 1b uses process substitution).

```bash
# 1a. A private CA for the relay.
openssl req -x509 -newkey rsa:4096 -nodes -days 3650 \
  -keyout relay-ca.key -out relay-ca.crt \
  -subj "/CN=vornik-relay-ca"

# 1b. Job-tier SERVER cert. The subjectAltName must match the host the
#     webhook node will use in node.relay.upstream (DNS name or IP:<addr>).
openssl req -newkey rsa:4096 -nodes \
  -keyout jobtier.key -out jobtier.csr \
  -subj "/CN=jobtier.internal"
openssl x509 -req -in jobtier.csr -CA relay-ca.crt -CAkey relay-ca.key \
  -CAcreateserial -days 825 -out jobtier.crt \
  -extfile <(printf "subjectAltName=DNS:jobtier.internal")

# 1c. DMZ webhook node CLIENT cert.
openssl req -newkey rsa:4096 -nodes \
  -keyout dmz-webhook.key -out dmz-webhook.csr \
  -subj "/CN=dmz-webhook-1"
openssl x509 -req -in dmz-webhook.csr -CA relay-ca.crt -CAkey relay-ca.key \
  -CAcreateserial -days 825 -out dmz-webhook.crt
```

The `subjectAltName` in step 1b is required, not cosmetic: vornik matches
`node.relay.upstream` against the server certificate's SAN, so a SAN-less
certificate fails the handshake. The client certificate needs no SAN — it is
verified by CA chain, not hostname.

### 2. Configure the job tier (server side)

On each `worker` (or `all`) node that should receive relayed webhooks, add a
`relay_ingress` block. It binds a **dedicated** mutual-TLS listener, separate
from the public API port, and accepts only client certificates signed by your
relay CA.

```yaml
# job-tier config
node:
  profile: worker
  relay_ingress:
    addr: ":8443"                    # mTLS listener for relayed webhooks
    server_cert: /etc/vornik/certs/jobtier.crt
    server_key:  /etc/vornik/certs/jobtier.key
    client_ca:   /etc/vornik/certs/relay-ca.crt   # only certs it signed are accepted
```

All four `relay_ingress` keys are required together, and the block is only valid
on a node that runs workers — the daemon refuses to start otherwise.

### 3. Configure the DMZ webhook node (client side)

The webhook node is the public edge. Four things matter:

- `node.profile: webhook` makes it a relay node.
- `node.relay.*` points it at the job tier's mTLS listener. **All four of
  `upstream`, `client_cert`, `client_key`, and `ca` are required** — the daemon
  will not start without them.
- `database.driver: sqlite`. A webhook node never writes webhook events to the
  database, but the daemon still opens a database backend at startup. Pointing it
  at a small local SQLite file keeps the DMZ box free of any database
  credential; leaving the default (`postgres`) would make a DMZ node with no
  route to the database fail to start.
- `api.auth_enabled: false`. API authentication is **on by default**, and when it
  is on the daemon requires `api.api_keys` — so a config without keys fails to
  start. A webhook node serves no bearer-authenticated API (only HMAC-verified
  webhook ingress), so turn auth off here rather than placing an API key on the
  public box. Keep your API keys on the UI/job tier, where the API is served.

```yaml
# DMZ webhook node config
server:
  address: ":8080"                   # public webhook ingress (front this with TLS)

node:
  profile: webhook
  relay:
    upstream:    https://jobtier.internal:8443   # the relay_ingress addr above
    client_cert: /etc/vornik/certs/dmz-webhook.crt
    client_key:  /etc/vornik/certs/dmz-webhook.key
    ca:          /etc/vornik/certs/relay-ca.crt   # CA that signed jobtier.crt
    max_retries: 3                    # optional; 0 → 3. Bounded retries before a 5xx to the provider
    timeout:     5s                   # optional; empty → 5s per attempt

database:
  driver: sqlite
  path:   /var/lib/vornik/relay.db    # must be on a writable mount

api:
  auth_enabled: false                 # no bearer-auth API on a webhook node; ingress is HMAC-verified
```

### 4. Run the webhook node

Use the `thin` container image for a webhook node — it carries no executor and
runs unprivileged, which is exactly what you want in a DMZ. Expose only the
webhook ingress port and put your TLS terminator in front of it; providers post
to `POST /api/v1/webhooks/{…}`.

```bash
podman run -d --name vornik-webhook-dmz \
  -p 8080:8080 \
  -v ./dmz-webhook-config.yaml:/etc/vornik/config.yaml:ro,Z \
  -v ./certs:/etc/vornik/certs:ro,Z \
  -v vornik-dmz-data:/var/lib/vornik:Z \
  --health-cmd 'wget -qO- http://localhost:8080/livez || exit 1' \
  --health-interval 30s \
  vornik:thin
```

Do not expose the metrics port (`9090`) publicly, and do not mount a container
socket — a webhook node never spawns agent containers.

---

## Validate and observe

Before starting (or restarting) any node, validate its configuration. The
cluster feature doctor confirms `node.profile` is a recognised preset and that
relay settings are coherent with the resolved role:

```bash
vornikctl doctor feature cluster
```

Once nodes are running, inspect the fleet from any node with an operator's key (one in `admin.allowed_keys`; a project's key is refused):

```bash
vornikctl cluster status          # live nodes, singleton ownership, version skew
vornikctl cluster status --json   # raw response
```

The same data backs the cluster view in the admin UI. Database-backed nodes
report themselves on a timer; the DMZ webhook node reports by proxy over the
relay, and a stale node is aged out automatically. If a running webhook node is
absent from `cluster status`, the relay channel — not the node — is usually at
fault.

---

## Operating notes

- **Role and relay changes are restart-gated.** `node.profile`, `node.relay.*`,
  and `node.relay_ingress.*` are read at startup; editing them takes effect on
  the next daemon start, not on a config reload. Run the feature doctor, then
  restart.
- **Restart order.** Bring the job tier's relay listener up before the DMZ nodes
  that forward to it. While the upstream is unreachable, a webhook node reports
  not-ready on `/readyz` (so a load balancer holds traffic off it) while staying
  alive on `/livez`.
- **Backpressure.** `node.relay.max_retries` bounds retries before the webhook
  node returns a `5xx` to the provider, which then redelivers per its own policy.
  Keep retries small — provider redelivery, not in-process buffering, is the
  durability layer.
- **Certificate rotation.** Rotating the relay CA invalidates every client
  certificate at once; issue new client certs and roll the DMZ nodes. Because
  this config is restart-gated, a cert swap is a restart, not a reload.

---

## Troubleshooting

| Symptom | Likely cause | Fix |
|---|---|---|
| Won't start: "api.api_keys is required when api.auth_enabled is true" | API auth is on by default and a webhook node has no `api_keys` | Set `api.auth_enabled: false` on the webhook node; keep API keys on the UI/job tier. |
| Webhook node won't start, fails on database connect | `database.driver` left at the `postgres` default with no route to the database | Set `database.driver: sqlite` and a writable `database.path`. |
| Start-up error: "relay.{…} are all required in webhook relay mode" | Incomplete `node.relay` block on a `webhook` node | Provide all four of `upstream`, `client_cert`, `client_key`, `ca`. |
| Start-up error: "node.relay is only valid for a webhook node" | `relay.*` keys on a node that isn't a relay node | Set `node.profile: webhook`, or remove the relay keys. |
| Relay returns `401` / TLS handshake failure | Client cert not signed by the job tier's `client_ca`, or the server cert SAN doesn't match `relay.upstream` | Re-issue certs from the shared CA; match the server SAN to the upstream host. |
| Webhook node stuck not-ready (`/readyz` returns 503) | Job tier relay listener unreachable from the DMZ | Confirm the `relay_ingress` listener is up and reachable; check the `relay.upstream` host and port. |
| Webhook node missing from `cluster status` | By-proxy heartbeat not reaching the job tier | Verify the relay channel (same checks as the handshake row); the heartbeat uses the same secured path. |
