<div align="center">

<img src="docs/public/assets/vornik-mark.svg" alt="" width="96" height="96">

# Vornik

### Give your coding agent a team.

**Vornik runs a swarm of AI agents as durable, leased tasks — on your own hardware,
in isolated containers, with no network egress by default.**

[![License](https://img.shields.io/badge/license-AGPL--3.0-1665AD)](LICENSE)
[![CI](https://github.com/EaseIT-cz/vornik/actions/workflows/ci.yaml/badge.svg)](https://github.com/EaseIT-cz/vornik/actions/workflows/ci.yaml)
[![Docs](https://img.shields.io/badge/docs-vornik.io-1665AD)](https://docs.vornik.io)
[![Stars](https://img.shields.io/github/stars/EaseIT-cz/vornik?style=flat&color=1665AD)](https://github.com/EaseIT-cz/vornik)

[Quick start](#let-your-agent-install-it) · [How it works](#how-it-works) · [Benchmarks](#benchmarks--measured-not-asserted) · [Docs](https://docs.vornik.io)

</div>

---

## Let your agent install it

Vornik is built for an AI-first workflow, starting with the install. Paste this into
Claude Code, Codex, or any coding agent with shell access:

> **Set up Vornik for me. Follow the runbook at https://agents.vornik.io**

[AGENTS-SETUP.md](AGENTS-SETUP.md) is an agent-executable runbook — every step is a command plus a
verifiable check. Your agent installs the stack, connects your LLM key through the
setup API, runs a hello-world task, and then **wires itself in**: its own companion
project and persistent RAG memory on your Vornik instance, asking you before anything
privileged.

That last part is the interesting bit. The agent that installed Vornik gets a place to
keep what it learns about your codebase — so the next session starts knowing what the
last one figured out.

<details>
<summary><b>Prefer to run it yourself?</b> One command, no Go toolchain needed.</summary>

<br>

```sh
curl -fsSL https://get.vornik.io | bash
```

It installs any missing prerequisites, builds the daemon + CLI in an ephemeral
container, starts PostgreSQL + pgvector, and runs Vornik as a rootless
`systemctl --user` service that spawns agent containers via rootless Podman.

The one-liner pins the **release tag baked into the script** (never a moving branch);
set `VORNIK_REF=main` for bleeding-edge. To verify the script against its published
checksum before piping it to a shell — this catches transit and redirect tampering, it
is not a signature — fetch both first:

```sh
REF=<release>  # a tag from github.com/EaseIT-cz/vornik/releases that ships quickstart.sh.sha256
base="https://raw.githubusercontent.com/EaseIT-cz/vornik/$REF/deployments/podman"
curl -fsSLO "$base/quickstart.sh" && curl -fsSLO "$base/quickstart.sh.sha256"
sha256sum -c quickstart.sh.sha256 && VORNIK_REF="$REF" bash quickstart.sh
```

When it finishes, open <http://localhost:8080/ui> and sign in with the API key it
generated (`VORNIK_API_KEY` in `~/.config/vornik/secrets/api.env`). A first-run guide
takes three steps in the browser: connect a model (with a live connection test), choose what your
assistant is for, and say hello. Vornik restarts itself once on the way; long-term
memory is optional and can be set up later. Details and tunables:
[deployments/podman/README.md](deployments/podman/README.md).

**From source:**

```sh
git clone https://github.com/EaseIT-cz/vornik && cd vornik
make build    # bin/vornik (the daemon) and bin/vornikctl (the CLI)
```

[Getting started](docs/public/getting-started/index.md#point-vornik-at-a-database) goes
on from there: the database, the first start, a swarm, a project and a task.

</details>

## How it works

One daemon, one database, agents in containers. Projects choose a **swarm** (who works)
and a **workflow** (how); you submit tasks and Vornik does the rest.

```mermaid
%%{init: {'theme':'base','themeVariables':{'primaryColor':'#FFFFFF','primaryTextColor':'#101826','primaryBorderColor':'#1C7ED6','lineColor':'#1C7ED6','fontSize':'14px'}}}%%
flowchart LR
    You([You / your agent]) -->|submit task| D
    subgraph Host["your host — rootless"]
        D[Vornik daemon]
        D <-->|tasks, leases, results| PG[(PostgreSQL<br/>+ pgvector)]
        D -->|spawns| A1[agent container]
        D -->|spawns| A2[agent container]
        D -->|spawns| A3[agent container]
    end
    A1 -.->|MCP tools only| D
    A2 -.->|no direct egress| D
    A3 -.-> D
    D -->|recall / remember| PG
```

Agents have **no direct network egress** by default. Everything they can reach — tools,
the web, your LLM — goes through the daemon over MCP, which is what makes Vornik
workable in data-sensitive and air-gapped environments.

### Tasks are leased, not fired and forgotten

A crashed agent, a restarted daemon, or a killed container does not lose work. Leases
expire and the task returns to the queue; every transition is persisted and auditable.

```mermaid
%%{init: {'theme':'base','themeVariables':{'primaryColor':'#FFFFFF','primaryTextColor':'#101826','primaryBorderColor':'#1C7ED6','lineColor':'#1C7ED6','fontSize':'14px'}}}%%
stateDiagram-v2
    [*] --> QUEUED: submit
    QUEUED --> LEASED: worker claims
    LEASED --> RUNNING: container starts
    RUNNING --> COMPLETED: result persisted
    RUNNING --> FAILED: error classified
    LEASED --> QUEUED: lease expires
    RUNNING --> QUEUED: daemon restart
    FAILED --> QUEUED: retry
    COMPLETED --> [*]
```

### Memory that survives the session

Deposits pass a gate stack before they land, and recall fuses a semantic and a keyword
arm. This is the part the benchmarks below measure.

```mermaid
%%{init: {'theme':'base','themeVariables':{'primaryColor':'#FFFFFF','primaryTextColor':'#101826','primaryBorderColor':'#1C7ED6','lineColor':'#1C7ED6','fontSize':'14px'}}}%%
flowchart LR
    In([agent deposits]) --> G{gate stack}
    G -->|rejected| X[quarantine]
    G -->|accepted| C[chunk + classify]
    C --> E[embed queue]
    E --> V[(pgvector)]
    Q([recall]) --> S[semantic arm]
    Q --> K[keyword arm]
    S --> V
    K --> V
    V --> F[rank fusion] --> R([ranked context])
```

## Benchmarks — measured, not asserted

Vornik ships its benchmark harness, `vornikctl bench memory` and `vornikctl bench
agent`, and publishes every result with its **spread** and a comparability key: change
the dataset, the models or the budget and two results refuse to be compared. The agent
benchmark's task sets, answer keys, pre-registrations and reproduce script ship in this
repository, so you can re-run a published result yourself.

**Benchmark models on your own agent work.** The agent benchmark runs software tasks
through a multi-agent swarm and scores what the agents did, not just whether they
finished. On one RTX 3090, the open-weight `gemma-4-26b-a4b` (4B active parameters)
completed 89 to 90 of 90 tasks, for €1.34 to €1.40 of electricity per full run.

**Memory retrieval** is measured on the public LongMemEval dataset. On 120 items, Vornik
reaches recall 0.985, precision 0.985 and MRR 0.996 (last measured on 2026.11.7).

Against another memory system, hindsight 0.9.0, on six items (an earlier release):

<img src="docs/public/assets/benchmark-retrieval.svg" alt="Retrieval quality on LongMemEval: recall tied at 1.000; Vornik precision 0.944 vs 0.681, MRR 0.944 vs 0.729" width="100%">

On this six-item subset recall is tied. Vornik's retrieved set is tighter and better
ordered; the comparison system reaches the same recall by returning more.

<img src="docs/public/assets/benchmark-noise-floor.svg" alt="Across ten identical runs, judged accuracy ranged 0.750-0.875 while judge-free context precision was identical every time" width="100%">

Across ten identical runs, judged accuracy moved by up to 12.5 points while the
judge-free figures did not move at all, so the judge-free tier is the headline number.

**[Full results, method, caveats, and how to reproduce →](https://docs.vornik.io/benchmarks/)**
`scripts/bench-reproduce.sh` runs the memory benchmark on your machine.

## What you get

| | |
|---|---|
| **Runs on your hardware** | One daemon, one Postgres, no SaaS. Vornik sends two anonymous counts, a new installation and a new project, and nothing about your work; [one setting turns them off](docs/public/reference/telemetry-and-privacy.md). |
| **Agents are contained** | Rootless Podman, no direct egress, tools brokered over MCP; a connection to a private or tailnet address is refused unless its host is listed. |
| **Work is durable** | Leased tasks, persisted results, classified failures, resumable runs. |
| **Memory that compounds** | pgvector RAG with a gate stack, scoped per project and per repo. |
| **Open-weight friendly** | Point it at your own endpoint — Ollama, vLLM, or a cloud API. |
| **Reviews on GitHub and GitLab** | Vornik reviews pull and merge requests on the changed lines, turns labelled issues into changes, and reads CI and pipeline outcomes, on GitHub or GitLab (gitlab.com or self-managed). |
| **Missions for long goals** | A mission works for days or weeks: it starts tasks, waits for results, decides what comes next and asks you when it cannot go on. It can open draft pull requests, never merge them. Off by default ([guide](docs/public/guides/missions.md)). |
| **Workflows, not prompts** | Multi-step graphs with typed steps, budgets, and approval gates. |
| **Assistants without your keys** | Hermes, Claude Code, Codex, Cursor, opencode or any MCP agent ask Vornik for work over your private systems; Vornik holds the credentials and returns a checked result, never raw data. |
| **Sign in from your AI apps** | Claude, ChatGPT, Codex and Cursor connect to Vornik's MCP endpoint with OAuth, so nobody pastes a key; Claude Code signs in with `vornikctl companion login` ([connector guide](https://docs.vornik.io/guides/connectors/)). |
| **Memory for AWS DevOps Agent** | An AWS DevOps Agent investigation recalls your team's incident memory and approved runbooks from your own Vornik, with a read-only key ([guide](https://docs.vornik.io/guides/aws-devops-agent/)). |
| **You approve on your phone** | New connections, credentials and every proposed write wait for you on a paired phone, which is notified when one arrives. |
| **Your assistant hears what needs it** | A task that asks a question or waits for an approval pushes that state to your assistant, which can answer it with `reply`; an agent's key can subscribe one phone-approved webhook to its approvals, actions, runs and connections. |
| **Experts other agents can consult** | A project answers other agents over A2A, each caller key bounded by rate, budget and a daily quota, and only from material you approved. |
| **Output a person can review** | Agents are told to write for a person, and reviews report readability with numbers the daemon measures. |
| **EU AI Act transparency built in** | Every channel tells people they are talking to an AI, and generated output carries a signed mark anyone can verify. |

> **Editions.** This repository is **Vornik Community Edition** (AGPL-3.0) — the
> complete orchestration core, fully usable on its own for personal and small-team
> work. A proprietary **Enterprise Edition** adds advanced capabilities on the same
> core. See [Editions](docs/public/editions.md) for the feature matrix and
> [Licensing](docs/public/licensing.md) for what the AGPL asks of you in practice.

## Documentation

| Guide | What it covers |
|---|---|
| [Getting started](docs/public/getting-started/index.md) | Install, first run, your first task |
| [Architecture](docs/public/concepts/architecture.md) | Daemon, tasks, leases, executor, workflows, MCP |
| [Benchmarks](https://docs.vornik.io/benchmarks/) | What we measure, results by release, how to reproduce |
| [Configuration](docs/public/configuration.md) | Where config lives, and a reference for every daemon key, project, swarm and workflow file key, and environment variable |
| [CLI reference](docs/public/cli.md) | `vornik` (daemon) and `vornikctl` (control) |
| [Editions](docs/public/editions.md) | Community vs Enterprise feature matrix |
| [Contributing](docs/public/contributing.md) | Dev setup, the CLA, the PR bar |
| [Security model](docs/public/security-model.md) | Threat model, trust boundaries, controls, residual risks |
| [Security policy](docs/public/security.md) | Supported versions + reporting a vulnerability |
| [Support](docs/public/support.md) | Community help and commercial support |

Full documentation: <https://docs.vornik.io>

## Requirements

- **Go** — see [`go.mod`](go.mod) for the minimum version
- **Podman** — agents run in isolated containers
- **PostgreSQL with [pgvector](https://github.com/pgvector/pgvector)** — durable task
  and project state; pgvector backs the memory/RAG vector search. SQLite runs the core
  but cannot do vector search.
- **An LLM provider** — a self-hosted open-weight endpoint, or a cloud API

```sh
make build    # bin/vornik and bin/vornikctl
make test     # go test ./...  (integration tests need PostgreSQL)
make lint     # gofmt + go vet
```

---

<div align="center">

**If Vornik is useful to you, a ⭐ helps other people find it.**

[AGPL-3.0](LICENSE) — © 2026 EaseIT Labs s.r.o. and contributors ·
[Licensing](docs/public/licensing.md) · [Trademarks](TRADEMARKS.md) ·
Contributions welcome under a [CLA](docs/public/contributing.md)

</div>

<!-- summary-reviewed-through: 2027.1.1 -->
