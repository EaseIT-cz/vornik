---
sources:
    - path: internal/executor/call_project.go
      sha256: 1dd0e1f6158628032add65bf29029b05989b7b87cac094c6db9be7c5f7907da9
    - path: internal/executor/spawn_project.go
      sha256: a059fcbe1e2b360bcc70e0e656a6dc227772cf4cc7381711d078711c3084c209
    - path: internal/executor/a2a_call.go
      sha256: 5343e2603af04b4108b5c0f352dd1a584c662d723a016f2f14464d946a424232
    - path: internal/registry/project.go
      sha256: 8d3cf94d246bd86e3eca067ceafc606c56c5c589f5d1c21be03504fdaecb7fa6
---
# Cross-project orchestration & agent federation

A workflow in one project can hand work to another project, stand up a brand
new project on demand, or call a remote vornik-compatible agent over the open
**A2A** (agent-to-agent) protocol. This guide covers all three: `call_project`,
`spawn_project`, and `a2a_call`.

## Enabling cross-project calls

`call_project` and `spawn_project` are **off by default** and require Postgres
(they persist call lineage and spawn records, which the SQLite backend can't
provide). Turn them on with:

```bash
VORNIK_INTER_PROJECT_ENABLED=true
```

With the flag off, both step types fail fast — route their `on_fail` branch so
a workflow degrades gracefully rather than erroring out. `a2a_call` is governed
separately (see [A2A federation](#a2a-federation-calling-remote-agents) below).

## `call_project`: invoke another project's workflow

`call_project` is a workflow **step type**. The caller blocks until the call
ends, then goes where the call's outcome sends it:

| the call | the caller |
|---|---|
| completed: the callee finished, and its result passed `expect.schema` if you set one | continues at `on_success`; later steps read the result as `${outputs.<step-id>.<field>}`, for an ordinary agent `${outputs.<step-id>.message}` |
| rejected (an empty, unreadable or schema-invalid result), failed, or timed out | goes to `on_fail`, whose step sees a result naming the call and its status |
| any of those, with no `on_fail` | fails with the class `CROSS_PROJECT_CALL_FAILED` |

`vornikctl cpc list` shows each call's status and error. A caller
that was already waiting when you upgraded to 2027.1.0 does not get its answer:
cancel it and start it again.

```yaml
steps:
  enrich:
    type: call_project
    target_project: research-desk
    target_workflow: summarize
    payload:
      prompt: "Summarize the page."    # what the called agent is asked to do
      url: "${outputs.fetch.url}"      # interpolate an earlier step's output
    files: [page.md]                   # optional; files that earlier steps wrote
    expect:
      schema: summary-v1               # optional; leave out for an ordinary answer
    timeout: 5m                        # optional
    cancel_on_timeout: true            # optional; cancel the callee if it overruns
    on_success: publish
    on_fail: handle-error
```

**What the called agent reads.** `payload.prompt` is its request, and the other fields
follow it as JSON. Without a `prompt` it is told which project asks. `files` names up to
10 files that earlier steps wrote to `artifacts/out/`, at most 5 MB together. The called
task gets copies as its input files. When a file is missing or they are too large, the
call is not made and the step fails.

**What comes back.** Without `expect.schema`, the result the called workflow ends with is
the answer; it must be a JSON object, and when it has a `data` field, that field is the
answer. The called agent's log of tool calls is never passed on. With it, the result must be an object with that `schema` and a `status`, and
its `data` is the answer.

The answer can repeat a page the called agent read. With `taint_lineage` at `enforce` or
`judge`, the caller's own writes are held for that only when `include_subtasks` is on, or
in a mission: see the [security model](../security-model.md).

`payload` values support `${outputs.<step-id>.<field>}` from earlier `agent`,
`system`, `plan`, `spawn_project`, `a2a_call` and `call_project` steps. A
reference that can never resolve is refused when the workflow loads: one to a
step that does not exist, to the step itself, or to a `gate`, `approval` or
`parallel` step, none of which records a readable result. A reference to a
step that did not run on this path becomes an empty string. A text value
longer than 256 KiB is cut, and the text says so.

### Who may call whom (allowlists)

Cross-project calls are governed by **two** allowlists in project YAML — one on
each side:

| Field | Side | Meaning | Default |
|---|---|---|---|
| `canCallProjects` | caller | Outbound allowlist — this project may call only these projects. | empty = may call any project |
| `acceptCallsFrom` | callee | Inbound allowlist — accept calls only from these projects (supports `team-*` / `*` globs). | empty = **refuse all** |

The callee side is **closed by default**: a project accepts no inbound calls
until it lists the callers it trusts. So both projects must opt in — the caller
(unless it allows all) and, always, the callee:

```yaml
# research-desk project — allow the reporting project to call it
acceptCallsFrom:
  - reporting
```

### Calls from a mission

A [mission](missions.md) stays in its project unless you list where its tasks may call:

```yaml
missions:
  call_projects: [research-desk]     # default: none
```

Both allowlists above apply as well. The called task belongs to the mission: its tokens
count, and stopping the mission stops it. What it read from outside counts for the caller
too, so in `enforce` and `judge` the caller's next write is held or judged for it. The
called task runs with the rights and the budget of its own project. A mission cannot use
`spawn_project`.

### Depth and cycle safety

Call chains are bounded so a misconfigured graph can't recurse forever:

- **Depth cap** — `maxCallDepth` per project (default **8**). A call that would
  push the chain past the cap is refused with `DEPTH_EXCEEDED`.
- **Cycle detection** — a project that is already an ancestor of the current
  call chain cannot be called again; the attempt is refused with
  `CYCLE_DETECTED`.

Both refusals are written to the audit log, so you can see exactly which call
was blocked and why.

## `spawn_project`: create a new project on demand

`spawn_project` instantiates a fresh project from a registered template and,
optionally, kicks off its first task:

```yaml
steps:
  onboard:
    type: spawn_project
    template: customer-workspace
    params:
      name: acme-corp
    initial_task:                       # optional
      workflow: bootstrap
      payload:
        tier: standard
    on_success: notify
    on_fail: handle-error
```

Spawning is gated per project by `allowSpawn`, which is **closed by default**:

```yaml
allowSpawn:
  templates:                          # empty = no spawns allowed
    - customer-workspace
  maxSpawnsPerDay: 5
```

For safety, a freshly spawned project **cannot** pre-authorize its spawner in
`acceptCallsFrom` at spawn time — consent to receive calls must be granted
explicitly afterward, so spawning can't be used to bypass the inbound allowlist.

## A2A federation: calling remote agents

The A2A step talks to any agent that speaks the A2A protocol — another vornik
instance, or a third-party agent — over HTTP + SSE. Unlike `call_project`, it is
not bound by the inter-project flag, and it needs no A2A setting on your side:
the A2A handler is only for [publishing your own agents](#exposing-your-own-agents-inbound-a2a).

```yaml
steps:
  delegate-remote:
    type: a2a_call
    agent_url: https://partner.example.com/a2a/v1/agents/research/summarize
    prompt: "Summarize the attached filing in five bullet points."
    api_key_env: PARTNER_A2A_KEY        # optional; sent as the auth header
    timeout: 5m                         # optional (default 5m)
    on_success: publish
    on_fail: handle-error
```

The step POSTs the prompt to the agent's `tasks` endpoint, then streams the
agent's progress over SSE until it reaches a terminal state. A stream that goes
idle for 90s is treated as a failure. The prompt is sent as written: only an `agent`
step's prompt resolves `${outputs.…}`, so a reference here is refused when the
workflow loads. A later step can read the partner's answer as
`${outputs.<this step>.text}`.

### Exposing your own agents (inbound A2A)

When the A2A handler is enabled, each project+workflow is published as an
addressable agent:

| Route | Auth | Purpose |
|---|---|---|
| `GET /.well-known/agent.json` | public | Index of available agent cards. |
| `GET /a2a/v1/agents/<project>/<workflow>/card` | public | One agent's capability card. |
| `POST /a2a/v1/agents/<project>/<workflow>/tasks` | key | Submit a task to the agent. |
| `GET /a2a/v1/agents/<project>/<workflow>/tasks/{id}` | key | Stream task progress (SSE). |

Point the `api_key_env` of a remote caller at a key scoped to the callee
project. A few protocol features are intentionally not wired yet: result-schema
validation against `expect`, and `input-required` prompts (currently treated as
a failed task rather than a checkpoint).

## Troubleshooting

- **Step fails immediately with "disabled"** — set
  `VORNIK_INTER_PROJECT_ENABLED=true` and confirm you're on Postgres.
- **`CYCLE_DETECTED` / `DEPTH_EXCEEDED`** — inspect the call chain; raise
  `maxCallDepth` only if the depth is legitimate, never to mask a cycle.
- **`MISSION_REFUSED`** — a mission's task called a project that is not in
  `missions.call_projects`, or ran `spawn_project` or a hand-over, which a mission may
  not do.
- **`CALL_FILES`** — no earlier step wrote a file named in `files`, a file could not be
  read or stored, or they are larger than 5 MB together. The message names the cause.
- **`WORKSPACE_UNAVAILABLE` after a call** — the caller's work from before the call
  is gone, so the task starts again and calls again.
- **Callee refuses the call** — add the caller to the callee's
  `acceptCallsFrom` (it's closed by default).
- **Spawn refused** — add the template to the spawner's `allowSpawn.templates`
  and check `maxSpawnsPerDay`.
