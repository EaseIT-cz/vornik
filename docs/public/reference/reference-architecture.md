---
sources:
    - path: internal/service/container_scheduler.go
      sha256: ebf4613170ee2381d26a404ff9e373b5d9b264105518dbf0d05aaae19529c1db
    - path: internal/service/memory_adapter.go
      sha256: dab934cbf2556c50724c833982db1cc44b15d988168433cf6c475bbd043ce5f1
    - path: internal/memory/reranker.go
      sha256: 4d9ef4aff3f8fed81621532a969c3e45fa2aec12a133763a0d9633fca6ecc490
    - path: internal/config/config.go
      sha256: b20fc03eb51477c2ce8ea315888dd86ecb7c00a9e2d4828e97dbbde1c96b2134
---
# Reference architecture

This page describes the expected shape of a healthy vornik deployment, so you can
check an install against it. It is written to be *executable*: the
`validate-install` companion skill reads this page, inspects a live deployment, and
reports where the two diverge. Every section states what the reference shape **is**,
how to **observe** it on a running system, and — where the distinction matters —
whether a divergence is a defect or a legitimate choice.

## What this page is not

- **Not a sizing guide.** No host, CPU, memory or network topology. Two installs
  with identical architecture can run on very different hardware.
- **Not an installation runbook.** It describes the destination, not the route. For
  the route, see [Getting started](../getting-started/index.md).
