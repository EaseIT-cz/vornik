# Configuration

How to configure a Vornik Community daemon. This page covers *where* config lives
and the *shape* of it; the full, generated key reference is in
[Configuration reference](reference/configuration.md) (emitted from the config
schema, so it never drifts).

## Where configuration lives

Vornik searches for its config file in this order (first existing file wins;
both `config.yaml` and `vornik.yaml` are accepted at each location):

1. the `--config` flag,
2. the path in the `$VORNIK_CONFIG` environment variable,
3. `./vornik.yaml`, then `./config.yaml`, in the working directory,
4. an XDG/home location (`$XDG_CONFIG_HOME/vornik/` or `~/.config/vornik/`;
   `config.yaml` tried before `vornik.yaml`),
5. `/etc/vornik/`.

Selected settings can be overridden by environment variables (for example the
server address and database connection), which take precedence over the file —
useful for container and systemd deployments. The exact override variables are
listed in the [Configuration reference](reference/configuration.md).

Config is **hot-reloadable**: send `SIGHUP` (or `vornikctl config reload`) and the
daemon re-reads the file and re-applies what can change without a restart. Use
`vornikctl config show` to see the effective configuration.

You can add a project, or change a project's display name, its limit on tasks at
once or its Slack allowlists while its tasks run. A change that a running task
reads, such as permissions or a budget, waits until that task ends, **and the
whole reload waits with it**. The command then exits with an error that names the
task, the settings and everything else that waits. Vornik tries again by itself.
To load the rest now, take back the change it names.

## What you configure

- **`api`** — bind address / ports for the HTTP API, and whether an API key is
  required (`api.auth_enabled` — turn it on for any network-reachable deployment).
- **`runtime.agent_llm`** — the OpenAI-compatible endpoint, model, and key the
  agents call. `chat` configures the conversational/router provider.
- **`storage` / database** — where durable task state is kept.
- **`secrets`** — secret-detection on conversation channels (detect / redact /
  block).
- **MCP / tools** — the tool endpoints the daemon brokers for agents.

See the [Configuration reference](reference/configuration.md) for every key, its
type, and its default.

## Secrets

Never commit secrets. Sensitive values have **environment-variable overrides** —
set those at runtime instead of inlining the value in a committed config file.
The [reference](reference/configuration.md) flags each one (for example the
database password and object-store credentials say "prefer the … environment
variable").

```yaml
# config.yaml — point at your model host; keep the key out of the file
runtime:
  agent_llm:
    endpoint: http://localhost:11434/v1
    model: <your-model-id>
    # api_key: set via its environment-variable override, not inline
```

```sh
# inject the secret at runtime (never committed); then start the daemon
export VORNIK_DATABASE_PASSWORD=...
vornik
```
