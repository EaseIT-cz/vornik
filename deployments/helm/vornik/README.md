# vornik Helm Chart

Deploys the vornik daemon plus a pgvector-enabled Postgres as a self-contained unit on Kubernetes / RKE2.

## What it installs

| Resource | Default | Purpose |
|---|---|---|
| `StatefulSet/<release>` | 1 replica, privileged | vornik daemon + in-pod podman |
| `StatefulSet/<release>-postgres` | 1 replica | pgvector/pgvector:pg16 |
| `Service/<release>` | ClusterIP :8080 | HTTP API + UI + /metrics |
| `Service/<release>-postgres` | ClusterIP :5432 | internal DB service |
| `Secret/<release>` | Opaque | DB pw + LLM keys + tokens (unless `secrets.existingSecret` set) |
| `ConfigMap/<release>-config` | | rendered `config.yaml` |
| `ConfigMap/<release>-{projects,swarms,workflows}` | required | the project files, see [Registry configs](#registry-configs-projects--swarms--workflows) |
| `ConfigMap/<release>-pricing` | optional | pricing.yaml override |
| `ServiceAccount/<release>` | created | dedicated audit identity |
| `Ingress/<release>` | disabled by default | UI exposure |

## Prerequisites

- Kubernetes 1.24+. Installed and used on 1.37 (kind) before the 2027.1.0 release; RKE2 itself was not tested.
- A default StorageClass, or set one via `persistence.storageClass`.
- The `vornik` daemon image and the `vornik-agent` image pushed to a registry reachable from every node. See [Building images](#building-images).
- A namespace labelled `pod-security.kubernetes.io/enforce: privileged`, when the cluster enforces Pod Security: the daemon runs Podman in its pod.

## Quick start

```bash
# 1. Build and push the images (from the repo root)
make docker-build docker-push DOCKER_REGISTRY=your.registry.example.com
make build-agent agent-push  AGENT_REGISTRY=your.registry.example.com

# 2. Install the chart
helm install vornik deployments/helm/vornik \
  --namespace vornik --create-namespace \
  --set image.repository=your.registry.example.com/vornik \
  --set agentImage.repository=your.registry.example.com/vornik-agent \
  --set secrets.dbPassword="$(openssl rand -hex 24)" \
  --set-string secrets.apiKeys='["'"$(openssl rand -hex 32)"'"]' \
  --set secrets.chatApiKey="$YOUR_LLM_KEY" \
  --set chat.endpoint=https://api.anthropic.com \
  --set chat.model=claude-opus-4-7 \
  --set-file registry.projects.dev-project=configs/projects/dev-project.yaml \
  --set-file registry.swarms.dev-swarm=configs/swarms/dev-swarm.md \
  --set-file registry.workflows.adaptive=configs/workflows/adaptive.md \
  --set-file registry.workflows.dev-pipeline=configs/workflows/dev-pipeline.md \
  --set-file registry.workflows.simple-workflow=configs/workflows/simple-workflow.md

# 3. Verify
kubectl -n vornik rollout status statefulset/vornik
kubectl -n vornik port-forward svc/vornik 8080:8080
open http://localhost:8080/ui
```

## Building images

From the repo root:

```bash
# vornik daemon
# A cluster needs the Enterprise daemon: set the build argument EDITION to enterprise, and
# accept its licence with --set eula.acceptedHash=<hash> (vornik --version prints it).
podman build -f deployments/docker/Dockerfile -t <registry>/vornik:<version> .
podman push <registry>/vornik:<version>

# vornik-agent (bundles mcp-bridge + the LLM worker entrypoint)
make build-agent AGENT_IMAGE=<registry>/vornik-agent:<version>
podman push <registry>/vornik-agent:<version>
```

The chart's `image.tag` defaults to `Chart.AppVersion`. Pass `--set image.tag=<version>` if your pushed tag differs.

## Agents run inside the pod

vornik starts agent containers with `podman`; it has no Kubernetes-native runtime. The pod of the single-node install, or the worker pod of a cluster, runs with `privileged: true` and uses the Podman in its own image. The agents' containers live in an `emptyDir` at `/var/lib/containers` and go with the pod. The namespace must permit privileged pods.

The mode `runtimeMode: host-socket` was removed in 2027.1.0. The node's Podman looks for a task's files on the node, where they are not, so no agent could start.

## Database

The bundled Postgres uses `pgvector/pgvector`, pinned by digest in `values.yaml` (`postgres.image.digest`: Postgres 16.16 on Debian 13, pgvector 1.0.0). vornik's migrations run `CREATE EXTENSION IF NOT EXISTS vector` on first boot; the image has the extension binary pre-built so the CREATE succeeds without a superuser dance.

### Changing the Postgres image

A new image with a newer glibc, on an existing volume, changes the sort order of text. Indexes on text built under the old order can return wrong results, and unique constraints can admit duplicates, until they are rebuilt. After every `helm upgrade`, a hook Job (`postgres.collationCheck.enabled`, on by default) compares each database's recorded collation version with the server's, and fails the upgrade when they differ, naming the databases.

To fix it, stop vornik (scale its StatefulSet to 0), then in each named database rebuild the indexes on the default collation and refresh the version:

```sql
-- the indexes to rebuild: a key on a libc or default collation whose
-- locale is not C or POSIX (the same rule the podman updater uses)
SELECT format('REINDEX INDEX %I.%I;', n.nspname, c.relname)
  FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid
  JOIN pg_namespace n ON n.oid = c.relnamespace
 WHERE n.nspname NOT IN ('pg_catalog', 'information_schema') AND n.nspname !~ '^pg_toast'
   AND EXISTS (SELECT 1 FROM unnest(i.indcollation::oid[]) AS k(coll)
                 JOIN pg_collation co ON co.oid = k.coll
                WHERE co.collprovider IN ('c', 'd')
                  AND COALESCE(NULLIF(co.collcollate, ''),
                        (SELECT datcollate FROM pg_database WHERE datname = current_database()))
                      NOT IN ('C', 'POSIX'));
-- run each statement it returns, then:
ALTER DATABASE <name> REFRESH COLLATION VERSION;
```

Skip `template0` when it records no version (`datcollversion` is NULL): Postgres refuses to refresh it then.

Then `ALTER EXTENSION vector UPDATE;` in each database that has it, and scale vornik back up. Moving from an image on Debian 12 (glibc 2.36) to the pinned one is such a change.

To use an external Postgres (recommended for production):

```yaml
postgres:
  enabled: false
database:
  host: my-postgres.example.com
  port: 5432
  name: vornik
  user: vornik
  sslmode: require
secrets:
  dbPassword: ...
```

The external DB must have `CREATE EXTENSION` privilege on the `vornik` database, or an operator must pre-install the extension.

## Secrets

Default: the chart creates one Secret with every sensitive field. For production, manage the Secret out-of-band (Sealed Secrets, ExternalSecrets, Vault agent injector, etc.) and set `secrets.existingSecret: <name>`. The expected keys are:

| key | required | notes |
|---|---|---|
| `dbPassword` | yes | Postgres password |
| `chatApiKey` | no (but usually yes) | LLM key for dispatcher / Telegram |
| `agentLLMApiKey` | no | falls back to `chatApiKey` |
| `embeddingApiKey` | no | falls back to `chatApiKey` |
| `telegramBotToken` | only if `telegram.enabled` | |
| `apiKeys` | if `api.authEnabled` (the default) | JSON list, e.g. `["k1","k2"]`; administrator keys, at least 24 characters each. Make keys for one project with `vornikctl key`. |

## Registry configs (projects / swarms / workflows)

The daemon does not start without at least one project, its swarm and its workflows, so the chart refuses to install without them. Two ways to supply them:

1. **From files, into the release** (up to about 1 MB in all):
   ```bash
   helm upgrade --install … \
     --set-file registry.projects.dev-project=configs/projects/dev-project.yaml \
     --set-file registry.swarms.dev-swarm=configs/swarms/dev-swarm.md \
     --set-file registry.workflows.adaptive=configs/workflows/adaptive.md \
     --set-file registry.workflows.dev-pipeline=configs/workflows/dev-pipeline.md \
     --set-file registry.workflows.simple-workflow=configs/workflows/simple-workflow.md
   ```
   In a values file, the same keys hold the whole file as a text block.

2. **External ConfigMaps**, for larger deployments managed via GitOps:
   ```yaml
   registry:
     existingProjectsConfigMap: vornik-projects
     existingSwarmsConfigMap: vornik-swarms
     existingWorkflowsConfigMap: vornik-workflows
   ```
   Their keys are the file names: `<name>.yaml` for a project, `<name>.md` for a swarm or a workflow. Files with another ending are not read.

The files are read-only in the pods, so the console cannot change them. A running pod takes a changed ConfigMap over by itself.

## Chat provider

The daemon's `chat.Provider` interface is pluggable. These ship today:

- **HTTP** (`chat.provider: http`) — default. OpenAI-compatible endpoint; needs `endpoint` + `api_key` + `model`.
- **Claude subscription** (`chat.provider: claude-subscription` or as a router sub-provider) — talks to `api.anthropic.com/v1/messages` directly with the OAuth tokens written by `claude login`. No subprocess, native `tool_use` blocks, per-delta streaming.
- **Anthropic API key** (router sub-provider `anthropic`) — talks to Anthropic's native Messages API with `chat.router.anthropic.{api_key, model}`. Prompt caching works here, not with the same key on the HTTP provider.
- **Codex subscription** (router sub-provider `codex-subscription`) — talks to the ChatGPT Codex Responses API with tokens from `codex login`. No subprocess, only the tools we declare are visible to the model.
- **Vertex AI** (router sub-provider `vertex`) — talks to Google Vertex AI's OpenAI-compat endpoint with an API key (no GCP OAuth). Requires `chat.router.vertex.{api_key, project_id, location, model}`. Default routes pick this up for `gemini-*` and `google/*` model prefixes.
- **Claude CLI** (`chat.provider: claude-cli`) — deprecated; shells out to the `claude` binary. Prefer `claude-subscription`.
- **Codex CLI** (`chat.provider: codex-cli`) — deprecated; shells out to `codex exec`. Prefer `codex-subscription`.
- **Router** (`chat.provider: router`) — composes multiple providers and dispatches each request to the one whose model prefix matches. Default routes map `claude-*` → claude-subscription (then the Claude CLI, then `anthropic`), `gpt-*` / `o3-` / `o4-` / `codex` → codex-subscription, `gemini-` / `google/` → vertex, falling back to the CLI variants (or the router's default) when the preferred provider isn't enabled.

The stock chart is primarily targeted at HTTP deployments — bundling authenticated Claude / Codex / GCP credentials into the pod is operator-specific (derive an image, project `~/.claude/.credentials.json` or `~/.codex/auth.json` via a secret volume, set `CLAUDE_CODE_OAUTH_TOKEN` for the claude-subscription provider, or pass the Vertex API key via a Kubernetes secret mounted into the daemon's env and referenced from `extraConfig.chat.router.vertex.api_key`). The Router provider pays off most when agents pick per-role models freely and you want each `claude-*`, `gpt-5*`, or `gemini-*` request to reach its respective backend without re-routing in swarm YAMLs.

The daemon exposes an **internal OpenAI-compatible proxy** at `POST /api/v1/chat/completions`, which forwards requests to whatever `chat.Provider` is wired. Agent containers can point their `VORNIK_LLM_ENDPOINT` at this path to route their own traffic through the same provider (so dispatcher and agents share auth). The proxy honors the request's `model` field when the provider supports per-request override (HTTP, Claude CLI, Codex CLI, and Router all do) — so per-role `model:` settings in swarm YAMLs drive actual per-call routing.

## Observability

- `/metrics` on the main HTTP port (always on)
- Separate metrics listener at `:9090` when `metrics.enabled: true`
- Grafana dashboards live under `deployments/grafana/` in the repo — scrape with a standard `ServiceMonitor` targeting the `metrics` port.

Tracing (OTEL), Prometheus, and Grafana wiring are intentionally **not** part of this chart — bring them via their own charts in your cluster.

## Upgrades

```bash
helm upgrade vornik deployments/helm/vornik \
  --namespace vornik \
  --reuse-values \
  --set image.tag=<new-version>
```

Migrations run automatically on the new pod's startup. The `startupProbe` gives up to 5 minutes for first-boot migrations; subsequent restarts reuse the already-migrated DB and come up in seconds.

## Troubleshooting

```bash
# daemon logs
kubectl -n vornik logs -f statefulset/vornik

# make the daemon re-read its config files (VORNIK_API_KEY: one of secrets.apiKeys)
kubectl -n vornik port-forward svc/vornik 8080:8080 &
VORNIK_API_URL=http://localhost:8080 vornikctl config reload

# verify pgvector extension
kubectl -n vornik exec -it vornik-postgres-0 -- psql -U vornik -d vornik -c '\dx vector'
```

Common issues:

- **Agents fail with "failed to start container"** — the agent image isn't reachable from inside the vornik pod. In `privileged` mode the bundled podman pulls on demand; check registry auth and that the `agentImage.repository` points at your pushed tag.
- **First-boot stuck in startupProbe** — DB migration is taking longer than 5 minutes, or pgvector extension creation failed. Check `kubectl logs` for `migrations` and `CREATE EXTENSION vector`.
- **Privileged pods rejected** — your namespace enforces restricted PSA. Label the namespace permissive: agents need it.

The in-pod CLI has no admin API key configured by the chart. Run `vornikctl doctor` from an operator host configured with an admin-class key, or use the pod logs and Kubernetes probes for deployment checks.