- **Not a list of required features.** Most subsystems are optional. A validator
  that treats "absent" as "broken" produces noise, and noise trains operators to
  ignore it. [What to report](#what-a-validator-should-actually-report) states which
  findings are real.

## The shape in one paragraph

A vornik deployment is **one daemon** owning **one PostgreSQL database**, serving an
HTTP API, executing work as **containerised agents** on a runtime it controls, and
carrying long-term state in a **memory subsystem** backed by pgvector. Work is
described by a three-level registry — **projects** choose a **swarm** (who works) and
a **workflow** (how) — read from a config tree on disk. Everything else (chat
channels, autonomy, control plane, MCP servers) is an optional subsystem attached to
that core.

The single most common cause of "my change did nothing" is that the daemon read a
**different config tree** than the one you edited. That is why the configuration
section exists.

## The core: one daemon, one database

### Daemon

A single long-lived process (`vornik-enterprise` for Enterprise, `vornik` for
Community), normally under a user-level systemd unit rather than root. It resolves
its configuration **once at start** — environment changes require a restart, not a
reload.

**Observe:** `systemctl --user is-active vornik` and its `ExecStart` path.

**Reference:** exactly one daemon per database. Two daemons sharing a database is a
misconfiguration, not a scaling strategy — they will contend on leader-elected
workers, channel polling, and the scheduler. A genuine multi-node deployment uses
node roles, not duplicated daemons. See [Clustering](../guides/clustering.md).

### Database

One PostgreSQL instance with the **pgvector** extension, holding all durable state:
tasks, executions, artifact metadata, memory chunks and their embeddings, audit
trails, and the usage ledger.

**Observe:**

```sql
SELECT extversion FROM pg_extension WHERE extname = 'vector';
```

**Reference:** pgvector present; migrations applied to the current head; the
embedding column's dimension matching the configured embedding model. With a
mismatch no vector can be stored: from 2027.1.0 setup asks a model documented to shorten for the column's width and refuses any other, and one set by hand
leaves memory on keyword search, with one error in the log and new notes waiting for
vectors. Before that, every vector insert failed.

**The database name carries no meaning.** Installs are routinely named for their
history rather than their role, and a name that reads like a test database is
frequently the production one. Never infer an environment from a name — and never
offer to drop one on that basis.

## Configuration: the two-tree rule

This is the highest-yield thing to check, because it is the most common real failure
and it is silent.

vornik reads configuration from **two separate places**:

|                     | What it holds                                              | Reloadable          |
| ------------------- | ---------------------------------------------------------- | ------------------- |
| `config.yaml`       | daemon-wide settings: database, server, subsystem toggles   | **Mostly no** — restart; a few keys reload |
| the **registry tree** | `projects/`, `swarms/`, `workflows/`                      | Yes — `config reload` |

**A file in the registry tree that this binary cannot read leaves its project
DARK, and by default the daemon starts anyway.** The loader prints which file
and why, and `vornikctl doctor` reports it at ERROR (`project_config_skew`) — so
a degraded start is loud, not silent. Refusing to start by default would turn
one unreadable project into an unavailable deployment, which is the larger
outage. A deployment that prefers the opposite sets
`registry.refuse_start_on_rejected_project: true`.

`vornikctl config keys` lists every project key this binary accepts, which is
the question behind most upgrade surprises: a key your config uses that is not
in that list is why a project vanished. Deploy the binary that knows a key
BEFORE the config that uses it, and remove the key BEFORE downgrading.

The registry tree is resolved through a **fallback chain**, not a single variable,
and the CLI's chain differs from the daemon's. `VORNIK_CONFIGS_DIR` is honoured only
when the directory already contains all three subdirectories — otherwise it is
skipped **with no error at all**.

The failure mode: you edit a file in a source checkout, the daemon reads a deployed
copy elsewhere, the change appears to do nothing, and nothing anywhere reports a
problem.

**Observe:** the daemon logs its resolved paths at start (`config watcher started`
lists them). That log line is ground truth; a file outside those paths is not read.

**Reference:** the tree the daemon reports is the tree being edited. Where a
source-of-truth checkout and a deployed copy both exist, a drift check between them
runs as part of deployment.

**Finding:** a registry file that exists on disk but not under a daemon-reported path
is a **defect**, and a high-severity one — it means your mental model and the system
disagree. See [Configuration](configuration.md) for the full resolution order.

## Work definition: projects, swarms, workflows

Three levels, each answering one question:

| Level        | Question                                             | Form                                    |
| ------------ | ---------------------------------------------------- | --------------------------------------- |
| **Project**  | *what body of work, with what limits*                | one YAML per project                    |
| **Swarm**    | *who does it* — roles, their models, container image | one Markdown-with-frontmatter per swarm |
| **Workflow** | *how* — steps, their types, timeouts, prompts        | one Markdown-with-frontmatter per workflow |

A project names exactly one swarm and one default workflow. Both must resolve, or the
project fails validation at load — loudly, which is correct.

**Reference project fields:**

```yaml
projectId: "docs-review"              # stable identifier; never reused
displayName: "Documentation review"
swarmId: "docs-review-swarm"          # must resolve
defaultWorkflowId: "architectural-review"
adaptiveCandidateWorkflows:           # bounds adaptive routing
  - "doc-review"
  - "rag-ingest"
defaultPriority: 50
maxConcurrentTasks: 3                 # the per-project concurrency bound
```

**`maxConcurrentTasks` is the load-bearing one.** Without it a single project can
occupy the whole executor and starve every other project. Treat its absence as a
finding even though the daemon starts happily.

**`adaptiveCandidateWorkflows` has a sharp edge:** when the list is empty or missing,
an adaptive route's selection is *silently ignored* and the workflow terminates
without spawning a child task. An empty list and a missing one behave the same. With
one entry the daemon starts that workflow without asking a model.

**Reference swarm role:**

```yaml
roles:
  - name: "lead"
    model: "your-model-id"
    runtime:
      image: "localhost/vornik-agent:latest"   # required
```

Every role needs a runtime image, and it must be the Vornik agent image:
`ghcr.io/easeit-cz/vornik-agent` or `localhost/vornik-agent`, any tag or digest (a
bare `vornik-agent:<tag>` is qualified to the first). The daemon refuses to start
a container from any other image. Roles routinely differ in model — a cheap model for
classification, a stronger one for synthesis — and that heterogeneity is normal, not
drift.

**Observe:** `GET /api/v1/projects` for what resolved, and
`GET /api/v1/config/reload-status` for the load errors and warnings of the last
attempt, which name the offending file and field. Do not trigger a reload to find
out — see the [observation table](#observation-quick-reference).

## Memory: the subsystem with the most ways to be quietly wrong

Memory is where a deployment is most likely to be *running* and *not working*.

### Ingest

Content enters memory through several paths, and they differ in caller, cap and gate
behaviour. Deposits pass a gate stack — secret redaction, dedup by content hash,
minimum length, policy class. **A gate rejection is normal operation, not an error**,
and a validator must not report quarantined content as breakage.

**Reference:** secret scanning active on every ingest path. Content below the minimum
length is rejected — expected, and the reason short probe deposits "mysteriously"
fail.

### Embeddings, and the two clocks

Embedding is **asynchronous**. Content is searchable by keyword immediately and
semantically only once its embedding lands. A deployment that has just ingested a
large corpus is in a legitimate intermediate state, not a broken one.

**Observe:** `GET /api/v1/memory/stats` → `chunksTotal`, `chunksEmbedded`,
`queueDepth`, and an `embedder` block giving the **resolved** provider, model and
dimension.

Compare that block against your configured model rather than trusting the config
alone: it is the embedding half of the resolved-state rule below. A divergence means
the daemon resolved something other than what you wrote.

**One caveat.** The block reports the embedder in force for work done *now*, not the
one that produced the vectors already stored. Pointing a deployment at a new
embedding model does not re-embed the existing corpus, and because unchanged content
is deduplicated on re-ingest, old vectors survive a model change silently. If you
change embedding models, re-embed explicitly.

**Reference:** `queueDepth` trending to zero. A **persistently** non-zero queue with
a non-empty dead-letter queue means embeddings are failing — most often a
provider/credential problem or a dimension mismatch.

**Finding:** `chunksEmbedded` far below `chunksTotal` with an idle queue is a
**defect** (embeddings are failing silently). The same ratio with a draining queue is
**informational**.

Chunks carry **two timestamps** and conflating them is a real bug class:

- **ingest time** (`created_at`) — when we learned it
- **event time** (`event_time`, nullable) — when the content pertains to

Temporal filters bound event time, falling back to ingest time when it is unknown.
Recency digests, TTL freshness and backfill ordering deliberately use **ingest**
time: a document about 2019 ingested yesterday is *fresh knowledge*.

### Retrieval, and the reranker trap

Retrieval fuses a semantic arm and a keyword arm by reciprocal rank. Two paths exist
and they are not equivalent:

| Path                 | Ordering                       | Cost                       |
| -------------------- | ------------------------------ | -------------------------- |
| interactive recall   | rank fusion only               | fast, no extra model call   |
| **context assembly** | fusion **plus an LLM reranker** | one extra model call        |

Reranking is opt-in per request. A caller that does not ask for it does not get it —
**however correctly the reranker is configured**.

This is the trap, and it is worth stating plainly because we shipped it: a deployment
can have `reranker.enabled` set to `true`, the reranker wired, and the reranker never
firing once across a six-figure count of recorded model calls, because the request
never carried the flag. Configuration said yes; behaviour said nothing; nothing
reported the gap. The request path was fixed, but the *shape* of the bug is general —
a config value is a statement of intent, not evidence of behaviour.

**Observe:** the daemon logs the **resolved** state at start —
`memory reranker ACTIVE` or `memory reranker INERT` with the reason and the specific
gate that closed. One such gate is `chat.optional_work`: a reranker whose model is listed there is configured on and refused on every call, so the line says INERT and names it. Then confirm behaviour, not intent:

```sql
SELECT role, count(*) FROM task_llm_usage WHERE role ILIKE '%rerank%' GROUP BY role;
```

**Reference:** if `reranker.enabled` is true, the log says ACTIVE **and** the ledger
accumulates reranker rows once context-assembly recall runs. Enabled-plus-zero-rows
is a **defect**, unless no context-assembly recall has run yet: an install that only
serves interactive recalls has no such rows.

Scored-sufficiency widening is **reranker-gated** — it cannot activate without a live
reranker, so an enabled sufficiency block on an inert reranker is doing nothing. It is gated on what each round DID, not on configuration: a round whose rerank degraded (timed out, failed, refused by `chat.optional_work`) carries RRF scores, so it ends the widening rather than feeding the relevance floor (correction 2026-09-26).

### Scope isolation

Memory is partitioned by a repo-scope token so one operator's many repositories do
not dilute each other's recall. A scoped query includes NULL-scoped content by
default (a migration-grace allowance); strict scoping excludes it.

**Finding:** a large NULL-scoped population is **informational** — it is the
un-migrated tail. Content leaking *across* two non-null scopes would be a serious
defect, but requires a deliberate probe to detect.

## Execution: containerised agents

Work runs as short-lived containers, one per role invocation, on a runtime the daemon
manages. The reference posture is deliberately tight:

- no new privileges, all capabilities dropped
- `--network none` for agents that need no egress; those reach the daemon over a
  bind-mounted unix socket instead
- read-only input mount, writable output and workspace mounts
- the project's git worktree mounted per task

**Observe:** the daemon's container-start log lines carry the full argument vector.

**Reference:** capabilities dropped and no-new-privileges present on every agent
container. Their absence is a **security defect**, not a preference.

**Do not confuse a failed container with a broken install.** Agents fail for ordinary
reasons — a model refusing, a timeout, an unreachable endpoint — and the executor
retries and classifies them. Persistent failure of one *class* is the signal;
individual failures are not.

## Optional subsystems

All of these are absent in a valid minimal install. **Absence is never a finding.**
Each is worth checking only for *internal* consistency: configured-but-not-working is
the defect shape.

### Authentication

Per-project API keys with an admin-class key for privileged operations, plus narrower
companion keys carrying explicit capability booleans (memory read, memory write,
skill access).

**Reference when enabled:** every key scoped to one project with the narrowest
capabilities its job needs. **Never print or log a key.**

**Schedules a key left behind.** A key of a broker project can have schedules: unattended
runs that a person approved on the paired phone. Every run checks the key again, so
revoking the key ends them. The phone's *Scheduled runs* page lists them.

**Browser sessions.** Enterprise signs people in through an identity provider.
Community can trade an API key for a bounded browser session
(`auth.session.credential_exchange`, off by default) — the session records which
key minted it, and revoking that key ends the session on its next request rather
than at a cache expiry. A session never carries more than its originating
credential currently has.

**Sharp edge:** after enabling auth, an endpoint that returns empty lists rather than
a 401 usually means a visibility filter is missing an admin-class bypass — the data is
there and the caller cannot see it.

### Chat channels, autonomy, control plane

Channels attach conversational front-ends. Autonomy schedules recurring work. The
control plane proposes configuration and tuning changes for operator approval.

**The polling trap:** a channel that polls a single-consumer upstream (a bot API, for
instance) cannot have two consumers. A second daemon — or a test instance sharing
production credentials — will steal updates from the first, and the symptom appears on
the *victim*, not the culprit.

**Finding:** two daemons configured with the same channel credentials is a **defect**
regardless of which one you consider primary.

### Multi-node

Node roles let one deployment span hosts. Background workers are leader-elected, so
adding a node does not duplicate their work. More than one worker also needs shared
folders: see [what the nodes must share](../guides/clustering.md#what-the-nodes-must-share).

**Reference:** a single-node install reporting its cluster feature as *degraded* is
**expected**, not a finding — the feature is describing an absent capability, not a
fault.

### MCP servers and automations

Attach external tools; synthesise automations from natural language. Each is
independently switchable. Same rule: check internal consistency, ignore absence.

## What a validator should actually report

The hardest part of validation is not finding divergences — it is not drowning the
operator. Ordered by value:

**Defects (report loudly):**

1. A registry file outside every daemon-reported config path — the change is not
   being read, and nothing says so.
2. pgvector absent, or embedding dimension mismatched against the model.
3. Embeddings persistently unembedded with an idle queue — whether or not the
   dead-letter queue has anything in it. An empty DLQ next to an idle queue is the more
   dangerous shape, not the safer one: it means those chunks were lost from the pipeline
   rather than failed, so nothing will retry them and nothing was logged. Compare
   `chunksTotal` against `chunksEmbedded`; a persistent gap with `queueDepth == 0` is a
   defect whatever the DLQ says. Repair with
   `vornikctl memory reembed --project <p> --only-missing`.
4. A subsystem enabled in config whose resolved state is inert — the reranker is the
   canonical case; the boot log states this directly.
5. Two daemons on one database, or sharing single-consumer channel credentials.
6. Agent containers missing capability drops or no-new-privileges.
7. A project without a concurrency bound — one project can starve all others.

**Informational (state once, do not repeat):**

- Optional subsystems absent or degraded on a single-node install.
- NULL-scoped memory content — the un-migrated tail.
- Individual task or container failures.
- Gate-quarantined memory deposits.
- A draining embedding queue.

**Never report:**

- Database, project or swarm *names* as wrong. Naming is the operator's.
- Model choices. Heterogeneous models across roles is the intended design.
- Key material, secrets, or config values from a secrets tree — in any form.

**The governing principle:** prefer "configured X, observed Y" over "X is wrong". A
validator's credibility is spent the first time it reports a healthy install as
broken, and it does not recover.

## Observation quick reference

Every row is read-only, and that is a hard constraint rather than a convenience: a
validator runs against a system whose behaviour it does not own.
`POST /api/v1/config/reload` is the trap here — it looks like the natural way to ask
"is the registry valid?", and it answers by *applying* the tree, which on a live
system may push a half-edited file into service. Ask `reload-status` instead, which
reports the same errors from the last attempt without triggering one.

| Question                        | How                                                                  |
| ------------------------------- | -------------------------------------------------------------------- |
| Daemon alive, and which binary  | `systemctl --user is-active vornik`; unit `ExecStart`                 |
| Which config tree is read       | boot log: `config watcher started` → `paths`                         |
| pgvector present                | `SELECT extversion FROM pg_extension WHERE extname='vector'`          |
| Projects loaded                 | `GET /api/v1/projects`                                               |
| Registry valid                  | `GET /api/v1/config/reload-status` — errors, warnings, blocked reason |
| Memory volume + embedding health | `GET /api/v1/memory/stats`                                          |
| Resolved embedder (provider/model/dims) | `GET /api/v1/memory/stats` → `embedder` |
| Embedding failures              | `SELECT count(*) FROM memory_embed_dlq`                              |
| Reranker resolved state         | boot log: `memory reranker ACTIVE\|INERT`                            |
| Reranker actually running       | `task_llm_usage` where `role ILIKE '%rerank%'`                       |
| Model spend by role             | `task_llm_usage` grouped by `role`                                   |
| Feature health                  | `vornikctl doctor feature`                                           |
| Broad health sweep              | `vornikctl doctor` (`--offline` when the daemon is down)              |

**`vornikctl doctor` first.** It already encodes many of these checks with
remediations attached, and a validator that re-implements them will drift from the
product. Prefer routing to it over duplicating it. See
[vornikctl](vornikctl.md) and [Feature doctor](../guides/feature-doctor.md).

## Trust zones and invariants

One page for three questions: where each credential lives, what an agent sandbox can
reach, and what leaves the host and to whom. The arrows show who calls whom.

```mermaid
flowchart LR
    subgraph FRONT["Front-ends and channels: authenticated, untrusted input"]
        UI["Web UI and REST clients"]
        CH["Telegram, Slack, mail, webhooks"]
        CMP["Companion MCP clients, A2A peers"]
    end
    subgraph CP["Daemon control plane: trusted"]
        API["HTTP API: auth, admin gate"]
        EXE["Executor and scheduler"]
        PRX["Model proxy /api/v1"]
        GW["MCP gateway: per-role tool allowlist"]
        ARTR["Artifact routes and input staging"]
        SPW["Spawn law: closed program set"]
    end
    subgraph INF["Shared infrastructure: daemon access only"]
        DB[("Database")]
        SEC[("Secret store and config secrets")]
        BLOB[("Artifact blobs, workspaces, git")]
    end
    subgraph SBX["Agent sandboxes: untrusted"]
        AG["Agent container: rootless podman, per-task key"]
        ONE["Sandbox one-shots: extractors, no network"]
    end
    subgraph EXT["External providers: third party"]
        LLM["Model providers"]
        TOOLS["MCP servers, APIs, brokers"]
        FORGE["Git forges"]
        NET["Open internet"]
    end
    UI --> API
    CH --> API
    CMP --> API
    API --> EXE
    API --> DB
    EXE --> DB
    EXE --> ARTR
    ARTR --> BLOB
    EXE -->|"argv built by the daemon"| SPW
    SPW -->|"podman run, pinned image"| AG
    SPW --> ONE
    EXE -->|"per-execution copies, never the store"| AG
    AG -->|"unix socket, route allowlist (daemon-only roles)"| PRX
    AG -.->|"TCP with the per-task key (egress roles)"| API
    AG -->|"tool calls, socket or TCP per role"| GW
    PRX --> SEC
    GW --> SEC
    PRX --> LLM
    GW --> TOOLS
    EXE --> FORGE
    AG -.->|"egress roles only"| NET
    API -->|"outbound messages, Art 50 disclosure"| CH
    classDef front fill:#fff4ce,stroke:#8a6d00,color:#3d3000
    classDef trusted fill:#d8f3dc,stroke:#2d6a4f,color:#081c15
    classDef infra fill:#dbe9f6,stroke:#1d4e89,color:#0b1f3a
    classDef untrusted fill:#ffd6d6,stroke:#9d0208,color:#370617
    classDef external fill:#e9e9e9,stroke:#555555,color:#1a1a1a
    class UI,CH,CMP front
    class API,EXE,PRX,GW,ARTR,SPW trusted
    class DB,SEC,BLOB infra
    class AG,ONE untrusted
    class LLM,TOOLS,FORGE,NET external
```

Colour key: green is the trusted daemon control plane; blue is shared infrastructure
only the daemon touches; red is the untrusted agent sandboxes; yellow is front-ends
and channels (authenticated, but their content is untrusted); grey is third-party
providers. A dashed line is a path only some roles have.

### Invariants

Each invariant below names the test that fails when it breaks. A statement with no
failing test is a hope, so a row without one is not allowed: the
`TestTrustZoneRegister_EveryInvariantNamesALiveTest` law reads this table and fails
the build if a named test is renamed or deleted, or if the count below drifts.

**13 invariants stated, 13 pinned by at least one test (32 test references)**: 9 hold as stated, 4 hold only for the
scope given in the row (**SCOPED**), and 0 have a known gap that is being fixed
(**GAP**). A pinned test proves the part it asserts. It does not prove the whole
sentence, and the status column says where those differ.

| ID | Invariant | Pinned by | Status |
|---|---|---|---|
| TZ-1 | Provider and connector credentials stay in the daemon. An agent run holds only its per-task key, plus any named secrets the operator explicitly grants its project. | `TestInjectPerTaskKey_OverridesVORNIK_LLM_API_KEY`; `TestInjectPerTaskKey_MintErrorRefusesStart`; `TestExecuteAgentStep_MintFailureNeverStartsContainer` | **HOLDS** (scope: with the per-task key minter wired, as in every production build, a failed mint refuses the step instead of falling back to a static key) |
| TZ-2 | An agent on a daemon-only role reaches only the daemon socket routes on the agent allowlist; every other path is a 404. | `TestAgentSocketRoutes_AllowlistIsExact`; `TestAgentSocketAllowlist_CoversEveryAgentImageCall`; `TestUnixSocket_AdminAPIRouteRefused` | **SCOPED**: daemon-only roles. An egress role reaches the TCP API with its project-scoped key. With API authentication on, that key opens only the same agent routes and gets a 403 elsewhere; the tests named here do not pin that part |
| TZ-3 | Agent sandboxes never reach artifact storage directly, only through the daemon's artifact routes. No daemon-owned host path (data dir, artifact store, secrets, config) is mounted into an agent; the runtime mounts exactly the declared per-execution set. | `TestTrustZone_AgentMountsAreExactlyTheDeclaredSet`; `TestW35_StagingRefusesAnotherProjectsArtifact`; `TestConfineTaskInputArtifacts_CallerPathsAreSelectorsAmongOwnRows`; `TestStageInputArtifacts_CrossProjectEntryPerProducer`; `TestCreateTask_InputFiles_RefusesAnotherProjectsArtifactID`; `TestExecuteWorkflowAttempt_TaskInputPathsAreConfinedToNamedRows`; `TestPersistArtifacts_SymlinkSwapAfterListingIsNotFollowed` | **HOLDS** (scope: an agent run can be handed its own project's stored artifacts, never another project's or a temp file; the `files` of a `call_project` step are first copied into the called project, after both projects' allowlists, and are then its own; what a run leaves as output is read only from beneath its own workspace, so it cannot be another project's file) |
| TZ-4 | Every model call an agent makes goes through the daemon's `/api/v1` proxy. | `TestBuildPreImageArgsDaemonOnlySocket`; `TestCheckAgentLLMTopology` | **SCOPED**: enforced for daemon-only and `none` roles, which have no other route. For egress roles it is unenforced configuration: `vornikctl doctor` (`agent_llm_topology`) reports a direct route as an ERROR but blocks nothing, and no test fails on one |
| TZ-5 | A zero-egress role has no network device. A daemon-only role without a configured socket stays at `--network none` (fails closed), and an invalid default network falls back to daemon-only. | `TestBuildPreImageArgsDaemonOnlyFailClosed`; `TestWithDefaultNetworkInvalidFallsClosed` | **HOLDS** (an unset `runtime.default_network` means egress; zero egress is opt-in) |
| TZ-6 | A per-task key works only for its own project: the model proxy refuses a cross-project task. | `TestChatCompletions_RejectsCrossProjectTaskID` | **HOLDS** |
| TZ-7 | An agent's tool calls go through the daemon, which enforces the role's tool allowlist. | `TestMCPEgress_AllowedToolsEnforcedDaemonSide`; `TestServer_CallMCPTool_RoleAllowlistBlocksOutOfScopeTool` | **HOLDS** |
| TZ-8 | The daemon spawns processes only through its one spawn package, from a closed set of programs, with argv the daemon builds. | `TestSpawnLaw_DaemonCodeImportsOSExecOnlyWhereTheDesignPlacesIt`; `TestSpawnLaw_OnlyNamedPackagesImportSpawn` | **HOLDS** |
| TZ-9 | An agent container runs only the pinned agent image, from a closed flag grammar (no `--privileged`, `--cap-add`, `--device`), with every capability dropped and no new privileges. | `TestPodmanAgent_RefusesFlagsOutsideTheGrammar`; `TestPodmanAgent_RefusesAnImageThatIsNotThePinnedAgentImage`; `TestBuildPreImageArgsSetsHardeningFlags` | **HOLDS** |
| TZ-10 | An agent cannot write the project's git state: `.git` is mounted read-only, and no container is reused for another task. | `TestS6Law_GitDirMountIsReadOnly`; `TestWarmRole_EachTaskHasItsOwnContainer_1362` | **SCOPED**: covers writes; the read-only `.git` lets an agent read every branch of its own project, by design |
| TZ-11 | Every outbound message to a person goes through the AI-disclosure path (EU AI Act Art 50). | `TestArt50Law_EveryOutboundSendGoesThroughTheDisclosurePath`; `TestArt50Law_CatchesAPlantedBypass` | **SCOPED**: the law checks sends through the named send methods in the packages it lists, by position rather than data flow |
| TZ-12 | Admin routes require the admin gate. | `TestAdminHandlersRequireAdminGate` | **HOLDS** |
| TZ-13 | Credentials entered for agent connections are stored encrypted, under a key file only the daemon's user can read. | `TestStore_CiphertextIsNotThePlaintext`; `TestLoadOrCreateKey_CreatesOnce0600` | **HOLDS** (scope: the credential store; `secrets/*.env` files are plaintext under file permissions) |

What this table does **not** cover: host hardening outside vornik (the kernel, podman,
SELinux policy), the database server's own access control, and model-provider
behaviour. It is not an exhaustive list of boundaries either: properties observed
without a test are not registered, for example that by default the agent step runs
without a read-only root or a pids limit (the sandbox one-shots have both; set
`runtime.agent_read_only_root` and `runtime.agent_pids_limit` to add them, and
managed hosting always does), and that container
environment values, which the logs redact, are visible to host users through the
process table and `podman inspect`. A container escape reaches the host kernel; optional microVM isolation
is designed but not built.
